"""A09 · Эксплуатация: инструкции, скрипты, восстановление.

Мандат: по документам реально можно поднять систему с нуля и починить её; имена
скриптов/служб/путей не разъезжаются между документами.
"""
import os
import re
import sys

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
from lib import emit, finding, is_historical, main  # noqa: E402

AGENT = "A09-ops"

SCENARIOS = {
    "ПК выключен/сломан": r"(ПК выключ|ПК сломан|PC off|ПК целиком|аварийн)",
    "Перезагрузка ТВ": r"(перезагрузк[а-я]* ТВ|TV reboot|ТВ перезагруж)",
    "Перезагрузка роутера": r"(роутер[^\n]{0,40}(перезаг|reboot)|перезагруз[^\n]{0,20}роутер)",
    "Обновление прошивки ТВ": r"(прошивк|firmware)",
    "Смена IP": r"(IP ПК|сменился IP|изменился IP|адрес ПК)",
    "Падение ядра маршрутизации": r"(ядро[^\n]{0,40}(упал|падени|crash)|core[^\n]{0,20}(down|crash))",
    "Падение TorrServer": r"((TorrServer[^\n]{0,60}(упал|падени|restart|перезапус))|((упал|падени)[^\n]{0,60}TorrServer))",
    "Падение orc": r"((orc[^\n]{0,60}(упал|падени|перезапус|служб[а-я]* не))|((упал|падени|перезапустился)[^\n]{0,60}orc))",
}


def run(docs, root):
    out = []
    manual = docs.get("docs/10-operations-manual.md", "")
    arch = docs.get("docs/05-architecture-final.md", "")
    server = docs.get("docs/06-server-spec.md", "")
    client = docs.get("docs/07-client-spec.md", "")
    active = {p: t for p, t in docs.items() if not is_historical(p)}
    join = "\n".join(active.values())

    # 1. Имена скриптов: единый набор
    scripts = {}
    for p, t in active.items():
        for m in re.finditer(r"tools[\\/]([A-Za-z0-9_.\-]+\.(?:ps1|sh))", t):
            scripts.setdefault(m.group(1), set()).add(p)
    # Список — из docs/05 §5 (структура tools\). diagnose.ps1 добавлен 25.10.2026:
    # диагностика «чёрный экран» с ПК, только чтение.
    canonical = {"build-client.ps1", "deploy.ps1", "diagnose.ps1", "install-services.ps1",
                 "net-check.ps1", "backup.ps1"}
    for name, where in sorted(scripts.items()):
        if name not in canonical:
            out.append(finding("minor", ", ".join(sorted(where)), 0, f"Скрипт вне канонического набора: {name}",
                               "В разных документах упоминаются разные скрипты — читатель не поймёт, что запускать.",
                               "Определить единый список инструментов в docs/05 §5 и ссылаться только на него."))

    # 2. Устаревшие расширения (bash-скрипты в Windows-проекте)
    for p, t in active.items():
        for n, l in enumerate(t.split("\n"), 1):
            if re.search(r"tools[\\/][A-Za-z0-9_.\-]+\.sh\b", l):
                out.append(finding("minor", p, n, "Bash-скрипт в Windows-развёртывании",
                                   l.strip()[:180],
                                   "Либо заменить на .ps1, либо описать, зачем нужен bash (WSL?)."))

    # 3. Механизм автозапуска: один основной
    mech = set()
    for p, t in active.items():
        if re.search(r"\bnssm\b", t):
            mech.add("nssm")
        if re.search(r"install-services\.ps1", t):
            mech.add("install-services.ps1")
        if re.search(r"\bsc create\b", t):
            mech.add("sc create")
    if len(mech) > 1 and not re.search(r"(основн[а-я]* способ|альтернатив)", join):
        out.append(finding("minor", "docs/", 0, "Несколько способов автозапуска без указания основного",
                           f"В документах: {sorted(mech)}.",
                           "Явно назвать основной способ (install-services.ps1) и пометить остальные как "
                           "альтернативу."))

    # 4. Сценарии восстановления покрыты в двух ключевых документах
    for what, pat in SCENARIOS.items():
        in_manual = bool(re.search(pat, manual))
        in_arch = bool(re.search(pat, arch))
        if not (in_manual or in_arch):
            out.append(finding("major", "docs/10-operations-manual.md", 0, f"Нет сценария восстановления: {what}",
                               "Сценарий не описан ни в инструкции по эксплуатации, ни в архитектуре.",
                               "Добавить строку в таблицу «симптом → причина → лечение» и/или в раздел отказоустойчивости."))

    # 5. Командная строка сервера: флаги совпадают с описанием
    cli = set(re.findall(r"--([a-z\-]+)", server))
    used = set(re.findall(r"orc\.exe\s+--([a-z\-]+)", manual))
    if used - cli:
        out.append(finding("minor", "docs/10-operations-manual.md", 0, "Флаги CLI не описаны в спеке сервера",
                           f"Используются: {sorted(used - cli)}; описаны: {sorted(cli)}.",
                           "Синхронизировать список флагов."))

    # 6. Пути: единый корень развёртывания
    roots = set(re.findall(r"([A-Z]:\\[A-Za-zА-Яа-я0-9_\\\-]+)", join))
    roots = {r.rstrip("\\") for r in roots if r.lower().startswith(("c:\\", "d:\\"))}
    if roots and not all(r.lower().startswith(("c:\\tv", "d:\\")) for r in roots):
        out.append(finding("info", "docs/", 0, "Разъезжаются пути развёртывания",
                           f"Встречаются: {sorted(roots)}.",
                           "Зафиксировать корень установки (C:\\tv) и папки данных отдельно."))

    # 7. Переменные окружения и хардкод адресов
    if "TV_IP" in client or "TV_IP" in join:
        if re.search(r"tizen install[^\n]*192\.168", manual):
            out.append(finding("info", "docs/10-operations-manual.md", 0,
                               "Адрес ТВ в командах захардкожен при наличии TV_IP",
                               "В спеке клиента упоминается переменная окружения TV_IP, а в инструкции — "
                               "литеральные адреса.",
                               "Либо убрать TV_IP, либо использовать его в примерах команд."))
    else:
        out.append(finding("info", "docs/07-client-spec.md", 0, "Нет переменной для адреса ТВ",
                           "Все команды установки требуют ручной подстановки IP.",
                           "Ввести TV_IP/TV_ADDR в tools/tv.env и упомянуть в инструкциях."))

    # 8. Бэкап: инструмент должен быть в общем списке
    if re.search(r"backup\.ps1", manual) and "backup.ps1" not in arch:
        out.append(finding("minor", "docs/05-architecture-final.md", 0, "backup.ps1 не в списке инструментов",
                           "Инструкция ссылается на резервное копирование, но в составе tools/ этот скрипт не объявлен.",
                           "Добавить в структуру каталогов и в перечень инструментов."))

    # 9. Миграции БД описаны и в сервере, и в инструкции
    if re.search(r"--migrate", manual) and not re.search(r"migrat", server, re.I):
        out.append(finding("info", "docs/06-server-spec.md", 0, "Не описана стратегия миграций БД",
                           "Инструкция запускает --migrate, спека сервера не описывает порядок миграций/бэкапа перед ними.",
                           "Добавить раздел «миграции схемы» с правилом «бэкап перед миграцией»."))
    return out


main(AGENT, run)
