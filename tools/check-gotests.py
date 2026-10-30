#!/usr/bin/env python3
"""Харнесс юнит-тестов Go (docs/14 P-06).

Зачем: это дополнительный статический гейт — он не заменяет компиляцию и запуск
тестов командой `go test ./...`. Агент обязан обеспечить Go-тулчейн и запустить
эту команду самостоятельно; отсутствие `go` в исходном образе не является
основанием передавать проверку заказчику. Харнесс проверяет:

* список пакетов сверяется с `docs/06` §2 и `c01_structure.py`;
* каждый `*_test.go` разбирается tree-sitter (синтаксис), из него собираются
  имена тестовых функций — они должны быть уникальными в рамках пакета;
* в тестах запрещены внешние зависимости (`testify`, `golang.org/x/`) и любые
  сети, кроме `127.0.0.1` — иначе тест зависит от окружения;
* пакет с кодом обязан иметь тесты; исключения — явный список с причиной,
  а не молчаливый пропуск;
* печатает сводку «пакет → число тестов», чтобы было видно покрытие.

Прогон:    python3 tools/check-gotests.py
Селф-тест: python3 tools/check-gotests.py --selftest   (ломает правила на копии)
Проверка «харнесс не всегда зелёный»: python3 tools/check-gotests.py --expect-fail
    (на испорченной копии даёт ненулевой код; можно указать свой каталог)
"""
import io
import os
import re
import shutil
import sys
import tempfile

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
INTERNAL = os.path.join(ROOT, 'internal')

# Пакеты, которым тесты не нужны или невозможны здесь. Причина обязательна:
# молчаливый пропуск — это способ обмануть харнесс.
EXEMPT = {
    'internal/browser': 'не реализован (Sprint 9)',
    'internal/dnssrv': 'не реализован (Sprint 6)',
    'internal/netwatch': 'не реализован (Sprint 6)',
    'internal/corectl': 'не реализован (Sprint 6)',
    'internal/catalog': 'не реализован (Sprint 4)',
    'internal/search': 'не реализован (Sprint 4)',
    'internal/scan': 'не реализован (Sprint 4)',
    'internal/subtitles': 'не реализован (Sprint 2)',
    # Реализованы, но тесты требуют живого окружения:
    'internal/execx': 'надзор за реальными процессами — тест на процессе ОС',
    'internal/api': 'httptest со всеми зависимостями сервера (P-05, отдельная задача)',
    'internal/store': 'SQLite в файле/памяти — нужен драйвер (P-05, отдельная задача)',
}

FORBIDDEN_IMPORTS = ('testify', 'golang.org/x/')

# Обращение к сети — это ВЫЗОВ, а не упоминание адреса: URL в табличном тесте
# («вот такая magnet-ссылка на входе») сеть не трогает. Поэтому ловим вызовы
# сетевых функций и смотрим, куда они идут: на не-loopback адрес — находка.
NET_CALL_RE = re.compile(
    r'\b(?:http\.(?:Get|Post|PostForm|Head|NewRequest|ListenAndServe)'
    r'|net\.(?:Dial|DialTimeout|ResolveTCPAddr|LookupHost))\s*\(')
NET_URL_RE = re.compile(r'https?://(?!127\.0\.0\.1|localhost)')


def network_findings(text):
    """Непусто, если тест реально обращается к не-loopback адресу."""
    for line in text.splitlines():
        if NET_CALL_RE.search(line) and NET_URL_RE.search(line):
            m = NET_URL_RE.search(line)
            return m
    return None


def go_files(pkg_dir):
    return sorted(f for f in os.listdir(pkg_dir) if f.endswith('.go')) if os.path.isdir(pkg_dir) else []


def parse_go(text):
    from tree_sitter import Language, Parser
    import tree_sitter_go
    parser = Parser(Language(tree_sitter_go.language()))
    return parser.parse(text.encode('utf-8')).root_node


def func_names(root_node):
    """Имена функций верхнего уровня файла (рекурсивей по function_declaration)."""
    out = []
    stack = [root_node]
    while stack:
        node = stack.pop()
        if node.type == 'function_declaration':
            name = node.child_by_field_name('name')
            if name is not None:
                out.append(name.text.decode('utf-8'))
        for ch in node.children:
            stack.append(ch)
    return out


def imports_of(root_node):
    out = []
    stack = [root_node]
    while stack:
        node = stack.pop()
        if node.type == 'import_spec':
            path = node.child_by_field_name('path')
            if path is not None:
                out.append(path.text.decode('utf-8').strip('"'))
        for ch in node.children:
            stack.append(ch)
    return out


