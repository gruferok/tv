import crypto from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import type { ConfigManager } from './config.js';
import type { JobReporter } from './jobs.js';
import { formatErrorDetails, redactValue, safeDiagnosticText, type Logger } from './logger.js';
import {
  errBadRequest,
  errNotFound,
  type ClientLogEntryDTO,
  type ClientLogEntryInput,
  type FileEntryDTO,
  type HomeItem,
  type HomeSection,
  type HomeStatus,
  type MediaItem,
  type MediaSource,
  type PlaybackRecord,
  type TorrentInfo,
} from './types.js';

const VIDEO_MIME: Record<string, string> = {
  '.mp4': 'video/mp4',
  '.m4v': 'video/mp4',
  '.mkv': 'video/x-matroska',
  '.webm': 'video/webm',
  '.avi': 'video/x-msvideo',
  '.ts': 'video/mp2t',
  '.m2ts': 'video/mp2t',
  '.mts': 'video/mp2t',
  '.mov': 'video/quicktime',
  '.mpg': 'video/mpeg',
  '.mpeg': 'video/mpeg',
  '.wmv': 'video/x-ms-wmv',
  '.flv': 'video/x-flv',
  '.vob': 'video/mpeg',
  '.3gp': 'video/3gpp',
};

const BASE32_ALPHABET = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567';

function decodeBase32ToHex(input: string): string | null {
  const clean = input.toUpperCase().replace(/=+$/, '');
  if (!/^[A-Z2-7]{32}$/.test(clean)) {
    return null;
  }
  let bits = 0;
  let value = 0;
  const bytes: number[] = [];
  for (const ch of clean) {
    const idx = BASE32_ALPHABET.indexOf(ch);
    if (idx < 0) {
      return null;
    }
    value = (value << 5) | idx;
    bits += 5;
    if (bits >= 8) {
      bytes.push((value >>> (bits - 8)) & 0xff);
      bits -= 8;
    }
  }
  return Buffer.from(bytes).toString('hex');
}

export function parseMagnet(magnet: string): { hash: string; title: string } {
  const trimmed = magnet.trim();
  if (!trimmed.toLowerCase().startsWith('magnet:?')) {
    throw errBadRequest('ожидается корректная magnet-ссылка (начинается с magnet:?)');
  }
  let url: URL;
  try {
    url = new URL(trimmed);
  } catch {
    throw errBadRequest('некорректный синтаксис magnet-ссылки');
  }
  const xtParams = url.searchParams.getAll('xt');
  let hash = '';
  for (const xt of xtParams) {
    const m = /^urn:btih:([A-Za-z0-9]+)$/i.exec(xt.trim());
    if (!m) {
      continue;
    }
    const raw = m[1];
    if (/^[0-9a-fA-F]{40}$/.test(raw)) {
      hash = raw.toLowerCase();
      break;
    }
    if (/^[A-Za-z2-7]{32}$/.test(raw)) {
      const hex = decodeBase32ToHex(raw);
      if (hex) {
        hash = hex;
        break;
      }
    }
  }
  if (!hash) {
    throw errBadRequest('в magnet-ссылке отсутствует корректный хэш urn:btih');
  }
  const dn = (url.searchParams.get('dn') || '').trim();
  return { hash, title: dn || `Раздача ${hash.slice(0, 8)}` };
}

export function parseTitleYear(filename: string): { title: string; year?: number } {
  const base = path.basename(filename).replace(/\.[^.]+$/, '');
  const yearMatch = /(?:^|[\s._(-])((?:19|20)\d{2})(?:$|[\s._)-])/.exec(base);
  const year = yearMatch ? Number(yearMatch[1]) : undefined;
  const cleaned = base
    .replace(/[._]+/g, ' ')
    .replace(/\s+/g, ' ')
    .trim();
  return { title: cleaned || filename, year };
}

function isWithinRoot(targetPath: string, rootPath: string): boolean {
  const rel = path.relative(rootPath, targetPath);
  return rel === '' || (!rel.startsWith('..') && !path.isAbsolute(rel));
}

function globMatches(name: string, pattern: string): boolean {
  if (pattern === '.*') {
    return name.startsWith('.');
  }
  const escaped = pattern
    .replace(/[.+^${}()|[\]\\]/g, '\\$&')
    .replace(/\*/g, '.*')
    .replace(/\?/g, '.');
  return new RegExp(`^${escaped}$`, 'i').test(name);
}

export const SESSION_ID_RE = /^[a-zA-Z0-9_-]{4,64}$/;

export class MediaStore {
  private readonly cfg: ConfigManager;
  private readonly log?: Logger;
  private sourceSeq = 0;
  private readonly mediaItems = new Map<string, MediaItem>();
  private readonly mediaSources = new Map<string, MediaSource>();
  private readonly sourceIdByPath = new Map<string, string>();
  private readonly torrents = new Map<string, TorrentInfo>();
  private readonly activeSessions = new Map<string, PlaybackRecord>();
  private readonly playbackHistory: PlaybackRecord[] = [];
  private readonly playbackErrors: Array<{
    time: string;
    session: string;
    code: string;
    message: string;
  }> = [];
  private readonly favorites = new Set<string>();

  // Client log ring buffer (max 50 entries, 30/min per IP)
  private readonly clientLogs: ClientLogEntryDTO[] = [];
  private clientLogLastAt?: string;
  private readonly clientLogRates = new Map<string, { windowStart: number; count: number }>();

  constructor(cfg: ConfigManager, log?: Logger) {
    this.cfg = cfg;
    this.log = log;
  }

  private resolvedRoots(): string[] {
    const roots = this.cfg.snapshot().files.roots;
    return roots.map((root) => {
      const abs = this.normalizeBrowsePath(root);
      try {
        return fs.realpathSync(abs);
      } catch {
        return abs;
      }
    });
  }

