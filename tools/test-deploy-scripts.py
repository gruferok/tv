#!/usr/bin/env python3
"""Гейт: скрипты эксплуатации не делают опасного (находка 23).

Проверяются четыре скрипта, которые запускаются руками на ПК с Windows и
потому не попадают ни в go test, ни в node-харнессы:

  * tools/deploy.ps1       — установка на ТВ: устройство выбирается по TV_IP,
                             при неоднозначности (несколько устройств sdb) —
                             отказ, а не «первое из списка»;
  * tools/net-check.ps1    — `-Json` завершается ненулевым кодом при `fail`,
                             иначе автоматизация считает провал успехом;
  * tools/backup.ps1       — прошлый архив дня не удаляется до успешной
                             проверки нового;
  * tools/gen-proxy-rules.py — читает `dns.allowCidr` (имя ключа в
                             internal/config), а не `dns.allowCIDR`.

Почему проверка gen-proxy-rules.py поведенческая, а .ps1 — по тексту:
PowerShell в CI на Linux нет, а ставить его ради трёх инвариантов — лишняя
зависимость. Для Python-скрипта запускаем его по-настоящему с временным
конфигом и смотрим на вывод. Для .ps1 проверяем именно те конструкции, которые
отличают исправленный скрипт от сломанного, и дополнительно убеждаемся, что
опасная конструкция не вернулась.

Прогон: python3 tools/test-deploy-scripts.py
"""
import importlib.util
import io
import json
import os
import sys
import tempfile

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
TOOLS = os.path.join(ROOT, 'tools')

failures = []
checks = 0


def check(name, fn):
    global checks
    checks += 1
    try:
        fn()
    except AssertionError as e:
        failures.append('%s: %s' % (name, e))
        print('  ПРОВАЛ — %s: %s' % (name, e))
    except Exception as e:  # скрипт переименовали функцию/уронили импорт
        failures.append('%s: %s: %s' % (name, type(e).__name__, e))
        print('  ПРОВАЛ — %s: %s: %s' % (name, type(e).__name__, e))
    else:
        print('  ok — %s' % name)


def read(name):
    return io.open(os.path.join(TOOLS, name), encoding='utf-8').read()


def must(haystack, needle, why):
    assert needle in haystack, 'нет %r (%s)' % (needle, why)


def must_not(haystack, needle, why):
    assert needle not in haystack, 'опасная конструкция %r вернулась (%s)' % (needle, why)


# ---------------------------------------------------------------- deploy.ps1

def load_gen_proxy_rules():
    path = os.path.join(TOOLS, 'gen-proxy-rules.py')
    spec = importlib.util.spec_from_file_location('gen_proxy_rules', path)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def gen_rules_output(cfg, fmt='singbox'):
    """Запускает генератор с временным конфигом и возвращает stdout."""
    mod = load_gen_proxy_rules()
    fd, path = tempfile.mkstemp(suffix='.json')
    with os.fdopen(fd, 'w', encoding='utf-8') as f:
        json.dump(cfg, f)
    saved_argv, saved_stdout = sys.argv, sys.stdout
    buf = io.StringIO()
    try:
        sys.argv = ['gen-proxy-rules.py', '--config', path, '--format', fmt,
                    '--tv', '10.0.5.60', '--pc', '10.0.5.10']
        sys.stdout = buf
        rc = mod.main()
    finally:
        sys.argv, sys.stdout = saved_argv, saved_stdout
        os.unlink(path)
    assert rc == 0, 'генератор вернул код %s' % rc
    return buf.getvalue()


def test_deploy_selects_tv_by_ip():
    s = read('deploy.ps1')
    must(s, '$sdbDevices', 'список устройств sdb собирается целиком')
    must(s, '$onOurTv', 'устройства фильтруются по адресу нашей ТВ')
    must(s, "$_ -eq $target -or $_ -eq $tvIp -or $_.StartsWith($tvIp + ':')",
         'совпадение по TV_IP и точному target')
    must(s, 'if ($onOurTv.Count -eq 0) {', 'нет устройства нашей ТВ — отказ')
    must(s, 'if ($onOurTv.Count -gt 1) {', 'несколько устройств — отказ, а не угадывание')
    must(s, 'sdb disconnect', 'отказ объясняет, как убрать неоднозначность')
    must_not(s, "if ($line -match 'device\\s+(\\w+)') {\n        $devTarget = $Matches[1]\n        break",
             'первое устройство из списка')


