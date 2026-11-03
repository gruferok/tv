#!/usr/bin/env python3
"""Сверка контракта канала ТВ: поля зеркала (клиент ↔ json-теги Go) и словарь
команд (KEYMAP клиента ↔ appKeys/appActions Go ↔ кнопки веб-панели).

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


# --- словарь команд: три независимых списка одного контракта (docs/08 §12) ---

def js_keymap(js):
    """KEY_NAMES клиента: {'left': 'LEFT', ...} → {'left', ...} + цифры 0..9,
    которые клиент обрабатывает отдельной ветвью codeFor()."""
    m = re.search(r'var KEY_NAMES = \{(.*?)\n  \};', js, flags=re.S)
    if not m:
        return set()
    out = set(re.findall(r"([a-z0-9]+)\s*:", m.group(1)))
    if "name >= '0' && name <= '9'" in js:
        out.update(str(d) for d in range(10))
    return out


def go_map(go, name):
    """appKeys/appActions Go: map[string]bool{...} → множество ключей."""
    m = re.search(r'var %s = map\[string\]bool\{(.*?)\n\}' % name, go, flags=re.S)
    if not m:
        return set()
    return set(re.findall(r'"([a-z0-9]+)"\s*:', m.group(1)))


def panel_keys(panel):
    """Кнопки пульта в веб-панели: массив строк внутри «Навигация» и соседей."""
    out = set()
    for m in re.finditer(r"key\('([a-z0-9]+)'\)", panel):
        out.add(m.group(1))
    # KEY_GROUPS: ['Подпись', ['play', 'pause', …]] и PAD: [['up', '▲', …], …]
    for block in re.finditer(r"\[[^\[\]]*\[((?:'[a-z0-9]+'\s*,\s*)+)", panel):
        out.update(re.findall(r"'([a-z0-9]+)'", block.group(1)))
    return out


def check_vocabulary(js, go):
    """Сравнить KEYMAP клиента, appKeys/appActions Go и кнопки панели."""
    bad = []
    client = js_keymap(js)
    keys = go_map(go, 'appKeys')
    actions = go_map(go, 'appActions')
    panel = set()
    panel_path = os.path.join(ROOT, 'web', 'tv.js')
    if os.path.exists(panel_path):
        panel = panel_keys(io.open(panel_path, encoding='utf-8').read())

    print('словарь    клиент %-2d · Go appKeys %-2d · панель %-2d'
          % (len(client), len(keys), len(panel)))
    only_client = sorted(client - keys)
    only_go = sorted(keys - client)
    only_panel = sorted(panel - keys)
    if only_client:
        bad.append('KEYMAP клиента содержит %s — appKeys Go отвергнет команду' % only_client)
    if only_go:
        bad.append('appKeys Go содержит %s — клиент такую клавишу не понимает' % only_go)
    if only_panel:
        bad.append('панель шлёт %s — appKeys Go такой клавиши не знает' % only_panel)
    if not actions:
        bad.append('в internal/tvlink нет appActions — контракт действий потерян')
    return bad


def main():
    # Неизвестный ключ — ошибка, а не молчаливое «зелено»: иначе опечатка
    # в флаге гейта выглядит как успешная проверка.
    unknown = [a for a in sys.argv[1:] if a not in ('--help', '-h')]
    if unknown:
        print('client/tools/check-tvlink-contract.py: неизвестный ключ ' + ' '.join(unknown))
        print('известные ключи: --help')
        return 2
    if len(sys.argv) > 1:
        print('прогон: python3 client/tools/check-tvlink-contract.py')
        return 0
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

    bad.extend(check_vocabulary(js, go))

    for line in bad:
        print('  ПРОБЛЕМА: ' + line)
    if bad:
        print('РАСХОЖДЕНИЙ: %d' % len(bad))
        return 1
    print('контракт зеркала и словарь команд совпадают')
    return 0


if __name__ == '__main__':
    sys.exit(main())