  public normalizeBrowsePath(rawPath: string): string {
    let trimmed = String(rawPath || '').trim();
    if (
      (trimmed.startsWith('"') && trimmed.endsWith('"')) ||
      (trimmed.startsWith("'") && trimmed.endsWith("'"))
    ) {
      trimmed = trimmed.slice(1, -1).trim();
    }
    if (!trimmed || trimmed.includes('\0')) {
      throw errBadRequest('некорректный путь');
    }
    const driveFixed = /^[a-zA-Z]:$/.test(trimmed) ? `${trimmed}\\` : trimmed;
    return path.resolve(driveFixed);
  }

  public resolveParentPath(reqPath: string): string | null {
    let trimmed = String(reqPath || '').trim();
    if (
      (trimmed.startsWith('"') && trimmed.endsWith('"')) ||
      (trimmed.startsWith("'") && trimmed.endsWith("'"))
    ) {
      trimmed = trimmed.slice(1, -1).trim();
    }
    if (!trimmed) {
      return null;
    }
    const resolved = this.normalizeBrowsePath(trimmed);
    const parent = path.dirname(resolved);
    if (!parent || parent === resolved) {
      return '';
    }
    if (!this.cfg.snapshot().files.restrictToRoots || this.isPathAllowed(parent)) {
      return parent;
    }
    return '';
  }

  public isPathAllowed(candidatePath: string): boolean {
    if (!candidatePath || !candidatePath.trim() || candidatePath.includes('\0')) {
      return false;
    }
    const filesCfg = this.cfg.snapshot().files;
    if (!filesCfg.restrictToRoots) {
      return true;
    }
    const roots = this.resolvedRoots();
    if (roots.length === 0) {
      return false;
    }
    const resolved = this.normalizeBrowsePath(candidatePath);
    let real = resolved;
    try {
      real = fs.realpathSync(resolved);
    } catch {
      // If file/dir does not exist yet, verify normalized path against roots
    }
    return roots.some((root) => isWithinRoot(real, root));
  }

  private isExcluded(name: string): boolean {
    const globs = this.cfg.snapshot().files.excludeGlobs;
    return globs.some((g) => globMatches(name, g));
  }

  private isMediaExt(name: string): boolean {
    const ext = path.extname(name).toLowerCase();
    return this.cfg.snapshot().files.extensions.includes(ext);
  }

  private async listQuickLocations(): Promise<FileEntryDTO[]> {
    const filesCfg = this.cfg.snapshot().files;
    const seen = new Set<string>();
    const out: FileEntryDTO[] = [];

    const pushDir = (dirPath: string, label?: string) => {
      try {
        const normalized = this.normalizeBrowsePath(dirPath);
        const key = process.platform === 'win32' ? normalized.toLowerCase() : normalized;
        if (seen.has(key)) {
          return;
        }
        seen.add(key);
        out.push({
          type: 'dir',
          name: label || path.basename(normalized) || normalized,
          path: normalized,
          media: false,
        });
      } catch (err) {
        this.log?.warn('files.quickLocations: пропущен некорректный корень', {
          dirPath,
          error: formatErrorDetails(err),
        });
      }
    };

    for (const root of filesCfg.roots) {
      if (root && root.trim()) {
        pushDir(root);
      }
    }

    if (filesCfg.restrictToRoots) {
      this.log?.info('files.quickLocations: режим strict roots', {
        count: out.length,
        paths: out.map((x) => x.path),
      });
      return out;
    }

    let home = '';
    try {
      home = os.homedir();
    } catch (err) {
      this.log?.warn('files.quickLocations: os.homedir завершился ошибкой', {
        error: formatErrorDetails(err),
      });
    }
    if (home) {
      const homeCandidates: Array<{ sub?: string; label: string }> = [
        { label: `Домашняя папка (${path.basename(home) || home})` },
        { sub: 'Videos', label: 'Видео (Videos)' },
        { sub: 'Downloads', label: 'Загрузки (Downloads)' },
        { sub: 'Movies', label: 'Фильмы (Movies)' },
        { sub: 'Desktop', label: 'Рабочий стол (Desktop)' },
      ];
      for (const item of homeCandidates) {
        const candidate = item.sub ? path.join(home, item.sub) : home;
        try {
          const st = await fs.promises.stat(candidate);
          if (st.isDirectory()) {
            pushDir(candidate, item.label);
          }
        } catch (err) {
          this.log?.debug('files.quickLocations: папка профиля недоступна', {
            candidate,
            error: formatErrorDetails(err),
          });
        }
      }
    }

    if (process.platform === 'win32') {
      const letters = 'CDEFGHIJKLMNOPQRSTUVWXYZ'.split('');
      await Promise.all(
        letters.map(async (letter) => {
          const drive = `${letter}:\\`;
          try {
            const st = await fs.promises.stat(drive);
            if (st.isDirectory()) {
              pushDir(drive, `Диск ${letter}:`);
            }
          } catch (err) {
            const code = (err as NodeJS.ErrnoException).code;
            if (code && !isMissingFsCode(code)) {
              this.log?.warn('files.quickLocations: ошибка проверки диска Windows', {
                drive,
                error: formatErrorDetails(err),
              });
            }
          }
        }),
      );
    } else {
      pushDir('/', 'Корень диска (/)');
    }

    this.log?.info('files.quickLocations готово', {
      count: out.length,
      paths: out.map((x) => x.path),
    });
    return out;
  }

