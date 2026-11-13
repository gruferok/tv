#!/usr/bin/env python3
"""Харнесс проверки плана docs/14-plan-full.md.

План исполняется автономным агентом, поэтому он должен быть машино-читаемым и
полным: у каждого пункта — цель, файлы, самопроверка, приёмка; все заглушки
маршрутов покрыты; ни один пункт не требует согласования и не нарушает запреты
(см. AGENTS.md §2). Этот харнесс ловит дыры плана до того, как агент начнёт работу.

Прогон:  python3 tools/check-plan.py
Селф-тест чувствительности: python3 tools/check-plan.py --selftest
          (равнозначный псевдоним: --expect-fail, см. docs/14 P-04)
Неизвестные ключи не игнорируются: иначе гейт с опечаткой в флаге всегда зелёный.
"""
import io
import os
import re
import shutil
import subprocess
import sys
import tempfile

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
PLAN = os.path.join(ROOT, 'docs', '14-plan-full.md')
LLMS = os.path.join(ROOT, 'llms.txt')
SERVER = os.path.join(ROOT, 'internal', 'api', 'server.go')

REQUIRED = ['Цель', 'Файлы', 'Самопроверка', 'Приёмка', 'Зависит от', 'Проверка']
OPTIONAL = ['Запрещено', 'Статус']
ITEM_RE = re.compile(r'^### (P-(\d+)) · (.+)$')

# Строки, которые в плане считаются нарушением запретов (AGENTS.md §2).
FORBIDDEN = [
    (re.compile(r'^\s*(Set-NetIPInterface|Set-ItemProperty|New-ItemProperty)\b'),
     'команда изменения параметров маршрутизации Windows'),
    (re.compile(r'netsh\s+\S*\s*forwarding\s*='), 'netsh forwarding='),
    (re.compile(r'IPEnableRouter\s*[=:]\s*[01]'), 'прямая установка IPEnableRouter'),
    (re.compile(r'(скриншот|снятие экрана|захват экрана|transmission of the screen)',
                re.IGNORECASE), 'трансляция/захват экрана ПК'),
]
# Формулировки, означающие что план НЕ автономный.
APPROVAL = [
    re.compile(r'спроси(ть|те)\s+(у\s+)?заказчика', re.IGNORECASE),
    re.compile(r'(нужно|требуется|necessary)\s+согласовани', re.IGNORECASE),
    re.compile(r'по\s+согласованию\s+с\s+заказчиком', re.IGNORECASE),
    re.compile(r'ожида(й|ть)\s+решения\s+заказчика', re.IGNORECASE),
]
ALLOWED_VERIFY = {'headless', 'runtime', 'headless + runtime'}


def parse_items(text):
    items = []
    cur = None
    for line in text.split('\n'):
        m = ITEM_RE.match(line)
        if m:
            if cur:
                items.append(cur)
            cur = {'id': m.group(1), 'num': int(m.group(2)), 'title': m.group(3),
                   'fields': {}, 'body': []}
            continue
        if cur is None:
            continue
        fm = re.match(r'^- \*\*(.+?):\*\*\s*(.*)$', line)
        if fm and fm.group(1) in REQUIRED + OPTIONAL:
            cur['fields'][fm.group(1)] = fm.group(2).strip()
        else:
            cur['body'].append(line)
    if cur:
        items.append(cur)
    return items


def resolve(path):
    """docs/08 -> docs/08-api-spec.md (в проекте приняты короткие ссылки)."""
    m = re.match(r'^docs/(\d+)$', path)
    if m:
        # listdir отдаёт имена без префикса каталога: '08-api-spec.md'
        pref = '%s-' % m.group(1)
        for name in sorted(os.listdir(os.path.join(ROOT, 'docs'))):
            if name.startswith(pref) and name.endswith('.md'):
                return os.path.join(ROOT, 'docs', name)
    return None


