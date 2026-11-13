#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""Машинный отчёт о гейтах проекта orc с ЧЕСТНЫМИ SKIPPED.

Задача 01M6Q37G803QGP4XM2EWRZC5NP (ветка arena/8ecad315-tv).

Правила:
  * только стандартная библиотека Python, без сети и внешних зависимостей;
  * Go ищется в $GO_BIN, затем $GOROOT/bin/go, затем ~/.local/gotc/go/bin/go;
    если его нет — ВСЕ go-гейты печатаются как SKIPPED с причиной, а не «passed»;
  * пакеты, которым нужен modernc.org/sqlite, всегда SKIPPED (GOPROXY=off);
  * python3 tests/smok.py и unittest discover запускаются всегда;
    $GATES_TESTS_DIR подменяет каталог набора (для воспроизведения пустого набора
    и прогона набора из другого checkout без переключения ветки);
  * итог: одна строка SUMMARY + exit 1, если хоть один ПРОВЕРЯЕМЫЙ гейт красный;
    exit 0, если проверяемое зелёное (пропуски печатаются ВСЕГДА).

Пропуск никогда не считается успехом и никогда не маскируется под «зелено».
"""
import json
import os
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

# Пакеты, собирающиеся БЕЗ modernc.org/sqlite (по заданию).
GO_OK_PKGS = (
    "browser", "config", "execx", "log", "subtitles",
    "torrent", "tvctl", "tvlink", "version", "wsx",
)
# Пакеты, требующие modernc.org/sqlite: проверка невозможна при GOPROXY=off.
GO_SQLITE_PKGS = (
    "cmd/orc", "api", "catalog", "dns", "fsmedia",
    "hls", "jobs", "net", "playback", "store",
)

results = []       # (name, "PASS"|"FAIL"|"SKIPPED", detail)
failures = []


def pkg_path(pkg):
    """Короткое имя пакета -> путь для go (cmd/orc лежит не в internal/)."""
    return "./cmd/orc" if pkg == "cmd/orc" else f"./internal/{pkg}"


def classify_unittest(rc, output):
    """rc=0 при «Ran 0 tests» — это НЕ PASS: покрытие не подтверждено.

    Возвращает (status, detail). Чистая функция: её можно проверять регрессиями
    без запуска unittest и без зависимости от локального дерева tests/.
    """
    out = output or ""
    if rc != 0:
        return "FAIL", f"rc={rc} :: {out[-300:].strip()}"
    if re.search(r"\bFAILED\b|\bERROR\b", out):
        return "FAIL", f"rc=0, но в выводе есть FAILED/ERROR :: {out[-300:].strip()}"
    m = re.search(r"Ran (\d+) tests?", out)
    if not m:
        return "SKIPPED", "нет строки «Ran N tests» — число тестов не подтверждено"
    n = int(m.group(1))
    if n == 0:
        return "SKIPPED", "Ran 0 tests: набор тестов ПУСТ, покрытие НЕ подтверждено"
    if "OK" not in out:
        return "FAIL", f"Ran {n} tests, но нет маркера OK — успех не подтверждён"
    return "PASS", f"rc=0 :: Ran {n} tests / OK"


def classify_smok(rc, output):
    """Успех smok подтверждается и rc=0, и маркером «ВСЕ ЗЕЛЁНЫЕ»."""
    out = output or ""
    if rc != 0:
        return "FAIL", f"rc={rc} :: {out[-300:].strip()}"
    if "ВСЕ ЗЕЛЁНЫЕ" not in out:
        return "FAIL", "rc=0, но нет маркера «ВСЕ ЗЕЛЁНЫЕ» — успех не подтверждён"
    return "PASS", f"rc=0 :: {out.strip().splitlines()[-1]}"


def verdict_from(results):
    """Итоговый код возврата: 1, если хоть один ПРОВЕРЯЕМЫЙ гейт красный."""
    return 1 if any(status == "FAIL" for _, status, _ in results) else 0


def record(name, status, detail=""):
    results.append((name, status, detail))
    if status == "FAIL":
        failures.append(name)
    print(f"[{status:7s}] {name}" + (f" :: {detail}" if detail else ""))


def find_go():
    cands = []
    if os.environ.get("GO_BIN"):
        cands.append(Path(os.environ["GO_BIN"]))
    if os.environ.get("GOROOT"):
        cands.append(Path(os.environ["GOROOT"]) / "bin" / "go")
    cands.append(Path.home() / ".local" / "gotc" / "go" / "bin" / "go")
    for c in cands:
        if c.is_file() and os.access(str(c), os.X_OK):
            return str(c)
    # последняя попытка — go в PATH (без загрузки чего-либо)
    from shutil import which
    return which("go")


def run(name, argv, env=None, treat_output_as_failure=False, timeout=300):
    """Запуск гейта. Возвращает (rc, stdout+stderr, skipped_reason|None)."""
    try:
        r = subprocess.run(argv, cwd=str(ROOT), capture_output=True, text=True,
                           env=env, timeout=timeout)
    except FileNotFoundError as e:
        return None, str(e), "исполняемый файл не найден"
    except subprocess.TimeoutExpired:
        return 124, "timeout", f"превышен таймаут {timeout}s"
    out = (r.stdout or "") + (r.stderr or "")
    rc = r.returncode
    if treat_output_as_failure and rc == 0 and (r.stdout or "").strip():
        rc = 1
    return rc, out.strip(), None


def go_gates(go):
    env = dict(os.environ)
    env["GOPROXY"] = "off"       # гарантированно без сети
    env["GOSUMDB"] = "off"
    env["GOFLAGS"] = "-mod=mod"

    # gofmt -l . : непустой вывод = есть неотформатированные файлы
    gofmt = str(Path(go).parent / "gofmt") if go.endswith("/go") else "gofmt"
    rc, out, skipped = run("gofmt -l .", [gofmt, "-l", "."],
                           env=env, treat_output_as_failure=True)
    if skipped:
        record("gofmt -l .", "SKIPPED", skipped)
    elif rc == 0:
        record("gofmt -l .", "PASS", "неотформатированных файлов нет")
    else:
        record("gofmt -l .", "FAIL", f"rc={rc} {out[:300]}")

    for pkg in GO_OK_PKGS:
        for kind, args in (("vet", ["vet", pkg_path(pkg)]),
                           ("test", ["test", pkg_path(pkg)])):
            name = f"go {kind} {pkg_path(pkg)}"
            rc, out, skipped = run(name, [go] + args, env=env)
            if skipped:
                record(name, "SKIPPED", skipped)
            elif rc == 0:
                record(name, "PASS", f"rc=0 {out[:160]}")
            else:
                record(name, "FAIL", f"rc={rc} {out[:300]}")


def main():
    print(f"gates: root={ROOT}")
    go = find_go()
    if not go:
        reason = ("Go-тулчейн отсутствует ($GO_BIN/$GOROOT/~/.local/gotc/go/bin/go/PATH); "
                  "зависимости не загружаю по прямому запрету владельца")
        record("go toolchain", "SKIPPED", reason)
        for pkg in GO_OK_PKGS:
            record(f"go vet {pkg_path(pkg)}", "SKIPPED", "нет go toolchain")
            record(f"go test {pkg_path(pkg)}", "SKIPPED", "нет go toolchain")
        record("gofmt -l .", "SKIPPED", "нет go toolchain")
    else:
        print(f"gates: go={go}")
        go_gates(go)

    for pkg in GO_SQLITE_PKGS:
        record(f"go test {pkg_path(pkg)}", "SKIPPED",
               "нужен modernc.org/sqlite, GOPROXY=off (зависимости не загружаю)")

    # Python-гейты запускаются всегда и проверяются по-настоящему.
    name = "python3 tests/smok.py"
    rc, out, skipped = run(name, [sys.executable, "tests/smok.py"], timeout=180)
    status, detail = (("SKIPPED", skipped) if skipped else classify_smok(rc, out))
    record(name, status, detail)

    # GATES_TESTS_DIR позволяет воспроизвести пустой набор и прогнать чужой
    # набор тестов, не переключая ветку и не меняя локальное дерево tests/.
    tests_dir = os.environ.get("GATES_TESTS_DIR", "tests")
    name = f"python3 -m unittest discover -s {tests_dir}"
    rc, out, skipped = run(name,
                           [sys.executable, "-m", "unittest", "discover", "-s", tests_dir],
                           timeout=600)
    status, detail = (("SKIPPED", skipped) if skipped else classify_unittest(rc, out))
    record(name, status, detail)

    counts = {s: sum(1 for _, st, _ in results if st == s)
              for s in ("PASS", "FAIL", "SKIPPED")}
    print(f"SKIPPED ({counts['SKIPPED']}):")
    for name, st, detail in results:
        if st == "SKIPPED":
            print(f"  - {name}: {detail}")
    print("SUMMARY: " + json.dumps({"pass": counts["PASS"], "fail": counts["FAIL"],
                                    "skipped": counts["SKIPPED"],
                                    "verdict": "RED" if failures else "GREEN_WITH_SKIPS"},
                                   ensure_ascii=False))
    if failures:
        print("FAILED GATES: " + ", ".join(failures), file=sys.stderr)
    return verdict_from(results)


if __name__ == "__main__":
    sys.exit(main())
