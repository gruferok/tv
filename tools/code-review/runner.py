#!/usr/bin/env python3
"""Оркестратор верификации кода orc.

Как устроено:
  1. Для КАЖДОГО агента создаётся отдельная копия репозитория в /tmp —
     агенты не видят ни правок, ни выводов друг друга (изоляция, как в tools/review).
  2. Агенты запускаются ПАРАЛЛЕЛЬНО (--jobs), падение одного не мешает остальным.
  3. Каждый агент проверяет СВОЙ мандат: разбор Go, кросс-пакетные ссылки,
     маршруты API ⇄ docs/08, конфиг ⇄ docs/06, схема БД ⇄ docs/06,
     ES5-клиент, контракт клиент↔сервер, порты/адреса, TorrServer/sing-box,
     PowerShell-скрипты, безопасность, AVPlay-цикл, синхронизация «код ↔ доки».

Запуск:
  python3 tools/code-review/runner.py                  # все агенты
  python3 tools/code-review/runner.py --jobs 8         # больше параллелизма
  python3 tools/code-review/runner.py --only c03,c04
  python3 tools/code-review/runner.py --repo /tmp/x    # проверить копию (mutation-тест)
"""

import argparse
import concurrent.futures
import json
import os
import shutil
import subprocess
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
AGENTS_DIR = os.path.join(HERE, "agents")
REPO_DEFAULT = os.path.abspath(os.path.join(HERE, "..", ".."))
WORK = "/tmp/orc-codereview"
SEVERITY_ORDER = {"blocker": 0, "major": 1, "minor": 2, "info": 3}
SEVERITY_LABEL = {"blocker": "блокер", "major": "важно", "minor": "мелкое", "info": "к сведению"}

MANDATES = {
    "C01": "структура кода: файлы, пакеты, соответствие docs/06 §2",
    "C02": "синтаксис Go (tree-sitter): разбор без ошибок, форматирование, мусор",
    "C03": "кросс-пакетные ссылки: импорты, символы, дубликаты объявлений",
    "C04": "маршруты API в коде ⇄ docs/08 (полнота и отсутствие лишнего)",
    "C05": "конфигурация: структуры кода ⇄ пример orc.config.json в docs/06 §3",
    "C06": "схема БД: schema.sql ⇄ docs/06 §4 и SQL в репозиториях",
    "C07": "клиент ТВ: ES5-совместимость и banned-список",
    "C08": "контракт клиент ↔ сервер: вызовы эндпоинтов и поля ответов",
    "C09": "адреса и порты: канон 8000/8001/8002/53/8090, LAN 192.168.1.0/24",
    "C10": "интеграции: маршруты TorrServer и ключи sing-box ⇄ docs/06 §7 и docs/09",
    "C11": "PowerShell-скрипты: синтаксис-эвристики, tv.env, канонический набор",
    "C12": "безопасность: авторизация, секреты в логах, loopback TorrServer, LAN-only",
    "C13": "AVPlay-цикл: stop/open при смене режима, seek, жизненный цикл сессии",
    "C14": "синхронизация «код ↔ доки»: константы и упомянутые документы существуют",
}


def discover(only):
    found = []
    for name in sorted(os.listdir(AGENTS_DIR)):
        if not name.endswith(".py") or name.startswith("_"):
            continue
        key = name.split("_")[0].upper()
        if only and key not in only and name not in only:
            continue
        found.append((key, os.path.join(AGENTS_DIR, name)))
    return found


def snapshot(repo, dest):
    def ignore(_dir, names):
        return [n for n in names if n in (".git", "node_modules", "dist", "build", ".last-run", "bin")]
    shutil.copytree(repo, dest, ignore=ignore, dirs_exist_ok=True)


