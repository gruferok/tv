#!/usr/bin/env python3
"""C15 — внутренний API клиента: вызовы ORC.<модуль>.<метод> должны существовать.

Ловит опечатки, из-за которых на телевизоре падает экран: в ES5 нет проверки
свойств на этапе сборки, а .wgt ставится на ТВ — отладка дорогая.
Проверка статическая: разбираем все client/js/**.js через esprima и сверяем
множества «определено» (объектные литералы ORC.x / ORC.x = obj) и «вызвано».
"""

import os
import re
import sys

sys.path.insert(0, os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")))
from lib import finding, js_files, main, read  # noqa: E402

NAMESPACES = {"app", "api", "store", "ui", "focus", "keys", "player", "subs", "vkbd",
              "theme", "net", "playback", "loader", "err", "tvinput", "tvlink"}

SKIP_KEYS = {"type", "name", "raw", "value", "kind", "operator", "computed", "optional",
             "delegate", "sourceType", "async", "generator", "directive", "regex", "bigint",
             "loc", "range", "comments", "tokens"}

CALL_RE = re.compile(r"ORC\.(\w+)\.(\w+)")


def is_node(x):
    return x is not None and hasattr(x, "keys") and hasattr(x, "type")


def walk(node, cb):
    if isinstance(node, (list, tuple)):
        for item in node:
            walk(item, cb)
        return
    if not is_node(node):
        return
    cb(node)
    for key in list(node.keys()):
        if key in SKIP_KEYS:
            continue
        walk(getattr(node, key), cb)


def object_keys(obj):
    out = set()
    for prop in (obj.properties or []):
        key = prop.key
        if is_node(key) and key.name:
            out.add(key.name)
    return out


def scan_file(rel, text, defined):
    """Добавляет в defined найденные определения: namespace → набор членов."""
    try:
        import esprima
        tree = esprima.parseScript(text)
    except ImportError:
        return "нет esprima"
    except Exception as exc:  # noqa: BLE001
        return "esprima: %s" % exc

    literals = {}
    alias = {}

    def cb(node):
        if node.type == "VariableDeclarator":
            name = node.id.name if is_node(node.id) else None
            init = node.init
            if name and is_node(init) and init.type == "ObjectExpression":
                literals[name] = object_keys(init)
        if node.type != "AssignmentExpression":
            return
        left = node.left
        if not is_node(left) or left.type != "MemberExpression":
            return
        obj = left.object
        prop = left.property.name if is_node(left.property) else None
        if is_node(obj) and obj.type == "Identifier" and obj.name == "ORC" and prop:
            right = node.right
            if is_node(right) and right.type == "ObjectExpression":
                defined.setdefault(prop, set()).update(object_keys(right))
            elif is_node(right) and right.type == "Identifier":
                alias[prop] = right.name
            else:
                defined.setdefault(prop, set()).add("*")
            return
        if is_node(obj) and obj.type == "MemberExpression":
            inner = obj.object
            if is_node(inner) and inner.type == "Identifier" and inner.name == "ORC":
                ns = obj.property.name if is_node(obj.property) else None
                if ns and prop:
                    defined.setdefault(ns, set()).add(prop)

    walk(tree, cb)
    for ns, ident in alias.items():
        if ident in literals:
            defined.setdefault(ns, set()).update(literals[ident])
    return None


def run(root):
    out = []
    # loader.js тоже определяет клиентский API (ORC.loader) и лежит вне client/js/:
    # без него вызовы ORC.loader.* выглядели как «метод не существует».
    files = [rel for rel in js_files(root)
             if rel.startswith("client/js/") or rel == "client/loader.js"]
    if not files:
        out.append(finding("info", "client/js/", 0, "Клиентского JS нет",
                           "Проверка внутреннего API включится вместе с клиентом (docs/07 §3).",
                           "Писать модули клиента."))
        return out

    defined = {}
    used = {}
    esprima_errors = []
    for rel in files:
        text = read(root, rel)
        err = scan_file(rel, text, defined)
        if err:
            esprima_errors.append((rel, err))
        for ns, member in CALL_RE.findall(text):
            used.setdefault(ns, set()).add(member)

    if esprima_errors:
        for rel, err in esprima_errors:
            out.append(finding("major", rel, 0, "JS не разобран для проверки API клиента",
                               err, "Проверить синтаксис (ES5) — см. агент C07."))
        return out

    for ns, members in sorted(used.items()):
        if ns not in NAMESPACES:
            continue
        known = defined.get(ns, set())
        if "*" in known:
            continue
        for member in sorted(members - known):
            lines = []
            for rel in files:
                text = read(root, rel)
                for no, line in enumerate(text.split("\n"), 1):
                    if "ORC.%s.%s" % (ns, member) in line:
                        lines.append((rel, no, line.strip()[:120]))
            where = lines[0] if lines else (files[0], 0, "")
            out.append(finding("major", where[0], where[1], "Вызов несуществующего метода клиента",
                               "ORC.%s.%s(...) вызывается, но нигде не определён — на ТВ это "
                               "падение экрана в рантайме." % (ns, member),
                               "Опечатка в имени или метод забыт: добавить определение в модуль %s." % ns))

    # Обратная проверка: методы, которые никто не вызывает (кандидаты на удаление).
    for ns, members in sorted(defined.items()):
        if ns not in NAMESPACES:
            continue
        unused = sorted(m for m in members if m != "*" and m not in used.get(ns, set()))
        if len(unused) >= 6:
            out.append(finding("info", "client/js/", 0, "Много неиспользуемых методов ORC.%s" % ns,
                               "Не вызываются: " + ", ".join(unused[:12]),
                               "Проверить, не осталось ли мёртвого кода после рефакторинга."))
    return out


if __name__ == "__main__":
    main("C15-client-api", run)
