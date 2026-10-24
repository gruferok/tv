#!/usr/bin/env python3
"""C01 — структура кода: файлы, пакеты, соответствие docs/06 §2."""

import os
import re
import sys

sys.path.insert(0, os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")))
from lib import (  # noqa: E402
    docs, finding, go_files, main, read,
)

# Пакеты, перечисленные в docs/06 §2 (структура пакетов).
DECLARED_PACKAGES = [
    "internal/config", "internal/log", "internal/api", "internal/store", "internal/catalog",
    "internal/search", "internal/scan", "internal/playback", "internal/hls", "internal/torrent",
    "internal/fsmedia", "internal/subtitles", "internal/netwatch", "internal/corectl", "internal/dnssrv",
    "internal/jobs", "internal/execx", "internal/version",
]

# Пакеты, которые по плану (docs/03, спринты) появляются позже: их отсутствие — не дефект.
PLANNED_LATER = {
    "internal/catalog": "Sprint 4", "internal/search": "Sprint 4", "internal/scan": "Sprint 4",
    "internal/subtitles": "Sprint 2", "internal/netwatch": "Sprint 6", "internal/corectl": "Sprint 6",
    "internal/dnssrv": "Sprint 6",
    "internal/tvlink": "Sprint 8", "internal/tvctl": "Sprint 8",
    "internal/wsx": "Sprint 8", "internal/browser": "Sprint 9",
}

REQUIRED_ROOT = ["go.mod", "cmd/orc/main.go", "internal/version/version.go", "internal/config/config.go",
                 "internal/store/store.go", "internal/store/schema.sql", "internal/api/server.go"]


def run(root):
    out = []
    for rel in REQUIRED_ROOT:
        if not os.path.exists(os.path.join(root, rel)):
            out.append(finding("major", rel, 0, "Обязательный файл отсутствует",
                               f"Файл {rel} входит в каркас orc (docs/06 §2).",
                               "Создать файл или обновить docs/06 §2."))

    # Каждая папка с .go-файлами должна быть пакетом (все файлы — одной директории).
    go = go_files(root)
    by_dir = {}
    for rel in go:
        by_dir.setdefault(os.path.dirname(rel), []).append(rel)
    for pkg_dir, files in sorted(by_dir.items()):
        if not pkg_dir.startswith(("internal/", "cmd/")) and pkg_dir != "web":
            if pkg_dir not in ("", "."):
                out.append(finding("minor", pkg_dir, 0, "Go-файлы вне заявленной структуры",
                                   f"Каталог {pkg_dir} не описан в docs/06 §2.",
                                   "Перенести в internal/<пакет> или описать в спеке."))
        # build-теги: файлы с суффиксом _windows/_other должны иметь тег
        for rel in files:
            name = os.path.basename(rel)
            if re.search(r"_(windows|linux|darwin|other)\.go$", name):
                text = read(root, rel)
                if "//go:build" not in text:
                    out.append(finding("major", rel, 1, "Нет build-тега у платформенного файла",
                                       f"{name}: имя намекает на платформу, но `//go:build` отсутствует — "
                                       "файл будет собираться на всех платформах.",
                                       "Добавить `//go:build windows` / `//go:build !windows`."))

    # Заявленные пакеты: реализованы / ещё нет.
    for pkg in DECLARED_PACKAGES:
        has_code = any(rel.startswith(pkg + "/") for rel in go)
        if has_code:
            continue
        sprint = PLANNED_LATER.get(pkg)
        if sprint:
            out.append(finding("info", pkg, 0, "Пакет заявлен, но ещё не реализован",
                               f"{pkg} описан в docs/06 §2; по плану — {sprint}.",
                               "Оставить как есть, пока спринт не начат (это осознанный пробел)."))
        else:
            out.append(finding("major", pkg, 0, "Пакет заявлен и должен существовать",
                               f"{pkg} входит в каркас (docs/06 §2), но файлов нет.",
                               "Создать пакет или убрать его из спецификации."))

    # Клиент и скрипты: проверяем не наличие, а консистентность (клиент пишется отдельным этапом).
    client = os.path.join(root, "client")
    if not os.path.isdir(client):
        out.append(finding("info", "client/", 0, "Клиент ТВ ещё не написан",
                           "docs/07 §3 описывает состав client/ (index.html, js/*.js, config.xml, loader.js).",
                           "Писать клиент после серверного каркаса (Sprint 1: Hello-экран + навигация)."))
    tools_ps1 = [rel for rel in os.listdir(os.path.join(root, "tools")) if rel.endswith(".ps1")] if os.path.isdir(os.path.join(root, "tools")) else []
    if not tools_ps1:
        out.append(finding("info", "tools/", 0, "PowerShell-скриптов сборки/деплоя ещё нет",
                           "docs/07 §3 и docs/10 требуют build-client.ps1, deploy.ps1, install-services.ps1, "
                           "net-check.ps1, backup.ps1.",
                           "Добавить скрипты в Sprint 1 (без них не собрать и не поставить .wgt)."))

    # Отчёт верификации не должен попадать в проверку как «код».
    d = docs(root)
    if "docs/specs/code-review-report.md" in d:
        out.append(finding("minor", "docs/specs/code-review-report.md", 0, "Отчёт верификации читается агентами",
                           "Отчёт цитирует дефекты кода и может давать «эхо»-находки.",
                           "Исключить отчёты из входных данных агентов (lib.docs)."))
    return out


if __name__ == "__main__":
    main("C01-structure", run)
