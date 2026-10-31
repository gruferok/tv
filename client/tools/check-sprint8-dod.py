#!/usr/bin/env python3
"""DoD Спринта 8 (docs/03 §5) ↔ что реально есть в коде.

DoD звучит как «панель шлёт те же команды, что и пульт (одно ядро)», «канал
переживает обрыв связи с паузой 1→20 с», «"не принимать команды с ПК" выключает
опрос и честно отображается в панели», «test-tvlink.js — зелёный». Каждый пункт
должен быть подтверждаем куском кода, иначе DoD — декларация.

Запуск: python3 client/tools/check-sprint8-dod.py  (код 1 = пункт не подтверждён).
"""
import io
import os
import re
import subprocess
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))


def read(rel):
    return io.open(os.path.join(ROOT, rel), encoding='utf-8').read()


def squash(s):
    return re.sub(r'\s+', '', s)


def main():
    # Неизвестный ключ — ошибка, а не молчаливое «зелено»: иначе опечатка
    # в флаге гейта выглядит как успешная проверка.
    unknown = [a for a in sys.argv[1:] if a not in ('--help', '-h')]
    if unknown:
        print('client/tools/check-sprint8-dod.py: неизвестный ключ ' + ' '.join(unknown))
        print('известные ключи: --help')
        return 2
    if len(sys.argv) > 1:
        print('прогон: python3 client/tools/check-sprint8-dod.py')
        return 0
    tvlink_js = read('client/js/tvlink.js')
    app_js = read('client/js/app.js')
    settings_js = read('client/js/views/settings.js')
    panel = read('web/tv.js')

    checks = [
        ('одно ядро: команда панели доходит до ORC.app.key',
         'ORC.app.key(code, ev)' in tvlink_js and 'ORC.keys.on(' in app_js),
        ('пульт и панель сходятся в onKey',
         'key: function (code, ev) { return onKey(code, ev || {}); }' in app_js),
        ('backoff 1→20 с при обрыве',
         '[1000,2000,5000,10000,20000]' in squash(tvlink_js)),
        ('accepting=false выключает опрос команд',
         'if (!running || !accepting()) { return; }' in tvlink_js),
        ('accepting=false выключает авто-публикацию (кроме принудительной)',
         'if (!accepting() && !force) { return; }' in tvlink_js),
        ('панель показывает «ТВ не принимает команды»',
         'ТВ не принимает команды' in panel),
        ('переключатель «Команды с ПК» в настройках приложения',
         'acceptRemote' in settings_js and 'Команды с ПК' in settings_js),
        ('зеркало отдаёт экран/фокус/воспроизведение',
         all(k in tvlink_js for k in ('screen:', 'focusLabel:', 'positionSec:', 'durationSec:'))),
        ('кнопка «на ТВ» в морде (data-send) и мост в панели',
         'data-send' in read('web/app.js') and 'sendToTv' in panel),
    ]
    r = subprocess.run(['node', 'client/tools/test-tvlink.js'], cwd=ROOT,
                       capture_output=True, text=True)
    checks.append(('test-tvlink.js зелёный', r.returncode == 0))

    bad = [name for name, ok in checks if not ok]
    for name, ok in checks:
        print(('  ok   ' if ok else '  FAIL ') + name)
    print()
    if bad:
        print('НЕ ПОДТВЕРЖДЕНО: %s' % ', '.join(bad))
        return 1
    print('DoD Спринта 8 подтверждён кодом (%d пунктов)' % len(checks))
    return 0


if __name__ == '__main__':
    sys.exit(main())
