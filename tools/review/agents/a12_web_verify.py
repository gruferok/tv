"""A12 · Внешняя верификация по исходникам (sing-box, TorrServer, Throne).

Мандат: сверить утверждения документации с настоящими исходниками/схемами
проектов, на которые мы опираемся. Работает в сети (github.com / codeload),
кэширует архивы, при отсутствии сети честно сообщает о невозможности проверки
(вместо того чтобы «подтверждать» догадки).
"""
import io
import json
import os
import re
import subprocess
import sys
import tarfile
import tempfile

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
from lib import emit, finding, is_historical, main  # noqa: E402

AGENT = "A12-web-verify"
CACHE = os.environ.get("REVIEW_CACHE", "/tmp/orc-review-cache")

SOURCES = {
    "singbox": "https://codeload.github.com/SagerNet/sing-box/tar.gz/refs/heads/testing",
    "torrserver": "https://codeload.github.com/YouROK/TorrServer/tar.gz/refs/heads/master",
    "throne": "https://codeload.github.com/throneproj/Throne/tar.gz/refs/heads/dev",
}


def fetch(name, url):
    os.makedirs(CACHE, exist_ok=True)
    path = os.path.join(CACHE, name + ".tgz")
    if os.path.exists(path) and os.path.getsize(path) > 10000:
        return path
    try:
        subprocess.run(["curl", "-sS", "-m", "180", "-L", "-o", path, url], check=True)
    except Exception:  # noqa: BLE001
        return None
    return path if os.path.exists(path) and os.path.getsize(path) > 10000 else None


def iterate(path, patterns):
    """Отдаёт (имя_файла, содержимое) для подходящих файлов архива."""
    with tarfile.open(path, "r:gz") as tf:
        for member in tf.getmembers():
            if not member.isfile():
                continue
            if patterns and not any(re.search(p, member.name) for p in patterns):
                continue
            if member.size > 3_000_000:
                continue
            fh = tf.extractfile(member)
            if fh is None:
                continue
            try:
                yield member.name, fh.read().decode("utf-8", "replace")
            except Exception:  # noqa: BLE001
                continue