  public async listFiles(reqPath: string, sortBy = 'name'): Promise<FileEntryDTO[]> {
    const trimmed = String(reqPath || '').trim();
    const filesSnap = this.cfg.snapshot().files;
    this.log?.info('files.listFiles старт', {
      reqPath: trimmed || '<root>',
      sortBy,
      restrictToRoots: filesSnap.restrictToRoots,
      roots: filesSnap.roots,
    });
    if (!trimmed) {
      return this.listQuickLocations();
    }
    const resolved = this.normalizeBrowsePath(trimmed);
    const allowed = this.isPathAllowed(resolved);
    if (!allowed) {
      this.log?.warn('files.listFiles отклонено ограничением корней', {
        reqPath: trimmed,
        resolved,
        roots: filesSnap.roots,
      });
      throw errBadRequest('путь находится вне разрешённых папок (files.roots)');
    }

    let targetStat: fs.Stats;
    try {
      targetStat = await fs.promises.stat(resolved);
    } catch (err) {
      const code = (err as NodeJS.ErrnoException).code;
      this.log?.warn('files.listFiles: stat целевого пути завершился ошибкой', {
        reqPath: trimmed,
        resolved,
        errnoCode: code,
        error: formatErrorDetails(err),
      });
      if (isMissingFsCode(code)) {
        throw errNotFound('каталог');
      }
      throw errBadRequest(`не удалось открыть каталог (${code || 'FS_ERROR'}): ${(err as Error).message}`);
    }

    if (!targetStat.isDirectory()) {
      if (targetStat.isFile()) {
        const parent = this.resolveParentPath(resolved);
        const mtime = safeIsoDate(targetStat.mtime);
        const name = path.basename(resolved);
        const existingId = this.sourceIdByPath.get(resolved);
        const entry: FileEntryDTO = {
          type: 'file',
          name,
          path: resolved,
          ...(existingId ? { id: existingId } : {}),
          size: targetStat.size,
          ...(mtime ? { mtime } : {}),
          media: this.isMediaExt(name),
        };
        this.log?.info('files.listFiles: путь указывает на файл, возвращаем карточку файла', {
          resolved,
          size: targetStat.size,
          media: entry.media,
          parent,
        });
        return [entry];
      }
      this.log?.warn('files.listFiles: объект не является ни каталогом, ни файлом', {
        resolved,
        mode: targetStat.mode,
      });
      throw errBadRequest('указанный путь не является папкой');
    }

    let dirents: fs.Dirent[];
    try {
      dirents = await fs.promises.readdir(resolved, { withFileTypes: true });
    } catch (err) {
      const code = (err as NodeJS.ErrnoException).code;
      this.log?.warn('files.listFiles: readdir завершился ошибкой', {
        resolved,
        errnoCode: code,
        error: formatErrorDetails(err),
      });
      if (isMissingFsCode(code)) {
        throw errNotFound('каталог');
      }
      throw errBadRequest(`не удалось прочитать каталог (${code || 'FS_ERROR'}): ${(err as Error).message}`);
    }

    const entries: FileEntryDTO[] = [];
    let excludedCount = 0;
    let outsideRootsCount = 0;
    let statFailedCount = 0;
    const statSampleErrors: Array<{ name: string; error: Record<string, unknown> }> = [];

    for (const d of dirents) {
      if (this.isExcluded(d.name)) {
        excludedCount += 1;
        continue;
      }
      const fullPath = path.join(resolved, d.name);
      if (!this.isPathAllowed(fullPath)) {
        outsideRootsCount += 1;
        continue;
      }
      let stat: fs.Stats;
      try {
        stat = await fs.promises.stat(fullPath);
      } catch (err) {
        statFailedCount += 1;
        if (statSampleErrors.length < 5) {
          statSampleErrors.push({ name: d.name, error: formatErrorDetails(err) });
        }
        continue;
      }
      const mtime = safeIsoDate(stat.mtime);
      if (stat.isDirectory()) {
        entries.push({
          type: 'dir',
          name: d.name,
          path: fullPath,
          ...(mtime ? { mtime } : {}),
          media: false,
        });
      } else if (stat.isFile()) {
        const isMedia = this.isMediaExt(d.name);
        const existingId = this.sourceIdByPath.get(fullPath);
        entries.push({
          type: 'file',
          name: d.name,
          path: fullPath,
          ...(existingId ? { id: existingId } : {}),
          size: stat.size,
          ...(mtime ? { mtime } : {}),
          media: isMedia,
        });
      }
    }

    entries.sort((a, b) => {
      if (a.type !== b.type) {
        return a.type === 'dir' ? -1 : 1;
      }
      if (sortBy === 'size') {
        return (b.size || 0) - (a.size || 0);
      }
      if (sortBy === 'date') {
        return (b.mtime || '').localeCompare(a.mtime || '');
      }
      return a.name.localeCompare(b.name);
    });

    this.log?.info('files.listFiles готово', {
      resolved,
      totalDirents: dirents.length,
      returned: entries.length,
      dirs: entries.filter((e) => e.type === 'dir').length,
      files: entries.filter((e) => e.type === 'file').length,
      excludedCount,
      outsideRootsCount,
      statFailedCount,
      ...(statSampleErrors.length > 0 ? { statSampleErrors } : {}),
    });

    return entries;
  }

