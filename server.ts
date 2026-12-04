import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import express, { type Express } from 'express';
import { APP_VERSION, ConfigManager } from './src/config.js';
import { JobManager } from './src/jobs.js';
import { formatErrorDetails, Logger, redactValue } from './src/logger.js';
import { createApiErrorMiddleware, createApiRouter, type AppDeps } from './src/routes.js';
import { MediaStore } from './src/store.js';
import { TVLinkHub } from './src/tvlink.js';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);

export interface AppInstance {
  app: Express;
  deps: AppDeps;
}

const PRIORITY_ACCESS_PREFIXES = [
  '/api/v1/files',
  '/api/v1/file/',
  '/api/v1/play',
  '/api/v1/library',
  '/api/v1/config',
];

export function createApp(env: NodeJS.ProcessEnv = process.env): AppInstance {
  const cfg = new ConfigManager(env);
  const snap = cfg.snapshot();
  const log = new Logger(snap.log.level, {
    dir: snap.log.dir,
    keepDays: snap.log.keepDays,
    stdout: env.ORC_LOG_STDOUT !== 'false',
  });
  const jobs = new JobManager(100, log);
  const store = new MediaStore(cfg, log);
  const link = new TVLinkHub(log, snap.tvlink.ttlSec, snap.tvlink.maxQueue);

  const deps: AppDeps = {
    cfg,
    log,
    jobs,
    store,
    link,
    startedAt: Date.now(),
    metrics: { requests: 0, errors5xx: 0 },
  };

  let reqSeq = 0;

  const app = express();
  app.disable('x-powered-by');

  // Security headers + request ID + request metrics + structured access log (secrets redacted)
  app.use((req, res, next) => {
    deps.metrics.requests += 1;
    reqSeq += 1;
    const reqId = `req-${reqSeq}`;
    res.locals.reqId = reqId;
    res.setHeader('X-Request-Id', reqId);

    const startMs = Date.now();
    res.setHeader('X-Content-Type-Options', 'nosniff');
    res.setHeader('X-Frame-Options', 'SAMEORIGIN');
    res.setHeader('Referrer-Policy', 'no-referrer');

    const origin = req.get('origin');
    if (origin && isLocalOrigin(origin)) {
      res.setHeader('Access-Control-Allow-Origin', origin);
      res.setHeader('Vary', 'Origin');
      res.setHeader('Access-Control-Allow-Headers', 'Authorization, Content-Type');
      res.setHeader('Access-Control-Allow-Methods', 'GET, POST, PUT, DELETE, OPTIONS');
      res.setHeader('Access-Control-Max-Age', '600');
    }
    if (req.method === 'OPTIONS') {
      res.status(204).end();
      return;
    }

    const clientRaw = req.ip || req.socket.remoteAddress || '';
    const client = clientRaw.startsWith('::ffff:') ? clientRaw.slice(7) : clientRaw;
    const isPriority = PRIORITY_ACCESS_PREFIXES.some((p) => req.path.startsWith(p));
    const safeQuery =
      req.query && Object.keys(req.query).length > 0
        ? (redactValue(req.query) as Record<string, unknown>)
        : undefined;

    res.on('finish', () => {
      const durMs = Date.now() - startMs;
      const slowOk = req.path !== '/api/v1/tv/commands';
      const meta = {
        reqId,
        method: req.method,
        path: req.path,
        ...(safeQuery ? { query: safeQuery } : {}),
        status: res.statusCode,
        ms: durMs,
        client,
      };
      if (res.statusCode >= 500) {
        deps.log.error('http', meta);
      } else if (res.statusCode >= 400 && res.statusCode !== 401) {
        deps.log.warn('http', meta);
      } else if (isPriority || (durMs > 1000 && slowOk)) {
        deps.log.info('http', meta);
      } else if (req.path === '/api/v1/health') {
        deps.log.debug('http', meta);
      }
    });
    next();
  });

  app.use(express.json({ limit: '1mb' }));
  app.use('/api/v1', createApiRouter(deps));

  // Unversioned /api/* fallback
  app.use('/api', (req, res) => {
    res.setHeader('Cache-Control', 'no-store');
    res.status(404).json({
      error: {
        code: 'NOT_FOUND',
        message: `эндпоинт ${req.originalUrl.split('?')[0]} не найдено`,
      },
    });
  });

  // Static web control panel (/web) and optional TV client preview (/tv)
  const rootDir = fs.existsSync(path.resolve(__dirname, 'web'))
    ? __dirname
    : path.resolve(__dirname, '..');
  const webDir = path.resolve(rootDir, 'web');
  const clientDir = path.resolve(rootDir, 'client');
  app.use(
    '/',
    express.static(webDir, {
      index: 'index.html',
      setHeaders: (res, filePath) => {
        if (filePath.endsWith('.html') || filePath.endsWith('.js') || filePath.endsWith('.css')) {
          res.setHeader('Cache-Control', 'no-store');
        }
      },
    }),
  );
  app.use(
    '/tv',
    express.static(clientDir, {
      index: 'index.html',
      setHeaders: (res, filePath) => {
        if (
          filePath.endsWith('.html') ||
          filePath.endsWith('.js') ||
          filePath.endsWith('.css') ||
          filePath.endsWith(`${path.sep}version.json`) ||
          filePath.endsWith('/version.json')
        ) {
          res.setHeader('Cache-Control', 'no-store');
        }
      },
    }),
  );

  app.use((req, res, next) => {
    if (req.path.startsWith('/api')) {
      next();
      return;
    }
    if (req.path === '/tv' || req.path.startsWith('/tv/')) {
      res.setHeader('Cache-Control', 'no-store');
      res.status(404).end();
      return;
    }
    res.setHeader('Cache-Control', 'no-store');
    res.sendFile(path.join(webDir, 'index.html'));
  });

  app.use(createApiErrorMiddleware(deps));

  return { app, deps };
}

