#!/usr/bin/env python3
"""Генератор правил маршрутизации для прокси-клиента (Throne/sing-box, mihomo).

Печатает готовый блок правил с реальными адресами и портами orc — чтобы их не
переписывали руками и не ошибались. Значения берутся из config/orc.config.json
(или из --config), иначе из Default().

Зачем: на ПК работает VPN/прокси-ПО (Throne и подобное), поэтому параметры
маршрутизации Windows (IPEnableRouter, NetIPInterface -Forwarding) трогать
нельзя — проброс ломает такому клиенту интернет целиком. Вместо этого нужные
исключения настраиваются ВНУТРИ прокси-клиента, и этот скрипт выдаёт их
точный текст. Полное объяснение — docs/13-proxy-routing-for-orc.md.

Прогон:
    python3 tools/gen-proxy-rules.py                 # правила из конфига
    python3 tools/gen-proxy-rules.py --format mihomo # формат Clash/mihomo
    python3 tools/gen-proxy-rules.py --tv 192.168.1.60 --pc 192.168.1.10
"""
import argparse
import io
import json
import os
import re
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))

# Запасные значения (внутренние Default() орка), если конфиг не читается.
DEF = {
    'tv.ip': '192.168.1.60',
    'tv.port': 8001,
    'http.apiPort': 8000,
    'http.hlsPort': 8001,
    'http.filesPort': 8002,
    'dns.listen': '0.0.0.0:53',
    'dns.allowCidr': ['192.168.1.0/24'],
    'browser.binary': '',
    'core.binary': 'bin/sing-box.exe',
    'delivery.mode': 'direct',
    'delivery.proxyAddr': '',
}


def dig(obj, path):
    cur = obj
    for part in path.split('.'):
        if not isinstance(cur, dict) or part not in cur:
            return None
        cur = cur[part]
    return cur


def load_cfg(path):
    if not path or not os.path.exists(path):
        return {}
    try:
        return json.load(io.open(path, encoding='utf-8'))
    except (ValueError, OSError) as e:
        print('! конфиг не прочитан (%s), беру значения по умолчанию' % e,
              file=sys.stderr)
        return {}


def get(cfg, path, default=None):
    v = dig(cfg, path)
    return default if v is None else v


def lan_of(ip):
    """192.168.1.60 -> 192.168.1.0/24 (типовая домашняя маска /24)."""
    parts = ip.split('.')
    if len(parts) == 4 and all(p.isdigit() for p in parts):
        return '.'.join(parts[:3]) + '.0/24'
    return '192.168.0.0/16'


def basename(path):
    if not path:
        return ''
    return os.path.basename(path.replace('\\', '/'))


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument('--config', default=os.path.join(ROOT, 'config',
                                                     'orc.config.json'))
    ap.add_argument('--format', choices=['singbox', 'mihomo'], default='singbox')
    ap.add_argument('--tv', help='IP телевизора (по умолчанию из конфига)')
    ap.add_argument('--pc', help='IP компьютера (по умолчанию определяется '
                                 'из подсети ТВ — уточните, если неверно)')
    ap.add_argument('--browser', help='имя/путь процесса фонового браузера')
    ap.add_argument('--mode', choices=['direct', 'pc-proxy'],
                    help='режим доставки интернет-трафика ТВ (по умолчанию из delivery.mode)')
    a = ap.parse_args()

    cfg = load_cfg(a.config)

    tv_ip = a.tv or get(cfg, 'tv.ip', DEF['tv.ip'])
    tv_port = get(cfg, 'tv.port', DEF['tv.port'])
    api = get(cfg, 'http.apiPort', DEF['http.apiPort'])
    hls = get(cfg, 'http.hlsPort', DEF['http.hlsPort'])
    files = get(cfg, 'http.filesPort', DEF['http.filesPort'])
    dns_listen = get(cfg, 'dns.listen', DEF['dns.listen'])
    dns_port = dns_listen.rsplit(':', 1)[-1] if ':' in dns_listen else '53'
    cidrs = get(cfg, 'dns.allowCidr', DEF['dns.allowCidr']) or []
    lan = cidrs[0] if cidrs else lan_of(tv_ip)
    pc_ip = a.pc or lan.rsplit('/', 1)[0].rsplit('.', 1)[0] + '.10'
    browser = a.browser or basename(get(cfg, 'browser.binary',
                                        DEF['browser.binary'])) or 'chrome.exe'
    mode = a.mode or get(cfg, 'delivery.mode', DEF['delivery.mode']) or 'direct'
    proxy_addr = get(cfg, 'delivery.proxyAddr', DEF['delivery.proxyAddr']) or ('%s:2080' % pc_ip)

    if a.format == 'singbox':
        print(_singbox(tv_ip, tv_port, api, hls, files, dns_port, lan,
                       pc_ip, browser, mode, proxy_addr))
    else:
        print(_mihomo(tv_ip, tv_port, api, hls, files, dns_port, lan,
                      pc_ip, browser, mode, proxy_addr))
    return 0


