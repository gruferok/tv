import fs from 'node:fs';
import path from 'node:path';
import type { LogEntry } from './types.js';

const SECRET_KEYS = new Set([
  'token',
  'auth',
  'password',
  'pass',
  'key',
  'apikey',
  'tmdbkey',
  'secret',
  'authorization',
  'cookie',
]);

const URL_PATTERN = /[a-z][a-z0-9+.-]*:\/\/[^\s"'<>]+/gi;
const QUERY_SECRET_PATTERN = /(^|[?&\s])(?:token|auth|password|key|secret)=[^&#\s"'<>]*/gi;
const LOG_FILE_RE = /^orc-(\d{4}-\d{2}-\d{2})\.log$/;

export function safeDiagnosticText(text: string): string {
  const withoutUrlSecrets = text.replace(URL_PATTERN, (raw) => {
    let cleaned = raw;
    const cutIdx = cleaned.search(/[?#]/);
    if (cutIdx >= 0) {
      cleaned = cleaned.slice(0, cutIdx);
    }
    const schemeIdx = cleaned.indexOf('://');
    if (schemeIdx >= 0) {
      const hostStart = schemeIdx + 3;
      const atIdx = cleaned.indexOf('@', hostStart);
      if (atIdx >= 0) {
        cleaned = cleaned.slice(0, hostStart) + cleaned.slice(atIdx + 1);
      }
    }
    return cleaned;
  });
  return withoutUrlSecrets.replace(QUERY_SECRET_PATTERN, '$1***');
}

export function redactValue(value: unknown, depth = 0): unknown {
  if (depth > 8 || value === null || value === undefined) {
    return value;
  }
  if (typeof value === 'string') {
    return safeDiagnosticText(value);
  }
  if (Array.isArray(value)) {
    return value.map((item) => redactValue(item, depth + 1));
  }
  if (typeof value === 'object') {
    const out: Record<string, unknown> = {};
    for (const [k, v] of Object.entries(value as Record<string, unknown>)) {
      if (SECRET_KEYS.has(k.toLowerCase())) {
        out[k] = '***';
      } else {
        out[k] = redactValue(v, depth + 1);
      }
    }
    return out;
  }
  return value;
}

export function formatErrorDetails(err: unknown, depth = 0): Record<string, unknown> {
  if (err === null || err === undefined) {
    return { message: String(err) };
  }
  if (!(err instanceof Error)) {
    if (typeof err === 'object') {
      return redactValue(err) as Record<string, unknown>;
    }
    return { message: safeDiagnosticText(String(err)) };
  }
  const sysErr = err as NodeJS.ErrnoException & {
    status?: unknown;
    details?: unknown;
    cause?: unknown;
  };
  const out: Record<string, unknown> = {
    name: err.name,
    message: safeDiagnosticText(err.message || ''),
  };
  if (sysErr.code !== undefined) {
    out.code = sysErr.code;
  }
  if (sysErr.errno !== undefined) {
    out.errno = sysErr.errno;
  }
  if (sysErr.syscall !== undefined) {
    out.syscall = sysErr.syscall;
  }
  if (sysErr.path !== undefined) {
    out.fsPath = safeDiagnosticText(String(sysErr.path));
  }
  if (sysErr.status !== undefined) {
    out.status = sysErr.status;
  }
  if (sysErr.details !== undefined) {
    out.details = redactValue(sysErr.details);
  }
  if (err.stack) {
    out.stack = safeDiagnosticText(err.stack);
  }
  if (depth < 2 && sysErr.cause !== undefined) {
    out.cause = formatErrorDetails(sysErr.cause, depth + 1);
  }
  return out;
}

export type LogLevel = LogEntry['level'];

export interface LoggerOptions {
  dir?: string;
  keepDays?: number;
  stdout?: boolean;
  maxEntries?: number;
}

const LEVEL_RANK: Record<LogLevel, number> = {
  debug: 0,
  info: 1,
  warn: 2,
  error: 3,
};

function localDateStamp(d: Date): string {
  const y = d.getFullYear();
  const m = String(d.getMonth() + 1).padStart(2, '0');
  const day = String(d.getDate()).padStart(2, '0');
  return `${y}-${m}-${day}`;
}

export class Logger {
  private readonly entries: LogEntry[] = [];
  private readonly maxEntries: number;
  private minLevel: LogLevel;
  private logDir: string | null = null;
  private keepDays = 7;
  private writeToStdout = true;
  private lastPrunedStamp = '';
  private diskWarned = false;

  constructor(level: LogLevel = 'info', maxEntriesOrOpts: number | LoggerOptions = 2000) {
    this.minLevel = level;
    if (typeof maxEntriesOrOpts === 'number') {
      this.maxEntries = maxEntriesOrOpts;
    } else {
      this.maxEntries = maxEntriesOrOpts.maxEntries ?? 2000;
      this.writeToStdout = maxEntriesOrOpts.stdout ?? true;
      this.setDir(maxEntriesOrOpts.dir ?? '', maxEntriesOrOpts.keepDays ?? 7);
    }
  }

  public setLevel(level: LogLevel): void {
    this.minLevel = level;
  }

  public setDir(dir: string, keepDays = this.keepDays): void {
    const trimmed = String(dir || '').trim();
    this.keepDays = Math.max(1, Math.min(365, Math.round(keepDays || 7)));
    if (!trimmed || trimmed.toLowerCase() === 'none') {
      this.logDir = null;
      return;
    }
    this.logDir = path.resolve(trimmed);
    this.lastPrunedStamp = '';
    this.diskWarned = false;
  }

  public currentFilePath(date: Date = new Date()): string {
    if (!this.logDir) {
      return '';
    }
    return path.join(this.logDir, `orc-${localDateStamp(date)}.log`);
  }

  public debug(msg: string, attrs?: Record<string, unknown>): void {
    this.write('debug', msg, attrs);
  }

  public info(msg: string, attrs?: Record<string, unknown>): void {
    this.write('info', msg, attrs);
  }

  public warn(msg: string, attrs?: Record<string, unknown>): void {
    this.write('warn', msg, attrs);
  }

  public error(msg: string, attrs?: Record<string, unknown>): void {
    this.write('error', msg, attrs);
  }

  private write(level: LogLevel, msg: string, attrs?: Record<string, unknown>): void {
    if (LEVEL_RANK[level] < LEVEL_RANK[this.minLevel]) {
      return;
    }
    const now = new Date();
    const entry: LogEntry = {
      time: now.toISOString(),
      level,
      msg: safeDiagnosticText(msg),
    };
    if (attrs && Object.keys(attrs).length > 0) {
      entry.attrs = redactValue(attrs) as Record<string, unknown>;
    }
    this.entries.push(entry);
    if (this.entries.length > this.maxEntries) {
      this.entries.splice(0, this.entries.length - this.maxEntries);
    }

    const line = JSON.stringify(entry);
    if (this.writeToStdout) {
      try {
        if (level === 'error' || level === 'warn') {
          process.stderr.write(`${line}\n`);
        } else {
          process.stdout.write(`${line}\n`);
        }
      } catch {
        // Ignore broken stdout/stderr pipe
      }
    }

    if (this.logDir) {
      this.appendToDisk(now, line);
    }
  }

  private appendToDisk(now: Date, line: string): void {
    if (!this.logDir) {
      return;
    }
    const stamp = localDateStamp(now);
    const filePath = path.join(this.logDir, `orc-${stamp}.log`);
    try {
      fs.mkdirSync(this.logDir, { recursive: true });
      fs.appendFileSync(filePath, `${line}\n`, 'utf8');
      if (this.lastPrunedStamp !== stamp) {
        this.lastPrunedStamp = stamp;
        this.pruneOldFiles(now);
      }
    } catch (err) {
      if (!this.diskWarned) {
        this.diskWarned = true;
        try {
          process.stderr.write(
            `${JSON.stringify({
              time: now.toISOString(),
              level: 'error',
              msg: 'не удалось записать файл журнала',
              filePath,
              error: err instanceof Error ? err.message : String(err),
            })}\n`,
          );
        } catch {
          // Ignore stderr write failure
        }
      }
    }
  }

  private pruneOldFiles(now: Date): void {
    if (!this.logDir) {
      return;
    }
    const cutoffMs = now.getTime() - this.keepDays * 86_400_000;
    try {
      const names = fs.readdirSync(this.logDir);
      for (const name of names) {
        const m = LOG_FILE_RE.exec(name);
        if (!m) {
          continue;
        }
        const fileTs = Date.parse(`${m[1]}T23:59:59Z`);
        if (Number.isFinite(fileTs) && fileTs < cutoffMs) {
          try {
            fs.unlinkSync(path.join(this.logDir, name));
          } catch {
            // Ignore locked old log file
          }
        }
      }
    } catch {
      // Ignore prune errors
    }
  }

  public recent(tail = 200, level?: string): LogEntry[] {
    const normalized = level ? level.trim().toLowerCase() : '';
    const filtered = normalized
      ? this.entries.filter((e) => e.level === normalized)
      : this.entries;
    const count = Math.max(1, Math.min(500, tail));
    return filtered.slice(-count);
  }
}
