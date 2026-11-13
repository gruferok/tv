#!/usr/bin/env python3
"""Сверка вызовов ORC.<module>.<method>() с реальными публичными API модулей клиента.

Зачем: харнесс client/tools/test-tvlink.js мокает модули приложения, поэтому
опечатка или неверная семантика вызова (ORC.subs.current() вместо selected(),
ORC.vkbd.insert(), ORC.player.session() как источник) не видны до запуска на ТВ.
C15 проверяет только транспорт ORC.api; этот инструмент закрывает остальные
модули: имя метода должно существовать в том модуле, который его экспортирует.

Дополнительно сверяются ТЕЛА запросов: сервер разбирает JSON с
DisallowUnknownFields, поэтому лишнее поле в api.js — это 400 ещё до обработчика
(так «Добавить раздачу» с ТВ всегда падало из-за savePath — ревью 2026-10-29).

Использование: python3 client/tools/check-orc-api.py  (код возврата 1 = есть проблемы).
"""
import io
import os
import re
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
CLIENT = os.path.join(HERE, '..', 'js')
REPO = os.path.dirname(os.path.dirname(HERE))
API_JS = os.path.join(CLIENT, 'api.js')
DTO_GO = os.path.join(REPO, 'internal', 'api', 'dto.go')

# Тела запросов, которые клиент отправляет в API: (метод клиента, путь, DTO сервера).
# Проверяется, что набор ключей объекта — подмножество json-тегов структуры:
# decodeBody включает DisallowUnknownFields, и лишнее поле даёт 400.
BODY_CONTRACTS = [
    ('torrentAdd', '/api/v1/torrents', 'AddTorrentRequest'),
    ('browserOpen', '/api/v1/browser/open', 'BrowserOpenRequest'),
]
# loader.js экспортирует ORC.loader и лежит вне client/js — его тоже надо знать,
# иначе вызов ORC.loader.failed() из boot-guard.js выглядит как опечатка.
EXTRA_FILES = [os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', 'loader.js')]

# keys.CODES — данные, а не методы; api — транспортный слой, его проверяет C15.
IGNORE = {'keys', 'api'}


def object_body(src, start):
    """Тело объектного литерала: start указывает на '{' после '='."""
    depth = 0
    for i in range(start, len(src)):
        c = src[i]
        if c == '{':
            depth += 1
        elif c == '}':
            depth -= 1
            if depth == 0:
                return src[start + 1:i]
    return None


def module_api(src, name):
    """Публичные ключи модуля: `ORC.<name> = {…}` либо `var <name> = {…}; ORC.<name> = <name>;`."""
    m = re.search(r'ORC\.%s = \{' % re.escape(name), src)
    if m:
        body = object_body(src, m.end() - 1)
        return set(re.findall(r'^\s{4}([A-Za-z_$][\w$]*)\s*:', body, flags=re.M)) if body else None
    if ('ORC.%s = %s;' % (name, name)) in src:
        m2 = re.search(r'\n  var %s = \{' % re.escape(name), src)
        if not m2:
            return None
        body = object_body(src, m2.end() - 1)
        return set(re.findall(r'^\s{4}([A-Za-z_$][\w$]*)\s*:', body, flags=re.M)) if body else None
    return None


def function_body(src, name):
    """Тело `name: function (...) { ... }` из api.js (по балансу фигурных скобок)."""
    m = re.search(r'\b%s\s*:\s*function\s*\(' % re.escape(name), src)
    if not m:
        return None
    start = src.find('{', m.end())
    if start < 0:
        return None
    depth = 0
    for i in range(start, len(src)):
        if src[i] == '{':
            depth += 1
        elif src[i] == '}':
            depth -= 1
            if depth == 0:
                return src[start + 1:i]
    return None


def object_keys_after(src, marker):
    """Ключи первого объектного литерала после строки marker."""
    i = src.find(marker)
    if i < 0:
        return set()
    start = src.find('{', i + len(marker))
    if start < 0:
        return set()
    depth = 0
    end = None
    for j in range(start, len(src)):
        if src[j] == '{':
            depth += 1
        elif src[j] == '}':
            depth -= 1
            if depth == 0:
                end = j
                break
    if end is None:
        return set()
    body = src[start + 1:end]
    return set(re.findall(r'(?:^|,)\s*([A-Za-z_$][\w$]*)\s*:', body, flags=re.M))


def struct_json_fields(path, name):
    """json-имена полей Go-структуры (без omitempty) или None, если структуры нет."""
    src = io.open(path, encoding='utf-8').read()
    m = re.search(r'type\s+%s\s+struct\s*\{(.*?)\n\}' % re.escape(name), src, flags=re.S)
    if not m:
        return None
    fields = set()
    for line in m.group(1).splitlines():
        tag = re.search(r'json:"([^",]+)', line)
        if tag and tag.group(1) != '-':
            fields.add(tag.group(1))
    return fields


def check_bodies():
    """Расхождения тел запросов клиента и DTO сервера."""
    if not (os.path.exists(API_JS) and os.path.exists(DTO_GO)):
        return []
    src = io.open(API_JS, encoding='utf-8').read()
    problems = []
    for method, path, dto in BODY_CONTRACTS:
        body = function_body(src, method)
        if body is None:
            problems.append('ORC.api.%s: функция не найдена в api.js' % method)
            continue
        sent = object_keys_after(body, "'%s'" % path)
        if not sent:
            problems.append('ORC.api.%s: не найдено тело запроса к %s' % (method, path))
            continue
        declared = struct_json_fields(DTO_GO, dto)
        if declared is None:
            problems.append('DTO %s не найдена в internal/api/dto.go' % dto)
            continue
        extra = sorted(sent - declared)
        if extra:
            problems.append('ORC.api.%s отправляет поля вне %s: %s (%s) — DisallowUnknownFields даст 400'
                            % (method, dto, ', '.join(extra), path))
    return problems


def main():
    # Неизвестный ключ — ошибка, а не молчаливое «зелено»: иначе опечатка
    # в флаге гейта выглядит как успешная проверка.
    unknown = [a for a in sys.argv[1:] if a not in ('--help', '-h')]
    if unknown:
        print('client/tools/check-orc-api.py: неизвестный ключ ' + ' '.join(unknown))
        print('известные ключи: --help')
        return 2
    if len(sys.argv) > 1:
        print('прогон: python3 client/tools/check-orc-api.py')
        return 0
    modules = {}
    calls = {}
    files = [os.path.join(CLIENT, fn) for fn in sorted(os.listdir(CLIENT)) if fn.endswith('.js')]
    files += [p for p in EXTRA_FILES if os.path.exists(p)]
    for path in files:
        fn = os.path.basename(path)
        src = io.open(path, encoding='utf-8').read()
        for name in sorted(set(re.findall(r'ORC\.([a-z]\w*) = ', src))):
            api = module_api(src, name)
            if api:
                modules.setdefault(name, (fn, api))
        for m in re.finditer(r'ORC\.([a-z]\w*)\.([A-Za-z_$][\w$]*)\(', src):
            calls.setdefault((m.group(1), m.group(2)), set()).add(fn)

    bad = []
    for (mod, meth), files in sorted(calls.items()):
        if mod in IGNORE:
            continue
        if mod not in modules:
            bad.append('нет модуля ORC.%s → %s()  из %s' % (mod, meth, ', '.join(sorted(files))))
            continue
        owner, api = modules[mod]
        if meth not in api:
            bad.append('ORC.%s (в %s) без метода %s()  из %s'
                       % (mod, owner, meth, ', '.join(sorted(files))))

    for line in check_bodies():
        bad.append(line)

    print('модулей: %d · уникальных вызовов ORC.*: %d' % (len(modules), len(calls)))
    for line in bad:
        print('  ПРОБЛЕМА: ' + line)
    if bad:
        print('ЕСТЬ ПРОБЛЕМЫ: %d' % len(bad))
        return 1
    print('все вызовы ORC.<module>.<method>() существуют')
    return 0


if __name__ == '__main__':
    sys.exit(main())