def test_net_check_json_exit_code():
    s = read('net-check.ps1')
    start = s.index('if ($Json) {')
    end = s.index('} else {', start)
    json_branch = s[start:end]
    must(json_branch, 'if ($summary.failures -gt 0) {',
         '-Json проверяет число провалов')
    must(json_branch, 'exit 1', '-Json завершается ненулевым кодом при fail')
    # Ветка без -Json тоже обязана падать: раньше это было единственное место.
    plain = s[end:]
    must(plain, 'exit 1', 'обычный вывод по-прежнему падает при fail')


def test_backup_keeps_previous_archive():
    s = read('backup.ps1')
    must(s, '$tmpZip = $zipPath + \'.tmp\'', 'архив собирается во временный файл')
    compress = s.index('-DestinationPath $tmpZip')
    open_check = s.index('OpenRead($tmpZip)')
    copy = s.index('[System.IO.File]::Copy($tmpZip, $zipPath, $true)')
    assert compress < open_check < copy, 'порядок «сжать → проверить → подменить» нарушен'
    before_compress = s[:compress]
    assert 'Remove-Item -LiteralPath $zipPath' not in before_compress, \
        'рабочий архив дня удаляется до успешной компрессии'
    assert 'Remove-Item -LiteralPath $zipPath -Force }' not in s, \
        'архив дня по-прежнему удаляется перед проверкой'


def test_gen_proxy_rules_reads_allow_cidr():
    out = gen_rules_output({
        'tv': {'ip': '10.0.5.60', 'port': 8001},
        'http': {'apiPort': 8000, 'hlsPort': 8001, 'filesPort': 8002},
        'dns': {'listen': '0.0.0.0:53', 'allowCidr': ['10.0.5.0/24']},
    })
    assert 'ip:10.0.5.0/24' in out, 'подсеть из dns.allowCidr не попала в правила'
    assert 'ip:192.168.1.0/24' not in out, 'правила всё ещё строятся по дефолтной подсети'


def test_gen_proxy_rules_legacy_key():
    mod = load_gen_proxy_rules()
    saved_stderr, sys.stderr = sys.stderr, io.StringIO()
    try:
        cidrs = mod.dns_allow_cidrs({'dns': {'allowCIDR': ['10.0.9.0/24']}})
    finally:
        sys.stderr = saved_stderr
    assert cidrs == ['10.0.9.0/24'], 'старый ключ allowCIDR больше не читается: %r' % (cidrs,)
    cidrs = mod.dns_allow_cidrs({})
    assert cidrs == ['192.168.1.0/24'], 'без конфига остаётся дефолт: %r' % (cidrs,)
    assert mod.get({'dns': {'allowCidr': []}}, 'dns.allowCidr', None) == [], \
        'пустой список не должен подменяться дефолтом'


def main():
    print('Скрипты эксплуатации:')
    check('deploy.ps1 выбирает устройство по TV_IP', test_deploy_selects_tv_by_ip)
    check('net-check.ps1 -Json возвращает ненулевой код при fail', test_net_check_json_exit_code)
    check('backup.ps1 не удаляет прошлый архив до успеха', test_backup_keeps_previous_archive)
    check('gen-proxy-rules.py читает dns.allowCidr', test_gen_proxy_rules_reads_allow_cidr)
    check('gen-proxy-rules.py понимает старый ключ allowCIDR', test_gen_proxy_rules_legacy_key)
    if failures:
        print('ПРОВАЛ: замечаний %d' % len(failures))
        return 1
    print('Скрипты эксплуатации: все проверки пройдены (%d)' % checks)
    return 0


if __name__ == '__main__':
    sys.exit(main())