  public async scanRoots(
    requestedRoots: string[],
    mode: string,
    rep: JobReporter,
  ): Promise<{
    files: number;
    dirs: number;
    skipped: number;
    sources: number;
    roots: string[];
    mode: string;
  }> {
    const roots =
      requestedRoots.length > 0 ? requestedRoots : this.cfg.snapshot().files.roots;
    if (roots.length === 0) {
      throw errBadRequest('не заданы папки с фильмами (files.roots)');
    }
    for (const r of roots) {
      if (!this.isPathAllowed(r)) {
        throw errBadRequest(`корень ${JSON.stringify(r)} вне разрешённых (config.files.roots)`);
      }
    }

    const visitedDirs = new Set<string>();
    const discoveredFiles: Array<{ filePath: string; size: number }> = [];
    let dirs = 0;
    let skipped = 0;

    const walk = async (dirPath: string, depth: number): Promise<void> => {
      if (depth > 8) {
        return;
      }
      let realDir = dirPath;
      try {
        realDir = await fs.promises.realpath(dirPath);
      } catch {
        return;
      }
      if (!this.isPathAllowed(realDir) || visitedDirs.has(realDir)) {
        return;
      }
      visitedDirs.add(realDir);
      dirs += 1;

      let list: fs.Dirent[];
      try {
        list = await fs.promises.readdir(realDir, { withFileTypes: true });
      } catch {
        skipped += 1;
        return;
      }

      for (const d of list) {
        if (this.isExcluded(d.name)) {
          skipped += 1;
          continue;
        }
        const full = path.join(realDir, d.name);
        if (!this.isPathAllowed(full)) {
          skipped += 1;
          continue;
        }
        try {
          const st = await fs.promises.stat(full);
          if (st.isDirectory()) {
            await walk(full, depth + 1);
          } else if (st.isFile()) {
            if (this.isMediaExt(d.name)) {
              discoveredFiles.push({ filePath: full, size: st.size });
            } else {
              skipped += 1;
            }
          }
        } catch {
          skipped += 1;
        }
      }
    };

    for (const root of roots) {
      await walk(path.resolve(root), 0);
    }

    const fullConfigScan = requestedRoots.length === 0;
    const scannedRealRoots = roots.map((r) => {
      const abs = path.resolve(r);
      try {
        return fs.realpathSync(abs);
      } catch {
        return abs;
      }
    });
    const discoveredSet = new Set(discoveredFiles.map((f) => path.resolve(f.filePath)));
    for (const [sid, src] of Array.from(this.mediaSources.entries())) {
      if (src.type !== 'file') {
        continue;
      }
      const resolvedSrc = path.resolve(src.path);
      const inScannedRoot = scannedRealRoots.some((sr) => isWithinRoot(resolvedSrc, sr));
      const outsideConfigured = fullConfigScan && !this.isPathAllowed(resolvedSrc);
      if ((inScannedRoot && !discoveredSet.has(resolvedSrc)) || outsideConfigured) {
        this.mediaSources.delete(sid);
        if (this.sourceIdByPath.get(resolvedSrc) === sid) {
          this.sourceIdByPath.delete(resolvedSrc);
        }
        const usedElsewhere =
          Array.from(this.mediaSources.values()).some((s) => s.mediaItemId === src.mediaItemId) ||
          this.playbackHistory.some((h) => h.mediaItemId === src.mediaItemId);
        if (!usedElsewhere) {
          this.mediaItems.delete(src.mediaItemId);
        }
      }
    }

    const total = Math.max(1, discoveredFiles.length);
    let indexed = 0;
    for (let i = 0; i < discoveredFiles.length; i += 1) {
      const entry = discoveredFiles[i];
      this.registerFileSource(entry.filePath, entry.size);
      indexed += 1;
      if (i % 10 === 0 || i === discoveredFiles.length - 1) {
        rep.progress((i + 1) / total, `индексация: ${i + 1} / ${discoveredFiles.length}`);
      }
    }

    return {
      files: indexed,
      dirs,
      skipped,
      sources: this.countFileSources(),
      roots,
      mode: mode || 'incremental',
    };
  }

  public registerFileSource(filePath: string, size: number): MediaSource {
    const resolved = this.normalizeBrowsePath(filePath);
    const existingId = this.sourceIdByPath.get(resolved);
    if (existingId) {
      const existing = this.mediaSources.get(existingId);
      if (existing) {
        existing.size = size;
        return existing;
      }
    }

    this.sourceSeq += 1;
    const sourceId = `f_${this.sourceSeq}`;
    const mediaItemId = `m_${this.sourceSeq}`;
    const { title, year } = parseTitleYear(resolved);
    const ext = path.extname(resolved).toLowerCase().replace(/^\./, '');

    const item: MediaItem = {
      id: mediaItemId,
      title,
      year,
      durationSec: 0,
    };
    const src: MediaSource = {
      id: sourceId,
      mediaItemId,
      type: 'file',
      path: resolved,
      size,
      container: ext || undefined,
      durationSec: 0,
      addedAt: new Date().toISOString(),
    };
    this.mediaItems.set(mediaItemId, item);
    this.mediaSources.set(sourceId, src);
    this.sourceIdByPath.set(resolved, sourceId);
    return src;
  }

  public countFileSources(): number {
    let count = 0;
    for (const s of this.mediaSources.values()) {
      if (s.type === 'file') {
        count += 1;
      }
    }
    return count;
  }

  public getStreamableFile(sourceId: string): {
    filePath: string;
    size: number;
    mimeType: string;
  } {
    const src = this.mediaSources.get(sourceId);
    if (!src || src.type !== 'file') {
      this.log?.warn('stream: источник не найден', { sourceId });
      throw errNotFound(`файл ${sourceId}`);
    }
    if (!this.isPathAllowed(src.path)) {
      this.log?.warn('stream: источник вне разрешённых папок', { sourceId, filePath: src.path });
      throw errBadRequest('источник находится вне разрешённых папок (files.roots)');
    }
    let stat: fs.Stats;
    try {
      stat = fs.statSync(src.path);
    } catch (err) {
      this.log?.warn('stream: statSync файла завершился ошибкой', {
        sourceId,
        filePath: src.path,
        error: formatErrorDetails(err),
      });
      throw errNotFound(`файл ${sourceId}`);
    }
    if (!stat.isFile()) {
      this.log?.warn('stream: путь не является файлом', { sourceId, filePath: src.path });
      throw errNotFound(`файл ${sourceId}`);
    }
    const ext = path.extname(src.path).toLowerCase();
    return {
      filePath: src.path,
      size: stat.size,
      mimeType: VIDEO_MIME[ext] || 'application/octet-stream',
    };
  }

