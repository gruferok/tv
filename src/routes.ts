import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import express, { type NextFunction, type Request, type Response, type Router } from 'express';
import { APP_VERSION, type ConfigManager } from './config.js';
import type { JobManager } from './jobs.js';
import { formatErrorDetails, redactValue, type Logger } from './logger.js';
import { MediaStore, SESSION_ID_RE } from './store.js';
import { validateTVStatePayload, type TVLinkHub } from './tvlink.js';
import {
  ApiError,
  ErrorCode,
  errAuthFailed,
  errBadRequest,
  errInternal,
  errNotFound,
  errNotImplemented,
  errUpstreamDown,
} from './types.js';

export interface AppDeps {
  cfg: ConfigManager;
  log: Logger;
  jobs: JobManager;
  store: MediaStore;
  link: TVLinkHub;
  startedAt: number;
  metrics: {
    requests: number;
    errors5xx: number;
  };
}

const MEDIA_PREFIXES = [
  '/api/v1/hls/',
  '/api/v1/subs/',
  '/api/v1/art/',
  '/api/v1/file/',
  '/hls/',
  '/subs/',
  '/art/',
  '/file/',
];
const ALLOWED_TORRENT_ADD_KEYS = new Set(['magnet', 'title', 'saveToDb']);

function isMediaPath(reqPath: string): boolean {
  return (
    reqPath === '/files/download' ||
    reqPath === '/api/v1/files/download' ||
    MEDIA_PREFIXES.some((prefix) => reqPath.startsWith(prefix))
  );
}

function remoteHost(req: Request): string {
  const raw = req.ip || req.socket.remoteAddress || '';
  return raw.startsWith('::ffff:') ? raw.slice(7) : raw;
}

function isPrivateOrLocalIp(host: string): boolean {
  if (!host || host === '::1' || host === '127.0.0.1' || host === 'localhost') {
    return true;
  }
  if (host.startsWith('10.') || host.startsWith('192.168.') || host.startsWith('169.254.')) {
    return true;
  }
  const m = /^172\.(\d+)\./.exec(host);
  if (m) {
    const second = Number(m[1]);
    if (second >= 16 && second <= 31) {
      return true;
    }
  }
  return host.startsWith('fc') || host.startsWith('fd') || host.startsWith('fe80:');
}

function constantTimeEquals(a: string, b: string): boolean {
  const bufA = Buffer.from(a, 'utf8');
  const bufB = Buffer.from(b, 'utf8');
  if (bufA.length !== bufB.length) {
    return false;
  }
  return crypto.timingSafeEqual(bufA, bufB);
}

function extractToken(req: Request): string {
  const auth = req.get('authorization') || '';
  if (auth.toLowerCase().startsWith('bearer ')) {
    return auth.slice(7).trim();
  }
  if ((req.method === 'GET' || req.method === 'HEAD') && isMediaPath(req.path)) {
    const q = req.query.token;
    return typeof q === 'string' ? q.trim() : '';
  }
  return '';
}

function sendJson(res: Response, status: number, payload: unknown): void {
  res.setHeader('Cache-Control', 'no-store');
  res.status(status).json(payload);
}

function parseIntParam(raw: unknown, def: number, min: number, max: number): number {
  if (raw === undefined || raw === null || raw === '') {
    return def;
  }
  const str = String(raw).trim();
  if (!/^\d+$/.test(str)) {
    return def;
  }
  const n = Number(str);
  if (!Number.isSafeInteger(n)) {
    return max;
  }
  return Math.max(min, Math.min(max, n));
}

function parseSinceParam(raw: unknown): number {
  if (raw === undefined || raw === null || raw === '') {
    return 0;
  }
  const str = String(raw).trim();
  if (!/^-?\d+$/.test(str)) {
    throw errBadRequest(`параметр since должен быть целым числом (получено ${JSON.stringify(str)})`);
  }
  const n = Number(str);
  if (!Number.isSafeInteger(n)) {
    throw errBadRequest('параметр since вне допустимого диапазона');
  }
  if (n < 0) {
    throw errBadRequest('параметр since не может быть отрицательным');
  }
  return n;
}

const LOGGED_CLIENT_ERR_PREFIXES = ['/files', '/file', '/play', '/library', '/torrents', '/config'];

function sanitizeQueryForLog(query: Request['query']): Record<string, unknown> | undefined {
  if (!query || typeof query !== 'object') {
    return undefined;
  }
  const entries = Object.entries(query as Record<string, unknown>);
  if (entries.length === 0) {
    return undefined;
  }
  const clean: Record<string, unknown> = {};
  for (const [k, v] of entries) {
    clean[k] = v;
  }
  return redactValue(clean) as Record<string, unknown>;
}

