"""A11 · Управление только пультом: экраны, переходы, ввод.

Мандат: каждый сценарий достижим с пульта, экраны не теряют фокус, ввод текста
не требует мыши/клавиатуры, а API не предлагает функций без интерфейса.
"""
import os
import re
import sys

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
from lib import emit, finding, is_historical, main  # noqa: E402

AGENT = "A11-ux-remote"

SCREENS = ["Главная", "Каталог", "Поиск", "Карточка", "Плеер", "Файлы", "Загрузки", "Настройки"]


def run(docs, root):
    out = []
    client = docs.get("docs/07-client-spec.md", "")
    plan = docs.get("docs/03-implementation-plan.md", "")
    api = docs.get("docs/08-api-spec.md", "")
    active = {p: t for p, t in docs.items() if not is_historical(p)}

    # 1. Экраны: перечень в спецификации клиента
    for s in SCREENS:
        if s not in client:
            out.append(finding("minor", "docs/07-client-spec.md", 0, f"Экран «{s}» не описан",
                               "В перечне экранов клиента его нет.",
                               "Либо описать, либо убрать из плана/API."))

    # 2. API-возможности без интерфейса: избранное, история, выбор дорожек
    for feature, pat_ep, pat_ui in (
        ("Избранное", r"/api/v1/favorites", r"Избранн"),
        ("История просмотров", r"/api/v1/history", r"Истори"),
        ("Проверка сети (диагностика)", r"/api/v1/net/check", r"Проверить сервис|Диагностик"),
    ):
        if re.search(pat_ep, api) and not re.search(pat_ui, client):
            out.append(finding("minor", "docs/07-client-spec.md", 0, f"API есть, экрана нет: {feature}",
                               f"{pat_ep} описан в API, но соответствующего экрана/пункта в клиенте нет.",
                               "Добавить экран/пункт или убрать эндпоинт, чтобы не тащить мёртвый код."))

    # 3. Ввод текста с пульта
    if not re.search(r"(виртуальн[а-я]+ клавиатур|vkbd)", client):
        out.append(finding("major", "docs/07-client-spec.md", 0, "Нет виртуальной клавиатуры",
                           "Поиск, токен и адрес сервера требуют ввода текста с пульта.",
                           "Описать экранную клавиатуру и раскладки."))
    if re.search(r"magnet", client, re.I) and not re.search(r"(с ПК|с телефона|/add|веб-морд)", client, re.I):
        out.append(finding("major", "docs/07-client-spec.md", 0, "Ввод magnet только с пульта",
                           "Ввод magnet-ссылки с пульта на ТВ крайне неудобен (сотни символов).",
                           "Добавить путь «добавить раздачу с ПК/телефона» и явно назвать его основным."))

    # 4. Противоречие «только пульт» и ограничений ввода
    if re.search(r"ни одного места, где нужна мышь", plan, re.I) and re.search(r"(длинн[а-я]+ строк|по частям)", client, re.I):
        out.append(finding("minor", "docs/03-implementation-plan.md", 0,
                           "Критерий «только пульт» против ввода длинных строк",
                           "Критерий приёмки утверждает полное управление пультом, а спека клиента "
                           "признаёт ввод magnet по частям.",
                           "Смягчить формулировку критерия: «полное управление пультом в просмотре и навигации; "
                           "ввод magnet — основной путь с ПК»."))

    # 5. Фокус и возврат
    for term, why in (("focus", "менеджер фокуса"), ("Back", "возврат"), ("роутер", "роутинг экранов")):
        if term.lower() not in client.lower():
            out.append(finding("major", "docs/07-client-spec.md", 0, f"Не описан {why}",
                               f"Нет упоминания «{term}» — механизм навигации неполон.",
                               "Добавить раздел о фокусе/возврате/роутинге."))

    # 6. Настройки достижимы из всех экранов
    if not re.search(r"(MENU|боковое меню|Settings_|шестерн)", client):
        out.append(finding("minor", "docs/07-client-spec.md", 0, "Не описано, как открыть настройки",
                           "Из спеки неясно, из каких экранов доступны настройки и как туда попасть с пульта.",
                           "Описать кнопку/меню вызова настроек."))

    # 7. Плеер: управление субтитрами/аудио/качеством — все действия на пульте
    for action in ("аудио", "субтитр", "качеств"):
        if not re.search(action, client, re.I):
            out.append(finding("minor", "docs/07-client-spec.md", 0, f"С пульта не описано управление: {action}",
                               "В карте кнопок/контекстном меню плеера нет этого действия.",
                               "Добавить пункт в меню плеера."))

    # 8. Ошибки: у каждого сообщения должно быть действие
    if not re.search(r"(кнопк[а-я]+ «Повторить»|Попробовать иначе|retry)", client, re.I):
        out.append(finding("minor", "docs/07-client-spec.md", 0, "Ошибки без кнопок-действий",
                           "Экран ошибки описан, но без явных действий пользователя.",
                           "Для каждой ошибки указать кнопку и результат."))
    return out


main(AGENT, run)
