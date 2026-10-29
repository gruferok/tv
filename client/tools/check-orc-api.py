#!/usr/bin/env python3
"""Сверка вызовов ORC.<module>.<method>() с реальными публичными API модулей клиента.

Зачем: харнесс client/tools/test-tvlink.js мокает модули приложения, поэтому
опечатка или неверная семантика вызова (ORC.subs.current() вместо selected(),
ORC.vkbd.insert(), ORC.player.session() как источник) не видны до запуска на ТВ.
C15 проверяет только транспорт ORC.api; этот инструмент закрывает остальные
модули: имя метода должно существовать в том модуле, который его экспортирует.

Второй раздел — тела запросов: ключи объектных литералов в api.post/api.put
сверяются с json-тегами структур запросов в internal/api и internal/config.
Сервер разбирает тела с DisallowUnknownFields, поэтому лишний ключ — это не
«сервер проигнорирует», а 400 на каждое нажатие кнопки: именно так «Добавить
раздачу» с ТВ была сломана полем savePath, которого нет в AddTorrentRequest
(блокер B-2, ревью 29.10.2026).

Использование: python3 client/tools/check-orc-api.py  (код возврата 1 = есть проблемы).
"""
import io
import os
import re
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
CLIENT = os.path.join(HERE, '..', 'js')
ROOT = os.path.join(HERE, '..', '..')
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


# Маршруты-заглушки (notImplemented) и тела, которые морда шлёт в обход DTO:
# их ключи проверять не по чему — сервер отвечает NOT_IMPLEMENTED, не читая тело.
BODY_IGNORE = {
    'target':   'POST /api/v1/net/check — заглушка Sprint 6, тело не разбирается',
    'enabled':  'POST /api/v1/net/forwarding — заглушка Sprint 6, тело не разбирается',
}
# Поля, которые морда шлёт намеренно «с запасом» и сервер знает о них из config.
BODY_EXTRA_OK = set()


def go_json_tags(*dirs):
    """Все json-имена полей структур из перечисленных пакетов."""
    tags = set()
    for d in dirs:
        for name in sorted(os.listdir(d)):
            if not name.endswith('.go') or name.endswith('_test.go'):
                continue
            src = io.open(os.path.join(d, name), encoding='utf-8').read()
            for m in re.finditer(r'`json:"([^"]*)"`', src):
                for part in m.group(1).split(','):
                    part = part.strip()
                    if part and part != '-':
                        tags.add(part)
    return tags


def object_keys(body):
    """Ключи верхнего уровня объектного литерала JS."""
    keys, depth, i, n = [], 1, 0, len(body)  # depth=1: мы уже внутри литерала
    while i < n:
        c = body[i]
        if c in '{[(':
            depth += 1
            i += 1
            continue
        if c in '}])':
            depth -= 1
            i += 1
            continue
        if c in '"\'':
            q = c
            j = i + 1
            while j < n and body[j] != q:
                j += 2 if body[j] == '\\' else 1
            text = body[i + 1:j]
            if depth == 1:
                k = j + 1
                while k < n and body[k] in ' \t\r\n':
                    k += 1
                if k < n and body[k] == ':':
                    keys.append(text)
            i = j + 1
            continue
        if (c.isalpha() or c in '_$') and depth == 1:
            m = re.match(r'[A-Za-z_$][\w$]*', body[i:])
            word = m.group(0)
            k = i + len(word)
            while k < n and body[k] in ' \t\r\n':
                k += 1
            if k < n and body[k] == ':':
                keys.append(word)
            i = k
            continue
        i += 1
    return keys


def request_body_problems():
    """Ключи тел api.post/api.put должны существовать в DTO сервера."""
    known = go_json_tags(os.path.join(ROOT, 'internal', 'api'), os.path.join(ROOT, 'internal', 'config'))
    problems, checked = [], 0
    files = [os.path.join(CLIENT, fn) for fn in sorted(os.listdir(CLIENT)) if fn.endswith('.js')]
    for path in files:
        src = io.open(path, encoding='utf-8').read()
        fn = os.path.basename(path)
        for m in re.finditer(r"api\.(?:post|put)\(\s*'([^']*)'[^,]*,\s*\{", src):
            route = m.group(1)
            start = m.end() - 1
            depth, i = 0, start
            while i < len(src):
                if src[i] == '{':
                    depth += 1
                elif src[i] == '}':
                    depth -= 1
                    if depth == 0:
                        break
                i += 1
            keys = object_keys(src[start + 1:i])
            if not keys:
                continue
            checked += 1
            for key in keys:
                if key in known or key in BODY_EXTRA_OK or key in BODY_IGNORE:
                    continue
                problems.append('%s → %s: поля "%s" нет ни в одном DTO сервера (сервер ответит 400)'
                                % (fn, route, key))
    return problems, checked


def main():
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

    body_bad, bodies = request_body_problems()

    print('модулей: %d · уникальных вызовов ORC.*: %d · тел запросов: %d'
          % (len(modules), len(calls), bodies))
    for line in bad + body_bad:
        print('  ПРОБЛЕМА: ' + line)
    if bad or body_bad:
        print('ЕСТЬ ПРОБЛЕМЫ: %d' % (len(bad) + len(body_bad)))
        return 1
    print('все вызовы ORC.<module>.<method>() существуют; тела запросов совпадают с DTO')
    return 0


if __name__ == '__main__':
    sys.exit(main())
