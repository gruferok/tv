#!/usr/bin/env python3
"""Оркестратор независимого ревью документации.

Как устроено:
  1. Для КАЖДОГО агента создаётся отдельная копия репозитория в /tmp —
     агенты не видят ни правок, ни выводов друг друга (изоляция).
  2. Каждый агент запускается отдельным процессом с таймаутом; падение одного
     не мешает остальным.
  3. Результаты собираются в один отчёт: docs/specs/review-report.md (+ .json).

Запуск:
  python3 tools/review/runner.py                # все агенты (включая сетевые)
  python3 tools/review/runner.py --no-web       # быстрый прогон без сети
  python3 tools/review/runner.py --only a01,a12
"""

import argparse
import json
import os
import shutil
import subprocess
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
AGENTS_DIR = os.path.join(HERE, "agents")
REPO_DEFAULT = os.path.abspath(os.path.join(HERE, "..", ".."))
WORK = "/tmp/orc-review"
SEVERITY_ORDER = {"blocker": 0, "major": 1, "minor": 2, "info": 3}
SEVERITY_LABEL = {"blocker": "блокер", "major": "важно", "minor": "мелкое", "info": "к сведению"}


def discover(no_web, only):
    found = []
    for name in sorted(os.listdir(AGENTS_DIR)):
        if not name.endswith(".py") or name.startswith("_"):
            continue
        key = name.split("_")[0]
        if only and key not in only and name not in only:
            continue
        if no_web and "web" in name:
            continue
        found.append((key, os.path.join(AGENTS_DIR, name)))
    return found


def snapshot(repo, dest):
    def ignore(_dir, names):
        return [n for n in names if n in (".git", "node_modules", ".last-run", "dist", "build")]
    shutil.copytree(repo, dest, ignore=ignore, dirs_exist_ok=True)


def run_agent(key, script, repo, cache, timeout):
    workdir = os.path.join(WORK, "run-%d-%s" % (os.getpid(), key))
    isolated = os.path.join(workdir, "repo")
    snapshot(repo, isolated)
    env = dict(os.environ)
    env["REVIEW_CACHE"] = cache
    env["PYTHONDONTWRITEBYTECODE"] = "1"
    started = time.time()
    try:
        proc = subprocess.run([sys.executable, script, isolated],
                              cwd=workdir, env=env, capture_output=True, text=True, timeout=timeout)
        raw = proc.stdout
        err = proc.stderr
    except subprocess.TimeoutExpired:
        return {"agent": key, "findings": [], "error": "timeout", "seconds": time.time() - started, "raw": "", "stderr": ""}
    duration = time.time() - started
    marker = "===REVIEW-JSON==="
    payload = None
    if marker in raw:
        try:
            payload = json.loads(raw.split(marker, 1)[1])
        except json.JSONDecodeError as exc:
            return {"agent": key, "findings": [], "error": "bad json: %s" % exc, "seconds": duration,
                    "raw": raw[-4000:], "stderr": err[-2000:]}
    if payload is None:
        return {"agent": key, "findings": [], "error": "no payload (rc=%d)" % proc.returncode,
                "seconds": duration, "raw": raw[-4000:], "stderr": err[-2000:]}
    payload["seconds"] = duration
    payload["stderr"] = err[-2000:]
    if proc.returncode != 0:
        # JSON напечатан, но процесс завершился с ошибкой — это сбой, а не
        # успех: находки сохраняем, но статус обязан быть ❌ (rev/consensus.md F26).
        payload["error"] = "агент завершился с кодом %d" % proc.returncode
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


