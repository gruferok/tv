import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import express, { type Express } from 'express';
import { APP_VERSION, ConfigManager } from './src/config.js';
import { JobManager } from './src/jobs.js';
import { Logger } from './src/logger.js';
import { createApiErrorMiddleware, createApiRouter, type AppDeps } from './src/routes.js';
import { MediaStore } from './src/store.js';
import { TVLinkHub } from './src/tvlink.js';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);

export interface AppInstance {
  app: Express;
  deps: AppDeps;
}

export function createApp(env: NodeJS.ProcessEnv = process.env): AppInstance {
  const cfg = new ConfigManager(env);
  const snap = cfg.snapshot();
  const log = new Logger(snap.log.level);
  const jobs = new JobManager();
  const store = new MediaStore(cfg);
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

  const app = express();
  app.disable('x-powered-by');

  // Security headers + request metrics + access log (no query tokens logged)
  app.use((req, res, next) => {
    deps.metrics.requests += 1;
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

    res.on('finish', () => {
      const durMs = Date.now() - startMs;
      const slowOk = req.path !== '/api/v1/tv/commands';
      if (req.path === '/api/v1/health' || (durMs > 2000 && slowOk) || res.statusCode >= 400) {
        deps.log.info('http', {
          method: req.method,
          path: req.path,
          status: res.statusCode,
          ms: durMs,
        });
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
        if (filePath.endsWith('.html')) {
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
        if (filePath.endsWith('.html') || filePath.endsWith(`${path.sep}version.json`) || filePath.endsWith('/version.json')) {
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
  const { app, deps } = createApp({
    ...process.env,
    ORC_CONFIG_PATH: process.env.ORC_CONFIG_PATH || 'data/orc.config.json',
  });
  const port = Number(process.env.PORT) || deps.cfg.snapshot().http.apiPort || 3000;
  const host = '0.0.0.0';

  const server = app.listen(port, host, () => {
    deps.log.info('HTTP-сервер запущен', {
      addr: `${host}:${port}`,
      version: APP_VERSION,
      authDisabled: !deps.cfg.authRequired(),
    });
    console.log(`orc listening on http://${host}:${port} (${APP_VERSION})`);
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