def run_agent(key, script, repo, timeout):
    workdir = os.path.join(WORK, "run-%d-%s" % (os.getpid(), key))
    isolated = os.path.join(workdir, "repo")
    shutil.rmtree(workdir, ignore_errors=True)
    os.makedirs(workdir, exist_ok=True)
    snapshot(repo, isolated)
    env = dict(os.environ)
    env["PYTHONDONTWRITEBYTECODE"] = "1"
    started = time.time()
    try:
        proc = subprocess.run([sys.executable, script, isolated],
                              cwd=workdir, env=env, capture_output=True, text=True, timeout=timeout)
        raw, err = proc.stdout, proc.stderr
    except subprocess.TimeoutExpired:
        return {"agent": key, "findings": [], "error": "timeout", "seconds": time.time() - started}
    duration = time.time() - started
    marker = "===REVIEW-JSON==="
    if marker not in raw:
        return {"agent": key, "findings": [], "seconds": duration,
                "error": "нет JSON-вывода (rc=%d)" % proc.returncode, "stderr": err[-2000:]}
    try:
        payload = json.loads(raw.split(marker, 1)[1])
    except json.JSONDecodeError as exc:
        return {"agent": key, "findings": [], "seconds": duration,
                "error": "некорректный JSON: %s" % exc, "stderr": err[-2000:]}
    payload["seconds"] = duration
    payload["stderr"] = err[-1500:]
    return payload


def agent_status(res):
    """Статус агента: ✅ только если агент реально выполнился и не нашёл
    блокеров/важных. Раньше ✅ ставился и при находках, и при падении внутри
    проверки (такое падение приходило как finding «Агент упал»), поэтому отчёт
    выглядел зелёным при красном прогоне (ревью 2026-10-29, R9-07)."""
    if res.get("error"):
        return "❌ " + str(res["error"])
    serious = [f for f in res.get("findings", []) if f.get("severity") in ("blocker", "major")]
    if serious:
        return "❌ блокеров/важных: %d" % len(serious)
    return "✅"


