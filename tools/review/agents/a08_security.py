"""A08 · Безопасность, приватность, отказоустойчивость политики.

Мандат: система не должна открывать наружу лишнего, терять правила при сбое
или хранить секреты там, где их видно.
"""
import os
import re
import sys

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
from lib import emit, finding, is_historical, main  # noqa: E402

AGENT = "A08-security"


def run(docs, root):
    out = []
    active = {p: t for p, t in docs.items() if not is_historical(p)}
    join = "\n".join(active.values())

    # 1. Секреты в логах и в отчётах
    if "debug/bundle" in join or "отчёт" in join:
        if not re.search(r"(без токен|токен[^\n]{0,30}(маскир|не попад)|маскир)", join, re.I):
            out.append(finding("major", "docs/08-api-spec.md", 0, "Диагностический бандл без правила маскирования",
                               "Собирается zip с конфигами и логами, но нигде не сказано, что токены/ключи "
                               "из него исключаются.",
                               "Явно зафиксировать: токены, ключ TMDB, пароли VPN и TorrServer вырезаются/маскируются."))

    # 2. TLS: в LAN нет шифрования — это должно быть осознанным и записанным
    if not re.search(r"(TLS|HTTPS|шифр)", join):
        out.append(finding("info", "docs/", 0, "Не зафиксировано отсутствие TLS в LAN",
                           "Весь обмен ТВ↔ПК идёт по HTTP; это допустимо в доверенной сети, но должно быть "
                           "записано как осознанное решение (риск перехвата токена в LAN).",
                           "Добавить пункт в модель угроз (docs/05 §7 или docs/09 §10)."))

    # 3. Границы доверия и адреса прослушивания
    if not re.search(r"allowLanOnly|allowCidr|RemoteAddress", join):
        out.append(finding("major", "docs/", 0, "Не описано ограничение доступа по источнику",
                           "Сервисы слушают 0.0.0.0, но нет явного правила «только LAN».",
                           "Зафиксировать allow-листы (orc API, DNS, TorrServer — loopback)."))
    if re.search(r'bind"\s*:\s*"0\.0\.0\.0"', join) and not re.search(r"allowLanOnly", join):
        out.append(finding("minor", "docs/06-server-spec.md", 0,
                           "bind 0.0.0.0 без явной привязки к LAN-политике",
                           "Конфиг слушает все адреса; защита только токеном.",
                           "Добавить allowLanOnly и/или привязку к LAN-интерфейсу."))

    # 4. Открытые к обсуждению пункты, которые уже «решены» в спецификации
    plan = docs.get("docs/03-implementation-plan.md", "")
    unresolved = re.findall(r"(\d+)\.\s*☐[^\n]*?(?:—\s*\*\*решить\*\*|\*\*решить\*\*)", plan)
    srv = docs.get("docs/06-server-spec.md", "")
    if unresolved and re.search(r'"disableUpload"\s*:\s*true', srv):
        out.append(finding("minor", "docs/03-implementation-plan.md", 0,
                           "Пункт «решить» о раздаче уже решён в спецификации сервера",
                           "В чеклисте ревью политика раздачи помечена как нерешённая, а конфиг сервера уже "
                           "задаёт `disableUpload: true`. Это противоречие для читателя.",
                           "Убрать «решить» и записать принятое значение (или наоборот)."))

    # 5. Утечки: IPv6, ядро, DNS
    need = {
        "IPv6": r"IPv6",
        "kill-switch/fail-closed": r"(kill[- ]switch|fail-closed|снятие Forwarding|Forwarding Disabled)",
        "DNS-утечка (запросы мимо политики)": r"(DNS[- ]?утечк|утечка DNS|DoH)",
    }
    for what, pat in need.items():
        if not re.search(pat, join):
            out.append(finding("major", "docs/09-network-policy-spec.md", 0, f"Не закрыт сценарий: {what}",
                               f"В документации нет описания «{what}».",
                               "Добавить механику и тест проверки."))

    # 6. Path traversal и разрешённые корни
    if re.search(r"Range-сервер|files/", join) and not re.search(r"(path traversal|разрешённые корни|roots)", join):
        out.append(finding("major", "docs/06-server-spec.md", 0, "Не описана защита файлового сервера",
                           "Раздача локальных файлов не сопровождается правилами ограничения корней/обхода путей.",
                           "Добавить: только корни из конфига, нормализация пути, отказ на выход за пределы."))

    # 7. Пароли сервисов
    for svc in ("torrserver",):
        if re.search(svc, join, re.I) and not re.search(rf"{svc}[^\n]{{0,80}}(login|логин|пароль|auth|Basic)", join, re.I):
            out.append(finding("minor", "docs/", 0, f"Не описана авторизация {svc}",
                               f"Сервис {svc} упомянут без правил доступа (логин/пароль/loopback).",
                               "Зафиксировать: только loopback и/или Basic-auth с сохранением в конфиге."))

    # 8. Права администратора
    if re.search(r"администратор|админ", join, re.I) and not re.search(r"(от SYSTEM|служба[^\n]{0,40}прав|риск)", join, re.I):
        out.append(finding("info", "docs/", 0, "Не описан риск службы с повышенными правами",
                           "orc/ядро требуют TUN и порт 53 — то есть запуск с правами администратора.",
                           "Добавить в модель угроз: служба от SYSTEM, минимум привилегий, аудит конфигов."))

    # 9. Торренты: юридический риск и отдача
    if re.search(r"торрент|P2P", join, re.I) and not re.search(r"(юридич|правов|раздач[а-я]* (вкл|выкл)|disableUpload|не раздавать)", join, re.I):
        out.append(finding("minor", "docs/", 0, "Не отражён юридический аспект P2P",
                           "Есть торрент-стриминг, но нет упоминания юридических рисков и политики отдачи.",
                           "Добавить пункт в риски и настройку «раздача вкл/выкл»."))

    # 10. Опасные «удобные» решения
    if re.search(r"сбросить настройки", join, re.I) and not re.search(r"с подтверждением", join, re.I):
        out.append(finding("info", "docs/07-client-spec.md", 0, "Сброс настроек на ТВ без подтверждения",
                           "Предусмотрен сброс настроек клиента; потеря токена/адреса = недоступный сервер.",
                           "Явно указать, что сброс требует подтверждения, а адрес/токен показываются для восстановления."))
    return out


main(AGENT, run)
