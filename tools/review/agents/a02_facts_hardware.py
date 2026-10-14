"""A02 · Факты о железе ТВ и медиапрофиле.

Мандат: единообразие «железной правды» о Samsung UE49MU6100 / Tizen 3.0 и
арифметическая согласованность медиа-бюджетов. Никаких мнений об архитектуре.
"""
import os
import re
import sys

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
from lib import emit, finding, find, is_historical, main  # noqa: E402

AGENT = "A02-hardware-facts"


def run(docs, root):
    out = []
    active = {p: t for p, t in docs.items() if not is_historical(p)}

    def has(pattern, skip_historical=True):
        d = {p: t for p, t in docs.items() if not (skip_historical and is_historical(p))}
        return find(d, pattern)

    # 1. Версия Tizen: активные документы обязаны говорить 3.0
    for path, text in active.items():
        for m in re.finditer(r"Tizen\s*([0-9]+(?:\.[0-9]+)?)", text):
            ver = m.group(1)
            if ver not in ("3.0", "3"):
                line_no = text[:m.start()].count("\n") + 1
                ctx = text.split("\n")[line_no - 1]
                out.append(finding("minor", path, line_no,
                                   f"Упоминание Tizen {ver} в активном документе",
                                   ctx.strip()[:200],
                                   "Если это не историческая справка о других ТВ — привести к целевому Tizen 3.0."))

    # 2. Chromium M47 — обязателен там, где описаны ограничения клиента
    for path in ("docs/00-index.md", "docs/03-implementation-plan.md", "docs/07-client-spec.md", "README.md"):
        text = docs.get(path)
        if text and "M47" not in text:
            out.append(finding("major", path, 0, "Нет привязки к Chromium M47",
                               "Документ описывает ограничения ТВ, но не фиксирует движок M47.",
                               "Добавить факт «Chromium M47 (Tizen 3.0)» — от него зависят ES5/CSS-правила."))

    # 3. Скорость канала ТВ: не должно быть утверждений, что у ТВ 1 Гбит
    for path, text in active.items():
        for no, line in enumerate(text.split("\n"), 1):
            if re.search(r"ТВ|телевизор|TV", line) and re.search(r"1\s*Гбит|1000\s*Мбит|гигабит", line, re.I):
                out.append(finding("major", path, no, "ТВ и 1 Гбит в одной фразе",
                                   line.strip()[:220],
                                   "У ТВ порт 100 Мбит/с. Разделить: «LAN 1 Гбит (ПК↔роутер)» и «ТВ: 100 Мбит/с»."))

    # 4. Контейнеры для HEVC
    hevc_ok = find(active, r"HEVC[^\n]*(MKV|MP4|TS)", None)
    if not hevc_ok:
        out.append(finding("major", "docs/", 0, "Не зафиксировано ограничение контейнеров HEVC",
                           "Спецификация 2017 TV допускает HEVC только в MKV/MP4/TS — это влияет на ремукс.",
                           "Добавить факт в раздел «железные факты» и в профиль ТВ."))

    # 5. DTS — не должен подаваться как факт
    for path, text in active.items():
        for no, line in enumerate(text.split("\n"), 1):
            if "T-7" in line or "(результат теста" in line or "не поддержан" in line:
                continue
            if line.strip().startswith("|") and ("T-7" in line or "план Б" in line or "провер" in line.lower()):
                continue
            if line.strip().startswith(("|", "*", "-")) and ("http" in line or "Ожидаемо" in line):
                continue
            if re.search(r"DTS", line) and not re.search(r"провер|вероятн|unknown|проверить|условн|если", line, re.I):
                if re.search(r"(поддерж|играет|работает|есть)", line, re.I) and "план Б" not in line:
                    out.append(finding("minor", path, no, "DTS подан как факт",
                                       line.strip()[:220],
                                       "DTS на модели 2017 г. не подтверждён: пометить «проверяется тестом T-7»."))

    # 6. Бюджет битрейта: maxLinkMbps * linkBudgetPercent vs maxBitrateMbps профиля
    prof = {}
    for path, text in docs.items():
        for m in re.finditer(r'"maxLinkMbps"\s*:\s*([0-9]+)', text):
            prof.setdefault("maxLinkMbps", set()).add(int(m.group(1)))
        for m in re.finditer(r'"maxBitrateMbps"\s*:\s*([0-9]+)', text):
            prof.setdefault("maxBitrateMbps", set()).add(int(m.group(1)))
        for m in re.finditer(r'"linkBudgetPercent"\s*:\s*([0-9]+)', text):
            prof.setdefault("linkBudgetPercent", set()).add(int(m.group(1)))
    if prof.get("maxLinkMbps") and prof.get("maxBitrateMbps"):
        link = max(prof["maxLinkMbps"])
        cap = max(prof["maxBitrateMbps"])
        pct = max(prof.get("linkBudgetPercent", {70}))
        calc = link * pct / 100.0
        if abs(calc - cap) > 2:
            out.append(finding("major", "docs/06-server-spec.md", 0,
                               "Противоречие в бюджете битрейта",
                               f"Профиль ТВ: maxLinkMbps={link}, maxBitrateMbps={cap}; конфиг сервера: linkBudgetPercent={pct} "
                               f"→ расчёт даёт {calc:.0f} Мбит/с, что не совпадает с {cap}.",
                               "Унифицировать: либо задать maxBitrateMbps расчётным (63 для 90 Мбит × 70%), "
                               "либо явно записать, что maxBitrateMbps — приоритет, а процент — дефолт."))

    # 6b. Одно и то же число не должно гулять по документам
    caps = set()
    for path, text in docs.items():
        for m in re.finditer(r"maxBitrateMbps\"?\s*[:=]\s*([0-9]+)", text):
            caps.add(int(m.group(1)))
    if len(caps) > 1:
        out.append(finding("major", "docs/", 0, "Разные значения maxBitrateMbps",
                           f"В документах встречаются: {sorted(caps)}.",
                           "Оставить одно значение (63 = 90 Мбит/с × 70 %) и ссылаться на него."))

    # 7. Ожидаемая реальная скорость канала — единые цифры
    speeds = set()
    for path, text in active.items():
        for m in re.finditer(r"≥\s*([0-9]{2})\s*Мбит", text):
            speeds.add(int(m.group(1)))
    if len(speeds) > 1 and (max(speeds) - min(speeds)) > 10:
        out.append(finding("minor", "docs/", 0, "Разные пороги скорости канала ТВ",
                           f"В документах встречаются пороги: {sorted(speeds)} Мбит/с.",
                           "Оставить один порог (например ≥85 Мбит/с по кабелю) и ссылаться на него."))

    # 8. Разрешение/частота: 4K и 60 fps не должны противоречить друг другу
    if find(active, r"4K.*60|60.*fps.*4K") and find(active, r"HDMI 2\.0|4K60"):
        pass  # не конфликт само по себе
    # 9. Профиль ТВ: наличие обязательных полей
    profile = None
    for path, text in docs.items():
        m = re.search(r'\{\s*\n\s*"model":\s*"Samsung UE49MU6100".*?\n\}', text, re.S)
        if m:
            profile = (path, m.group(0))
            break
    if not profile:
        out.append(finding("minor", "docs/", 0, "Профиль ТВ не найден как JSON",
                           "Ожидался JSON-блок tv-profile.json с полями model/containers/video/audio/hls.",
                           "Держать один канонический профиль в одном документе и ссылаться на него."))
    return out


main(AGENT, run)
