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
    out += check_invariants(root)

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


def check_invariants(root):
    """Инварианты Windows-контура, за которыми следит rev/2.md F-15.

    Проверки текстовые, но ловят именно те регрессии, которые уже случались:
      * net-check.ps1 с -Json всегда завершался с кодом 0 (проверка в CI не
        могла узнать о проблемах);
      * backup.ps1 удалял архив дня ДО упаковки — сбой упаковки оставлял день
        без бэкапа;
      * deploy.ps1 брал цель для tizen первым устройством из `sdb devices` —
        при двух подключённых ТВ пакет ставился не на тот;
      * служба orc не подключалась к SCM — SCM отвечал ошибкой 1053 и
        устраивал цикл перезапусков.
    """
    out = []

    def read_opt(rel):
        path = os.path.join(root, rel)
        if not os.path.exists(path):
            return None
        return read(root, rel)

    net_check = read_opt("tools/net-check.ps1")
    if net_check is not None:
        if "if ($summary.failures -gt 0) { exit 1 }" not in net_check:
            out.append(finding("major", "tools/net-check.ps1", 0,
                               "Код возврата не зависит от найденных проблем",
                               "С -Json скрипт завершался с кодом 0 всегда — проверка в CI/мониторинге не могла узнать о проблемах.",
                               "В конце скрипта: if ($summary.failures -gt 0) { exit 1 }."))
        json_block = net_check.split("if ($Json)")[-1]
        if "exit 1" in json_block.split("} else")[0]:
            out.append(finding("major", "tools/net-check.ps1", 0,
                               "exit 1 остался внутри ветки -Json",
                               "Код возврата должен быть одинаков в обоих режимах.",
                               "Вынести проверку failures за пределы ветки -Json."))

    backup = read_opt("tools/backup.ps1")
    if backup is not None:
        lines = backup.split("\n")
        compress_no = 0
        drop_no = 0
        for no, line in enumerate(lines, 1):
            stripped = line.strip()
            if not compress_no and stripped.startswith("Compress-Archive"):
                compress_no = no
            if not drop_no and "Remove-Item -LiteralPath $zipPath" in stripped:
                drop_no = no
        if compress_no and drop_no and drop_no < compress_no:
            out.append(finding("major", "tools/backup.ps1", drop_no,
                               "Архив дня удаляется до упаковки нового",
                               "Сбой Compress-Archive оставлял день без бэкапа вообще.",
                               "Собирать новый архив под другим именем, проверять и только потом заменять дневной."))

    deploy = read_opt("tools/deploy.ps1")
    if deploy is not None:
        if "[string]$Device" not in deploy:
            out.append(finding("major", "tools/deploy.ps1", 0,
                               "Нет ключа -Device для выбора телевизора",
                               "Цель для tizen бралась первым устройством из `sdb devices` — при двух подключённых ТВ пакет ставился не на тот.",
                               "Добавить параметр -Device и требовать его при нескольких подключённых устройствах."))
        if re.search(r"\$devs\s*=&\s*&\s*sdb devices", deploy) and "break" in deploy:
            out.append(finding("major", "tools/deploy.ps1", 0,
                               "Устройство по-прежнему выбирается первым из списка",
                               "Первый элемент `sdb devices` — не тот ТВ, на который ставим.",
                               "Брать единственное подключённое устройство или требовать -Device."))

    scm = read_opt("cmd/orc/scm_windows.go")
    if scm is None:
        out.append(finding("major", "cmd/orc/scm_windows.go", 0,
                           "orc не подключается к SCM",
                           "Служба создаётся через sc.exe, поэтому её запускает диспетчер служб: без StartServiceCtrlDispatcherW SCM отвечает ошибкой 1053, служба помечается упавшей, а политика восстановления устраивает цикл перезапусков.",
                           "Добавить подключение к SCM (syscall, без новых зависимостей)."))
    else:
        for needed in ("StartServiceCtrlDispatcherW", "SetServiceStatus"):
            if needed not in scm:
                out.append(finding("major", "cmd/orc/scm_windows.go", 0,
                                   "Нет вызова " + needed,
                                   "Без этого SCM не получит состояние службы и пометит её как упавшую (1053).",
                                   "Вызвать " + needed + " через syscall."))
    return out


if __name__ == "__main__":
    main("C11-powershell", run)
