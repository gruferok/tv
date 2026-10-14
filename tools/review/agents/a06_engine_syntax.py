"""A06 · Инженерная корректность эскизов: sing-box, PowerShell, ffmpeg.

Мандат: в документах не должно быть несуществующих/устаревших ключей конфигураций,
команд, которые не сделают то, что заявлено, и флагов с неверной семантикой.
Опирается на «замороженный» набор фактов о схемах (в т.ч. сверенный с исходниками
sing-box), внешняя перепроверка — у A12.
"""
import os
import re
import sys

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
from lib import code_blocks, emit, finding, is_historical, main  # noqa: E402

AGENT = "A06-engine-syntax"

# sing-box: актуальные ключи TUN-inbound (option/tun.go)
TUN_FIELDS = {
    "interface_name", "address", "mtu", "auto_route", "strict_route", "route_address",
    "route_exclude_address", "route_address_set", "route_exclude_address_set", "dns_mode",
    "dns_address", "auto_redirect", "include_interface", "exclude_interface", "include_package",
    "exclude_package", "include_uid", "exclude_uid", "loopback_address", "udp_timeout",
    "multi_queue", "platform", "netns", "iproute2_table_index",
}
TUN_REMOVED = {"inet4_address", "inet6_address", "inet4_route_address", "inet6_route_address",
               "inet4_route_exclude_address", "inet6_route_exclude_address", "sniff",
               "sniff_override_destination", "domain_strategy", "endpoint_independent_nat",
               "udp_timeout_v2", "gso", "stack"}
ROUTE_RULE_FIELDS = {
    "type", "inbound", "ip_version", "network", "auth_user", "protocol", "client", "domain",
    "domain_suffix", "domain_keyword", "domain_regex", "source_ip_cidr", "source_ip_is_private",
    "ip_cidr", "ip_is_private", "source_port", "source_port_range", "port", "port_range",
    "process_name", "package_name", "user", "rule_set", "invert", "outbound", "action",
    "clash_mode", "network_type", "wifi_ssid", "preferred_by", "rule_set_ip_cidr_match_source",
}
VALID_OUTBOUND_TYPES = {
    "direct", "block", "socks", "http", "shadowsocks", "vmess", "vless", "trojan", "hysteria",
    "hysteria2", "tuic", "wireguard", "ssh", "tor", "anytls", "dns", "selector", "urltest",
}
WINDOWS_TV_RULE_KEYS = ("strict_route", "route_exclude_address")


def _json_objects(text):
    """Грубо извлекает объекты из json-блоков (в т.ч. с комментариями)."""
    for block in code_blocks(text, "jsonc") + code_blocks(text, "json") + code_blocks(text, "json5"):
        yield block


