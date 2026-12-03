export const ErrorCode = {
  BAD_REQUEST: 'BAD_REQUEST',
  AUTH_FAILED: 'AUTH_FAILED',
  NOT_FOUND: 'NOT_FOUND',
  CONFLICT: 'CONFLICT',
  TV_UNSUPPORTED_CODEC: 'TV_UNSUPPORTED_CODEC',
  BITRATE_TOO_HIGH: 'BITRATE_TOO_HIGH',
  SOURCE_NOT_READY: 'SOURCE_NOT_READY',
  TORRENT_NO_PIECES: 'TORRENT_NO_PIECES',
  INTERNAL: 'INTERNAL',
  NET_RULE_BLOCKED: 'NET_RULE_BLOCKED',
  UPSTREAM_DOWN: 'UPSTREAM_DOWN',
  NOT_IMPLEMENTED: 'NOT_IMPLEMENTED',
  SESSION_RUNNING: 'SESSION_RUNNING',
  TOO_MANY_STREAMS: 'TOO_MANY_STREAMS',
} as const;

export type ErrorCodeType = (typeof ErrorCode)[keyof typeof ErrorCode];

export class ApiError extends Error {
  public readonly status: number;
  public readonly code: ErrorCodeType;
  public readonly details?: Record<string, unknown>;

  constructor(
    status: number,
    code: ErrorCodeType,
    message: string,
    details?: Record<string, unknown>,
  ) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
    this.details = details;
  }
}

export function errBadRequest(message: string, details?: Record<string, unknown>): ApiError {
  return new ApiError(400, ErrorCode.BAD_REQUEST, message, details);
}

export function errAuthFailed(message: string): ApiError {
  return new ApiError(401, ErrorCode.AUTH_FAILED, message);
}

export function errNotFound(what: string): ApiError {
  return new ApiError(404, ErrorCode.NOT_FOUND, `${what} не найдено`);
}

export function errConflict(message: string, code: ErrorCodeType = ErrorCode.CONFLICT): ApiError {
  return new ApiError(409, code, message);
}

export function errUpstreamDown(message: string, details?: Record<string, unknown>): ApiError {
  return new ApiError(503, ErrorCode.UPSTREAM_DOWN, message, details);
}

export function errNotImplemented(what: string): ApiError {
  return new ApiError(501, ErrorCode.NOT_IMPLEMENTED, `ещё не реализовано: ${what}`, {
    hint: 'эндпоинт находится в стадии заглушки в рамках веб-миграции',
  });
}

export function errInternal(err?: unknown): ApiError {
  const reason = err instanceof Error ? err.message : err ? String(err) : undefined;
  return new ApiError(
    500,
    ErrorCode.INTERNAL,
    'внутренняя ошибка orc — подробности в журнале сервера',
    reason ? { reason } : undefined,
  );
}

export interface TVProfile {
  model: string;
  tizen: string;
  maxLinkMbps: number;
  containers: string[];
  video: {
    hevc: boolean;
    h264HighLevel: string;
    maxBitrateMbps: number;
    hdr10: string;
  };
  audio: {
    aac: boolean;
    ac3: boolean;
    eac3: boolean;
    dts: string;
  };
  budgetHint: string;
}

export interface LogEntry {
  time: string;
  level: 'debug' | 'info' | 'warn' | 'error';
  msg: string;
  attrs?: Record<string, unknown>;
}

export interface ClientLogEntryInput {
  stage?: string;
  message?: string;
  detail?: string;
  version?: string;
  state?: string;
  env?: string;
}

export interface ClientLogEntryDTO {
  time: string;
  stage?: string;
  message?: string;
  detail?: string;
  version?: string;
  state?: string;
  env?: string;
  client?: string;
}

export interface Job {
  id: string;
  kind: string;
  state: 'queued' | 'running' | 'done' | 'failed' | 'cancelled';
  progress: number;
  message: string;
  result?: unknown;
  error?: string;
  createdAt: string;
  updatedAt: string;
}

export interface FileEntryDTO {
  type: 'dir' | 'file';
  name: string;
  path: string;
  id?: string;
  size?: number;
  mtime?: string;
  media: boolean;
}

export interface MediaSource {
  id: string;
  mediaItemId: string;
  type: 'file' | 'torrent';
  path: string;
  size: number;
  torrentHash?: string;
  fileIndex?: number;
  container?: string;
  durationSec?: number;
  addedAt: string;
}

export interface MediaItem {
  id: string;
  title: string;
  year?: number;
  posterLocal?: string;
  durationSec: number;
}

export interface TorrentFileInfo {
  id: number;
  path: string;
  length: number;
}

export interface TorrentInfo {
  hash: string;
  title: string;
  magnet: string;
  state: string;
  progress: number;
  downBps: number;
  upBps: number;
  seeds: number;
  peers: number;
  stat: number;
  inDb: boolean;
  files: TorrentFileInfo[];
  addedAt: string;
}

export interface PlaybackRecord {
  session: string;
  mediaItemId: string;
  mediaSourceId: string;
  mode: 'direct' | 'remux' | 'transcode';
  state: string;
  positionSec: number;
  durationSec: number;
  bufferedSec: number;
  droppedFrames: number;
  sourceType: 'file' | 'torrent';
  sourcePath?: string;
  hash?: string;
  fileId?: number;
  streamUrl: string;
  startedAt: string;
  endedAt?: string;
}

export interface HomeItem {
  id: string;
  title: string;
  kind: 'file' | 'torrent' | 'media';
  sourceId?: string;
  mediaItemId?: string;
  hash?: string;
  fileId?: number;
  playable?: boolean;
  path?: string;
  poster?: string;
  year?: number;
  size?: number;
  progress?: number;
  positionSec?: number;
  durationSec?: number;
  badge?: string;
}

export interface HomeSection {
  id: string;
  title: string;
  items: HomeItem[];
}

export interface HomeStatus {
  torrserver: string;
  fileRoots: string[];
  sources: number;
  catalog: boolean;
  hints?: string[];
}