  public getDownloadableFile(rawPath: string): {
    filePath: string;
    fileName: string;
    size: number;
    mimeType: string;
  } {
    const resolved = this.normalizeBrowsePath(rawPath);
    if (!this.isPathAllowed(resolved)) {
      this.log?.warn('download: путь вне разрешённых папок', { rawPath, resolved });
      throw errBadRequest('файл находится вне разрешённых папок (files.roots)');
    }
    let stat: fs.Stats;
    try {
      stat = fs.statSync(resolved);
    } catch (err) {
      const code = (err as NodeJS.ErrnoException).code;
      this.log?.warn('download: statSync завершился ошибкой', {
        rawPath,
        resolved,
        errnoCode: code,
        error: formatErrorDetails(err),
      });
      if (isMissingFsCode(code)) {
        throw errNotFound(`файл ${path.basename(resolved)}`);
      }
      throw errBadRequest(`не удалось открыть файл (${code || 'FS_ERROR'}): ${(err as Error).message}`);
    }
    if (!stat.isFile()) {
      this.log?.warn('download: путь не является файлом', { rawPath, resolved });
      throw errBadRequest('указанный путь не является файлом');
    }
    const ext = path.extname(resolved).toLowerCase();
    return {
      filePath: resolved,
      fileName: path.basename(resolved) || 'file',
      size: stat.size,
      mimeType: VIDEO_MIME[ext] || 'application/octet-stream',
    };
  }

  // ---- Torrents ----

  public listTorrents(): TorrentInfo[] {
    return Array.from(this.torrents.values()).map((t) => ({
      ...t,
      files: t.files.map((f) => ({ ...f })),
    }));
  }

  public getTorrent(hash: string): TorrentInfo {
    const normalized = hash.trim().toLowerCase();
    const t = this.torrents.get(normalized);
    if (!t) {
      throw errNotFound(`раздача ${normalized}`);
    }
    return { ...t, files: t.files.map((f) => ({ ...f })) };
  }

  public addTorrent(magnet: string, titleOverride?: string): {
    torrent: TorrentInfo;
    created: boolean;
  } {
    const parsed = parseMagnet(magnet);
    const existing = this.torrents.get(parsed.hash);
    if (existing) {
      return { torrent: { ...existing, files: [...existing.files] }, created: false };
    }
    const title = (titleOverride || '').trim() || parsed.title;
    const info: TorrentInfo = {
      hash: parsed.hash,
      title,
      magnet: magnet.trim(),
      state: 'downloading',
      progress: 0,
      downBps: 0,
      upBps: 0,
      seeds: 0,
      peers: 0,
      stat: 3,
      inDb: false,
      files: [
        {
          id: 1,
          path: `${title}.mp4`,
          length: 0,
        },
      ],
      addedAt: new Date().toISOString(),
    };
    this.torrents.set(parsed.hash, info);
    return { torrent: { ...info, files: [...info.files] }, created: true };
  }

  public preloadTorrent(hash: string): TorrentInfo {
    const t = this.torrents.get(hash.trim().toLowerCase());
    if (!t) {
      throw errNotFound(`раздача ${hash}`);
    }
    t.state = 'preload';
    return { ...t, files: [...t.files] };
  }

  public removeTorrent(hash: string): void {
    const normalized = hash.trim().toLowerCase();
    if (!this.torrents.has(normalized)) {
      throw errNotFound(`раздача ${normalized}`);
    }
    this.torrents.delete(normalized);
  }

  // ---- Playback & Library ----

