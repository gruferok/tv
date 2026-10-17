#!/usr/bin/env python3
"""C07 — клиент ТВ: ES5-совместимость и banned-список (Chromium M47)."""

import json
import os
import re
import sys

sys.path.insert(0, os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")))
from lib import finding, js_files, main, parse_js_es5, read  # noqa: E402

# Регулярные выражения, а не подстроки: «let » внутри «outlet » — не синтаксис ES6.
FALLBACK_BANNED = {
    "syntax": [r"=>", r"\basync\b", r"\bawait\b", r"\?\.", r"\?\?", r"\.\.\.",
               r"\bclass\s+[A-Za-z_$]", r"\blet\s+[A-Za-z_$]", r"\bconst\s+[A-Za-z_$]"],
    "api": [r"Object\.entries", r"Object\.values", r"\.flat\(", r"\.padStart\(",
            r"\bResizeObserver\b", r"\bIntersectionObserver\b", r"(?<!XMLHttpRequest\.)\bfetch\s*\("],
    "css": [r":root", r"var\(--", r"display:\s*grid"],
}


def banned(root):
    raw = read(root, "client/es5-banned.json")
    if not raw:
        return FALLBACK_BANNED, False
    try:
        data = json.loads(raw)
    except json.JSONDecodeError:
        return FALLBACK_BANNED, True
    out = {"syntax": [], "api": [], "css": []}
    for key, value in data.items() if isinstance(data, dict) else []:
        if isinstance(value, list):
            out.setdefault(key, []).extend(str(v) for v in value)
    return out, True


def run(root):
    out = []
    client_js = [rel for rel in js_files(root) if rel.startswith("client/")]
    client_css = [rel for rel in __import__("lib").walk_files(root, [".css"]) if rel.startswith("client/")]
    rules, canonical = banned(root)
    if not client_js and not client_css:
        out.append(finding("info", "client/", 0, "Клиент ТВ ещё не написан",
                           "Проверки C07 включатся, когда появятся client/js/*.js и client/css/*.css.",
                           "Писать клиент по docs/07 §3 (ES5, без фреймворков)."))
        return out
    if not canonical:
        out.append(finding("minor", "client/es5-banned.json", 0, "Нет канонического banned-списка",
                           "docs/07 §2 требует единственный источник списка запрещённых API — client/es5-banned.json.",
                           "Создать файл и ссылаться на него из линт-гейта сборки."))

    for rel in client_js:
        text = read(root, rel)
        ok, msg = parse_js_es5(text)
        if not ok:
            line = 1
            m = re.search(r"Line (\d+)", msg)
            if m:
                line = int(m.group(1))
            out.append(finding("major", rel, line, "JS не разбирается как ES5",
                               f"esprima: {msg[:200]}",
                               "Tizen 3.0 = Chromium M47: писать ES5 (см. docs/07 §2), собирать через Babel."))
        for term in rules.get("syntax", []):
            rx = re.compile(term)
            for no, ln in enumerate(text.split("\n"), 1):
                if rx.search(ln) and not re.search(r"(запрещ|banned|не используем|ES6|ES2015)", ln, re.I):
                    out.append(finding("major", rel, no, f"ES6-синтаксис «{term}»",
                                       ln.strip()[:160],
                                       "Заменить на ES5-эквивалент (var, функция-конструктор)."))
        for term in rules.get("api", []):
            rx = re.compile(term)
            for no, ln in enumerate(text.split("\n"), 1):
                if rx.search(ln) and not re.search(r"(запрещ|banned|не используем|полифил)", ln, re.I):
                    out.append(finding("minor", rel, no, f"API вне ES5/M47: {term}",
                                       ln.strip()[:160],
                                       "Использовать XHR вместо fetch, обычные циклы вместо Object.entries."))
    for rel in client_css:
        text = read(root, rel)
        for term in rules.get("css", []):
            rx = re.compile(term)
            for no, ln in enumerate(text.split("\n"), 1):
                if rx.search(ln):
                    out.append(finding("major", rel, no, f"CSS вне возможностей M47: {term}",
                                       ln.strip()[:160],
                                       "Нет CSS-переменных и CSS Grid: position:absolute + flexbox."))
    return out


if __name__ == "__main__":
    main("C07-es5", run)
