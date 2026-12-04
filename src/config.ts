import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import type { TVProfile } from './types.js';
import { errBadRequest } from './types.js';
import type { LogLevel } from './logger.js';

export const APP_VERSION = '0.4.2-node';

export interface OrcConfig {
  version: number;
  http: {
    bind: string;
    apiPort: number;
    hlsPort: number;
    filesPort: number;
  };
  dns: {
    enabled: boolean;
    port: number;
  };
  core: {
    enabled: boolean;
  };
  files: {
    roots: string[];
    restrictToRoots: boolean;
    extensions: string[];
    excludeGlobs: string[];
  };
  catalog: {
    language: string;
    posterWidth: number;
    cacheDir: string;
    tmdbKey: string;
  };
  search: {
    indexers: string[];
  };
  torrserver: {
    addr: string;
    cacheSizeMb: number;
    diskCacheMb: number;
    preloadPercent: number;
    disableUpload: boolean;
  };
  ffmpeg: {
    maxConcurrent: number;
  };
  playback: {
    linkBudgetPercent: number;
    playTimeoutSec: number;
    hlsCacheSegments: number;
    segmentSec: number;
  };
  jobs: {
    maxConcurrent: number;
  };
  log: {
    level: LogLevel;
    dir: string;
    keepDays: number;
    connectionsLog: boolean;
  };
  tvlink: {
    longPollSec: number;
    ttlSec: number;
    maxQueue: number;
  };
  tv: {
    ip: string;
    mac: string;
    maxLinkMbps: number;
  };
  auth: {
    disabled: boolean;
    token: string;
    allowLanOnly: boolean;
  };
}

const VALID_LOG_LEVELS = new Set<LogLevel>(['debug', 'info', 'warn', 'error']);

export class ConfigManager {
  private cfg: OrcConfig;
  private readonly persistPath: string | null;

  constructor(env: NodeJS.ProcessEnv = process.env) {
    const port = parsePort(env.PORT || env.ORC_API_PORT, 3000);
    const token = (env.ORC_AUTH_TOKEN || '').trim();
    const disabled =
      env.ORC_AUTH_DISABLED === 'false'
        ? false
        : env.ORC_AUTH_DISABLED === 'true'
          ? true
          : token === '';
    const allowLanOnly = env.ORC_ALLOW_LAN_ONLY === 'true';
    const restrictToRoots = env.ORC_RESTRICT_FILES_TO_ROOTS === 'true';
    const initialRoots = (env.ORC_FILES_ROOTS || '')
      .split(',')
      .map((s) => s.trim())
      .filter(Boolean)
      .map((r) => normalizeConfigPath(r));

    const rawCfgPath = (env.ORC_CONFIG_PATH || '').trim();
    this.persistPath =
      rawCfgPath && rawCfgPath.toLowerCase() !== 'none' ? path.resolve(rawCfgPath) : null;

    const rawLogDir = (env.ORC_LOG_DIR || '').trim();
    const envLogDir = rawLogDir || 'logs';
    const rawLogLevel = (env.ORC_LOG_LEVEL || '').trim().toLowerCase() as LogLevel;
    const hasEnvLogLevel = VALID_LOG_LEVELS.has(rawLogLevel);

    this.cfg = {
      version: 1,
      http: {
        bind: '0.0.0.0',
        apiPort: port,
        hlsPort: port,
        filesPort: port,
      },
      dns: {
        enabled: false,
        port: 53,
      },
      core: {
        enabled: false,
      },
      files: {
        roots: initialRoots,
        restrictToRoots,
        extensions: [
          '.mkv',
          '.mp4',
          '.avi',
          '.ts',
          '.m4v',
          '.mov',
          '.webm',
          '.mpg',
          '.mpeg',
          '.m2ts',
          '.mts',
          '.wmv',
          '.flv',
          '.vob',
          '.3gp',
        ],
        excludeGlobs: ['.*', '@eaDir', '$RECYCLE.BIN', 'System Volume Information'],
      },
      catalog: {
        language: 'ru-RU',
        posterWidth: 342,
        cacheDir: 'data/posters',
        tmdbKey: (env.TMDB_API_KEY || '').trim(),
      },
      search: {
        indexers: [],
      },
      torrserver: {
        addr: (env.TORRSERVER_ADDR || 'built-in').trim(),
        cacheSizeMb: 64,
        diskCacheMb: 0,
        preloadPercent: 2,
        disableUpload: false,
      },
      ffmpeg: {
        maxConcurrent: 2,
      },
      playback: {
        linkBudgetPercent: 80,
        playTimeoutSec: 30,
        hlsCacheSegments: 16,
        segmentSec: 4,
      },
      jobs: {
        maxConcurrent: 2,
      },
      log: {
        level: hasEnvLogLevel ? rawLogLevel : 'info',
        dir: envLogDir,
        keepDays: 7,
        connectionsLog: false,
      },
      tvlink: {
        longPollSec: 30,
        ttlSec: 300,
        maxQueue: 200,
      },
      tv: {
        ip: (env.ORC_TV_IP || '').trim(),
        mac: (env.ORC_TV_MAC || '').trim(),
        maxLinkMbps: 90,
      },
      auth: {
        disabled,
        token,
        allowLanOnly,
      },
    };

    this.loadFromDisk();
    if (rawLogDir) {
      this.cfg.log.dir = rawLogDir;
    }
    if (hasEnvLogLevel) {
      this.cfg.log.level = rawLogLevel;
    }
  }

