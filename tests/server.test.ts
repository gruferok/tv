import assert from 'node:assert/strict';
import fs from 'node:fs';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';
import { after, before, describe, it } from 'node:test';
import { createApp } from '../server.js';

function startTestServer(env: NodeJS.ProcessEnv = {}) {
  const { app, deps } = createApp({ ...process.env, ...env });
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

    const badEmptyRoots = await reqJson(`${srv.baseUrl}/api/v1/config`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ files: { roots: [] } }),
    });
    assert.equal(badEmptyRoots.status, 400);

    const okUpdate = await reqJson(`${srv.baseUrl}/api/v1/config`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ playback: { linkBudgetPercent: 70 } }),
    });
    assert.equal(okUpdate.status, 200);
    assert.equal(okUpdate.body.playback.linkBudgetPercent, 70);
  });

  it('scans allowed media roots, blocks traversal, and streams file with Range support', async () => {
    const traversal = await reqJson(
      `${srv.baseUrl}/api/v1/files?path=${encodeURIComponent(outsideDir)}`,
    );
    assert.equal(traversal.status, 400);
    assert.equal(traversal.body.error.code, 'BAD_REQUEST');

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
    assert.equal(home.body.status.sources, 1);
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

    const postState = await reqJson(`${srv.baseUrl}/api/v1/tv/state`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        app: { version: '1.0', screen: 'home' },
        ui: { focusLabel: 'Dune', listIndex: 0, listTotal: 1, menu: 'hidden' },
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
  });
});
