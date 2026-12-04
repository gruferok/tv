import assert from 'node:assert/strict';
import fs from 'node:fs';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';
import { after, before, describe, it } from 'node:test';
import { createApp } from '../server.js';

function startTestServer(env: NodeJS.ProcessEnv = {}) {
  const { app, deps } = createApp({
    ORC_LOG_DIR: 'none',
    ORC_LOG_STDOUT: 'false',
    ...process.env,
    ...env,
  });
  return new Promise<{
    baseUrl: string;
    deps: typeof deps;
    close: () => Promise<void>;
  }>((resolve, reject) => {
    const server: http.Server = app.listen(0, '127.0.0.1', () => {
      const addr = server.address();
      if (!addr || typeof addr === 'string') {
        reject(new Error('Failed to bind ephemeral port'));
        return;
      }
      resolve({
        baseUrl: `http://127.0.0.1:${addr.port}`,
        deps,
        close: () => new Promise<void>((res) => server.close(() => res())),
      });
    });
    server.on('error', reject);
  });
}

async function reqJson(
  url: string,
  init?: RequestInit,
): Promise<{ status: number; body: any; headers: Headers }> {
  const res = await fetch(url, init);
  const text = await res.text();
  let body: any = null;
  try {
    body = text ? JSON.parse(text) : null;
  } catch {
    body = text;
  }
  return { status: res.status, body, headers: res.headers };
}