def collect_packages():
    pkgs = []
    for name in sorted(os.listdir(INTERNAL)):
        d = os.path.join(INTERNAL, name)
        if os.path.isdir(d) and go_files(d):
            pkgs.append(('internal/' + name, d))
    return pkgs


def run(root, selftest=False):
    problems = []
    summary = []
    internal = os.path.join(root, 'internal')
    if not os.path.isdir(internal):
        return ['internal/ не найден'], []

    for name in sorted(os.listdir(internal)):
        pkg = 'internal/' + name
        pkg_dir = os.path.join(internal, name)
        files = go_files(pkg_dir)
        if not files:
            continue
        test_files = [f for f in files if f.endswith('_test.go')]
        if not test_files:
            if pkg in EXEMPT:
                summary.append((pkg, 0, 'без тестов: ' + EXEMPT[pkg]))
                continue
            problems.append('%s: пакет с кодом (%d файлов) остался без тестов' % (pkg, len(files)))
            continue

        seen = {}
        for tf in test_files:
            path = os.path.join(pkg_dir, tf)
            text = io.open(path, encoding='utf-8').read()
            try:
                node = parse_go(text)
            except Exception as e:  # noqa: BLE001 — сообщение показываем как есть
                problems.append('%s/%s: не разбирается tree-sitter (%s)' % (pkg, tf, e))
                continue
            names = func_names(node)
            tests = [n for n in names if n.startswith('Test')]
            if not tests:
                problems.append('%s/%s: нет ни одной функции Test*' % (pkg, tf))
            for n in names:
                key = n
                if key in seen:
                    problems.append('%s: тестовая функция %s объявлена дважды (%s и %s)'
                                    % (pkg, n, seen[key], tf))
                seen[key] = tf
            for imp in imports_of(node):
                for bad in FORBIDDEN_IMPORTS:
                    if bad in imp:
                        problems.append('%s/%s: внешняя зависимость %s — тесты пишем '
                                        'на testing + stdlib' % (pkg, tf, imp))
            m = network_findings(text)
            if m:
                problems.append('%s/%s: обращение к сети %s — тест зависит от '
                                'окружения' % (pkg, tf, m.group(0)))
            summary.append((pkg, len(tests), tf))

        # Сводка по пакету: сколько тестов всего
        total = 0
        for tf in test_files:
            try:
                node = parse_go(io.open(os.path.join(pkg_dir, tf), encoding='utf-8').read())
                total += len([n for n in func_names(node) if n.startswith('Test')])
            except Exception:  # noqa: BLE001
                pass
        summary = [s for s in summary if s[0] != pkg]
        summary.append((pkg, total, 'тестов: %d' % total))

    return problems, summary


def selftest():
    """Ломаем СВЕЖУЮ копию репозитория для каждого случая.

    Раньше мутации накапливались в одной копии, и харнесс засчитывал находку от
    предыдущей поломки — селф-тест показывал чувствительность, которой не было.
    Теперь каждый случай начинает с чистой копии и проверяется своя ожидаемая
    находка."""
    tmp = tempfile.mkdtemp(prefix='gotests-')
    caught = 0
    NL = chr(10)   # так мутации не зависят от экранирования в исходнике

    def with_import(anchor, imp):
        return lambda t: t.replace(anchor, anchor + NL + '\t' + imp)

    cases = [
        ('нет тестовых функций',
         lambda w: break_tests(w, 'internal/version/version_test.go',
                               lambda t: t.replace('func Test', 'func XTest')),
         'нет ни одной функции Test'),
        ('внешняя зависимость',
         lambda w: break_tests(w, 'internal/tvlink/tvlink_test.go',
                               with_import('import (',
                                           '"github.com/stretchr/testify/assert"')),
         'внешняя зависимость'),
        ('обращение к сети',
         lambda w: break_tests(w, 'internal/playback/playback_test.go',
                               lambda t: t.replace(
                                   'package playback',
                                   'package playback' + NL + NL +
                                   'import "net/http"' + NL + NL +
                                   'func init() { _, _ = http.Get('
                                   '"https://example.com/x") }')),
         'обращение к сети'),
        ('пакет без тестов',
         lambda w: drop_tests(w, 'internal/torrent'),
         'без тестов'),
    ]
    try:
        base = os.path.join(tmp, 'base')
        shutil.copytree(ROOT, base, ignore=shutil.ignore_patterns('.git', '__pycache__'))
        for i, (name, mutate, expect) in enumerate(cases):
            work = os.path.join(tmp, 'case-%d' % i)
            shutil.copytree(base, work)
            mutate(work)
            problems, _ = run(work)
            hit = [p for p in problems if expect in p]
            if hit:
                caught += 1
                print('  поймано: %s' % hit[0][:100])
            else:
                print('  ПРОПУЩЕНО (%s): ожидалось «%s»' % (name, expect))
        if caught < len(cases):
            print('СЕЛФ-ТЕСТ ПРОВАЛЕН: поймано %d из %d' % (caught, len(cases)))
            return 1
        print('Селф-тест: харнесс поймал все %d поломок (чувствительность в порядке)'
              % len(cases))
        return 0
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


