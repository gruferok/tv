#!/usr/bin/env python3
"""C14 — синхронизация «код ↔ доки»: константы и упомянутые документы существуют."""

import os
import re
import sys

sys.path.insert(0, os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")))
from lib import docs, finding, go_files, main, read, walk_files  # noqa: E402

DOC_REF_RE = re.compile(r"docs/[0-9]{2}-[a-z0-9\-]+\.md|docs/specs/[a-z0-9\-]+\.md")


def run(root):
    out = []
    existing = set(walk_files(root, [".md"]))
    code = {rel: read(root, rel) for rel in go_files(root)}
    all_code = "\n".join(code.values())
    doc_text = "".join(docs(root).values())

    # 1. Ссылки на документы в комментариях кода должны существовать.
    for rel, text in code.items():
        for no, line in enumerate(text.split("\n"), 1):
            for m in DOC_REF_RE.finditer(line):
                ref = m.group(0)
                if ref not in existing:
                    out.append(finding("minor", rel, no, "Ссылка на несуществующий документ",
                                       f"{ref} упомянут в коде, но файла нет.",
                                       "Исправить ссылку или создать документ."))
    # 2. Бюджет битрейта: 63 = 90 × 70 %. Если числа разошлись — это расхождение кода и docs/06 §3.
    budget_mentions = set(int(x) for x in re.findall(r"maxBitrateMbps\"?\s*[:=]\s*(\d+)", all_code + doc_text))
    if budget_mentions and budget_mentions != {63}:
        out.append(finding("major", "internal/config/tvprofile.go", 0, "Значение бюджета битрейта разошлось",
                           f"В коде/доках встречается {sorted(budget_mentions)} — канон: 63 (90 × 70 %).",
                           "Оставить 63 и ссылаться на него."))
    # 3. Длина сегмента HLS: документировано 4 с.
    if re.search(r"segmentSec\D{0,6}(\d+)", all_code):
        vals = set(int(x) for x in re.findall(r"segmentSec\D{0,6}(\d+)", all_code))
        if vals - {4}:
            out.append(finding("major", "internal/config/config.go", 0, "segmentSec вне канона",
                               f"Найдено {sorted(vals)}: поддерживается только 4 (docs/06 §6).",
                               "Оставить 4 — под него настроены keyframe-выравнивание и прогрев."))
    # 4. Порты в коде должны совпадать с docs/08 §0.
    canon = {8000: "API", 8001: "HLS", 8002: "файлы", 53: "DNS", 8090: "TorrServer"}
    for rel, text in code.items():
        for no, line in enumerate(text.split("\n"), 1):
            m = re.search(r"(apiPort|hlsPort|filesPort)\D{0,4}(\d+)", line)
            if not m:
                continue
            name, port = m.group(1), int(m.group(2))
            expect = {"apiPort": 8000, "hlsPort": 8001, "filesPort": 8002}[name]
            if port != expect and "Default" not in line:
                continue
            if port != expect:
                out.append(finding("major", rel, no, "Порт вне канона",
                                   f"{name} = {port}, канон — {expect} ({canon[expect]}).",
                                   "Исправить в коде и конфиге."))
    # 5. Версия схемы БД: одна и та же в коде и в доки.
    code_ver = re.search(r"SchemaVersion\s*=\s*(\d+)", code.get("internal/store/store.go", ""))
    doc_ver = re.search(r"схема v(\d+)", doc_text, re.I) or re.search(r"schema_version.*?v(\d+)", doc_text, re.I)
    if code_ver and doc_ver and code_ver.group(1) != doc_ver.group(1):
        out.append(finding("major", "internal/store/store.go", 0, "Версия схемы БД расходится",
                           f"Код: v{code_ver.group(1)}, документация: v{doc_ver.group(1)}.",
                           "Синхронизировать и поднять только с миграцией вперёд."))
    # 6. Ссылки на спецификации клиента из серверного кода (docs/07) — проверить существование.
    if "docs/07" in all_code and "docs/07-client-spec.md" not in existing:
        out.append(finding("major", "docs/07-client-spec.md", 0, "Нет спеки клиента",
                           "Код ссылается на docs/07, файла нет.", "Восстановить документ."))
    return out


if __name__ == "__main__":
    main("C14-docsync", run)