def build_report(results, repo, started_at):
    counts = {sev: 0 for sev in SEVERITY_ORDER}
    findings = []
    for res in results:
        for f in res.get("findings", []):
            f["agent"] = res["agent"]
            counts[f["severity"]] = counts.get(f["severity"], 0) + 1
            findings.append(f)
    findings.sort(key=lambda f: (SEVERITY_ORDER.get(f["severity"], 9), f["doc"], f["line"]))

    lines = []
    lines.append("# Отчёт независимого ревью документации")
    lines.append("")
    lines.append("Прогон: %s · агентов: %d · замечаний: %d "
                 "(блокеров %d, важных %d, мелких %d, к сведению %d)"
                 % (started_at, len(results), len(findings),
                    counts.get("blocker", 0), counts.get("major", 0),
                    counts.get("minor", 0), counts.get("info", 0)))
    lines.append("")
    lines.append("Метод: каждый агент — отдельный процесс со своим мандатом и **своей изолированной копией "
                 "репозитория** (агенты не видят правок и выводов друг друга). Часть агентов проверяет "
                 "внешние факты по исходникам sing-box / TorrServer / Throne (A12). "
                 "Воспроизвести: `python3 tools/review/runner.py`.")
    lines.append("")

    lines.append("## Сводка по агентам")
    lines.append("")
    lines.append("| Агент | Мандат | Замечаний | Статус | Секунд |")
    lines.append("|---|---|---|---|---|")
    mandates = {
        "A01": "структура и целостность документации",
        "A02": "факты о железе ТВ и медиапрофиль",
        "A03": "сетевая адресация, порты, остатки отменённых схем",
        "A04": "план: ADR, тесты T-*, спринты, оценки",
        "A05": "контракт API: полнота и согласованность",
        "A06": "инженерная корректность эскизов (sing-box/PowerShell/ffmpeg)",
        "A07": "клиент ТВ: ES5, кнопки, структура, память",
        "A08": "безопасность, приватность, устойчивость политики",
        "A09": "эксплуатация, скрипты, сценарии восстановления",
        "A10": "покрытие требований заказчика, контроль объёма",
        "A11": "управление только пультом, экраны и переходы",
        "A12": "внешняя сверка по исходникам проектов-опор",
    }
    for res in results:
        key = res["agent"].split("-")[0]
        status = agent_status(res)
        lines.append("| %s | %s | %d | %s | %.1f |"
                     % (res["agent"], mandates.get(key, ""), len(res.get("findings", [])), status,
                        res.get("seconds", 0)))
    lines.append("")

    for sev in ("blocker", "major", "minor", "info"):
        group = [f for f in findings if f["severity"] == sev]
        if not group:
            continue
        lines.append("## %s (%d)" % (SEVERITY_LABEL[sev].capitalize(), len(group)))
        lines.append("")
        for f in group:
            loc = f["doc"] + ((":" + str(f["line"])) if f.get("line") else "")
            lines.append("- **%s** — `%s` _(%s, уверенность: %s)_" % (f["title"], loc, f["agent"], f.get("confidence", "high")))
            if f.get("detail"):
                lines.append("  - %s" % f["detail"].replace("\n", " "))
            if f.get("recommendation"):
                lines.append("  - → %s" % f["recommendation"])
        lines.append("")

    errors = [r for r in results if r.get("error")]
    if errors:
        lines.append("## Сбои агентов")
        lines.append("")
        for r in errors:
            lines.append("- `%s`: %s" % (r["agent"], r["error"]))
            if r.get("stderr"):
                lines.append("  ```\n  %s\n  ```" % r["stderr"].strip()[:800])
        lines.append("")

    lines.append("## Воспроизводимость")
    lines.append("")
    lines.append("```bash")
    lines.append("python3 tools/review/runner.py            # полный прогон, включая сетевую сверку")
    lines.append("python3 tools/review/runner.py --no-web   # быстрый локальный прогон")
    lines.append("```")
    lines.append("")
    lines.append("Артефакты машинного формата: `docs/specs/review-report.json`.")
    return "\n".join(lines) + "\n", findings, counts


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--repo", default=REPO_DEFAULT)
    ap.add_argument("--no-web", action="store_true")
    ap.add_argument("--only", default="")
    ap.add_argument("--timeout", type=int, default=900)
    args = ap.parse_args()

    repo = os.path.abspath(args.repo)
    only = {s.strip() for s in args.only.split(",") if s.strip()}
    agents = discover(args.no_web, only)
    if not agents:
        print("нет агентов для запуска", file=sys.stderr)
        return 2

    cache = os.path.join(WORK, "cache")
    os.makedirs(cache, exist_ok=True)
    started_at = time.strftime("%Y-%m-%d %H:%M:%S")
    results = []
    for key, script in agents:
        sys.stderr.write("→ %s ... " % key)
        sys.stderr.flush()
        res = run_agent(key, script, repo, cache, args.timeout)
        results.append(res)
        state = res.get("error") or ("%d замечаний" % len(res.get("findings", [])))
        sys.stderr.write("%s (%.1fs)\n" % (state, res.get("seconds", 0)))

    report, findings, counts = build_report(results, repo, started_at)
    out_dir = os.path.join(repo, "docs", "specs")
    os.makedirs(out_dir, exist_ok=True)
    with open(os.path.join(out_dir, "review-report.md"), "w", encoding="utf-8") as fh:
        fh.write(report)
    with open(os.path.join(out_dir, "review-report.json"), "w", encoding="utf-8") as fh:
        json.dump({"started_at": started_at, "repo": repo, "agents": [r["agent"] for r in results],
                   "counts": counts, "findings": findings,
                   "errors": [{"agent": r["agent"], "error": r["error"]} for r in results if r.get("error")]},
                  fh, ensure_ascii=False, indent=1)
    logs_dir = os.path.join(HERE, ".last-run")
    os.makedirs(logs_dir, exist_ok=True)
    for res in results:
        with open(os.path.join(logs_dir, res["agent"] + ".json"), "w", encoding="utf-8") as fh:
            json.dump(res, fh, ensure_ascii=False, indent=1)
    print(report)
    print("Отчёт: docs/specs/review-report.md")
    # Код возврата — часть контракта гейта: при блокерах/важных или сбое агента
    # прогон не «зелёный», даже если отчёт сгенерирован.
    if counts.get("blocker", 0) or counts.get("major", 0) or any(r.get("error") for r in results):
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