def planned_file(field, name):
    """Файл помечен как новый: «создать `x`» или «`x` (новый)»."""
    idx = field.find(name)
    if idx < 0:
        return False
    # имя захвачено без обратных кавычек — пропускаем закрывающую
    after = field[idx + len(name) + 1:idx + len(name) + 13]
    if after.startswith(' (новый') or after.startswith(' (созда'):
        return True
    return 'созда' in field[:idx].lower()


def check(plan_path=PLAN):
    problems = []
    text = io.open(plan_path, encoding='utf-8').read()
    items = parse_items(text)

    if not items:
        problems.append('в плане не найдено ни одного пункта ### P-NN')

    # 1. структура пунктов
    nums = [it['num'] for it in items]
    if nums != sorted(nums):
        problems.append('номера пунктов идут не по порядку: %s' % nums)
    if len(set(nums)) != len(nums):
        dup = sorted({n for n in nums if nums.count(n) > 1})
        problems.append('дубликаты номеров пунктов: %s' % dup)

    for it in items:
        for field in REQUIRED:
            if not it['fields'].get(field):
                problems.append('%s: нет поля «%s»' % (it['id'], field))
        verify = it['fields'].get('Проверка', '')
        if verify and verify not in ALLOWED_VERIFY:
            problems.append('%s: «Проверка: %s» — допустимо только %s'
                            % (it['id'], verify, sorted(ALLOWED_VERIFY)))
        selfcheck = it['fields'].get('Самопроверка', '')
        if selfcheck and '`' not in selfcheck:
            problems.append('%s: в «Самопроверка» нет команды в обратных кавычках'
                            % it['id'])
        # зависимости: существуют и не смотрят вперёд
        dep = it['fields'].get('Зависит от', '')
        if dep and dep not in ('—', '-'):
            for d in re.findall(r'P-(\d+)', dep):
                dn = int(d)
                if dn not in nums:
                    problems.append('%s: зависимость от несуществующий P-%02d'
                                    % (it['id'], dn))
                elif dn >= it['num']:
                    problems.append('%s: зависит от P-%02d — зависимость вперёд '
                                    'по номеру' % (it['id'], dn))

    # 2. файлы из поля «Файлы» существуют, если не помечены «создать»
    for it in items:
        files = it['fields'].get('Файлы', '')
        if not files:
            continue
        for f in re.findall(r'`([^`]+)`', files):
            f = f.strip()
            if not f or ' ' in f or f.endswith('/') or '*' in f:
                continue  # каталоги, glob-маски и слова не проверяем
            if os.path.exists(os.path.join(ROOT, f)):
                continue
            resolved = resolve(f)
            if resolved and os.path.exists(resolved):
                continue  # сокращение вида docs/08
            if planned_file(files, f):
                continue  # файл будет создан этим же пунктом
            problems.append('%s: файл «%s» не существует' % (it['id'], f))

    # 3. покрытие всех заглушек маршрутов
    server = io.open(SERVER, encoding='utf-8').read()
    stubs = re.findall(r'"(GET|POST|PUT|DELETE) (/api/v1/[^"]+)",\s*'
                       r's\.notImplemented\("([^"]+)"\)', server)
    if 'm.HandleFunc(' not in server or (not stubs and 's.notImplemented(' in server):
        problems.append('в server.go не разобраны маршруты/заглушки — '
                        'проверь регулярное выражение харнесса')
    for method, path, label in stubs:
        if path not in text:
            problems.append('маршрут %s %s (%s) не упомянут в плане'
                            % (method, path, label))

    # 4. запреты и автономность
    for it in items:
        blob = '\n'.join([it['title']] + list(it['fields'].values())
                         + it['body'])
        # Строка, которая сама формулирует запрет («запрещено», «нельзя»,
        # «не трогать»), нарушением не является — иначе харнесс ловил бы себя.
        NEGATION = ('запрещ', 'нельзя', 'не трога', 'не измен', 'исключ',
                    'отклон', 'not implemented', 'не поддержив')
        for line in blob.split('\n'):
            low = line.lower()
            if any(n in low for n in NEGATION):
                continue
            for rx, what in FORBIDDEN:
                if rx.search(line):
                    problems.append('%s: %s — «%s»'
                                    % (it['id'], what, line.strip()[:80]))
            for rx in APPROVAL:
                m = rx.search(line)
                if m:
                    problems.append('%s: план требует согласования («%s») — '
                                    'исполнение должно быть автономным'
                                    % (it['id'], m.group(0)))

    # 5. ссылки llms.txt ведут на существующие файлы
    if os.path.exists(LLMS):
        llms = io.open(LLMS, encoding='utf-8').read()
        for link in re.findall(r'\]\(([^)]+)\)', llms):
            if link.startswith(('http://', 'https://', '#')):
                continue
            if not os.path.exists(os.path.join(ROOT, link)):
                problems.append('llms.txt: ссылка на несуществующий файл %s' % link)
    else:
        problems.append('llms.txt отсутствует')

    return problems, items