function summarizeBodyForLog(req: Request): unknown {
  if (!req.body || typeof req.body !== 'object') {
    return undefined;
  }
  return redactValue(req.body);
}

function shouldWarnClientError(reqPath: string, status: number): boolean {
  if (status < 400 || status >= 500) {
    return false;
  }
  if (status === 401) {
    return false;
  }
  return LOGGED_CLIENT_ERR_PREFIXES.some((prefix) => reqPath.startsWith(prefix));
}

function sendError(res: Response, deps: AppDeps, req: Request, err: unknown): void {
  const apiErr =
    err instanceof ApiError
      ? err
      : errInternal(err);

  const reqId = typeof res.locals?.reqId === 'string' ? res.locals.reqId : undefined;
  const fullPath = (req.originalUrl || req.path || '').split('?')[0];
  const query = sanitizeQueryForLog(req.query);
  const client = remoteHost(req);

  if (apiErr.status >= 500) {
    deps.metrics.errors5xx += 1;
    deps.log.error('ошибка обработчика API', {
      ...(reqId ? { reqId } : {}),
      method: req.method,
      path: fullPath,
      client,
      status: apiErr.status,
      code: apiErr.code,
      message: apiErr.message,
      ...(query ? { query } : {}),
      ...(req.body && typeof req.body === 'object' ? { body: summarizeBodyForLog(req) } : {}),
      ...(apiErr.details ? { details: apiErr.details } : {}),
      error: formatErrorDetails(err),
    });
  } else if (shouldWarnClientError(req.path || fullPath, apiErr.status)) {
    deps.log.warn('ошибка запроса API', {
      ...(reqId ? { reqId } : {}),
      method: req.method,
      path: fullPath,
      client,
      status: apiErr.status,
      code: apiErr.code,
      message: apiErr.message,
      ...(query ? { query } : {}),
      ...(req.body && typeof req.body === 'object' ? { body: summarizeBodyForLog(req) } : {}),
      ...(apiErr.details ? { details: apiErr.details } : {}),
    });
  }

  sendJson(res, apiErr.status, {
    error: {
      code: apiErr.code,
      message: apiErr.message,
      ...(apiErr.details ? { details: apiErr.details } : {}),
    },
  });
}

