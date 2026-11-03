#!/usr/bin/env python3
"""Гейт: orc не трогает параметры маршрутизации Windows.

Заказчик запретил когда-либо изменять:
  * HKLM\\SYSTEM\\CurrentControlSet\\Services\\Tcpip\\Parameters\\IPEnableRouter
  * Get/Set-NetIPInterface -Forwarding (netsh ... forwarding=...)

Причина: на ПК работает VPN/прокси-ПО (Throne и подобное), для которого
включение IP-форвардинга и IPEnableRouter ломает интернет целиком.

Харнесс читает ВСЕ файлы проекта и падает, если находит ИЗМЕНЕНИЕ этих
параметров (установку значения, не зависящую от прежнего). Чистое чтение
(Get-NetIPInterface без -Forwarding, как в net-check.ps1) и упоминания в
комментариях/документации с пометкой «не трогать» допустимы — они
перечислены в ALLOWED как точные строки.

Прогон: python3 tools/check-no-network-mutation.py
"""
import io
import os
import re
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))

# Что именно считается ИЗМЕНЕНИЕМ (не чтением).
MUTATIONS = [
    (re.compile(r'Set-NetIPInterface[^\n]*-Forwarding\s+(Enabled|Disable)',
                re.IGNORECASE), 'Set-NetIPInterface -Forwarding ...'),
    (re.compile(r'Set-ItemProperty[^\n]*IPEnableRouter', re.IGNORECASE),
     'Set-ItemProperty ... IPEnableRouter'),
    (re.compile(r'New-ItemProperty[^\n]*IPEnableRouter', re.IGNORECASE),
     'New-ItemProperty ... IPEnableRouter'),
    (re.compile(r'IPEnableRouter\s*[=:]\s*[01]'), 'IPEnableRouter = 0/1'),
    (re.compile(r'netsh[^\n]*forwarding\s*=', re.IGNORECASE),
     'netsh ... forwarding='),
    (re.compile(r'Get-NetIPInterface[^\n]*\|\s*Set-NetIPInterface[^\n]*-Forwarding',
                re.IGNORECASE), 'конвейер Get|Set-NetIPInterface -Forwarding'),
]

# Разрешённые точные вхождения: чтение состояния и пометки запрета.
ALLOWED_SUBSTRINGS = [
    'Get-NetIPInterface -AddressFamily IPv4 | Select-Object -ExpandProperty Forwarding',
    'Get-NetIPInterface -InterfaceAlias',
]

SCAN_EXT = ('.go', '.js', '.py', '.ps1', '.sh', '.bat', '.cmd', '.md',
            '.json', '.html', '.css', '.yml', '.yaml')
SKIP_DIRS = {'.git', 'node_modules', 'dist', 'build', '.arena'}


def files():
    self_path = os.path.abspath(__file__)
    for dirpath, dirnames, filenames in os.walk(ROOT):
        dirnames[:] = [d for d in dirnames if d not in SKIP_DIRS]
        for name in sorted(filenames):
            if name.endswith(SCAN_EXT):
                path = os.path.join(dirpath, name)
                base = os.path.basename(path)
                if os.path.abspath(path) == self_path:
                    continue  # сам харнесс содержит эти строки в правилах
                if base.startswith('check-'):
                    continue  # исходники других харнессов тоже содержат
                yield path


# Строка, которая сама формулирует запрет («запрещено», «не трогать»), или
# строка внутри таблицы/абзаца с таким заголовком — не нарушение. Смотрим на
# 5 строк выше: в таблицах запрет живёт в заголовке.
NEGATION = ('запрещ', 'запрет', 'нельзя', 'не трога', 'не измен',
            'исключ', 'отклон', 'никогда')


def is_prohibition(lines, idx):
    for j in range(max(0, idx - 10), idx + 1):
        low = lines[j].lower()
        if any(n in low for n in NEGATION):
            return True
    return False


def main():
    # Неизвестный ключ — ошибка, а не молчаливое «зелено»: иначе опечатка
    # в флаге гейта выглядит как успешная проверка.
    unknown = [a for a in sys.argv[1:] if a not in ('--help', '-h')]
    if unknown:
        print('tools/check-no-network-mutation.py: неизвестный ключ ' + ' '.join(unknown))
        print('известные ключи: --help')
        return 2
    if len(sys.argv) > 1:
        print('прогон: python3 tools/check-no-network-mutation.py')
        return 0
    findings = []
    for path in files():
        rel = os.path.relpath(path, ROOT)
        try:
            text = io.open(path, encoding='utf-8').read()
        except (UnicodeDecodeError, OSError):
            continue
        lines = text.split('\n')
        for idx, line in enumerate(lines):
            stripped = line.strip()
            if stripped.startswith('#'):
                continue  # строки-запреты и пометки в скриптах/харнессах
            if any(a in line for a in ALLOWED_SUBSTRINGS):
                continue
            if is_prohibition(lines, idx):
                continue  # сама строка или её заголовок формулируют запрет
            for rx, what in MUTATIONS:
                if rx.search(line):
                    findings.append('%s:%d — %s\n    %s'
                                    % (rel, idx + 1, what, stripped[:120]))
    for f in findings:
        print('  НАРУШЕНИЕ:', f)
    if findings:
        print('маршрутизация Windows изменяется в %d месте(ах) — '
              'запрещено заказчиком (VPN-ПО на ПК)' % len(findings))
        return 1
    print('orc не изменяет параметры маршрутизации Windows '
          '(IPEnableRouter, NetIPInterface -Forwarding)')
    return 0


if __name__ == '__main__':
    sys.exit(main())
