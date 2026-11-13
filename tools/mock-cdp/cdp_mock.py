#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""Мок Chrome DevTools Protocol (P-08 из docs/14-plan-full.md).

Зачем: проверять фоновый браузер orc (internal/browser) и сниффинг потоков без
настоящего Chrome и без выхода за пределы 127.0.0.1.

Что поднимает (строго на 127.0.0.1, только стандартная библиотека Python):
  * GET /json/version — паспорт браузера с webSocketDebuggerUrl;
  * GET /json/list    — список открытых вкладок (targets);
  * GET /media/...    — синтетические мастер-плейлисты .m3u8, .mpd и DRM-манифест;
  * WS  /devtools/browser/mock — сессия CDP (flatten:true с sessionId).

Поддерживаемые команды CDP:
  Target.createTarget, Target.attachToTarget, Target.closeTarget,
  Page.enable, Page.navigate, Runtime.evaluate,
  Network.enable, Network.getCookies,
  Input.dispatchKeyEvent, Input.dispatchMouseEvent, Input.insertText,
  Browser.getWindowForTarget, Browser.setWindowBounds,
  Extensions.loadUnpacked.

Запуск:
  python3 tools/mock-cdp/cdp_mock.py              # слушать 127.0.0.1:9222 до Ctrl+C
  python3 tools/mock-cdp/cdp_mock.py --selftest   # самопроверка на эфемерном порту (0 = ок)
  python3 tools/mock-cdp/cdp_mock.py --port 9222