describe('orc Node.js/Express API & security', () => {
  let tmpDir: string;
  let mediaRoot: string;
  let outsideDir: string;
  let srv: Awaited<ReturnType<typeof startTestServer>>;

  before(async () => {
    tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'orc-test-'));
    mediaRoot = path.join(tmpDir, 'movies');
    outsideDir = path.join(tmpDir, 'secret');
    fs.mkdirSync(mediaRoot, { recursive: true });
    fs.mkdirSync(outsideDir, { recursive: true });
    fs.writeFileSync(path.join(mediaRoot, 'Dune.Part.Two.2024.mp4'), '0123456789ABCDEF');
    fs.writeFileSync(path.join(mediaRoot, 'notes.txt'), 'ignore me');
    fs.writeFileSync(path.join(outsideDir, 'private.mkv'), 'TOPSECRET');

    srv = await startTestServer({
      ORC_AUTH_DISABLED: 'true',
      ORC_FILES_ROOTS: mediaRoot,
    });
  });

  after(async () => {
    await srv.close();
    fs.rmSync(tmpDir, { recursive: true, force: true });
  });

  it('serves static web UI and security headers', async () => {
    const res = await fetch(`${srv.baseUrl}/`);
    assert.equal(res.status, 200);
    assert.equal(res.headers.get('x-content-type-options'), 'nosniff');
    assert.equal(res.headers.get('x-frame-options'), 'SAMEORIGIN');
    const html = await res.text();
    assert.match(html, /orc/);
  });

  it('returns health, schema, tv-profile, and masked config', async () => {
    const health = await reqJson(`${srv.baseUrl}/api/v1/health`);
    assert.equal(health.status, 200);
    assert.equal(health.body.orc, 'ok');
    assert.equal(health.body.torrserver, 'ok');
    assert.equal(health.body.core, 'disabled');
    assert.equal(health.body.dns, 'disabled');
    assert.ok(health.body.net.link_mbps > 0);

    const schema = await reqJson(`${srv.baseUrl}/api/v1/meta/schema`);
    assert.equal(schema.status, 200);
    assert.equal(schema.body.apiVersion, 'v1');
    assert.equal(schema.body.authDisabled, true);

    const profile = await reqJson(`${srv.baseUrl}/api/v1/tv-profile`);
    assert.equal(profile.status, 200);
    assert.equal(profile.body.model, 'UE49MU6100');

    const cfg = await reqJson(`${srv.baseUrl}/api/v1/config`);
    assert.equal(cfg.status, 200);
    assert.equal(typeof cfg.body.catalog.hasTmdbKey, 'boolean');
    assert.equal(cfg.body.catalog.tmdbKey, undefined);
  });

  it('validates config PUT updates and rejects invalid values', async () => {
    const badBudget = await reqJson(`${srv.baseUrl}/api/v1/config`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ playback: { linkBudgetPercent: 999 } }),
    });
    assert.equal(badBudget.status, 400);
    assert.equal(badBudget.body.error.code, 'BAD_REQUEST');

    const initCfg = await reqJson(`${srv.baseUrl}/api/v1/config`);
    assert.equal(initCfg.status, 200);
    assert.equal(initCfg.body.files.restrictToRoots, false);

    // Empty roots is allowed when restrictToRoots is false
    const emptyRootsUnrestricted = await reqJson(`${srv.baseUrl}/api/v1/config`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ files: { roots: [] } }),
    });
    assert.equal(emptyRootsUnrestricted.status, 200);
    assert.deepEqual(emptyRootsUnrestricted.body.files.roots, []);

    // Enabling strict mode with empty roots must be rejected
    const badStrictEmpty = await reqJson(`${srv.baseUrl}/api/v1/config`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ files: { restrictToRoots: true, roots: [] } }),
    });
    assert.equal(badStrictEmpty.status, 400);

    // Restore mediaRoot for subsequent tests
    const okUpdate = await reqJson(`${srv.baseUrl}/api/v1/config`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ files: { roots: [mediaRoot], restrictToRoots: false }, playback: { linkBudgetPercent: 70 } }),
    });
    assert.equal(okUpdate.status, 200);
    assert.equal(okUpdate.body.playback.linkBudgetPercent, 70);
  });

  it('browses any folder, downloads/plays unscanned files directly, and streams with Range support', async () => {
    // Quick locations (root listing)
    const quickRes = await reqJson(`${srv.baseUrl}/api/v1/files`);
    assert.equal(quickRes.status, 200);
    assert.equal(quickRes.body.restrictToRoots, false);
    assert.ok(quickRes.body.entries.some((e: any) => e.path === path.resolve(mediaRoot)));

    // Browsing outside mediaRoot works freely by default
    const outsideBrowse = await reqJson(
      `${srv.baseUrl}/api/v1/files?path=${encodeURIComponent(`"${outsideDir}"`)}`,
    );
    assert.equal(outsideBrowse.status, 200);
    assert.equal(outsideBrowse.body.parent, path.dirname(path.resolve(outsideDir)));
    const outsideFile = outsideBrowse.body.entries.find((e: any) => e.name === 'private.mkv');
    assert.ok(outsideFile);
    assert.equal(outsideFile.media, true);

    // Passing a file path directly to /files returns 200 OK with isFile metadata and playable/downloadable file entry (never 400/500)
    const fileAsDir = await reqJson(
      `${srv.baseUrl}/api/v1/files?path=${encodeURIComponent(path.join(outsideDir, 'private.mkv'))}`,
    );
    assert.equal(fileAsDir.status, 200);
    assert.equal(fileAsDir.body.isFile, true);
    assert.equal(fileAsDir.body.parent, path.resolve(outsideDir));
    assert.equal(fileAsDir.body.entries.length, 1);
    assert.equal(fileAsDir.body.entries[0].type, 'file');
    assert.equal(fileAsDir.body.entries[0].name, 'private.mkv');
    assert.equal(fileAsDir.body.entries[0].media, true);

    const missingDir = await reqJson(
      `${srv.baseUrl}/api/v1/files?path=${encodeURIComponent(path.join(tmpDir, 'does-not-exist'))}`,
    );
    assert.equal(missingDir.status, 404);
    assert.equal(missingDir.body.error.code, 'NOT_FOUND');

    // Direct download (GET, HEAD, Range 206) works from any folder (including quoted Windows Explorer Copy-as-path)
    const dlPath = path.join(outsideDir, 'private.mkv');
    const dlFull = await fetch(`${srv.baseUrl}/api/v1/files/download?path=${encodeURIComponent(`"${dlPath}"`)}`);
    assert.equal(dlFull.status, 200);
    assert.match(dlFull.headers.get('content-disposition') || '', /^attachment;/);
    assert.equal(await dlFull.text(), 'TOPSECRET');

    const dlHead = await fetch(`${srv.baseUrl}/api/v1/files/download?path=${encodeURIComponent(dlPath)}`, {
      method: 'HEAD',
    });
    assert.equal(dlHead.status, 200);
    assert.equal(dlHead.headers.get('content-length'), '9');

    const dlRange = await fetch(`${srv.baseUrl}/api/v1/files/download?path=${encodeURIComponent(dlPath)}`, {
      headers: { Range: 'bytes=3-8' },
    });
    assert.equal(dlRange.status, 206);
    assert.equal(dlRange.headers.get('content-range'), 'bytes 3-8/9');
    assert.equal(await dlRange.text(), 'SECRET');

    // Download endpoint rejects directory paths with 400
    const dlDir = await reqJson(`${srv.baseUrl}/api/v1/files/download?path=${encodeURIComponent(outsideDir)}`);
    assert.equal(dlDir.status, 400);
    assert.equal(dlDir.body.error.code, 'BAD_REQUEST');

    // Play unscanned file directly by path (even with surrounding quotes) without running library scan
    const directPlayByPath = await reqJson(`${srv.baseUrl}/api/v1/play`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ source: { type: 'file', path: `"${dlPath}"` } }),
    });
    assert.equal(directPlayByPath.status, 200);
    assert.equal(directPlayByPath.body.mode, 'direct');
    assert.ok(directPlayByPath.body.stream.includes('/api/v1/file/'));
    await fetch(`${srv.baseUrl}/api/v1/play/${directPlayByPath.body.session}/stop`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ positionSec: 0, reason: 'test' }),
    });

    const scan = await reqJson(`${srv.baseUrl}/api/v1/library/scan`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ roots: [mediaRoot], mode: 'full' }),
    });
    assert.equal(scan.status, 202);
    assert.ok(scan.body.jobId);

    // Wait briefly for scan job completion
    let job: any = null;
    for (let i = 0; i < 20; i += 1) {
      const jr = await reqJson(`${srv.baseUrl}/api/v1/jobs/${scan.body.jobId}`);
      job = jr.body;
      if (job.state === 'done' || job.state === 'failed') break;
      await new Promise((r) => setTimeout(r, 25));
    }
    assert.equal(job.state, 'done');
    assert.equal(job.result.files, 1);

    const filesRes = await reqJson(
      `${srv.baseUrl}/api/v1/files?path=${encodeURIComponent(mediaRoot)}&sort=name`,
    );
    assert.equal(filesRes.status, 200);
    const mediaFile = filesRes.body.entries.find((e: any) => e.name === 'Dune.Part.Two.2024.mp4');
    assert.ok(mediaFile);
    assert.equal(mediaFile.media, true);
    assert.ok(mediaFile.id);

    const home = await reqJson(`${srv.baseUrl}/api/v1/home`);
    assert.equal(home.status, 200);
    assert.equal(home.body.status.sources, 2);
    assert.ok(home.body.sections.some((s: any) => s.id === 'files'));

    // Start playback and test Range streaming
    const play = await reqJson(`${srv.baseUrl}/api/v1/play`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ source: { type: 'file', id: mediaFile.id } }),
    });
    assert.equal(play.status, 200);
    assert.equal(play.body.mode, 'direct');

    const rangeRes = await fetch(`${srv.baseUrl}/api/v1/file/${mediaFile.id}`, {
      headers: { Range: 'bytes=4-9' },
    });
    assert.equal(rangeRes.status, 206);
    assert.equal(rangeRes.headers.get('content-range'), 'bytes 4-9/16');
    assert.equal(await rangeRes.text(), '456789');

    // HEAD request for media file (used by player preflight / seek probes)
    const headRes = await fetch(`${srv.baseUrl}/api/v1/file/${mediaFile.id}`, {
      method: 'HEAD',
      headers: { Range: 'bytes=0-3' },
    });
    assert.equal(headRes.status, 206);
    assert.equal(headRes.headers.get('content-range'), 'bytes 0-3/16');
    assert.equal(headRes.headers.get('accept-ranges'), 'bytes');
    assert.equal(await headRes.text(), '');

    // 0-byte media file Range must return 416 rather than invalid Content-Range
    const emptyFilePath = path.join(mediaRoot, 'Empty.2025.mp4');
    fs.writeFileSync(emptyFilePath, '');
    const rescan1 = await reqJson(`${srv.baseUrl}/api/v1/library/scan`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ roots: [mediaRoot], mode: 'full' }),
    });
    const rescan2 = await reqJson(`${srv.baseUrl}/api/v1/library/scan`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ roots: [mediaRoot], mode: 'full' }),
    });
    assert.equal(rescan1.status, 202);
    assert.equal(rescan2.status, 202);
    assert.equal(rescan2.body.jobId, rescan1.body.jobId);

    for (let i = 0; i < 20; i += 1) {
      const jr = await reqJson(`${srv.baseUrl}/api/v1/jobs/${rescan1.body.jobId}`);
      if (jr.body.state === 'done' || jr.body.state === 'failed') break;
      await new Promise((r) => setTimeout(r, 25));
    }
    const filesRes2 = await reqJson(
      `${srv.baseUrl}/api/v1/files?path=${encodeURIComponent(path.join(mediaRoot, '.'))}&sort=name`,
    );
    assert.equal(filesRes2.body.path, path.resolve(mediaRoot));
    const emptyFile = filesRes2.body.entries.find((e: any) => e.name === 'Empty.2025.mp4');
    assert.ok(emptyFile && emptyFile.id);
    const emptyRangeRes = await fetch(`${srv.baseUrl}/api/v1/file/${emptyFile.id}`, {
      headers: { Range: 'bytes=0-1' },
    });
    assert.equal(emptyRangeRes.status, 416);

    // Delete file and rescan -> stale catalog entry must be pruned
    fs.unlinkSync(emptyFilePath);
    const rescanPrune = await reqJson(`${srv.baseUrl}/api/v1/library/scan`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ roots: [mediaRoot], mode: 'incremental' }),
    });
    assert.equal(rescanPrune.status, 202);
    for (let i = 0; i < 20; i += 1) {
      const jr = await reqJson(`${srv.baseUrl}/api/v1/jobs/${rescanPrune.body.jobId}`);
      if (jr.body.state === 'done' || jr.body.state === 'failed') break;
      await new Promise((r) => setTimeout(r, 25));
    }
    const homeAfterPrune = await reqJson(`${srv.baseUrl}/api/v1/home`);
    assert.equal(homeAfterPrune.body.status.sources, 2);
    const deletedStream = await fetch(`${srv.baseUrl}/api/v1/file/${emptyFile.id}`);
    assert.equal(deletedStream.status, 404);

    // Progress + continue + stop + history
    const prog = await reqJson(`${srv.baseUrl}/api/v1/progress`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        items: [{ session: play.body.session, positionSec: 120, durationSec: 600 }],
      }),
    });
    assert.equal(prog.status, 200);
    assert.equal(prog.body.saved, 1);

    const cont = await reqJson(`${srv.baseUrl}/api/v1/continue`);
    assert.equal(cont.status, 200);
    assert.equal(cont.body.items.length, 1);

    const stop = await fetch(`${srv.baseUrl}/api/v1/play/${play.body.session}/stop`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ positionSec: 150, reason: 'user' }),
    });
    assert.equal(stop.status, 204);

    const hist = await reqJson(`${srv.baseUrl}/api/v1/history`);
    assert.equal(hist.status, 200);
    assert.equal(hist.body.items[0].positionSec, 150);
  });

  it('handles torrent magnet validation, add, duplicate, list, preload, and delete', async () => {
    const invalid = await reqJson(`${srv.baseUrl}/api/v1/torrents`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ magnet: 'http://example.com/file.torrent' }),
    });
    assert.equal(invalid.status, 400);

    const unknownField = await reqJson(`${srv.baseUrl}/api/v1/torrents`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        magnet: 'magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567',
        savePath: '/bad',
      }),
    });
    assert.equal(unknownField.status, 400);

    const magnet =
      'magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=Big+Buck+Bunny';
    const created = await reqJson(`${srv.baseUrl}/api/v1/torrents`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ magnet }),
    });
    assert.equal(created.status, 201);
    assert.equal(created.body.title, 'Big Buck Bunny');

    const badPreload = await reqJson(
      `${srv.baseUrl}/api/v1/torrents/${created.body.hash}/preload`,
      {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ fileId: -5 }),
      },
    );
    assert.equal(badPreload.status, 400);

    const preload = await reqJson(
      `${srv.baseUrl}/api/v1/torrents/${created.body.hash}/preload`,
      {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ fileId: 1, seconds: 60 }),
      },
    );
    assert.equal(preload.status, 202);

    const del = await fetch(`${srv.baseUrl}/api/v1/torrents/${created.body.hash}`, {
      method: 'DELETE',
    });
    assert.equal(del.status, 204);
  });

  it('handles tvlink state mirror, validation, and immediate long-poll command wakeup', async () => {
    const badState = await reqJson(`${srv.baseUrl}/api/v1/tv/state`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ app: { screen: 'home' }, extraUnknown: 1 }),
    });
    assert.equal(badState.status, 400);

    const manyTracks = Array.from({ length: 80 }, (_, idx) => ({
      idx,
      lang: idx === 0 ? 'ru' : 'en',
      title: `Track ${idx}`,
      extra: 'drop-me',
    }));
    const postState = await reqJson(`${srv.baseUrl}/api/v1/tv/state`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        app: { version: '1.0', screen: 'home' },
        ui: { focusLabel: 'Dune', listIndex: 0, listTotal: 1, menu: 'hidden' },
        play: {
          active: true,
          state: 'playing',
          positionSec: 10,
          durationSec: 100,
          subsTracks: manyTracks,
          audioTracks: manyTracks.map((t) => ({ idx: t.idx, lang: t.lang, channels: -2, chosen: t.idx === 0 })),
          bufferedSec: 5,
        },
        net: { rttMs: 12, orcReachable: true },
        accepting: true,
      }),
    });
    assert.equal(postState.status, 200);

    const getState = await reqJson(`${srv.baseUrl}/api/v1/tv/state`);
    assert.equal(getState.status, 200);
    assert.equal(getState.body.has, true);
    assert.equal(getState.body.stale, false);
    assert.equal(getState.body.state.app.screen, 'home');
    assert.equal(getState.body.state.play.subsTracks.length, 64);
    assert.equal(getState.body.state.play.audioTracks.length, 64);
    assert.equal((getState.body.state.play.subsTracks[0] as any).extra, undefined);
    assert.equal(getState.body.state.play.audioTracks[0].channels, 0);

    const pollPromise = reqJson(`${srv.baseUrl}/api/v1/tv/commands?since=0`);
    await new Promise((r) => setTimeout(r, 30));
    const pushCmd = await reqJson(`${srv.baseUrl}/api/v1/tv/commands`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ key: 'enter' }),
    });
    assert.equal(pushCmd.status, 200);

    const poll = await pollPromise;
    assert.equal(poll.status, 200);
    assert.equal(poll.body.commands.length, 1);
    assert.equal(poll.body.commands[0].key, 'enter');
    assert.ok(poll.body.epoch);
  });

  it('excludes /tv missing assets from web fallback, disables cache on tv version.json, normalizes config extensions, and wakes long-polls on closeAll()', async () => {
    const missingTv = await fetch(`${srv.baseUrl}/tv/does-not-exist.js`);
    assert.equal(missingTv.status, 404);
    assert.equal(missingTv.headers.get('cache-control'), 'no-store');
    const missingBody = await missingTv.text();
    assert.doesNotMatch(missingBody, /AI-терминал|orc\.config\.json/);

    const tvVer = await fetch(`${srv.baseUrl}/tv/version.json`);
    assert.equal(tvVer.status, 200);
    assert.equal(tvVer.headers.get('cache-control'), 'no-store');

    const badExtEmpty = await reqJson(`${srv.baseUrl}/api/v1/config`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ files: { extensions: [' . ', ''] } }),
    });
    assert.equal(badExtEmpty.status, 400);
    assert.equal(badExtEmpty.body.error.code, 'BAD_REQUEST');

    const dedupExt = await reqJson(`${srv.baseUrl}/api/v1/config`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ files: { extensions: ['mkv', '.MKV', ' .mp4 '] } }),
    });
    assert.equal(dedupExt.status, 200);
    assert.deepEqual(dedupExt.body.files.extensions, ['.mkv', '.mp4']);

    const pollPromise = reqJson(`${srv.baseUrl}/api/v1/tv/commands?since=999`);
    await new Promise((r) => setTimeout(r, 25));
    srv.deps.link.closeAll();
    const closedPoll = await pollPromise;
    assert.equal(closedPoll.status, 200);
    assert.deepEqual(closedPoll.body.commands, []);
  });

  it('redacts secrets in client logs, enforces auth after token rotation, and returns 501 for stubs', async () => {
    const clog = await reqJson(`${srv.baseUrl}/api/v1/client-log`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        stage: 'fail',
        message: 'failed loading http://user:pass@127.0.0.1:3000/api/v1/file/1?token=SECRET123',
      }),
    });
    assert.equal(clog.status, 202);
    assert.equal(clog.body.stored, true);

    const logsRes = await reqJson(`${srv.baseUrl}/api/v1/client-log`);
    assert.equal(logsRes.status, 200);
    assert.doesNotMatch(logsRes.body.entries[0].message, /SECRET123|user:pass/);

    const stub = await reqJson(`${srv.baseUrl}/api/v1/net/status`);
    assert.equal(stub.status, 501);
    assert.equal(stub.body.error.code, 'NOT_IMPLEMENTED');

    const badJson = await reqJson(`${srv.baseUrl}/api/v1/torrents`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: '{invalid-json',
    });
    assert.equal(badJson.status, 400);
    assert.equal(badJson.body.error.code, 'BAD_REQUEST');

    // Rotate token -> auth enabled
    const rotated = await reqJson(`${srv.baseUrl}/api/v1/auth/token/rotate`, { method: 'POST' });
    assert.equal(rotated.status, 200);
    const tok = rotated.body.token;
    assert.ok(tok);

    const unauthCfg = await reqJson(`${srv.baseUrl}/api/v1/config`);
    assert.equal(unauthCfg.status, 401);
    assert.equal(unauthCfg.body.error.code, 'AUTH_FAILED');

    // Query token is rejected on non-media endpoints
    const queryNonMedia = await reqJson(`${srv.baseUrl}/api/v1/config?token=${tok}`);
    assert.equal(queryNonMedia.status, 401);

    // Health stays reachable without token
    const unauthHealth = await reqJson(`${srv.baseUrl}/api/v1/health`);
    assert.equal(unauthHealth.status, 200);

    // Bearer auth works
    const authCfg = await reqJson(`${srv.baseUrl}/api/v1/config`, {
      headers: { Authorization: `Bearer ${tok}` },
    });
    assert.equal(authCfg.status, 200);

    // Query token (?token=...) works on media streaming GET & HEAD endpoints
    const filesAuthed = await reqJson(
      `${srv.baseUrl}/api/v1/files?path=${encodeURIComponent(mediaRoot)}&sort=name`,
      { headers: { Authorization: `Bearer ${tok}` } },
    );
    const targetMedia = filesAuthed.body.entries.find(
      (e: any) => e.name === 'Dune.Part.Two.2024.mp4',
    );
    assert.ok(targetMedia && targetMedia.id);

    const mediaQueryGet = await fetch(
      `${srv.baseUrl}/api/v1/file/${targetMedia.id}?token=${encodeURIComponent(tok)}`,
    );
    assert.equal(mediaQueryGet.status, 200);
    assert.equal(await mediaQueryGet.text(), '0123456789ABCDEF');

    const mediaQueryHead = await fetch(
      `${srv.baseUrl}/api/v1/file/${targetMedia.id}?token=${encodeURIComponent(tok)}`,
      { method: 'HEAD' },
    );
    assert.equal(mediaQueryHead.status, 200);
    assert.equal(mediaQueryHead.headers.get('content-length'), '16');

    const dlQueryGet = await fetch(
      `${srv.baseUrl}/api/v1/files/download?path=${encodeURIComponent(path.join(mediaRoot, 'Dune.Part.Two.2024.mp4'))}&token=${encodeURIComponent(tok)}`,
    );
    assert.equal(dlQueryGet.status, 200);
    assert.equal(await dlQueryGet.text(), '0123456789ABCDEF');
  });

  it('enforces strict root isolation when ORC_RESTRICT_FILES_TO_ROOTS=true', async () => {
    const strictSrv = await startTestServer({
      ORC_AUTH_DISABLED: 'true',
      ORC_FILES_ROOTS: mediaRoot,
      ORC_RESTRICT_FILES_TO_ROOTS: 'true',
    });
    try {
      const badBrowse = await reqJson(
        `${strictSrv.baseUrl}/api/v1/files?path=${encodeURIComponent(outsideDir)}`,
      );
      assert.equal(badBrowse.status, 400);
      assert.equal(badBrowse.body.error.code, 'BAD_REQUEST');

      const badDownload = await reqJson(
        `${strictSrv.baseUrl}/api/v1/files/download?path=${encodeURIComponent(path.join(outsideDir, 'private.mkv'))}`,
      );
      assert.equal(badDownload.status, 400);
      assert.equal(badDownload.body.error.code, 'BAD_REQUEST');

      const badPlay = await reqJson(`${strictSrv.baseUrl}/api/v1/play`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          source: { type: 'file', path: path.join(outsideDir, 'private.mkv') },
        }),
      });
      assert.equal(badPlay.status, 400);
      assert.equal(badPlay.body.error.code, 'BAD_REQUEST');
    } finally {
      await strictSrv.close();
    }
  });

  it('persists config updates and rotated token across restarts and rate-limits client logs', async () => {
    const persistDir = fs.mkdtempSync(path.join(os.tmpdir(), 'orc-persist-'));
    const configPath = path.join(persistDir, 'orc.config.json');
    const customRoot = path.join(persistDir, 'media');
    fs.mkdirSync(customRoot, { recursive: true });

    let srv1 = await startTestServer({
      ORC_AUTH_DISABLED: 'true',
      ORC_CONFIG_PATH: configPath,
      ORC_FILES_ROOTS: mediaRoot,
    });
    try {
      const putRes = await reqJson(`${srv1.baseUrl}/api/v1/config`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          files: { roots: [customRoot] },
          playback: { linkBudgetPercent: 65 },
        }),
      });
      assert.equal(putRes.status, 200);

      const rotRes = await reqJson(`${srv1.baseUrl}/api/v1/auth/token/rotate`, {
        method: 'POST',
      });
      assert.equal(rotRes.status, 200);
      const persistedToken = rotRes.body.token;
      assert.ok(persistedToken);

      // Rate-limit client logs to 30/min per IP (31st returns stored: false)
      for (let i = 0; i < 30; i += 1) {
        const okLog = await reqJson(`${srv1.baseUrl}/api/v1/client-log`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ stage: 'boot', message: `m${i}` }),
        });
        assert.equal(okLog.body.stored, true);
      }
      const limitedLog = await reqJson(`${srv1.baseUrl}/api/v1/client-log`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ stage: 'boot', message: 'overflow' }),
      });
      assert.equal(limitedLog.status, 202);
      assert.equal(limitedLog.body.stored, false);

      await srv1.close();

      // Start fresh instance pointing to the same ORC_CONFIG_PATH
      const srv2 = await startTestServer({
        ORC_AUTH_DISABLED: 'true',
        ORC_CONFIG_PATH: configPath,
      });
      try {
        // Token rotation persisted -> unauthenticated config access is rejected
        const unauth = await reqJson(`${srv2.baseUrl}/api/v1/config`);
        assert.equal(unauth.status, 401);

        const authed = await reqJson(`${srv2.baseUrl}/api/v1/config`, {
          headers: { Authorization: `Bearer ${persistedToken}` },
        });
        assert.equal(authed.status, 200);
        assert.deepEqual(authed.body.files.roots, [customRoot]);
        assert.equal(authed.body.playback.linkBudgetPercent, 65);
      } finally {
        await srv2.close();
      }
    } finally {
      fs.rmSync(persistDir, { recursive: true, force: true });
    }
  });

  it('writes detailed JSON logs to daily log file with request trace, error stack, and token redaction', async () => {
    const logTestDir = fs.mkdtempSync(path.join(os.tmpdir(), 'orc-logtest-'));
    const logFolder = path.join(logTestDir, 'logs');
    const sampleDir = path.join(logTestDir, 'media');
    fs.mkdirSync(sampleDir, { recursive: true });
    fs.writeFileSync(path.join(sampleDir, 'clip.mp4'), 'VIDEO');

    const logSrv = await startTestServer({
      ORC_AUTH_TOKEN: 'supersecret-token-xyz',
      ORC_AUTH_DISABLED: 'false',
      ORC_LOG_DIR: logFolder,
      ORC_FILES_ROOTS: sampleDir,
    });
    try {
      // 1. Valid files listing + direct play
      const browse = await reqJson(
        `${logSrv.baseUrl}/api/v1/files?path=${encodeURIComponent(sampleDir)}`,
        { headers: { Authorization: 'Bearer supersecret-token-xyz' } },
      );
      assert.equal(browse.status, 200);
      assert.ok(browse.headers.get('x-request-id'));

      const play = await reqJson(`${logSrv.baseUrl}/api/v1/play`, {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          Authorization: 'Bearer supersecret-token-xyz',
        },
        body: JSON.stringify({
          source: { type: 'file', path: path.join(sampleDir, 'clip.mp4') },
        }),
      });
      assert.equal(play.status, 200);

      // 2. Missing path produces warning entry with query context
      const missing = await reqJson(
        `${logSrv.baseUrl}/api/v1/files?path=${encodeURIComponent(path.join(logTestDir, 'missing-dir'))}`,
        { headers: { Authorization: 'Bearer supersecret-token-xyz' } },
      );
      assert.equal(missing.status, 404);

      // 3. Simulated unexpected internal failure logs full stack trace & request details
      const origListFiles = logSrv.deps.store.listFiles.bind(logSrv.deps.store);
      logSrv.deps.store.listFiles = async () => {
        throw new Error('simulated disk crash in listFiles');
      };
      try {
        const crash = await reqJson(
          `${logSrv.baseUrl}/api/v1/files?path=${encodeURIComponent(sampleDir)}`,
          { headers: { Authorization: 'Bearer supersecret-token-xyz' } },
        );
        assert.equal(crash.status, 500);
        assert.equal(crash.body.error.code, 'INTERNAL');
        assert.match(crash.body.error.details.reason, /simulated disk crash/);
      } finally {
        logSrv.deps.store.listFiles = origListFiles;
      }

      // 4. Verify /api/v1/logs exposes active file path and disk log has structured redacted entries
      const logsApi = await reqJson(`${logSrv.baseUrl}/api/v1/logs?tail=200`, {
        headers: { Authorization: 'Bearer supersecret-token-xyz' },
      });
      assert.equal(logsApi.status, 200);
      assert.ok(logsApi.body.file);
      assert.ok(fs.existsSync(logsApi.body.file), `Expected log file to exist: ${logsApi.body.file}`);

      const rawLog = fs.readFileSync(logsApi.body.file, 'utf8');
      assert.doesNotMatch(rawLog, /supersecret-token-xyz/);
      assert.match(rawLog, /files\.listFiles старт/);
      assert.match(rawLog, /play\.startPlay файловая сессия готова/);
      assert.match(rawLog, /ошибка обработчика API/);
      assert.match(rawLog, /simulated disk crash in listFiles/);
      assert.match(rawLog, /"stack":/);
    } finally {
      await logSrv.close();
      fs.rmSync(logTestDir, { recursive: true, force: true });
    }
  });
});
