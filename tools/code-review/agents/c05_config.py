#!/usr/bin/env python3
"""C05 — конфигурация: struct-теги кода ⇄ пример orc.config.json в docs/06 §3."""

import os
import re
import sys

sys.path.insert(0, os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")))
from lib import docs, finding, main, read  # noqa: E402


def doc_key_names(text):
    """Множество имён ключей (без пути) из примера jsonc — устойчиво к вложенности."""
    m = re.search(r"```jsonc\n(.*?)```", text, flags=re.S)
    if not m:
        return set()
    block = re.sub(r"//.*", "", m.group(1))
    return set(re.findall(r'"([A-Za-z0-9_]+)"\s*:', block))


def doc_keys(text):
    """Ключи из jsonc-примера конфига: только верхний уровень и вложенные (через точку)."""
    m = re.search(r"```jsonc\n(.*?)```", text, flags=re.S)
    if not m:
        return set()
    block = re.sub(r"//.*", "", m.group(1))
    block = re.sub(r"\.\.\..*", '"…"', block)
    keys = set()
    stack = []
    for ch in block:
        pass
    # Простой построчный разбор: отслеживаем вложенность по фигурным скобкам.
    depth_keys = []
    for line in block.split("\n"):
        stripped = line.strip()
        if not stripped:
            continue
        opens = stripped.count("{")
        closes = stripped.count("}")
        mkey = re.match(r'"([A-Za-z0-9_]+)"\s*:', stripped)
        if mkey:
            path = ".".join(depth_keys + [mkey.group(1)])
            keys.add(path)
        if opens and not mkey:
            pass
        if opens and closes:
            continue
        if opens:
            if mkey:
                depth_keys.append(mkey.group(1))
            elif depth_keys:
                pass
        if closes and not opens:
            for _ in range(closes):
                if depth_keys:
                    depth_keys.pop()
    return keys


def code_keys(root):
    """json-теги структур конфига: config.X → путь вида auth.token."""
    text = read(root, "internal/config/config.go")
    keys = set()
    # ищем структуры и их поля: type Auth struct { Token string `json:"token"` }
    for sm in re.finditer(r"type\s+(\w+)\s+struct\s*\{(.*?)\n\}", text, flags=re.S):
        name, body = sm.group(1), sm.group(2)
        field_keys = re.findall(r'`json:"([A-Za-z0-9_]+)"`', body)
        for k in field_keys:
            keys.add((name, k))
    # связи: Config содержит Auth с тегом auth
    cfg_body = re.search(r"type\s+Config\s+struct\s*\{(.*?)\n\}", text, flags=re.S)
    links = {}
    if cfg_body:
        for fm in re.finditer(r'(\w+)\s+\w+\s+`json:"([A-Za-z0-9_]+)"`', cfg_body.group(1)):
            links[fm.group(1)] = fm.group(2)
    out = set()
    for (typ, key) in keys:
        for field, jname in links.items():
            if field == typ:
                out.add(jname + "." + key)
    out |= {j for j in links.values()}
    return out


def run(root):
    out = []
    doc = "".join(t for p, t in docs(root).items() if p.startswith("docs/06"))
    if not doc:
        return [finding("major", "docs/06-server-spec.md", 0, "Нет спеки сервера", "Не из чего сверять конфиг.")]
    dk = doc_keys(doc)
    ck = code_keys(root)
    if not ck:
        return [finding("major", "internal/config/config.go", 0, "Не удалось прочитать структуры конфига",
                        "Агент не нашёл json-теги — проверить формат структур.")]
    names = doc_key_names(doc)
    for key in sorted(dk):
        if key in ck or key.split(".")[0] in ck or key.split(".")[-1] in names:
            continue
        if key.count(".") == 0:
            out.append(finding("major", "docs/06-server-spec.md", 0, "Секция конфига не реализована",
                               f"В примере конфига есть «{key}», а в структурах Go — нет.",
                               "Добавить структуру/поле или убрать из примера."))
    # Ключи внутри секций, которые агент не смог сопоставить (эвристика) — только сведение.
    unknown_top = sorted({k.split(".")[0] for k in ck} - {k.split(".")[0] for k in dk} - names)
    if unknown_top:
        out.append(finding("minor", "internal/config/config.go", 0, "Секции конфига вне примера",
                           "В коде есть секции, которых нет в примере docs/06 §3: " + ", ".join(unknown_top) + ".",
                           "Дополнить пример конфига — иначе пользователь о них не узнает."))
    # Ключи конфига, которые читают python-инструменты, должны существовать
    # в структурах Go: иначе инструмент молча берёт свой дефолт и игнорирует
    # настройку пользователя (было: dns.allowCIDR вместо dns.allowCidr).
    sections = {k.split(".")[0] for k in ck}
    for rel in ("tools/gen-proxy-rules.py",):
        if not os.path.exists(os.path.join(root, rel)):
            continue
        for no, line in enumerate(read(root, rel).split("\n"), 1):
            for m in re.finditer(r"get\(cfg,\s*'([A-Za-z0-9_.]+)'", line):
                key = m.group(1)
                if key.split(".")[0] not in sections:
                    continue  # раздела в конфиге нет (настройка из tv.env) — не наша забота
                if key in ck:
                    continue
                out.append(finding("major", rel, no, "Инструмент читает несуществующий ключ конфига",
                                   f"Ключ «{key}» есть в {rel}, но в структурах конфига его нет.",
                                   "Взять настоящее имя ключа (например dns.allowCidr)."))
    # Дефолты: значения из Default() должны попадать в пример.
    defaults = read(root, "internal/config/config.go")
    if "func Default()" not in defaults:
        out.append(finding("major", "internal/config/config.go", 0, "Нет функции Default()",
                           "Конфиг первого запуска должен где-то задаваться (bootstrapConfig полагается на Default)."))
    return out


if __name__ == "__main__":
    main("C05-config", run)
