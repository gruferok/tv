"""A05 · Контракт API: полнота, согласованность, валидность примеров.

Мандат: каждое обращение клиента/сервера к API существует в спецификации;
примеры JSON — синтаксически корректны; коды ошибок согласованы.
"""
import json
import os
import re
import sys

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
from lib import code_blocks, emit, finding, is_historical, main  # noqa: E402

AGENT = "A05-api-contract"

EP = re.compile(r"(?:GET|POST|PUT|DELETE|PATCH|HEAD)\s+`?(/api/v1/[A-Za-z0-9_\-/{}.]+)")


def run(docs, root):
    out = []
    api = docs.get("docs/08-api-spec.md", "")
    defined = set(m.group(1).rstrip("/") for m in EP.finditer(api))
    # эндпоинты, упомянутые в шаблонах путей (например /api/v1/hls/{session}/seg-*.ts)
    for m in re.finditer(r"`?(/api/v1/[A-Za-z0-9_\-/{}.]+)`", api):
        defined.add(m.group(1).rstrip("/"))

    def norm(path):
        path = re.sub(r"\{[^}]+\}", "", path)
        path = re.sub(r"\*+", "", path)
        return path.rstrip("/")

    defined_n = {norm(p) for p in defined}

    # 1. Эндпоинты, на которые ссылаются другие документы, но нет в спеке
    for path, text in docs.items():
        if is_historical(path) or path == "docs/08-api-spec.md":
            continue
        for no, line in enumerate(text.split("\n"), 1):
            for m in re.finditer(r"/api/v1/[A-Za-z0-9_\-/{}.]+", line):
                cand = norm(m.group(0))
                if not any(cand == d or cand.startswith(d + "/") or d.startswith(cand + "/")
                           for d in defined_n) and "_" not in cand:
                    out.append(finding("major", path, no, f"Эндпоинт не описан в API-спеке: {m.group(0)}",
                                       line.strip()[:200],
                                       "Добавить эндпоинт в docs/08 (или исправить ссылку)."))

    # 2. Портальная привязка: где живёт каждый эндпоинт
    for pattern, port in ((r"/api/v1/hls/", "8001"), (r"/api/v1/subs/", "8001"), (r"/api/v1/file/", "8002")):
        hits = [(p, n, l) for p, n, l in
                [(p, no, ln) for p, t in docs.items() if not is_historical(p)
                 for no, ln in enumerate(t.split("\n"), 1) if re.search(pattern, ln)]]
        if hits and not any(port in l for _, _, l in hits):
            p, n, l = hits[0]
            out.append(finding("major", p, n, f"Не указан порт для {pattern}",
                               l.strip()[:200],
                               f"Потоковые эндпоинты обслуживает порт {port}; в спецификации это должно быть "
                               "явно указано в таблице «карта портов/эндпоинтов»."))

    # 3. JSON-примеры должны быть валидны (пропускаем блоки с многоточием/комментариями)
    for path, text in docs.items():
        for block in code_blocks(text, "json"):
            if "…" in block or re.search(r"//|\*", block):
                continue
            try:
                json.loads(block)
            except Exception as exc:  # noqa: BLE001
                no = text[:text.find(block)].count("\n") + 1
                out.append(finding("minor", path, no, "Невалидный JSON в примере",
                                   f"{type(exc).__name__}: {exc}",
                                   "Исправить пример (или пометить как псевдокод)."))

    # 4. Коды ошибок: используемые == определённые
    codes_def = set(re.findall(r"\|\s*\d{3}\s*\|\s*`([A-Z_]+)`", api))
    for path, text in docs.items():
        if is_historical(path):
            continue
        for no, line in enumerate(text.split("\n"), 1):
            for code in re.findall(r"\b([A-Z][A-Z_]{5,})\b", line):
                if code in ("SOURCE_NOT_READY", "TORRENT_NO_PIECES", "TV_UNSUPPORTED_CODEC",
                            "BITRATE_TOO_HIGH", "NET_RULE_BLOCKED", "AUTH_FAILED", "UPSTREAM_DOWN",
                            "BAD_REQUEST", "NOT_FOUND", "CONFLICT", "INTERNAL"):
                    if code not in codes_def:
                        out.append(finding("minor", path, no, f"Код ошибки {code} не определён",
                                           line.strip()[:180],
                                           "Добавить код в таблицу ошибок API-спеки."))

    # 5. Авторизация: все ли группы эндпоинтов помечены
    if "Authorization: Bearer" not in api:
        out.append(finding("major", "docs/08-api-spec.md", 0, "Не описана схема авторизации",
                           "В спеке нет заголовка авторизации.",
                           "Зафиксировать Bearer-токен и исключение для /health."))
    if "AUTH_FAILED" not in api:
        out.append(finding("major", "docs/08-api-spec.md", 0, "Нет кода ошибки авторизации",
                           "Ожидается 401 AUTH_FAILED.",
                           "Добавить строку в таблицу ошибок."))

    # 6. Внутренняя несогласованность: таблица БД vs упомянутые сущности
    srv = docs.get("docs/06-server-spec.md", "")
    if re.search(r"не показана выше|добавляется к схеме", srv):
        out.append(finding("minor", "docs/06-server-spec.md", 0, "Таблица БД описана «на словах»",
                           "В спецификации сервера таблица (например заданий/job) не входит в SQL-схему, "
                           "но используется в API (jobs).",
                           "Внести таблицу в схему v1 — иначе миграции придётся менять сразу после старта."))

    # 7. Версионирование
    if "/api/v2/" not in api:
        out.append(finding("info", "docs/08-api-spec.md", 0, "Не описан переход на v2 на практике",
                           "Есть только общее утверждение о версионировании.",
                           "Добавить правило: сколько живёт старая версия, как клиент узнаёт minShellVersion."))
    return out


main(AGENT, run)