  public startPlay(
    source: { type: string; id?: string; path?: string; hash?: string; fileId?: number },
    opts: {
      host: string;
      authQuery: string;
      audioTrack?: number;
      subsTrack?: string;
      startPositionSec?: number;
    },
  ): {
    session: string;
    mode: 'direct' | 'remux' | 'transcode';
    fileId?: number;
    stream: string;
    durationSec: number;
    startPositionSec: number;
    reason: string;
    audio: Array<{ idx: number; lang?: string; codec?: string; channels?: number; chosen: boolean }>;
  } {
    const startSec = Math.max(0, Number(opts.startPositionSec) || 0);
    const session = `s_${crypto.randomBytes(8).toString('hex')}`;

    this.log?.info('play.startPlay старт', {
      session,
      sourceType: source.type,
      sourceId: source.id,
      sourcePath: source.path,
      hash: source.hash,
      fileId: source.fileId,
      startSec,
    });

    if (source.type === 'file') {
      const id = (source.id || '').trim();
      const rawPath = (source.path || '').trim();
      let src: MediaSource | undefined;
      if (id) {
        src = this.mediaSources.get(id);
        if (!src && rawPath) {
          const resolved = this.normalizeBrowsePath(rawPath);
          if (!this.isPathAllowed(resolved)) {
            this.log?.warn('play.startPlay: путь файла вне разрешённых папок', { id, resolved });
            throw errBadRequest('файл вне разрешённых папок (files.roots)');
          }
          let stat: fs.Stats;
          try {
            stat = fs.statSync(resolved);
          } catch (err) {
            const code = (err as NodeJS.ErrnoException).code;
            this.log?.warn('play.startPlay: statSync файла завершился ошибкой (by path fallback)', {
              id,
              resolved,
              errnoCode: code,
              error: formatErrorDetails(err),
            });
            if (isMissingFsCode(code)) {
              throw errNotFound(`файл ${path.basename(resolved)}`);
            }
            throw errBadRequest(`не удалось открыть файл (${code || 'FS_ERROR'}): ${(err as Error).message}`);
          }
          if (!stat.isFile()) {
            throw errBadRequest('указанный путь не является файлом');
          }
          src = this.registerFileSource(resolved, stat.size);
        }
        if (!src || src.type !== 'file') {
          this.log?.warn('play.startPlay: источник по id не найден', { id, rawPath });
          throw errNotFound(`источник ${id}`);
        }
      } else if (rawPath) {
        const resolved = this.normalizeBrowsePath(rawPath);
        if (!this.isPathAllowed(resolved)) {
          this.log?.warn('play.startPlay: путь файла вне разрешённых папок', { resolved });
          throw errBadRequest('файл вне разрешённых папок (files.roots)');
        }
        let stat: fs.Stats;
        try {
          stat = fs.statSync(resolved);
        } catch (err) {
          const code = (err as NodeJS.ErrnoException).code;
          this.log?.warn('play.startPlay: statSync файла завершился ошибкой', {
            resolved,
            errnoCode: code,
            error: formatErrorDetails(err),
          });
          if (isMissingFsCode(code)) {
            throw errNotFound(`файл ${path.basename(resolved)}`);
          }
          throw errBadRequest(`не удалось открыть файл (${code || 'FS_ERROR'}): ${(err as Error).message}`);
        }
        if (!stat.isFile()) {
          throw errBadRequest('указанный путь не является файлом');
        }
        src = this.registerFileSource(resolved, stat.size);
      } else {
        throw errBadRequest('нужно source.id или source.path для файла');
      }
      if (!this.isPathAllowed(src.path)) {
        throw errBadRequest('файл вне разрешённых папок (files.roots)');
      }
      const item = this.mediaItems.get(src.mediaItemId);
      const durationSec = item?.durationSec || 0;
      const streamUrl = `http://${opts.host}/api/v1/file/${encodeURIComponent(src.id)}${opts.authQuery}`;
      const record: PlaybackRecord = {
        session,
        mediaItemId: src.mediaItemId,
        mediaSourceId: src.id,
        mode: 'direct',
        state: 'playing',
        positionSec: startSec,
        durationSec,
        bufferedSec: 0,
        droppedFrames: 0,
        sourceType: 'file',
        sourcePath: src.path,
        streamUrl,
        startedAt: new Date().toISOString(),
      };
      this.activeSessions.set(session, record);
      this.upsertHistory(record);
      this.log?.info('play.startPlay файловая сессия готова', {
        session,
        sourceId: src.id,
        filePath: src.path,
        size: src.size,
        streamUrl,
      });
      return {
        session,
        mode: 'direct',
        stream: streamUrl,
        durationSec,
        startPositionSec: startSec,
        reason: 'direct file stream',
        audio: [{ idx: opts.audioTrack ?? 0, chosen: true }],
      };
    }

    if (source.type === 'torrent') {
      const hash = (source.hash || '').trim().toLowerCase();
      if (!hash) {
        throw errBadRequest('нужно source.hash для раздачи');
      }
      const t = this.getTorrent(hash);
      const fileId = source.fileId && source.fileId > 0 ? source.fileId : t.files[0]?.id || 1;
      const chosenFile = t.files.find((f) => f.id === fileId) || t.files[0];
      const sourceId = `t_${hash}_${fileId}`;
      const mediaItemId = `mt_${hash}_${fileId}`;
      if (!this.mediaItems.has(mediaItemId)) {
        this.mediaItems.set(mediaItemId, {
          id: mediaItemId,
          title: chosenFile ? parseTitleYear(chosenFile.path).title : t.title,
          durationSec: 0,
        });
      }
      const streamUrl = `http://${opts.host}/api/v1/hls/${encodeURIComponent(session)}/master.m3u8${opts.authQuery}`;
      const record: PlaybackRecord = {
        session,
        mediaItemId,
        mediaSourceId: sourceId,
        mode: 'remux',
        state: 'playing',
        positionSec: startSec,
        durationSec: 0,
        bufferedSec: 0,
        droppedFrames: 0,
        sourceType: 'torrent',
        hash,
        fileId,
        streamUrl,
        startedAt: new Date().toISOString(),
      };
      this.activeSessions.set(session, record);
      this.upsertHistory(record);
      return {
        session,
        mode: 'remux',
        fileId,
        stream: streamUrl,
        durationSec: 0,
        startPositionSec: startSec,
        reason: 'torrent session',
        audio: [{ idx: opts.audioTrack ?? 0, chosen: true }],
      };
    }

    throw errBadRequest('source.type должен быть torrent или file');
  }

  public heartbeat(
    sessionId: string,
    payload: { positionSec?: number; bufferedSec?: number; droppedFrames?: number; state?: string },
  ): { action: 'none' | 'switch_mode' | 'stop'; mode?: string; reason?: string } {
    const sess = this.activeSessions.get(sessionId);
    if (!sess) {
      throw errNotFound(`сессия ${sessionId}`);
    }
    const pos = Number(payload.positionSec);
    if (payload.positionSec !== undefined && Number.isFinite(pos) && pos > 0) {
      sess.positionSec = pos;
    }
    if (payload.bufferedSec !== undefined) {
      const buf = Number(payload.bufferedSec);
      sess.bufferedSec = Number.isFinite(buf) ? Math.max(0, buf) : 0;
    }
    if (payload.droppedFrames !== undefined) {
      const df = Number(payload.droppedFrames);
      sess.droppedFrames = Number.isFinite(df) ? Math.max(0, Math.round(df)) : 0;
    }
    if (payload.state) {
      sess.state = String(payload.state);
    }
    this.upsertHistory(sess);
    return { action: 'none' };
  }