export function createApiRouter(deps: AppDeps): Router {
  const router = express.Router();

  // API auth middleware
  router.use((req: Request, res: Response, next: NextFunction) => {
    const snap = deps.cfg.snapshot();
    if (snap.auth.allowLanOnly && !isPrivateOrLocalIp(remoteHost(req))) {
      sendError(
        res,
        deps,
        req,
        errAuthFailed('доступ разрешён только из локальной сети (auth.allowLanOnly)'),
      );
      return;
    }

    // Health and POST /client-log are explicitly unauthenticated
    if (req.path === '/health' || (req.method === 'POST' && req.path === '/client-log')) {
      next();
      return;
    }

    if (!deps.cfg.authRequired()) {
      next();
      return;
    }

    const want = deps.cfg.token();
    if (!want) {
      sendError(res, deps, req, errAuthFailed('токен не настроен на сервере'));
      return;
    }

    const got = extractToken(req);
    if (!got || !constantTimeEquals(got, want)) {
      sendError(res, deps, req, errAuthFailed('неверный или отсутствующий токен'));
      return;
    }
    next();
  });

  // ---- Service & Meta ----

  router.get('/health', (_req, res) => {
    const snap = deps.cfg.snapshot();
    const profile = deps.cfg.tvProfile();
    sendJson(res, 200, {
      orc: 'ok',
      torrserver: 'ok',
      core: snap.core.enabled ? 'unknown' : 'disabled',
      dns: snap.dns.enabled ? 'unknown' : 'disabled',
      version: APP_VERSION,
      net: {
        link_mbps: profile.maxLinkMbps,
        forwarding: 'unknown',
        lan_if: '',
      },
      uptime_sec: Math.floor((Date.now() - deps.startedAt) / 1000),
    });
  });

  router.get('/tv-profile', (_req, res) => {
    sendJson(res, 200, deps.cfg.tvProfile());
  });

  router.get('/meta/schema', (_req, res) => {
    const snap = deps.cfg.snapshot();
    sendJson(res, 200, {
      apiVersion: 'v1',
      orcVersion: APP_VERSION,
      authDisabled: !deps.cfg.authRequired(),
      errorCodes: Object.values(ErrorCode),
      playbackModes: ['direct', 'remux', 'transcode'],
      jobStates: ['queued', 'running', 'done', 'failed', 'cancelled'],
      ports: {
        api: snap.http.apiPort,
        hls: snap.http.hlsPort,
        files: snap.http.filesPort,
        dns: snap.dns.port,
      },
    });
  });

  router.get('/jobs/:id', (req, res) => {
    const id = String(req.params.id || '');
    const job = deps.jobs.get(id);
    if (!job) {
      throw errNotFound(`задача ${id}`);
    }
    sendJson(res, 200, job);
  });

  router.get('/config', (_req, res) => {
    sendJson(res, 200, deps.cfg.masked());
  });

  router.put('/config', (req, res) => {
    if (!req.body || typeof req.body !== 'object' || Array.isArray(req.body)) {
      throw errBadRequest('ожидается JSON-объект настроек');
    }
    const result = deps.cfg.update(req.body as Record<string, unknown>);
    deps.log.setLevel(deps.cfg.snapshot().log.level);
    if (result.filesChanged) {
      const revoked = deps.store.revokeSessionsOutsideRoots();
      if (revoked > 0) {
        deps.log.warn('остановлены активные сессии вне новых files.roots', { revoked });
      }
    }
    deps.log.info('конфиг обновлён через API', {
      roots: deps.cfg.snapshot().files.roots,
      budgetMbps: deps.cfg.tvProfile().video.maxBitrateMbps,
    });
    sendJson(res, 200, deps.cfg.masked());
  });

  router.post('/auth/token/rotate', (_req, res) => {
    const token = deps.cfg.rotateToken();
    deps.log.warn('токен доступа перегенерирован через веб-панель');
    sendJson(res, 200, {
      token,
      note: 'введите новый токен в настройках приложения на ТВ (Настройки → Сервер → Токен)',
    });
  });

  router.get('/logs', (req, res) => {
    const tail = parseIntParam(req.query.tail, 200, 1, 500);
    const level = typeof req.query.level === 'string' ? req.query.level : undefined;
    sendJson(res, 200, {
      entries: deps.log.recent(tail, level),
      file: deps.log.currentFilePath(),
    });
  });

  router.get('/debug/metrics', (_req, res) => {
    const mem = process.memoryUsage();
    sendJson(res, 200, {
      uptimeSec: Math.floor((Date.now() - deps.startedAt) / 1000),
      requests: deps.metrics.requests,
      errors5xx: deps.metrics.errors5xx,
      goroutines: 0,
      heapAllocMb: Number((mem.heapUsed / (1024 * 1024)).toFixed(2)),
      jobs: deps.jobs.countsByState(),
      sessions: deps.store.activeSessionsCount(),
      budgetMbps: deps.cfg.tvProfile().video.maxBitrateMbps,
    });
  });

  router.post('/debug/bundle', (_req, res) => {
    sendJson(res, 200, {
      version: APP_VERSION,
      platform: process.platform,
      nodeVersion: process.version,
      cwd: process.cwd(),
      logFile: deps.log.currentFilePath(),
      config: deps.cfg.masked(),
      logs: deps.log.recent(200),
      jobs: deps.jobs.list(20),
      sessions: deps.store.listSessions(),
      torrent: { addr: deps.cfg.snapshot().torrserver.addr },
    });
  });

  // ---- Client Log ----

  router.post('/client-log', (req, res) => {
    const body = (req.body && typeof req.body === 'object' ? req.body : {}) as Record<
      string,
      unknown
    >;
    const saved = deps.store.addClientLog(
      {
        stage: typeof body.stage === 'string' ? body.stage : undefined,
        message: typeof body.message === 'string' ? body.message : undefined,
        detail: typeof body.detail === 'string' ? body.detail : undefined,
        version: typeof body.version === 'string' ? body.version : undefined,
        state: typeof body.state === 'string' ? body.state : undefined,
        env: typeof body.env === 'string' ? body.env : undefined,
      },
      remoteHost(req),
    );
    if (!saved.stored) {
      sendJson(res, 202, { stored: false, reason: saved.reason });
      return;
    }
    const entry = saved.entry!;
    if (
      entry.stage === 'fail' ||
      entry.stage?.includes('error') ||
      entry.stage?.includes('failed')
    ) {
      deps.log.warn('сообщение клиента ТВ', {
        stage: entry.stage,
        client: entry.client,
        message: entry.message,
      });
    } else {
      deps.log.info('сообщение клиента ТВ', {
        stage: entry.stage,
        client: entry.client,
        message: entry.message,
      });
    }
    sendJson(res, 202, { stored: true });
  });

  router.get('/client-log', (_req, res) => {
    sendJson(res, 200, deps.store.getClientLogs());
  });

  router.get('/ws/events', (_req, res) => {
    sendJson(res, 200, {
      events: [],
      note: 'живых событий нет; журнал клиента ТВ — /api/v1/client-log',
    });
  });

  // ---- Library, Files, Home ----

  router.get('/home', (_req, res) => {
    sendJson(res, 200, deps.store.buildHome());
  });

  router.get('/files', async (req, res, next) => {
    const reqId = typeof res.locals?.reqId === 'string' ? res.locals.reqId : undefined;
    try {
      const rawPathParam = Array.isArray(req.query.path) ? req.query.path[0] : req.query.path;
      const reqPath = typeof rawPathParam === 'string' ? rawPathParam : '';
      const sortBy = typeof req.query.sort === 'string' ? req.query.sort : 'name';
      deps.log.debug('GET /api/v1/files запрос', {
        ...(reqId ? { reqId } : {}),
        client: remoteHost(req),
        reqPath: reqPath || '<root>',
        sortBy,
      });
      const resolvedPath = reqPath.trim() ? deps.store.normalizeBrowsePath(reqPath) : '';
      const entries = await deps.store.listFiles(reqPath, sortBy);
      const snapFiles = deps.cfg.snapshot().files;
      const parent = deps.store.resolveParentPath(reqPath);
      const isFile =
        Boolean(resolvedPath) &&
        entries.length === 1 &&
        entries[0].type === 'file' &&
        entries[0].path === resolvedPath;
      deps.log.info('GET /api/v1/files ответ', {
        ...(reqId ? { reqId } : {}),
        resolvedPath: resolvedPath || '<root>',
        parent,
        isFile,
        entriesCount: entries.length,
      });
      sendJson(res, 200, {
        path: resolvedPath,
        ...(isFile ? { isFile: true, file: entries[0] } : {}),
        parent,
        roots: snapFiles.roots,
        restrictToRoots: snapFiles.restrictToRoots,
        entries,
      });
    } catch (err) {
      next(err);
    }
  });

  router.post('/library/scan', (req, res) => {
    const body = (req.body && typeof req.body === 'object' ? req.body : {}) as Record<
      string,
      unknown
    >;
    const roots = Array.isArray(body.roots)
      ? body.roots.filter((x): x is string => typeof x === 'string' && x.trim().length > 0)
      : [];
    const mode = typeof body.mode === 'string' && body.mode ? body.mode : 'incremental';

    for (const root of roots) {
      if (!deps.store.isPathAllowed(root)) {
        throw errBadRequest(`корень ${JSON.stringify(root)} вне разрешённых (config.files.roots)`);
      }
    }
    const dedupeRoots = (roots.length > 0 ? roots : deps.cfg.snapshot().files.roots)
      .slice()
      .sort()
      .join('|');
    const jobId = deps.jobs.submit(
      'library_scan',
      (rep) => deps.store.scanRoots(roots, mode, rep),
      `${mode}:${dedupeRoots}`,
    );
    sendJson(res, 202, { jobId });
  });

  router.get('/continue', (req, res) => {
    const limit = parseIntParam(req.query.limit, 20, 1, 100);
    sendJson(res, 200, { items: deps.store.listContinue(limit) });
  });

  router.get('/history', (req, res) => {
    const limit = parseIntParam(req.query.limit, 50, 1, 200);
    sendJson(res, 200, { items: deps.store.listHistory(limit) });
  });

  router.get('/favorites', (_req, res) => {
    sendJson(res, 200, { items: deps.store.getFavorites() });
  });

  router.post('/favorites', (req, res) => {
    const body = (req.body && typeof req.body === 'object' ? req.body : {}) as Record<
      string,
      unknown
    >;
    const mediaId = typeof body.mediaId === 'string' ? body.mediaId.trim() : '';
    if (!mediaId) {
      throw errBadRequest('нужно поле mediaId');
    }
    deps.store.setFavorite(mediaId, Boolean(body.on));
    res.status(204).end();
  });

  // ---- Torrents ----

  router.get('/torrents', (_req, res) => {
    sendJson(res, 200, deps.store.listTorrents());
  });

  router.post('/torrents', (req, res) => {
    if (!req.body || typeof req.body !== 'object' || Array.isArray(req.body)) {
      throw errBadRequest('ожидается JSON-объект');
    }
    const body = req.body as Record<string, unknown>;
    for (const key of Object.keys(body)) {
      if (!ALLOWED_TORRENT_ADD_KEYS.has(key)) {
        throw errBadRequest(`неизвестное поле: ${key}`);
      }
    }
    const magnet = typeof body.magnet === 'string' ? body.magnet.trim() : '';
    if (!magnet) {
      throw errBadRequest('ожидается поле magnet с magnet-ссылкой');
    }
    const title = typeof body.title === 'string' ? body.title : undefined;
    const { torrent, created } = deps.store.addTorrent(magnet, title);
    deps.log.info('раздача добавлена', { hash: torrent.hash, title: torrent.title });
    sendJson(res, created ? 201 : 200, {
      hash: torrent.hash,
      title: torrent.title,
      state: torrent.state,
      progress: torrent.progress,
      files: torrent.files.length,
      ready: torrent.files.length > 0,
    });
  });

  router.get('/torrents/:hash', (req, res) => {
    sendJson(res, 200, deps.store.getTorrent(String(req.params.hash || '')));
  });

  router.post('/torrents/:hash/preload', (req, res) => {
    const hash = String(req.params.hash || '');
    const t = deps.store.preloadTorrent(hash);
    const body = (req.body && typeof req.body === 'object' ? req.body : {}) as Record<
      string,
      unknown
    >;
    const rawFileId = body.fileId !== undefined ? Number(body.fileId) : 0;
    if (!Number.isFinite(rawFileId) || rawFileId < 0) {
      throw errBadRequest('параметр fileId должен быть неотрицательным числом');
    }
    const fileId = Math.floor(rawFileId);
    sendJson(res, 202, { hash: t.hash, fileId, preloading: true });
  });

  router.delete('/torrents/:hash', (req, res) => {
    const hash = String(req.params.hash || '');
    deps.store.removeTorrent(hash);
    deps.log.info('раздача удалена', { hash: hash.toLowerCase() });
    res.status(204).end();
  });

  router.post('/torrents/upload', (_req, _res) => {
    throw errNotImplemented('загрузка .torrent-файлов в веб-версии');
  });

  // ---- Playback & Streaming ----

  router.post('/play', (req, res) => {
    const reqId = typeof res.locals?.reqId === 'string' ? res.locals.reqId : undefined;
    const body = (req.body && typeof req.body === 'object' ? req.body : {}) as Record<
      string,
      unknown
    >;
    const source =
      body.source && typeof body.source === 'object'
        ? (body.source as Record<string, unknown>)
        : null;
    if (!source || typeof source.type !== 'string') {
      throw errBadRequest('нужен объект source с полем type (file|torrent)');
    }
    const hostHeader = req.get('host') || `127.0.0.1:${deps.cfg.snapshot().http.apiPort}`;
    const authQuery = deps.cfg.authRequired()
      ? `?token=${encodeURIComponent(deps.cfg.token())}`
      : '';

    deps.log.info('POST /api/v1/play запрос', {
      ...(reqId ? { reqId } : {}),
      client: remoteHost(req),
      source: redactValue(source),
      startPositionSec: typeof body.startPositionSec === 'number' ? body.startPositionSec : undefined,
    });

    const result = deps.store.startPlay(
      {
        type: source.type,
        id: typeof source.id === 'string' ? source.id : undefined,
        path: typeof source.path === 'string' ? source.path : undefined,
        hash: typeof source.hash === 'string' ? source.hash : undefined,
        fileId: typeof source.fileId === 'number' ? source.fileId : undefined,
      },
      {
        host: hostHeader,
        authQuery,
        audioTrack: typeof body.audioTrack === 'number' ? body.audioTrack : undefined,
        subsTrack: typeof body.subsTrack === 'string' ? body.subsTrack : undefined,
        startPositionSec:
          typeof body.startPositionSec === 'number' ? body.startPositionSec : undefined,
      },
    );
    deps.log.info('сессия воспроизведения запущена', {
      ...(reqId ? { reqId } : {}),
      session: result.session,
      mode: result.mode,
      stream: result.stream,
    });
    sendJson(res, 200, result);
  });

  router.post('/progress', (req, res) => {
    const body = (req.body && typeof req.body === 'object' ? req.body : {}) as Record<
      string,
      unknown
    >;
    const items = Array.isArray(body.items) ? body.items : [];
    if (items.length > 500) {
      throw errBadRequest(`слишком большой батч: ${items.length} (максимум 500)`);
    }
    const normalized = items
      .filter((x): x is Record<string, unknown> => Boolean(x && typeof x === 'object'))
      .map((x) => {
        const pos = Number(x.positionSec);
        const dur = x.durationSec !== undefined ? Number(x.durationSec) : NaN;
        return {
          session: typeof x.session === 'string' ? x.session : '',
          positionSec: Number.isFinite(pos) ? pos : 0,
          durationSec: Number.isFinite(dur) ? dur : undefined,
          state: typeof x.state === 'string' ? x.state : undefined,
        };
      });
    const saved = deps.store.saveProgressBatch(normalized);
    sendJson(res, 200, { saved });
  });

  router.post('/play/:session/heartbeat', (req, res) => {
    const sessionId = String(req.params.session || '');
    if (!SESSION_ID_RE.test(sessionId)) {
      throw errBadRequest('некорректный идентификатор сессии');
    }
    const body = (req.body && typeof req.body === 'object' ? req.body : {}) as Record<
      string,
      unknown
    >;
    const decision = deps.store.heartbeat(sessionId, {
      positionSec: typeof body.positionSec === 'number' ? body.positionSec : undefined,
      bufferedSec: typeof body.bufferedSec === 'number' ? body.bufferedSec : undefined,
      droppedFrames: typeof body.droppedFrames === 'number' ? body.droppedFrames : undefined,
      state: typeof body.state === 'string' ? body.state : undefined,
    });
    sendJson(res, 200, decision);
  });

  router.post('/play/:session/stop', (req, res) => {
    const sessionId = String(req.params.session || '');
    if (!SESSION_ID_RE.test(sessionId)) {
      throw errBadRequest('некорректный идентификатор сессии');
    }
    const body = (req.body && typeof req.body === 'object' ? req.body : {}) as Record<
      string,
      unknown
    >;
    deps.store.stopPlay(
      sessionId,
      typeof body.positionSec === 'number' ? body.positionSec : undefined,
    );
    res.status(204).end();
  });

  router.post('/play/:session/error', (req, res) => {
    const sessionId = String(req.params.session || '');
    if (!SESSION_ID_RE.test(sessionId)) {
      throw errBadRequest('некорректный идентификатор сессии');
    }
    const body = (req.body && typeof req.body === 'object' ? req.body : {}) as Record<
      string,
      unknown
    >;
    deps.store.recordPlayError(
      sessionId,
      typeof body.code === 'string' ? body.code : 'UNKNOWN',
      typeof body.message === 'string' ? body.message : '',
    );
    deps.log.warn('ошибка плеера на ТВ', {
      session: sessionId,
      code: body.code,
      msg: typeof body.message === 'string' ? body.message : '',
    });
    sendJson(res, 202, { accepted: true });
  });

  const sendRangedFile = (
    req: Request,
    res: Response,
    next: NextFunction,
    filePath: string,
    size: number,
    mimeType: string,
  ) => {
    const range = req.get('range');
    res.setHeader('Accept-Ranges', 'bytes');
    res.setHeader('Content-Type', mimeType);

    const pipeFile = (opts?: { start: number; end: number }) => {
      if (req.method === 'HEAD') {
        res.end();
        return;
      }
      const stream = fs.createReadStream(filePath, opts);
      stream.on('error', (err) => {
        deps.log.error('ошибка чтения потока файла', {
          reqId: typeof res.locals?.reqId === 'string' ? res.locals.reqId : undefined,
          filePath,
          opts,
          headersSent: res.headersSent,
          error: formatErrorDetails(err),
        });
        if (!res.headersSent) {
          next(err);
        } else {
          res.destroy(err);
        }
      });
      res.on('close', () => {
        if (!stream.destroyed) {
          stream.destroy();
        }
      });
      stream.pipe(res);
    };

    if (range) {
      const m = /^bytes=(\d*)-(\d*)$/.exec(range.trim());
      if (!m || size === 0) {
        res.status(416).setHeader('Content-Range', `bytes */${size}`).end();
        return;
      }
      const start = m[1] ? Number(m[1]) : 0;
      const end = m[2] ? Math.min(size - 1, Number(m[2])) : size - 1;
      if (!Number.isFinite(start) || !Number.isFinite(end) || start > end || start >= size) {
        res.status(416).setHeader('Content-Range', `bytes */${size}`).end();
        return;
      }
      res.status(206);
      res.setHeader('Content-Range', `bytes ${start}-${end}/${size}`);
      res.setHeader('Content-Length', String(end - start + 1));
      pipeFile({ start, end });
      return;
    }

    res.status(200);
    res.setHeader('Content-Length', String(size));
    pipeFile();
  };

  const handleFileRequest = (req: Request, res: Response, next: NextFunction) => {
    const id = String(req.params.id || '');
    const { filePath, size, mimeType } = deps.store.getStreamableFile(id);
    deps.log.info('отдача медиафайла по id', {
      reqId: typeof res.locals?.reqId === 'string' ? res.locals.reqId : undefined,
      method: req.method,
      sourceId: id,
      filePath,
      size,
      range: req.get('range') || '',
      client: remoteHost(req),
    });
    sendRangedFile(req, res, next, filePath, size, mimeType);
  };

  const handleFileDownload = (req: Request, res: Response, next: NextFunction) => {
    const rawPathParam = Array.isArray(req.query.path) ? req.query.path[0] : req.query.path;
    const rawPath = typeof rawPathParam === 'string' ? rawPathParam : '';
    if (!rawPath.trim()) {
      throw errBadRequest('нужно указать параметр path');
    }
    const { filePath, fileName, size, mimeType } = deps.store.getDownloadableFile(rawPath);
    deps.log.info('скачивание файла по пути', {
      reqId: typeof res.locals?.reqId === 'string' ? res.locals.reqId : undefined,
      method: req.method,
      filePath,
      size,
      inline: req.query.inline === '1',
      range: req.get('range') || '',
      client: remoteHost(req),
    });
    const disposition = req.query.inline === '1' ? 'inline' : 'attachment';
    const safeAscii = fileName.replace(/["\\\r\n]/g, '_');
    res.setHeader(
      'Content-Disposition',
      `${disposition}; filename="${safeAscii}"; filename*=UTF-8''${encodeURIComponent(fileName)}`,
    );
    sendRangedFile(req, res, next, filePath, size, mimeType);
  };

  router.head('/file/:id', handleFileRequest);
  router.get('/file/:id', handleFileRequest);
  router.head('/files/download', handleFileDownload);
  router.get('/files/download', handleFileDownload);

  router.get('/hls/:session/{*file}', (_req, _res) => {
    throw errNotImplemented('HLS-транскодирование (требуется ffmpeg/TorrServer)');
  });

  router.get('/subs/:session/:lang', (_req, _res) => {
    throw errNotImplemented('субтитры');
  });

  router.get('/art/:name', (_req, _res) => {
    throw errNotFound('постер');
  });

  // ---- TV Link & Remote ----

  router.get('/tv/state', (_req, res) => {
    sendJson(res, 200, deps.link.getState());
  });

  router.post('/tv/state', (req, res) => {
    const saved = deps.link.setState(validateTVStatePayload(req.body));
    sendJson(res, 200, { ok: true, updatedAt: saved.updatedAt });
  });

  router.get('/tv/commands', async (req, res, next) => {
    try {
      const since = parseSinceParam(req.query.since);
      const waitSec = deps.cfg.snapshot().tvlink.longPollSec;
      const ac = new AbortController();
      res.on('close', () => {
        if (!res.writableEnded) {
          ac.abort();
        }
      });
      const commands = await deps.link.wait(since, waitSec * 1000, ac.signal);
      if (ac.signal.aborted || res.writableEnded) {
        return;
      }
      const seq = commands.reduce((max, c) => (c.seq > max ? c.seq : max), 0);
      sendJson(res, 200, {
        commands,
        seq,
        head: deps.link.currentSeq(),
        epoch: deps.link.epoch(),
      });
    } catch (err) {
      next(err);
    }
  });

  router.post('/tv/commands', (req, res) => {
    if (!req.body || typeof req.body !== 'object' || Array.isArray(req.body)) {
      throw errBadRequest('команда должна быть JSON-объектом');
    }
    const body = req.body as Record<string, unknown>;
    const key = typeof body.key === 'string' ? body.key : '';
    const action = typeof body.action === 'string' ? body.action : '';
    const text = typeof body.text === 'string' ? body.text : '';
    const holdMs = typeof body.holdMs === 'number' ? body.holdMs : 0;
    const args =
      body.args && typeof body.args === 'object' && !Array.isArray(body.args)
        ? (body.args as Record<string, unknown>)
        : undefined;

    let cmd;
    if (text) {
      cmd = deps.link.pushText(text);
    } else if (key && action) {
      throw errBadRequest('указывайте либо key (клавиша), либо action (действие), не оба');
    } else if (key) {
      cmd = deps.link.pushKey(key, holdMs);
    } else if (action) {
      cmd = deps.link.pushAction(action, args);
    } else {
      throw errBadRequest('команда пустая: нужен key, action или text');
    }
    sendJson(res, 200, { seq: cmd.seq });
  });

  const tvUnavailableHandler = (hint: string) => {
    const ip = deps.cfg.snapshot().tv.ip;
    if (!ip) {
      throw errUpstreamDown('ТВ не описан в конфиге: укажите tv.ip (ORC_TV_IP)', { hint });
    }
    throw errUpstreamDown(`прямое WS-управление ТВ (${ip}) недоступно из облачного окружения`, {
      hint,
    });
  };

  router.post('/tv/remote/key', (req, res) => {
    const body = (req.body && typeof req.body === 'object' ? req.body : {}) as Record<
      string,
      unknown
    >;
    if (!body.key || typeof body.key !== 'string') {
      throw errBadRequest('не указан ключ ТВ (например KEY_VOLUP)');
    }
    const times = Number(body.times ?? 1);
    if (!Number.isFinite(times) || times < 0 || times > 20) {
      throw errBadRequest('times должен быть от 0 до 20');
    }
    tvUnavailableHandler('WS-remote доступен только в локальной сети ПК ↔ Samsung TV');
    res.end();
  });

  router.post('/tv/remote/app', (req, res) => {
    const body = (req.body && typeof req.body === 'object' ? req.body : {}) as Record<
      string,
      unknown
    >;
    if (!body.appId || typeof body.appId !== 'string' || !body.appId.trim()) {
      throw errBadRequest('не указан appId');
    }
    tvUnavailableHandler('WS-remote доступен только в локальной сети ПК ↔ Samsung TV');
    res.end();
  });

  router.post('/tv/remote/browser', (req, res) => {
    const body = (req.body && typeof req.body === 'object' ? req.body : {}) as Record<
      string,
      unknown
    >;
    if (!body.url || typeof body.url !== 'string' || !body.url.trim()) {
      throw errBadRequest('не указан url');
    }
    tvUnavailableHandler('WS-remote доступен только в локальной сети ПК ↔ Samsung TV');
    res.end();
  });

  router.post('/tv/power', (req, res) => {
    const body = (req.body && typeof req.body === 'object' ? req.body : {}) as Record<
      string,
      unknown
    >;
    if (body.state !== 'on' && body.state !== 'off') {
      throw errBadRequest('state: ожидается on или off');
    }
    tvUnavailableHandler('Wake-on-LAN / KEY_POWER доступен только в локальной сети');
    res.end();
  });

  router.get('/tv/info', (_req, _res) => {
    tvUnavailableHandler('Device info ТВ доступен только в локальной сети');
  });

  // ---- Sprint 4 / 6 / 9 Honest 501 Stubs ----

  router.get('/catalog/:kind', () => {
    throw errNotImplemented('каталог TMDB (Sprint 4)');
  });
  router.get('/search', () => {
    throw errNotImplemented('поиск (Sprint 4)');
  });
  router.get('/net/status', () => {
    throw errNotImplemented('сетевой контур (Sprint 6)');
  });
  router.get('/net/rules', () => {
    throw errNotImplemented('сетевой контур (Sprint 6)');
  });
  router.put('/net/rules', () => {
    throw errNotImplemented('сетевой контур (Sprint 6)');
  });
  router.get('/net/rules/presets', () => {
    throw errNotImplemented('сетевой контур (Sprint 6)');
  });
  router.post('/net/check', () => {
    throw errNotImplemented('сетевой контур (Sprint 6)');
  });
  router.get('/net/whoami', () => {
    throw errNotImplemented('сетевой контур (Sprint 6)');
  });
  router.get('/net/connections', () => {
    throw errNotImplemented('сетевой контур (Sprint 6)');
  });
  router.post('/net/forwarding', () => {
    throw errNotImplemented('сетевой контур (Sprint 6)');
  });
  router.post('/browser/open', () => {
    throw errNotImplemented('фоновый браузер (Sprint 9)');
  });
  router.get('/browser/:id', () => {
    throw errNotImplemented('фоновый браузер (Sprint 9)');
  });
  router.delete('/browser/:id', () => {
    throw errNotImplemented('фоновый браузер (Sprint 9)');
  });
  router.post('/browser/:id/input', () => {
    throw errNotImplemented('фоновый браузер (Sprint 9)');
  });
  router.post('/browser/:id/window', () => {
    throw errNotImplemented('фоновый браузер (Sprint 9)');
  });
  router.post('/browser/:id/reload-extensions', () => {
    throw errNotImplemented('фоновый браузер (Sprint 9)');
  });

  // Fallback 404 inside /api/v1/*
  router.use((req, res) => {
    sendError(res, deps, req, errNotFound(`эндпоинт ${req.originalUrl.split('?')[0]}`));
  });

  return router;
}

export function createApiErrorMiddleware(deps: AppDeps) {
  return (err: unknown, req: Request, res: Response, next: NextFunction): void => {
    if (res.headersSent) {
      next(err);
      return;
    }
    if (err instanceof SyntaxError && 'body' in err) {
      sendError(res, deps, req, errBadRequest(`некорректный JSON: ${err.message}`));
      return;
    }
    if (
      err &&
      typeof err === 'object' &&
      'type' in err &&
      (err as { type?: string }).type === 'entity.too.large'
    ) {
      sendError(
        res,
        deps,
        req,
        new ApiError(413, ErrorCode.BAD_REQUEST, 'тело запроса превышает допустимый размер'),
      );
      return;
    }
    sendError(res, deps, req, err);
  };
}
