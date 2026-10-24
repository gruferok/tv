"""A07 · Клиент ТВ: ES5-ограничения, коды кнопок, структура, память.

Мандат: клиентские правила не противоречат сами себе и платформе; ничего из
запрещённого набора не рекомендуется к использованию.
"""
import os
import re
import sys

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
from lib import emit, finding, is_historical, main, section_of  # noqa: E402

AGENT = "A07-client-es5"

BANNED = ["class ", "=>", "async ", "await ", "?.", "??", "Object.entries", "Object.values",
          "Array.prototype.flat", "padStart", "ResizeObserver", "IntersectionObserver", "var(--",
          "display: grid"]
KEYS = {13: "Enter/OK", 18: "Menu", 19: "Pause", 37: "Left", 38: "Up", 39: "Right", 40: "Down",
        200: "Tools", 403: "Red", 404: "Green", 405: "Yellow", 406: "Blue", 412: "Rewind",
        413: "Stop", 415: "Play", 417: "FastForward", 427: "ChannelUp", 428: "ChannelDown",
        457: "Info", 10009: "Return/Back"}


def run(docs, root):
    out = []
    client = docs.get("docs/07-client-spec.md", "")
    plan = docs.get("docs/03-implementation-plan.md", "")
    active = {p: t for p, t in docs.items() if not is_historical(p)}

    # 1. Транспорт: XHR или fetch? Документы должны говорить одно
    fetch_hits = [(p, n, l) for p, t in active.items() for n, l in enumerate(t.split("\n"), 1) if "fetch" in l]
    if fetch_hits:
        for p, n, l in fetch_hits:
            if re.search(r"XHR\s*/\s*fetch|fetch\s*\(|или fetch|XHR или", l):
                out.append(finding("minor", p, n, "Оба транспорта (XHR и fetch) в одном утверждении",
                                   l.strip()[:200],
                                   "Выбрать один: спецификация клиента требует XHR "
                                   "(на M47 надёжнее abort/таймауты). Убрать «fetch»."))

    # 2. Запрещённые API: только внутри примеров кода
    from lib import code_blocks  # локальный импорт, чтобы не тянуть в шапку
    for p, t in active.items():
        code_lines = set()
        for block in code_blocks(t) + code_blocks(t):
            for offset, bl in enumerate(block.split("\n")):
                code_lines.add(bl.strip())
        for n, l in enumerate(t.split("\n"), 1):
            if l.strip() not in code_lines:
                continue
            for term in BANNED:
                if term in l and not re.search(r"(не |запрещ|banned|guard|без |нельзя|исключ)", l, re.I):
                    section = section_of(t, n)
                    hard = term in ("class ", "=>", "async ", "await ", "?.")
                    if hard:
                        out.append(finding("minor", p, n, f"ES6-синтаксис «{term.strip()}» в примере кода",
                                           f"Раздел: «{section}». Строка: {l.strip()[:160]}",
                                           "Tizen 3.0 = Chromium M47: только ES5. Заменить пример на ES5-вариант."))
                        continue
                    out.append(finding("info", p, n, f"Упоминание «{term}» вне контекста запрета",
                                       f"Раздел: «{section}». Строка: {l.strip()[:160]}",
                                       "Либо это осознанный пример антипаттерна, либо правило нарушено — "
                                       "уточнить формулировку.", confidence="low"))

    # 3. Списки запрещённых API в 03 и 07 должны совпадать по ядру
    def banned_terms(text):
        return {t.strip(" `,") for t in re.findall(r"`([^`]+)`", text)} & {
            "Object.entries", "Object.values", "ResizeObserver", "IntersectionObserver", "padStart",
            "class", "async", "await", "flat", "var(--", "grid"}

    a, b = banned_terms(plan), banned_terms(client)
    if len(a) >= 4 and len(b) >= 4 and a != b:
        out.append(finding("minor", "docs/07-client-spec.md", 0, "Расходятся списки запрещённых API",
                           f"План: {sorted(a)}; клиент: {sorted(b)}.",
                           "Держать один источник (например client/es5-banned.json) и ссылаться на него."))

    # 4. Коды кнопок: сверка с эталоном.
    #    Нечёткая ветка («<цифры> … <слово>») ловит только имена длиной ≥ 4 символов:
    #    иначе проза вроде «503 UPSTREAM_DOWN» читается как код кнопки Up.
    #    Короткие имена (Up, Red) проверяются явной веткой «Имя = код».
    by_name = {v.split("/")[0]: k for k, v in KEYS.items()}
    for p, t in active.items():
        for n, l in enumerate(t.split("\n"), 1):
            for m in re.finditer(r"(\d{2,5})\s*\(?\s*(?:=|—|-)?\s*([A-Za-zА-Яа-я]+)", l):
                code, name = int(m.group(1)), m.group(2).lower()
                for canon, canon_name in KEYS.items():
                    cn = canon_name.lower().split("/")[0]
                    if len(cn) < 4:
                        continue
                    if name == cn and code != canon:
                        out.append(finding("major", p, n, f"Неверный код кнопки для {canon_name}",
                                           f"Указано {code}, ожидается {canon} ({l.strip()[:140]}).",
                                           "Исправить код Tizen."))
            # «(?<![A-Za-z/])» — не хватать имя из составного «ChannelUp/Down=427».
            for m in re.finditer(r"(?<![A-Za-z/])(Enter|Menu|Pause|Left|Up|Right|Down|Tools|Red|"
                                 r"Green|Yellow|Blue|Rewind|Stop|Play|FastForward|ChannelUp|"
                                 r"ChannelDown|Info|Return)\s*=\s*(\d+)", l):
                name, code = m.group(1), int(m.group(2))
                canon = by_name.get(name)
                if canon and canon != code:
                    out.append(finding("major", p, n, f"Неверный код кнопки {name}",
                                       f"Указано {code}, ожидается {canon}.",
                                       "Исправить код Tizen."))

    # 5. Структура клиента: списки файлов в 03 и 07 должны пересекаться по ядру
    def client_files(text):
        return {m.group(1) for m in re.finditer(r"([a-z0-9_]+\.js)", text)}

    f_plan = {f for f in client_files(plan) if f in client_files(client) or True}
    js_plan = {f for f in client_files(plan)}
    js_client = {f for f in client_files(client)}
    pointer = bool(re.search(r"client/[^\n]{0,120}docs/07|состав файлов[^\n]{0,60}docs/07", plan))
    if pointer:
        js_plan = set()   # в плане оставлен указатель на спеку, дублирования нет
    only_plan = sorted(js_plan - js_client)
    only_client = sorted(js_client - js_plan)
    if pointer:
        only_client = []
    if len(only_client) > 3:
        out.append(finding("minor", "docs/03-implementation-plan.md", 0,
                           "Структура клиента в плане устарела",
                           f"В спеке клиента есть модули, которых нет в плане: {only_client}; "
                           f"только в плане: {only_plan}.",
                           "Заменить перечень файлов в плане ссылкой на docs/07, чтобы не поддерживать два списка."))

    # 6. Память/кэш: единые цифры
    nums = set()
    for p in ("docs/05-architecture-final.md", "docs/07-client-spec.md", "docs/03-implementation-plan.md"):
        t = docs.get(p, "")
        for m in re.finditer(r"(?:кэш[^\n]{0,40}?|лимит[^\n]{0,25}?)(\d{2,3})\s*МБ", t):
            val = int(m.group(1))
            if 16 <= val <= 128:
                nums.add(val)
    if len(nums) > 2:
        out.append(finding("minor", "docs/", 0, "Разъезжаются лимиты кэша постеров на ТВ",
                           f"Встречаются значения: {sorted(nums)} МБ.",
                           "Оставить один лимит (например 48 МБ) и одно упоминание «≈50 МБ» как округление."))

    # 7. Обязательные для AVPlay вызовы должны быть описаны
    for term, why in (("setDisplayRect", "иначе видео может не занять экран"),
                      ("prepareAsync", "обязательный асинхронный шаг"),
                      ("setListener", "без него нет событий onprepared/onerror"),
                      ("setCurrentTime", "позиция/seek")):
        if term not in client:
            out.append(finding("major", "docs/07-client-spec.md", 0, f"В спецификации клиента нет {term}()",
                               f"AVPlay-цикл без этого вызова некорректен ({why}).",
                               "Дополнить жизненный цикл плеера."))

    # 8. Субтитры: единый подход
    for p, t in active.items():
        if re.search(r"setExternalSubtitlePath", t) and "оверлей" not in t:
            out.append(finding("minor", p, 0, "Единственный путь субтитров — AVPlay API",
                               "В документе нет упоминания собственного оверлея, хотя это выбранное решение (ADR-7).",
                               "Указать оверлей как основной путь."))

    # 9. Проверка, что «новый сеанс AVPlay» описан там, где говорится о смене режима
    for p, t in active.items():
        if p not in ("docs/03-implementation-plan.md", "docs/05-architecture-final.md",
                     "docs/07-client-spec.md"):
            continue
        if re.search(r"(remux|transcode)", t) and "новая сессия" not in t and "stop()" not in t:
            out.append(finding("info", p, 0, "Не описано переключение режима плеера",
                               "Документ говорит о режимах воспроизведения, но не о необходимости "
                               "пересоздавать сессию AVPlay.",
                               "Добавить: смена режима = stop() → open() с сохранением позиции."))
    return out


main(AGENT, run)