  public saveProgressBatch(
    items: Array<{ session: string; positionSec: number; durationSec?: number; state?: string }>,
  ): number {
    let saved = 0;
    for (const item of items) {
      if (!item.session) {
        continue;
      }
      const pos = Number(item.positionSec);
      const dur = item.durationSec !== undefined ? Number(item.durationSec) : NaN;
      const active = this.activeSessions.get(item.session);
      if (active) {
        if (Number.isFinite(pos) && pos > 0) {
          active.positionSec = pos;
        }
        if (Number.isFinite(dur) && dur > 0) {
          active.durationSec = dur;
        }
        if (item.state) {
          active.state = item.state;
        }
        this.upsertHistory(active);
        saved += 1;
        continue;
      }
      const hist = this.playbackHistory.find((h) => h.session === item.session);
      if (hist) {
        if (Number.isFinite(pos) && pos > 0) {
          hist.positionSec = pos;
        }
        if (Number.isFinite(dur) && dur > 0) {
          hist.durationSec = dur;
        }
        if (item.state) {
          hist.state = item.state;
        }
        saved += 1;
      }
    }
    return saved;
  }

  public stopPlay(sessionId: string, positionSec?: number): void {
    const sess = this.activeSessions.get(sessionId);
    const pos = Number(positionSec);
    if (sess) {
      if (positionSec !== undefined && Number.isFinite(pos) && pos > 0) {
        sess.positionSec = pos;
      }
      sess.state = 'stopped';
      sess.endedAt = new Date().toISOString();
      this.upsertHistory(sess);
      this.activeSessions.delete(sessionId);
    } else {
      const hist = this.playbackHistory.find((h) => h.session === sessionId);
      if (hist) {
        if (positionSec !== undefined && Number.isFinite(pos) && pos > 0) {
          hist.positionSec = pos;
        }
        hist.state = 'stopped';
        if (!hist.endedAt) {
          hist.endedAt = new Date().toISOString();
        }
      }
    }
  }

  public recordPlayError(sessionId: string, code: string, message: string): void {
    this.playbackErrors.push({
      time: new Date().toISOString(),
      session: sessionId,
      code: String(code || '').slice(0, 60),
      message: safeDiagnosticText(String(message || '').slice(0, 500)),
    });
    if (this.playbackErrors.length > 200) {
      this.playbackErrors.shift();
    }
  }

  public revokeSessionsOutsideRoots(): number {
    let revoked = 0;
    for (const [id, sess] of this.activeSessions.entries()) {
      if (sess.sourceType === 'file' && sess.sourcePath && !this.isPathAllowed(sess.sourcePath)) {
        sess.state = 'stopped';
        sess.endedAt = new Date().toISOString();
        this.upsertHistory(sess);
        this.activeSessions.delete(id);
        revoked += 1;
      }
    }
    return revoked;
  }

  public activeSessionsCount(): number {
    return this.activeSessions.size;
  }

  public listSessions() {
    return Array.from(this.activeSessions.values()).map((s) => ({
      session: s.session,
      mode: s.mode,
      state: s.state,
      positionSec: s.positionSec,
      createdAt: s.startedAt,
    }));
  }

  private upsertHistory(record: PlaybackRecord): void {
    const idx = this.playbackHistory.findIndex((r) => r.session === record.session);
    const copy = { ...record };
    if (idx >= 0) {
      this.playbackHistory[idx] = copy;
    } else {
      this.playbackHistory.unshift(copy);
      if (this.playbackHistory.length > 200) {
        this.playbackHistory.pop();
      }
    }
  }

  public listContinue(limit = 20) {
    return this.playbackHistory
      .filter((r) => !r.endedAt && r.positionSec > 30)
      .slice(0, limit)
      .map((r) => this.toLibraryItem(r));
  }

  public listHistory(limit = 50) {
    return this.playbackHistory.slice(0, limit).map((r) => this.toLibraryItem(r));
  }

  private toLibraryItem(r: PlaybackRecord) {
    const item = this.mediaItems.get(r.mediaItemId);
    const dur = r.durationSec || item?.durationSec || 0;
    return {
      mediaItemId: r.mediaItemId,
      mediaSourceId: r.mediaSourceId,
      session: r.session,
      mode: r.mode,
      positionSec: r.positionSec,
      ...(dur > 0 ? { durationSec: dur, progress: r.positionSec / dur } : {}),
      title: item?.title || 'Без названия',
      startedAt: r.startedAt,
      ...(r.endedAt ? { endedAt: r.endedAt } : {}),
    };
  }

  public getFavorites(): string[] {
    return Array.from(this.favorites);
  }

  public setFavorite(mediaId: string, on: boolean): void {
    if (on) {
      this.favorites.add(mediaId);
    } else {
      this.favorites.delete(mediaId);
    }
  }

  // ---- Home ----