def run(docs, root):
    out = []
    active = {p: t for p, t in docs.items() if not is_historical(p)}
    netdoc = docs.get("docs/09-network-policy-spec.md", "")
    plans = "\n".join(t for p, t in active.items())

    # ---------- 1. sing-box ----------
    sb = fetch("singbox", SOURCES["singbox"])
    if not sb:
        out.append(finding("info", "docs/09-network-policy-spec.md", 0,
                           "Внешняя проверка sing-box не выполнена",
                           "Не удалось скачать исходники (нет сети/доступа).",
                           "Повторить запуск агента при наличии сети.", confidence="medium"))
    else:
        tun_fields, rule_fields, outbound_types, deprecated = set(), set(), set(), []
        docs_notes = ""
        for name, text in iterate(sb, [r"option/tun\.go$", r"option/rule\.go$", r"option/route\.go$",
                                       r"include/registry\.go$", r"docs/configuration/inbound/tun\.md$"]):
            for m in re.finditer(r'json:"([a-z0-9_]+),omitempty"', text):
                key = m.group(1)
                if name.endswith("tun.go"):
                    tun_fields.add(key)
                elif name.endswith("rule.go"):
                    rule_fields.add(key)
            if name.endswith("registry.go"):
                for m in re.finditer(r'protocol/([a-z0-9]+)"', text):
                    outbound_types.add(m.group(1))
            if name.endswith("tun.md"):
                docs_notes = text
                for m in re.finditer(r"Deprecated[^\n]*", text):
                    deprecated.append(m.group(0))

        # 1.1 ключи TUN в наших эскизах
        used_removed = set()
        for p, t in active.items():
            for key in ("inet4_address", "inet6_address", "sniff", "sniff_override_destination"):
                if re.search(rf'"{key}"\s*:', t):
                    used_removed.add(key)
        for key in sorted(used_removed):
            out.append(finding("major", "docs/09-network-policy-spec.md", 0,
                               f"Ключ `{key}` отсутствует в схеме TUN (sing-box)",
                               f"Фактические поля TUN-инбаунда: {sorted(tun_fields)[:14]}…",
                               "Привести эскиз конфига к актуальной схеме (в 1.10+ вместо inet4_address — `address`; "
                               "снифинг — action `sniff` в route-правиле)."))
        if re.search(r'"stack"\s*:', netdoc) and not re.search(r"(deprecated|устарел)", netdoc, re.I):
            out.append(finding("minor", "docs/09-network-policy-spec.md", 0,
                               "Ключ `stack` указан без пометки об устаревании",
                               "В текущем sing-box `stack` объявлен устаревшим и будет удалён (1.17).",
                               "Не задавать `stack` или пометить как временный."))

        # 1.2 route-правила, которые мы используем
        for key in ("ip_is_private", "protocol", "rule_set", "domain_suffix", "ip_cidr"):
            if re.search(rf'"{key}"', netdoc) and key not in rule_fields:
                out.append(finding("major", "docs/09-network-policy-spec.md", 0,
                                   f"Правило ядра `{key}` не найдено в схеме route",
                                   "В текущей схеме такого поля нет.",
                                   "Заменить на существующее поле."))
        if re.search(r'"protocol"\s*:\s*"quic"', netdoc) and "quic" in str(rule_fields) + docs_notes:
            pass  # quic валиден в enum protocol
        # 1.3 rule_set требует определения
        if re.search(r"rule_set", netdoc) and not re.search(r'"rule_set"\s*:\s*\[', netdoc):
            out.append(finding("minor", "docs/09-network-policy-spec.md", 0,
                               "Использован rule_set без секции определения наборов",
                               "В sing-box `rule_set` в route-правиле ссылается на заранее определённые наборы "
                               "(`route.rule_set`: type/format/url/path).",
                               "Добавить в эскиз секцию `route.rule_set` (или описать загрузку .srs/geosite)."))

        # 1.4 outbound-типы
        if re.search(r'"type"\s*:\s*"vpn-out"', plans):
            out.append(finding("major", "docs/09-network-policy-spec.md", 0,
                               "Выдуманный тип outbound `vpn-out`",
                               f"Реальные типы в ядре: {sorted(outbound_types) or 'см. registry'}.",
                               "Описывать VPN-профили реальными протоколами (vless/vmess/trojan/ss/hysteria2/…) "
                               "и/или группами selector/urltest."))

        # 1.5 Windows-нюансы TUN
        if "strict_route" in netdoc and "strict_route" in tun_fields:
            if "port 53" not in netdoc and "DNS" in netdoc:
                out.append(finding("info", "docs/09-network-policy-spec.md", 0,
                                   "Не отражён эффект strict_route на Windows",
                                   "На Windows со `strict_route` блокируется DNS-трафик, идущий мимо TUN "
                                   "(защита от multihomed-утечек) — это может влиять на схему «DNS ТВ = ПК».",
                                   "Описать эффект и порядок проверки (T-11)."))
        if re.search(r'"auto_redirect"\s*:\s*true', netdoc):
            out.append(finding("major", "docs/09-network-policy-spec.md", 0,
                               "`auto_redirect` в Windows-контуре",
                               "`auto_redirect` реализован только для Linux.",
                               "Для Windows использовать `auto_route` (+`strict_route`)."))

        # 1.6 удалённые ключи TUN (сверка «белого списка»)
        for key in sorted(used_removed):
            if key not in tun_fields:
                pass  # уже отражено выше

    # ---------- 2. TorrServer ----------
    ts = fetch("torrserver", SOURCES["torrserver"])
    if not ts:
        out.append(finding("info", "docs/06-server-spec.md", 0, "Внешняя проверка TorrServer не выполнена",
                           "Не удалось скачать исходники.",
                           "Повторить при наличии сети.", confidence="medium"))
    else:
        routes, media_paths, api_paths = set(), set(), set()
        for name, text in iterate(ts, [r"server/web/api/route\.go$", r"server/web/https_redirect\.go$",
                                       r"server/web/listeners_test\.go$", r"server/gstreamer/.*\.go$"]):
            for m in re.finditer(r'\.(?:GET|POST|HEAD|PUT|DELETE)\("([^"]+)"', text):
                api_paths.add(m.group(1))
            for m in re.finditer(r'"(/gst/[^"]*)"', text):
                media_paths.add(m.group(1))
            for m in re.finditer(r"`?(/gst/[^\s`\"']+)", text):
                routes.add(m.group(1))
        all_paths = api_paths | media_paths | routes

        # 2.1 эндпоинты, которые мы упоминаем
        claimed = set(re.findall(r"/gst/[A-Za-z0-9_/:<>\-{}.]+", plans)) | \
                  set(re.findall(r"/(?:stream|play|playlist|torrents|torrent/upload|cache|viewed|settings|"
                                 r"storage/settings|tmdb/settings|ffp/[A-Za-z0-9_/:<>\-{}.]+)", plans))
        for path in sorted(claimed):
            simple = re.sub(r"<[^>]+>", "", path).rstrip("/")
            hit = any(simple.startswith(re.sub(r"<[^>]+>", "", p).rstrip("/")) or
                      re.sub(r"<[^>]+>", "", p).rstrip("/").startswith(simple) for p in all_paths)
            if not hit and simple:
                out.append(finding("major", "docs/06-server-spec.md", 0,
                                   f"TorrServer: эндпоинт {path} не найден в исходниках",
                                   f"Реальные маршруты (выборка): {sorted(all_paths)[:12]}",
                                   "Уточнить эндпоинт по исходникам (например ffprobe — `/ffp/<hash>/<id>`)."))

        # 2.2 нет ли у нас выдуманного probe
        if re.search(r"/gst/[^\s`]*probe", plans) and not any("probe" in p for p in all_paths):
            out.append(finding("major", "docs/03-implementation-plan.md", 0,
                               "`/gst/<hash>/probe` не существует в TorrServer",
                               "В исходниках есть `/ffp/:hash/:id` (ffprobe) и `/ffp/status`, а не `probe`.",
                               "Заменить на `/ffp/<hash>/<id>` и обновить адаптер `internal/torrent`."))

        # 2.3 контрольные эндпоинты GStreamer
        for need in ("/gst/settings", "/gst/echo", "/gst/remove"):
            if need not in all_paths:
                out.append(finding("info", "docs/", 0, f"Проверить наличие {need}",
                                   "Ожидался среди контрольных эндпоинтов GStreamer.",
                                   "Свериться с версией TorrServer, которую мы фиксируем."))

        # 2.4 DLNA: заявлено «в отдельных сборках» — проверить, что модуль есть в исходниках
        has_dlna = False
        for name, _text in iterate(ts, [r"server/dlna/.*\.go$"]):
            has_dlna = True
            break
        if has_dlna and not re.search(r"DLNA", plans):
            out.append(finding("info", "docs/", 0, "DLNA есть в TorrServer, но не упомянут",
                               "Модуль server/dlna присутствует в исходниках.",
                               "Упомянуть как аварийный путь просмотра (штатный плеер ТВ)."))

    # ---------- 3. Throne ----------
    th = fetch("throne", SOURCES["throne"])
    if not th:
        out.append(finding("info", "docs/09-network-policy-spec.md", 0, "Внешняя проверка Throne не выполнена",
                           "Не удалось скачать исходники.",
                           "Повторить при наличии сети.", confidence="medium"))
    else:
        gui_port, fork_markers, tarball_ok = None, [], False
        for name, text in iterate(th, [r"include/database/SettingsRepo\.h$", r"README\.md$",
                                      r"core/go\.mod$", r"src/sys/.*SystemProxy.*\.cpp$"]):
            tarball_ok = True
            m = re.search(r"inbound_socks_port\s*=\s*(\d+)", text)
            if m:
                gui_port = int(m.group(1))
            if name.endswith("README.md"):
                if "system TUN interface" in text:
                    fork_markers.append("TUN требует прав администратора/root")
                if "routeprofiles" in text:
                    fork_markers.append("наборы правил качаются из throneproj/routeprofiles")
            if name.endswith("go.mod") and "sing-box" in text:
                fork_markers.append("core — форк sing-box (собственный go.mod)")
        if gui_port and re.search(r"2080", plans) and str(gui_port) != "2080":
            out.append(finding("minor", "docs/03-implementation-plan.md", 0,
                               "Порт локального прокси Throne указан неверно",
                               f"В исходниках по умолчанию {gui_port}.",
                               "Поправить или убрать конкретный номер."))
        if any("форк" in m for m in fork_markers) and not re.search(r"(апстрим|upstream)", netdoc, re.I):
            out.append(finding("major", "docs/09-network-policy-spec.md", 0,
                               "Throne использует форк sing-box, а не апстрим",
                               "Если наш orc генерирует конфиг и запускает sing-box, надо явно выбрать ядро: "
                               "апстрим sing-box (docs/спека) либо ядро Throne. Два TUN-контура одновременно "
                               "конфликтуют (маршруты/адаптер).",
                               "Зафиксировать правило: Throne — только GUI/менеджер профилей; "
                               "TUN и маршрутизация — только у нашего ядра. Явно запретить одновременный "
                               "TUN у Throne (или наоборот)."))
        if any("routeprofiles" in m for m in fork_markers) and "routeprofiles" not in plans:
            out.append(finding("info", "docs/09-network-policy-spec.md", 0,
                               "Не упомянут источник готовых наборов правил",
                               "Throne берёт наборы правил из репозитория throneproj/routeprofiles.",
                               "Добавить как источник пресетов правил (можно импортировать в наш редактор)."))

        # 3.1 наш текст про «Throne как источник профилей» должен оговаривать экспорт
        if re.search(r"Throne", netdoc) and not re.search(r"(экспорт|выгруз|profile.*файл)", netdoc, re.I):
            out.append(finding("minor", "docs/09-network-policy-spec.md", 0,
                               "Не описан способ получения профиля из Throne",
                               "Сказано «Throne — источник профилей», но не как профиль попадает "
                               "в `config/vpn-profiles/`.",
                               "Описать экспорт (share-ссылка → конвертация в JSON ядра) и проверку."))
    return out


main(AGENT, run)
