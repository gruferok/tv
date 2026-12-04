import crypto from 'node:crypto';
import type { Logger } from './logger.js';
import { errBadRequest } from './types.js';

export const APP_KEYS = new Set([
  'left', 'right', 'up', 'down',
  'enter', 'return', 'menu', 'exit', 'home',
  'play', 'pause', 'stop', 'rew', 'ff',
  'red', 'green', 'yellow', 'blue',
  'tools', 'info', 'chup', 'chdown',
  '0', '1', '2', '3', '4', '5', '6', '7', '8', '9',
]);

export const APP_ACTIONS = new Set([
  'play', 'pause', 'resume', 'stop', 'seek',
  'next', 'prev', 'open', 'back', 'enter',
  'volume', 'mute', 'track', 'toast',
  'reload', 'report_state', 'set_setting',
]);

export const STALE_AFTER_MS = 5000;

export interface TVCommand {
  seq: number;
  key?: string;
  action?: string;
  args?: Record<string, unknown>;
  text?: string;
  holdMs?: number;
  at: string;
}

export interface TVState {
  app: {
    version: string;
    screen: string;
    screenParams?: Record<string, unknown>;
  };
  ui: {
    focusLabel: string;
    listIndex: number;
    listTotal: number;
    menu: string;
  };
  play?: {
    active: boolean;
    session?: string;
    kind?: string;
    title?: string;
    positionSec: number;
    durationSec: number;
    state: string;
    mode?: string;
    audio?: string;
    subs?: string;
    subsTracks?: Array<{ idx: number; lang: string; title?: string }>;
    audioTracks?: Array<{
      idx: number;
      lang?: string;
      codec?: string;
      channels?: number;
      chosen?: boolean;
    }>;
    bufferedSec: number;
  };
  net: {
    rttMs: number;
    orcReachable: boolean;
  };
  accepting: boolean;
  updatedAt: string;
}

const DEFAULT_TV_STATE: TVState = {
  app: { version: '', screen: '' },
  ui: { focusLabel: '', listIndex: 0, listTotal: 0, menu: 'hidden' },
  net: { rttMs: 0, orcReachable: false },
  accepting: false,
  updatedAt: '',
};

const ALLOWED_STATE_TOP = new Set(['app', 'ui', 'play', 'net', 'accepting', 'updatedAt']);

