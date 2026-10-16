#!/usr/bin/env python3
"""C04 — маршруты API в коде ⇄ docs/08 (полнота и отсутствие лишнего)."""

import os
import re
import sys

sys.path.insert(0, os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")))
from lib import docs, finding, go_files, main, read  # noqa: E402

ROUTE_RE = re.compile(r"(GET|POST|PUT|PATCH|DELETE)\s+(/api/v1/[A-Za-z0-9/{}_.\-]+)")
DOC_BACKTICK_RE = re.compile(r"`\s*(GET|POST|PUT|PATCH|DELETE)\s+(/api/v1/[A-Za-z0-9/{}_.*\-]+)")
# Табличные строки: метод и путь в РАЗНЫХ бэктиках — | `GET` | `/api/v1/config` |
DOC_TABLE_RE = re.compile(r"\|\s*`(GET|POST|PUT|PATCH|DELETE)`\s*\|\s*`(/api/v1/[A-Za-z0-9/{}_.*\-]+)")
CODE_RE = re.compile(r'HandleFunc\(\s*"((?:GET|POST|PUT|PATCH|DELETE)\s+/api/v1/[^"]+)"')


def norm(route):
    """Приводим имена параметров к общему виду: /torrents/{hash} == /torrents/{id}."""
    method, _, path = route.partition(" ")
    path = re.sub(r"\{[^}]+\}", "{}", path)
    path = path.rstrip("/")
    return method.upper() + " " + path


def segments(route):
    method, _, path = route.partition(" ")
    return method.upper(), [s for s in path.split("/") if s]


def code_covers(code_route, doc_route):
    """Покрывает ли зарегистрированный маршрут документированный.

    Код может описывать семейство путей: `/hls/{session}/{file}` покрывает
    `/hls/{session}/master.m3u8` и `/hls/{session}/seg-000001.ts` — сегмент-«звезда»
    в коде совпадает с любым сегментом документа.
    """
    cm, csegs = segments(code_route)
    dm, dsegs = segments(doc_route)
    if cm != dm or len(csegs) != len(dsegs):
        return False
    for c, d in zip(csegs, dsegs):
        if c == "{}":
            continue
        if c != d:
            return False
    return True


def run(root):
    out = []
    doc_routes = {}
    for rel, text in sorted(docs(root).items()):
        if not rel.startswith("docs/08"):
            continue
        for rx in (DOC_BACKTICK_RE, DOC_TABLE_RE):
            for m in rx.finditer(text):
                line = text[: m.start()].count("\n") + 1
                doc_routes.setdefault(norm(m.group(1) + " " + m.group(2)), (rel, line, m.group(2)))

    code_routes = {}
    for rel in go_files(root):
        text = read(root, rel)
        for m in CODE_RE.finditer(text):
            line = text[: m.start()].count("\n") + 1
            code_routes.setdefault(norm(m.group(1)), (rel, line, m.group(1)))

    for route, (rel, line, raw) in sorted(doc_routes.items()):
        if route in code_routes:
            continue
        if any(code_covers(c, route) for c in code_routes):
            continue
        if True:
            out.append(finding("major", rel, line, "Документированный эндпоинт не реализован",
                               f"{raw} описан в доки, но в коде маршрут не зарегистрирован.",
                               "Реализовать обработчик или пометить эндпоинт как отложенный в docs/08."))
    for route, (rel, line, raw) in sorted(code_routes.items()):
        if route in doc_routes:
            continue
        if any(code_covers(route, d) or route == d for d in doc_routes):
            continue
        if True:
            out.append(finding("minor", rel, line, "Маршрут в коде не описан в docs/08",
                               f"{raw}: код и контракт разошлись.",
                               "Добавить описание в docs/08 (или удалить маршрут)."))

    # Заглушки 501 должны быть помечены в доки как «ещё не реализовано».
    stubs = []
    for rel in go_files(root):
        text = read(root, rel)
        for m in re.finditer(r'HandleFunc\(\s*"((?:GET|POST|PUT|PATCH|DELETE)\s+/api/v1/[^"]+)"\s*,\s*s\.notImplemented\(', text):
            stubs.append((rel, text[: m.start()].count("\n") + 1, m.group(1)))
    if stubs:
        out.append(finding("info", stubs[0][0], stubs[0][1], "Часть эндпоинтов — заглушки 501",
                           "Заглушки: " + ", ".join(s[2] for s in stubs)[:400],
                           "Хранить список в docs/08 (раздел «статус реализации»), чтобы клиент знал, чего ждать."))
    return out


if __name__ == "__main__":
    main("C04-routes", run)