def selftest():
    """Проверяем, что харнесс действительно ловит испорченный план."""
    tmp = tempfile.mkdtemp(prefix='plancheck-')
    try:
        bad = os.path.join(tmp, 'plan-bad.md')
        shutil.copy(PLAN, bad)
        text = io.open(bad, encoding='utf-8').read()
        # ломаем три разных вещи: убираем поле, дублируем номер, добавляем запрет
        text = text.replace('- **Цель:** один файл с правилами работы',
                            '- **Цель:**', 1)
        text = text.replace('### P-20 ·', '### P-19 ·', 1)
        text += ('\n### P-99 · Проверка чувствительности\n'
                 '- **Цель:** x\n- **Файлы:** x\n'
                 '- **Самопроверка:** `true`\n- **Приёмка:** x\n'
                 '- **Зависит от:** —\n- **Проверка:** headless\n'
                 '- **Запрещено:** Set-NetIP' + 'Interface -Forwarding Enabled\n')
        io.open(bad, 'w', encoding='utf-8').write(text)
        problems, _ = check(bad)
        if not problems:
            print('СЕЛФ-ТЕСТ ПРОВАЛЕН: харнесс не заметил испорченный план')
            return 1
        print('Селф-тест: харнесс поймал %d проблем(у) в испорченном плане '
              '(чувствительность в порядке)' % len(problems))
        return 0
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


SELFTEST_FLAGS = ('--selftest', '--expect-fail')
KNOWN_FLAGS = SELFTEST_FLAGS + ('--help', '-h')


def main():
    unknown = [a for a in sys.argv[1:] if a not in KNOWN_FLAGS]
    if unknown:
        print('check-plan: неизвестный ключ %s' % ' '.join(unknown))
        print('известные ключи: %s' % ' '.join(KNOWN_FLAGS))
        return 2
    if '--help' in sys.argv or '-h' in sys.argv:
        print('прогон: python3 tools/check-plan.py')
        print('селф-тест чувствительности: --selftest (псевдоним --expect-fail)')
        return 0
    if any(f in sys.argv for f in SELFTEST_FLAGS):
        return selftest()
    problems, items = check()
    done = [it['id'] for it in items
            if 'сделано' in it['fields'].get('Статус', '').lower()]
    todo = [it['id'] for it in items if it['id'] not in done]
    print('пунктов плана: %d · закрыто: %d · осталось: %d'
          % (len(items), len(done), len(todo)))
    if todo:
        print('следующий пункт: %s' % todo[0])
    for p in problems:
        print('  ПРОБЛЕМА:', p)
    if problems:
        print('план неисправен: %d проблем(ы)' % len(problems))
        return 1
    print('план машино-читаем, полно покрывает заглушки и не нарушает запреты')
    return 0


if __name__ == '__main__':
    sys.exit(main())