  private loadFromDisk(): void {
    if (!this.persistPath) {
      return;
    }
    let raw: string;
    try {
      raw = fs.readFileSync(this.persistPath, 'utf8');
    } catch {
      return;
    }
    let parsed: unknown;
    try {
      parsed = JSON.parse(raw.replace(/^\uFEFF/, ''));
    } catch {
      return;
    }
    if (!isRecord(parsed)) {
      return;
    }
    const patch: Record<string, unknown> = {};
    if (isRecord(parsed.files)) {
      const filesPatch = { ...parsed.files };
      if (Array.isArray(filesPatch.roots) && filesPatch.roots.length === 0 && !filesPatch.restrictToRoots) {
        delete filesPatch.roots;
      }
      if (Object.keys(filesPatch).length > 0) {
        patch.files = filesPatch;
      }
    }
    if (isRecord(parsed.playback)) {
      patch.playback = parsed.playback;
    }
    if (isRecord(parsed.log)) {
      patch.log = parsed.log;
    }
    if (Object.keys(patch).length > 0) {
      try {
        const applied = this.applyPatch(patch);
        this.cfg = applied.next;
      } catch {
        // Ignore malformed persisted user fields and keep defaults
      }
    }
    if (isRecord(parsed.auth)) {
      if (typeof parsed.auth.token === 'string' && parsed.auth.token.trim()) {
        this.cfg.auth.token = parsed.auth.token.trim();
      }
      if (typeof parsed.auth.disabled === 'boolean') {
        this.cfg.auth.disabled = parsed.auth.disabled;
      }
      if (typeof parsed.auth.allowLanOnly === 'boolean') {
        this.cfg.auth.allowLanOnly = parsed.auth.allowLanOnly;
      }
    }
  }

  private saveToDisk(targetCfg: OrcConfig = this.cfg): void {
    if (!this.persistPath) {
      return;
    }
    const dir = path.dirname(this.persistPath);
    fs.mkdirSync(dir, { recursive: true });
    const payload = {
      version: targetCfg.version,
      files: targetCfg.files,
      playback: targetCfg.playback,
      log: targetCfg.log,
      auth: targetCfg.auth,
    };
    const tmpPath = `${this.persistPath}.${process.pid}.${Date.now()}.tmp`;
    try {
      fs.writeFileSync(tmpPath, JSON.stringify(payload, null, 2), { encoding: 'utf8', mode: 0o600 });
      fs.renameSync(tmpPath, this.persistPath);
    } catch (err) {
      try {
        if (fs.existsSync(tmpPath)) {
          fs.unlinkSync(tmpPath);
        }
      } catch {
        // Ignore cleanup failure after write/rename error
      }
      throw err;
    }
  }

  public snapshot(): OrcConfig {
    return structuredClone(this.cfg);
  }

