"""A04 · План работ: ADR, тесты T-*, спринты, «ворота», арифметика оценок.

Мандат: план внутренне непротиворечив и проверяемо сходится по числам.
"""
import os
import re
import sys
from collections import defaultdict

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
from lib import emit, finding, main  # noqa: E402

AGENT = "A04-plan-and-adr"


def run(docs, root):
    out = []
    plan = docs.get("docs/03-implementation-plan.md", "")
    hw = docs.get("docs/04-hardware-verification.md", "")
    road = docs.get("docs/11-roadmap.md", "")

    # 1. ADR: уникальность, непрерывность, существование всех ссылок
    adrs = sorted(set(int(m.group(1)) for m in re.finditer(r"\bADR-(\d+)", plan)))
    defined = sorted(set(int(m.group(1)) for m in re.finditer(r"\|\s*ADR-(\d+)\s*\|", plan)))
    missing_def = [a for a in adrs if a not in defined and a != 8]
    if missing_def:
        out.append(finding("major", "docs/03-implementation-plan.md", 0,
                           f"ADR без определения: {missing_def}",
                           "На номер ADR ссылаются, но строки с решением в журнале нет.",
                           "Добавить пропущенные решения или исправить ссылки."))
    holes = [n for n in range(1, max(defined) + 1) if n not in defined] if defined else []
    if holes:
        out.append(finding("minor", "docs/03-implementation-plan.md", 0,
                           f"Пропуски в нумерации ADR: {holes}",
                           "Нумерация решений не непрерывна — читателю сложно ссылаться.",
                           "Либо занять номера, либо пояснить пропуск."))
    for path, text in docs.items():
        if path == "docs/03-implementation-plan.md":
            continue
        for no, line in enumerate(text.split("\n"), 1):
            for m in re.finditer(r"ADR-(\d+)", line):
                num = int(m.group(1))
                if num not in defined:
                    out.append(finding("minor", path, no, f"Ссылка на несуществующий ADR-{num}",
                                       line.strip()[:200],
                                       "Определить решение в журнале ADR (docs/03 §2.1) или исправить номер."))

    # 2. Тесты T-*: наборы в 03 и 04 должны совпадать
    t_plan = set(int(m.group(1)) for m in re.finditer(r"\|\s*T-(\d+)\s*\|", plan))
    t_hw = set(int(m.group(1)) for m in re.finditer(r"^##\s*T-(\d+)\.", hw, re.M))
    if t_plan != t_hw:
        only_plan = sorted(t_plan - t_hw)
        only_hw = sorted(t_hw - t_plan)
        out.append(finding("major", "docs/04-hardware-verification.md", 0,
                           "Наборы тестов T-* различаются между планом и протоколом",
                           f"Только в плане: {only_plan}; только в протоколе: {only_hw}.",
                           "Синхронизировать перечень тестов и их названия."))

    # 3. Названия тестов: кратко сравнить ключевые слова
    names_plan = dict((int(m.group(1)), m.group(2).strip()) for m in
                      re.finditer(r"\|\s*T-(\d+)\s*\|\s*([^|]+)\|", plan))
    names_hw = dict((int(m.group(1)), m.group(2).strip()) for m in
                    re.finditer(r"^##\s*T-(\d+)\.\s*([^\n]+)", hw, re.M))
    def keywords(s):
        return set(w.lower() for w in re.findall(r"[А-Яа-яA-Za-z]{5,}", s or ""))
    for num in sorted(set(names_plan) & set(names_hw)):
        a, b = keywords(names_plan[num]), keywords(names_hw[num])
        if a and b and not (a & b):
            out.append(finding("minor", hw and "docs/04-hardware-verification.md" or "docs/", 0,
                               f"T-{num}: названия в плане и протоколе не пересекаются",
                               f"План: «{names_plan[num]}»; протокол: «{names_hw[num]}».",
                               "Унифицировать формулировки тестов."))

    # 4. Арифметика спринтов
    est = re.findall(r"###\s*Sprint\s*(\d+)[^\n]*?\((\d+)[–\-](\d+)\s*дн", plan)
    if est:
        lo = sum(int(a) for _, a, _ in est)
        hi = sum(int(b) for _, _, b in est)
        stated = re.search(r"(\d+)\s*[–\-]\s*(\d+)\s*человеко-дн", plan)
        if stated:
            s_lo, s_hi = int(stated.group(1)), int(stated.group(2))
            if abs(s_lo - lo) > 1 or abs(s_hi - hi) > 1:
                out.append(finding("minor", "docs/03-implementation-plan.md", 0,
                                   "Сумма оценок спринтов не сходится с итогом",
                                   f"Сумма по спринтам: {lo}–{hi}; в тексте заявлено {s_lo}–{s_hi}.",
                                   "Пересчитать итог или границы спринтов."))
        mvp = [e for e in est if int(e[0]) <= 3]
        if mvp:
            m_lo = sum(int(a) for _, a, _ in mvp)
            m_hi = sum(int(b) for _, _, b in mvp)
            for doc_name in ("docs/11-roadmap.md", "docs/03-implementation-plan.md"):
                for m in re.finditer(r"MVP[^\n]{0,60}?(?:≈|~)?\s*(\d{2,3})\s*[–\-]\s*(\d{2,3})", docs.get(doc_name, "")):
                    if abs(int(m.group(1)) - m_lo) > 1 or abs(int(m.group(2)) - m_hi) > 1:
                        out.append(finding("minor", doc_name, 0, "Оценка MVP не сходится",
                                           f"Сумма Sprint 0–3: {m_lo}–{m_hi}; в тексте {m.group(1)}–{m.group(2)}.",
                                           "Согласовать цифры MVP."))

    # 4b. Оценка «Sprint 0–5» в дорожной карте должна совпадать с суммой
    est05 = [e for e in est if int(e[0]) <= 5]
    if est05:
        lo5 = sum(int(a) for _, a, _ in est05)
        hi5 = sum(int(b) for _, _, b in est05)
        for m in re.finditer(r"(Sprint|Спринт)[^\n]{0,20}0[–\-]5[^\n]{0,40}?(\d+)\s*[–\-]\s*(\d+)", road):
            if abs(int(m.group(2)) - lo5) > 1 or abs(int(m.group(3)) - hi5) > 1:
                out.append(finding("minor", "docs/11-roadmap.md", 0, "Оценка Sprint 0–5 не сходится",
                                   f"Сумма: {lo5}–{hi5}; в тексте {m.group(2)}–{m.group(3)}.",
                                   "Согласовать цифры."))

    # 5. «Ворота» G1..G7
    g_defined = sorted(set(int(m.group(1)) for m in re.finditer(r"\|\s*G(\d+)\s*\|", road)))
    g_used = sorted(set(int(m.group(1)) for m in re.finditer(r"\bG(\d+)\b", docs.get("docs/00-index.md", ""))))
    if g_used and not set(g_used).issubset(set(g_defined)):
        out.append(finding("minor", "docs/00-index.md", 0, "Ссылки на «ворота» без определения",
                           f"Определены {g_defined}, упоминаются {g_used}.",
                           "Определить все ворота в дорожной карте."))

    # 6. Требования к приёмке: ключевые метрики должны совпадать в плане и дорожной карте
    metrics = {"start": r"(?:старт|старта)[^\n]{0,40}?≤\s*(\d+)\s*с", "seek": r"seek\s*[^\\n]{0,40}?≤\s*(\d+)\s*с"}
    for name, pat in metrics.items():
        a = set(re.findall(pat, plan, re.I))
        b = set(re.findall(pat, road, re.I))
        if a and b and not (a & b):
            out.append(finding("minor", "docs/11-roadmap.md", 0, f"Метрика «{name}» расходится с планом",
                               f"План: {sorted(a)}; дорожная карта: {sorted(b)}.",
                               "Согласовать целевые метрики приёмки."))

    # 7. Спринты: каждый спринт имеет DoD
    sprints = re.findall(r"###\s*Sprint\s*(\d+)", plan)
    doDs = re.findall(r"\*\*DoD:\*\*", plan)
    if len(sprints) != len(doDs):
        out.append(finding("minor", "docs/03-implementation-plan.md", 0, "Спринт без DoD",
                           f"Спринтов {len(sprints)}, DoD {len(doDs)}.",
                           "Для каждого спринта зафиксировать DoD."))

    # 8. Риски: у каждого риска должен быть план Б
    risk_rows = re.findall(r"^\|\s*([^|]+)\|\s*(?:низкая|средняя|высокая)\s*\|[^|]*\|\s*([^|]*)\|", plan, re.M)
    for name, plan_b in risk_rows:
        if len(plan_b.strip()) < 8:
            out.append(finding("minor", "docs/03-implementation-plan.md", 0, f"Риск без плана Б: {name.strip()}",
                               "В таблице рисков не заполнен столбец «план Б».",
                               "Добавить конкретное действие на случай срабатывания риска."))
    return out


main(AGENT, run)
