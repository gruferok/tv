"""Общие утилиты для агентов-ревьюеров.

Каждый агент — отдельный процесс, получающий СВОЮ копию репозитория (изоляция:
агент не видит правок и выводов других агентов). Общие здесь только примитивы
чтения/вывода, никакой общей аналитики.
"""

import json
import os
import re
import sys

HISTORICAL = ("docs/01-mirroring-and-control.md", "docs/02-thin-client-app.md")
ACTIVE_DOCS = (
    "README.md",
    "docs/00-index.md",
    "docs/03-implementation-plan.md",
    "docs/04-hardware-verification.md",
    "docs/05-architecture-final.md",
    "docs/06-server-spec.md",
    "docs/07-client-spec.md",
    "docs/08-api-spec.md",
    "docs/09-network-policy-spec.md",
    "docs/10-operations-manual.md",
    "docs/11-roadmap.md",
)


def load_repo(root):
    """Возвращает {относительный_путь: текст} для README и docs/**/*.md."""
    docs = {}
    for rel in list(ACTIVE_DOCS):
        p = os.path.join(root, rel)
        if os.path.exists(p):
            with open(p, encoding="utf-8") as fh:
                docs[rel] = fh.read()
    # review-report.* — результат самого ревью, review-summary.md — его пересказ для заказчика:
    # оба документа неизбежно цитируют дефекты («было так») и не являются нормативной частью.
    skip = ("review-report.md", "review-report.json", "review-summary.md")
    for base, _dirs, files in os.walk(os.path.join(root, "docs")):
        for name in files:
            if not name.endswith(".md") or name in skip:
                continue
            p = os.path.join(base, name)
            rel = os.path.relpath(p, root).replace(os.sep, "/")
            if rel in docs:
                continue
            with open(p, encoding="utf-8") as fh:
                docs[rel] = fh.read()
    return docs


def lines_of(text):
    return list(enumerate(text.split("\n"), 1))


def find(docs, pattern, paths=None, flags=0):
    """Поиск regex по документам: [(doc, lineno, line)]."""
    rx = re.compile(pattern, flags)
    out = []
    for path, text in docs.items():
        if paths is not None and path not in paths:
            continue
        for no, line in lines_of(text):
            if rx.search(line):
                out.append((path, no, line.strip()))
    return out


def strip_code(text):
    """Убирает содержимое ```-блоков (для проверок прозы)."""
    return re.sub(r"```.*?```", lambda m: "\n" * m.group(0).count("\n"), text, flags=re.S)


def code_blocks(text, lang=None):
    out = []
    for m in re.finditer(r"```([a-zA-Z0-9]*)\n(.*?)```", text, flags=re.S):
        if lang is None or (m.group(1) or "").lower() == lang:
            out.append(m.group(2))
    return out


def section_of(text, lineno):
    """Заголовок раздела, в котором находится строка."""
    best = ""
    for no, line in lines_of(text):
        if no > lineno:
            break
        if line.startswith("#"):
            best = line.strip("# ").strip()
    return best


def md_links(text):
    return [(m.group(1), m.group(2)) for m in re.finditer(r"\[([^\]]+)\]\(([^)]+)\)", text)]


def is_historical(path):
    return path in HISTORICAL


def finding(severity, doc, line, title, detail, recommendation="", confidence="high"):
    return {
        "severity": severity,       # blocker | major | minor | info
        "doc": doc,
        "line": line,
        "title": title,
        "detail": detail,
        "recommendation": recommendation,
        "confidence": confidence,
    }


def emit(agent, findings):
    payload = {"agent": agent, "findings": findings}
    sys.stdout.write("\n===REVIEW-JSON===\n")
    sys.stdout.write(json.dumps(payload, ensure_ascii=False, indent=1))
    sys.stdout.write("\n")


def main(agent, fn):
    root = sys.argv[1] if len(sys.argv) > 1 else "."
    docs = load_repo(root)
    findings = fn(docs, root)
    emit(agent, findings)