def build_report(results, started_at, repo):
    counts = {s: 0 for s in SEVERITY_ORDER}
    findings = []
    for res in results:
        for f in res.get("findings", []):
            f["agent"] = res["agent"]
            f.setdefault("severity", "info")
            counts[f["severity"]] = counts.get(f["severity"], 0) + 1
            findings.append(f)
    findings.sort(key=lambda f: (SEVERITY_ORDER.get(f["severity"], 9), f.get("path", ""), f.get("line", 0)))

    lines = ["# Отчёт верификации кода orc", ""]
    lines.append("Прогон: %s · агентов: %d · замечаний: %d (блокеров %d, важных %d, мелких %d, к сведению %d)"
                 % (started_at, len(results), len(findings), counts.get("blocker", 0), counts.get("major", 0),
                    counts.get("minor", 0), counts.get("info", 0)))
    lines.append("")
    lines.append("Метод: каждый агент — отдельный процесс в изолированной копии репозитория; агенты запускаются "
                 "параллельно и не видят выводов друг друга. Проверка идёт по документации-контракту "
                 "(`docs/…`), а не по памяти: расхождение кода и спеки — это и есть находка. "
                 "Воспроизвести: `python3 tools/code-review/runner.py`.")
    lines.append("")
    lines.append("## Сводка по агентам")
    lines.append("")
    lines.append("| Агент | Мандат | Замечаний | Статус | Секунд |")
    lines.append("|---|---|---|---|---|")
    for res in results:
        key = res["agent"].split("-")[0]
        status = agent_status(res)
        lines.append("| %s | %s | %d | %s | %.1f |"
                     % (res["agent"], MANDATES.get(key, ""), len(res.get("findings", [])), status, res.get("seconds", 0)))
    lines.append("")

    for sev in ("blocker", "major", "minor", "info"):
        group = [f for f in findings if f["severity"] == sev]
        if not group:
            continue
        lines.append("## %s (%d)" % (SEVERITY_LABEL[sev].capitalize(), len(group)))
        lines.append("")
        for f in group:
            loc = f.get("path", "?") + ((":" + str(f["line"])) if f.get("line") else "")
            lines.append("- **%s** — `%s` _(%s, уверенность: %s)_" % (f["title"], loc, f["agent"], f.get("confidence", "high")))
            if f.get("detail"):
                lines.append("  - %s" % str(f["detail"]).replace("\n", " ")[:600])
            if f.get("recommendation"):
                lines.append("  - → %s" % str(f["recommendation"]).replace("\n", " ")[:400])
        lines.append("")

    errors = [r for r in results if r.get("error")]
    if errors:
        lines.append("## Сбои агентов")
        lines.append("")
        for r in errors:
            lines.append("- `%s`: %s" % (r["agent"], r["error"]))
        lines.append("")

    lines.append("## Воспроизводимость")
    lines.append("")
    lines.append("```bash")
    lines.append("python3 tools/code-review/runner.py            # все проверки")
    lines.append("python3 tools/code-review/runner.py --jobs 8   # больше параллелизма")
    lines.append("python3 tools/code-review/runner.py --only c03,c04")
    lines.append("```")
    return "\n".join(lines) + "\n", findings, counts


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--repo", default=REPO_DEFAULT)
    ap.add_argument("--only", default="")
    ap.add_argument("--jobs", type=int, default=6)
    ap.add_argument("--timeout", type=int, default=300)
    ap.add_argument("--snapshot", default="", metavar="TAG",
                    help="дополнительно сохранить отчёт в docs/specs/review-<TAG>/ (артефакт прогона)")
    args = ap.parse_args()

    repo = os.path.abspath(args.repo)
    only = {s.strip().upper() for s in args.only.split(",") if s.strip()}
    agents = discover(only)
    if not agents:
        print("нет агентов для запуска", file=sys.stderr)
        return 2

    os.makedirs(WORK, exist_ok=True)
    started_at = time.strftime("%Y-%m-%d %H:%M:%S")
    results = []
    with concurrent.futures.ThreadPoolExecutor(max_workers=max(1, args.jobs)) as pool:
        futures = {pool.submit(run_agent, key, script, repo, args.timeout): key for key, script in agents}
        for fut in concurrent.futures.as_completed(futures):
            res = fut.result()
            results.append(res)
            state = res.get("error") or ("%d замечаний" % len(res.get("findings", [])))
            sys.stderr.write("→ %s ... %s (%.1fs)\n" % (res["agent"], state, res.get("seconds", 0)))
    results.sort(key=lambda r: r["agent"])

    report, findings, counts = build_report(results, started_at, repo)
    out_dir = os.path.join(repo, "docs", "specs")
    os.makedirs(out_dir, exist_ok=True)
    with open(os.path.join(out_dir, "code-review-report.md"), "w", encoding="utf-8") as fh:
        fh.write(report)
    with open(os.path.join(out_dir, "code-review-report.json"), "w", encoding="utf-8") as fh:
        json.dump({"started_at": started_at, "repo": repo, "counts": counts, "findings": findings,
                   "errors": [{"agent": r["agent"], "error": r["error"]} for r in results if r.get("error")]},
                  fh, ensure_ascii=False, indent=1)
    if args.snapshot:
        snap_dir = os.path.join(out_dir, "review-" + args.snapshot.strip())
        os.makedirs(snap_dir, exist_ok=True)
        for name in ("code-review-report.md", "code-review-report.json"):
            with open(os.path.join(out_dir, name), encoding="utf-8") as src:
                with open(os.path.join(snap_dir, name), "w", encoding="utf-8") as dst:
                    dst.write(src.read())
        print("Снимок отчёта: docs/specs/review-%s/" % args.snapshot.strip())

    logs_dir = os.path.join(HERE, ".last-run")
    os.makedirs(logs_dir, exist_ok=True)
    for res in results:
        with open(os.path.join(logs_dir, res["agent"] + ".json"), "w", encoding="utf-8") as fh:
            json.dump(res, fh, ensure_ascii=False, indent=1)
    print(report)
    print("Отчёт: docs/specs/code-review-report.md")
    # Код возврата — часть контракта гейта: при блокерах/важных или сбое агента
    # прогон не «зелёный», даже если отчёт сгенерирован.
    if counts.get("blocker", 0) or counts.get("major", 0) or any(r.get("error") for r in results):
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