function isLocalOrigin(origin: string): boolean {
  try {
    const parsed = new URL(origin);
    const host = parsed.hostname;
    return (
      host === 'localhost' ||
      host === '127.0.0.1' ||
      host.startsWith('10.') ||
      host.startsWith('192.168.') ||
      /^172\.(1[6-9]|2\d|3[01])\./.test(host)
    );
  } catch {
    return false;
  }
}

const isEntrypoint =
  process.argv[1] && path.resolve(process.argv[1]) === path.resolve(__filename);

if (isEntrypoint) {
  const configPath = process.env.ORC_CONFIG_PATH || 'data/orc.config.json';
  const { app, deps } = createApp({
    ...process.env,
    ORC_CONFIG_PATH: configPath,
  });
  const snap = deps.cfg.snapshot();
  const port = Number(process.env.PORT) || snap.http.apiPort || 3000;
  const host = '0.0.0.0';

  process.on('uncaughtException', (err) => {
    deps.log.error('неперехваченное исключение процесса', {
      error: formatErrorDetails(err),
    });
  });

  process.on('unhandledRejection', (reason) => {
    deps.log.error('необработанное отклонение Promise', {
      error: formatErrorDetails(reason),
    });
  });

  const server = app.listen(port, host, () => {
    const logFile = deps.log.currentFilePath();
    deps.log.info('HTTP-сервер запущен', {
      addr: `${host}:${port}`,
      version: APP_VERSION,
      platform: process.platform,
      arch: process.arch,
      node: process.version,
      cwd: process.cwd(),
      configPath: path.resolve(configPath),
      logFile,
      logLevel: snap.log.level,
      authDisabled: !deps.cfg.authRequired(),
      restrictToRoots: snap.files.restrictToRoots,
      roots: snap.files.roots,
    });
    console.log(
      `orc listening on http://${host}:${port} (${APP_VERSION})${logFile ? ` [log: ${logFile}]` : ''}`,
    );
  });

  const shutdown = (sig: string) => {
    deps.log.info('получен сигнал завершения', { signal: sig });
    deps.link.closeAll();
    server.close(() => {
      process.exit(0);
    });
    if (typeof server.closeIdleConnections === 'function') {
      server.closeIdleConnections();
    }
    setTimeout(() => process.exit(0), 3000).unref();
  };

  process.on('SIGINT', () => shutdown('SIGINT'));
  process.on('SIGTERM', () => shutdown('SIGTERM'));
}
