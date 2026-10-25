#!/usr/bin/env python3
"""C11 — PowerShell-скрипты: синтаксис-эвристики, tv.env, канонический набор."""

import os
import re
import sys

sys.path.insert(0, os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")))
from lib import finding, main, read, walk_files  # noqa: E402

CANON = {"build-client.ps1", "deploy.ps1", "diagnose.ps1", "install-services.ps1",
         "net-check.ps1", "backup.ps1"}


def balance(text, open_ch, close_ch):
    """Грубый баланс скобок с игнором строк и комментариев."""
    depth, i, in_single, in_double = 0, 0, False, False
    while i < len(text):
        ch = text[i]
        if in_single:
            if ch == "'":
                in_single = False
            i += 1
            continue
        if in_double:
            if ch == '"':
                in_double = False
            i += 1
            continue
        if ch == "#":
            nl = text.find("\n", i)
            i = len(text) if nl < 0 else nl
            continue
        if ch == "'":
            in_single = True
        elif ch == '"':
            in_double = True
        elif ch == open_ch:
            depth += 1
        elif ch == close_ch:
            depth -= 1
            if depth < 0:
                return depth
        i += 1
    return depth


def run(root):
    out = []
    scripts = [rel for rel in walk_files(root, [".ps1"])]
    if not scripts:
        out.append(finding("info", "tools/", 0, "PowerShell-скриптов нет",
                           "docs/07 §3 и docs/10 требуют набор скриптов сборки/деплоя/установки службы.",
                           "Добавить в Sprint 1."))
        return out

    names = {os.path.basename(rel) for rel in scripts}
    for missing in sorted(CANON - names):
        out.append(finding("major", "tools/" + missing, 0, "Не хватает скрипта из канонического набора",
                           f"{missing} упомянут в документации (docs/05 §5, docs/10).",
                           "Создать скрипт или убрать из документации."))

    for rel in scripts:
        text = read(root, rel)
        for ch_open, ch_close in (("{", "}"), ("(", ")"), ("[", "]")):
            depth = balance(text, ch_open, ch_close)
            if depth != 0:
                out.append(finding("major", rel, 1, f"Несбалансированные {ch_open}{ch_close}",
                                   f"Баланс {ch_open}{ch_close} = {depth} (ожидается 0) — скрипт не выполнится.",
                                   "Исправить скобки."))
        if "ErrorActionPreference" not in text:
            out.append(finding("minor", rel, 1, "Нет $ErrorActionPreference = 'Stop'",
                               "Без этого скрипт продолжит работу после ошибки и «тихо» ничего не сделает.",
                               "Добавить в начало: $ErrorActionPreference = 'Stop'."))
        for no, line in enumerate(text.split("\n"), 1):
            if re.search(r"192\.168\.\d+\.\d+", line) and "tv.env" not in line and "пример" not in line.lower():
                out.append(finding("minor", rel, no, "Хардкод адреса вместо tv.env",
                                   line.strip()[:140],
                                   "Адрес ТВ читается из tools\\tv.env (TV_IP) — один раз и в одном месте."))
            if re.search(r"Write-Host\s+\"", line) and "Ok" in line:
                out.append(finding("info", rel, no, "Write-Host с результатом", line.strip()[:120],
                                   "Лучше Write-Output — результат можно читать из пайплайна."))
    # tools/tv.env — локальный файл (адреса стенда), в git его быть не должно:
    # в репозитории обязателен шаблон tv.env.example, а сам tv.env создаётся копированием.
    env_file = "tools/tv.env"
    example = "tools/tv.env.example"
    has_env = os.path.exists(os.path.join(root, env_file))
    has_example = os.path.exists(os.path.join(root, example))
    if not has_env and not has_example:
        out.append(finding("minor", env_file, 0, "Нет tools/tv.env и его шаблона",
                           "Документация (docs/10 §1) требует хранить адрес ТВ в tools/tv.env (TV_IP).",
                           "Добавить tv.env.example в репозиторий, а tv.env — в .gitignore."))
    elif not has_env:
        out.append(finding("info", example, 0, "tv.env создаётся локально",
                           "tools/tv.env не коммитится (адреса стенда) — в репозитории лежит шаблон.",
                           "На стенде: Copy-Item tools\\tv.env.example tools\\tv.env и указать TV_IP/ORC_HOST."))
    return out


if __name__ == "__main__":
    main("C11-powershell", run)
