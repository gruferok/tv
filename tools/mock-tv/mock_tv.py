#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""Мок телевизора Samsung (P-07 из docs/14-plan-full.md).

Зачем: дать заказчику и агенту живой тренажёр ТВ без железа — проверить протокол
удалённого управления, запуск приложений и раздачу HLS/Range, не выходя из песочницы.

Что поднимает (только 127.0.0.1, никаких внешних зависимостей и обращений в интернет):

  * WS  /api/v2/channels/samsung.remote.control — как у настоящего ТВ 2016+ (8001, ws);
    на 8002 (wss) — только если найден сертификат tools/mock-tv/localhost.pem,
    иначе порт пропускается с пометкой в отчёте (так требует план).
  * REST GET  /api/v2/                  — device-info;
  * REST POST /api/v2/applications/<id> — запуск приложения;
  * GET  /hls/master.m3u8 и /hls/seg*.ts — приёмник HLS с поддержкой Range.

Поддерживаемые методы WS (то, что шлёт internal/tvctl реальными ТВ-командами):
  ms.remote.control  → params.Cmd = Click|Press|Release, DataOfCmd — ключ пульта;
  ms.channel.emit    → event = ed.apps.launch (открыть адрес в браузере ТВ);
  ms.channel.connect → клиент просит подтверждение паринга.
Каждый ответ содержит data.token — как у ТВ 2018+, чтобы orc запомнил токен паринга.

Журнал: всё, что пришло, складывается в список событий и пишется в
tools/mock-tv/last-run.json (и печатается сводкой при остановке). Файл —
локальный артефакт прогона (в нём device_id, номера портов и тайминги, то есть
он не воспроизводится байт-в-байт), поэтому в git он не хранится: см. .gitignore.

Требуется Python 3.8+ (проверено разбором под 3.8/3.9 и прогоном на 3.11):
аннотации вида `int | None` живут только как строки благодаря
`from __future__ import annotations`, поэтому 3.10 для них не нужен.

Запуск:
  python3 tools/mock-tv/mock_tv.py              # поднять мок и ждать Ctrl+C
  python3 tools/mock-tv/mock_tv.py --selftest   # самопроверка без человека: 0 = ок
  python3 tools/mock-tv/mock_tv.py --port 8001 --wss-port 8002

Ограничения (честно, чтобы не было сюрпризов):
  * это МОК, а не эмулятор Tizen: приложения не запускаются, картинки нет;
  * TLS только если рядом лежит localhost.pem (сертификат + ключ в одном файле);
  * WebSocket-сервер написан на stdlib специально: в проекте не должно быть
    внешних зависимостей (AGENTS.md §1).
