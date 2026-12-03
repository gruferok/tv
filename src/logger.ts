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

export type LogLevel = LogEntry['level'];

const LEVEL_RANK: Record<LogLevel, number> = {
  debug: 0,
  info: 1,
  warn: 2,
  error: 3,
};

export class Logger {
  private readonly entries: LogEntry[] = [];
  private readonly maxEntries: number;
  private minLevel: LogLevel;

  constructor(level: LogLevel = 'info', maxEntries = 2000) {
    this.minLevel = level;
    this.maxEntries = maxEntries;
  }

  public setLevel(level: LogLevel): void {
    this.minLevel = level;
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
    const entry: LogEntry = {
      time: new Date().toISOString(),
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