export function validateTVStatePayload(body: unknown): TVState {
  if (!body || typeof body !== 'object' || Array.isArray(body)) {
    throw errBadRequest('тело состояния ТВ должно быть JSON-объектом');
  }
  const obj = body as Record<string, unknown>;
  for (const key of Object.keys(obj)) {
    if (!ALLOWED_STATE_TOP.has(key)) {
      throw errBadRequest(`неизвестное поле состояния ТВ: ${key}`);
    }
  }
  const app = isObj(obj.app) ? obj.app : {};
  const ui = isObj(obj.ui) ? obj.ui : {};
  const net = isObj(obj.net) ? obj.net : {};
  const play = isObj(obj.play) ? obj.play : undefined;

  const state: TVState = {
    app: {
      version: str(app.version),
      screen: str(app.screen),
      ...(isObj(app.screenParams) ? { screenParams: app.screenParams } : {}),
    },
    ui: {
      focusLabel: str(ui.focusLabel),
      listIndex: num(ui.listIndex),
      listTotal: num(ui.listTotal),
      menu: str(ui.menu) || 'hidden',
    },
    net: {
      rttMs: num(net.rttMs),
      orcReachable: Boolean(net.orcReachable),
    },
    accepting: Boolean(obj.accepting),
    updatedAt: str(obj.updatedAt) || new Date().toISOString(),
  };

  if (play) {
    const subsTracks = Array.isArray(play.subsTracks)
      ? play.subsTracks.slice(0, 64).map((t, i) => {
          const item = isObj(t) ? t : {};
          const title = item.title !== undefined ? str(item.title).slice(0, 120) : undefined;
          return {
            idx: item.idx !== undefined ? Math.round(num(item.idx)) : i,
            lang: str(item.lang).slice(0, 32),
            ...(title !== undefined ? { title } : {}),
          };
        })
      : undefined;

    const audioTracks = Array.isArray(play.audioTracks)
      ? play.audioTracks.slice(0, 64).map((t, i) => {
          const item = isObj(t) ? t : {};
          return {
            idx: item.idx !== undefined ? Math.round(num(item.idx)) : i,
            ...(item.lang !== undefined ? { lang: str(item.lang).slice(0, 32) } : {}),
            ...(item.codec !== undefined ? { codec: str(item.codec).slice(0, 32) } : {}),
            ...(item.channels !== undefined
              ? { channels: Math.max(0, Math.round(num(item.channels))) }
              : {}),
            ...(item.chosen !== undefined ? { chosen: Boolean(item.chosen) } : {}),
          };
        })
      : undefined;

    state.play = {
      active: Boolean(play.active),
      ...(play.session !== undefined ? { session: str(play.session) } : {}),
      ...(play.kind !== undefined ? { kind: str(play.kind) } : {}),
      ...(play.title !== undefined ? { title: str(play.title) } : {}),
      positionSec: num(play.positionSec),
      durationSec: num(play.durationSec),
      state: str(play.state) || 'stopped',
      ...(play.mode !== undefined ? { mode: str(play.mode) } : {}),
      ...(play.audio !== undefined ? { audio: str(play.audio) } : {}),
      ...(play.subs !== undefined ? { subs: str(play.subs) } : {}),
      ...(subsTracks !== undefined ? { subsTracks } : {}),
      ...(audioTracks !== undefined ? { audioTracks } : {}),
      bufferedSec: Math.round(num(play.bufferedSec)),
    };
  }

  return state;
}

export class TVLinkHub {
  private readonly epochId: string;
  private readonly ttlMs: number;
  private readonly maxQueue: number;
  private readonly lg?: Logger;

  private seq = 0;
  private queue: Array<TVCommand & { createdMs: number }> = [];
  private state: TVState = structuredClone(DEFAULT_TV_STATE);
  private hasState = false;
  private lastStateMs = 0;
  private lastStateISO = '';
  private waiters = new Set<() => void>();
  private closeWaiters = new Set<() => void>();

  constructor(lg?: Logger, ttlSec = 300, maxQueue = 200) {
    this.lg = lg;
    this.ttlMs = Math.max(1000, ttlSec * 1000);
    this.maxQueue = Math.max(10, maxQueue);
    const tail = crypto.randomBytes(6).toString('hex');
    this.epochId = `${Math.floor(Date.now() / 1000)}-${tail}`;
  }

  public epoch(): string {
    return this.epochId;
  }

  public currentSeq(): number {
    return this.seq;
  }

  public closeAll(): void {
    const callbacks = Array.from(this.closeWaiters);
    this.closeWaiters.clear();
    this.waiters.clear();
    for (const close of callbacks) {
      close();
    }
  }

  public pushKey(key: string, holdMs = 0): TVCommand {
    if (!APP_KEYS.has(key)) {
      throw errBadRequest(
        `неизвестная клавиша приложения: ${JSON.stringify(key)}`,
      );
    }
    const clampedHold = Math.max(0, Math.min(10000, Math.round(Number(holdMs) || 0)));
    return this.push({ key, ...(clampedHold > 0 ? { holdMs: clampedHold } : {}) });
  }

  public pushAction(action: string, args?: Record<string, unknown>): TVCommand {
    if (!APP_ACTIONS.has(action)) {
      throw errBadRequest(
        `неизвестное действие ТВ: ${JSON.stringify(action)}`,
      );
    }
    return this.push({
      action,
      ...(args && Object.keys(args).length > 0 ? { args } : {}),
    });
  }

  public pushText(text: string): TVCommand {
    if (!text) {
      throw errBadRequest('команда пустая: текст не может быть пустым');
    }
    const runes = Array.from(text);
    const trimmed = runes.length > 512 ? runes.slice(0, 512).join('') : text;
    return this.push({ text: trimmed });
  }

