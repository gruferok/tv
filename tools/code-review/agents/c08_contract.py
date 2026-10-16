#!/usr/bin/env python3
"""C08 — контракт клиент ↔ сервер: вызовы эндпоинтов и поля ответов."""

import os
import re
import sys

sys.path.insert(0, os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")))
from lib import finding, go_files, js_files, main, read  # noqa: E402

CODE_RE = re.compile(r'HandleFunc\(\s*"((?:GET|POST|PUT|PATCH|DELETE)\s+/api/v1/[^"]+)"')
CALL_RE = re.compile(r"""["'`](/api/v1/[A-Za-z0-9/{}_$.\-]*)["'`]""")


def norm(path):
    path = re.sub(r"\{[^}]+\}", "{}", path)
    return path.rstrip("/")


def run(root):
    out = []
    routes = set()
    for rel in go_files(root):
        for m in CODE_RE.finditer(read(root, rel)):
            method, path = m.group(1).split(" ", 1)
            routes.add((method.upper(), norm(path)))

    callers = [rel for rel in js_files(root) if rel.startswith(("client/", "web/"))]
    if not callers:
        out.append(finding("info", "client/", 0, "Нет JS-кода для сверки контракта",
                           "Проверка вызовов включится вместе с клиентом и веб-мордой.",
                           "Писать клиент по docs/07."))
        return out

    for rel in callers:
        text = read(root, rel)
        for m in CALL_RE.finditer(text):
            call = m.group(1)
            line = text[: m.start()].count("\n") + 1
            # Путь вызова может быть с суффиксом-переменной: /api/v1/torrents/' + hash
            if "'" in call or "+" in call:
                continue
            cand = norm(call)
            if not any(norm(p) == cand or norm(p).startswith(cand) or cand.startswith(norm(p))
                       for _m, p in routes):
                out.append(finding("major", rel, line, "Клиент вызывает несуществующий эндпоинт",
                                   f"{call}: маршрута нет в серверной таблице (internal/api/server.go).",
                                   "Исправить путь в клиенте или добавить маршрут на сервере."))
    return out


if __name__ == "__main__":
    main("C08-contract", run)
