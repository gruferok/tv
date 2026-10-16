#!/usr/bin/env python3
"""C03 — кросс-пакетные ссылки: импорты, символы, дубликаты объявлений.

Мандат специально узкий: проверяем то, что компилятор Go гарантирует,
но без компилятора — импорты существуют, символы объявлены, дубликатов нет.
"""

import os
import re
import sys

sys.path.insert(0, os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")))
from lib import (  # noqa: E402
    finding, go_calls, go_declarations, go_files, go_imports, go_package, main, read,
)

STDLIB_HINT = ("context", "errors", "fmt", "time", "os", "net", "http", "strings", "sync", "encoding",
               "log", "sort", "strconv", "io", "path", "filepath", "database", "crypto", "bufio",
               "bytes", "runtime", "syscall", "flag", "embed", "regexp", "math", "unicode")


def build_tag(text):
    """Выражение //go:build файла (пустая строка — файл собирается всегда)."""
    m = re.search(r"//go:build\s+(.+)", text)
    return m.group(1).strip() if m else ""


def collect_packages(root):
    """{каталог: {"name": имя пакета, "symbols": {имя: вид}, "tags": {имя: тег}}}."""
    pkgs = {}
    for rel in go_files(root):
        text = read(root, rel)
        d = os.path.dirname(rel)
        info = pkgs.setdefault(d, {"name": "", "symbols": {}, "files": [], "tags": {}})
        info["files"].append(rel)
        info["name"] = info["name"] or _pkg_name(text)
        for name, kind in go_declarations(text).items():
            first = info["symbols"].get(name)
            if first is not None and not kind.startswith("method") and not first.startswith("method"):
                # Одинаковые имена в файлах с разными build-тегами (windows/!windows) — это норма Go,
                # конфликт возможен только у файлов с одинаковым набором тегов.
                prev_tag = info["tags"].get(name, "")
                if prev_tag == info["tags"].get(name + "|prev"):
                    pass
                info.setdefault("dups", []).append((name, rel, first, prev_tag, info.get("prev_file_" + name, "")))
            info["symbols"][name] = kind
            info["tags"][name] = build_tag(text)
            info["prev_file_" + name] = rel
    return pkgs


def _pkg_name(text):
    m = re.search(r"^package\s+([A-Za-z_][A-Za-z0-9_]*)", text, flags=re.M)
    return m.group(1) if m else ""


STDLIB_PKGS = {"fmt", "http", "errors", "context", "time", "slog", "json", "os", "io", "strings",
               "strconv", "sync", "sort", "bytes", "path", "url", "regexp", "net", "log", "math", "sql"}

PKG_NAMES = {"database", "sqlite", "slog", "slogtest", "atomic", "url", "zip", "json", "rand", "hex",
             "base64", "sha256", "exec", "signal", "syscall", "filepath", "bufio", "bytes", "csv",
             "scanner", "tls", "big", "sort", "strconv", "strings", "tablewriter"}


def declared_idents(text):
    """Имена, объявленные в файле (переменные, параметры, приёмники) — чтобы не путать их с пакетами."""
    names = set(re.findall(r"\b(?:var|const)\s+([A-Za-z_][A-Za-z0-9_]*)", text))
    names |= set(re.findall(r"\b([A-Za-z_][A-Za-z0-9_]*)\s*:=", text))
    names |= set(re.findall(r"func\s*\([^)]*?\b([A-Za-z_][A-Za-z0-9_]*)\s+[*\w.\[\]]+\)", text))  # приёмники
    names |= set(re.findall(r"for\s+([A-Za-z_][A-Za-z0-9_]*)\s*(?:,|:=|in)", text))
    return names


def run(root):
    out = []
    pkgs = collect_packages(root)
    by_import = {("orc/" + d if d else "orc"): info for d, info in pkgs.items()}
    repo_pkg_names = {info["name"] for info in pkgs.values() if info["name"]}

    for rel in go_files(root):
        text = read(root, rel)
        imports = go_imports(text)
        local_map = {}
        for imp in imports:
            if imp in by_import:
                local_map[by_import[imp]["name"] or os.path.basename(imp)] = imp
            if imp.startswith("orc/") and imp not in by_import:
                out.append(finding("major", rel, 1, "Импорт несуществующего пакета",
                                   f"Импортируется {imp}, но каталога в репозитории нет — сборка упадёт.",
                                   "Создать пакет или исправить путь импорта."))

        # Квалификатор вызова, который не импортирован и не объявлен локально, —
        # почти всегда забытый импорт или опечатка в имени пакета (в т.ч. внутри репозитория).
        local_names = declared_idents(text) | set(local_map) | {"s"}  # s — сокращение для получателя метода
        # Импортировано — это только импорты ЭТОГО файла (local_map тут не годится: в нём все пакеты репо).
        imported_names = {imp.split("/")[-1] for imp in imports} | STDLIB_PKGS
        for name, _nargs, line_no, line in go_calls(text):
            head, dot, tail = name.partition(".")
            if not dot or not tail or not tail[0].isupper():
                continue
            if head in imported_names or head in local_names or head in ("fmt", "http", "errors", "context", "time", "slog"):
                continue
            if head in repo_pkg_names or head in PKG_NAMES:
                out.append(finding("major", rel, line_no, "Вызов через неизвестный квалификатор",
                                   f"{name}: «{head}» не импортирован в этом файле и не объявлен локально.",
                                   "Добавить импорт или исправить имя."))

    # Дубликаты объявлений в пакете — проверяем один раз на пакет.
    for d, info in sorted(pkgs.items()):
        for name, dup_rel, first_kind, prev_tag, prev_file in info.get("dups", []):
            same_tag = prev_tag == info["tags"].get(name, "")
            if not same_tag:
                # Разные build-теги — законная платформенная пара (windows / !windows).
                continue
            out.append(finding("major", dup_rel, 0, "Повторное объявление символа в пакете",
                               f"«{name}» объявлен в {prev_file or 'другом файле'} и в {dup_rel} "
                               f"с одинаковыми build-условиями (тег: «{prev_tag or 'нет'}»).",
                               "Переименовать, удалить дубль или развести build-тегами."))
        # Обращения pkg.Symbol должны разрешаться.
        for name, _nargs, line_no, line in go_calls(text):
            if "." not in name:
                continue
            head, _, tail = name.partition(".")
            if head not in local_map:
                continue
            target = by_import[local_map[head]]
            tail = tail.split(".")[0]
            if tail and tail[0].isupper() and tail not in target["symbols"]:
                out.append(finding("major", rel, line_no, "Обращение к несуществующему символу",
                                   f"{name}: в пакете {local_map[head]} нет объявления «{tail}».",
                                   "Добавить функцию/тип или исправить имя."))
    return out


if __name__ == "__main__":
    main("C03-symbols", run)
