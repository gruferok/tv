#!/usr/bin/env python3
"""Сверка вызовов ORC.<module>.<method>() с реальными публичными API модулей клиента.

Зачем: харнесс client/tools/test-tvlink.js мокает модули приложения, поэтому
опечатка или неверная семантика вызова (ORC.subs.current() вместо selected(),
ORC.vkbd.insert(), ORC.player.session() как источник) не видны до запуска на ТВ.
C15 проверяет только транспорт ORC.api; этот инструмент закрывает остальные
модули: имя метода должно существовать в том модуле, который его экспортирует.

Использование: python3 client/tools/check-orc-api.py  (код возврата 1 = есть проблемы).
"""
import io
import os
import re
import sys

CLIENT = os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', 'js')
VIEWS = os.path.join(CLIENT, 'views')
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


def main():
    modules = {}
    calls = {}
    files = [os.path.join(CLIENT, fn) for fn in sorted(os.listdir(CLIENT)) if fn.endswith('.js')]
    if os.path.isdir(VIEWS):
        files += [os.path.join(VIEWS, fn) for fn in sorted(os.listdir(VIEWS)) if fn.endswith('.js')]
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