  private push(partial: Omit<TVCommand, 'seq' | 'at'>): TVCommand {
    const now = Date.now();
    this.seq += 1;
    const cmd: TVCommand & { createdMs: number } = {
      seq: this.seq,
      ...partial,
      at: new Date(now).toISOString(),
      createdMs: now,
    };
    this.queue.push(cmd);
    this.prune(now);
    this.notify();
    this.lg?.debug('ТВ: команда в очереди', {
      seq: cmd.seq,
      key: cmd.key,
      action: cmd.action,
      queued: this.queue.length,
    });
    return stripMeta(cmd);
  }

  private prune(now = Date.now()): void {
    const cutoff = now - this.ttlMs;
    this.queue = this.queue.filter((cmd) => cmd.createdMs >= cutoff);
    if (this.queue.length > this.maxQueue) {
      this.queue = this.queue.slice(-this.maxQueue);
    }
  }

  private since(cursor: number, now = Date.now()): TVCommand[] {
    const safeSince = cursor < 0 ? 0 : cursor;
    const cutoff = now - this.ttlMs;
    return this.queue
      .filter((cmd) => cmd.seq > safeSince && cmd.createdMs >= cutoff)
      .map(stripMeta);
  }

  private notify(): void {
    for (const wake of this.waiters) {
      wake();
    }
    this.waiters.clear();
  }

  public wait(since: number, timeoutMs = 30000, signal?: AbortSignal): Promise<TVCommand[]> {
    const immediate = this.since(since);
    if (immediate.length > 0) {
      return Promise.resolve(immediate);
    }
    if (signal?.aborted) {
      return Promise.resolve([]);
    }
    const waitMs = Math.max(100, Math.min(60000, timeoutMs));

    return new Promise((resolve) => {
      let settled = false;
      const cleanup = () => {
        if (settled) {
          return;
        }
        settled = true;
        clearTimeout(timer);
        this.waiters.delete(onChange);
        this.closeWaiters.delete(onAbort);
        signal?.removeEventListener('abort', onAbort);
      };

      const onChange = () => {
        const items = this.since(since);
        if (items.length > 0) {
          cleanup();
          resolve(items);
        }
      };

      const onAbort = () => {
        cleanup();
        resolve([]);
      };

      const timer = setTimeout(() => {
        cleanup();
        resolve([]);
      }, waitMs);

      this.waiters.add(onChange);
      this.closeWaiters.add(onAbort);
      signal?.addEventListener('abort', onAbort, { once: true });
    });
  }

  public setState(nextState: TVState): TVState {
    const now = Date.now();
    this.state = nextState;
    this.hasState = true;
    this.lastStateMs = now;
    this.lastStateISO = new Date(now).toISOString();
    return nextState;
  }

  public getState(): {
    has: boolean;
    stale: boolean;
    ageMs: number;
    state: TVState;
    updated: string;
  } {
    if (!this.hasState) {
      return {
        has: false,
        stale: true,
        ageMs: 0,
        state: structuredClone(DEFAULT_TV_STATE),
        updated: '0001-01-01T00:00:00Z',
      };
    }
    const ageMs = Math.max(0, Date.now() - this.lastStateMs);
    return {
      has: true,
      stale: ageMs > STALE_AFTER_MS,
      ageMs,
      state: this.state,
      updated: this.lastStateISO,
    };
  }
}

function stripMeta(cmd: TVCommand & { createdMs: number }): TVCommand {
  const { createdMs: _ignored, ...rest } = cmd;
  return rest;
}

function isObj(v: unknown): v is Record<string, unknown> {
  return Boolean(v) && typeof v === 'object' && !Array.isArray(v);
}

function str(v: unknown): string {
  return typeof v === 'string' ? v : v === undefined || v === null ? '' : String(v);
}

function num(v: unknown): number {
  const n = Number(v);
  return Number.isFinite(n) ? n : 0;
}
