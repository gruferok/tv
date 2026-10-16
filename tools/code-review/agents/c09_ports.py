#!/usr/bin/env python3
"""C09 — адреса и порты: канон 8000/8001/8002/53/8090 и LAN 192.168.1.0/24."""

import os
import re
import sys

sys.path.insert(0, os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")))
from lib import finding, go_files, js_files, main, read, walk_files  # noqa: E402

CANON_PORTS = {8000: "API + веб-морда", 8001: "HLS", 8002: "файлы (Range)", 53: "DNS", 8090: "TorrServer (loopback)"}
CANON_HOSTS = {
    "192.168.1.1": "роутер", "192.168.1.10": "ПК (orc)", "192.168.1.60": "ТВ", "192.168.1.0/24": "LAN",
}


def run(root):
    out = []
    code_files = [rel for rel in go_files(root)] + [rel for rel in js_files(root)]
    for rel in code_files:
        text = read(root, rel)
        for no, line in enumerate(text.split("\n"), 1):
            # Чужие адреса в LAN (кроме канона) — почти всегда следы копипасты.
            for m in re.finditer(r"192\.168\.(\d+)\.(\d+)(/\d+)?", line):
                addr = m.group(0)
                if addr in CANON_HOSTS or addr.rstrip("/") in ("192.168.1.0",):
                    continue
                out.append(finding("minor", rel, no, "Неканонический адрес",
                                   f"{addr}: канон — {', '.join(sorted(CANON_HOSTS))}.",
                                   "Использовать канон или имя параметра (адрес ПК передаётся клиентом)."))
            # Порт из канона — ок; «похожие» порты (8010, 8088, 9000) в коде — подозрительно.
            for m in re.finditer(r"\b(80[0-9][0-9]|8090|53)\b", line):
                port = int(m.group(1))
                if port in CANON_PORTS:
                    continue
                if port in (5300, 5380):  # заведомо не порт: числа в тексте
                    continue
                if re.search(r"(Minute|Second|ms\b|Count|Size|Length|Kbps|Bps|Bytes|Max|Timeout|Percent)", line):
                    continue
                out.append(finding("info", rel, no, "Порт вне карты портов",
                                   f"{port} в строке: {line.strip()[:120]}",
                                   "Если это новый порт — внести в docs/08 §0; если случайное число — уточнить."))
    # Адрес ПК не должен хардкодиться там, где его знает запрос (hostOf).
    for rel in go_files(root):
        text = read(root, rel)
        for no, line in enumerate(text.split("\n"), 1):
            if "192.168.1.10" in line and "hostOf" not in line and not line.strip().startswith("//"):
                out.append(finding("minor", rel, no, "Хардкод адреса ПК",
                                   line.strip()[:140],
                                   "Ссылки на потоки собираются из адреса запроса (hostOf) — иначе ТВ по Wi-Fi не подключится."))
    return out


if __name__ == "__main__":
    main("C09-ports", run)
