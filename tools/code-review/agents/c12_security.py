#!/usr/bin/env python3
"""C12 — безопасность: авторизация, секреты в логах, loopback TorrServer, LAN-only."""

import os
import re
import sys

sys.path.insert(0, os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")))
from lib import finding, go_files, main, read  # noqa: E402


def run(root):
    out = []
    code = {rel: read(root, rel) for rel in go_files(root)}
    mw = code.get("internal/api/middleware.go", "")
    if not mw:
        out.append(finding("major", "internal/api/middleware.go", 0, "Нет мидлвари авторизации",
                           "docs/08 §1.1: все эндпоинты кроме /health требуют Bearer-токен."))
    else:
        if "ConstantTimeCompare" not in mw:
            out.append(finding("major", "internal/api/middleware.go", 0, "Токен сравнивается неконстантно",
                               "Сравнение токена обязано быть постоянным по времени (subtle.ConstantTimeCompare).",
                               "Использовать crypto/subtle."))
        # Разрешённые без токена пути должны быть ровно: health и статика веб-морды.
        for m in re.finditer(r'path\s*==\s*"([^"]+)"', mw):
            if m.group(1) != "/api/v1/health":
                out.append(finding("major", "internal/api/middleware.go", 0, "Эндпоинт без токена",
                                   f"{m.group(1)} исключён из проверки токена.",
                                   "Оставить без токена только /api/v1/health."))
        if "allowLanOnly" not in mw:
            out.append(finding("minor", "internal/api/middleware.go", 0, "Нет ограничения по локальной сети",
                               "auth.allowLanOnly требует проверки источника запроса.",
                               "Проверять IsPrivate/IsLoopback для RemoteAddr."))

    # Секреты: значения не должны попадать в логи.
    # Тестовые файлы исключены: в *_test.go секрет передаётся НАМЕРЕННО, чтобы
    # проверить вырезание (internal/log/log_test.go: RedactText). Иначе гейт красный
    # всегда и на чистом main, и настоящая утечка тонет в ложном срабатывании
    # (rev/10-consensus §4 п.7).
    for rel, text in code.items():
        if rel.endswith("_test.go"):
            continue
        for no, line in enumerate(text.split("\n"), 1):
            if re.search(r"(?i)(token|password|apikey|api_key|secret)", line) and re.search(r"\.(Info|Warn|Error|Debug)\(", line):
                if re.search(r'"(token|pass|password|apiKey|key|secret)"', line) and "***" not in line:
                    out.append(finding("major", rel, no, "Возможная утечка секрета в лог",
                                       line.strip()[:160],
                                       "Использовать log.Redact или не передавать секрет в лог вовсе."))
    # TorrServer: loopback.
    torr = code.get("internal/torrent/client.go", "")
    if torr and "127.0.0.1" not in torr:
        out.append(finding("major", "internal/torrent/client.go", 0, "TorrServer не ограничен loopback",
                           "docs/06 §7: TorrServer слушает только 127.0.0.1, наружу не виден."))
    # Ограничение размера загружаемых тел запросов.
    api_files = {rel: t for rel, t in code.items() if rel.startswith("internal/api/")}
    if api_files and not any("MaxBytesReader" in t for t in api_files.values()):
        out.append(finding("minor", "internal/api/respond.go", 0, "Нет ограничения размера тела запроса",
                           "ТВ/телефон может прислать произвольно большой JSON.",
                           "Использовать http.MaxBytesReader при разборе тела."))
    # Файловая раздача: только разрешённые корни.
    fs = code.get("internal/fsmedia/fsmedia.go", "")
    if fs and "OutsideRoots" not in fs:
        out.append(finding("major", "internal/fsmedia/fsmedia.go", 0, "Нет защиты выхода за корни",
                           "docs/08 §3: orc отдаёт только файлы внутри config.files.roots."))
    # Секреты не должны попадать в отчёты/сборки по git.
    gi = read(root, ".gitignore")
    for pattern in ("config/orc.config.json", "tools/tv.env", "data/"):
        if pattern not in gi:
            out.append(finding("minor", ".gitignore", 0, "Секреты/данные могут попасть в git",
                               f"В .gitignore нет «{pattern}».",
                               "Добавить в .gitignore (конфиг содержит токен, БД — историю просмотра)."))
    return out


if __name__ == "__main__":
    main("C12-security", run)