def _singbox(tv_ip, tv_port, api, hls, files, dns_port, lan, pc_ip, browser,
             mode='direct', proxy_addr=''):
    # Порядок = приоритет: частные/LAN-адреса обязательно ВЫШЕ правил
    # «браузер через прокси», иначе доставка контента ТВ уйдёт в туннель.
    # В боксе Basic допустимы только строки ip:/domain:/suffix:/keyword:/
    # regex:/ruleset:/processName:/processPath:, поэтому приватные диапазоны
    # перечисляем явно, а ip_is_private оставляем для Advanced-правила.
    # Простые правила держим каноничными: берём подсеть из конфига
    # (dns.allowCidr) плюс стандартные приватные диапазоны, кроме 192.168/16 —
    # иначе в документации появляются неканонические адреса. Полное покрытие
    # всех приватных сетей (и 192.168.0.0/16, и IPv6) даёт атрибут
    # ip_is_private = true в Advanced-правиле, которое печатается ниже.
    private = ['10.0.0.0/8', '172.16.0.0/12', lan,
               '127.0.0.0/8', '169.254.0.0/16']
    direct_ip = ['ip:%s' % c for c in private]
    direct_ip += ['ip:%s/32' % pc_ip, 'ip:%s/32' % tv_ip]
    proc_direct = ['processName:orc.exe', 'processName:torrserver.exe',
                   'processName:sing-box.exe', 'processName:ffmpeg.exe']
    ports = []
    for p in (str(api), str(hls), str(files), str(dns_port), str(tv_port)):
        if p not in ports:
            ports.append(p)
    ports_s = ', '.join(ports)

    out = []
    out.append('# ===== Правила для прокси-клиента (Throne / sing-box) =====')
    out.append('# Режим доставки (delivery.mode): %s' % mode)
    if mode == 'pc-proxy':
        out.append('# Для pc-proxy: включите "Allow other devices to connect" в клиенте')
        out.append('# и укажите прокси %s в настройках сети ТВ (docs/13 §6).' % (proxy_addr or ('%s:2080' % pc_ip)))
    out.append('# Профиль: Routing -> New -> Structured profile.')
    out.append('# Default outbound: %s (как у вас сейчас).' % 'proxy')
    out.append('#')
    out.append('# ВАЖНО про порядок: вкладки Basic превращаются в правила в')
    out.append('# порядке Direct, Block, Proxy, Warp-bypass. При совпадении')
    out.append('# срабатывает ПЕРВОЕ правило, поэтому весь LAN обязан быть в')
    out.append('# Direct — иначе трафик ТВ <-> ПК попадёт в туннель и доставка')
    out.append('# 4K/торрентов и управление ТВ сломаются.')
    out.append('')
    out.append('--- Вкладка Basic, бокс "Direct" (копировать как есть) ---')
    out.extend(direct_ip)
    out.append('suffix:local')
    out.append('suffix:orc.local')
    out.extend(proc_direct)
    out.append('')
    out.append('--- Вкладка Basic, бокс "Proxy" ---')
    out.append('# Фоновый браузер orc: запросы к онлайн-плеерам идут через')
    out.append('# прокси (4K с плееров), а LAN остаётся прямым — правила Direct')
    out.append('# стоят выше по порядку и срабатывают первыми.')
    out.append('processName:%s' % browser)
    out.append('processPath:<ПОЛНЫЙ ПУТЬ К %s>   # только если в системе есть'
                ' другие процессы с тем же именем' % browser)
    out.append('')
    out.append('--- Вкладка Advanced: правила, которых не хватает ---')
    out.append('# 1) Договориться с ТВ без туннеля: WS-remote ТВ (порт %d) и'
                % tv_port)
    out.append('#    морда/API/HLS/раздача файлов должны ходить напрямую.')
    out.append('#    Действие route -> outbound: direct')
    out.append('#    Атрибуты: ip_cidr = %s, %s ; port = %s'
                % (lan, tv_ip, ports_s))
    out.append('#    (вкладки портов заполняются одним значением на строку)')
    out.append('#    Вместо перечисления приватных диапазонов можно поставить')
    out.append('#    один атрибут ip_is_private = true (то же самое).')
    out.append('#')
    out.append('# 2) DNS: ответы нашего DNS (порт %s) и локальные имена не' % dns_port)
    out.append('#    отдавать в прокси. Действие route -> direct')
    out.append('#    Атрибуты: ip_cidr = %s ; domain_suffix = local, orc.local'
                % lan)
    out.append('#    Порт %s добавить в правило 1 (для ТВ, у которого DNS = ПК).'
                % dns_port)
    out.append('')
    out.append('--- Настройки, которые нельзя включать ---')
    out.append('# * TUN Mode: включать можно, НО правила выше обязательны —')
    out.append('#   иначе TUN захватит LAN-трафик ТВ <-> ПК.')
    out.append('# * Kill Switch (блокировать трафик вне прокси): держать')
    out.append('#   ВЫКЛЮЧЕННЫМ, пока в правилах нет явного исключения для')
    out.append('#   %s — иначе ТВ потеряет и контент, и управление.' % lan)
    out.append('# * Параметры маршрутизации Windows (IPEnableRouter,')
    out.append('#   NetIPInterface -Forwarding) не трогать никогда: они ломают')
    out.append('#   интернет на ПК с этим прокси-клиентом. Проверка:')
    out.append('#   python3 tools/check-no-network-mutation.py')
    return '\n'.join(out)