"""
from __future__ import annotations

import argparse
import base64
import hashlib
import json
import os
import socket
import struct
import sys
import threading
import time
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Any
from urllib.parse import urlparse

WS_GUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
HERE = Path(__file__).resolve().parent
PAGES_PATH = HERE / "pages.json"
LAST_RUN_PATH = HERE / "last-run.json"


def load_catalog(path: Path = PAGES_PATH) -> dict[str, Any]:
    with path.open("r", encoding="utf-8") as fh:
        data = json.load(fh)
    if not isinstance(data, dict) or "pages" not in data:
        raise ValueError(f"некорректный каталог сценариев: {path}")
    return data


# ---- Минимальный RFC 6455 фрейминг (stdlib) ----

def ws_accept_key(sec_key: str) -> str:
    digest = hashlib.sha1((sec_key.strip() + WS_GUID).encode("ascii")).digest()
    return base64.b64encode(digest).decode("ascii")


def ws_recv_exact(sock: socket.socket, n: int) -> bytes:
    buf = bytearray()
    while len(buf) < n:
        chunk = sock.recv(n - len(buf))
        if not chunk:
            raise EOFError("соединение закрыто")
        buf.extend(chunk)
    return bytes(buf)


def ws_read_frame(sock: socket.socket) -> tuple[int, bytes]:
    head = ws_recv_exact(sock, 2)
    opcode = head[0] & 0x0F
    masked = (head[1] & 0x80) != 0
    length = head[1] & 0x7F
    if length == 126:
        length = struct.unpack("!H", ws_recv_exact(sock, 2))[0]
    elif length == 127:
        length = struct.unpack("!Q", ws_recv_exact(sock, 8))[0]
    mask_key = ws_recv_exact(sock, 4) if masked else b""
    payload = ws_recv_exact(sock, length) if length > 0 else b""
    if masked:
        payload = bytes(b ^ mask_key[i % 4] for i, b in enumerate(payload))
    return opcode, payload


def ws_build_frame(opcode: int, payload: bytes, mask: bool = False) -> bytes:
    out = bytearray()
    out.append(0x80 | (opcode & 0x0F))
    length = len(payload)
    mask_bit = 0x80 if mask else 0x00
    if length < 126:
        out.append(mask_bit | length)
    elif length < 65536:
        out.append(mask_bit | 126)
        out.extend(struct.pack("!H", length))
    else:
        out.append(mask_bit | 127)
        out.extend(struct.pack("!Q", length))
    if mask:
        key = os.urandom(4)
        out.extend(key)
        out.extend(bytes(b ^ key[i % 4] for i, b in enumerate(payload)))
    else:
        out.extend(payload)
    return bytes(out)


class MockCDPState:
    """Потокобезопасное состояние мока: вкладки, сессии, границы окна и журнал."""

    def __init__(self, catalog: dict[str, Any], port: int) -> None:
        self.catalog = catalog
        self.port = port
        self.lock = threading.RLock()
        self._seq = 0
        self.targets: dict[str, dict[str, Any]] = {}
        self.sessions: dict[str, str] = {}  # sessionId -> targetId
        self.window_bounds: dict[str, Any] = {
            "left": -3000,
            "top": 0,
            "width": 1920,
            "height": 1080,
            "windowState": "normal",
        }
        self.extensions: list[dict[str, Any]] = []
        self.events_log: list[dict[str, Any]] = []

    def next_id(self, prefix: str) -> str:
        with self.lock:
            self._seq += 1
            return f"{prefix}_{self._seq}"

    def record(self, kind: str, detail: dict[str, Any]) -> None:
        with self.lock:
            self.events_log.append({
                "ts": round(time.time(), 3),
                "kind": kind,
                **detail,
            })

    def find_page(self, url: str) -> dict[str, Any] | None:
        clean = (url or "").strip()
        for page in self.catalog.get("pages", []):
            page_url = str(page.get("url", "")).replace("{port}", str(self.port))
            if clean == page_url:
                return page
            # Разрешаем навигацию и по локальному http://127.0.0.1:<port>/page/<id>
            if clean == f"http://127.0.0.1:{self.port}/page/{page.get('id')}":
                return page
        return None

    def playlist_body(self, path: str) -> tuple[int, str, bytes]:
        playlists = self.catalog.get("playlists", {})
        if path in playlists:
            raw = str(playlists[path]).replace("{port}", str(self.port))
            ctype = "application/dash+xml" if path.endswith(".mpd") else "application/vnd.apple.mpegurl"
            return 200, ctype, raw.encode("utf-8")
        if path.startswith("/page/"):
            pid = path.split("/page/", 1)[1]
            for page in self.catalog.get("pages", []):
                if page.get("id") == pid:
                    html = f"<!doctype html><title>{page.get('title', pid)}</title><video></video>"
                    return 200, "text/html; charset=utf-8", html.encode("utf-8")
        return 404, "text/plain; charset=utf-8", b"not found"


class CDPMockHandler(BaseHTTPRequestHandler):
    server_version = "orc-mock-cdp/1.0"

    def log_message(self, fmt: str, *args: Any) -> None:
        # Тихий режим по умолчанию: не засоряем вывод селф-теста.
        if getattr(self.server, "verbose", False):
            super().log_message(fmt, *args)

    @property
    def state(self) -> MockCDPState:
        return self.server.cdp_state  # type: ignore[attr-defined]

    def _send_json(self, status: int, obj: Any) -> None:
        body = json.dumps(obj, ensure_ascii=False).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self) -> None:  # noqa: N802
        parsed = urlparse(self.path)
        upgrade = (self.headers.get("Upgrade") or "").lower()
        if upgrade == "websocket" and parsed.path.startswith("/devtools/"):
            self._handle_websocket()
            return

        port = self.state.port
        if parsed.path == "/json/version":
            self.state.record("http.version", {"path": parsed.path})
            self._send_json(200, {
                "Browser": "Chrome/138.0.0.0 (orc-mock-cdp)",
                "Protocol-Version": "1.3",
                "User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) orc-mock-cdp",
                "webSocketDebuggerUrl": f"ws://127.0.0.1:{port}/devtools/browser/mock",
            })
            return

        if parsed.path in ("/json", "/json/list"):
            with self.state.lock:
                items = [
                    {
                        "id": tid,
                        "type": "page",
                        "title": t.get("title", ""),
                        "url": t.get("url", "about:blank"),
                        "webSocketDebuggerUrl": f"ws://127.0.0.1:{port}/devtools/page/{tid}",
                    }
                    for tid, t in self.state.targets.items()
                ]
            self._send_json(200, items)
            return

        status, ctype, payload = self.state.playlist_body(parsed.path)
        self.state.record("http.media", {"path": parsed.path, "status": status})
        self.send_response(status)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    def _handle_websocket(self) -> None:
        sec_key = self.headers.get("Sec-WebSocket-Key")
        if not sec_key:
            self.send_error(400, "Missing Sec-WebSocket-Key")
            return
        accept = ws_accept_key(sec_key)
        resp = (
            "HTTP/1.1 101 Switching Protocols\r\n"
            "Upgrade: websocket\r\n"
            "Connection: Upgrade\r\n"
            f"Sec-WebSocket-Accept: {accept}\r\n\r\n"
        )
        self.connection.sendall(resp.encode("ascii"))
        self.close_connection = True
        send_lock = threading.Lock()

        def send_json_frame(msg: dict[str, Any]) -> None:
            raw = json.dumps(msg, ensure_ascii=False).encode("utf-8")
            frame = ws_build_frame(0x1, raw, mask=False)
            with send_lock:
                self.connection.sendall(frame)

        try:
            while True:
                opcode, payload = ws_read_frame(self.connection)
                if opcode == 0x8:  # Close
                    with send_lock:
                        try:
                            self.connection.sendall(ws_build_frame(0x8, b"", mask=False))
                        except OSError:
                            pass
                    break
                if opcode == 0x9:  # Ping -> Pong
                    with send_lock:
                        self.connection.sendall(ws_build_frame(0xA, payload, mask=False))
                    continue
                if opcode != 0x1:
                    continue
                req = json.loads(payload.decode("utf-8"))
                self._dispatch_cdp(req, send_json_frame)
        except (EOFError, OSError, ValueError):
            return

    def _emit_navigation_events(
        self,
        target: dict[str, Any],
        session_id: str | None,
        send_fn: Any,
    ) -> None:
        url = str(target.get("url") or "")
        if not url or url == "about:blank":
            return
        page = self.state.find_page(url)
        if page is not None:
            target["title"] = str(page.get("title") or url)
            target["durationSec"] = float(page.get("durationSec") or 0)
            target["drm"] = bool(page.get("drm"))
            target["cookies"] = list(page.get("cookies") or [])
        else:
            target["title"] = url

        nav_ev: dict[str, Any] = {
            "method": "Page.frameNavigated",
            "params": {
                "frame": {
                    "id": target.get("frameId", "frame_1"),
                    "url": url,
                    "mimeType": "text/html",
                }
            },
        }
        if session_id:
            nav_ev["sessionId"] = session_id
        send_fn(nav_ev)

        if page is None or not target.get("networkEnabled"):
            return

        for idx, item in enumerate(page.get("responses", []), start=1):
            stream_url = str(item.get("urlTemplate", "")).replace("{port}", str(self.state.port))
            ev: dict[str, Any] = {
                "method": "Network.responseReceived",
                "params": {
                    "requestId": f"req_{target['id']}_{idx}",
                    "type": "Media",
                    "response": {
                        "url": stream_url,
                        "status": int(item.get("status", 200)),
                        "mimeType": str(item.get("mimeType", "application/vnd.apple.mpegurl")),
                        "headers": {
                            "Content-Type": str(item.get("mimeType", "application/vnd.apple.mpegurl")),
                        },
                        "requestHeaders": {
                            "Referer": str(item.get("referer") or url),
                            "User-Agent": "Mozilla/5.0 orc-mock-cdp",
                        },
                    },
                },
            }
            if session_id:
                ev["sessionId"] = session_id
            send_fn(ev)
            self.state.record("cdp.responseReceived", {"url": stream_url, "sessionId": session_id or ""})

    def _dispatch_cdp(self, req: dict[str, Any], send_fn: Any) -> None:
        cmd_id = req.get("id")
        method = str(req.get("method") or "")
        params = req.get("params") or {}
        session_id = req.get("sessionId")
        self.state.record("cdp.call", {"method": method, "sessionId": session_id or ""})

        def reply(result: dict[str, Any]) -> None:
            msg: dict[str, Any] = {"id": cmd_id, "result": result}
            if session_id:
                msg["sessionId"] = session_id
            send_fn(msg)

        def reply_err(code: int, message: str) -> None:
            msg: dict[str, Any] = {"id": cmd_id, "error": {"code": code, "message": message}}
            if session_id:
                msg["sessionId"] = session_id
            send_fn(msg)

        target: dict[str, Any] | None = None
        if session_id:
            with self.state.lock:
                tid = self.state.sessions.get(str(session_id))
                if tid:
                    target = self.state.targets.get(tid)

        if method == "Target.createTarget":
            tid = self.state.next_id("target")
            init_url = str(params.get("url") or "about:blank")
            with self.state.lock:
                self.state.targets[tid] = {
                    "id": tid,
                    "frameId": f"frame_{tid}",
                    "url": init_url,
                    "title": "",
                    "durationSec": 0.0,
                    "drm": False,
                    "cookies": [],
                    "networkEnabled": False,
                }
            reply({"targetId": tid})
            return

        if method == "Target.attachToTarget":
            tid = str(params.get("targetId") or "")
            with self.state.lock:
                t = self.state.targets.get(tid)
                if t is None:
                    reply_err(-32602, f"Target not found: {tid}")
                    return
                sid = self.state.next_id("session")
                self.state.sessions[sid] = tid
            reply({"sessionId": sid})
            return

        if method == "Target.closeTarget":
            tid = str(params.get("targetId") or "")
            detached_sessions: list[str] = []
            with self.state.lock:
                existed = tid in self.state.targets
                self.state.targets.pop(tid, None)
                for sid, mapped_tid in list(self.state.sessions.items()):
                    if mapped_tid == tid:
                        detached_sessions.append(sid)
                        self.state.sessions.pop(sid, None)
            reply({"success": existed})
            for sid in detached_sessions:
                send_fn({
                    "method": "Target.detachedFromTarget",
                    "params": {"sessionId": sid, "targetId": tid},
                })
            return

        if method == "Page.enable":
            reply({})
            return

        if method == "Network.enable":
            if target is not None:
                target["networkEnabled"] = True
            reply({})
            if target is not None and target.get("url") and target.get("url") != "about:blank":
                self._emit_navigation_events(target, str(session_id) if session_id else None, send_fn)
            return

        if method == "Page.navigate":
            url = str(params.get("url") or "")
            if target is None:
                reply_err(-32000, "No attached target for session")
                return
            target["url"] = url
            reply({"frameId": target["frameId"], "loaderId": self.state.next_id("loader")})
            self._emit_navigation_events(target, str(session_id) if session_id else None, send_fn)
            return

        if method == "Network.getCookies":
            cookies = list(target.get("cookies") or []) if target is not None else []
            reply({"cookies": cookies})
            return

        if method == "Runtime.evaluate":
            expr = str(params.get("expression") or "")
            title = target.get("title", "") if target else ""
            dur = target.get("durationSec", 0.0) if target else 0.0
            is_drm = bool(target.get("drm")) if target else False
            if "drm" in expr.lower() or "keysystem" in expr.lower() or "mediaKeys" in expr:
                val: Any = {"title": title, "duration": dur, "drm": is_drm, "currentSrc": ""}
            elif "document.title" in expr and "{" not in expr:
                val = title
            else:
                val = {"title": title, "duration": dur, "drm": is_drm, "currentSrc": ""}
            reply({"result": {"type": "object" if isinstance(val, dict) else "string", "value": val}})
            return

        if method in ("Input.dispatchMouseEvent", "Input.dispatchKeyEvent", "Input.insertText"):
            self.state.record("cdp.input", {"method": method, "params": params})
            reply({})
            return

        if method == "Browser.getWindowForTarget":
            with self.state.lock:
                bounds = dict(self.state.window_bounds)
            reply({"windowId": 1, "bounds": bounds})
            return

        if method == "Browser.setWindowBounds":
            bounds = params.get("bounds") or {}
            with self.state.lock:
                for k in ("left", "top", "width", "height", "windowState"):
                    if k in bounds:
                        self.state.window_bounds[k] = bounds[k]
                snap = dict(self.state.window_bounds)
            self.state.record("cdp.windowBounds", snap)
            reply({})
            return

        if method == "Extensions.loadUnpacked":
            ext_path = Path(str(params.get("path") or ""))
            manifest_file = ext_path / "manifest.json"
            if not manifest_file.is_file():
                reply_err(-32000, f"manifest.json not found in {ext_path}")
                return
            try:
                manifest = json.loads(manifest_file.read_text(encoding="utf-8"))
            except Exception as exc:  # noqa: BLE001
                reply_err(-32000, f"invalid manifest.json: {exc}")
                return
            if manifest.get("manifest_version") != 3:
                reply_err(-32000, "Only Manifest V3 extensions are supported")
                return
            ext_id = f"ext_{ext_path.name}"
            info = {"id": ext_id, "name": manifest.get("name", ext_path.name), "path": str(ext_path)}
            with self.state.lock:
                self.state.extensions.append(info)
            reply({"id": ext_id})
            return

        reply({})


class CDPMockServer:
    """Обёртка над ThreadingHTTPServer, строго привязанная к 127.0.0.1."""

    def __init__(self, host: str = "127.0.0.1", port: int = 9222, verbose: bool = False) -> None:
        if host != "127.0.0.1":
            raise ValueError(f"cdp_mock обязан слушать строго 127.0.0.1, получено: {host!r}")
        catalog = load_catalog()
        self.httpd = ThreadingHTTPServer(("127.0.0.1", port), CDPMockHandler)
        actual_port = int(self.httpd.server_address[1])
        self.state = MockCDPState(catalog, actual_port)
        self.httpd.cdp_state = self.state  # type: ignore[attr-defined]
        self.httpd.verbose = verbose  # type: ignore[attr-defined]
        self._thread: threading.Thread | None = None

    @property
    def port(self) -> int:
        return self.state.port

    def start_background(self) -> None:
        self._thread = threading.Thread(target=self.httpd.serve_forever, daemon=True)
        self._thread.start()

    def stop(self) -> None:
        self.httpd.shutdown()
        self.httpd.server_close()
        if self._thread is not None:
            self._thread.join(timeout=3.0)

    def write_last_run(self, ok: bool, checks: list[str]) -> None:
        report = {
            "ok": ok,
            "host": "127.0.0.1",
            "port": self.port,
            "checks": checks,
            "eventsCount": len(self.state.events_log),
            "timestamp": round(time.time(), 3),
        }
        LAST_RUN_PATH.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")


# ---- Встроенный WS-клиент для --selftest ----

class _SimpleWSClient:
    def __init__(self, ws_url: str) -> None:
        parsed = urlparse(ws_url)
        if parsed.hostname != "127.0.0.1":
            raise ValueError(f"селф-тест разрешает только 127.0.0.1, получено: {ws_url}")
        port = parsed.port or 9222
        path = parsed.path or "/"
        self.sock = socket.create_connection(("127.0.0.1", port), timeout=5.0)
        key = base64.b64encode(os.urandom(16)).decode("ascii")
        req = (
            f"GET {path} HTTP/1.1\r\n"
            f"Host: 127.0.0.1:{port}\r\n"
            "Upgrade: websocket\r\n"
            "Connection: Upgrade\r\n"
            f"Sec-WebSocket-Key: {key}\r\n"
            "Sec-WebSocket-Version: 13\r\n\r\n"
        )
        self.sock.sendall(req.encode("ascii"))
        resp = b""
        while b"\r\n\r\n" not in resp:
            chunk = self.sock.recv(1024)
            if not chunk:
                raise RuntimeError("сервер закрыл соединение при рукопожатии")
            resp += chunk
        header_part, leftover = resp.split(b"\r\n\r\n", 1)
        if b"101" not in header_part.splitlines()[0]:
            raise RuntimeError(f"неожиданный ответ WS: {header_part!r}")
        if leftover:
            raise RuntimeError("неожиданные байты до начала обмена")
        self._id = 0

    def send_cmd(self, method: str, params: dict[str, Any] | None = None, session_id: str | None = None) -> int:
        self._id += 1
        msg: dict[str, Any] = {"id": self._id, "method": method, "params": params or {}}
        if session_id:
            msg["sessionId"] = session_id
        raw = json.dumps(msg).encode("utf-8")
        self.sock.sendall(ws_build_frame(0x1, raw, mask=True))
        return self._id

    def recv_json(self) -> dict[str, Any]:
        while True:
            opcode, payload = ws_read_frame(self.sock)
            if opcode == 0x9:
                self.sock.sendall(ws_build_frame(0xA, payload, mask=True))
                continue
            if opcode == 0x1:
                return json.loads(payload.decode("utf-8"))
            if opcode == 0x8:
                raise EOFError("WS закрыт")

    def call(self, method: str, params: dict[str, Any] | None = None, session_id: str | None = None) -> tuple[dict[str, Any], list[dict[str, Any]]]:
        cid = self.send_cmd(method, params, session_id)
        events: list[dict[str, Any]] = []
        while True:
            msg = self.recv_json()
            if msg.get("id") == cid:
                if "error" in msg:
                    raise RuntimeError(f"ошибка CDP {method}: {msg['error']}")
                return msg.get("result") or {}, events
            events.append(msg)

    def close(self) -> None:
        try:
            self.sock.sendall(ws_build_frame(0x8, b"", mask=True))
        except OSError:
            pass
        self.sock.close()


def run_selftest() -> int:
    srv = CDPMockServer(host="127.0.0.1", port=0, verbose=False)
    srv.start_background()
    checks: list[str] = []
    try:
        base_http = f"http://127.0.0.1:{srv.port}"
        with urllib.request.urlopen(f"{base_http}/json/version", timeout=5.0) as resp:
            ver = json.loads(resp.read().decode("utf-8"))
        ws_url = ver.get("webSocketDebuggerUrl", "")
        if not ws_url.startswith(f"ws://127.0.0.1:{srv.port}/"):
            raise AssertionError(f"некорректный webSocketDebuggerUrl: {ws_url}")
        checks.append("GET /json/version -> webSocketDebuggerUrl на 127.0.0.1")

        cli = _SimpleWSClient(ws_url)
        try:
            res, _ = cli.call("Target.createTarget", {"url": "about:blank"})
            target_id = res["targetId"]
            att, _ = cli.call("Target.attachToTarget", {"targetId": target_id, "flatten": True})
            session_id = att["sessionId"]
            checks.append("Target.createTarget + Target.attachToTarget(flatten=true)")

            cli.call("Page.enable", {}, session_id=session_id)
            cli.call("Network.enable", {}, session_id=session_id)

            # 1. Прямой HLS + cookies
            _, _ = cli.call("Page.navigate", {"url": "https://cinema.example/watch/hls-direct"}, session_id=session_id)
            seen_urls: list[str] = []
            deadline = time.time() + 3.0
            while len(seen_urls) < 1 and time.time() < deadline:
                ev = cli.recv_json()
                if ev.get("method") == "Network.responseReceived":
                    seen_urls.append(ev["params"]["response"]["url"])
            expected_direct = f"{base_http}/media/direct/index.m3u8"
            if expected_direct not in seen_urls:
                raise AssertionError(f"не получен ожидаемый HLS URL {expected_direct}: {seen_urls}")
            ck_res, _ = cli.call("Network.getCookies", {}, session_id=session_id)
            if not any(c.get("name") == "sid" for c in ck_res.get("cookies", [])):
                raise AssertionError(f"куки сценария не получены: {ck_res}")
            checks.append("Page.navigate(hls-direct) -> Network.responseReceived(.m3u8) + cookies")

            # 2. Мастер-плейлист с несколькими качествами
            _, nav_events = cli.call("Page.navigate", {"url": "https://cinema.example/watch/hls-master"}, session_id=session_id)
            master_urls = [
                e["params"]["response"]["url"]
                for e in nav_events
                if e.get("method") == "Network.responseReceived"
            ]
            while not master_urls:
                ev = cli.recv_json()
                if ev.get("method") == "Network.responseReceived":
                    master_urls.append(ev["params"]["response"]["url"])
            master_url = master_urls[0]
            with urllib.request.urlopen(master_url, timeout=5.0) as mresp:
                m3u8_text = mresp.read().decode("utf-8")
            if "BANDWIDTH=18500000" not in m3u8_text or "RESOLUTION=3840x2160" not in m3u8_text:
                raise AssertionError(f"мастер-плейлист не содержит вариантов качества: {m3u8_text}")
            checks.append("Page.navigate(hls-master) -> мастер-плейлист с 480p/1080p/2160p")

            # 3. DASH (.mpd)
            _, dash_events = cli.call("Page.navigate", {"url": "https://cinema.example/watch/dash"}, session_id=session_id)
            dash_urls = [
                e["params"]["response"]["url"]
                for e in dash_events
                if e.get("method") == "Network.responseReceived"
            ]
            while not dash_urls:
                ev = cli.recv_json()
                if ev.get("method") == "Network.responseReceived":
                    dash_urls.append(ev["params"]["response"]["url"])
            if not dash_urls[0].endswith(".mpd"):
                raise AssertionError(f"ожидался .mpd, получено: {dash_urls}")
            checks.append("Page.navigate(dash) -> Network.responseReceived(.mpd)")

            # 4. DRM-манифест + Runtime.evaluate + setWindowBounds + closeTarget
            _, drm_events = cli.call("Page.navigate", {"url": "https://drm.example/watch/movie"}, session_id=session_id)
            drm_urls = [
                e["params"]["response"]["url"]
                for e in drm_events
                if e.get("method") == "Network.responseReceived"
            ]
            while not drm_urls:
                ev = cli.recv_json()
                if ev.get("method") == "Network.responseReceived":
                    drm_urls.append(ev["params"]["response"]["url"])
            with urllib.request.urlopen(drm_urls[0], timeout=5.0) as dresp:
                drm_text = dresp.read().decode("utf-8")
            if "SAMPLE-AES" not in drm_text or "com.widevine.alpha" not in drm_text:
                raise AssertionError(f"DRM-маркер не найден: {drm_text}")
            eval_res, _ = cli.call("Runtime.evaluate", {"expression": "({drm: true})"}, session_id=session_id)
            if not eval_res.get("result", {}).get("value", {}).get("drm"):
                raise AssertionError(f"Runtime.evaluate не вернул признак DRM: {eval_res}")
            cli.call("Browser.setWindowBounds", {"windowId": 1, "bounds": {"left": -3000, "top": 0}})
            # 5. Extensions.loadUnpacked (MV3 -> ok, MV2 -> отказ)
            import tempfile
            with tempfile.TemporaryDirectory(prefix="orc-cdp-ext-") as tmpdir:
                mv3_dir = Path(tmpdir) / "ublock-mv3"
                mv3_dir.mkdir()
                (mv3_dir / "manifest.json").write_text(
                    json.dumps({"manifest_version": 3, "name": "uBlock Lite", "version": "1.0.0"}),
                    encoding="utf-8",
                )
                ext_res, _ = cli.call("Extensions.loadUnpacked", {"path": str(mv3_dir)})
                if not str(ext_res.get("id", "")).startswith("ext_"):
                    raise AssertionError(f"MV3 расширение не загружено: {ext_res}")

                mv2_dir = Path(tmpdir) / "legacy-mv2"
                mv2_dir.mkdir()
                (mv2_dir / "manifest.json").write_text(
                    json.dumps({"manifest_version": 2, "name": "Old Ext", "version": "0.1"}),
                    encoding="utf-8",
                )
                mv2_failed = False
                try:
                    cli.call("Extensions.loadUnpacked", {"path": str(mv2_dir)})
                except RuntimeError:
                    mv2_failed = True
                if not mv2_failed:
                    raise AssertionError("MV2 расширение должно отклоняться моком CDP")
            checks.append("Extensions.loadUnpacked (MV3 принят, MV2 отклонён)")

            close_res, _ = cli.call("Target.closeTarget", {"targetId": target_id})
            if not close_res.get("success"):
                raise AssertionError("Target.closeTarget не закрыл вкладку")
            checks.append("DRM-сценарий + Runtime.evaluate + Browser.setWindowBounds + Target.closeTarget")
        finally:
            cli.close()

        srv.write_last_run(True, checks)
        print(f"cdp_mock selftest ok: {len(checks)} проверок на 127.0.0.1:{srv.port}")
        for item in checks:
            print(f"  ok  {item}")
        return 0
    except Exception as exc:
        srv.write_last_run(False, checks)
        print(f"cdp_mock selftest FAIL: {exc}", file=sys.stderr)
        return 1
    finally:
        srv.stop()


def main() -> int:
    parser = argparse.ArgumentParser(description="Мок CDP для фонового браузера orc (127.0.0.1)")
    parser.add_argument("--host", default="127.0.0.1", help="адрес прослушивания (разрешён только 127.0.0.1)")
    parser.add_argument("--port", type=int, default=9222, help="TCP-порт на 127.0.0.1 (по умолчанию 9222)")
    parser.add_argument("--selftest", action="store_true", help="запустить самопроверку без Chrome и выйти")
    parser.add_argument("--verbose", action="store_true", help="подробный HTTP-лог")
    args = parser.parse_args()

    if args.host != "127.0.0.1":
        print("ошибка: cdp_mock разрешено слушать только на 127.0.0.1", file=sys.stderr)
        return 2

    if args.selftest:
        return run_selftest()

    srv = CDPMockServer(host="127.0.0.1", port=args.port, verbose=args.verbose)
    print(f"orc mock-cdp слушает ws://127.0.0.1:{srv.port}/devtools/browser/mock (Ctrl+C для выхода)")
    try:
        srv.httpd.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        srv.stop()
    return 0


if __name__ == "__main__":
    sys.exit(main())
