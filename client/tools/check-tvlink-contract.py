#!/usr/bin/env python3
"""Сверка контракта зеркала ТВ: ключи, которые шлёт клиент, ↔ json-теги Go.

Зачем: `decodeBody` в API использует `DisallowUnknownFields`, поэтому любое новое
поле на стороне клиента даст 400 BAD_REQUEST на `POST /api/v1/tv/state` — канал
«панель ↔ приложение» молча перестанет работать, а харнессы этого не увидят
(мок не проходит через JSON). Здесь сверяются наборы полей всех пяти структур:
State, AppState, UIState, PlayState, NetState.

Запуск: python3 client/tools/check-tvlink-contract.py  (код 1 = расхождение).
"""
import io
import os
import re
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
JS = os.path.join(ROOT, 'client', 'js', 'tvlink.js')
GO = os.path.join(ROOT, 'internal', 'tvlink', 'tvlink.go')

KEY = re.compile(r'\s*([a-zA-Z]+)\s*:')


def literal_end(src, start):
    depth = 0
    for k in range(start, len(src)):
        if src[k] == '{':
            depth += 1
        elif src[k] == '}':
            depth -= 1
            if depth == 0:
                return k
    return len(src) - 1


def keys_at_depth1(src, start):
    """Ключи объектного литерала на верхнем уровне (depth 1)."""
    end = literal_end(src, start)
    seg = src[start:end + 1]
    depth = 0
    out = set()
    i = 0
    while i < len(seg):
        c = seg[i]
        if c == '{':
            depth += 1
            i += 1
            if depth == 1:
                m = KEY.match(seg, i)
                if m:
                    out.add(m.group(1))
                    i = m.end()
            continue
        if c == '}':
            depth -= 1
            i += 1
            continue
        if depth == 1 and c == ',':
            m = KEY.match(seg, i + 1)
            if m:
                out.add(m.group(1))
                i = m.end()
                continue
        i += 1
    return out


def main():
    js = io.open(JS, encoding='utf-8').read()
    go = io.open(GO, encoding='utf-8').read()

    body = js[js.index('function collectState()'):js.index('function sendState(')]
    client = {}
    for key in ('app', 'ui', 'net'):
        m = re.search(r'\b%s: \{' % key, body)
        client[key] = keys_at_depth1(body, m.end() - 1) if m else set()
    k = body.index('play = {')
    client['play'] = keys_at_depth1(body, k + len('play = ') - 1)
    ret = body.rindex('return {')
    client['state'] = keys_at_depth1(body, ret + len('return ') - 1)
    if 'body.updatedAt' in js:  # служебное поле добавляется в sendState
        client['state'].add('updatedAt')

    def tags(struct):
        m = re.search(r'type %s struct \{(.*?)\n\}' % struct, go, flags=re.S)
        return set(re.findall(r'json:"([a-zA-Z]+)', m.group(1)))

    bad = []
    for key, struct in (('state', 'State'), ('app', 'AppState'), ('ui', 'UIState'),
                        ('play', 'PlayState'), ('net', 'NetState')):
        have, want = client[key], tags(struct)
        only_client = sorted(have - want)
        only_go = sorted(want - have)
        print('%-10s клиент %-2d · Go %-2d · только клиент: %-20s · только Go: %s'
              % (key, len(have), len(want), only_client or '—', only_go or '—'))
        if only_client:
            bad.append('%s: клиент шлёт %s — Go такого поля не знает → 400 BAD_REQUEST'
                       % (struct, only_client))
        if only_go:
            bad.append('%s: Go ждёт %s — клиент не шлёт' % (struct, only_go))

    for line in bad:
        print('  ПРОБЛЕМА: ' + line)
    if bad:
        print('РАСХОЖДЕНИЙ: %d' % len(bad))
        return 1
    print('контракт зеркала совпадает')
    return 0


if __name__ == '__main__':
    sys.exit(main())