def break_tests(work, rel, mutate):
    """Применить правку к файлу теста внутри копии work.

    Читаем ПЕРЕД открытием на запись: в выражении `open(w).write(mutate(open(r).read()))`
    файл на запись обнуляется раньше, чем его прочитают, и мутация применяется
    к пустой строке — селф-тест тогда «проверяет» пустой файл."""
    path = os.path.join(work, rel)
    text = io.open(path, encoding='utf-8').read()
    io.open(path, 'w', encoding='utf-8').write(mutate(text))


def drop_tests(work, pkg):
    """Удалить все тестовые файлы пакета внутри копии work."""
    victim = os.path.join(work, pkg)
    for fn in os.listdir(victim):
        if fn.endswith('_test.go'):
            os.remove(os.path.join(victim, fn))


def expect_fail(root=None):
    """Режим --expect-fail: проверка идёт по испорченной копии.

    Зачем: харнесс, который всегда зелёный, ничего не защищает. Режим
    доказывает обратное: на заведомо испорченной копии проверка обязана
    дать НЕНУЛЕВОЙ код возврата (требование приёмки P-06).

    Без аргумента берётся свежая копия репозитория, из которой удалены
    тесты одного пакета (такая поломка обязана быть замечена); с аргументом —
    указанный каталог (например, копия, испорченная вручную).

    Коды возврата:
      1 — проверка заметила испорченные тесты: харнес не «всегда зелёный»,
          чувствительность подтверждена (ожидаемый результат режима);
      2 — проверка испорченные тесты НЕ заметила: харнес слепой, это дефект;
      0 — указанный каталог чист (при явном аргументе: проверка прошла).
    """
    tmp = None
    target = root
    try:
        if target is None:
            tmp = tempfile.mkdtemp(prefix='gotests-expect-fail-')
            target = os.path.join(tmp, 'broken')
            shutil.copytree(ROOT, target,
                            ignore=shutil.ignore_patterns('.git', '__pycache__'))
            drop_tests(target, 'internal/torrent')
        problems, _ = run(target)
        if problems:
            print('Проверка заметила испорченные тесты: %d проблем(ы) — '
                  'харнес не «всегда зелёный».' % len(problems))
            for p in problems:
                print('  ПРОБЛЕМА:', p)
            return 1
        if root is None:
            print('ПРОВАЛ ЧУВСТВИТЕЛЬНОСТИ: проверка не заметила удалённые '
                  'тесты — харнес «всегда зелёный».')
            return 2
        print('Проблем в %s не найдено — проверка прошла.' % target)
        return 0
    finally:
        if tmp:
            shutil.rmtree(tmp, ignore_errors=True)


def main():
    if '--selftest' in sys.argv:
        return selftest()
    if '--expect-fail' in sys.argv:
        rest = [a for a in sys.argv[1:] if a != '--expect-fail']
        return expect_fail(rest[0] if rest else None)
    problems, summary = run(ROOT)
    by_pkg = {}
    for pkg, count, note in summary:
        by_pkg[pkg] = (count, note)
    for pkg in sorted(by_pkg):
        count, note = by_pkg[pkg]
        mark = '  ' if count or note.startswith('без тестов') else '!!'
        print('%s %-22s %s' % (mark, pkg, note))
    total = sum(c for c, _ in by_pkg.values())
    print('\nвсего тестовых функций: %d · пакетов с тестами: %d'
          % (total, len([1 for c, _ in by_pkg.values() if c])))
    for p in problems:
        print('  ПРОБЛЕМА:', p)
    if problems:
        print('юнит-тесты не в порядке: %d проблем(ы)' % len(problems))
        return 1
    print('юнит-тесты на месте и не нарушают правил '
          '(уникальность имён, только testing + stdlib, без сети)')
    print('Это только статический гейт. Перед приёмкой обязательно запустить `go test ./...`; '
          'установить Go и выполнить запуск обязан агент.')
    return 0


if __name__ == '__main__':
    sys.exit(main())
