#!/usr/bin/env python3
"""C02 — синтаксис Go: разбор tree-sitter без ошибок, форматирование, «мусор»."""

import os
import re
import sys

sys.path.insert(0, os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")))
from lib import (  # noqa: E402
    finding, go_error_nodes, go_files, go_imports, go_package, main, parse_go, read,
)


def run(root):
    out = []
    for rel in go_files(root):
        text = read(root, rel)
        if not text:
            out.append(finding("major", rel, 0, "Файл не читается как UTF-8", "Проверить кодировку."))
            continue
        root_node = parse_go(text)
        errors = go_error_nodes(root_node)
        if errors:
            first = errors[0]
            line = first.start_point[0] + 1
            out.append(finding("major", rel, line, "Синтаксическая ошибка Go",
                               f"tree-sitter: {len(errors)} узел(ов) ERROR. Первая — строка {line}: "
                               f"{first.text.decode('utf-8', 'replace')[:160]}",
                               "Исправить синтаксис (файл не скомпилируется)."))
        pkg = go_package(root_node)
        dir_name = os.path.basename(os.path.dirname(rel)) or "."
        if not pkg:
            out.append(finding("major", rel, 1, "Нет объявления package", "Файл не является пакетом Go."))
        elif pkg in ("main",) and not rel.startswith("cmd/"):
            out.append(finding("major", rel, 1, "package main вне cmd/", "Основные пакеты должны быть библиотечными.",
                               "Перенести в cmd/<имя>."))
        elif pkg != "main" and pkg != dir_name.replace("-", "_"):
            out.append(finding("minor", rel, 1, "Имя пакета не совпадает с каталогом",
                               f"package {pkg} в каталоге {dir_name}: читателю тяжело ориентироваться.",
                               "Привести к имени каталога."))

        # Импорт «на будущее» без использования — компилятор Go это запрещает.
        body = re.sub(r"^import\s*\(.*?\)\s*$", "", text, flags=re.S | re.M)
        body = re.sub(r'^import\s+"[^"]+"\s*$', "", body, flags=re.M)
        for imp in go_imports(root_node):
            local = imp.split("/")[-1]
            if imp.startswith("orc/"):
                local = imp.split("/")[-1]
            if local in ("sqlite",):
                continue  # blank-import драйвера SQLite
            if re.search(r"\b" + re.escape(local) + r"\.", body) is None and f'"{imp}"' in text:
                # Проверяем только «обычные» импорты (без подчёркивания и алиасов).
                if not re.search(r"(_|\w+)\s+\"" + re.escape(imp) + r"\"", text):
                    out.append(finding("major", rel, 1, "Импорт не используется",
                                       f"Пакет {imp} импортирован, но не используется в файле — "
                                       "это ошибка сборки Go («imported and not used»).",
                                       "Убрать импорт или использовать пакет."))

        # Мусор: отладочные принты в библиотечных пакетах, закомментированный код блоками.
        if rel.startswith("internal/"):
            for no, line in enumerate(text.split("\n"), 1):
                if re.search(r"\bfmt\.Print(ln|f)?\(", line) and "//" not in line.split("fmt.")[0]:
                    out.append(finding("minor", rel, no, "Печать в stdout вместо логгера",
                                       line.strip()[:140],
                                       "В сервисе (служба Windows) stdout никуда не идёт — использовать lg.Info/Warn."))
                if re.match(r"^\s*//\s*(TODO|FIXME|XXX)\b", line):
                    out.append(finding("info", rel, no, "Маркер TODO в коде", line.strip()[:140],
                                       "Привязать к спринту в комментарии или убрать."))
    return out


if __name__ == "__main__":
    main("C02-goparse", run)
