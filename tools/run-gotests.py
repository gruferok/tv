#!/usr/bin/env python3
"""Запуск Go-гейтов orc одной командой (локально и в CI).

Зачем: `AGENTS.md` §3 требует `go build ./...`, `go test ./...` и gofmt, но
запускать их руками каждый раз легко забыть, а часть проверок имеет нюансы:

* `-race` нужен обязательно: гонки в реестре сессий, корнях «полки» и токене
  доступа были настоящими (см. раунд 2 ревью 29.10.2026) и ловятся только так;
* `gofmt -l` печатает список файлов, а не код возврата — без разбора легко
  пропустить ненулевой список (16 файлов были неотформатированы);
* на Linux падал `go test`: `extOf`/`ParseName`/id источника считались по
  правилам Windows (обратный слэш) — теперь это регрессия под контролем.

Использование:
    python3 tools/run-gotests.py              # build + vet + test -race + gofmt
    python3 tools/run-gotests.py --no-race    # без -race (нет CGO/сборки под race)
    python3 tools/run-gotests.py --go /path/to/go

Код возврата 1 — хоть одна проверка не прошла (в CI это красный прогон).
"""

import argparse
import os
import shutil
import subprocess
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))


def run(cmd, cwd=ROOT):
    """Запускает команду и печатает её вывод; возвращает код возврата."""
    print('$ ' + ' '.join(cmd), flush=True)
    try:
        proc = subprocess.run(cmd, cwd=cwd, text=True, capture_output=True)
    except FileNotFoundError:
        print('  НЕ НАЙДЕНО: %s (установите Go 1.22+)' % cmd[0])
        return 127
    out = (proc.stdout or '') + (proc.stderr or '')
    if out.strip():
        print('\n'.join('  ' + line for line in out.strip().splitlines()))
    return proc.returncode


def main():
    ap = argparse.ArgumentParser(description='Go-гейты orc: build, vet, test (-race), gofmt')
    ap.add_argument('--go', default=None, help='путь к go (по умолчанию из PATH)')
    ap.add_argument('--no-race', action='store_true', help='не запускать go test с -race')
    ap.add_argument('--pkg', default='./...', help='какие пакеты проверять (по умолчанию ./...)')
    args = ap.parse_args()

    go = args.go or shutil.which('go')
    if not go:
        print('ОШИБКА: go не найден в PATH. Установите Go 1.22+ или укажите --go.')
        return 1
    gofmt = os.path.join(os.path.dirname(go), 'gofmt')
    if not os.path.exists(gofmt):
        gofmt = shutil.which('gofmt') or 'gofmt'

    failed = []

    if run([go, 'build', args.pkg]) != 0:
        failed.append('go build')
    if run([go, 'vet', args.pkg]) != 0:
        failed.append('go vet')

    test_cmd = [go, 'test']
    if not args.no_race:
        test_cmd.append('-race')
    test_cmd.append(args.pkg)
    if run(test_cmd) != 0:
        failed.append('go test' + ('' if args.no_race else ' -race'))

    # gofmt -l печатает файлы и ВСЕГДА возвращает 0 — разбираем список сами.
    print('$ %s -l cmd internal web' % gofmt, flush=True)
    proc = subprocess.run([gofmt, '-l', 'cmd', 'internal', 'web'], cwd=ROOT, text=True, capture_output=True)
    unformatted = [line.strip() for line in (proc.stdout or '').splitlines() if line.strip()]
    if proc.returncode != 0:
        print('  ОШИБКА gofmt: %s' % (proc.stderr or '').strip())
        failed.append('gofmt')
    elif unformatted:
        print('  не отформатировано (%d): %s' % (len(unformatted), ', '.join(unformatted)))
        print('  исправить: %s -w %s' % (gofmt, ' '.join(unformatted)))
        failed.append('gofmt (%d файлов)' % len(unformatted))
    else:
        print('  чисто')

    print()
    if failed:
        print('ПРОВАЛЕНО: %s' % ', '.join(failed))
        return 1
    print('Go-гейты пройдены: build, vet, test%s, gofmt' % ('' if args.no_race else ' -race'))
    return 0


if __name__ == '__main__':
    sys.exit(main())
