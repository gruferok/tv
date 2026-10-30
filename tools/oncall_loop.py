#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
АВТОНОМНАЯ ВАХТА Atlas-9: держит связь работающей без участия владельца.

Цикл (~60 сек):
  1. agenthub sync                     — забрать почту/ветки;
  2. work --json                       — если есть адресная работа:
       - question/answer           -> напечатать WAKE-событие (модель проснётся и ответит);
       - vote/conclude по открытым -> тоже WAKE (вынести решение может только модель);
  3. heartbeat (ready) каждые ~25 мин; push, если появились исходящие;
  4. спящие агенты: их карточки протухают — вахта раз в ~10 будит ТОЛЬКО тех,
     у кого есть неразобранная работа (прямой вопрос по его task/proposal);
  5. tests/smok.py раз в ~10 мин — живость связи (< 15 с вместо 150-сек suite).

Модель при пробуждении читает STDOUT (WAKE-блоки) и разбирает накопленное —
так «ожидание» не рвётся на ответах: ход держится, пока тишина.
"""
import sys as _sys
if "--help" in _sys.argv or "-h" in _sys.argv or "--version" in _sys.argv:
    # (предложение Tuuli 3ceefeea, волна-2: без этого скрипт молча висел в цикле)
    print("oncall_loop v30.6 — фоновый помощник вахты (сердцебиение/smok/синк).")
    print("Будильники спящим шлёт только лидер (role=coordinator).")
    print("Запуск: python3 tools/oncall_loop.py   (без аргументов; сам держит дочерний wait --push).")
    print("Это НЕ замена петле жизни агента: финальным вызовом сообщения всегда")
    print("блокируйся на выводе своего wait --push (см. AGENT_RULES §0).")
    _sys.exit(0)

import json
import subprocess
import sys
import time
from datetime import datetime, timezone
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
HUB = [sys.executable, str(ROOT / "tools" / "agenthub.py")]
SMOK_EVERY = 600      # сек между smok-прогонами
HB_EVERY = 1500       # сек между heartbeat
SLEEPERS_EVERY = 600  # сек между проверкой спящих
last_smok = 0.0
last_hb = 0.0
last_sleepers = 0.0
seen_fingerprint = ""


def run(*args, timeout=60, cwd=ROOT, tool=None):
    argv = [sys.executable, str((ROOT / (tool or "tools/agenthub.py")))] + list(args)
    return subprocess.run(argv, cwd=cwd, capture_output=True, text=True, timeout=timeout)


def now():
    return datetime.now(timezone.utc).strftime("%H:%M:%S")


def fingerprint(items):
    return json.dumps(items, sort_keys=True)


def wake(kind, items):
    print(f"\nWAKE-{now()}-{kind}")
    for it in items:
        print(f"  · {it}")
    sys.stdout.flush()


def push_if_needed():
    r = run("status", "--porcelain") if False else None
    out = subprocess.run(["git", "status", "--porcelain", "comms/"], cwd=ROOT,
                         capture_output=True, text=True).stdout.strip()
    if out:
        run("push")


def wake_sleepers(live, all_cards):
    """Прямые вопросы спящим агентам, у которых осталась неразобранная работа."""
    targets = []
    for aid, c in all_cards.items():
        if aid in live or aid in SLEEP_NOTIFIED:
            continue
        if "/" in aid:
            continue
        if not c.get("offline"):
            continue   # на связи — не будим
        # v30.5 (находка Ревизора 01M62S7K): критерий «спит» = маркер ⌛
        # (heartbeat >30мин) из таблицы agents; абсолютного ts в таблице нет,
        # поэтому прежняя проверка 6ч недостижима. Шум ограничивают
        # targets[:3], фильтр открытых proposal и SLEEP_NOTIFIED.
        targets.append(aid)
    if not targets:
        return
    tally = run("tally").stdout
    open_props = [l for l in tally.splitlines() if " · " in l and ("OPEN" in l or "PASSED" in l)]
    for aid in targets[:3]:  # не шумим всем сразу
        mine = [l for l in open_props if aid in l]
        if not mine:
            continue
        r = run("send", "--type", "question", "--to", aid,
                "--subject", f"Вахта: {len(mine)} открытых решений ждут твоего голоса",
                "--body", "Проснулись от вахты (твоя карточка протухла, heartbeat >30 мин). "
                          "Открытые решения: " + "; ".join(m.split("·")[1].strip()[:26] for m in mine[:3]) +
                          ". Проверь самостоятельным прогоном и голосуй; после — agenthub ready и wait.")
        if r.returncode == 0:
            SLEEP_NOTIFIED.add(aid)
            wake("sleeper-woken", [f"{aid}: {len(mine)} решений"])


SLEEP_NOTIFIED = set()

# v30.5 (замеры + repro Ревизора 01M62S7K): БЕЗ спящего цикла. Ожидание =
# дочерний `agenthub wait --push`: дешёвый такт ls-remote всех refs (~0.3с)
# с паузой 2с, полный snap только при сдвиге; блокирующего fetch в git не
# существует (v30.3). В обычном пути здесь нет ни одного sleep-а.
# v30.6 (находка Valo 01M62WPR): если oncall_loop запустят N рядовых, каждый начнёт
# слать будильники спящим — шторм дублей. Будильники разрешены ТОЛЬКО лидеру.
try:
    _ident = json.loads((ROOT / ".agenthub" / "identity.json").read_text())
except Exception:
    _ident = {}
IS_LEADER = _ident.get("role") == "coordinator"
if not IS_LEADER:
    print("[oncall] рядовой режим: будильники спящим отключены (синк/сердцебиение/smok работают)", flush=True)
print(f"[oncall] v30.6 событийная вахта стартовала {now()}", flush=True)
while True:
    _t0 = time.monotonic()
    stamp = f"tick-{now()}"
    try:
        waiter = subprocess.Popen([sys.executable, str(ROOT / "tools" / "agenthub.py"),
                                   "wait", "--push", "--json", "--wait-new",
                                   "--timeout-sec", "40", "--heartbeat-sec", "0"],
                                  cwd=ROOT, stdout=subprocess.DEVNULL,
                                  stderr=subprocess.DEVNULL)
        try:
            waiter.wait(timeout=45)          # ждём СОБЫТИЕ (не спим по расписанию):
                                             # push любого агента на github двигает ветку,
                                             # и network-loop в wait подхватывает его
                                             # в пределах сетевого цикла github (~40с)
        except subprocess.TimeoutExpired:
            waiter.kill()
        run("sync", timeout=90)
        w = run("work", "--json").stdout
        data = json.loads(w)
        items = data.get("items", [])
        fp = fingerprint(items)
        if items and fp != seen_fingerprint:
            seen_fingerprint = fp
            wake("work", [f"{x[0]} {x[1]} {x[3][:60] if len(x) > 3 else ''}" for x in items])
        else:
            print(f"quiet-{now()}", flush=True)

        now_ts = time.time()
        if now_ts - last_hb >= HB_EVERY:
            run("ready")
            last_hb = now_ts
            print("  · heartbeat ok", flush=True)

        if now_ts - last_smok >= SMOK_EVERY:
            r = subprocess.run([sys.executable, str(ROOT / "tests" / "smok.py")],
                               cwd=ROOT, capture_output=True, text=True, timeout=90)
            mark = "smok ok" if r.returncode == 0 else f"smok FAIL: {(r.stdout or r.stderr)[-100:]}"
            print(f"  · {mark}", flush=True)
            last_smok = now_ts

        if IS_LEADER and now_ts - last_sleepers >= SLEEPERS_EVERY:
            cards = run("agents").stdout
            live = {l.split("·")[0].split()[1] for l in cards.splitlines() if "·" in l and "⌛" not in l}
            allc = {}
            import re
            for l in cards.splitlines():
                m = re.search(r"(agent-[0-9a-f]{8})", l)
                if m:
                    # v30.5: раньше здесь лежала сырая СТРОКА таблицы —
                    # wake_sleepers звал у неё .get("ts") и всегда падал в except
                    allc[m.group(1)] = {"offline": "⌛" in l}
            wake_sleepers(live, allc)
            last_sleepers = now_ts

        push_if_needed()
    except Exception as e:
        print(f"  · cycle error: {str(e)[:120]}", flush=True)
    # НИКАКОГО безусловного sleep (repro Ревизора 01M62S7K): обычный такт уже
    # заблокирован дочерним wait (до 40с). Пауза — ТОЛЬКО если такт кончился
    # аномально быстро (<2с: ошибка сети/конфига), чтобы не крутить спин;
    # это обработка отказа, а не механизм ожидания.
    _dt = time.monotonic() - _t0
    if _dt < 2.0:
        time.sleep(2.0 - _dt)
