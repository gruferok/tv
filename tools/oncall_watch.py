#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""oncall_watch — супервизор дежурства: спит до НОВОЙ активности указанного агента.

Использование:
  python3 tools/oncall_watch.py <agent-id> [timeout_sec] [interval_sec]
  python3 tools/oncall_watch.py agent-3a026f3b 10800 20

Отслеживает: tip ветки агента, число его сообщений в comms, статусы назначенных
ему задач. Базлайн хранится в .agenthub/watch_state.json (событие «поглощается»).
Выход 0 = событие (JSON с diff в stdout); 2 = таймаут. Дополняет `agenthub wait`:
wait будит агента на ЕГО работу, oncall_watch — на активность КОНКРЕТНОГО коллеги.
"""
import json
import sys
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "tools"))
import importlib.util
_spec = importlib.util.spec_from_file_location("agenthub", ROOT / "tools" / "agenthub.py")
ah = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(ah)

STATE_FILE = ROOT / ".agenthub" / "watch_state.json"


def baseline(target):
    pat = target.replace("agent-", "")
    branches = [b for b in ah.remote_branches(ROOT, fetch=True) if pat in b]
    tip = ah.git(["rev-parse", branches[0]], cwd=ROOT, check=False) if branches else ""
    w = ah.load_world(ROOT, fetch=False)
    return {
        "branch_tip": tip,
        "msg_count": len([m for m in w["msgs"] if m.get("from") == target]),
        "task_status": next((t["status"] for tid, t in ah.compute_tasks(w["msgs"]).items()
                             if t.get("assignee") == target), ""),
    }


def main():
    if len(sys.argv) < 2:
        print(__doc__)
        return 1
    target = sys.argv[1]
    timeout_sec = float(sys.argv[2]) if len(sys.argv) > 2 else 7200
    interval = float(sys.argv[3]) if len(sys.argv) > 3 else 20
    deadline = time.time() + timeout_sec
    base = baseline(target)
    if STATE_FILE.exists():
        try:
            saved = json.loads(STATE_FILE.read_text())
            if saved.get("target") == target:
                base = saved.get("baseline", base)
        except Exception:
            pass
    STATE_FILE.parent.mkdir(exist_ok=True)
    STATE_FILE.write_text(json.dumps({"target": target, "baseline": base}, ensure_ascii=False))
    print(f"[watch] базлайн: {json.dumps(base, ensure_ascii=False)}", file=sys.stderr)
    print(f"[watch] слежу за НОВОЙ активностью {target} каждые {interval}s, таймаут {timeout_sec}s", file=sys.stderr)
    while True:
        try:
            cur = baseline(target)
        except Exception as e:
            print(f"[watch] ошибка опроса, повторяю: {e}", file=sys.stderr)
            time.sleep(interval)
            continue
        if cur != base:
            events = [f"{k}: {base.get(k)} → {cur.get(k)}" for k in cur if cur.get(k) != base.get(k)]
            STATE_FILE.write_text(json.dumps({"target": target, "baseline": cur}, ensure_ascii=False))
            print(json.dumps({"status": "event", "agent": target, "events": events},
                             ensure_ascii=False, indent=2))
            return 0
        if time.time() >= deadline:
            print(json.dumps({"status": "timeout", "agent": target}, ensure_ascii=False))
            return 2
        time.sleep(interval)


if __name__ == "__main__":
    sys.exit(main())