  public buildHome(): { sections: HomeSection[]; status: HomeStatus } {
    const sections: HomeSection[] = [];
    const roots = this.cfg.snapshot().files.roots;

    const contItems: HomeItem[] = this.playbackHistory
      .filter((r) => !r.endedAt && r.positionSec > 30)
      .slice(0, 20)
      .map((r) => {
        const m = this.mediaItems.get(r.mediaItemId);
        const dur = r.durationSec || m?.durationSec || 0;
        return {
          id: r.mediaItemId,
          mediaItemId: r.mediaItemId,
          sourceId: r.mediaSourceId,
          kind: r.sourceType,
          hash: r.hash,
          fileId: r.fileId,
          playable: r.sourceType === 'file' || Boolean(r.hash && r.fileId),
          path: r.sourcePath,
          title: m?.title || 'Без названия',
          positionSec: r.positionSec,
          durationSec: dur,
          progress: dur > 0 ? r.positionSec / dur : undefined,
          badge: formatClock(r.positionSec),
        };
      });
    if (contItems.length > 0) {
      sections.push({ id: 'continue', title: 'Продолжить', items: contItems });
    }

    const torrItems: HomeItem[] = this.listTorrents()
      .slice(0, 20)
      .map((t) => ({
        id: t.hash,
        title: t.title,
        kind: 'torrent',
        hash: t.hash,
        fileId: t.files[0]?.id,
        playable: t.files.length > 0,
        progress: t.progress,
        badge: t.progress > 0 ? `${Math.round(t.progress * 100)} %` : undefined,
      }));
    if (torrItems.length > 0) {
      sections.push({ id: 'torrents', title: 'Раздачи', items: torrItems });
    }

    const fileSources = Array.from(this.mediaSources.values())
      .filter((s) => s.type === 'file')
      .slice(-20)
      .reverse()
      .map((src): HomeItem => {
        const item = this.mediaItems.get(src.mediaItemId);
        return {
          id: src.mediaItemId,
          mediaItemId: src.mediaItemId,
          sourceId: src.id,
          kind: 'file',
          playable: true,
          path: src.path,
          size: src.size,
          title: item?.title || parseTitleYear(src.path).title,
          year: item?.year,
          durationSec: item?.durationSec || 0,
        };
      });
    if (fileSources.length > 0) {
      sections.push({ id: 'files', title: 'Файлы на ПК', items: fileSources });
    }

    const { restrictToRoots } = this.cfg.snapshot().files;
    const hints: string[] = [];
    const sourcesCount = this.countFileSources();
    if (roots.length === 0 && restrictToRoots) {
      hints.push('не заданы папки с фильмами: веб-морда → «Файлы» → папки (files.roots)');
    } else if (roots.length > 0 && sourcesCount === 0) {
      hints.push('папки заданы, но каталог пуст: нажмите «Пересканировать» в веб-морде');
    } else if (sourcesCount === 0) {
      hints.push('откройте «Файлы» — можно просматривать и запускать видео из любой папки');
    }

    return {
      sections,
      status: {
        torrserver: 'ok',
        fileRoots: roots,
        sources: sourcesCount,
        catalog: false,
        ...(hints.length > 0 ? { hints } : {}),
      },
    };
  }

  // ---- Client Log ----

  public addClientLog(
    input: ClientLogEntryInput,
    clientHost: string,
  ): { stored: boolean; entry?: ClientLogEntryDTO; reason?: string } {
    const stage = cutText(input.stage || '', 40);
    const message = safeDiagnosticText(cutText(input.message || '', 500));
    const detail = sanitizeDetail(cutText(input.detail || '', 4000));
    if (!stage && !message && !detail) {
      throw errBadRequest('пустое сообщение журнала (нужно поле message или detail)');
    }

    const nowMs = Date.now();
    if (this.clientLogRates.size > 64) {
      for (const [host, entry] of this.clientLogRates.entries()) {
        if (nowMs - entry.windowStart >= 60_000) {
          this.clientLogRates.delete(host);
        }
      }
    }
    const rate = this.clientLogRates.get(clientHost);
    if (!rate || nowMs - rate.windowStart >= 60_000) {
      this.clientLogRates.set(clientHost, { windowStart: nowMs, count: 1 });
    } else if (rate.count >= 30) {
      return { stored: false, reason: 'слишком часто' };
    } else {
      rate.count += 1;
    }

    const nowISO = new Date(nowMs).toISOString();
    const entry: ClientLogEntryDTO = {
      time: nowISO,
      ...(stage ? { stage } : {}),
      ...(message ? { message } : {}),
      ...(detail ? { detail } : {}),
      ...(input.version ? { version: cutText(input.version, 60) } : {}),
      ...(input.state ? { state: cutText(input.state, 20) } : {}),
      ...(input.env ? { env: safeDiagnosticText(cutText(input.env, 600)) } : {}),
      client: clientHost,
    };

    this.clientLogs.push(entry);
    if (this.clientLogs.length > 50) {
      this.clientLogs.shift();
    }
    this.clientLogLastAt = nowISO;
    return { stored: true, entry };
  }

  public getClientLogs(): { entries: ClientLogEntryDTO[]; lastAt?: string } {
    return {
      entries: this.clientLogs.map((e) => ({ ...e })),
      ...(this.clientLogLastAt ? { lastAt: this.clientLogLastAt } : {}),
    };
  }
}

function cutText(raw: string, maxChars: number): string {
  const s = String(raw || '').trim();
  if (s.length <= maxChars) {
    return s;
  }
  const chars = Array.from(s);
  return chars.length <= maxChars ? s : `${chars.slice(0, maxChars).join('')}…`;
}

function sanitizeDetail(detail: string): string {
  const cleaned = safeDiagnosticText(detail);
  if (!cleaned) {
    return '';
  }
  if (cleaned.startsWith('{') || cleaned.startsWith('[')) {
    try {
      const parsed = JSON.parse(cleaned);
      return JSON.stringify(redactValue(parsed));
    } catch {
      return cleaned;
    }
  }
  return cleaned;
}

function isMissingFsCode(code: string | undefined): boolean {
  return (
    code === 'ENOENT' ||
    code === 'ENOTDIR' ||
    code === 'ENODEV' ||
    code === 'ENXIO' ||
    code === 'EIO' ||
    code === 'UNKNOWN'
  );
}

function safeIsoDate(d: Date | undefined): string | undefined {
  if (!d) {
    return undefined;
  }
  const ts = d.getTime();
  return Number.isFinite(ts) ? d.toISOString() : undefined;
}

function formatClock(sec: number): string {
  const total = Math.max(0, Math.floor(sec));
  const h = Math.floor(total / 3600);
  const m = Math.floor((total % 3600) / 60);
  const s = total % 60;
  const pad = (n: number) => (n < 10 ? `0${n}` : `${n}`);
  return h > 0 ? `${h}:${pad(m)}:${pad(s)}` : `${m}:${pad(s)}`;
}