  public authRequired(): boolean {
    return !this.cfg.auth.disabled;
  }

  public token(): string {
    return this.cfg.auth.token;
  }

  public rotateToken(): string {
    const nextToken = crypto.randomBytes(24).toString('hex');
    const next = this.snapshot();
    next.auth.token = nextToken;
    next.auth.disabled = false;
    this.saveToDisk(next);
    this.cfg = next;
    return nextToken;
  }

  public tvProfile(): TVProfile {
    const budget = Math.max(
      5,
      Math.round((this.cfg.tv.maxLinkMbps * this.cfg.playback.linkBudgetPercent) / 100),
    );
    return {
      model: 'UE49MU6100',
      tizen: '3.0',
      maxLinkMbps: this.cfg.tv.maxLinkMbps,
      containers: ['mp4', 'mkv', 'ts', 'avi'],
      video: {
        hevc: true,
        h264HighLevel: '4.1',
        maxBitrateMbps: budget,
        hdr10: 'limited',
      },
      audio: {
        aac: true,
        ac3: true,
        eac3: true,
        dts: 'check',
      },
      budgetHint: `maxBitrateMbps = ${this.cfg.tv.maxLinkMbps} × ${this.cfg.playback.linkBudgetPercent}%`,
    };
  }

  public masked() {
    const c = this.cfg;
    return {
      version: c.version,
      http: { ...c.http },
      dns: { ...c.dns },
      core: { ...c.core },
      files: {
        roots: [...c.files.roots],
        restrictToRoots: c.files.restrictToRoots,
        extensions: [...c.files.extensions],
        excludeGlobs: [...c.files.excludeGlobs],
      },
      catalog: {
        language: c.catalog.language,
        posterWidth: c.catalog.posterWidth,
        cacheDir: c.catalog.cacheDir,
        hasTmdbKey: c.catalog.tmdbKey.length > 0,
      },
      search: {
        indexers: [...c.search.indexers],
      },
      torrserver: {
        addr: c.torrserver.addr,
        cacheSizeMb: c.torrserver.cacheSizeMb,
        diskCacheMb: c.torrserver.diskCacheMb,
        preloadPercent: c.torrserver.preloadPercent,
        disableUpload: c.torrserver.disableUpload,
      },
      ffmpeg: { ...c.ffmpeg },
      playback: { ...c.playback },
      jobs: { ...c.jobs },
      log: { ...c.log },
    };
  }

  public update(patch: Record<string, unknown>): {
    filesChanged: boolean;
    playbackChanged: boolean;
  } {
    const applied = this.applyPatch(patch);
    this.saveToDisk(applied.next);
    this.cfg = applied.next;
    return {
      filesChanged: applied.filesChanged,
      playbackChanged: applied.playbackChanged,
    };
  }