def run(docs, root):
    out = []
    active = {p: t for p, t in docs.items() if not is_historical(p)}

    # 1. Ключи TUN-инбаунда
    for path, text in active.items():
        for no, line in enumerate(text.split("\n"), 1):
            if re.search(r'"type"\s*:\s*"tun"', line):
                window = "\n".join(text.split("\n")[no - 1: no + 25])
                for key in TUN_REMOVED:
                    if re.search(rf'"{key}"\s*:', window):
                        sev = "major" if key in ("inet4_address", "inet6_address", "sniff") else "minor"
                        extra = {
                            "inet4_address": "С версии 1.10 ключ заменён на `address` (список CIDR).",
                            "sniff": "Снифинг вынесен в route-правило с `action: sniff`; в TUN-инбаунде поля нет.",
                            "stack": "`stack` объявлен устаревшим и удаляется в 1.17 — не задавать.",
                        }.get(key, "Поле удалено из текущей схемы sing-box.")
                        out.append(finding(sev, path, no, f"Устаревший ключ sing-box: {key}",
                                           f"В TUN-инбаунде используется `{key}`. {extra}",
                                           "Обновить эскиз до актуальной схемы и зафиксировать версию ядра."))
                for m in re.finditer(r'"([a-z0-9_]+)"\s*:', window):
                    key = m.group(1)
                    if key in ("type", "tag") or key in TUN_FIELDS or key in TUN_REMOVED:
                        continue
                    if key in ("format", "url", "path", "update_interval", "download_detour", "inline",
                               "default", "interval", "tolerance", "idle_timeout", "outbounds",
                               "interrupt_exist_connections", "disable_cache", "cache_capacity"):
                        continue
                    if key in ("inbounds", "outbounds", "route", "log", "dns", "experimental", "rules",
                               "final", "auto_detect_interface", "rule_set", "action", "outbound",
                               "listen", "listen_port", "domain_suffix", "ip_cidr", "protocol",
                               "clash_api", "external_controller", "cache_file", "independent_cache",
                               "output", "level", "name", "value", "id", "enabled", "group", "match",
                               "note", "mode", "version", "defaults", "unknown", "lan", "groups"):
                        continue
                    out.append(finding("info", path, 0, f"Поле '{key}' требует сверки со схемой sing-box",
                                       f"Найдено внутри описания TUN/маршрутизации: {key}.",
                                       "Свериться с документацией/схемой ядра (у нас это делает агент A12).",
                                       confidence="low"))

    # 2. Outbound-типы и выдуманные поля — только внутри конфигов ядра
    for path, text in active.items():
        spans = []
        for block in _json_objects(text):
            if re.search(r'"(inbounds|outbounds|route)"\s*:', block):
                start = text.find(block)
                spans.append((start, start + len(block)))
        for no, line in enumerate(text.split("\n"), 1):
            offset = sum(len(l) + 1 for l in text.split("\n")[: no - 1])
            if not any(a <= offset <= b for a, b in spans):
                continue
            m = re.search(r'"type"\s*:\s*"([a-z0-9\-]+)"', line)
            if not m:
                continue
            kind = m.group(1)
            if kind in ("tun", "direct-in") or kind in TUN_FIELDS:
                continue
            if kind in ("local", "remote", "binary"):
                continue  # тип набора правил (route.rule_set), не inbound/outbound
            if kind == "vpn-out" or (kind not in VALID_OUTBOUND_TYPES and kind not in ("mixed", "socks", "http")):
                out.append(finding("major", path, no, f"Недопустимый тип в конфиге ядра: {kind}",
                                   f"«{kind}» не является типом sing-box (inbound/outbound).",
                                   "Использовать реальные типы: протоколы VPN (vless/vmess/trojan/ss/…), "
                                   "`selector`/`urltest` для групп, `direct`/`block` для решений."))
        if re.search(r'"profiles"\s*:', text):
            out.append(finding("major", path, 0, "Несуществующее поле 'profiles' в конфиге ядра",
                               "В sing-box у outbound нет поля `profiles` — так выглядит выдуманная схема.",
                               "Описывать VPN-профили как отдельные outbound-объекты (или selector), "
                               "формируемые генератором из файлов профилей."))

    # 3. DNS в ядре vs наш сервис: конфликт описаний
    for path, text in active.items():
        if re.search(r'"type"\s*:\s*"direct"', text) and re.search(r'"listen_port"\s*:\s*53', text):
            out.append(finding("major", path, 0, "Порт 53 отдан ``direct``-инбаунду ядра",
                               "DNS для ТВ обслуживает наш сервис (dnssrv) либо ядро через `dns_mode`; "
                               "`direct`-инбаунд на 53 — это прозрачный прокси, а не DNS-сервер.",
                               "Либо (а) DNS-сервис orc слушает 53, а ядро не трогает DNS, либо "
                               "(б) ядро служит DNS (`dns_mode: hijack` + `dns_address`) — выбрать одно."))

    # 4. Windows-специфика
    for path, text in active.items():
        for no, line in enumerate(text.split("\n"), 1):
            if ("auto_redirect" in line and "true" in line
                    and re.search(r"Windows|Win", text[max(0, text.find(line) - 200): text.find(line) + 200])):
                out.append(finding("major", path, no, "auto_redirect на Windows",
                                   "`auto_redirect` поддерживается только на Linux.",
                                   "Для Windows использовать `auto_route` (+`strict_route`), без auto_redirect."))
        if (path in ("docs/05-architecture-final.md", "docs/09-network-policy-spec.md")
                and "strict_route" in text and "port 53" not in text and "DNS" in text):
            out.append(finding("info", path, 0, "Не учтён нюанс strict_route на Windows",
                               "На Windows `strict_route` блокирует DNS-трафик, идущий мимо TUN — "
                               "это влияет на схему «DNS ТВ = ПК».",
                               "Добавить примечание: либо DNS обслуживает наш сервис вне ядра, либо считать, "
                               "что запросы вне TUN блокируются осознанно."))

    # 5. PowerShell: portproxy не умеет UDP
    for path, text in active.items():
        for no, line in enumerate(text.split("\n"), 1):
            if "portproxy" in line:
                window = "\n".join(text.split("\n")[max(0, no - 10): no + 8])
                if re.search(r"listenport=53", window) and not re.search(r"только\s+TCP|TCP[^\n]{0,20}только|не умеет UDP|UDP[^\n]{0,30}не пойд", window, re.I):
                    out.append(finding("major", path, no, "portproxy для DNS (UDP)",
                                       "`netsh interface portproxy` проксирует только TCP; DNS-запросы по UDP "
                                       "через него не пойдут.",
                                       "Либо слушать 53 напрямую в orc, либо явно написать, что portproxy — "
                                       "только TCP-фолбэк для DoT/DoH/TCP-DNS."))

    # 6. ffmpeg: флаги с неверной семантикой
    for path, text in active.items():
        for no, line in enumerate(text.split("\n"), 1):
            if re.match(r"\s*ffmpeg\b", line) and "-force_key_frames" in line and "-c copy" in line:
                out.append(finding("major", path, no, "-force_key_frames вместе с -c copy",
                                   "При копировании потока флаги принудительных keyframe игнорируются "
                                   "(перекодирования нет).",
                                   "Либо задавать keyframe-границы только для транскода, либо резать "
                                   "копированием по существующим keyframe (ffprobe-скан)."))
            context = "\n".join(text.split("\n")[max(0, no - 6): no + 1])
            if ("-hls_segment_type fmp4" in line and re.search(r"Tizen|AVPlay", text)
                    and "эксперимент" not in context):
                out.append(finding("info", path, no, "fMP4-сегменты как вариант для Tizen 3.0",
                                   "Для 2017 TV надёжнее TS-сегменты; fMP4 остаётся экспериментом (T-5).",
                                   "Явно помечать fMP4 как «экспериментально, решается тестом T-5»."))

    # 7. Утверждения о портах/адресах сервисов, требующие проверки внешним агентом
    seen = set()
    for path, text in active.items():
        for no, line in enumerate(text.split("\n"), 1):
            if re.search(r"/gst/[^\s`]*probe", line) and path not in seen:
                seen.add(path)
                out.append(finding("major", path, no, "У TorrServer указан эндпоинт `/gst/…/probe`",
                                   "Существование этого пути не подтверждено: в исходниках известен "
                                   "`/ffp/<hash>/<id>` (ffprobe) и `/ffp/status`.",
                                   "Проверить по исходникам TorrServer (агент A12) и заменить при необходимости."))
    return out


main(AGENT, run)