"""
from __future__ import annotations

import argparse
import base64
import hashlib
import json
import os
import socket
import ssl
import struct
import sys
import threading
import time
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Any
from urllib.parse import parse_qs, urlparse

HERE = Path(__file__).resolve().parent
LAST_RUN = HERE / "last-run.json"
CERT = HERE / "localhost.pem"  # сертификат+ключ одним файлом (как у openssl req -newkey)

WS_PATH = "/api/v2/channels/samsung.remote.control"
WS_GUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
PAIRING_TOKEN = "12345678"  # «разрешение» пользователя, как будто он нажал Allow

# Служебный маркер: кадр обработан на уровне протокола (ping→pong) и не является
# сообщением приложения. Отделён от b"" намеренно: пустая строка — это всё ещё данные.
WS_SKIP = object()
ALLOWED_KEYS = {
    "KEY_POWER", "KEY_HOME", "KEY_UP", "KEY_DOWN", "KEY_LEFT", "KEY_RIGHT",
    "KEY_ENTER", "KEY_RETURN", "KEY_PLAY", "KEY_PAUSE", "KEY_STOP", "KEY_VOLUP",
    "KEY_VOLDOWN", "KEY_MUTE", "KEY_CHUP", "KEY_CHDOWN", "KEY_MENU", "KEY_EXIT",
}


class Journal:
    """Потокобезопасный журнал событий мока."""

    def __init__(self) -> None:
        self._lock = threading.Lock()
        self.events: list[dict[str, Any]] = []
        self.started = time.time()

    def add(self, kind: str, **fields: Any) -> dict[str, Any]:
        rec = {"t": round(time.time() - self.started, 4), "kind": kind}
        rec.update(fields)
        with self._lock:
            self.events.append(rec)
        return rec

    def snapshot(self) -> list[dict[str, Any]]:
        with self._lock:
            return list(self.events)

    def count(self, kind: str) -> int:
        return sum(1 for e in self.snapshot() if e["kind"] == kind)


class MockTV:
    """Сервер мока: REST + HLS/Range + WS в одном HTTP-сервере."""

    def __init__(self, host: str = "127.0.0.1", port: int = 0,
                 wss_port: int | None = None) -> None:
        if host not in ("127.0.0.1", "localhost"):
            # План запрещает слушать что-то кроме loopback: мок не должен светиться в LAN.
            raise ValueError("мок слушает только 127.0.0.1")
        self.host = host
        self.journal = Journal()
        self.device_id = str(uuid.uuid4())
        self.sessions: list[dict[str, Any]] = []
        self._lock = threading.Lock()

        self.httpd = ThreadingHTTPServer((host, port), _handler_class())
        self.httpd.daemon_threads = True
        self.httpd.tv = self          # обработчик берёт журнал и сессии отсюда
        self.port = self.httpd.server_address[1]

        self.tls = self._make_tls()
        self.wss_port: int | None = None
        self.wss_server: ThreadingHTTPServer | None = None
        if self.tls is not None:
            want = wss_port if wss_port is not None else 0
            self.wss_server = ThreadingHTTPServer((host, want), _handler_class())
            self.wss_server.daemon_threads = True
            self.wss_server.tv = self
            self.wss_server.socket = self.tls.wrap_socket(
                self.wss_server.socket, server_side=True)
            self.wss_port = self.wss_server.server_address[1]

        self._threads: list[threading.Thread] = []

    # --- TLS ---------------------------------------------------------------
    def _make_tls(self) -> ssl.SSLContext | None:
        if not CERT.exists():
            return None
        ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        try:
            ctx.load_cert_chain(str(CERT))
        except ssl.SSLError:
            return None
        return ctx

    # --- жизненный цикл ----------------------------------------------------
    def start(self) -> "MockTV":
        for srv in (self.httpd, self.wss_server):
            if srv is None:
                continue
            t = threading.Thread(target=srv.serve_forever, daemon=True)
            t.start()
            self._threads.append(t)
        self.journal.add("start", port=self.port, wss_port=self.wss_port,
                         tls=bool(self.tls))
        return self

    def stop(self) -> None:
        for srv in (self.httpd, self.wss_server):
            if srv is None:
                continue
            try:
                srv.shutdown()
                srv.server_close()
            except Exception:
                pass
        self.journal.add("stop")

    def base(self, scheme: str = "http") -> str:
        port = self.port if scheme == "http" else (self.wss_port or self.port)
        return f"{scheme}://{self.host}:{port}"

    # --- отчёт -------------------------------------------------------------
    def report(self, selftest: bool = False) -> dict[str, Any]:
        ev = self.journal.snapshot()
        rep = {
            "selftest": selftest,
            "ok": None,
            "http_port": self.port,
            "wss_port": self.wss_port,
            "wss_skipped": self.tls is None,
            "wss_skip_reason": (None if self.tls is not None else
                                f"нет сертификата {CERT.name} — wss-порт пропущен"),
            "device_id": self.device_id,
            "events": ev,
            "counts": {
                "ws_open": sum(1 for e in ev if e["kind"] == "ws_open"),
                "keys": sum(1 for e in ev if e["kind"] == "key"),
                "launches": sum(1 for e in ev if e["kind"] == "app_launch"),
                "emits": sum(1 for e in ev if e["kind"] == "channel_emit"),
                "range": sum(1 for e in ev if e["kind"] == "hls_range"),
                "hls": sum(1 for e in ev if e["kind"] == "hls"),
            },
            "clients_total": len(self.sessions),
        }
        return rep


def _handler_class():
    """Фабрика обработчика: нужен доступ к MockTV из BaseHTTPRequestHandler."""

    class Handler(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"
        server_version = "MockTV/1.0"

        @property
        def tv(self):
            return self.server.tv

        # BaseHTTPRequestHandler зовёт log_message на каждый запрос; в моке журнал свой.
        def log_message(self, fmt, *args):  # noqa: A003 - имя из stdlib
            self.tv.journal.add("http_log", line=fmt % args)

        # --- маршрутизация -------------------------------------------------
        def do_GET(self):  # noqa: N802 - имя из stdlib
            u = urlparse(self.path)
            q = parse_qs(u.query)
            if u.path == "/api/v2/":
                self._json({"device": {
                    "name": "MockTV", "modelName": "UE43MOCK", "type": "Samsung SmartTV",
                    "wifiMac": "AA:BB:CC:DD:EE:FF", "networkType": "wired",
                    "resolution": "3840x2160", "firmwareVersion": "T-MSMDEUC-1.0",
                }, "id": self.tv.device_id, "name": "MockTV [Mock]", "version": "2.0.25"})
                return
            if u.path == WS_PATH:
                if self.headers.get("Upgrade", "").lower() == "websocket":
                    self._ws_handshake(q)
                    return
                self._json({"error": "websocket upgrade required"}, status=400)
                return
            if u.path == "/hls/master.m3u8":
                self.tv.journal.add("hls", path=u.path, range=self.headers.get("Range"))
                body = (b"#EXTM3U\n#EXT-X-VERSION:3\n"
                        b"#EXT-X-STREAM-INF:BANDWIDTH=800000\nseg0.ts\n"
                        b"#EXT-X-STREAM-INF:BANDWIDTH=2400000\nseg1.ts\n")
                self._bytes(body, "application/vnd.apple.mpegurl")
                return
            if u.path.startswith("/hls/") and u.path.endswith(".ts"):
                self._range_segment(u.path)
                return
            self.tv.journal.add("http_404", path=u.path)
            self._json({"error": "not found", "path": u.path}, status=404)

        def do_POST(self):  # noqa: N802 - имя из stdlib
            u = urlparse(self.path)
            length = int(self.headers.get("Content-Length") or 0)
            if length:
                self.rfile.read(length)
            if u.path.startswith("/api/v2/applications/"):
                app_id = u.path[len("/api/v2/applications/"):]
                if not app_id:
                    self._json({"error": "appId не задан"}, status=400)
                    return
                self.tv.journal.add("app_launch", app_id=app_id)
                self._json({"id": app_id, "name": app_id, "state": "running"}, status=201)
                return
            self.tv.journal.add("http_404", path=u.path, method="POST")
            self._json({"error": "not found", "path": u.path}, status=404)

        # --- HLS + Range ---------------------------------------------------
        def _range_segment(self, path: str) -> None:
            payload = bytes(range(256)) * 40  # 10240 байт «сегмента»
            rng = self.headers.get("Range") or ""
            if not rng.startswith("bytes="):
                self.tv.journal.add("hls", path=path, range=None, bytes=len(payload))
                self._bytes(payload, "video/mp2t")
                return
            spec = rng[len("bytes="):].split(",")[0].strip()
            start_s, _, end_s = spec.partition("-")
            try:
                if not start_s and not end_s:
                    # Пустая форма «Range: bytes=» не задаёт ни диапазон, ни suffix:
                    # это не запрос «весь файл», а невалидный заголовок.
                    # Отвечаем как на любой невыполнимый Range — 416 + полный размер.
                    self.tv.journal.add("hls_range_bad", path=path, range=rng)
                    self.send_response(416)
                    self.send_header("Content-Range", f"bytes */{len(payload)}")
                    self.send_header("Content-Length", "0")
                    self.end_headers()
                    return
                if not start_s and end_s:
                    # suffix-range «bytes=-N»: последние N байт, а не первые N+1.
                    # Раньше пустой start_s превращался в 0, и клиент получал 206
                    # с Content-Range «bytes 0-100/10240» вместо «10140-10239» —
                    # плеер, докачивающий хвост сегмента, тихо портил картинку.
                    n = int(end_s)
                    if n <= 0:
                        self.tv.journal.add("hls_range_bad", path=path, range=rng)
                        self.send_response(416)
                        self.send_header("Content-Range", f"bytes */{len(payload)}")
                        self.send_header("Content-Length", "0")
                        self.end_headers()
                        return
                    start = max(0, len(payload) - n)
                    end = len(payload) - 1
                else:
                    start = int(start_s) if start_s else 0
                    end = int(end_s) if end_s else len(payload) - 1
            except ValueError:
                # RFC 9110: на невыполнимый Range отвечаем 416 и обязательно
                # сообщаем полный размер через Content-Range (раньше заголовка не было).
                self.tv.journal.add("hls_range_bad", path=path, range=rng)
                self.send_response(416)
                self.send_header("Content-Range", f"bytes */{len(payload)}")
                self.send_header("Content-Length", "0")
                self.end_headers()
                return
            end = min(end, len(payload) - 1)
            if start > end or start >= len(payload):
                self.tv.journal.add("hls_range_bad", path=path, range=rng)
                self.send_response(416)
                self.send_header("Content-Range", f"bytes */{len(payload)}")
                self.send_header("Content-Length", "0")
                self.end_headers()
                return
            chunk = payload[start:end + 1]
            self.tv.journal.add("hls_range", path=path, range=rng, start=start,
                           end=end, bytes=len(chunk))
            self.send_response(206)
            self.send_header("Content-Type", "video/mp2t")
            self.send_header("Content-Range", f"bytes {start}-{end}/{len(payload)}")
            self.send_header("Accept-Ranges", "bytes")
            self.send_header("Content-Length", str(len(chunk)))
            self.end_headers()
            self.wfile.write(chunk)

        # --- ответы --------------------------------------------------------
        def _json(self, obj: Any, status: int = 200) -> None:
            body = json.dumps(obj, ensure_ascii=False).encode()
            self._bytes(body, "application/json; charset=utf-8", status)

        def _bytes(self, body: bytes, ctype: str, status: int = 200) -> None:
            self.send_response(status)
            self.send_header("Content-Type", ctype)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        # --- WebSocket -----------------------------------------------------
        def _ws_handshake(self, q: dict[str, list[str]]) -> None:
            key = self.headers.get("Sec-WebSocket-Key", "")
            if not key:
                self._json({"error": "нет Sec-WebSocket-Key"}, status=400)
                return
            accept = base64.b64encode(
                hashlib.sha1((key + WS_GUID).encode()).digest()).decode()
            self.send_response(101)
            self.send_header("Upgrade", "websocket")
            self.send_header("Connection", "Upgrade")
            self.send_header("Sec-WebSocket-Accept", accept)
            self.end_headers()
            name64 = (q.get("name") or [""])[0]
            token_in = (q.get("token") or [""])[0]
            try:
                name = base64.b64decode(name64).decode() if name64 else ""
            except Exception:
                name = ""
            sess = {"name": name, "token_in": token_in, "port": self.server.server_address[1]}
            with self.tv._lock:
                self.tv.sessions.append(sess)
            self.tv.journal.add("ws_open", name=name, token_in=token_in,
                           port=self.server.server_address[1])
            # ТВ 2018+ на этом шаге присылает токен паринга (data.token) — orc его ловит.
            self._ws_send({"event": "ms.channel.connect",
                           "data": {"token": PAIRING_TOKEN, "clients": [{"name": name}]}})
            try:
                while True:
                    payload = self._ws_recv()
                    if payload is None:
                        break
                    if payload is WS_SKIP:
                        # ping/pong уже обработаны на уровне кадров; это НЕ «пустое
                        # сообщение» и не повод отвечать клиенту {"error":"bad json"}.
                        continue
                    self._ws_dispatch(payload, sess)
            except (ConnectionError, OSError):
                pass
            finally:
                self.tv.journal.add("ws_close", name=name)
                try:
                    self.close_connection = True
                except Exception:
                    pass

        def _ws_dispatch(self, payload: bytes, sess: dict[str, Any]) -> None:
            try:
                msg = json.loads(payload.decode("utf-8"))
            except Exception:
                self.tv.journal.add("ws_bad_json", raw=payload[:200].decode("utf-8", "replace"))
                self._ws_send({"event": "error", "data": {"message": "bad json"}})
                return
            method = msg.get("method") or ""
            params = msg.get("params") or {}
            if method == "ms.remote.control":
                cmd = str(params.get("Cmd") or "")
                key = str(params.get("DataOfCmd") or "")
                if cmd not in ("Click", "Press", "Release"):
                    self.tv.journal.add("key_bad", cmd=cmd, key=key)
                    self._ws_send({"event": "ms.remote.control",
                                   "data": {"error": f"неизвестный Cmd: {cmd}"}})
                    return
                self.tv.journal.add("key", cmd=cmd, key=key, known=key in ALLOWED_KEYS)
                self._ws_send({"event": "ms.remote.control",
                               "data": {"token": PAIRING_TOKEN, "Cmd": cmd, "DataOfCmd": key}})
                return
            if method == "ms.channel.emit":
                event = str(params.get("event") or "")
                data = params.get("data") or {}
                self.tv.journal.add("channel_emit", event=event,
                               app_id=str(data.get("appId") or ""),
                               meta=str(data.get("metaTag") or ""))
                self._ws_send({"event": "ms.channel.emit",
                               "data": {"token": PAIRING_TOKEN, "event": event}})
                return
            if method == "ms.channel.connect":
                sess["token_in"] = str((params.get("data") or {}).get("token") or sess["token_in"])
                self._ws_send({"event": "ms.channel.connect",
                               "data": {"token": PAIRING_TOKEN, "clients": [{"name": sess["name"]}]}})
                return
            self.tv.journal.add("ws_unknown", method=method)
            self._ws_send({"event": "error", "data": {"message": f"unknown method {method}"}})

        def _ws_recv(self) -> bytes | None | object:
            head = self._read_exact(2)
            if not head:
                return None
            b1, b2 = head[0], head[1]
            opcode = b1 & 0x0F
            masked = b2 & 0x80
            ln = b2 & 0x7F
            if ln == 126:
                ln = struct.unpack("!H", self._read_exact(2))[0]
            elif ln == 127:
                ln = struct.unpack("!Q", self._read_exact(8))[0]
            mask = self._read_exact(4) if masked else b"\x00\x00\x00\x00"
            data = self._read_exact(ln) if ln else b""
            if data is None:
                return None
            data = bytes(c ^ mask[i % 4] for i, c in enumerate(data))
            if opcode == 0x8:  # close
                return None
            if opcode == 0x9:  # ping → pong (служебный кадр, в диспетчер не идёт)
                self._ws_frame(0xA, data)
                return WS_SKIP
            if opcode == 0xA:  # pong — такой же служебный кадр
                return WS_SKIP
            return data

        def _read_exact(self, n: int) -> bytes | None:
            buf = b""
            while len(buf) < n:
                chunk = self.rfile.read(n - len(buf))
                if not chunk:
                    return None
                buf += chunk
            return buf

        def _ws_send(self, obj: dict[str, Any]) -> None:
            self._ws_frame(0x1, json.dumps(obj, ensure_ascii=False).encode())

        def _ws_frame(self, opcode: int, payload: bytes) -> None:
            header = bytes([0x80 | opcode])
            n = len(payload)
            if n < 126:
                header += bytes([n])
            elif n < 65536:
                header += bytes([126]) + struct.pack("!H", n)
            else:
                header += bytes([127]) + struct.pack("!Q", n)
            self.wfile.write(header + payload)
            self.wfile.flush()

    return Handler


# --- клиент для самопроверки (тот же stdlib, без внешних зависимостей) -----
class MiniWS:
    """Минимальный WebSocket-клиент: только то, что нужно селф-тесту."""

    def __init__(self, host: str, port: int, path: str, tls: bool = False) -> None:
        self.sock = socket.create_connection((host, port), timeout=5)
        if tls:
            ctx = ssl._create_unverified_context()  # самоподписанный серт мока
            self.sock = ctx.wrap_socket(self.sock, server_hostname=host)
        key = base64.b64encode(os.urandom(16)).decode()
        req = (f"GET {path} HTTP/1.1\r\nHost: {host}:{port}\r\n"
               "Upgrade: websocket\r\nConnection: Upgrade\r\n"
               f"Sec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\n\r\n")
        self.sock.sendall(req.encode())
        head = b""
        while b"\r\n\r\n" not in head:
            chunk = self.sock.recv(4096)
            if not chunk:
                raise ConnectionError("сервер закрыл соединение на handshake")
            head += chunk
        status = head.split(b"\r\n", 1)[0].decode()
        if "101" not in status:
            raise ConnectionError(f"handshake не 101: {status}")
        self._buf = head.split(b"\r\n\r\n", 1)[1]

    def send(self, obj: dict[str, Any]) -> None:
        payload = json.dumps(obj, ensure_ascii=False).encode()
        mask = os.urandom(4)
        n = len(payload)
        header = bytes([0x81])
        if n < 126:
            header += bytes([0x80 | n])
        elif n < 65536:
            header += bytes([0x80 | 126]) + struct.pack("!H", n)
        else:
            header += bytes([0x80 | 127]) + struct.pack("!Q", n)
        masked = bytes(c ^ mask[i % 4] for i, c in enumerate(payload))
        self.sock.sendall(header + mask + masked)

    def send_frame(self, opcode: int, payload: bytes = b"") -> None:
        """Отправить кадр вручную — нужно, чтобы проверить служебные ping/pong."""
        mask = os.urandom(4)
        n = len(payload)
        header = bytes([0x80 | opcode])
        if n < 126:
            header += bytes([0x80 | n])
        elif n < 65536:
            header += bytes([0x80 | 126]) + struct.pack("!H", n)
        else:
            header += bytes([0x80 | 127]) + struct.pack("!Q", n)
        masked = bytes(c ^ mask[i % 4] for i, c in enumerate(payload))
        self.sock.sendall(header + mask + masked)

    def recv_frame(self) -> tuple[int, bytes]:
        """Прочитать кадр целиком: (opcode, payload). В отличие от recv() не требует JSON."""
        head = self._read(2)
        opcode = head[0] & 0x0F
        ln = head[1] & 0x7F
        if ln == 126:
            ln = struct.unpack("!H", self._read(2))[0]
        elif ln == 127:
            ln = struct.unpack("!Q", self._read(8))[0]
        data = self._read(ln) if ln else b""
        return opcode, data

    def recv(self) -> dict[str, Any]:
        _opcode, data = self.recv_frame()
        return json.loads(data.decode("utf-8"))

    def _read(self, n: int) -> bytes:
        while len(self._buf) < n:
            chunk = self.sock.recv(4096)
            if not chunk:
                raise ConnectionError("сервер закрыл соединение")
            self._buf += chunk
        out, self._buf = self._buf[:n], self._buf[n:]
        return out

    def close(self) -> None:
        try:
            self.sock.sendall(bytes([0x88, 0x80]) + os.urandom(4))
        except Exception:
            pass
        try:
            self.sock.close()
        except Exception:
            pass


def _http_get(host: str, port: int, path: str, headers: dict[str, str] | None = None,
              method: str = "GET") -> tuple[int, dict[str, str], bytes]:
    import http.client

    conn = http.client.HTTPConnection(host, port, timeout=5)
    conn.request(method, path, headers=headers or {})
    resp = conn.getresponse()
    body = resp.read()
    hdrs = {k.lower(): v for k, v in resp.getheaders()}
    conn.close()
    return resp.status, hdrs, body


def selftest() -> int:
    """Самопроверка: поднимаем мок и проходим весь путь клиентом из этого же модуля."""
    checks: list[tuple[str, bool, str]] = []

    def check(name: str, ok: bool, detail: str = "") -> None:
        checks.append((name, ok, detail))
        print(f"  {'✓' if ok else '✗'} {name}{(' — ' + detail) if detail and not ok else ''}")

    tv = MockTV(port=0).start()
    try:
        host = tv.host

        # 1) device-info
        st, _, body = _http_get(host, tv.port, "/api/v2/")
        info = json.loads(body or b"{}")
        check("REST GET /api/v2/ отвечает 200 и содержит device",
              st == 200 and "device" in info, f"status={st}")

        # 2) запуск приложения
        st, _, body = _http_get(host, tv.port, "/api/v2/applications/YouTube",
                                method="POST")
        check("REST POST /api/v2/applications/<id> отвечает 201",
              st == 201, f"status={st}")

        # 3) HLS-манифест и Range
        st, _, body = _http_get(host, tv.port, "/hls/master.m3u8")
        check("HLS-манифест отдаётся", st == 200 and b"#EXTM3U" in body, f"status={st}")
        st, hdrs, body = _http_get(host, tv.port, "/hls/seg0.ts",
                                   headers={"Range": "bytes=0-99"})
        check("Range-запрос даёт 206 и 100 байт",
              st == 206 and len(body) == 100 and "bytes 0-99/" in hdrs.get("content-range", ""),
              f"status={st} len={len(body)}")

        # 3b) suffix-range «bytes=-100» — последние 100 байт, а не первые 101
        payload = bytes(range(256)) * 40
        st, hdrs, body = _http_get(host, tv.port, "/hls/seg0.ts",
                                   headers={"Range": "bytes=-100"})
        check("suffix-range bytes=-100 отдаёт ХВОСТ сегмента (206, 10140-10239)",
              st == 206 and len(body) == 100
              and hdrs.get("content-range", "").strip() == "bytes 10140-10239/10240"
              and body == payload[-100:],
              f"status={st} len={len(body)} cr={hdrs.get('content-range')!r}")

        st, hdrs, body = _http_get(host, tv.port, "/hls/seg0.ts",
                                   headers={"Range": "bytes="})
        check("пустой Range bytes= не считается «весь файл» (416 + Content-Range)",
              st == 416 and hdrs.get("content-range", "").strip() == "bytes */10240"
              and body == b"",
              f"status={st} cr={hdrs.get('content-range')!r}")
        st, hdrs, body = _http_get(host, tv.port, "/hls/seg0.ts",
                                   headers={"Range": "bytes=abc"})
        check("мусорный Range даёт 416 с Content-Range (RFC 9110)",
              st == 416 and hdrs.get("content-range", "").strip() == "bytes */10240"
              and body == b"",
              f"status={st} cr={hdrs.get('content-range')!r}")

        # 4) WebSocket: токен паринга, ключ пульта, запуск адреса в браузере
        ws = MiniWS(host, tv.port, WS_PATH + "?name=b3Jj")
        hello = ws.recv()
        token = (hello.get("data") or {}).get("token")
        check("WS при подключении присылает data.token (паринг)",
              hello.get("event") == "ms.channel.connect" and token == PAIRING_TOKEN,
              str(hello)[:120])

        ws.send({"method": "ms.remote.control", "params": {
            "Cmd": "Click", "DataOfCmd": "KEY_ENTER",
            "Option": "false", "TypeOfRemote": "SendRemoteKey"}})
        reply = ws.recv()
        check("WS ms.remote.control Click принят",
              reply.get("event") == "ms.remote.control"
              and (reply.get("data") or {}).get("DataOfCmd") == "KEY_ENTER",
              str(reply)[:120])

        ws.send({"method": "ms.channel.emit", "params": {
            "event": "ed.apps.launch", "to": "host",
            "data": {"action_type": "NATIVE_LAUNCH",
                     "appId": "org.tizen.browser",
                     "metaTag": "http://192.168.1.10:8000/watch/1"}}})
        reply = ws.recv()
        check("WS ms.channel.emit ed.apps.launch принят",
              reply.get("event") == "ms.channel.emit", str(reply)[:120])

        # 4b) служебный ping обязан вернуть pong с тем же телом и НЕ попасть в JSON-диспетчер:
        # иначе клиент получает pong, а сразу за ним ложное {"event":"error","message":"bad json"}
        ws.send_frame(0x9, b"probe")
        op, pong = ws.recv_frame()
        check("WS ping → pong с тем же телом (RFC 6455)",
              op == 0xA and pong == b"probe", f"opcode={op} payload={pong[:16]!r}")
        ws.send({"method": "ms.remote.control", "params": {
            "Cmd": "Click", "DataOfCmd": "KEY_LEFT",
            "Option": "false", "TypeOfRemote": "SendRemoteKey"}})
        reply = ws.recv()
        check("после ping в очереди нет лишнего «bad json»",
              reply.get("event") == "ms.remote.control", str(reply)[:120])
        ws.close()

        # 5) журнал: всё, что пришло, действительно записано
        ev = tv.journal.snapshot()
        kinds = [e["kind"] for e in ev]
        check("журнал содержит ключ и запуск приложения",
              "key" in kinds and "app_launch" in kinds, str(kinds))
        check("журнал содержит Range-запрос с диапазоном",
              any(e["kind"] == "hls_range" and e.get("range") == "bytes=0-99" for e in ev))
        launch = [e for e in ev if e["kind"] == "app_launch"]
        check("журнал фиксирует appId запуска",
              bool(launch) and launch[0]["app_id"] == "YouTube", str(launch[:1]))

        # 6) про loopback: сервер не должен слушать наружу
        check("сервер слушает только 127.0.0.1", tv.host == "127.0.0.1", tv.host)

        # 7) wss: либо поднят, либо честно пропущен с причиной
        rep = tv.report(selftest=True)
        check("wss: поднят или пропущен с причиной",
              rep["wss_port"] is not None or bool(rep["wss_skip_reason"]),
              str(rep.get("wss_skip_reason")))
    finally:
        tv.stop()
        rep = tv.report(selftest=True)
    fails = [c for c in checks if not c[1]]
    rep["ok"] = not fails
    rep["checks"] = [{"name": n, "ok": ok, "detail": detail} for n, ok, detail in checks]
    LAST_RUN.write_text(json.dumps(rep, ensure_ascii=False, indent=2), encoding="utf-8")
    print(f"\nотчёт: {LAST_RUN.relative_to(HERE.parent.parent)}")
    if fails:
        print(f"ПРОВАЛОВ: {len(fails)} из {len(checks)}")
        return 1
    print(f"САМОПРОВЕРКА ПРОЙДЕНА: {len(checks)} проверок")
    return 0


def serve(args: argparse.Namespace) -> int:
    tv = MockTV(port=args.port, wss_port=args.wss_port).start()
    print(f"мок ТВ поднят: http://{tv.host}:{tv.port}/api/v2/")
    print(f"  ws:  ws://{tv.host}:{tv.port}{WS_PATH}")
    if tv.wss_port:
        print(f"  wss: wss://{tv.host}:{tv.wss_port}{WS_PATH} (сертификат {CERT.name})")
    else:
        print(f"  wss: пропущен — нет {CERT.name} (сертификат+ключ одним файлом)")
    print("  Ctrl+C — остановить и записать журнал")
    try:
        while True:
            time.sleep(0.5)
    except KeyboardInterrupt:
        pass
    finally:
        tv.stop()
        rep = tv.report()
        rep["ok"] = True
        LAST_RUN.write_text(json.dumps(rep, ensure_ascii=False, indent=2), encoding="utf-8")
        c = rep["counts"]
        print(f"\nитог: ключей {c['keys']}, запусков {c['launches']}, "
              f"emit {c['emits']}, range {c['range']}, ws-сессий {c['ws_open']}")
        print(f"журнал: {LAST_RUN}")
    return 0


def main(argv: list[str] | None = None) -> int:
    p = argparse.ArgumentParser(description="Мок телевизора Samsung (P-07)")
    p.add_argument("--selftest", action="store_true", help="самопроверка без человека")
    p.add_argument("--port", type=int, default=8001, help="порт REST/ws (по умолчанию 8001)")
    p.add_argument("--wss-port", type=int, default=8002,
                   help="порт wss, если есть сертификат (по умолчанию 8002)")
    args = p.parse_args(argv)
    if args.selftest:
        return selftest()
    return serve(args)


if __name__ == "__main__":
    sys.exit(main())
