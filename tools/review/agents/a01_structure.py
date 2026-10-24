"""A01 · Структура и целостность документации.

Мандат: ссылки, состав файлов, заголовки, статусы, отсутствие «висячих» обещаний.
Не проверяет содержание — только то, что документация связна как артефакт.
"""
import os
import re
import sys

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
from lib import emit, finding, is_historical, lines_of, main, md_links  # noqa: E402

AGENT = "A01-structure"


def run(docs, root):
    out = []

    # 1. Битые относительные ссылки
    for path, text in docs.items():
        for label, target in md_links(text):
            if target.startswith(("http", "#", "mailto:")):
                continue
            rel = os.path.normpath(os.path.join(os.path.dirname(path), target.split("#")[0]))
            if not os.path.exists(os.path.join(root, rel)):
                out.append(finding(
                    "major", path, 0,
                    f"Битая ссылка: [{label}]({target})",
                    f"Цель {rel} не существует в репозитории.",
                    "Создать файл-заготовку (шаблон) или пометить ссылку как «планируется» без markdown-ссылки.",
                ))

    # 2. Файлы, упомянутые как существующие, но отсутствующие
    mentioned = set()
    for path, text in docs.items():
        if is_historical(path):
            continue
        for m in re.finditer(r"(?:docs/|`docs/)([0-9a-zA-Z_\-./]+\.md)", text):
            # «docs/README.md» внутри чужого URL (github.com/…/blob/main/docs/README.md) —
            # это файл на стороне сервиса, а не наш документ: такие ссылки не проверяем.
            head = text[max(0, m.start() - 60):m.start()]
            if re.search(r"(://|github\.com/|/blob/|/raw/)", head):
                continue
            mentioned.add("docs/" + m.group(1))
    for rel in sorted(mentioned):
        if not os.path.exists(os.path.join(root, rel)):
            out.append(finding("minor", "docs/", 0,
                               f"Упоминается отсутствующий документ {rel}",
                               "Документ указан в тексте как существующий, но в репозитории его нет.",
                               "Создать файл или пометить «планируется» в тексте."))

    # 3. Заголовок и базовая мета (статус/дата) у каждого документа
    for path, text in docs.items():
        first = text.split("\n")[0] if text else ""
        if not first.startswith("# "):
            out.append(finding("minor", path, 1, "Нет H1",
                               "Первый содержательный элемент — не заголовок H1.",
                               "Добавить H1 с названием документа."))
        if not re.search(r"(Статус:|статус|Статус|Текущий статус|реализация не начата)", text[:1200]):
            out.append(finding("info", path, 0, "Не указан статус документа",
                               "В первых строках нет пометки о состоянии документа (готов/черновик/план).",
                               "Указать статус в шапке для однозначности."))

    # 4. Расхождение статуса в индексе и внутри документа
    idx = docs.get("docs/00-index.md", "")
    for m in re.finditer(r"\|\s*\[`?([0-9a-zA-Z_\-./]+\.md)`?\]\([^)]+\)\s*\|([^|]*)\|([^|]*)\|", idx):
        rel, _what, status = m.group(1).strip(), m.group(2), m.group(3).strip()
        if rel.startswith("docs/"):
            rel = rel[len("docs/"):]
        full = "docs/" + rel
        if full not in docs:
            continue
        if is_historical(full):
            continue
        if "✅" in status and re.search(r"(черновик|draft)", docs[full][:2000], re.I):
            out.append(finding("minor", full, 0,
                               "Индекс и документ расходятся в статусе",
                               f"Индекс помечает «{status}», документ объявляет себя черновиком.",
                               "Согласовать: либо снять «черновик» после ревью, либо поправить индекс."))

    # 5. Дубли номеров документов и «потерянные» номера
    numbers = {}
    for path in docs:
        m = re.match(r"docs/(\d\d)-", path)
        if m:
            numbers.setdefault(m.group(1), []).append(path)
    for num, paths in sorted(numbers.items()):
        if len(paths) > 1:
            out.append(finding("minor", ", ".join(paths), 0, f"Дублирующийся номер документа {num}",
                               "Два документа с одинаковым номером.",
                               "Переназначить номера."))

    # 6. Ссылки на разделы, которых нет (вида «§N» в тексте при отсутствии такого раздела)
    for path, text in docs.items():
        if is_historical(path):
            continue
        headers = {re.sub(r"\s+", " ", l.strip("# ").strip()) for l, _ in
                   [(ln, no) for no, ln in lines_of(text) if ln.startswith("#")]}
        for no, line in lines_of(text):
            # строка ссылается на другой документ ( docs/07, `DEPLOY.md`, док. 5 …) —
            # его разделы проверяются в самом документе, здесь это ложное срабатывание
            if re.search(r"(docs/\d\d|док\.\s*\d|\d\d-[a-z-]+\.md|\b[A-Za-z\-]+\.md)", line):
                continue
            for m in re.finditer(r"§\s*([0-9]+(?:\.[0-9]+)?)", line):
                low = m.group(1)
                if "." in low:
                    continue
                hit = any(re.match(rf"^{re.escape(low)}\.", h) or h.startswith(low + ".") for h in headers)
                if not hit and not any(re.match(rf"^{re.escape(low)}(\D|$)", h) for h in headers):
                    out.append(finding("info", path, no, f"Ссылка на несуществующий раздел §{low}",
                                       "В тексте есть ссылка на раздел, который не найден в заголовках этого файла.",
                                       "Проверить, что ссылка ведёт в нужный документ/раздел.",
                                       confidence="medium"))

    # 7. Обещанные артефакты в конце документа (например «создадим»), оставшиеся в проде
    for path, text in docs.items():
        if is_historical(path):
            continue
        for no, line in lines_of(text):
            if path == "docs/00-index.md":
                continue
            if re.search(r"(создадим|сделаем позже|TODO|TBD|FIXME)", line):
                out.append(finding("info", path, no, "Незакрытое обещание/маркер TODO",
                                   line,
                                   "Закрыть пункт или вынести в явный backlog."))
    return out


main(AGENT, run)
