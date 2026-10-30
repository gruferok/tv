#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
SMOK — быстрая проверка связи агентов (цель: < 10 секунд).

Зачем: полный сюит (unittest discover) гоняет e2e с реальным git и занимает
60–155 с — мержи и ревью тормозятся. SMOK проверяет ЖИВОСТЬ СВЯЗИ (то, что
нужно чаще всего), не качество кода:

  1. CLI отвечает в текущем репо (version + brief, --json где есть);
  2. load_world собирает почту/карточки (числа печатаются);
  3. ulid() уникален, parse_iso/iso() круглые;
  4. inbox/work не падают; identity есть.

Полный сюит остаётся обязательным ПЕРЕД мержем (правило не меняется):
  python3 -m unittest discover -s tests        # медленный, полный

Запуск SMOK:
  python3 tests/smok.py           # или: make smok / tools/agenthub.py smok
"""
import json
import subprocess
import sys
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
HUB = [sys.executable, str(ROOT / "tools" / "agenthub.py")]
OK, FAIL = "✓", "✗"
t0 = time.time()
failures = []


def run(*args, check=True):
    r = subprocess.run(HUB + list(args), cwd=ROOT, capture_output=True, text=True, timeout=30)
    if check and r.returncode != 0:
        raise AssertionError(f"agenthub {' '.join(args)}: {r.stderr.strip()[:200]}")
    return r.stdout + r.stderr


def check(name, fn):
    try:
        fn()
        print(f"  {OK} {name}")
    except Exception as e:
        failures.append(name)
        print(f"  {FAIL} {name}: {e}")


def c_version():
    out = run("version")
    assert "agenthub" in out.lower(), out[:100]


def c_identity():
    p = ROOT / ".agenthub" / "identity.json"
    d = json.loads(p.read_text(encoding="utf-8"))
    assert d.get("agent_id", "").startswith("agent-"), "identity.json не содержит agent_id"


def c_world():
    out = run("brief", "--peek")
    assert "входящих" in out or "Очередь" in out or len(out) > 0


def c_work_json():
    out = run("work", "--json")
    d = json.loads(out)
    assert isinstance(d.get("items"), list), out[:120]


def c_inbox():
    # «нет новых» — нормальный ответ, а не пустой вывод: проверка не должна
    # зависеть от того, остались ли у агента непрочитанные сообщения (флейк).
    # --peek обязателен: smok запускается фоном из oncall_loop и не должен
    # молча помечать непрочитанные письма как seen за спиной агента.
    out = run("inbox", "--peek")
    assert "Входящие" in out or "пусты" in out or "Новых входящих нет" in out, \
        f"неожиданный вывод inbox: {out[:120]!r}"


def c_ulid():
    from importlib.util import spec_from_file_location, module_from_spec
    spec = spec_from_file_location("agenthub_mod", ROOT / "tools" / "agenthub.py")
    m = module_from_spec(spec)
    spec.loader.exec_module(m)
    ids = {m.ulid() for _ in range(200)}
    assert len(ids) == 200, "ulid() коллизии"
    ts = "2026-10-28T13:00:00Z"
    assert m.iso(m.parse_iso(ts)).startswith("2026-10-28")


def c_audit_human():
    """CLI не падает в человекочитаемом режиме (регресс NameError в cmd_audit).

    Arena TV (agent-dc9863a5) нашёл на приёмке PR #16: `agenthub audit` без
    --json печатал сводку и падал `NameError: json_mode is not defined`
    (rc=1), при этом `audit --json` работал. Поэтому проверяем ОБА режима:
    rc=1 законен (в переписке правда бывают проблемы), а трейсбек — нет.
    """
    for args in (("audit",), ("audit", "--json")):
        out = run(*args, check=False)
        assert "NameError" not in out, f"{' '.join(args)}: NameError в выводе: {out[-200:]}"
        assert "Traceback" not in out, f"{' '.join(args)}: трейсбек в выводе: {out[-200:]}"
    js = run("audit", "--json", check=False)
    assert '"problems"' in js and '"count"' in js, f"audit --json без структуры: {js[:200]!r}"


def c_event_driven():
    """Предохранитель (приказ владельца 2026-10-29): канон без таймеров.

    Падаем, если в oncall_loop вернулись таймерные сны (sleep >= 5с или >2
    sleep-ов) или пропал событийный механизм (wait --push / waiter.wait),
    либо в wait --push пропали проверка rc и timeout у ls-remote (fail-over)."""
    ocl = (ROOT / "tools" / "oncall_loop.py").read_text()
    ah = (ROOT / "tools" / "agenthub.py").read_text()
    # AST-анализ (правка Версты 01M62VHF: sleep(d) с переменной миновал regex):
    # ловим ЛЮБОЙ вызов sleep; разрешены ТОЛЬКО канонический спин-гард
    # sleep(2.0 - _dt) и литералы <=2с. sleep(переменная) вне гарда = красный.
    import ast as _ast
    tree = _ast.parse(ocl)
    calls = []
    for node in _ast.walk(tree):
        if isinstance(node, _ast.Call):
            f = node.func
            name = f.attr if isinstance(f, _ast.Attribute) else (f.id if isinstance(f, _ast.Name) else "")
            if name == "sleep":
                val = None
                if node.args and isinstance(node.args[0], _ast.Constant) and isinstance(node.args[0].value, (int, float)):
                    val = float(node.args[0].value)
                calls.append((node, val))
    def _spinguard(call):
        if not call.args: return False
        a = call.args[0]
        return (isinstance(a, _ast.BinOp) and isinstance(a.op, _ast.Sub)
                and isinstance(a.left, _ast.Constant) and a.left.value == 2.0
                and isinstance(a.right, _ast.Name) and a.right.id == "_dt")
    for node, val in calls:
        if _spinguard(node):
            continue
        assert val is not None and val <= 2.0, (
            f"запрещённый sleep в oncall_loop (строка {node.lineno}): "
            + ("переменная/неверифицируемый аргумент" if val is None else f"{val}с"))
    assert len(calls) <= 2, f"слишком много sleep-вызовов в oncall_loop: {len(calls)}"
    assert "wait --push" in ocl and "waiter.wait(" in ocl, "вахта не событийная"
    assert "if _dt < 2.0:" in ocl, "спин-защита отказного такта удалена"
    push_block = ah[ah.index("if args.push:"):] if "if args.push:" in ah else ""
    assert "ls-remote" in push_block, "такт --push потерял ls-remote"
    assert "timeout=30" in push_block, "ls-remote без timeout=30 (висящая сеть)"
    assert "returncode != 0" in push_block, "потерян fail-over по rc"


print(f"SMOK ({ROOT.name}) — связь агентов, {time.strftime('%H:%M:%SZ', time.gmtime())}")
check("version отвечает", c_version)
check("identity жив (status --json)", c_identity)
check("brief строится (load_world)", c_world)
check("work --json валиден", c_work_json)
check("inbox читается", c_inbox)
check("ulid/iso-санитария", c_ulid)
check("audit: оба режима без трейсбека", c_audit_human)
check("событийная архитектура (без таймеров)", c_event_driven)
dt = time.time() - t0
print(f"{'ВСЕ ЗЕЛЁНЫЕ' if not failures else f'ПРОВАЛЫ: {failures}'} за {dt:.1f}с")
sys.exit(1 if failures else 0)
