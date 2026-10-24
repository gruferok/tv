"""A03 · Сетевые факты и адресация.

Мандат: единые IP/подсети/порты/DNS-схема во всех документах; отсутствие
остатков отменённых схем (ICS) в активных разделах.
"""
import os
import re
import sys
from collections import defaultdict

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
from lib import emit, finding, is_historical, main  # noqa: E402

AGENT = "A03-network-facts"

CANON = {
    "192.168.1.10": "ПК (шлюз/DNS/сервер)",
    "192.168.1.60": "ТВ",
    "192.168.1.1": "роутер",
    "192.168.1.0/24": "LAN",
}
PORTS = {
    8000: "API + веб-морда orc",
    8080: "тестовый HTTP-сервер (Sprint 0/T-2)",
    26101: "sdb/Tizen deploy (развёртывание)",
    8001: "HLS-прокси orc",
    8002: "Range-сервер файлов orc",
    8090: "TorrServer (только loopback)",
    53: "DNS-сервис orc",
    9222: "CDP фонового Chrome (только 127.0.0.1)",
    9117: "Jackett (torznab)",
    2080: "Throne (локальный mixed-прокси)",
}


def run(docs, root):
    out = []
    active = {p: t for p, t in docs.items() if not is_historical(p)}

    # 1. «Неканонические» LAN-адреса в активных документах
    for path, text in active.items():
        for no, line in enumerate(text.split("\n"), 1):
            for m in re.finditer(r"192\.168\.(\d+)\.(\d+)(/\d{1,2})?", line):
                ip = m.group(0)
                if m.group(3):          # это подсеть: проверяем каноничность базы
                    if m.group(0) == "192.168.1.0/24":
                        continue
                host = ip.split("/")[0]
                if host in CANON or host in ("192.168.1.0", "192.168.1.1", "192.168.1.10", "192.168.1.60"):
                    continue
                if m.group(0).startswith("192.168.137."):
                    window = "\n".join(text.split("\n")[max(0, no - 6): no + 6])
                    if re.search(r"(план Б|сравн|вариант|таблиц|альтернатив|конфликт|не ограничена)", window, re.I):
                        continue
                    out.append(finding("major", path, no, "ICS-подсеть в активном документе",
                                       line.strip()[:220],
                                       "Отменённая схема (ICS) не должна встречаться вне раздела «план Б» "
                                       "или исторической справки."))
                    continue
                out.append(finding("minor", path, no, f"Неканонический адрес {ip}",
                                   line.strip()[:220],
                                   "Свести к единой адресации (ПК .10, ТВ .60, роутер .1) либо явно пометить как пример."))

    # 2. Внутренняя противоречивость: ТВ-адрес в одном документе разный
    for path, text in active.items():
        tvs = set()
        for no, line in enumerate(text.split("\n"), 1):
            if re.search(r"(sdb connect|IP ТВ|адрес ТВ|ТВ:)", line):
                for m in re.finditer(r"192\.168\.\d+\.\d+", line):
                    tvs.add(m.group(0))
        tvs -= {"192.168.1.10", "192.168.1.1"}
        if len(tvs) > 1:
            out.append(finding("major", path, 0, "Разные адреса ТВ внутри документа",
                               f"Найдено: {sorted(tvs)}.",
                               "Оставить один адрес ТВ (192.168.1.60) во всех командах и таблицах."))

    # 3. Порты: один порт — одно назначение
    usage = defaultdict(set)
    port_rx = re.compile(r"(?:\b(?:\d{1,3}\.){3}\d{1,3}|\blocalhost|\b127\.0\.0\.1):(\d{2,5})\b|listen_port\"?\s*:\s*(\d{2,5})")
    for path, text in active.items():
        for no, line in enumerate(text.split("\n"), 1):
            for m in port_rx.finditer(line):
                port = int(m.group(1) or m.group(2))
                usage[port].add((path, no, line.strip()[:120]))
    for port, where in usage.items():
        if port in PORTS:
            continue
        if port in (8080, 26101):
            out.append(finding("info", "docs/", 0, f"Порт {port} вне карты портов",
                               "Используется только для тестового сервера — ок, но не описан в карте портов.",
                               "Добавить в карту портов строку «8080 — тестовый HTTP-сервер (только Sprint 0/T-2)»."))
            continue
        out.append(finding("minor", "docs/", 0, f"Неизвестный порт {port} в документации",
                           "; ".join(f"{d}:{n}" for d, n, _ in list(where)[:3]),
                           "Добавить в карту портов (docs/05 §2) или устранить."))

    # 4. ICS: только как «план Б»/историю
    for path, text in active.items():
        for no, line in enumerate(text.split("\n"), 1):
            if re.search(r"\bICS\b", line):
                ok = re.search(r"(план Б|План Б|плана Б|отмен|истори|справоч|вместо|резерв|N1|конфликт|не ограничена|"
                               r"без ICS|не используется|не нужен|не нужна|отказ)", line)
                if not ok:
                    out.append(finding("info", path, no, "ICS упомянут без контекста «план Б»",
                                       line.strip()[:220],
                                       "Пометить как альтернативу/историю, чтобы не читалось как базовая схема.",
                                       confidence="medium"))

    # 5. DNS: адрес и порт прослушивания — единые
    bind = set()
    for path, text in active.items():
        for m in re.finditer(r'"listen"\s*:\s*"([^"]+)"', text):
            bind.add(m.group(1))
    if len(bind) > 1:
        out.append(finding("major", "docs/", 0, "Разные адреса прослушивания DNS",
                           f"В конфигурациях указаны: {sorted(bind)}.",
                           "Определить один вариант (например 0.0.0.0:53 + allowCidr) и привести все примеры к нему."))

    # 6. Firewall/forwarding-правила должны перечислять те же порты, что и карта портов
    for path in ("docs/09-network-policy-spec.md", "docs/10-operations-manual.md"):
        text = docs.get(path, "")
        ports_in_rules = set(int(x) for x in re.findall(r"LocalPort\s+([0-9,]+)", text) for x in x.split(",") if x)
        if ports_in_rules and not {8000, 8001, 8002}.issubset(ports_in_rules):
            out.append(finding("minor", path, 0, "Firewall-правило не покрывает все порты orc",
                               f"Указаны порты {sorted(ports_in_rules)}.",
                               "Добавить 8000, 8001, 8002 и 53 (UDP+TCP) — иначе часть функций не заработает."))

    # 7. Шлюз/DNS ТВ = ПК — обязательное утверждение в сетевом документе
    netdoc = docs.get("docs/09-network-policy-spec.md", "")
    if netdoc and not re.search(r"(Шлюз|шлюз)[^\n]*1\.[0-9]", netdoc):
        out.append(finding("major", "docs/09-network-policy-spec.md", 0, "Не зафиксирован шлюз ТВ = ПК",
                           "В спецификации сети нет явной таблицы полей ТВ (IP/маска/шлюз/DNS).",
                           "Добавить таблицу ручных настроек ТВ."))

    # 8. IPv6 — обработка описана в сетевом документе и в архитектуре
    for path in ("docs/09-network-policy-spec.md", "docs/05-architecture-final.md", "docs/10-operations-manual.md"):
        text = docs.get(path, "")
        if text and not re.search(r"IPv6", text):
            out.append(finding("major", path, 0, "Не описан риск IPv6-утечки",
                               "IPv6 может увести трафик ТВ мимо контура.",
                               "Добавить пункт про IPv6 (отключить на LAN-адаптере ПК/роутере) в этот документ или "
                               "явную ссылку на network-policy §7.1."))
    return out


main(AGENT, run)