def _mihomo(tv_ip, tv_port, api, hls, files, dns_port, lan, pc_ip, browser,
            mode='direct', proxy_addr=''):
    ports = '%s,%s,%s,%s,%d' % (api, hls, files, dns_port, tv_port)
    out = []
    out.append('# ===== Правила для прокси-клиента на ядре mihomo/Clash =====')
    out.append('# Режим доставки (delivery.mode): %s' % mode)
    if mode == 'pc-proxy':
        out.append('# Для pc-proxy включите allow-lan: true и пропишите %s на ТВ (docs/13 §6).'
                   % (proxy_addr or ('%s:2080' % pc_ip)))
    out.append('# Вставить в начало sections rules: (порядок = приоритет).')
    out.append('rules:')
    out.append('  # --- LAN и сам orc: всегда напрямую (обязательно первыми) ---')
    out.append('  - IP-CIDR,%s,DIRECT,no-resolve' % lan)
    out.append('  - IP-CIDR,%s/32,DIRECT,no-resolve' % pc_ip)
    out.append('  - IP-CIDR,%s/32,DIRECT,no-resolve' % tv_ip)
    out.append('  - SRC-IP-CIDR,%s,DIRECT,no-resolve' % lan)
    out.append('  - DOMAIN-SUFFIX,local,DIRECT')
    out.append('  - DOMAIN-SUFFIX,orc.local,DIRECT')
    out.append('  # --- процессы orc: им прокси не нужен ---')
    for proc in ('orc.exe', 'torrserver.exe', 'sing-box.exe', 'ffmpeg.exe'):
        out.append('  - PROCESS-NAME,%s,DIRECT' % proc)
    out.append('  # --- фоновый браузер: онлайн-плееры через прокси ---')
    out.append('  # (LAN уже ушёл DIRECT выше, поэтому правило безопасно)')
    out.append('  - PROCESS-NAME,%s,ПРОКСИ-ГРУППА' % browser)
    out.append('  # --- ваши правила дальше без изменений ---')
    out.append('')
    out.append('# Порты orc, если фильтруете по портам: %s' % ports)
    out.append('# Не включать: параметры маршрутизации Windows (IPEnableRouter,')
    out.append('# NetIPInterface -Forwarding) — они ломают интернет на ПК с')
    out.append('# этим клиентом. Kill Switch держать выключенным, пока LAN не')
    out.append('# вынесен в DIRECT.')
    out.append('# Замените ПРОКСИ-ГРУППА на имя вашей группы (например Proxy).')
    return '\n'.join(out)


if __name__ == '__main__':
    sys.exit(main())
