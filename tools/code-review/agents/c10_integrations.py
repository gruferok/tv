#!/usr/bin/env python3
"""C10 — интеграции: маршруты TorrServer и ключи sing-box ⇄ docs/06 §7 и docs/09."""

import os
import re
import sys

sys.path.insert(0, os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")))
from lib import docs, finding, go_files, main, read  # noqa: E402

# Ключи sing-box, которых быть НЕ должно (проверено ревью по исходникам, docs/09 §5).
FORBIDDEN_KEYS = {
    "inet4_address": "заменён на address (1.10+)",
    '"sniff":': "в TUN-инбаунде ключа нет — снифание задаётся action: sniff в правиле",
    '"stack":': "deprecated, удаляется в 1.17",
    '"auto_redirect": false': "бессмысленное значение (либо включено, либо ключа нет)",
    '"vpn-out"': "выдуманный outbound — outbounds генерируются по профилям",
}


def run(root):
    out = []
    doc_text = "".join(t for p, t in docs(root).items() if p.startswith(("docs/06", "docs/09")))
    code = {rel: read(root, rel) for rel in go_files(root)}
    all_code = "\n".join(code.values())

    for key, why in FORBIDDEN_KEYS.items():
        for rel, text in code.items():
            for no, line in enumerate(text.split("\n"), 1):
                if key in line:
                    out.append(finding("major", rel, no, f"Запрещённый ключ sing-box: {key}",
                                       f"{why}. Строка: {line.strip()[:140]}",
                                       "Сгенерировать конфиг ядра по актуальной схеме (docs/09 §5)."))

    # Маршруты TorrServer, которые использует код, должны быть описаны в спеке.
    used = set()
    for rel, text in code.items():
        if not rel.startswith("internal/torrent"):
            continue
        for m in re.finditer(r'"(/(?:gst|ffp|torrents|torrent/upload|cache|viewed|stream|play|settings|storage/settings|echo)[^"]*)"', text):
            route = m.group(1)
            base = re.sub(r"%s.*", "", route).rstrip("/")
            used.add(base or route)
            if base and base.split("/")[1] not in doc_text:
                out.append(finding("major", rel, 0, "Маршрут TorrServer вне спеки",
                                   f"Код использует {base}, но в docs/06 §7 такого маршрута нет.",
                                   "Свериться с исходниками TorrServer и дополнить спеку."))
    if not used:
        out.append(finding("major", "internal/torrent/client.go", 0, "Адаптер TorrServer не использует маршруты",
                           "Похоже, клиент TorrServer не обращается ни к одному документированному маршруту."))
    # Обязательство: TorrServer слушает только loopback.
    torr = code.get("internal/torrent/client.go", "")
    if "loopback" not in torr and "127.0.0.1" not in torr:
        out.append(finding("major", "internal/torrent/client.go", 0, "Нет проверки loopback для TorrServer",
                           "docs/06 §7: TorrServer слушает только 127.0.0.1; адаптер должен это гарантировать."))
    return out


if __name__ == "__main__":
    main("C10-integrations", run)
