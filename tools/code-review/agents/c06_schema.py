#!/usr/bin/env python3
"""C06 — схема БД: schema.sql ⇄ docs/06 §4 и SQL в репозиториях."""

import os
import re
import sys

sys.path.insert(0, os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")))
from lib import docs, finding, go_files, main, read  # noqa: E402

CREATE_RE = re.compile(r"CREATE TABLE IF NOT EXISTS\s+(\w+)\s*\((.*?)\);", re.S)
CREATE_DOC_RE = re.compile(r"CREATE TABLE\s+(\w+)\s*\((.*?)\);", re.S)


def columns_of(body):
    cols = set()
    for line in body.split("\n"):
        line = line.strip().rstrip(",")
        if not line or line.startswith("--") or line.upper().startswith(("PRIMARY KEY", "FOREIGN KEY",
                                                                        "UNIQUE", "CHECK", "CONSTRAINT")):
            continue
        m = re.match(r"([A-Za-z_][A-Za-z0-9_]*)", line)
        if m:
            cols.add(m.group(1).lower())
    return cols


def tables(text, rx):
    out = {}
    for m in rx.finditer(text):
        out[m.group(1).lower()] = columns_of(m.group(2))
    return out


def run(root):
    out = []
    doc_text = "".join(t for p, t in docs(root).items() if p.startswith("docs/06"))
    schema = read(root, "internal/store/schema.sql")
    if not schema:
        return [finding("major", "internal/store/schema.sql", 0, "Нет схемы БД", "Файл schema.sql отсутствует.")]
    doc_tables = tables(doc_text, CREATE_DOC_RE)
    code_tables = tables(schema, CREATE_RE)

    for name, cols in sorted(doc_tables.items()):
        if name not in code_tables:
            out.append(finding("major", "internal/store/schema.sql", 0, "Таблица из спеки отсутствует в схеме",
                               f"docs/06 §4 описывает таблицу {name}, в schema.sql её нет.",
                               "Добавить таблицу или убрать из спеки."))
            continue
        missing = sorted(cols - code_tables[name])
        if missing:
            out.append(finding("major", "internal/store/schema.sql", 0, "Колонки из спеки отсутствуют",
                               f"Таблица {name}: нет колонок {missing}.",
                               "Добавить колонки (миграции — только вперёд)."))
        extra = sorted(code_tables[name] - cols)
        if extra:
            out.append(finding("minor", "internal/store/schema.sql", 0, "Колонки вне спеки",
                               f"Таблица {name}: в схеме есть {extra}, в docs/06 §4 их нет.",
                               "Дополнить спеку — иначе контракт БД расходится с кодом."))

    # SQL в Go: колонки, упомянутые в запросах, должны существовать в схеме.
    for rel in go_files(root):
        if not rel.startswith("internal/store/"):
            continue
        text = read(root, rel)
        sql_patterns = [
            ("SELECT ... FROM", r"\bFROM\s+(\w+)"),
            ("INSERT INTO", r"\bINSERT\s+INTO\s+(\w+)"),
            ("UPDATE", r"\bUPDATE\s+(\w+)\s+SET"),
            ("DELETE FROM", r"\bDELETE\s+FROM\s+(\w+)"),
        ]
        for verb, pattern in sql_patterns:
            for m2 in re.finditer(pattern, text):
                table = m2.group(1).lower()
                if table in ("sqlite_master", "pragma_table_info", "sqlite_schema"):
                    continue
                if table not in code_tables:
                    line = text[: m2.start()].count("\n") + 1
                    out.append(finding("major", rel, line, "SQL обращается к неизвестной таблице",
                                       f"{verb} {table}: таблицы нет в schema.sql.",
                                       "Исправить запрос или добавить таблицу."))
    return out


if __name__ == "__main__":
    main("C06-schema", run)