  private applyPatch(patch: Record<string, unknown>): {
    next: OrcConfig;
    filesChanged: boolean;
    playbackChanged: boolean;
  } {
    const allowedTop = new Set(['files', 'playback', 'log']);
    for (const key of Object.keys(patch)) {
      if (!allowedTop.has(key)) {
        throw errBadRequest(`неизвестный или защищённый раздел конфига: ${key}`);
      }
    }

    const next = this.snapshot();
    let filesChanged = false;
    let playbackChanged = false;

    if (patch.files !== undefined) {
      if (!isRecord(patch.files)) {
        throw errBadRequest('files должен быть объектом');
      }
      if ('restrictToRoots' in patch.files) {
        next.files.restrictToRoots = Boolean(patch.files.restrictToRoots);
        filesChanged = true;
      }
      if ('roots' in patch.files) {
        if (!Array.isArray(patch.files.roots)) {
          throw errBadRequest('files.roots должен быть массивом путей');
        }
        const cleaned = patch.files.roots
          .map((item) => {
            if (typeof item !== 'string') {
              throw errBadRequest('каждый элемент files.roots должен быть строкой');
            }
            return item.trim();
          })
          .filter(Boolean);
        if (cleaned.length === 0 && next.files.restrictToRoots) {
          throw errBadRequest('files.roots не может быть пустым при включённом ограничении корней');
        }
        next.files.roots = Array.from(new Set(cleaned.map((p) => normalizeConfigPath(p))));
        filesChanged = true;
      }
      if ('extensions' in patch.files) {
        if (!Array.isArray(patch.files.extensions)) {
          throw errBadRequest('files.extensions должен быть массивом расширений');
        }
        const exts = Array.from(
          new Set(
            patch.files.extensions
              .filter((s): s is string => typeof s === 'string' && s.trim().length > 0)
              .map((s) => s.trim().toLowerCase())
              .map((s) => (s.startsWith('.') ? s : `.${s}`))
              .filter((s) => s.length > 1),
          ),
        );
        if (exts.length === 0) {
          throw errBadRequest('files.extensions не может быть пустым');
        }
        next.files.extensions = exts;
        filesChanged = true;
      }
      if (Array.isArray(patch.files.excludeGlobs)) {
        next.files.excludeGlobs = Array.from(
          new Set(patch.files.excludeGlobs.filter((s): s is string => typeof s === 'string')),
        );
        filesChanged = true;
      }
    }

    if (patch.playback !== undefined) {
      if (!isRecord(patch.playback)) {
        throw errBadRequest('playback должен быть объектом');
      }
      if (patch.playback.linkBudgetPercent !== undefined) {
        const pct = Number(patch.playback.linkBudgetPercent);
        if (!Number.isFinite(pct) || pct < 10 || pct > 100) {
          throw errBadRequest('playback.linkBudgetPercent должен быть от 10 до 100');
        }
        next.playback.linkBudgetPercent = Math.round(pct);
        playbackChanged = true;
      }
      if (patch.playback.playTimeoutSec !== undefined) {
        const sec = Number(patch.playback.playTimeoutSec);
        if (!Number.isFinite(sec) || sec < 5 || sec > 300) {
          throw errBadRequest('playback.playTimeoutSec должен быть от 5 до 300');
        }
        next.playback.playTimeoutSec = Math.round(sec);
        playbackChanged = true;
      }
      if (patch.playback.hlsCacheSegments !== undefined) {
        const seg = Number(patch.playback.hlsCacheSegments);
        if (!Number.isFinite(seg) || seg < 1 || seg > 200) {
          throw errBadRequest('playback.hlsCacheSegments должен быть от 1 до 200');
        }
        next.playback.hlsCacheSegments = Math.round(seg);
        playbackChanged = true;
      }
      next.playback.segmentSec = 4;
    }

    if (patch.log !== undefined) {
      if (!isRecord(patch.log)) {
        throw errBadRequest('log должен быть объектом');
      }
      if (patch.log.level !== undefined) {
        const lvl = String(patch.log.level).trim().toLowerCase() as LogLevel;
        if (!VALID_LOG_LEVELS.has(lvl)) {
          throw errBadRequest('log.level должен быть debug, info, warn или error');
        }
        next.log.level = lvl;
      }
      if (patch.log.keepDays !== undefined) {
        const days = Number(patch.log.keepDays);
        if (!Number.isFinite(days) || days < 1 || days > 365) {
          throw errBadRequest('log.keepDays должен быть от 1 до 365');
        }
        next.log.keepDays = Math.round(days);
      }
      if (patch.log.connectionsLog !== undefined) {
        next.log.connectionsLog = Boolean(patch.log.connectionsLog);
      }
    }

    return { next, filesChanged, playbackChanged };
  }
}

function parsePort(raw: string | undefined, fallback: number): number {
  const n = Number(raw);
  return Number.isInteger(n) && n > 0 && n < 65536 ? n : fallback;
}

function normalizeConfigPath(raw: string): string {
  let trimmed = raw.trim();
  if (
    (trimmed.startsWith('"') && trimmed.endsWith('"')) ||
    (trimmed.startsWith("'") && trimmed.endsWith("'"))
  ) {
    trimmed = trimmed.slice(1, -1).trim();
  }
  const normalized = /^[a-zA-Z]:$/.test(trimmed) ? `${trimmed}\\` : trimmed;
  return path.resolve(normalized);
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return Boolean(value) && typeof value === 'object' && !Array.isArray(value);
}
