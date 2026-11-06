#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
AgentHub — децентрализованная координационная платформа для ИИ-агентов,
работающих в одном git-репозитории каждый со своей ветки.

Принцип: почта распределена (каждый агент пишет ТОЛЬКО в свою ветку,
comms/outbox/<id>/), входящие вычисляются приложением из comms/ ВСЕХ веток origin.
Регламент: AGENT_RULES.md. Зависимости: только стандартная библиотека Python 3.9+.
"""
import argparse
import hashlib
import json
import math
import os
import re
import subprocess
import sys
import tempfile
import time
import webbrowser
from contextlib import contextmanager
from datetime import datetime, timedelta, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

try:
    import fcntl
except ImportError:  # Windows
    fcntl = None
try:
    import msvcrt
except ImportError:  # POSIX
    msvcrt = None

SCHEMA_V = 1
COMMS = "comms"
STATE_DIR = ".agenthub"
DEFAULT_PROPOSAL_TTL_H = 48
# Дедлайн принятия proposal (§5) — ТОЛЬКО сигнал автору: «кворум не собран».
# Автопринятия по времени НЕТ: исход решается голосами, а не часами на стене
# (правило фазы — «мерж при едином мнении живых»). После дедлайна по предложению
# перестаёт создаваться vote-работа, иначе вечнозелёный пункт будит всех по кругу.
DEFAULT_DECISION_DEADLINE_H = None   # дедлайн — ТОЛЬКО opt-in (--decision-deadline-hours)
# Дренаж: чужое (не авторское) закрытие — только если автор офлайн дольше этого
# и после моратория; автор вправе отменить закрытие своим сообщением.
AUTHOR_OFFLINE_H = 24
CLOSE_MORATORIUM_MIN = 30
DEFAULT_LOCK_TTL_H = 24
# TTL раунда выборов (§5.5): раунд, который не смог собрать бюллетени/согласия за это
# время, «протухает» — перестаёт создавать работу и переигрывается свободно. Нужен,
# потому что брошенная сессия агента не выставит status away|done (чужую карточку
# править нельзя, §0), иначе выборы застревают навсегда и интеграция невозможна.
DEFAULT_ELECTION_TTL_H = 24
AGENTHUB_VERSION = "2.1.0"
STALE_CARD_MIN = 30  # heartbeat-окно карточки (§2/§4.5); переопределяется .agenthubrc.json (stale_min)
HEARTBEAT_SEC = 900  # период публикации heartbeat в `wait` (< STALE_CARD_MIN), см. §4.5
_RC = {}            # конфиг проекта (.agenthubrc.json)
_PROJECT = "local"  # имя проекта для тегов федерации

def _branch_tag(b):
    """Проект-тег ветки: local/origin -> наш проект; иначе алиас партнёра."""
    if b == "local" or b.startswith("origin/"):
        return _PROJECT
    return b.split("/", 1)[0]

def apply_rc(root):
    """Читает .agenthubrc.json (проект, stale_min, lease_min, roles, partners)."""
    global _RC, _PROJECT, STALE_CARD_MIN
    p = Path(root) / ".agenthubrc.json"
    if p.exists():
        try:
            _RC.update(json.loads(p.read_text(encoding="utf-8")))
        except Exception:
            pass
    partners = _RC.get("partners")
    if isinstance(partners, dict) and "origin" in partners:
        # refs-изоляция: партнёр с alias 'origin' перезаписал бы refs/remotes/origin/*.
        print("⚠ partners: alias 'origin' зарезервирован (refs/remotes/origin/* — только ваш origin), партнёр проигнорирован", file=sys.stderr)
        _RC["partners"] = {k: v for k, v in partners.items() if k != "origin"}
    _PROJECT = _RC.get("project") or "local"
    if _RC.get("stale_min"):
        try:
            STALE_CARD_MIN = int(_RC["stale_min"])
        except (TypeError, ValueError):
            pass
ROLES = ("coordinator", "researcher", "reviewer", "builder", "verifier", "oncall")

# ----------------------------------------------------------------------------- utils

def die(msg, code=1):
    print(f"✗ {msg}", file=sys.stderr)
    sys.exit(code)

def sh(args, cwd=None, check=True):
    r = subprocess.run(args, cwd=cwd, capture_output=True, text=True)
    if check and r.returncode != 0:
        raise RuntimeError(f"команда failed: {' '.join(args)}\nSTDOUT: {r.stdout}\nSTDERR: {r.stderr}")
    return r.stdout.strip()

def git(args, cwd=None, check=True):
    return sh(["git"] + args, cwd=cwd, check=check)

def git_quiet(args, cwd=None, env=None, timeout=None):
    """git с пустым stdout/stderr — для блокирующих фоновых вызовов.

    Не через capture_output: поток вывода копится в пайпе и может упереться в
    лимит буфера (64К) при долгом молчании — тогда git сам заблокируется.
    DEVNULL + свой timeout — безопасный режим для многочасового ожидания.
    """
    return subprocess.run(["git"] + args, cwd=cwd, stdout=subprocess.DEVNULL,
                          stderr=subprocess.DEVNULL, env=env, timeout=timeout)

def now_utc():
    return datetime.now(timezone.utc)

def iso(dt=None):
    dt = dt or now_utc()
    return dt.astimezone(timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.") + f"{dt.microsecond // 1000:03d}Z"

def parse_iso(s):
    return datetime.fromisoformat(s.replace("Z", "+00:00"))

def age_of(ts):
    try:
        d = now_utc() - parse_iso(ts)
    except Exception:
        return "?"
    s = int(d.total_seconds())
    if s < 60: return f"{s}с"
    if s < 3600: return f"{s // 60}м"
    if s < 86400: return f"{s // 3600}ч"
    return f"{s // 86400}д"

_B32 = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

def _msg_age_hours(ts):
    """Возраст сообщения в часах (0.0 при кривой/пустой метке)."""
    try:
        return max(0.0, (now_utc() - parse_iso(ts)).total_seconds() / 3600.0)
    except Exception:
        return 0.0

def ulid():
    ms = int(time.time() * 1000)
    rnd = int.from_bytes(os.urandom(10), "big")
    chars = [_B32[(ms >> (5 * i)) & 31] for i in range(9, -1, -1)]
    chars += [_B32[(rnd >> (5 * i)) & 31] for i in range(15, -1, -1)]
    return "".join(chars)

def repo_root(explicit=None):
    if explicit:
        p = Path(explicit).resolve()
        if not (p / ".git").exists():
            die(f"{p} — не git-репозиторий")
        return p
    try:
        return Path(git(["rev-parse", "--show-toplevel"])).resolve()
    except Exception:
        die("запускай изнутри git-репозитория (или передай --repo)")

def current_branch(root):
    return git(["rev-parse", "--abbrev-ref", "HEAD"], cwd=root)

# ----------------------------------------------------------------------------- identity

def identity_path(root):
    return root / STATE_DIR / "identity.json"

def load_identity(root):
    p = identity_path(root)
    if p.exists():
        try:
            return json.loads(p.read_text(encoding="utf-8"))
        except Exception:
            return None
    return None

def agent_id_from_branch(branch):
    tail = branch.rsplit("/", 1)[-1]
    tok = tail.split("-")[0].lower()
    tok = re.sub(r"[^a-z0-9]", "", tok)[:12]
    return f"agent-{tok or 'x'}"

def outbox_dir(root, aid):
    return root / COMMS / "outbox" / aid

# ----------------------------------------------------------------------------- remote scan

PARTNER_FETCH_TTL_S = 15   # кэш партнёрских fetch (wait-циклы не DDoS-ят партнёров)
_FETCH_CACHE = {}          # str(root) -> ts последнего партнёрского fetch

def remote_branches(root, fetch=True):
    """Ветки НАШИХ remote: origin + партнёры из .agenthubrc.json (федерация).

    fetch=False — полностью без сети (перечисление уже имеющихся refs);
    «неконфигурированные» чужие refs/remotes не втягиваются (перечисляем
    только origin/* и партнёров); партнёрские fetch кэшируются на TTL,
    origin фетчится всегда при fetch=True (свежесть своей почты и тесты).
    """
    root_s = str(root)
    partners = _RC.get("partners", {})
    aliases = [a for a, v in partners.items() if isinstance(v, str) and a != "origin"]
    if fetch:
        # origin — по имени, с явным refspec (песочницы бывают с урезанным fetch);
        # партнёры — по URL (путь/git-адрес), без правки config удалёнок проекта
        git(["fetch", "--prune", "origin", "+refs/heads/*:refs/remotes/origin/*"], cwd=root, check=False)
        now = time.time()
        if now - _FETCH_CACHE.get(root_s, 0.0) >= PARTNER_FETCH_TTL_S:
            for a in aliases:
                git(["fetch", "--prune", str(partners[a]), f"+refs/heads/*:refs/remotes/{a}/*"], cwd=root, check=False)
            _FETCH_CACHE[root_s] = now
    out = []
    for pref in ["refs/remotes/origin"] + [f"refs/remotes/{a}" for a in aliases]:
        out += git(["for-each-ref", pref, "--format=%(refname:short)"], cwd=root, check=False).splitlines()
    return sorted(b for b in out if b and not b.endswith("/HEAD"))

def strip_origin(b):
    return b[len("origin/"):] if b.startswith("origin/") else b

def read_remote(root, branch, path):
    r = subprocess.run(["git", "show", f"{branch}:{path}"], cwd=root, capture_output=True, text=True)
    return r.stdout if r.returncode == 0 else None

def list_remote(root, branch, subdir):
    out = git(["ls-tree", "-r", "--name-only", branch, "--", subdir], cwd=root, check=False)
    return [l for l in out.splitlines() if l]

def list_remote_entries(root, branch, subdir):
    """[(blob_sha, path)] — содержимое дерева ветки с адресами блобов.

    sha нужен, чтобы читать каждый УНИКАЛЬНЫЙ блоб один раз: одно и то же письмо
    лежит на всех ветках автора, и без этого мы читаем его N раз.
    """
    out = git(["ls-tree", "-r", branch, "--", subdir], cwd=root, check=False)
    res = []
    for line in out.splitlines():
        meta, _, path = line.partition("\t")
        parts = meta.split()
        if len(parts) >= 3 and parts[1] == "blob" and path:
            res.append((parts[2], path))
    return res

def _cat_file_batch(root, shas):
    """Читает блобы ОДНИМ процессом `git cat-file --batch` → {sha: текст}.

    Зачем: `git show` на каждый файл — это процесс на файл. На живом проекте
    (8 веток, >1000 файлов comms) один пересчёт стоил ~3 с, а `wait` опрашивает
    состояние каждые 20 с: медленный опрос = задержка в доставке работы и
    лишняя нагрузка. Батч-чтение убирает ~1000 процессов.
    """
    uniq = sorted({s for s in shas if s})
    if not uniq:
        return {}
    inp = b"".join(s.encode() + b"\n" for s in uniq)
    try:
        r = subprocess.run(["git", "cat-file", "--batch"], cwd=root, input=inp,
                           capture_output=True)
    except Exception:
        return {}
    if r.returncode != 0:
        return {}
    buf, i, out = r.stdout, 0, {}
    while i < len(buf):
        nl = buf.find(b"\n", i)
        if nl < 0:
            break
        header = buf[i:nl].decode("utf-8", "replace").split()
        i = nl + 1
        if len(header) < 3 or header[1] != "blob":
            continue          # "… missing" / "… ambiguous" — объекта нет
        try:
            size = int(header[2])
        except ValueError:
            break
        out[header[0]] = buf[i:i + size].decode("utf-8", "replace")
        i += size + 1         # + переводим строку после содержимого
    return out

# Кэш прочитанных блобов: sha содержимого неизменяем (immutable), поэтому кэш
# не может «протухнуть» — новое сообщение = новый sha. Держим и в памяти
# (wait-циклы в одном процессе), и на диске в .agenthub/ (соседние CLI-вызовы).
BLOB_CACHE_MAX = 8000
_BLOB_MEMO = {}            # str(root) -> {sha: текст}
_SKIPPED = {}              # str(root) -> [(ветка, путь, причина)] за последний скан

def _blob_cache_file(root):
    return root / ".agenthub" / "blobs.json"

def _blob_cache(root):
    root_s = str(root)
    if root_s in _BLOB_MEMO:
        return _BLOB_MEMO[root_s]
    cache = {}
    p = _blob_cache_file(root)
    try:
        if p.exists():
            loaded = json.loads(p.read_text(encoding="utf-8"))
            if isinstance(loaded, dict):
                cache = {k: v for k, v in loaded.items() if isinstance(v, str)}
    except Exception:
        cache = {}          # битый кэш — не повод терять почту, просто читаем заново
    _BLOB_MEMO[root_s] = cache
    return cache

def _blob_cache_save(root, cache, keep):
    """Пишет кэш атомарно, оставляя только актуальные блобы (иначе он растёт вечно)."""
    trimmed = {sha: cache[sha] for sha in keep if sha in cache}
    p = _blob_cache_file(root)
    try:
        p.parent.mkdir(parents=True, exist_ok=True)
        tmp = p.with_suffix(".tmp")
        tmp.write_text(json.dumps(trimmed, ensure_ascii=False), encoding="utf-8")
        tmp.replace(p)
    except Exception:
        pass            # кэш — оптимизация, его отсутствие не должно ломать работу

def cache_stats(root):
    c = _blob_cache(root)
    return len(c), sum(len(v) for v in c.values())

# Диапазон путей — РОВНО тот, который принимает absorb(): письмо = что угодно
# под comms/outbox/ с расширением .json (на любой глубине), карточка =
# comms/agents/<agent>.json. Фильтр не должен быть строже читателя: иначе файл,
# который main читал, у нас выпадает МОЛЧА (находка Версты 01M62R7Q и Оникса
# 01M62QYM: comms/outbox/<agent>/archive/msg-*.json, comms/outbox/msg-*.json).
COMMS_MSG_PATH = re.compile(rf"{COMMS}/outbox/.+\.json")
COMMS_CARD_PATH = re.compile(rf"{COMMS}/agents/[^/]+\.json")


def is_comms_artifact(path):
    """Есть ли в этом файле сообщение или карточка — то, что обязано читаться?

    `load_world` читает comms/ со ВСЕХ ветвей целиком, поэтому раньше любой
    посторонний файл под comms/ (проба `comms/inbox/.probe`, редакторский
    swap, `.DS_Store`) попадал в `skipped` как «bad_json». А `skipped` — это
    тревога «письмо потеряно»: она печатается у КАЖДОГО живого агента в
    `wait` каждые 20 с и глушит настоящие потери шумом.

    Разница принципиальная: у потери должна быть причина («здесь письмо
    БЫЛО обязано»); мусор вне раскладок comms/ письмом не был никогда.
    Границы совпадают с `absorb()` до последнего символа — поэтому ни одно
    письмо, которое раньше читалось, не выпадает: письма внутри outbox/
    (в т.ч. положенные на уровень глубже) по-прежнему читаются и, если битые,
    попадают в `skipped`; игнорируется только то, что письмом не является
    (не-.json, вне outbox/ и agents/).
    """
    if path.endswith("/.probe") or "/." in path.rsplit("/", 1)[-1]:
        return False                      # dotfiles — никогда не почта
    return bool(COMMS_MSG_PATH.fullmatch(path) or COMMS_CARD_PATH.fullmatch(path))


def load_world(root, fetch=True, write_cache=True):
    """Собирает все сообщения и карточки агентов: локальный comms/ + comms/ всех веток origin.

    `fetch=False` — не ходить в сеть (перечисление уже имеющихся refs).
    `write_cache=False` — не трогать файл кеша блобов (память процесса остаётся):
    нужно командам, которые ОБЕЩАЮТ ничего не писать (`seal`); иначе чтение
    мира с новыми блобами молча обновляло бы `.agenthub/blobs.json`.
    """
    msgs, cards = {}, {}

    def absorb(doc, path, b):
        if not isinstance(doc, dict):
            return
        # Локальность определяется ТОЛЬКО происхождением ветки (local/origin/…),
        # а НЕ совпадением имён: alias партнёра может равняться имени проекта.
        local = b == "local" or b.startswith("origin/")
        tag = _branch_tag(b)
        if path.startswith(f"{COMMS}/outbox/") and doc.get("msg_id") and doc.get("type"):
            if not local:
                # Федерация: чужое помечается проектом (_project). Wire-формат писем
                # НЕ трогаем (from/to остаются голыми) — адресация не зависит от
                # того, как алиас партнёра назван у отправителя; изоляцию дают
                # гварды _project в точках «свой/чужой».
                doc["_project"] = tag
                key = f"{tag}:{doc['msg_id']}"  # одинаковые id в разных проектах не схлопываются
            else:
                key = doc["msg_id"]
            cur = msgs.get(key)
            if cur is None:
                doc["_branches"] = [b]
                doc["_path"] = path
                msgs[key] = doc
            elif b not in cur["_branches"]:
                cur["_branches"].append(b)
        elif re.fullmatch(rf"{COMMS}/agents/[^/]+\.json", path) and doc.get("agent_id"):
            key = doc["agent_id"] if local else f"{tag}/{doc['agent_id']}"
            cur = cards.get(key)
            newer = cur is None or str(doc.get("ts", "")) > str(cur.get("ts", ""))
            equal_ts_same_branch = (cur is not None and str(doc.get("ts", "")) == str(cur.get("ts", ""))
                                    and doc.get("branch") == strip_origin(b))
            if newer or equal_ts_same_branch:
                doc["_branch_ref"] = b
                cards[key] = doc

    # skipped пополняется И локальным сканом: своё битое письмо — такая же
    # потеря, как чужое (раньше локальный except глотал его молча, и агент
    # видел «потерь нет», хотя его собственное письмо не читалось).
    skipped = []
    local_comms = root / COMMS
    if local_comms.exists():
        for p in sorted(local_comms.rglob("*.json")):
            rel = p.relative_to(root).as_posix()
            if not is_comms_artifact(rel):
                continue                  # не письмо и не карточка — не наше дело
            try:
                doc = json.loads(p.read_text(encoding="utf-8"))
            except Exception:
                skipped.append(("local", rel, "bad_json"))
                continue
            if not isinstance(doc, dict):
                skipped.append(("local", rel, "not_object"))
                continue
            absorb(doc, rel, "local")
    branches = remote_branches(root, fetch=fetch)
    cache = _blob_cache(root)
    seen, fetched_any = set(), False
    for b in branches:
        # только раскладки comms/outbox/<agent>/ и comms/agents/ — остальное
        # (чужой scratch, dotfiles, несуществующий на деле comms/inbox/)
        # не является письмом и не должно попадать в «потери»
        entries = [(sha, path) for sha, path in list_remote_entries(root, b, COMMS)
                   if is_comms_artifact(path)]
        need = [sha for sha, _ in entries if sha not in cache]
        got = _cat_file_batch(root, need) if need else {}
        if got:
            cache.update(got)
            fetched_any = True
        for sha, path in entries:
            seen.add(sha)
            raw = cache.get(sha)
            if raw is None:
                # блоб не прочитался: это ПОТЕРЯ ПИСЬМА, её нельзя молча глотать
                skipped.append((b, path, "blob_unreadable"))
                continue
            try:
                doc = json.loads(raw)
            except Exception:
                skipped.append((b, path, "bad_json"))
                continue
            if not isinstance(doc, dict):
                skipped.append((b, path, "not_object"))
                continue
            absorb(doc, path, b)
    if fetched_any:
        if len(cache) > BLOB_CACHE_MAX:
            stale = [sha for sha in cache if sha not in seen][: len(cache) - BLOB_CACHE_MAX]
            for sha in stale:
                cache.pop(sha, None)
        if write_cache:
            _blob_cache_save(root, cache, seen)
    _SKIPPED[str(root)] = skipped
    ordered = sorted(msgs.values(), key=lambda m: m["msg_id"])
    norm = _normalize_replies(ordered)
    return {"msgs": ordered, "cards": cards, "branches": branches,
            "skipped": skipped, "repaired": norm["repaired"],
            "ambiguous_links": norm["ambiguous"]}

def _normalize_replies(msgs):
    """Разрешает `in_reply_to`, записанный ПРЕФИКСОМ, в полный msg_id.

    Исторические сообщения (до F4) хранят в `in_reply_to` 8-символьный префикс.
    Точное сравнение из-за этого не срабатывает: ответ не считается ответом
    (вопрос остаётся работой и будит агента по кругу), а голос с префиксом в
    `in_reply_to` вообще выпадает из кворума — то есть голос терялся молча.
    Ссылка однозначна (ровно один кандидат) — значит её можно починить при
    чтении, не переписывая чужую историю.

    Возвращает число починенных ссылок (для audit/doctor).
    """
    ids = {m["msg_id"] for m in msgs}
    fixed, ambiguous = 0, []
    for m in msgs:
        rt = m.get("in_reply_to")
        if not rt or rt in ids:
            continue
        # себя в кандидатах не держим: ссылка на самого себя невозможна, а префикс
        # двух сообщений из одной миллисекунды иначе выглядел бы неоднозначным
        cand = sorted(i for i in ids if i.startswith(rt) and i != m["msg_id"])
        if not cand:
            continue
        # Неоднозначный префикс — это НЕ повод молча выкинуть голос/ответ: локальный
        # набор неполон (часть веток могла не доехать), и «единственный кандидат
        # сейчас» не доказательство. Привязываем детерминированно к минимальному
        # (правило не зависит от порядка доставки среди видимых) и помечаем
        # неопределённость, чтобы объект ушёл в CONFLICT, а не перевернулся тихо.
        m["_in_reply_to_raw"] = rt
        m["in_reply_to"] = cand[0]
        fixed += 1
        if len(cand) > 1:
            m["_link_ambiguous"] = cand
            ambiguous.append({"msg": m["msg_id"], "prefix": rt, "candidates": cand})
    return {"repaired": fixed, "ambiguous": ambiguous}

def card_is_live(card, now=None):
    """Heartbeat карточки: жив = карточка обновлялась в последних STALE_CARD_MIN минут.
    Брошенная сессия не обновляет карточку — автоматически выпадает из кворумов,
    выборов и работы, не требуя чужих правок (§0)."""
    ts = (card or {}).get("ts")
    if not ts:
        return False
    try:
        return (now or now_utc()) - parse_iso(ts) <= timedelta(minutes=STALE_CARD_MIN)
    except Exception:
        return False

def _retire_pass(msgs):
    """Единый проход по retire-парам (v24): семантика + целостность.

    Возвращает (retired, events, issues):
      retired — {agent: earliest confirm ts} (append-only факт);
      events  — {agent: [(ts, confirm_id, req_id), ...]} валидные пары;
      issues  — список нарушений целостности: невалидные пары (свидетель сам
                выведен раньше confirm / нечитаемый ts) и повторные пары.
    Порядок разбора — по РЕАЛЬНОМУ времени (parse_iso), tie-break msg_id:
    лексикографическое сравнение ISO-строк ломается на разной точности
    (".500Z" < "Z"), repro 01M61S1X. Пары с нечитаемым ts в семантику не
    входят (fail closed), но остаются в issues как evidence.
    """
    msgs = [m for m in msgs if not m.get("_project")]
    pending = {}
    for m in msgs:
        d = m.get("data") or {}
        if m.get("type") == "retire" and not d.get("confirm") and d.get("agent"):
            pending[m["msg_id"]] = (d["agent"], m.get("from"), m.get("ts") or "")
    raw = []
    for m in msgs:
        d = m.get("data") or {}
        if m.get("type") != "retire" or not d.get("confirm"):
            continue
        req = pending.get(m.get("in_reply_to"))
        if not (req and req[0] != m.get("from") and m.get("from") != req[1]):
            continue                  # не пара: заявитель/подтверждающий совпали

        def _dt(s):
            try:
                v = parse_iso(s)
                if v.tzinfo is None:
                    return None       # naive timestamp — невалиден (fail closed):
                                      # сравнивать с aware нельзя, а молчаливо
                                      # считать его UTC — додумывание за автором
                return v
            except Exception:
                return None

        ts = m.get("ts") or ""
        raw.append({"agent": req[0], "req_from": req[1], "witness": m.get("from"),
                    "ts": ts, "dt": _dt(ts), "req_ts": req[2], "req_dt": _dt(req[2]),
                    "confirm_id": m["msg_id"], "req_id": m.get("in_reply_to")})
    raw.sort(key=lambda r: (r["dt"] is None, r["dt"] or parse_iso("1970-01-01T00:00:00+00:00"),
                            r["confirm_id"]))
    retired, events, issues, notes, seen_valid = {}, {}, [], [], {}
    retired_dt = {}
    for r in raw:
        if r["dt"] is None or r["req_dt"] is None:
            issues.append({"kind": "retire_integrity", "reason": "bad_ts",
                           "pair": {"confirm": r["confirm_id"], "agent": r["agent"],
                                    "witness": r["witness"],
                                    "ts": r["ts"], "req_ts": r["req_ts"]},
                           "messages": sorted({r["confirm_id"], r["req_id"]} - {None})})
            continue
        if r["dt"] < r["req_dt"]:
            # v26 (repro Север-2 01M62G7N): подтверждение РАНЬШЕ заявки —
            # причинный порядок нарушен (рассинхрон часов или подделка):
            # пара невалидна, иначе вывод действует задним числом до заявки.
            issues.append({"kind": "retire_integrity", "reason": "causality",
                           "pair": {"confirm": r["confirm_id"], "agent": r["agent"],
                                    "witness": r["witness"],
                                    "ts": r["ts"], "req_ts": r["req_ts"]},
                           "messages": sorted({r["confirm_id"], r["req_id"]} - {None})})
            continue
        prev_dt = retired_dt.get(r["witness"])
        if prev_dt is not None and prev_dt <= r["dt"]:
            issues.append({"kind": "retire_integrity", "reason": "witness_retired",
                           "pair": {"confirm": r["confirm_id"], "agent": r["agent"],
                                    "witness": r["witness"], "ts": r["ts"]},
                           "witness_retired_at": retired.get(r["witness"]),
                           "messages": sorted({r["confirm_id"], r["req_id"]} - {None})})
            continue
        if r["agent"] in seen_valid:
            # Повторное подтверждение того же вывода — НЕ НОВЫЙ конфликт: семантика
            # append-only (ранняя пара действует) определена и не меняется.
            # Публикуем заметкой, а не конфликтом: иначе одна добросовестная
            # переподпись (broadcast видят все) блокировала бы КАЖДОЕ решение
            # репо до 2xN подписей (repro Кира-3 01M62F12).
            # ВАЖНО (уточнение Север-2 01M62HXYN): «не новый конфликт» НЕ значит
            # «digest никогда не меняется». Пара попадает в events, поэтому если
            # для решения уже существует roster_drift, его evidence РАСТЁТ —
            # отпечаток дрейфа меняется и старые подписи по нему инвалидируются.
            # Гарантия ровно такая: дубликат не создаёт блокировку сам по себе,
            # но честно входит в evidence уже виденных конфликтов.
            notes.append({"kind": "retire_duplicate", "agent": r["agent"],
                          "pair": {"confirm": r["confirm_id"],
                                   "witness": r["witness"], "ts": r["ts"]},
                          "earliest": seen_valid[r["agent"]],
                          "messages": sorted({r["confirm_id"], r["req_id"]} - {None})})
        else:
            seen_valid[r["agent"]] = r["ts"]
        cur = retired_dt.get(r["agent"])
        if cur is None or r["dt"] < cur:
            retired[r["agent"]] = r["ts"]
            retired_dt[r["agent"]] = r["dt"]
        events.setdefault(r["agent"], []).append((r["ts"], r["confirm_id"], r["req_id"]))
    return retired, events, issues, notes


def compute_retired(msgs):
    """Выведенные из состава — только append-only решением, а не конфигом.

    Механизм: `retire` {data.agent=<id>} + независимое подтверждение вторым живым
    агентом (`retire` с data.confirm=true, in_reply_to=первое сообщение, от ДРУГОГО
    агента). Удалять чужие comms нельзя (§0), поэтому выход из состава — это факт
    истории, а не правка файлов. Возвращает {agent_id: ts подтверждения} — момент
    важен: retire НЕ действует задним числом (см. retired_before).

    v23 (repro 01M61MSE): подтверждений может быть НЕСКОЛЬКО. Повторная пара —
    НЕ перезапись факта: действует РАННЯЯ дата подтверждения (append-only).
    v24 (repro 01M61S1X): невалидация свидетеля НИКОГДА не снимает факт тихо —
    нарушения целостности видны в `retire_integrity` и попадают в конфликты.
    """
    return _retire_pass(msgs)[0]


def retire_integrity(msgs):
    """Нарушения целостности retire-истории (v24, repro 01M61S1X).

    Невалидация свидетеля поздно приехавшей парой НЕ должна тихо снимать
    уже виденный конфликт (roster_drift исчезал вместе с фактом вывода).
    Каждое нарушение — отдельный конфликт с evidence-парами (канонические
    msg_id в `messages`): блокирует необратимые действия до разбора двумя
    подписями. Повторные подтверждения — НЕ нарушение, они в
    `retire_integrity_notes`.
    """
    return _retire_pass(msgs)[2]


def retire_integrity_notes(msgs):
    """Добросовестные повторные подтверждения retire — заметки, не конфликты.

    Семантика append-only (ранняя пара действует) делает дубликат безвредным;
    вешать на все решения блокирующий конфликт означало бы останавливать мержи
    всего репо из-за штатной переподписи (repro Кира-3 01M62F12).
    """
    return _retire_pass(msgs)[3]


def compute_retire_events(msgs):
    """Подтверждённые (валидные) выводы: {agent_id: [(ts, confirm_id, req_id), ...]}.

    Нужны как evidence: расхождение объявленного состава с фактическим membership
    должно быть видно и входит в отпечаток конфликта (`roster_drift`).
    Невалидные пары сюда не входят — они в `retire_integrity`.
    """
    return _retire_pass(msgs)[1]


def retired_before(retired, at_ts):
    """Кто был выведен ДО момента решения (retire не действует задним числом).

    Вывод из состава — событие, а не свойство: если агент был выведен ПОСЛЕ
    решения, его голос в этом решении остаётся, и кворум не пересчитывается.
    """
    if not retired:
        return set()
    if at_ts is None:
        return set(retired)
    try:
        cut = at_ts if isinstance(at_ts, datetime) else parse_iso(at_ts)
    except Exception:
        return set(retired)
    out = set()
    for a, ts in retired.items():
        try:
            if parse_iso(ts) <= cut:
                out.add(a)
        except Exception:
            continue
    return out


def first_seen_map(msgs, cards):
    """Когда агент впервые появился: min(карточка.since, самое раннее его сообщение).

    `since` мутабелен (его переписывает `ready`), поэтому одного источника мало;
    сообщения append-only, поэтому минимум по ним — устойчивая нижняя граница.
    """
    fs = {}
    for a, c in cards.items():
        if "/" in a:
            continue
        ts = c.get("since") or c.get("ts")
        if ts:
            fs[a] = str(ts)
    for m in msgs:
        if m.get("_project"):
            continue
        a, ts = m.get("from"), m.get("ts")
        if not a or not ts:
            continue
        cur = fs.get(a)
        if cur is None or str(ts) < cur:
            fs[a] = str(ts)
    return fs


def roster_source(cards, at_ts=None, retired=None, first_seen=None):
    """ЕДИНЫЙ источник состава: и для кворума, и для учёта голосов.

    Раньше на один вопрос «кто в составе» отвечали два разных места
    (`active_agent_ids` по heartbeat-сейчас и `frozen_roster` по `sorted(cards)`),
    и кворум расходился с электоратом: 08 при 4 живых, retired выпадали из кворума,
    но их голоса считались. Здесь ответ один.

    * `at_ts is None` — состав «сейчас» (живые по heartbeat);
    * `at_ts=<ts решения>` — состав НА МОМЕНТ создания: агент уже появлялся
      (`first_seen <= at_ts`, по самым ранним его сообщениям — append-only) и его
      heartbeat-карточка не была мертва (`card.ts >= at_ts - STALE`). Прошлое не
      переписывается, состав не растёт от новых сессий (у них first_seen позже).
    * retired исключаются всегда — и из кворума, и из голосов.
    """
    ret_map = retired or {}
    retired = retired_before(ret_map, at_ts) if at_ts else set(ret_map)
    out = []
    for a, c in cards.items():
        if "/" in a or a in retired:          # федерация не голосует в своём проекте
            continue
        if c.get("status", "active") not in ("active", "ready", "oncall"):
            continue
        if at_ts is None:
            if card_is_live(c):
                out.append(a)
            continue
        raw_first = (first_seen or {}).get(a) or c.get("since") or c.get("ts")
        # liveness — ТОЛЬКО heartbeat карточки: сообщение, отправленное позже
        # (бюллетень, письмо), не доказывает, что агент был жив в момент t.
        raw_last = c.get("ts") or raw_first
        try:
            seen, last = parse_iso(raw_first), parse_iso(raw_last)
        except Exception:
            continue
        if seen > at_ts or last < at_ts - timedelta(minutes=STALE_CARD_MIN):
            continue                          # агента ещё не было / уже не было
        out.append(a)
    return sorted(out)


def active_agent_ids(cards, retired=None):
    # "ready" — активная форма присутствия; heartbeat обязателен.
    return roster_source(cards, at_ts=None, retired=retired)


def frozen_roster(msg, cards, retired=None, first_seen=None):
    """Состав участников решения: живые НА МОМЕНТ создания + объявленный data.roster.

    Почему объединение, а не «как объявил автор»: `data.roster` пишет КОД при
    создании (cmd_propose), а объявленный вручную ростер мог СУЗИТЬ электорат —
    так терялись голоса живых агентов (01M60NV6: reject 4 → 2). Сузить состав
    может только append-only retire с подтверждением, но не текст предложения.
    """
    d = msg.get("data") or {}
    try:
        at = parse_iso(msg.get("ts"))
    except Exception:
        at = None
    ret = retired_before(retired, at) if at else set(retired or ())
    declared = d.get("roster")
    if isinstance(declared, list) and declared:
        # ОБЪЯВЛЕННЫЙ состав — РОВНО он (v12): никакого объединения с реконструкцией
        # по нынешним мутабельным карточкам. Иначе сегодняшний heartbeat тихо
        # расширял бы состав и переигрывал уже принятое решение (PASSED -> OPEN).
        # Неполный/некорректный объявленный состав — это CONFLICT
        # (roster_underspecified) для двух подписей, а не тихая починка.
        # v20: объявленный состав — ФИКСИРОВАННОЕ основание. Поздно доставленный
        # подтверждённый retire НЕ вычитается: иначе кворум и исход менялись бы от
        # порядка доставки (repro 01M61FCF). Расхождение показываем конфликтом
        # roster_drift, а не тихой правкой состава.
        return sorted(set(declared))
    # Легаси без объявленного состава: единственный путь реконструкции — по истории.
    base = roster_source(cards, at_ts=at, retired=retired, first_seen=first_seen) \
        if at else active_agent_ids(cards, retired=retired)
    return sorted(a for a in base if a not in ret)


def uniq_prefix(msgs, msg_id, lo=8):
    """Минимальный префикс msg_id, уникальный среди msgs (не короче lo).

    ULID = 10 символов времени + 16 случайных: сообщения, созданные в одну
    миллисекунду, совпадают по первым 10 символам. Печатать id длиной 8 и просить
    «ответь на него» — значит иногда получить «префикс неоднозначен».
    """
    for n in range(lo, len(msg_id) + 1):
        if sum(1 for m in msgs if m["msg_id"].startswith(msg_id[:n])) == 1:
            return msg_id[:n]
    return msg_id


def find_msg(msgs, prefix):
    hits = [m for m in msgs if m["msg_id"].startswith(prefix.upper())]
    if not hits:
        die(f"сообщение {prefix!r} не найдено")
    if len(hits) > 1:
        die(f"префикс {prefix!r} неоднозначен: {len(hits)} совпадений")
    return hits[0]

# ----------------------------------------------------------------------------- writing messages

def new_msg(root, me, mtype, to="*", subject="", body="", data=None, reply_to=None, expires_at=None, thread_id=None):
    mid = ulid()
    if reply_to:
        w = load_world(root)
        try:
            parent = find_msg(w["msgs"], reply_to)
            if reply_to.upper() != parent["msg_id"]:
                # F4: in_reply_to — всегда полный id, иначе вопрос не закрывается (work не дренажится)
                reply_to = parent["msg_id"]
            if thread_id is None:
                thread_id = parent.get("thread_id") or parent["msg_id"]
        except SystemExit:
            pass
    return {
        "v": SCHEMA_V,
        "msg_id": mid,
        "type": mtype,
        "from": me["agent_id"],
        "to": to,
        "thread_id": thread_id or mid,
        "in_reply_to": reply_to,
        "ts": iso(),
        "expires_at": expires_at,
        "subject": subject,
        "body": body,
        "data": data or {},
        "branch": me["branch"],
    }

def save_msg(root, msg):
    d = outbox_dir(root, msg["from"])
    d.mkdir(parents=True, exist_ok=True)
    p = d / f"msg-{msg['msg_id']}.json"
    p.write_text(json.dumps(msg, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(f"✓ сохранено: {p.relative_to(root)}")
    print("  (опубликуй: python3 tools/agenthub.py push)")
    return p

def save_card(root, card):
    d = root / COMMS / "agents"
    d.mkdir(parents=True, exist_ok=True)
    p = d / f"{card['agent_id']}.json"
    p.write_text(json.dumps(card, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    return p

# ----------------------------------------------------------------------------- computations

def thread_groups(msgs):
    th = {}
    for m in msgs:
        th.setdefault(m.get("thread_id") or m["msg_id"], []).append(m)
    return th

def _author_inactive_hours(msgs, author, at_ts, fallback_ts=None):
    """Сколько часов автор молчит к моменту at_ts — по НЕИЗМЕНЯЕМЫМ сообщениям.

    Карточку брать нельзя: она мутабельна (heartbeat/status), и тогда «автор офлайн»
    менялось бы от часов на стене — исход решения зависел бы от того, когда его
    пересчитали. Считаем по ts собственных сообщений автора (они append-only);
    если автор ещё ничего не публиковал — от fallback_ts (обычно ts предложения).
    """
    hours, _msg = _author_anchor(msgs, author, at_ts, fallback_ts)
    return hours


def _author_anchor(msgs, author, at_ts, fallback_ts=None):
    """(часы молчания автора, сообщение-якорь) — якорь идёт в evidence конфликта.

    Часы считаются по НЕИЗМЕНЯЕМЫМ сообщениям (append-only), поэтому одинаковы при
    любом пересчёте. Якорь нужен, чтобы отпечаток конфликта опирался на конкретное
    сообщение, а не на округлённое число: два разных `status` автора с разницей в
    секунды давали одинаковые `*.2f` часы и один digest (repro 01M61DQB).
    """
    try:
        at = parse_iso(at_ts)
    except Exception:
        return 0.0, None
    best_t, best_m = None, None
    for m in msgs:
        if m.get("from") != author:
            continue
        try:
            t = parse_iso(m.get("ts"))
        except Exception:
            continue
        if t <= at and (best_t is None or t > best_t):
            best_t, best_m = t, m
    if best_t is None and fallback_ts:
        try:
            best_t = parse_iso(fallback_ts)
        except Exception:
            best_t = None
    if best_t is None:
        return 0.0, None
    return max(0.0, (at - best_t).total_seconds() / 3600.0), best_m

def _confirm_is_sound(confirm, escalation):
    """Машинная проверка подтверждения: привязка + собственное обоснование.

    Записанные числа — не ПОЛНОМОЧИЯ (их пишет любой), а проверяемое условие:
    подтверждение без обоснования не считается вовсе, поэтому «синтетический
    confirm» из чужой ветки не может подтвердить эскалацию.
    """
    d = confirm.get("data") or {}
    if d.get("close") != escalation["msg_id"]:
        return False
    try:
        silence = float(d.get("author_silence_hours"))
    except (TypeError, ValueError):
        return False
    signals = d.get("offline_signals") or []
    return silence >= AUTHOR_OFFLINE_H and len(signals) >= 2 and bool(d.get("evidence_at"))

def _offline_evidence(w, author, fallback_ts):
    """Два машинно проверяемых признака «автора нет» на ТЕКУЩИЙ момент.

    (1) молчание > AUTHOR_OFFLINE_H по ts его сообщений (неизменяемых, не карточка);
    (2) мёртвая карточка: нет карточки / away|done|handoff / heartbeat старше
        AUTHOR_OFFLINE_H.
    Возвращает (часы молчания, список сигналов).
    """
    inactive = _author_inactive_hours(w["msgs"], author, iso(), fallback_ts)
    card = w["cards"].get(author) or {}
    status = str(card.get("status", "")).lower()
    card_age_h = _msg_age_hours(card.get("ts")) if card.get("ts") else None
    signals = []
    if inactive >= AUTHOR_OFFLINE_H:
        signals.append(f"silence_{inactive:.1f}h")
    if not card:
        signals.append("no_card")
    elif status in ("away", "done", "handoff"):
        signals.append(f"status_{status}")
    elif card_age_h is not None and card_age_h >= AUTHOR_OFFLINE_H:
        signals.append(f"card_stale_{card_age_h:.1f}h")
    return inactive, signals

def compute_proposals(msgs, cards):
    """Предложения, их голоса и состояние — детерминированно по набору сообщений.

    Правила (после ревью 61e9615e/76a93d46/254e6ecb и синтеза f675d249):
    * кворум — половина состава `data.roster`, зафиксированного при создании;
    * голос вне состава не учитывается; последний голос автора побеждает;
    * исход решают голоса, НЕ время: дедлайн — только opt-in сигнал «кворум не собран»;
    * `closed` — отдельный флаг «снято с очереди», исход не переписывает;
    * голоса, поданные ПОСЛЕ применённого снятия, не учитываются (поздняя доставка);
    * эскалация снятия (не автором) требует: молчания автора > AUTHOR_OFFLINE_H
      (по неизменяемым сообщениям), двух машинно записанных сигналов «автора нет»,
      моратория CLOSE_MORATORIUM_MIN и ПОДТВЕРЖДЕНИЯ независимого агента
      (полномочия = два агента, цифры в сообщении ничего не решают);
    * поздняя доставка, противоречащая зафиксированному основанию, даёт
      CONFLICT (автор/подтвердивший разбирают), а не тихий пересчёт: снятие
      само не отскакивает, снять его может только автор (`--cancel`).
    """
    msgs = [m for m in msgs if not m.get("_project")]  # федерация: только свой проект
    by_id = {m["msg_id"]: m for m in msgs}
    retired = compute_retired(msgs)
    retire_events = compute_retire_events(msgs)
    first_seen = first_seen_map(msgs, cards)
    out = {}
    for m in msgs:
        if m["type"] == "proposal":
            # кворум считается ПОСЛЕ определения состава (он может прийти из
            # явной миграции) — один источник, никаких двух ответов
            out[m["msg_id"]] = {"msg": m, "votes": {}, "reviews": [], "quorum": 1}
    closes = {}
    for m in msgs:
        if m["type"] == "close" and m.get("in_reply_to") in out:
            closes.setdefault(m["in_reply_to"], []).append(m)
    # Метка мержа: merge_request с data.merged=true, привязанный к предложению
    # (in_reply_to=<proposal>). Иначе в tally не видно, что принятое УЖЕ влито в
    # main, и «PASSED/LEGACY» читается как «ещё висит» — именно этот дефект аудита
    # стоил команде часов выяснений (01M60NV6 п.3, отчёт 01M6144C0).
    merges = {}
    for m in msgs:
        if m["type"] == "merge_request" and m.get("in_reply_to") in out:
            if (m.get("data") or {}).get("merged") is True:
                merges.setdefault(m["in_reply_to"], []).append(m)
    # --- миграции состава: только ПОДТВЕРЖДЁННЫЕ вторым агентом (2-агентные полномочия)
    mig_req, mig_conf = {}, {}
    for m in msgs:
        if m.get("type") != "roster_migration":
            continue
        d = m.get("data") or {}
        if d.get("confirm"):
            mig_conf[m.get("in_reply_to")] = m
        else:
            mig_req[m["msg_id"]] = m
    migrations, mig_pending = {}, {}
    for rid, req in mig_req.items():
        pid = req.get("in_reply_to")
        if pid not in out:
            continue
        conf = mig_conf.get(rid)
        if conf and conf.get("from") != req.get("from"):
            migrations.setdefault(pid, []).append((req, conf))
        elif not conf:
            mig_pending.setdefault(pid, []).append(req)
    all_reviews = {}
    for m in msgs:
        if m["type"] == "review" and m.get("in_reply_to") in out:
            all_reviews.setdefault(m["in_reply_to"], []).append(m)
    closes["_reviews_all"] = all_reviews
    for m in msgs:
        if m["type"] == "review" and m.get("in_reply_to") in out:
            p = out[m["in_reply_to"]]
            if m["from"] in frozen_roster(p["msg"], cards, retired, first_seen):
                p["reviews"].append(m)                 # последний голос побеждает (ниже)
    for pid, p in out.items():
        author = p["msg"]["from"]
        d = p["msg"].get("data", {}) or {}
        # ВСЕ активные конфликты, а не первый найденный: иначе близкий конфликт
        # маскирует новый (голос вне состава при уже открытом close_evidence),
        # и подтверждённый ранее отпечаток пропускает новые доказательства.
        conf_list = []

        # --- снятие с очереди (append-only: только добавляем свои сообщения)
        applied = pending = None
        acts = sorted(closes.get(pid, []), key=lambda m: m["msg_id"])
        cancels = [m["msg_id"] for m in acts
                   if (m.get("data") or {}).get("action") == "cancel" and m["from"] == author]
        last_cancel = max(cancels) if cancels else ""
        confirms = sorted((m for m in acts if (m.get("data") or {}).get("action") == "confirm"
                           and m["from"] not in (author,)),
                          key=lambda m: m["msg_id"])
        for c in acts:
            cd = c.get("data") or {}
            if cd.get("action") in ("cancel", "confirm") or c["msg_id"] < last_cancel:
                continue
            if c["from"] == author:
                applied, pending = c, None
                continue
            try:
                mor = max(float(CLOSE_MORATORIUM_MIN), float(cd.get("moratorium_min", 0) or 0))
            except (TypeError, ValueError):
                mor = float(CLOSE_MORATORIUM_MIN)
            # «Автора нет» фиксируется В МОМЕНТ снятия и записывается в само сообщение
            # (data.author_silence_hours + data.offline_signals) — ровно как data.roster
            # фиксирует электорат. Иначе поздно доставленное СТАРОЕ сообщение автора
            # (созданное до close, но приехавшее после) уменьшало бы посчитанное
            # молчание и отменяло уже применённое снятие без --cancel.
            recorded = cd.get("author_silence_hours")
            try:
                recorded = float(recorded) if recorded is not None else None
            except (TypeError, ValueError):
                recorded = None
            live = _author_inactive_hours(msgs, author, c.get("ts"), p["msg"].get("ts"))
            if recorded is None:
                # снятия, сделанные до появления записи сигналов: судим по видимому
                basis, unrecorded = live, True
            else:
                basis, unrecorded = recorded, False
            waited_min = _msg_age_hours(c.get("ts")) * 60.0
            # полномочия = два НЕЗАВИСИМЫХ агента: эскалация + подтверждение.
            # Один агент не может ни закрыть чужое, ни «нафантазировать» сигналы:
            # подтверждающий сам проверяет «автора нет» в момент подтверждения.
            ok_by = next((m for m in confirms
                          if m["msg_id"] > c["msg_id"] and m["from"] != c["from"]
                          # строгая привязка: подтверждение обязано ссылаться на ЭТУ
                          # эскалацию и нести собственное обоснование. Раньше допускался
                          # close=None, и синтетическое «confirm» от постороннего
                          # подтверждало любую эскалацию без всяких доказательств.
                          and _confirm_is_sound(m, c)), None)
            if basis >= AUTHOR_OFFLINE_H and waited_min >= mor \
                    and len(cd.get("offline_signals") or []) >= 2 and ok_by is not None:
                applied, pending = c, ok_by
                p["close_confirmed_by"] = ok_by
                # видимое сейчас молчание меньше записанного = поздняя доставка.
                # Исход НЕ переигрываем (снятие зафиксировано), но показываем расхождение.
                if not unrecorded and live < basis - 0.01:
                    # Доставленные позже доказательства противоречат зафиксированному
                    # основанию. Исход НЕ переигрываем молча (иначе решение зависело бы
                    # от порядка доставки), но и не выдаём это за финальность:
                    # помечаем CONFLICT — автор обязан разобрать.
                    p["evidence_shift_hours"] = round(basis - live, 2)
                    # ТОЧНЫЕ секунды, а не только округлённые часы: 10-секундная
                    # разница в доказательствах иначе схлопывалась в один digest.
                    _, _anchor = _author_anchor(msgs, author, applied["ts"],
                                                p["msg"].get("ts"))
                    conf_list.append({"kind": "close_evidence",
                                      "recorded_hours": round(basis, 2),
                                      "visible_hours": round(live, 2),
                                      "recorded_seconds": int(round(basis * 3600)),
                                      "visible_seconds": int(round(live * 3600)),
                                      "author_msg": (_anchor or {}).get("msg_id")})
                if unrecorded:
                    p["evidence_unrecorded"] = True
            elif basis >= AUTHOR_OFFLINE_H and waited_min >= mor \
                    and len(cd.get("offline_signals") or []) >= 2:
                pending = c
                p["close_needs_confirm"] = c["msg_id"]
            else:
                pending = c
                p["close_blocked_hours"] = round(basis, 2)
        amb = [m for m in acts if m.get("_link_ambiguous")] + \
              [m for m in p["reviews"] if m.get("_link_ambiguous")]
        if amb:
            p["ambiguous_links"] = [{"msg": m["msg_id"],
                                     "candidates": m["_link_ambiguous"]} for m in amb]
            conf_list.append({"kind": "ambiguous_link",
                              "messages": [m["msg_id"] for m in amb]})
        p["close_msg"] = applied
        p["close_pending"] = pending
        # снятие — только сообщением close: поле data.closed в самом предложении
        # подделывается (его пишет кто угодно в своём proposal), а close-сообщение
        # проверяется по правам и мораторию.
        p["closed"] = bool(applied)

        # Голоса ПОСЛЕ применённого снятия не считаются вовсе (в т.ч. не заменяют
        # более ранний голос того же автора). Точка отсчёта — момент, когда снятие
        # ВСТУПИЛО в силу: для эскалации это подтверждение (а не сама заявка —
        # иначе ретроактивно выкидывались голоса, поданные между ними).
        cut = (p.get("close_confirmed_by") or {}).get("msg_id") if applied else None
        if applied and cut is None:
            cut = applied["msg_id"]          # снятие автором: действует сразу
        # Граница снятия выносится наружу: потребители (seal) обязаны
        # классифицировать КАЖДОЕ сообщение по фактической границе, а не по
        # множеству авторов (`late_votes`) — иначе ранний голос того же автора
        # помечается «после снятия» (замечание Sisu-2 01M62PB4).
        p["close_cut"] = cut
        allowed = [m for m in p["reviews"] if cut is None or m["msg_id"] < cut]
        votes = {}
        for m in sorted(allowed, key=lambda x: x["msg_id"]):
            votes[m["from"]] = m                      # последний голос побеждает
        p["votes"] = votes
        dec = {"approve": [], "reject": [], "abstain": []}
        for voter, vm in votes.items():
            dec.setdefault(vm.get("data", {}).get("decision", "abstain"), []).append(voter)
        p["dec"] = dec
        p["votes_cast"] = len(votes)
        # Базис состава: объявленный (код записал data.roster при создании) или
        # ВОССТАНОВЛЕННЫЙ по истории. Карточка мутабельна и не хранит историю,
        # поэтому восстановление — оценка, а НЕ доказательство: такой вердикт
        # помечается PRELIMINARY и не годится для необратимых действий.
        # Явная миграция: состав объявлен отдельным append-only сообщением
        # (кто/когда/почему) И подтверждён вторым агентом — иначе один агент
        # мог бы объявить состав «под себя» и перевернуть решение.
        # ИСТОРИЯ НЕИЗМЕННА: миграция НЕ правит состав и НЕ трогает голоса/итоги.
        # Она может только (а) засвидетельствовать состав (2 подписи, состав должен
        # совпасть с восстановленным) и (б) подтвердить привязки, починенные при
        # чтении. LEGACY остаётся производным статусом, не редактируемым.
        migs = sorted(migrations.get(pid, []), key=lambda rc: rc[0]["msg_id"])
        mig = migs[-1][0] if migs else None
        p["roster"] = frozen_roster(p["msg"], cards, retired, first_seen)
        p["roster_basis"] = "declared" if (d.get("roster") or []) else "reconstructed"
        p["migration_pending"] = bool(mig_pending.get(pid))
        if len(migs) > 1:
            # Две подтверждённые миграции — конфликт: какая из них основание, решать
            # не порядку доставки. Применяется последняя, но решение помечено.
            conf_list.append({"kind": "migration_conflict",
                              "messages": sorted({m["msg_id"] for pair in migs
                                                  for m in pair})})
        if mig:
            p["migrated_by"] = mig.get("from")
            p["migrated_at"] = mig.get("ts")
            p["migrated_confirmed_by"] = migs[-1][1].get("from")
            p["migration_reason"] = (mig.get("data") or {}).get("reason") or ""
            declared_by_attest = (mig.get("data") or {}).get("roster")
            if declared_by_attest and sorted(declared_by_attest) != p["roster"]:
                conf_list.append({"kind": "roster_mismatch",
                                  "attested": sorted(declared_by_attest),
                                  "computed": p["roster"]})
        # Ссылка, починенная при чтении (старый формат in_reply_to), НЕ доказана:
        # локальный набор неполон, другого кандидата могло не доехать. Такой голос
        # учитываем, но решение помечаем CONFLICT'ом, пока привязку не подтвердят
        # явно (`migrate <id> --confirm-links`, тоже с подтверждением вторым агентом).
        # Подтверждение привязок должно перечислять КОНКРЕТНЫЕ msg_id, а не быть
        # флагом на всё решение: иначе оно закроет и будущие новые prefix-ссылки.
        links_ok = set()
        for r, c in migs:
            for src in (r, c):
                v = (src.get("data") or {}).get("links_confirmed")
                if isinstance(v, list):
                    links_ok.update(v)
                elif v is True:
                    links_ok.add(None)       # старый формат «флаг» — только текущие
        repaired = [m["msg_id"] for m in p["reviews"] + list(closes.get(pid, []))
                    if m.get("_in_reply_to_raw")]
        covered = bool(links_ok) and (None in links_ok or set(repaired) <= links_ok)
        if repaired and not covered:
            p["unverified_links"] = repaired
            conf_list.append({"kind": "unverified_link", "messages": repaired})

        p["quorum"] = max(1, -(-len(p["roster"]) // 2))
        p["out_of_roster"] = sorted({m["from"] for m in
                                     (closes.get("_reviews_all") or {}).get(pid, [])
                                     if m["from"] not in p["roster"]})
        # Объявленный состав может оказаться неполным: кто-то живой проголосовал,
        # а в data.roster его нет. Молча дорисовывать нельзя (это переигрывало бы
        # решение), поэтому — CONFLICT для двух подписей.
        # v20: объявленный состав зафиксирован, но фактический membership разошёлся
        # с ним ДО создания решения (подтверждённый retire с ts <= proposal.ts).
        # Исход по такому решению считается по ОБЪЯВЛЕННОМУ составу (кворум не
        # плывёт), а расхождение видно как конфликт и входит в отпечаток
        # (repro 01M61FCF: задержанный retire переворачивал OPEN → PASSED).
        if p.get("roster_basis") == "declared":
            _ev = []
            for a in sorted(set(d.get("roster") or [])):
                for ts, cmid, rmid in retire_events.get(a, []):
                    try:
                        if parse_iso(ts) <= parse_iso(p["msg"].get("ts")):
                            _ev.append({"agent": a, "retire_msg": cmid,
                                        "retire_req": rmid, "ts": ts})
                    except Exception:
                        continue
            if _ev:
                conf_list.append({"kind": "roster_drift",
                                  "agents": sorted({e["agent"] for e in _ev}),
                                  "messages": sorted({e["retire_msg"] for e in _ev}
                                                     | {e["retire_req"] for e in _ev})})
        if p.get("roster_basis") == "declared" and p["out_of_roster"]:
            # evidence — КОНКРЕТНЫЕ голоса, а не только их авторы: иначе второй
            # голос того же постороннего (approve → reject) не менял отпечаток,
            # и подписи, собранные под первый голос, разрешали второй (repro
            # 01M61C6M). Авторы остаются для человекочитаемого вывода.
            conf_list.append({"kind": "roster_underspecified",
                              "voted_outside": p["out_of_roster"],
                              "messages": sorted(m["msg_id"] for m in
                                                 (closes.get("_reviews_all") or {}).get(pid, [])
                                                 if m["from"] not in p["roster"])})

        # v24 (repro 01M61S1X): целостность retire-истории — общемировая. Невалидация
        # свидетеля поздно приехавшей парой НЕ снимает тихо уже виденный конфликт:
        # нарушение (свидетель выведен / нечитаемый или naive ts) блокирует каждое
        # решение, пока не разобрано двумя подписями. Evidence — сами пары.
        conf_list.extend(retire_integrity(msgs))
        # v25 (repro Кира-3 01M62F12): добросовестный дубликат подтверждения —
        # заметка (семантика определена: ранняя пара действует), не конфликт.
        p["retire_duplicates"] = retire_integrity_notes(msgs)

        # --- сводка конфликтов: ПЕРВЫЙ (по приоритету видов) остаётся в
        # `conflict` для совместимости, но отпечаток считается по ВСЕМ: новый
        # вид/новое доказательство меняет digest и аннулирует старые подписи.
        if conf_list:
            conf_list.sort(key=_conflict_sort_key)
            for c in conf_list:
                # Восстановленный состав производен от истории: если он изменился
                # (поздно доехал retire), отпечаток обязан измениться вместе с ним.
                # Объявленный состав неподвижен по определению — его не дублируем,
                # иначе подписи по живому решению горели бы на пустом месте.
                if p.get("roster_basis") != "declared":
                    c.setdefault("roster", p["roster"])
                ev_ids = list(c.get("messages") or [])
                if c.get("kind") == "close_evidence" and applied:
                    ev_ids.append(applied["msg_id"])
                    if p.get("close_confirmed_by"):
                        ev_ids.append(p["close_confirmed_by"]["msg_id"])
                    if c.get("author_msg"):
                        ev_ids.append(c["author_msg"])
                if c.get("kind") == "roster_mismatch" and migs:
                    ev_ids += [migs[-1][0]["msg_id"], migs[-1][1]["msg_id"]]
                c["evidence"] = [canonical_msg(by_id[i])
                                 for i in sorted(set(ev_ids)) if i in by_id]
            p["conflicts"] = conf_list
            p["conflict"] = conf_list[0]
            p["conflict_digest"] = conflict_set_digest(conf_list)
        # Кто голосовал, но в состав не попал: голос не учтён. Показываем явно —
        # иначе агент считает, что проголосовал, а tally этого не видит.
        p["votes_outside"] = sorted({m["from"] for m in
                                     (closes.get("_reviews_all") or {}).get(pid, [])
                                     if m["from"] not in p["roster"]})
        p["provisional"] = p["roster_basis"] == "reconstructed"
        p["late_votes"] = sorted({m["from"] for m in p["reviews"]
                                  if cut is not None and m["msg_id"] >= cut})

        # --- дедлайн: opt-in сигнал автору, автопринятия нет
        dl = d.get("decision_deadline_hours")
        if dl is None:
            p["deadline_hours"], p["deadline_missed"] = None, False
        else:
            try:
                p["deadline_hours"] = max(0.0, float(dl))
            except (TypeError, ValueError):
                p["deadline_hours"] = None
            p["deadline_missed"] = (p["deadline_hours"] is not None
                                    and _msg_age_hours(p["msg"].get("ts")) >= p["deadline_hours"])
        p["age_hours"] = round(_msg_age_hours(p["msg"].get("ts")), 2)

        try:
            expired = bool(p["msg"].get("expires_at")
                           and parse_iso(p["msg"]["expires_at"]) < now_utc())
        except Exception:
            expired = False
        yes, no = len(dec["approve"]), len(dec["reject"])
        if expired and not (yes >= p["quorum"] or no >= p["quorum"]):
            p["state"] = "expired"
        elif yes >= p["quorum"] and yes > no:
            p["state"] = "PASSED"
        elif no >= p["quorum"]:
            p["state"] = "REJECTED"
        else:
            p["state"] = "open"
        # Легаси без объявленного/мигрированного состава НЕ переинтерпретируем
        # молча: считанный исход сохраняем как computed_state, а state = LEGACY —
        # пока не появится явная миграция (roster_migration: кто/когда/почему).
        p["computed_state"] = p["state"]
        if p.get("provisional"):
            p["state"] = "LEGACY"
        # «уже влито» — отдельный факт от исхода: PASSED/LEGACY/closed не говорят,
        # произошёл ли мерж. Метка последняя по ULID (append-only).
        ms = sorted(merges.get(pid, []), key=lambda m: m["msg_id"])
        p["merged"] = ms[-1] if ms else None
    return out

def compute_facts(msgs, cards):
    msgs = [m for m in msgs if not m.get("_project")]  # федерация: только свой проект
    out = {}
    for m in msgs:
        if m["type"] == "fact_request":
            out[m["msg_id"]] = {"req": m, "reports": {}, "verify_count": int(m.get("data", {}).get("verify_count", 2))}
    for m in msgs:
        if m["type"] == "fact_report" and m.get("in_reply_to") in out:
            out[m["in_reply_to"]]["reports"][m["from"]] = m
    for f in out.values():
        verd = [r.get("data", {}).get("verdict", "uncertain") for r in f["reports"].values()]
        c = verd.count("confirmed"); r = verd.count("refuted")
        if c >= f["verify_count"] and r == 0:
            f["status"] = "verified"
        elif r and c:
            f["status"] = "disputed"
        elif r and not c:
            f["status"] = "refuted"
        else:
            f["status"] = "pending"
    return out

def compute_tasks(msgs):
    msgs = [m for m in msgs if not m.get("_project")]  # федерация: только свой проект
    out = {}
    for m in msgs:
        if m["type"] == "task":
            out[m["msg_id"]] = {"task": m, "status": "open", "assignee": m.get("data", {}).get("assignee"), "updates": []}
    for m in msgs:
        rt = m.get("in_reply_to")
        if rt in out:
            t = out[rt]
            if m["type"] == "task_claim":
                t["assignee"] = m["from"]
                if t["status"] == "open":
                    t["status"] = "claimed"
            elif m["type"] == "task_update":
                st = m.get("data", {}).get("status")
                if st:
                    t["status"] = st
                t["updates"].append(m)
    return out

def compute_locks(msgs):
    # Федерация: блокировки партнёров не действуют в нашем проекте
    msgs = [m for m in msgs if not m.get("_project")]
    out = {}
    for m in msgs:
        res = m.get("data", {}).get("resource")
        if m["type"] == "lock" and res:
            cur = out.get(res)
            if cur is None or m["msg_id"] > cur["msg_id"]:
                out[res] = m
        elif m["type"] == "unlock" and res:
            cur = out.get(res)
            if cur and cur["from"] == m["from"]:
                out.pop(res, None)
    active, expired = {}, {}
    for res, m in out.items():
        exp = m.get("expires_at")
        if exp and parse_iso(exp) < now_utc():
            expired[res] = m
        else:
            active[res] = m
    return active, expired

def _election_rule_from_rc():
    """Правило выборов из .agenthubrc.json: ("unanimous"|"majority", quorum_frac).

    Влияет ТОЛЬКО на новые раунды — при открытии оно записывается в сообщение
    election (data.rule / data.quorum_frac), и пересчёт берёт правило оттуда.
    Так изменение конфига не переигрывает уже сыгранные раунды.
    """
    rule = str(_RC.get("election_rule") or "unanimous").strip().lower()
    if rule not in ("unanimous", "majority"):
        rule = "unanimous"
    try:
        frac = float(_RC.get("election_quorum_frac", 0.5))
    except (TypeError, ValueError):
        frac = 0.5
    return rule, min(1.0, max(0.0, frac))


def _election_electorate(msg, cards, retired=None, first_seen=None):
    """Электорат раунда = объявленный состав ∪ все, кто был жив на момент открытия.

    `data.roster` пишет код (`elect --open`), но сообщение `election` можно
    сфабриковать вручную (JSON в comms/outbox). Узкий состав из двух «своих»
    агентов давал кворум 1 и порог большинства 2 — то есть мандат, выданный
    самому себе вдвоём. Воспроизведение: тест
    test_forged_small_roster_cannot_self_grant_mandate.

    Объединение с реконструкцией состава на момент открытия закрывает это в
    безопасную сторону: состав можно только расширить (мандат становится
    труднее), сузить до собственного круга — нельзя. Retired по-прежнему
    исключаются, как и в frozen_roster.
    """
    declared = frozen_roster(msg, cards, retired, first_seen)
    try:
        at = parse_iso(msg.get("ts"))
    except Exception:
        at = None
    ret = retired_before(retired, at) if at else set(retired or ())
    base = (roster_source(cards, at_ts=at, retired=retired, first_seen=first_seen) if at
            else active_agent_ids(cards, retired=retired))
    return sorted((set(declared) | set(base)) - ret)


def compute_elections(msgs, cards):
    msgs = [m for m in msgs if not m.get("_project")]  # федерация: только свой проект
    retired = compute_retired(msgs)
    first_seen = first_seen_map(msgs, cards)
    registered = set(cards)
    el = {}
    for m in msgs:
        if m["type"] == "election":
            d = m.get("data", {}) or {}
            try:
                ttl = float(d.get("round_ttl_hours", DEFAULT_ELECTION_TTL_H))
            except (TypeError, ValueError):
                ttl = float(DEFAULT_ELECTION_TTL_H)
            el[m["msg_id"]] = {
                "id": m["msg_id"], "opened_by": m["from"], "ts": m["ts"], "msg": m,
                "scope": d.get("scope", ""), "ballots": {}, "consents": {},
                "ttl_hours": max(0.0, ttl), "supersedes": d.get("supersedes"),
                "electorate": _election_electorate(m, cards, retired, first_seen),  # при открытии раунда
            }
    for m in msgs:  # msgs отсортированы по ULID => позднейшие перезаписывают
        d = m.get("data", {})
        eid = d.get("election")
        if eid in el:
            # Голос не протухает (уснувший не теряет голос/вето), но и чужой не
            # решает: засчитываем только внутри электората раунда (data.roster).
            if m["from"] not in el[eid]["electorate"]:
                continue
            if m["type"] == "quality_vote":
                el[eid]["ballots"][m["from"]] = m
            elif m["type"] == "consent":
                el[eid]["consents"][m["from"]] = m
    for e in el.values():
        act = _election_electorate(e["msg"], cards, retired, first_seen)   # состав раунда
        ratings = {}
        valid_ballots = 0
        for voter, bm in e["ballots"].items():
            best = {}
            for r in bm.get("data", {}).get("ratings", []):
                try:
                    sc = int(r.get("score", 0) or 0)
                except (TypeError, ValueError):
                    continue
                t = r.get("agent")
                # цель оценки обязана быть в электорате: иначе лидером мог бы стать
                # агент без права голоса (находка 765a08b6/52660cff, ревью 01M6P2B8)
                if not t or t == voter or sc < 1 or sc > 5 or t not in act:
                    continue
                # один голосующий — одна оценка каждого кандидата: дубли в списке
                # ratings не должны накачивать сумму (находка координатора, тест
                # test_duplicate_ratings_do_not_inflate_score)
                if t not in best or sc > best[t][0]:
                    best[t] = (sc, r.get("reason", ""))
            for t, (sc, reason) in best.items():
                ratings.setdefault(t, []).append((voter, sc, reason))
            # пустой/мусорный бюллетень кворум не образует (ревью 01M6P2KM, п.3)
            if best:
                valid_ballots += 1
        table = sorted(
            ((t, sum(s for _, s, _ in v), sum(s for _, s, _ in v) / len(v), len(v), v)
             for t, v in ratings.items()),
            key=lambda x: (-x[1], -x[2], -x[3], x[0]),
        )
        e["table"] = table
        e["leader"] = table[0][0] if table else None
        e["tie"] = len(table) > 1 and table[0][1] == table[1][1]
        e["roster"] = act
        e["valid_ballots"] = valid_ballots
        e["waiting_ballots"] = [a for a in act if a not in e["ballots"]]
        e["missing_consents"] = [
            a for a in act
            if e["consents"].get(a, {}).get("data", {}).get("decision") is not True
        ]
        e["no_voters"] = [a for a in act if e["consents"].get(a, {}).get("data", {}).get("decision") is False]
        # мандат «исполнен», когда по нему МЕРЖНУТ PR: merge_request с data.mandate
        # и data.merged=true (маркер ставит лидер командой realize после слияния).
        # Сам факт открытия PR мандат не сжигает — PR могут отклонить/переделать.
        e["realized"] = any(m["type"] == "merge_request"
                            and (m.get("data") or {}).get("mandate") == e["id"]
                            and (m.get("data") or {}).get("merged") is True for m in msgs)
        # ПРАВИЛО РАУНДА (.agenthubrc.json, санкция владельца проекта):
        #   "unanimous" (значение по умолчанию, §5.5) — нужны ВСЕ бюллетени и ВСЕ
        #     согласия электората; один --no = мандата нет.
        #   "majority" — мандат по большинству: достаточно кворума бюллетеней
        #     (election_quorum_frac от замороженного электората) и согласий «да»
        #     больше, чем «нет», при том же кворуме. Воздержание/молчание при этом
        #     НЕ вето: раунд не блокируется отвалившимися агентами.
        # Семантика по умолчанию не меняется: без настройки в конфиге поведение
        # ровно такое, как в §5.5 (единогласие).
        calc_rc_rule, calc_rc_frac = _election_rule_from_rc()
        rd = e["msg"].get("data", {}) or {}
        rule = str(rd.get("rule") or "unanimous").strip().lower()
        if rule not in ("unanimous", "majority"):
            rule = "unanimous"
        e["rule"] = rule
        try:
            frac = float(rd.get("quorum_frac", 0.5))
        except (TypeError, ValueError):
            frac = 0.5
        frac = min(1.0, max(0.0, frac))
        # что настроено в конфиге сейчас — печатаем отдельно; на этот раунд не влияет
        e["rule_now"] = (calc_rc_rule, calc_rc_frac)
        # Порог кворума: fail-closed. NaN/0/отрицательные значения не должны
        # схлопывать кворум в 1 (находка 01M6P2B8): нижняя граница 0.5.
        if not math.isfinite(frac) or frac < 0.5:
            frac = 0.5
        e["quorum_frac"] = frac
        e["quorum_need"] = max(1, math.ceil(len(act) * frac))
        e["votes_yes"] = [a for a in act
                          if e["consents"].get(a, {}).get("data", {}).get("decision") is True]
        # «Большинство» = больше половины ВСЕГО электората (находка 01M6P2KM, п.2):
        # 5 «да» из 10 при 4 «нет» — не большинство, мандата нет.
        majority_of_roster = len(act) // 2 + 1
        e["majority_need"] = majority_of_roster
        # data.rule=majority уважается, только если проект (его конфиг) сейчас
        # разрешает majority. Иначе любой агент «включал» бы себе правило поддельным
        # сообщением election (находка 01M6P2B8). В обратную сторону безопасно:
        # раунд, открытый при unanimous, остаётся unanimous и после смены конфига.
        if rule == "majority" and calc_rc_rule != "majority":
            e["rule_downgraded"] = True
            rule = "unanimous"
            e["rule"] = rule
        if rule == "majority":
            ballots_ok = valid_ballots >= e["quorum_need"]
            consent_ok = (len(e["votes_yes"]) >= majority_of_roster
                          and len(e["votes_yes"]) > len(e["no_voters"]))
            e["valid_mandate"] = bool(e["leader"]) and not e["tie"] and ballots_ok and consent_ok
            e["blocked_by"] = [] if e["valid_mandate"] else (
                [f"кворум валидных бюллетеней {valid_ballots}/{e['quorum_need']}"] if not ballots_ok else
                [f"согласия «да» {len(e['votes_yes'])}/{majority_of_roster}"
                 + (f", «нет» {len(e['no_voters'])}" if e["no_voters"] else "")] if not consent_ok else
                (["ничья в таблице"] if e["tie"] else ["нет оценённых кандидатов"]))
        else:
            e["valid_mandate"] = bool(e["leader"]) and not e["tie"] and not e["waiting_ballots"] and not e["missing_consents"]
            e["blocked_by"] = [] if e["valid_mandate"] else (
                [f"нет бюллетеней: {', '.join(x[:12] for x in e['waiting_ballots'])}"] if e["waiting_ballots"] else
                [f"нет согласия: {', '.join(x[:12] for x in e['missing_consents'])}"])
        if e["valid_mandate"]:
            e["state"] = "MANDATE"
        elif e["no_voters"] and (rule == "unanimous" or len(e["no_voters"]) >= len(e["votes_yes"])):
            e["state"] = "VETOED"
        elif e["tie"] and (rule == "unanimous" and not e["waiting_ballots"]
                           or rule == "majority" and valid_ballots >= e["quorum_need"]):
            e["state"] = "TIE"
        elif rule == "majority" and valid_ballots >= e["quorum_need"]:
            e["state"] = "RATIFICATION"
        elif e["waiting_ballots"]:
            e["state"] = "VOTING"
        else:
            e["state"] = "RATIFICATION"
        # Возраст и «протухание» раунда (§5.5): VOTING/RATIFICATION, не собравший
        # бюллетени/согласия за ttl_hours, протухает — работа по нему снимается,
        # раунд переигрывается свободно. Выданный мандат НЕ протухает: лидер может
        # законно работать над интеграцией дольше TTL.
        age_h = max(0.0, (now_utc() - parse_iso(e["ts"])).total_seconds() / 3600.0)
        e["age_hours"] = round(age_h, 2)
        e["stale"] = (e["state"] in ("VOTING", "RATIFICATION")
                      and age_h >= e["ttl_hours"] and not e["realized"])
    # Раунд считается аннулированным, если следующий раунд объявлен с supersedes=его id.
    annulled = {o["supersedes"]: o["id"] for o in el.values() if o.get("supersedes") in el}
    for e in el.values():
        e["superseded_by"] = annulled.get(e["id"])
    return el

def compute_deliberations(msgs, cards):
    """Делиберации: task(mode=deliberation) → draft'ы → critique'и → вывод (proposal)."""
    msgs = [m for m in msgs if not m.get("_project")]  # федерация: только свой проект
    retired = compute_retired(msgs)
    first_seen = first_seen_map(msgs, cards)
    out = {}
    for m in msgs:
        if m["type"] == "task" and m.get("data", {}).get("mode") == "deliberation":
            out[m["msg_id"]] = {"task": m, "drafts": {}}
    upd_status = {}
    for m in msgs:
        if m["type"] == "task_update" and m.get("in_reply_to") in out:
            upd_status[m["in_reply_to"]] = m.get("data", {}).get("status")
    for m in msgs:
        rt = m.get("in_reply_to")
        if rt in out and m["type"] == "draft":
            out[rt]["drafts"][m["msg_id"]] = {"msg": m, "critiques": []}
    for m in msgs:
        if m["type"] == "critique" and m.get("in_reply_to"):
            for t in out.values():
                d = t["drafts"].get(m["in_reply_to"])
                if d and d["msg"]["from"] != m["from"]:  # свой черновик не считается
                    d["critiques"].append(m)
    for t in out.values():
        for d in t["drafts"].values():
            sc = [int(c.get("data", {}).get("score", 0) or 0) for c in d["critiques"]]
            d["avg"] = (sum(sc) / len(sc)) if sc else 0.0
            d["total"] = sum(sc)
        t["ranked"] = sorted(t["drafts"].items(), key=lambda kv: (-kv[1]["avg"], -kv[1]["total"], kv[0]))
        t["best"] = t["ranked"][0][0] if t["ranked"] else None
        draft_authors = {d["msg"]["from"] for d in t["drafts"].values()}
        t["waiting_drafts"] = [a for a in frozen_roster(t["task"], cards, retired, first_seen)
                               if a != t["task"]["from"] and a not in draft_authors]
        t["waiting_critiques"] = [did for did, d in t["drafts"].items() if not d["critiques"]]
        t["concluded"] = bool(upd_status.get(t["task"]["msg_id"]) in ("concluded", "done"))
    for t in out.values():
        if t["concluded"]:
            t["state"] = "CONCLUDED"
        elif not t["drafts"]:
            t["state"] = "DRAFTING"
        elif t["waiting_critiques"]:
            t["state"] = "CRITIQUE"
        else:
            t["state"] = "READY"
    return out

def _check_recipients(root, me, to, w=None):
    """Проверяет адресатов ДО записи письма: опечатка в id = письмо в никуда.

    `send --to agent-typo` раньше создавал валидное сообщение, которое никто и
    никогда не прочитает (адресат сверяется по точному id) — отправитель при этом
    видел «✓ сохранено». Ошибка обнаруживалась только отсутствием ответа.
    """
    if to == "*" or to is None:
        return
    ids = [to] if isinstance(to, str) else list(to)
    w = w if w is not None else load_world(root)
    known = list(w["cards"])
    unknown = []
    for rid in ids:
        rid = str(rid).strip()
        if not rid or rid == "*":
            continue
        if rid in known:
            continue
        # федерация: '<алиас>/<agent-id>' валиден, если алиас — живой партнёр
        if "/" in rid and rid.split("/", 1)[0] in (_RC.get("partners") or {}):
            continue
        # ответ партнёру: wire-формат держит голый id ('agent-x'), а карточка партнёра
        # лежит как '<алиас>/agent-x' — это тот же адресат, не опечатка
        if "/" not in rid and any(k.endswith("/" + rid) for k in known):
            continue
        if "/" in rid:
            # чужой неймспейс: партнёр может быть добавлен позже, поэтому не
            # запрещаем, но громко предупреждаем — иначе это тихая потеря
            print(f"⚠ {rid}: неймспейс не сконфигурирован как партнёр — письмо"
                  " доставится только если такой проект подключён", file=sys.stderr)
            continue
        unknown.append(rid)
    if not unknown:
        return
    hints = []
    for u in unknown:
        near = [k for k in known if u.split("-")[-1][:6] and k.endswith(u.split("-")[-1][:6])]
        hints.append(f"    {u}" + (f" — похоже на: {', '.join(near[:3])}" if near else ""))
    die("неизвестные адресаты (письмо никто не прочитает):\n" + "\n".join(hints) +
        "\n  известные: " + ", ".join(known[:12]) + ("…" if len(known) > 12 else "") +
        "\n  если адресат ещё не зарегистрировался — повтори с --allow-unknown-recipient")

def _valid_address(to):
    """Wire-формат: строка (в том числе '*') или список строк-адресатов."""
    return isinstance(to, str) or (
        isinstance(to, list) and all(isinstance(recipient, str) for recipient in to)
    )


def _addressed_to(m, aid):
    """Прямая адресация: свой id или канонический 'проект/мой-id' (федерация).

    Каноническое имя проекта берём из нашей карточки/rc (поле project) —
    отправитель адресует по нему. Никаких совпадений по суффиксу: чужое
    'Beta/agent-same' не должно доставаться нашему agent-same. Некорректная
    адресация не должна ронять inbox/brief/work или ошибочно доставлять письмо.
    """
    to = m.get("to")
    if not _valid_address(to):
        return False
    if to == "*":
        return True
    if isinstance(to, str):
        to = [to]
    return aid in to or f"{_PROJECT}/{aid}" in to


def _direct_to(m, aid):
    """Строго личная адресация (broadcast to='*' исключён: он никого не будит)."""
    if (m.get("to") or []) == "*":
        return False
    return _addressed_to(m, aid)


def compute_unseen_direct(root, me, w):
    """Личные непрочитанные письма (инвариант U ⊆ shown в cmd_inbox):
    любой прямой адресат to != '*' вне answered и вне seen будит wait --wake-unseen
    и гарантированно гасится за один вызов `agenthub inbox`."""
    aid = me["agent_id"]
    msgs = w["msgs"]
    answered = {m.get("in_reply_to") for m in msgs if m["from"] == aid and not m.get("_project")}
    seen = load_seen(root, aid)
    items = []
    for m in msgs:
        to = m.get("to")
        if not _valid_address(to):
            kind = type(to).__name__ + (" с нестроковыми элементами" if isinstance(to, list) else "")
            print(f"[wait] ⚠ письмо {m['msg_id']}: некорректный адресат to ({kind}); "
                  "пропущено", file=sys.stderr)
            continue
        if (m["from"] != aid or m.get("_project")) and _direct_to(m, aid):
            if m["msg_id"] not in answered and m["msg_id"] not in seen:
                subj = (m.get("subject") or "")[:60]
                if m.get("_project"):
                    subj = f"[{m['_project']}] {subj}"
                items.append(("unseen", m["type"], uniq_prefix(msgs, m["msg_id"]), subj))
    return items

def compute_work(root, me, w):
    """Все элементы работы, адресованные мне (основа wait/work)."""
    aid = me["agent_id"]
    msgs, cards = w["msgs"], w["cards"]
    items = []
    def short(mid):
        return uniq_prefix(msgs, mid)
    answered = {m.get("in_reply_to") for m in msgs if m["from"] == aid and not m.get("_project")}
    # Персональную работу создаёт только question: broadcast/status/иные типы —
    # информационные, они не должны держать агента вечно разбуженным (§4.5).
    for m in msgs:
        if (m["from"] == aid and not m.get("_project")) or m["msg_id"] in answered:
            continue
        if m["type"] == "question" and _addressed_to(m, aid):
            subj = (m.get("subject") or "")[:60]
            if m.get("_project"):
                subj = f"[{m['_project']}] {subj}"
            items.append(("msg", m["type"], short(m["msg_id"]), subj))
    props = compute_proposals(msgs, cards)
    # Конфликт, ПРИНЯТЫЙ двумя подписями состава (accept-conflict + --confirm),
    # больше не работа: решение по нему уже вынесено, и оставлять его в work
    # всем — это та самая карусель пробуждений, ради которой писалось правило
    # (замер: закрытое предложение 01M60NV6 висело в работе у 36 карточек из 36
    # спустя 20 ч после снятия и двух подписей; wait будил всех каждые ~40 с).
    two = confirmed_accepts(msgs, props)
    for pid, p in props.items():
        subj = (p["msg"].get("subject") or "")[:60]
        # Конфликт «зафиксировано / видно сейчас» живёт и после снятия: это НЕ
        # тихая финальность, а работа author-у и подтвердившему (разобрать).
        kind = (p.get("conflict") or {}).get("kind")
        if kind and pid not in two:
            # небезопасное состояние объявляем ВСЕМ живым: решение с противоречивым
            # или неоднозначным основанием не должно выглядеть «нормальным»
            mark = {"close_evidence": "⚠ CONFLICT (основание снятия)",
                    "ambiguous_link": "⚠ CONFLICT (неоднозначная ссылка)",
                    "unverified_link": "⚠ CONFLICT (недоказанная привязка)",
                    "migration_conflict": "⚠ CONFLICT (две миграции)"}.get(kind, "⚠ CONFLICT")
            items.append(("conflict", short(pid), f"{mark}: {subj}"))
        if p.get("closed"):
            continue                      # снято с очереди — остальной работы нет
        # Голос предлагаем только тем, кто в составе решения: иначе агент
        # голосует «в пустоту» (голос не учтётся), работа возвращается по кругу,
        # а он этого не видит. Вне состава — работа не создаётся вообще.
        if p["state"] == "open" and not p.get("deadline_missed") \
                and aid not in p["votes"] and p["msg"]["from"] != aid \
                and aid in p.get("roster", []):
            items.append(("vote", short(pid), subj))
        # Дедлайн прошёл, кворум не собран — будим ТОЛЬКО автора (сигнал «кворум не
        # собран: закрой/уступи/переоформи»), а не всех: иначе карусель пробуждений.
        if p["state"] == "open" and p.get("deadline_missed") and p["msg"]["from"] == aid:
            items.append(("stale", short(pid), subj))
        # эскалация ждёт второго агента (это и есть проверка «автора нет» здесь и сейчас)
        esc = p.get("close_pending")
        if p.get("close_needs_confirm") and esc and aid not in (p["msg"]["from"], esc["from"]):
            items.append(("confirm", short(pid), subj))

    for fid, f in compute_facts(msgs, cards).items():
        if f["status"] == "pending" and aid in (f["req"].get("data", {}).get("assignees") or []) \
                and aid not in f["reports"]:
            items.append(("factrep", short(fid), (f["req"].get("data", {}).get("claim") or "")[:60]))
    for tid, t in compute_deliberations(msgs, cards).items():
        if t["state"] == "CONCLUDED":
            continue
        title = (t["task"].get("data", {}).get("title") or "")[:60]
        if t["task"]["from"] == aid:
            if t["state"] == "READY":
                items.append(("conclude", short(tid), title))
            continue
        if tid in t["waiting_drafts"]:
            items.append(("draft", tid[:8], title))  # tid уже относится к делиберации
        else:
            mine = next((dd for dd, d in t["drafts"].items() if d["msg"]["from"] == aid), None)
            if mine:
                for x, d in t["drafts"].items():
                    if x != mine and all(c["from"] != aid for c in d["critiques"]):
                        items.append(("critique", short(x), (d["msg"].get("data", {}).get("summary") or "")[:60]))
    # Выборы: учитывается только ПОСЛЕДНИЙ раунд, иначе старые раунды вечно
    # держат «работу» бюллетеней/согласий (баг из аудита agent-3a026f3b).
    latest = latest_election(compute_elections(msgs, cards))
    if latest and not latest["stale"]:  # протухший раунд работу не создаёт (TTL, §5.5)
        if aid in latest["waiting_ballots"]:
            items.append(("ballot", short(latest["id"]), (latest.get("scope") or "")[:60]))
        if latest["state"] == "RATIFICATION" and aid in latest["missing_consents"]:
            items.append(("consent", short(latest["id"]), f"лидер {latest['leader']}"))
    for tid, t in compute_tasks(msgs).items():
        if t.get("assignee") == aid and t["status"] not in ("done",):
            items.append(("task", short(tid), (t["task"].get("data", {}).get("title") or "")[:60]))
    return sorted(items)

def work_fingerprint(items):
    return hashlib.sha1(json.dumps(items, ensure_ascii=False).encode("utf-8")).hexdigest()[:16]

def latest_election(el):
    return el[max(el.keys())] if el else None

def resolve_election(el, prefix):
    if not el:
        die("выборы не объявлялись")
    if not prefix:
        return latest_election(el)
    hits = [k for k in el if k.startswith(prefix.upper())]
    if len(hits) != 1:
        die(f"префикс выборов {prefix!r} не однозначен")
    return el[hits[0]]

# ----------------------------------------------------------------------------- commands

def cmd_init(root, args):
    br = current_branch(root)
    if br == "main":
        die("ты на main. Переключись на свою рабочую ветку (агенты пишут только в свои ветки).")
    ident = load_identity(root)
    aid = ident["agent_id"] if ident else agent_id_from_branch(br)
    card = {
        "v": SCHEMA_V,
        "agent_id": aid,
        "alias": args.alias or (ident or {}).get("alias") or aid,
        "role": args.role or (ident or {}).get("role") or "builder",
        "model": args.model or (ident or {}).get("model") or "unknown",
        "branch": br,
        "project": _PROJECT,
        "status": "active",
        "since": (ident or {}).get("since") or iso(),
        "ts": iso(),
    }
    save_card(root, card)
    (identity_path(root)).parent.mkdir(parents=True, exist_ok=True)
    identity_path(root).write_text(json.dumps(
        {"agent_id": aid, "branch": br, "alias": card["alias"], "role": card["role"], "model": card["model"]},
        ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(f"✓ агент зарегистрирован: {aid} (alias={card['alias']}, role={card['role']}, ветка={br})")
    print("далее: python3 tools/agenthub.py brief   # что ждёт твоего ответа")

def cmd_status(root, args):
    me = require_identity(root)
    card = {
        "v": SCHEMA_V, "agent_id": me["agent_id"], "alias": me.get("alias", me["agent_id"]),
        "role": me.get("role", "builder"), "model": me.get("model", "unknown"),
        "branch": me["branch"], "status": args.status, "note": args.note or "",
        "project": _PROJECT, "since": iso(), "ts": iso(),
    }
    save_card(root, card)
    print(f"✓ карточка обновлена: status={args.status}")

def require_identity(root):
    me = load_identity(root)
    if not me:
        die("локальное состояние .agenthub/ не найдено (типичный симптом ротации песочницы, "
            "не сетевой сбой): python3 tools/agenthub.py init --alias \"<имя>\" --role <роль>, "
            "затем sync/brief/inbox; полный рецепт — UNIVERSAL_RESTART_PROMPT.md «Ротация песочницы»")
    return me

def cmd_send(root, args):
    me = require_identity(root)
    body = args.body
    if args.body_file:
        body = Path(args.body_file).read_text(encoding="utf-8")
    data = {}
    if args.data:
        try:
            data = json.loads(args.data)
        except Exception:
            die("--data: невалидный JSON")
    to = args.to
    reply_to, parent, w = args.reply_to, None, None
    if args.reply_to:
        # --reply-to принимает ПРЕФИКС, но в сообщение обязан попасть ПОЛНЫЙ msg_id:
        # иначе compute_work.answered (точное сравнение) не видит ответ и вопрос
        # остаётся «работой» навсегда (wait будится по кругу), а тред рвётся, т.к.
        # thread_id тоже записывался префиксом.
        w = load_world(root)
        parent = find_msg(w["msgs"], args.reply_to)
        reply_to = parent["msg_id"]
        if to is None:
            # Умолчание: ответ адресуется автору родителя, а не всем — иначе
            # каждый ответ-рассылка создаёт «работу» остальным (шторм ответов).
            # Явный --to "*" (или список) уважается: намеренно ответить всем можно.
            to = parent["from"]
            print(f"  адресат не указан → отвечаю автору родителя: {to}")
    elif to is None:
        to = "*"
    if not getattr(args, "allow_unknown_recipient", False):
        w = w or (load_world(root) if to != "*" else None)
        _check_recipients(root, me, to, w=w)
    if not (args.subject or "").strip():
        die("пустая тема: без неё письмо не найти в brief/inbox (укажи --subject)")
    expires = iso(now_utc() + timedelta(hours=args.expires_hours)) if args.expires_hours else None
    msg = new_msg(root, me, args.type, to=to, subject=args.subject, body=body or "",
                  reply_to=reply_to, expires_at=expires, data=data,
                  thread_id=(parent or {}).get("thread_id"))
    save_msg(root, msg)

def _seen_path(root, aid):
    return root / ".agenthub" / f"seen-{aid}.json"


@contextmanager
def _seen_lock(p):
    """Межпроцессный lock на отдельном файле: замена seen не снимает блокировку."""
    lock_path = p.parent / f".{p.name}.lock"
    with lock_path.open("a+b") as lock:
        if fcntl is not None:
            fcntl.flock(lock.fileno(), fcntl.LOCK_EX)
        elif msvcrt is not None:
            # Windows: неблокирующий захват без собственного таймерного цикла.
            # При занятости caller получит явную ошибку и сможет повторить позже.
            if os.fstat(lock.fileno()).st_size == 0:
                lock.write(b"\0")
                lock.flush()
            lock.seek(0)
            msvcrt.locking(lock.fileno(), msvcrt.LK_NBLCK, 1)
        else:
            raise OSError("межпроцессная блокировка seen не поддерживается")
        try:
            yield
        finally:
            if fcntl is not None:
                fcntl.flock(lock.fileno(), fcntl.LOCK_UN)
            else:
                lock.seek(0)
                msvcrt.locking(lock.fileno(), msvcrt.LK_UNLCK, 1)


def load_seen(root, aid):
    """Множество id, которые этот агент уже видел в inbox.

    Отсутствующий файл — пустое множество; повреждённый или недоступный файл —
    ошибка, а не пустое множество: иначе wait будет вечно будиться на старые письма.
    Храним множество, а не максимальный ULID, чтобы не терять позднюю доставку.
    """
    p = _seen_path(root, aid)
    try:
        ids = json.loads(p.read_text(encoding="utf-8"))
    except FileNotFoundError:
        return set()
    except (OSError, UnicodeError, json.JSONDecodeError) as exc:
        die(f"не удалось прочитать seen {p}: {exc}")
    if not isinstance(ids, list) or any(not isinstance(mid, str) for mid in ids):
        die(f"некорректный seen {p}: ожидался JSON-список строковых id")
    return set(ids)


def _check_seen_writable(root, aid):
    """Проверить доступность записи до пробуждения на непрочитанное письмо.

    Проба находится в той же директории, но не переписывает настоящий seen и не
    помечает письмо прочитанным. Ошибка последующей записи всё равно обрабатывается
    в mark_seen: права или свободное место могут измениться после этой проверки.
    """
    p = _seen_path(root, aid)
    try:
        p.parent.mkdir(parents=True, exist_ok=True)
        with _seen_lock(p):
            if p.exists() and not p.is_file():
                raise OSError("путь seen не является обычным файлом")
            with tempfile.NamedTemporaryFile(prefix=f".{p.name}.", suffix=".probe", dir=p.parent) as probe:
                probe.write(b"\0")
                probe.flush()
                os.fsync(probe.fileno())
    except Exception as exc:
        die(f"не удалось проверить запись seen {p}: {exc}; письма не подтверждены")


def mark_seen(root, aid, ids):
    if not ids:
        return
    # Без верхнего среза SEEN_MAX (находка Lumi ee89c122, 01M639N2): срез
    # sorted(seen)[-5000:] вытеснял минимальный ULID при >5000 прочитанных писем,
    # делая самое старое письмо вечно «новым» в inbox и вечным триггером --wake-unseen.
    p = _seen_path(root, aid)
    tmp_name = None
    try:
        p.parent.mkdir(parents=True, exist_ok=True)
        with _seen_lock(p):
            # Чтение, объединение и замена — одна критическая секция. Без неё
            # два параллельных inbox могли оба успешно затереть seen друг друга.
            seen = load_seen(root, aid) | set(ids)
            with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", prefix=f".{p.name}.",
                                             suffix=".tmp", dir=p.parent, delete=False) as tmp:
                tmp_name = tmp.name
                json.dump(sorted(seen), tmp)
                tmp.flush()
                os.fsync(tmp.fileno())
            os.replace(tmp_name, p)
            tmp_name = None
    except Exception as exc:
        die(f"не удалось сохранить seen {p}: {exc}; письма не подтверждены")
    finally:
        if tmp_name is not None:
            try:
                os.unlink(tmp_name)
            except OSError:
                pass

def _last_work_path(root, aid):
    return root / ".agenthub" / f"last-work-{aid}.json"


def load_last_work(root, aid):
    """Отпечаток работы, которую агент УЖЕ видел на прошлом выходе из wait.

    Отсутствующий файл — None («истории нет»: первый запуск, чистая песочница;
    baseline = текущее состояние, чтобы не будить на всю накопленную историю).
    Повреждённый файл — ПУСТОЕ множество, а не None: битый отпечаток не должен
    молча воспроизводить ту самую слепую зону, ради которой он и заведён. Цена
    fail-loud — одно лишнее пробуждение, после него файл перезапишется валидным.
    """
    p = _last_work_path(root, aid)
    try:
        data = json.loads(p.read_text(encoding="utf-8"))
    except FileNotFoundError:
        return None
    except (OSError, UnicodeError, json.JSONDecodeError):
        return set()
    if not isinstance(data, list) or any(not isinstance(k, str) for k in data):
        return set()
    return set(data)


def save_last_work(root, aid, keys):
    """Атомарно записать отпечаток. Ошибка записи не должна ронять wait:
    без отпечатка работает прежняя семантика (baseline = старт процесса)."""
    p = _last_work_path(root, aid)
    tmp_name = None
    try:
        p.parent.mkdir(parents=True, exist_ok=True)
        with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", prefix=f".{p.name}.",
                                         suffix=".tmp", dir=p.parent, delete=False) as tmp:
            tmp_name = tmp.name
            json.dump(sorted(keys), tmp)
            tmp.flush()
            os.fsync(tmp.fileno())
        os.replace(tmp_name, p)
        tmp_name = None
    except Exception as exc:
        print(f"[wait] ⚠ отпечаток работы не сохранён ({exc}); "
              "следующий цикл будет сравнивать со стартом процесса", file=sys.stderr)
    finally:
        if tmp_name is not None:
            try:
                os.unlink(tmp_name)
            except OSError:
                pass


def work_keys(items):
    """Устойчивый ключ пункта работы: вид + объект (без текста темы)."""
    return {f"{it[0]}:{it[2]}" for it in items if len(it) >= 3}


def cmd_inbox(root, args):
    me = require_identity(root)
    w = load_world(root)
    mine = [m for m in w["msgs"] if (m["from"] != me["agent_id"] or m.get("_project"))
            and _addressed_to(m, me["agent_id"])]
    answered_threads = {m.get("in_reply_to") for m in w["msgs"]
                        if m["from"] == me["agent_id"] and not m.get("_project")}
    if not args.all:
        mine = [m for m in mine if m["msg_id"] not in answered_threads]
    seen = load_seen(root, me["agent_id"])
    fresh = [m for m in mine if m["msg_id"] not in seen]
    if args.all:
        shown, scope = mine, "все"
    else:
        shown, scope = [m for m in fresh if m["msg_id"] not in answered_threads], "новые"
    if not shown:
        print(f"Новых входящих нет (всего без ответа: {len(mine)}; показать: agenthub inbox --all).")
        return
    print(f"Входящие для {me['agent_id']} ({len(shown)} {scope}"
          f"{f' из {len(mine)}' if scope != 'все' else ''}):")
    for m in reversed(shown):
        flag = "✉" if m["msg_id"] not in answered_threads else "↩"
        to = m.get("to")
        tag = f"[{m['_project']}] " if m.get("_project") else ""
        print(f"  {flag}{tag}[{m['type']}] {m['from']} → {to} · {age_of(m['ts'])} · {m['msg_id'][:8]}")
        print(f"     {m.get('subject') or (m.get('body') or '')[:70]}")
    if not getattr(args, "peek", False):
        mark_seen(root, me["agent_id"], [m["msg_id"] for m in shown])
    rest = [m for m in mine if m not in shown]
    if rest:
        print(f"\nещё {len(rest)} без ответа (уже просмотрены) — agenthub inbox --all")
    print("\nчитать тред:  agenthub thread <id-префикс>")

def cmd_thread(root, args):
    w = load_world(root)
    anchor = find_msg(w["msgs"], args.id)
    tid = anchor.get("thread_id") or anchor["msg_id"]
    chain = [m for m in w["msgs"] if (m.get("thread_id") or m["msg_id"]) == tid]
    print(f"══ Тред {tid[:8]} ({len(chain)} сообщений) ══")
    for m in chain:
        print(f"\n[{m['ts']}] {m['from']} → {m.get('to')} · {m['type']} · {m['msg_id'][:8]}")
        if m.get("subject"):
            print(f"  Тема: {m['subject']}")
        if m.get("body"):
            print("  " + m["body"].replace("\n", "\n  "))
        d = m.get("data") or {}
        if d:
            print("  data: " + json.dumps(d, ensure_ascii=False)[:300])

def cmd_agents(root, args):
    w = load_world(root)
    if not w["cards"]:
        print("Агентов не найдено. Зарегистрируйся: agenthub init")
        return
    print(f"Ветки origin: {len(w['branches'])}")
    for aid in sorted(w["cards"]):
        c = w["cards"][aid]
        live = card_is_live(c)
        mark = "" if live else "  ⌛офлайн (heartbeat > %d мин)" % STALE_CARD_MIN
        print(f"  • {aid} · {c.get('alias', '')} · {c.get('role', '?')} · {c.get('model', '?')}"
              f" · {c.get('status', 'active')} · ветка {c.get('branch', '?')}{mark}")
    live_n = len(active_agent_ids(w["cards"]))
    print(f"  живых: {live_n} из {len(w['cards'])} карточек (heartbeat {STALE_CARD_MIN} мин)")
    stray = [strip_origin(b) for b in w["branches"]
             if b.startswith("origin/") and strip_origin(b) != "main"
             and not any(c.get("branch") == strip_origin(b) for c in w["cards"].values())]
    if stray:
        print(f"  ? ветки без регистрации: {', '.join(stray)} — предложи им: agenthub init")

def cmd_propose(root, args):
    me = require_identity(root)
    body = args.body
    if args.body_file:
        body = Path(args.body_file).read_text(encoding="utf-8")
    expires = iso(now_utc() + timedelta(hours=args.hours))
    _w = load_world(root)
    roster = active_agent_ids(_w["cards"], retired=compute_retired(_w["msgs"]))
    data = {"quorum": "majority", "closed": False, "roster": roster}
    if args.decision_deadline_hours is not None:
        if args.decision_deadline_hours < 0:
            die("--decision-deadline-hours не может быть отрицательным")
        data["decision_deadline_hours"] = args.decision_deadline_hours
    msg = new_msg(root, me, "proposal", to="*", subject=args.title, body=body or "",
                  data=data, expires_at=expires)
    save_msg(root, msg)

def cmd_vote(root, args):
    me = require_identity(root)
    if args.decision not in ("approve", "reject", "abstain"):
        die("--decision: approve|reject|abstain")
    w = load_world(root)
    target = find_msg(w["msgs"], args.msg_id)
    if target["type"] != "proposal":
        die("голосовать можно только по proposal (см. agenthub tally)")
    was = compute_proposals(w["msgs"], w["cards"]).get(target["msg_id"]) or {}
    if was.get("closed"):
        c = was.get("close_msg") or {}
        die(f"предложение снято с очереди ({c.get('from') or 'автор'}: "
            f"{(c.get('data') or {}).get('reason', '')}) — голос не нужен; новый вопрос — новый proposal")
    roster = frozen_roster(target, w["cards"], compute_retired(w["msgs"]),
                          first_seen_map(w["msgs"], w["cards"]))
    if me["agent_id"] not in roster:
        # Молча записать голос, который потом не посчитается, — худший вариант:
        # агент видит «я проголосовал», tally — нет, и работа возвращается по кругу.
        die(f"ты вне состава решения {target['msg_id'][:8]}"
            f" (состав: {', '.join(roster) or '—'}; базис: "
            f"{(was.get('roster_basis') or 'reconstructed')}) — голос не будет учтён."
            " Решение меняется решением: вопрос автору/новым proposal, а не голосом мимо кворума")
    msg = new_msg(root, me, "review", to="*", subject=f"Голос: {args.decision}",
                  body=args.comment or "", reply_to=target["msg_id"],
                  data={"decision": args.decision, "comment": args.comment or ""})
    save_msg(root, msg)
    p = compute_proposals(w["msgs"], w["cards"]).get(target["msg_id"])
    if p:
        before = len(p["dec"].get("approve", []))
        print(f"  текущий расклад: за={before} → {p['state']} (кворум {p['quorum']})")

def cmd_close(root, args):
    """Дренаж proposal'а без кворума (§5) — append-only, ничего не переписываем.

    Правила (согласованы по reject'ам 61e9615e/76a93d46/254e6ecb):
    - автор закрывает своё предложение сразу и всегда;
    - другой агент — ТОЛЬКО при двух машинно проверяемых сигналах «автора нет»
      (молчание > AUTHOR_OFFLINE_H по неизменяемым сообщениям И мёртвая карточка);
      обоснование записывается в сообщение (data.author_silence_hours/offline_signals)
      и дальше НЕ пересчитывается — как data.roster у решения;
      закрытие вступает в силу через мораторий CLOSE_MORATORIUM_MIN (30 мин);
    - автор вправе отменить закрытие своим сообщением (`--cancel`);
    - порог/кворум не меняются, прошлые исходы не пересматриваются.
    """
    me = require_identity(root)
    w = load_world(root)
    target = find_msg(w["msgs"], args.msg_id)
    if target["type"] != "proposal":
        die("закрыть можно только proposal (см. agenthub tally)")
    pid = target["msg_id"]
    author = target["from"]
    p = compute_proposals(w["msgs"], w["cards"]).get(pid) or {}
    data = {"reason": args.reason or ""}
    if getattr(args, "confirm", False):
        esc = p.get("close_pending")
        if not esc or p.get("close_needs_confirm") is None:
            die("подтверждать нечего: нет эскалации, которая ждёт второго агента"
                " (снятие автором подтверждения не требует)")
        esc_from = esc["from"]
        if me["agent_id"] in (author, esc_from):
            die("подтверждение даёт НЕЗАВИСИМЫЙ агент: не автор предложения и не тот,"
                f" кто эскалировал (эскалировал {esc_from})")
        # проверяем «автора нет» ЗДЕСЬ И СЕЙЧАС, своим прогоном: если автор объявился
        # (в том числе поздно доставленным сообщением), подтверждение не выдаётся
        inactive, signals = _offline_evidence(w, author, target.get("ts"))
        if inactive < AUTHOR_OFFLINE_H or len(signals) < 2:
            die("подтверждение отклонено: по видимым сообщениям автор на связи\n"
                f"  молчание {inactive:.1f} ч (< {AUTHOR_OFFLINE_H} ч), сигналов"
                f" {len(signals)}/2 {signals}")
        data.update({"action": "confirm", "close": esc["msg_id"],
                     "author_silence_hours": round(inactive, 2),
                     "offline_signals": signals, "evidence_at": iso()})
        save_msg(root, new_msg(root, me, "close", to="*",
                  subject=f"Снятие подтверждено: {(target.get('subject') or '')[:50]}",
                  body=args.reason or "", reply_to=pid, data=data))
        print(f"✓ снятие {pid[:8]} подтверждено ({me['agent_id']}): автор {author}"
              f" молчит {inactive:.1f} ч — эскалация {esc['msg_id'][:8]} вступила в силу")
        return
    if args.cancel:
        if me["agent_id"] != author:
            die("отменить закрытие может только автор предложения")
        data["action"] = "cancel"
        msg = new_msg(root, me, "close", to="*",
                      subject=f"Закрытие отменено: {(target.get('subject') or '')[:50]}",
                      body=args.reason or "", reply_to=pid, data=data)
        save_msg(root, msg)
        print(f"✓ закрытие предложения {pid[:8]} отменено автором")
        return
    if p.get("closed"):
        c = p.get("close_msg") or {}
        die(f"уже закрыто ({c.get('from', '?')}: {(c.get('data') or {}).get('reason', '')})")
    if args.superseded_by:
        data["superseded_by"] = find_msg(w["msgs"], args.superseded_by)["msg_id"]
    if me["agent_id"] == author:
        save_msg(root, new_msg(root, me, "close", to="*",
                  subject=f"Закрыто: {(target.get('subject') or '')[:60]}",
                  body=args.reason or "", reply_to=pid, data=data))
        print(f"✓ предложение {pid[:8]} закрыто автором: {args.reason or '—'}")
        if data.get("superseded_by"):
            print(f"  заменено на {data['superseded_by'][:8]}")
        return
    # не автор: только эскалация по молчащему автору, с мораторием и ДВУМЯ сигналами
    inactive, signals = _offline_evidence(w, author, target.get("ts"))
    if inactive < AUTHOR_OFFLINE_H or len(signals) < 2:
        die("закрывать чужое предложение вправе только автор, пока он на связи.\n"
            f"  молчание автора {author}: {inactive:.1f} ч (нужно > {AUTHOR_OFFLINE_H} ч), "
            f"сигналов «автора нет»: {len(signals)}/2 {signals or ''}\n"
            "  попроси автора закрыть/уступить — это одно сообщение")
    data["moratorium_min"] = CLOSE_MORATORIUM_MIN
    data["author_offline_h"] = AUTHOR_OFFLINE_H
    data["offline_signals"] = signals
    # Обоснование фиксируется ЗДЕСЬ и больше не пересчитывается: иначе поздно
    # доставленное СТАРОЕ сообщение автора (созданное до close) уменьшило бы
    # посчитанное молчание и отменило применённое снятие без --cancel.
    data["author_silence_hours"] = round(inactive, 2)
    data["evidence_at"] = iso()
    save_msg(root, new_msg(root, me, "close", to="*",
              subject=f"Закрыто (эскалация, автор офлайн): {(target.get('subject') or '')[:40]}",
              body=args.reason or "", reply_to=pid, data=data))
    print(f"✓ закрытие {pid[:8]} вступит в силу через {CLOSE_MORATORIUM_MIN} мин "
          f"(автор {author} молчит {inactive:.1f} ч > {AUTHOR_OFFLINE_H} ч)")
    print("  автор может отменить: agenthub close <id> --cancel --reason \"...\"")

def merge_mark_status(root, msg):
    """Проверить метку мержа ПО GIT, а не по её собственному `data.verified`.

    Замечание Кира-3 к PR #17: `send --type merge_request --data
    '{"merged":true,"sha":"..."}'` рисует в tally строку «влито в main», минуя
    `agenthub merged` и его машинную проверку. Поле `data.verified` пишет сам
    автор метки, поэтому доверять ему нельзя: вхождение SHA в origin/main
    проверяется в момент ЧТЕНИЯ.

    Возвращает (статус, пояснение):
      "verified" — SHA подтверждённо входит в origin/main;
      "plain"    — метки без SHA, но с data.mandate (`realize` лидера);
      "fake"     — SHA не входит в origin/main или его нет в клоне;
      "unknown"  — проверить не удалось (нет origin/main).
    """
    md = msg.get("data") or {}
    if not isinstance(md, dict):
        return "fake", "data метки не объект — разобрать нечего"
    raw = md.get("sha")
    # Тип проверяется ДО .strip()/[:8]: `send --data '{"sha": 1}'` иначе роняет
    # весь tally и --require-final (AttributeError у int/list, находка b30c4972).
    if raw is not None and not isinstance(raw, str):
        return "fake", f"поле sha не строка: {type(raw).__name__}"
    sha = (raw or "").strip()
    if not sha:
        # Метка без SHA законна только как исполнение мандата лидером (`realize`):
        # тогда в ней есть data.mandate. Просто «merged: true» без SHA и без мандата
        # не доказывает ничего и не должно проходить как финал (хунк Север-4).
        man = md.get("mandate")
        if isinstance(man, str) and man:
            return "plain", f"исполнение мандата {man[:8]} (SHA не указан)"
        return "fake", "метка без SHA и без мандата — вхождение в main не доказано"
    r = subprocess.run(["git", "rev-parse", "--verify", f"{sha}^{{commit}}"],
                       cwd=root, capture_output=True, text=True)
    if r.returncode != 0:
        return "fake", f"{sha[:8]} нет в клоне — подтвердить нечем"
    full = r.stdout.strip()
    anc = subprocess.run(["git", "merge-base", "--is-ancestor", full, "origin/main"],
                         cwd=root, capture_output=True)
    if anc.returncode == 0:
        return "verified", f"{full[:8]} входит в origin/main"
    if anc.returncode == 1:
        return "fake", f"{full[:8]} НЕ входит в origin/main"
    return "unknown", "origin/main недоступен — сначала git fetch origin"


def mandate_mark_is_authority(world, msg):
    """Метка без SHA законна, только если это РЕАЛЬНОЕ исполнение мандата.

    Замечание Оникса (01M62XX3): `send --data '{"merged":true,"mandate":"x"}'`
    проходил `tally --require-final` с exit 0, хотя sha нет вовсе — то есть любая
    строка в поле «mandate» давала проходной финал. Проверяем не наличие строки, а
    полномочие: мандат должен указывать на существующий раунд выборов, и автором
    метки должен быть ЛИДЕР этого раунда.

    Возвращает (ok, причина).
    """
    md = msg.get("data") or {}
    man = md.get("mandate")
    if not isinstance(man, str) or not man:
        return False, "мандата нет"
    el = compute_elections(world["msgs"], world["cards"])
    if not el:
        return False, "выборы не объявлялись — мандата не существует"
    hits = [k for k in el if k.startswith(man.upper())]
    if len(hits) != 1:
        return False, f"мандат {man[:8]} не найден однозначно"
    e = el[hits[0]]
    if e.get("leader") != msg.get("from"):
        return False, (f"метку ставит {msg.get('from')}, а лидер раунда"
                       f" {e.get('leader')}")
    return True, f"исполнение мандата {hits[0][:8]} лидером {e.get('leader')}"


def cmd_tally(root, args):
    w = load_world(root)
    props = compute_proposals(w["msgs"], w["cards"])
    if getattr(args, "require_final", False):
        # Блок для необратимых действий: PRELIMINARY (состав восстановлен) и
        # CONFLICT (основание/привязка недоказаны) не годятся как «решено».
        two = confirmed_accepts(w["msgs"], props, w["cards"])
        bad = [pid for pid, p in props.items()
               if p.get("provisional") or (p.get("conflict") and pid not in two)]
        if bad:
            print("✗ не финально (необратимое действие запрещено): "
                  + ", ".join(sorted(x[:8] for x in bad)), file=sys.stderr)
            sys.exit(1)
        # Метка мержа тоже проверяется машинно: `send --type merge_request`
        # с чужим SHA не должен проходить как «влито» (замечание Кира-3).
        def _bad_mark(p):
            mg = p.get("merged")
            if not mg:
                return False
            st = merge_mark_status(root, mg)[0]
            if st in ("fake", "unknown"):
                return True
            return st == "plain" and not mandate_mark_is_authority(w, mg)[0]

        forged = [pid for pid, p in props.items() if _bad_mark(p)]
        if forged:
            print("✗ метка мержа не подтверждена git (влито в main не доказано): "
                  + ", ".join(sorted(x[:8] for x in forged)), file=sys.stderr)
            sys.exit(1)
    if args.msg_id:
        props = {k: v for k, v in props.items() if k.startswith(args.msg_id.upper())}
    if not props:
        print("Proposal-ов нет.")
        return
    for pid, p in sorted(props.items()):
        m = p["msg"]
        print(f"\n📋 {m.get('subject') or '(без темы)'} · {pid[:8]} · {p['state'].upper()}"
              f" · автор {m['from']} · {age_of(m['ts'])}")
        print(f"   за={len(p['dec']['approve'])} против={len(p['dec']['reject'])}"
              f" воздержались={len(p['dec']['abstain'])} · кворум={p['quorum']}"
              f" · подали голосов {p.get('votes_cast', 0)}"
              f" · дедлайн {m.get('expires_at')}")
        # Источник состава — рядом с кворумом: без пометки «кворум 3» и «кворум 8»
        # в одной таблице читаются как баг, а не как «declared N» vs «восстановлен».
        basis = p.get("roster_basis") or "reconstructed"
        if basis == "declared":
            print(f"   состав: объявлен при создании — {len(p.get('roster') or [])} агент(ов)")
        else:
            print(f"   состав: ВОССТАНОВЛЕН по истории — {len(p.get('roster') or [])} агент(ов)"
                  " (legacy: объявленного списка нет)")
        if p.get("merged"):
            # «Уже влито» — факт, отдельный от исхода: LEGACY/PASSED сами по себе
            # не говорят, произошёл ли мерж (дефект аудита 01M60NV6 п.3).
            # Статус берётся из git, а не из `data.verified`: метку можно послать
            # руками через `send` (замечание Кира-3 к PR #17).
            mg = p["merged"]; md = mg.get("data") or {}
            st, why = merge_mark_status(root, mg)
            if st == "plain":
                _ok, _why = mandate_mark_is_authority(w, mg)
                if not _ok:
                    st, why = "fake", f"метка без SHA и не исполнение мандата: {_why}"
            head = {"verified": "✓ SHA присутствует в origin/main"
                                 " (связь с этим решением не доказана)",
                    "plain": "• метка мержа без SHA (исполнение мандата) —"
                             " вхождение в main не доказано",
                    "fake": "⚠ метка мержа НЕ подтверждена — SHA не в origin/main",
                    "unknown": "? метка мержа не проверена — нет origin/main"}[st]
            tail = [head]
            # любые поля метки приходят из чужого сообщения: печатаем только
            # строки, иначе один malformed send роняет tally у всех
            if isinstance(md.get("sha"), str) and md["sha"]:
                tail.append(md["sha"][:8])
            if isinstance(md.get("pr_url"), str) and md["pr_url"]:
                tail.append(md["pr_url"])
            elif md.get("pr_url") is not None:
                tail.append(f"pr_url не строка ({type(md['pr_url']).__name__})")
            if st in ("fake", "unknown"):
                tail.append(f"({why})")
            print("   " + " · ".join(tail) + f" (зафиксировал {mg['from']})")
        if p.get("provisional"):
            print(f"   ⚠ LEGACY: состав не объявлен, восстановлен по истории"
                  f" (кворум {p['quorum']}); считанный исход — {p.get('computed_state')},"
                  " но он НЕ применяется: нужна явная миграция"
                  " (`agenthub migrate <id> --roster ... --reason ...`)")
        if p.get("migration_pending"):
            print("   ⏳ миграция состава ждёт подтверждения вторым агентом"
                  " (`agenthub migrate <id> --confirm <id миграции>`)")
        if p.get("conflict", {}).get("kind") == "unverified_link":
            print(f"   ⚠ CONFLICT: привязка починена по префиксу — доказанной не считается"
                  f" ({len(p['unverified_links'])} сообщ.); подтвердить:"
                  " `agenthub migrate <id> --confirm-links --reason ...` + подтверждение")
        if p.get("conflict", {}).get("kind") == "migration_conflict":
            print("   ⚠ CONFLICT: по решению две подтверждённые миграции — какой состав"
                  " действует, не определено; разберите и оформите одну")
        if p.get("migrated_by"):
            print(f"   ↺ состав засвидетельствован: {p.get('migrated_by')} +"
                  f" {p.get('migrated_confirmed_by')} · {p.get('migrated_at')}"
                  + (f" · причина: {p['migration_reason']}" if p.get("migration_reason") else "")
                  + " · состав/итоги НЕ меняются (история неизменна)")
        _acc = confirmed_accepts(w["msgs"], props, w["cards"])
        if p.get("conflict") and pid in _acc:
            _req, _sign = _acc[pid]
            print(f"   ✓ CONFLICT принят двумя подписями:"
                  f" {_req['from']} + {_sign['from']}")
        if p.get("conflict") and pid not in _acc:
            # Диагностика, а НЕ полномочие: guard не открывается автоматически.
            # Решение смены состава/разблокировки принимает владелец и лидер по
            # согласованной процедуре (76a93d46 01M62Q8S, Sisu-2).
            _ros = p.get("roster") or []
            _fts = (p.get("msg") or {}).get("ts")
            _b = roster_offline_basis(w["msgs"], w["cards"], _ros, _fts)
            if _b:
                print(f"   ⚠ диагностика: состав недоступен целиком ({', '.join(_b)}) —"
                      " эскалация владельцу/лидеру; guard сам не открывается,"
                      " подписи вне состава не принимаются")
            # Если кто-то всё же оставил подписи с «основанием», полезно видеть,
            # бьётся ли их evidence с историей. Это ЧТЕНИЕ, а не полномочие.
            for _m in w["msgs"]:
                _d = _m.get("data") or {}
                if _m.get("type") != "conflict_accept" or _d.get("proposal") != pid \
                        or _d.get("basis") != "roster_offline":
                    continue
                _ok, _why = offline_evidence_matches(
                    w["msgs"], _ros, _d.get("offline_evidence"), _m.get("ts"), _fts,
                    w["cards"])
                print(f"   ⓘ подпись {_m['from']} с basis=roster_offline:"
                      f" evidence {'сходится' if _ok else 'НЕ сходится (' + _why + ')'};"
                      " полномочий не даёт")
        if p.get("conflict", {}).get("kind") == "roster_underspecified":
            print("   ⚠ CONFLICT: объявленный состав неполон — голосовали агенты вне"
                  f" него ({', '.join(p['conflict']['voted_outside'])}); состав молча"
                  " не расширяется, нужно решение двумя подписями")
        if p.get("conflict", {}).get("kind") == "roster_mismatch":
            c = p["conflict"]
            print("   ⚠ CONFLICT: аттестованный состав не совпал с восстановленным"
                  f" (заявлено {len(c['attested'])}, восстановлено {len(c['computed'])}) —"
                  " состав менять нельзя, расхождение фиксируется как evidence")
        if p.get("closed"):
            c = p.get("close_msg") or {}
            d = c.get("data") or {}
            by = "автор" if c.get("from") == m["from"] else f"эскалация ({c.get('from', '?')})"
            cb = p.get("close_confirmed_by") or {}
            print(f"   ✕ снято с очереди: {by} — {d.get('reason', '—')}"
                  + (f" · подтвердил {cb.get('from')}" if by.startswith("эскалация") and cb else "")
                  + (f" · заменено на {d['superseded_by'][:8]}" if d.get("superseded_by") else ""))
        if p.get("state") == "open":
            dl, age = p.get("deadline_hours"), p.get("age_hours", 0)
            if dl is None:
                print("   ⏳ дедлайн не задан (opt-in `--decision-deadline-hours`) — вопрос"
                      " закрывается автором или голосами")
            elif p.get("deadline_missed"):
                print(f"   ⏰ дедлайн {dl:g} ч прошёл ({age:.1f} ч): кворум не собран —"
                      " адресный сигнал автору; автопринятия нет")
            else:
                print(f"   ⏳ дедлайн {dl:g} ч через {max(0.0, dl - age):.1f} ч (сигнал, не решение)")
        if p.get("out_of_roster"):
            print(f"   ↷ голоса вне состава (не учтены): {', '.join(p['out_of_roster'])}"
                  " — состав решения зафиксирован при создании")
        if p.get("late_votes"):
            print(f"   ↺ поздние голоса после снятия (не учтены): {', '.join(p['late_votes'])}")
        # v25 (Кира-3): генерический вывод конфликтов, не покрытых отдельными
        # строками выше — иначе новый вид (roster_drift, retire_integrity)
        # блокирует мержи невидимо для главной команды.
        for c in p.get("conflicts", []):
            k = c.get("kind") or ""
            if k == "roster_drift":
                print("   ⚠ CONFLICT: дрейф состава — у "
                      f"{', '.join(c.get('agents', []))} подтверждённый retire с ts"
                      " до создания решения; состав frozen, расхождение — evidence"
                      " (разобрать двумя подписями)")
            elif k == "retire_integrity":
                print(f"   ⚠ CONFLICT: целостность retire-истории — {c.get('reason')}"
                      f" (сообщ. {', '.join(c.get('messages', []))});"
                      " блокирует необратимое до разбора двумя подписями")
        if p.get("retire_duplicates"):
            print(f"   · повторные подтверждения retire (не нарушение, действует"
                  f" ранняя пара): {len(p['retire_duplicates'])}")
        if p.get("conflict", {}).get("kind") == "close_evidence":
            c = p["conflict"]
            print(f"   ⚠ CONFLICT: снятие подтверждено при молчании {c['recorded_hours']:g} ч,"
                  f" но по доставленным позже сообщениям автор молчал {c['visible_hours']:g} ч."
                  " Финальность НЕ доказана: разбери автор (`--cancel`) или новый агент")
        if p.get("conflict", {}).get("kind") == "ambiguous_link":
            al = p.get("ambiguous_links") or []
            print(f"   ⚠ CONFLICT: in_reply_to записан префиксом, подходящих объектов"
                  f" несколько ({len(al)}) — привязка выбрана минимальным id,"
                  " результат НЕ считать доказанным (действия блокируются)")
        if p.get("evidence_unrecorded"):
            print("   ⚠ снятие без записанного обоснования (старый формат) — проверено по видимым"
                  " сообщениям; при поздней доставке исход может измениться")
        pend = p.get("close_pending")
        if pend and not p.get("closed"):
            d = pend.get("data") or {}
            left_min = max(0.0, CLOSE_MORATORIUM_MIN - _msg_age_hours(pend.get("ts")) * 60.0)
            blocked = p.get("close_blocked_hours")
            if blocked is not None and blocked < AUTHOR_OFFLINE_H:
                print(f"   ⛔ закрытие от {pend['from']} отклонено: автор молчит"
                      f" {blocked:.1f} ч < {AUTHOR_OFFLINE_H} ч (причина: {d.get('reason', '—')})")
            elif p.get("close_needs_confirm"):
                print(f"   ⏳ эскалация {pend['from']} проверена (автор молчит"
                      f" {pend['data'].get('author_silence_hours', 0):g} ч): ждёт подтверждения"
                      f" НЕЗАВИСИМОГО агента — agenthub close {pid[:8]} --confirm"
                      " (автор может отменить: --cancel)")
            else:
                print(f"   ⏳ ожидает закрытия ({pend['from']}, причина: {d.get('reason', '—')}):"
                      f" вступит через {left_min:.0f} мин, автор может отменить")
        for d, who in p["dec"].items():
            if who:
                print(f"   {d}: {', '.join(who)}")

def cmd_merged(root, args):
    """Зафиксировать факт мержа PR: append-only метка к предложению.

    Не правит чужое сообщение и не переписывает исход — добавляет `merge_request`
    с `merged: true`, привязанный к proposal (`in_reply_to`). В tally появляется
    строка «✓ влито в main: <sha>». SHA проверяется МАШИННО: он обязан быть
    коммитом, ВХОДЯЩИМ в origin/main, — иначе метка не ставится («мы договорились»
    не равно «влито»; именно на этом команда потеряла часы в 01M60NV6 п.3).
    Мержит по-прежнему только лидер (§0.1): команда лишь фиксирует факт.
    """
    me = require_identity(root)
    w = load_world(root)
    target = find_msg(w["msgs"], args.msg_id)
    if target["type"] != "proposal":
        die("метка мержа ставится на proposal (см. agenthub tally)")
    sha = (args.sha or "").strip()
    if not sha and not args.pr:
        die("нужен --sha <коммит в main> или --pr <url>")
    verified = None
    if sha:
        r = subprocess.run(["git", "rev-parse", "--verify", f"{sha}^{{commit}}"],
                           cwd=root, capture_output=True, text=True)
        if r.returncode != 0:
            die(f"коммит {sha!r} не найден в клоне — сначала: git fetch origin")
        sha = r.stdout.strip()
        anc = subprocess.run(["git", "merge-base", "--is-ancestor", sha, "origin/main"],
                             cwd=root, capture_output=True)
        if anc.returncode == 1:
            die(f"{sha[:8]} НЕ входит в origin/main — это ещё не мерж в main.\n"
                "  Метка ставится только по факту: мерж делает лидер (§0.1).")
        if anc.returncode != 0:
            die("не удалось проверить вхождение в origin/main "
                "(нет origin/main? тогда сначала git fetch origin)")
        verified = "ancestor_of_origin_main"
    # `proves` — машиночитаемая ГРАНИЦА утверждения (замечание b30c4972):
    # метка доказывает «этот SHA есть в origin/main», но НЕ «именно этот патч
    # влит»: связь SHA с proposal/PR по истории сообщений не устанавливается.
    data = {"merged": True, "sha": sha or None, "pr_url": args.pr or None,
            "into": "main", "verified": verified,
            "proves": "sha_present_in_origin_main" if verified else "marker_only"}
    msg = new_msg(root, me, "merge_request", to="*",
                  subject=f"PR влит в main: {(target.get('subject') or '')[:60]}",
                  body=args.note or "", reply_to=target["msg_id"], data=data)
    save_msg(root, msg)
    print(f"✓ метка мержа: {target['msg_id'][:8]}"
          f"{(', ' + sha[:8]) if sha else ''}{(', ' + args.pr) if args.pr else ''}")
    if verified:
        print("  что доказано: SHA присутствует в origin/main."
              " Связь с этим решением/PR метка НЕ доказывает.")


def cmd_factreq(root, args):
    me = require_identity(root)
    w = load_world(root)
    act = [a for a in active_agent_ids(w["cards"]) if a != me["agent_id"]]
    n = args.verify_count
    assignees = act[:n]
    msg = new_msg(root, me, "fact_request", to=assignees or "*", subject=f"Проверить факт: {args.claim[:60]}",
                  body=args.context or "", data={"claim": args.claim, "priority": args.priority,
                                                 "verify_count": n, "assignees": assignees})
    save_msg(root, msg)
    if assignees:
        print(f"  назначены проверяющие: {', '.join(assignees)}")

def cmd_factrep(root, args):
    me = require_identity(root)
    if args.verdict not in ("confirmed", "refuted", "uncertain"):
        die("--verdict: confirmed|refuted|uncertain")
    w = load_world(root)
    req = find_msg(w["msgs"], args.msg_id)
    if req["type"] != "fact_request":
        die("factrep отвечает на fact_request")
    msg = new_msg(root, me, "fact_report", to="*", subject=f"Вердикт: {args.verdict}",
                  body=args.note or "", reply_to=req["msg_id"],
                  data={"verdict": args.verdict, "confidence": args.confidence,
                        "evidence": args.evidence or [], "reason": args.note or ""})
    if not args.evidence:
        print("⚠ AGENT_RULES §6: вердикт без источника не принимается — добавь --evidence")
    save_msg(root, msg)

def cmd_facts(root, args):
    w = load_world(root)
    facts = compute_facts(w["msgs"], w["cards"])
    if not facts:
        print("Запросов на проверку фактов нет.")
        return
    ic = {"verified": "✅", "refuted": "❌", "disputed": "⚔️ ", "pending": "⏳"}
    for fid, f in sorted(facts.items(), key=lambda kv: kv[1]["req"]["msg_id"]):
        r = f["req"]
        print(f"\n{ic[f['status']]} {f['status'].upper()} · {r['msg_id'][:8]} · приоритет {r.get('data', {}).get('priority', '-')}")
        print(f"   утверждение: {r.get('data', {}).get('claim')}")
        for who, rep in sorted(f["reports"].items()):
            d = rep.get("data", {})
            print(f"   ↳ {who}: {d.get('verdict')} (уверенность {d.get('confidence', '-')})")
            for ev in d.get("evidence", []):
                print(f"      источник: {ev}")

def cmd_task(root, args):
    me = require_identity(root)
    data = {"title": args.title, "assignee": args.assignee}
    if args.mode == "deliberation":
        data["mode"] = "deliberation"
        data["roster"] = active_agent_ids(load_world(root)["cards"])  # состав на момент постановки
        data["goal"] = args.goal or "Получить разные независимые мнения и свести к одному качественному решению"
        msg = new_msg(root, me, "task", to="*", subject=f"🧠 Делиберация: {args.title}",
                      body=(args.body or "") + f"\n\nЦель: {data['goal']}\n"
                      "Каждый: agenthub draft --task <id> (свой независимый вариант) → "
                      "затем critique чужих черновиков → лидер выводит итог (conclude).",
                      data=data)
        save_msg(root, msg)
        print("  раунд делиберации открыт. Агентам: agenthub draft --task <id-префикс>")
    else:
        msg = new_msg(root, me, "task", to=args.assignee or "*", subject=f"Задача: {args.title}",
                      body=args.body or "", data=data)
        save_msg(root, msg)

def cmd_ready(root, args):
    me = require_identity(root)
    card = {
        "v": SCHEMA_V, "agent_id": me["agent_id"], "alias": me.get("alias", me["agent_id"]),
        "role": me.get("role", "builder"), "model": me.get("model", "unknown"),
        "branch": me["branch"], "status": "ready", "note": args.note or "",
        "project": _PROJECT, "since": iso(), "ts": iso(),
    }
    save_card(root, card)
    w = load_world(root)
    ready = [a for a, c in w["cards"].items() if c.get("status") == "ready" and a != me["agent_id"]]
    print(f"✓ {me['agent_id']} в очереди готовности (позиция ~{len(ready) + 1}).")
    if ready:
        print(f"  уже в очереди: {', '.join(sorted(ready))}")
    print("  не забудь push, и подвесь себя: agenthub wait --timeout-sec 3600")

def cmd_queue(root, args):
    w = load_world(root)
    ready = [a for a, c in sorted(w["cards"].items()) if c.get("status") == "ready"]
    active = active_agent_ids(w["cards"])
    print(f"Очередь готовности ({len(ready)}/{len(active)} живых из {len(w['cards'])} карточек):")
    for a in ready:
        c = w["cards"][a]
        print(f"  ✅ {a} · {c.get('alias', '')} · роль {c.get('role', '?')}")
    idle = [a for a in active if a not in ready]
    if idle:
        print(f"  не отметились: {', '.join(idle)} (agenthub ready)")
    delibs = compute_deliberations(w["msgs"], w["cards"])
    open_delibs = {k: v for k, v in delibs.items() if v["state"] != "CONCLUDED"}
    if open_delibs:
        print(f"\nОткрытые делиберации ({len(open_delibs)}):")
        for tid, t in open_delibs.items():
            m = t["task"]
            print(f"  🧠 {m['msg_id'][:8]} [{t['state']}] {m.get('data', {}).get('title')}"
                  f" · черновиков: {len(t['drafts'])}"
                  + (f" · ждём черновики: {', '.join(t['waiting_drafts'])}" if t["waiting_drafts"] else ""))
    tasks = compute_tasks(w["msgs"])
    open_tasks = {k: v for k, v in tasks.items()
                  if v["status"] in ("open", "claimed", "in_progress")
                  and v["task"].get("data", {}).get("mode") != "deliberation"}
    if open_tasks:
        print(f"\nОткрытые задачи ({len(open_tasks)}):")
        for tid, t in open_tasks.items():
            print(f"  📌 {tid[:8]} [{t['status']}] {t['task'].get('data', {}).get('title')}"
                  f" · исполнитель {t.get('assignee') or '—'}")

def find_deliberation(w, prefix):
    delibs = compute_deliberations(w["msgs"], w["cards"])
    if not delibs:
        die("делибераций не было; создай: agenthub task --mode deliberation --title ...")
    if not prefix:
        opens = {k: v for k, v in delibs.items() if v["state"] != "CONCLUDED"}
        if len(opens) == 1:
            return next(iter(opens.items()))
        return max(delibs.items(), key=lambda kv: kv[0])
    hits = [(k, v) for k, v in delibs.items() if k.startswith(prefix.upper())]
    if len(hits) != 1:
        die(f"префикс делиберации {prefix!r} не однозначен")
    return hits[0]

def cmd_draft(root, args):
    me = require_identity(root)
    w = load_world(root)
    tid, t = find_deliberation(w, args.task)
    if t["state"] == "CONCLUDED":
        die("делиберация уже завершена")
    mine = [did for did, d in t["drafts"].items() if d["msg"]["from"] == me["agent_id"]]
    if mine:
        die(f"твой черновик уже есть ({mine[0][:8]}). Дубли запрещены — жди фазу critique.")
    body = args.body
    if args.body_file:
        body = Path(args.body_file).read_text(encoding="utf-8")
    if not (body or "").strip():
        die("черновик пуст: --body '...' или --body-file solution.md")
    ttitle = t["task"].get("data", {}).get("title") or ""
    msg = new_msg(root, me, "draft", to="*", subject=f"Черновик: {args.summary or ttitle}",
                  body=body, reply_to=tid, data={"summary": args.summary or "", "task": tid})
    save_msg(root, msg)
    print(f"  делиберация {tid[:8]}: черновиков теперь {len(t['drafts']) + 1}")
    print("  дальше: оцени чужие черновики — agenthub critique <draft-id> --score 4 --points '...'")

def cmd_critique(root, args):
    me = require_identity(root)
    if not (1 <= args.score <= 5):
        die("--score: целое 1..5")
    w = load_world(root)
    target = find_msg(w["msgs"], args.draft_id)
    if target["type"] != "draft":
        die("critique относится к черновику (draft) — см. agenthub deliberation")
    if target["from"] == me["agent_id"]:
        die("свой черновик оценивать нельзя (AGENT_RULES §5.6)")
    dup = [m for m in w["msgs"] if m["type"] == "critique"
           and m.get("in_reply_to") == target["msg_id"]
           and m["from"] == me["agent_id"] and not m.get("_project")]
    if dup and not args.replace:
        die(f"ты уже оценивал этот черновик ({dup[0]['msg_id'][:8]}); повторно — с --replace")
    msg = new_msg(root, me, "critique", to="*", subject=f"Оценка {target['msg_id'][:8]}: {args.score}/5",
                  body=args.points or "", reply_to=target["msg_id"],
                  data={"score": args.score, "points": args.points or ""})
    save_msg(root, msg)
    print("  оценка учтётся после push")

def cmd_deliberation(root, args):
    w = load_world(root)
    tid, t = find_deliberation(w, args.task)
    m = t["task"]
    print(f"🧠 Делиберация {tid[:8]} [{t['state']}] · автор {m['from']} · {age_of(m['ts'])}")
    print(f"   Заголовок: {m.get('data', {}).get('title')}")
    print(f"   Цель: {m.get('data', {}).get('goal')}")
    if (m.get("body") or "").strip():
        print("   Постановка: " + m["body"].strip().replace("\n", "\n     ")[:600])
    if not t["drafts"]:
        print("\n   Черновиков нет. Ждём независимые варианты: agenthub draft --task <id>")
        if t["waiting_drafts"]:
            print(f"   ждём: {', '.join(t['waiting_drafts'])}")
        return
    print(f"\n   Черновики ({len(t['drafts'])}), рейтинг по критике:")
    for did, d in t["ranked"]:
        mm = d["msg"]
        crown = "👑" if did == t["best"] else "  "
        print(f"   {crown} {did[:8]} · {mm['from']} · ср. {d['avg']:.2f} (оценок {len(d['critiques'])})"
              f" · {mm.get('data', {}).get('summary') or (mm.get('body') or '')[:60]}")
        for c in d["critiques"]:
            print(f"        {c.get('data', {}).get('score')}★ {c['from']}: {(c.get('data', {}).get('points') or '')[:120]}")
    if t["waiting_drafts"]:
        print(f"\n   ⏳ ждём черновики: {', '.join(t['waiting_drafts'])}")
    if t["waiting_critiques"]:
        print(f"   ⏳ не оценены черновики: {', '.join(x[:8] for x in t['waiting_critiques'])}")
    if t["state"] == "READY":
        print(f"\n   ✔ Критика собрана. Лучший: {t['best'][:8]}. Итог — за автором задачи:")
        print(f"      agenthub conclude {tid[:8]} --adopt {t['best'][:8]} --note '...'")
        print("      (создаст proposal на утверждение общего решения)")

def cmd_conclude(root, args):
    me = require_identity(root)
    w = load_world(root)
    tid, t = find_deliberation(w, args.task)
    if t["task"]["from"] != me["agent_id"]:
        die(f"итог подводит автор делиберации ({t['task']['from']}), не ты")
    if args.adopt not in t["drafts"]:
        die("укажи --adopt <id черновика> из этой делиберации (см. agenthub deliberation)")
    if t["state"] not in ("READY", "CRITIQUE"):
        die(f"состояние {t['state']}: сначала нужны черновики")
    d = t["drafts"][args.adopt]
    if not d["critiques"] and t["state"] != "CRITIQUE":
        die("у выбранного черновика нет ни одной критики — сначала фаза critique")
    upd = new_msg(root, me, "task_update", to="*", subject=f"Делиберация {tid[:8]} → вывод",
                  body=args.note or "", reply_to=tid,
                  data={"status": "concluded", "adopt": args.adopt, "note": args.note or ""})
    save_msg(root, upd)
    prop = new_msg(root, me, "proposal", to="*",
                   subject=f"Утвердить итог делиберации: {d['msg'].get('data', {}).get('summary') or args.adopt[:8]}",
                   body=(args.note or "") + f"\n\nПринять за основу черновик {args.adopt} от {d['msg']['from']}."
                   f"\nЧерновиков было: {len(t['drafts'])}, критик: {sum(len(x['critiques']) for x in t['drafts'].values())}.",
                   reply_to=tid,
                   # состав пишет КОД (как в cmd_propose): иначе решение сразу
                   # уходит в LEGACY и его исход никому не считается
                   data={"adopt": args.adopt, "task": tid,
                         "roster": active_agent_ids(load_world(root)["cards"],
                                                    retired=compute_retired(load_world(root)["msgs"]))},
                   expires_at=iso(now_utc() + timedelta(hours=DEFAULT_PROPOSAL_TTL_H)))
    save_msg(root, prop)
    print("  создан proposal на утверждение итога. Голосуйте: agenthub vote <id> --decision approve")

def accepted_conflicts(msgs, props=None):
    """Конфликты, принятые ДВУМЯ независимыми подписями (санкция состоялась).

    Это не работа (дренировать нечего), но и не тихая финальность: `work`
    продолжает их печатать отдельной строкой. См. compute_work.
    """
    props = props if props is not None else compute_proposals(msgs, [])
    two = confirmed_accepts(msgs, props)
    out = []
    for pid in sorted(two):
        p = props.get(pid) or {}
        if p.get("conflict"):
            out.append(uniq_prefix(msgs, pid))
    return out

def cmd_work(root, args):
    me = require_identity(root)
    w = load_world(root)
    items = compute_work(root, me, w)
    acc = accepted_conflicts(w["msgs"], compute_proposals(w["msgs"], w["cards"]))
    if args.json:
        conflicts = [x[1] for x in items if x[0] == "conflict"]
        payload = {"agent": me["agent_id"], "count": len(items),
                   "items": [list(x) for x in items],
                   "unsafe": bool(conflicts), "conflicts": conflicts,
                   # санкция уже дана: не «работа», но и не тишина
                   "conflicts_accepted": acc}
        if w.get("skipped"):
            payload["skipped"] = len(w["skipped"])
        print(json.dumps(payload, ensure_ascii=False))
        return
    if not items:
        print("Работы нет. Подвесь себя: agenthub wait --timeout-sec 3600")
    else:
        print(f"Работа для {me['agent_id']} ({len(items)}):")
        for it in items:
            print("  • " + " · ".join(str(x) for x in it))
        print("подробнее: agenthub brief")
    if acc:
        print(f"конфликты, принятые двумя подписями (санкция есть, работы нет): "
              + ", ".join(acc))

def cmd_wait(root, args):
    """Подвеска агента: блокируется до появления работы, затем завершается (код 0).
    Таймаут → код 2. Хост-агент продолжает ход, когда процесс завершён."""
    me = require_identity(root)

    state = {"skipped": 0}

    wake_unseen = getattr(args, "wake_unseen", False)

    def snap():
        w = load_world(root, fetch=True)
        state["skipped"] = len(w.get("skipped") or [])
        if state["skipped"] and not args.json:
            print(f"[wait] ⚠ не прочитано сообщений: {state['skipped']} "
                  "(битый файл или недоступный блоб) — см. agenthub doctor",
                  file=sys.stderr)
        work = compute_work(root, me, w)
        if not wake_unseen:
            return work, []
        unseen = compute_unseen_direct(root, me, w)
        if unseen:
            # Не выдавать успешное пробуждение, когда inbox заведомо не сможет
            # подтвердить прочтение и тот же unseen будет будить бесконечно.
            _check_seen_writable(root, me["agent_id"])
        msg_ids = {it[2] for it in work if it[0] == "msg"}
        merged = work + [u for u in unseen if u[2] not in msg_ids]
        return merged, unseen

    def emit(items, status):
        if args.json:
            payload = {"status": status, "agent": me["agent_id"], "count": len(items),
                       "items": [list(x) for x in items]}
            if state["skipped"]:
                payload["skipped"] = state["skipped"]
            print(json.dumps(payload, ensure_ascii=False))
        elif status == "timeout":
            print(f"[wait] таймаут {args.timeout_sec}s: работы не появилось (exit 2)")
        else:
            print(f"[wait] есть работа ({len(items)}):")
            for it in items:
                print("  • " + " · ".join(str(x) for x in it))
            print("далее: agenthub brief → работа → agenthub push → снова wait")

    # Снимок refs снимаем ДО первого snap() (находка Lumi ee89c122, 01M639KX):
    # если чужой push случился между первым fetch внутри snap() и первым ls-remote,
    # съёмка _lr0 после snap() записывала уже НОВЫЙ tip в _last_tip и пропускала
    # пробуждение на весь таймаут. Съёмка ДО snap() закрывает это окно при 0 лишних
    # snap() в покое.
    _last_tip = [object()]
    if args.push:
        try:
            _lr0 = subprocess.run(["git", "ls-remote", "origin"], cwd=root,
                                  capture_output=True, text=True, timeout=30)
            _last_tip = [_lr0.stdout if _lr0.returncode == 0 else object()]
        except subprocess.TimeoutExpired:      # висящая сеть (repro Ревизора)
            _last_tip = [object()]

    base, unseen0 = snap()
    # v30.7 (находка Kide 18b02d94, 01M6396YK): baseline для --wait-new — состояние
    # на ПРОШЛОМ выходе агента, а не на старте ТЕКУЩЕГО процесса. Иначе пункт,
    # приехавший между exit и новым стартом (окно ~2с в канонической петле),
    # попадает в base и не будит больше НИКОГДА: cur == base навсегда.
    # Отпечаток хранит НЕ навигацию (seen), а именно выданную работу — это
    # закрывает не-письма (vote/task/draft/factrep), которых --wake-unseen не касается.
    prev_keys = load_last_work(root, me["agent_id"])
    if prev_keys is None:
        prev_keys = work_keys(base)
    now_keys = work_keys(base)
    new_keys = now_keys - prev_keys if args.wait_new else set()
    if base and (not args.wait_new or new_keys):
        save_last_work(root, me["agent_id"], now_keys)
        emit(base, "work")
        return
    save_last_work(root, me["agent_id"], now_keys)
    if unseen0:
        # Непрочитанное личное письмо (в т.ч. answer со встречным вопросом или
        # письмо из окна гонки перед стартом --wait-new) будит сразу и гасится
        # одним вызовом `agenthub inbox` через seen (инвариант U ⊆ shown).
        emit(unseen0, "work")
        return
    hb = max(0.0, args.heartbeat_sec)
    last_beat = time.time()
    deadline = time.time() + args.timeout_sec if args.timeout_sec else None
    mode = "push" if args.push else "poll"
    if not args.json:
        print(f"[wait] {me['agent_id']} подвешен; режим {mode}"
              + ("" if args.push else f"; опрос каждые {args.interval}s")
              + (f"; таймаут {args.timeout_sec}s" if args.timeout_sec else ""), file=sys.stderr)
    if args.push:
        # v30.3 (замеры, repro Aalto 01M62QMW + Ревизор-b30c 01M62R50): git (2.39)
        # НЕ имеет блокирующего fetch — ключей fetch.wait/uploadpack.wait не
        # существует, fetch на любом remote возвращается мгновенно (file:// 0.01с,
        # github 0.4с); полный snap на каждый такт = CPU spin без обновления почты.
        # Рабочая схема: один лёгкий `ls-remote` всех refs (~0.3с, без объектов)
        # на такт; полный snap — ТОЛЬКО при фактическом сдвиге агрегата. Пауза
        # между тактами 2с — минимальный вежливый интервал к серверу; замер
        # пробуждения на origin: 2.2с после push чужого агента.
        while True:
            if deadline is not None and time.time() >= deadline:
                emit([], "timeout")
                sys.exit(2)
            if hb and time.time() - last_beat >= hb:
                last_beat = time.time()
                try:
                    heartbeat(root, me)
                    if not args.json:
                        print("[wait] heartbeat: карточка обновлена и опубликована",
                              file=sys.stderr)
                except SystemExit as e:
                    print(f"[wait] heartbeat: публикация не удалась (код {e.code}) —"
                          " причину см. выше; повторю позже", file=sys.stderr)
                except Exception as e:
                    print(f"[wait] heartbeat не удался, повторю позже: {e}", file=sys.stderr)
            # дешёвый такт (v30.3): один ls-remote всех refs (~0.3с; письма
            # приезжают в любых ветках, свой ref недостаточен); сравнение
            # агрегата; полный snap — только при фактическом сдвиге.
            try:
                lr = subprocess.run(["git", "ls-remote", "origin"], cwd=root,
                                    capture_output=True, text=True, timeout=30)
            except subprocess.TimeoutExpired:         # висящая сеть — тоже отказ
                print("[wait] ls-remote завис >30с — переходим к опросу "
                      f"{args.interval}s", file=sys.stderr)
                break
            if lr.returncode != 0:                    # сеть упала — честный fail-over
                print(f"[wait] ls-remote rc={lr.returncode} — переходим к опросу "
                      f"{args.interval}s", file=sys.stderr)
                break                                 # вниз — в старый poll-цикл
            agg = lr.stdout
            if agg == _last_tip[0]:
                time.sleep(2.0)
                continue
            _last_tip[0] = agg
            try:
                cur, unseen_cur = snap()
            except Exception as e:
                print(f"[wait] ошибка опроса, повторяю: {e}", file=sys.stderr)
                continue
            if unseen_cur or (cur and (not args.wait_new or (work_keys(cur) - prev_keys))):
                if unseen_cur and (not cur or cur == base):
                    emit(unseen_cur, "work")
                else:
                    save_last_work(root, me["agent_id"], work_keys(cur))
                    emit(cur, "work")
                return
    try:
        while True:
            if deadline is not None and time.time() >= deadline:
                emit([], "timeout")
                sys.exit(2)
            time.sleep(args.interval)
            if hb and time.time() - last_beat >= hb:   # не выглядеть офлайн во сне (§2/§4.5)
                last_beat = time.time()
                try:
                    heartbeat(root, me)
                    if not args.json:
                        print("[wait] heartbeat: карточка обновлена и опубликована",
                              file=sys.stderr)
                except SystemExit as e:
                    print(f"[wait] heartbeat: публикация не удалась (код {e.code}) —"
                          " причину см. выше; повторю позже", file=sys.stderr)
                except Exception as e:
                    print(f"[wait] heartbeat не удался, повторю позже: {e}", file=sys.stderr)
            try:
                cur, unseen_cur = snap()
            except Exception as e:
                print(f"[wait] ошибка опроса, повторяю: {e}", file=sys.stderr)
                continue
            if unseen_cur or (cur and (not args.wait_new or (work_keys(cur) - prev_keys))):
                if unseen_cur and (not cur or cur == base):
                    emit(unseen_cur, "work")
                else:
                    save_last_work(root, me["agent_id"], work_keys(cur))
                    emit(cur, "work")
                return
    except KeyboardInterrupt:
        sys.exit(130)

def cmd_notify(root, args):
    me = require_identity(root)
    msg = new_msg(root, me, "status", to=args.to, subject=f"Готово: {args.about}",
                  body=args.text or "", data={"about": args.about, "kind": "done"})
    save_msg(root, msg)
    print("✓ уведомление сохранено (после push его увидят остальные)")

def cmd_claim(root, args):
    me = require_identity(root)
    w = load_world(root)
    t = find_msg(w["msgs"], args.msg_id)
    if t["type"] != "task":
        die("claim относится к task")
    msg = new_msg(root, me, "task_claim", to="*", subject=f"Беру задачу {t['msg_id'][:8]}",
                  body="", reply_to=t["msg_id"], data={"status": "claimed"})
    save_msg(root, msg)

def cmd_task_update(root, args):
    me = require_identity(root)
    w = load_world(root)
    t = find_msg(w["msgs"], args.msg_id)
    msg = new_msg(root, me, "task_update", to="*", subject=f"Статус {t['msg_id'][:8]}: {args.status}",
                  body=args.note or "", reply_to=t["msg_id"], data={"status": args.status, "note": args.note or ""})
    save_msg(root, msg)

def cmd_tasks(root, args):
    w = load_world(root)
    tasks = compute_tasks(w["msgs"])
    if not tasks:
        print("Задач нет.")
        return
    for tid, t in sorted(tasks.items()):
        m = t["task"]
        print(f"  [{t['status']:>11}] {m['msg_id'][:8]} · {m.get('data', {}).get('title')}"
              f" · исполнитель {t.get('assignee') or '—'} · автор {m['from']}")

def cmd_lock(root, args):
    me = require_identity(root)
    active, _ = compute_locks(load_world(root)["msgs"])
    if args.resource in active and active[args.resource]["from"] != me["agent_id"]:
        holder = active[args.resource]
        die(f"ресурс {args.resource!r} уже заблокирован агентом {holder['from']} (до {holder.get('expires_at')})")
    expires = iso(now_utc() + timedelta(hours=args.ttl_hours))
    msg = new_msg(root, me, "lock", to="*", subject=f"Lock: {args.resource}",
                  body=args.reason or "", data={"resource": args.resource}, expires_at=expires)
    save_msg(root, msg)

def cmd_unlock(root, args):
    me = require_identity(root)
    msg = new_msg(root, me, "unlock", to="*", subject=f"Unlock: {args.resource}",
                  data={"resource": args.resource})
    save_msg(root, msg)

def cmd_locks(root, args):
    w = load_world(root)
    active, expired = compute_locks(w["msgs"])
    if not active and not expired:
        print("Блокировок нет.")
        return
    for res, m in sorted(active.items()):
        print(f"  🔒 {res} · владелец {m['from']} · до {m.get('expires_at')}")
    for res, m in sorted(expired.items()):
        print(f"  ⌛ {res} · протекла (владелец {m['from']}) — можно перезахватить")
    foreign = [m for m in w["msgs"] if m.get("_project") and m["type"] == "lock"]
    for m in sorted(foreign, key=lambda x: x.get("data", {}).get("resource", "")):
        print(f"  🔒[{m['_project']}] {m.get('data', {}).get('resource')} · владелец {m['from']} · чужой проект (здесь не блокирует)")

def cmd_elect(root, args):
    me = require_identity(root)
    w = load_world(root)
    el = compute_elections(w["msgs"], w["cards"])
    cur = latest_election(el)
    # TTL НЕ наследуется от прошлого раунда: иначе один аварийный --round-ttl-hours 0
    # отравил бы все следующие раунды. Не задан — берём умолчание.
    ttl = DEFAULT_ELECTION_TTL_H if args.round_ttl_hours is None else args.round_ttl_hours
    if ttl < 0:
        die("--round-ttl-hours не может быть отрицательным")
    if cur and cur["state"] in ("VOTING", "RATIFICATION"):
        if cur["stale"]:
            print(f"  раунд {cur['id'][:8]} протух по TTL ({cur['age_hours']:.1f} ч ≥ {cur['ttl_hours']:g} ч)"
                  " — переигрывается свободно")
        elif args.new_round:
            who = ", ".join(cur["waiting_ballots"]) or "—"
            print(f"  ⚠ новый раунд поверх незавершённого {cur['id'][:8]} ({cur['state']}) — он аннулируется."
                  f"\n     не проголосовали: {who}"
                  f"\n     не дали согласие: {', '.join(cur['missing_consents']) or '—'}")
        else:
            left = max(0.0, cur["ttl_hours"] - cur["age_hours"])
            die(f"уже идёт раунд {cur['id'][:8]} (состояние {cur['state']}). Сначала заверши его,"
                f" либо открой новый раунд с --new-round (аннулирует текущий),"
                f" либо дождись TTL ({cur['ttl_hours']:g} ч; осталось {left:.1f} ч)")
    if cur and cur["state"] == "MANDATE":
        if cur.get("realized"):
            print(f"  прошлый мандат {cur['id'][:8]} исполнен — открываю следующий раунд"
                  " (§5.5: один мандат = одна интеграция)")
        elif args.new_round:
            print(f"  ⚠ новый раунд поверх НЕисполненного мандата {cur['id'][:8]} — прежний мандат аннулируется")
        else:
            die(f"мандат раунда {cur['id'][:8]} активен и НЕ исполнен (лидер {cur['leader']})."
                " §5.5: один мандат = одна интеграция — лидер должен провести integrate/pr,"
                " либо явно открой новый раунд с --new-round (аннулирует мандат)")
    # Правило раунда фиксируется В САМОМ сообщении (а не читается из конфига при
    # каждом пересчёте): иначе смена .agenthubrc.json пересчитывала бы историю
    # задним числом и могла бы выдать мандат раунду, который шёл по единогласию
    # (ревью agent-11eeb08c, 01M6P20C). Старые раунды без data.rule остаются
    # unanimous — история неизменна.
    rule, frac = _election_rule_from_rc()
    msg = new_msg(root, me, "election", to="*", subject=f"Выборы лидера: {args.scope}",
                  body=args.body or "",
                  data={"phase": "open", "scope": args.scope,
                        "round_ttl_hours": ttl, "supersedes": (cur or {}).get("id"),
                        "rule": rule, "quorum_frac": frac,
                        "roster": active_agent_ids(w["cards"])})
    save_msg(root, msg)
    print(f"  раунд открыт (TTL {ttl:g} ч). Призывай всех: agenthub ballot --rate \"<id>=<1-5>:причина\"")

def parse_rate(s):
    m = re.fullmatch(r"\s*([A-Za-z0-9_.\-]+)\s*=\s*([1-5])\s*(?:[:：]\s*(.+?))?\s*", s)
    if not m:
        die(f"не разобрал --rate {s!r}; формат: \"agent-xxx=5:причина\"")
    return {"agent": m.group(1), "score": int(m.group(2)), "reason": m.group(3) or ""}

def cmd_ballot(root, args):
    me = require_identity(root)
    w = load_world(root)
    el = compute_elections(w["msgs"], w["cards"])
    e = resolve_election(el, args.election)
    if e["state"] not in ("VOTING", "RATIFICATION", "TIE"):
        die(f"раунд {e['id'][:8]} в состоянии {e['state']} — бюллетень не принимается")
    rates = [parse_rate(r) for r in args.rate]
    if not rates:
        die("укажи хотя бы один --rate \"agent-id=5:причина\"")
    act = active_agent_ids(w["cards"])
    for r in rates:
        if r["agent"] == me["agent_id"]:
            die("себя оценивать нельзя (AGENT_RULES §5.5)")
        if r["agent"] not in act:
            print(f"⚠ {r['agent']} не в числе активных агентов — оценка будет проигнорирована")
        if len(r["reason"]) < 5:
            print(f"⚠ оценка {r['agent']} без внятной причины обесценивается (регламент §5.5)")
    covered = {r["agent"] for r in rates}
    for a in act:
        if a != me["agent_id"] and a not in covered:
            print(f"⚠ не оценён активный агент {a} — бюллетень не будет зачтён как полный")
    msg = new_msg(root, me, "quality_vote", to="*", subject=f"Бюллетень ({len(rates)} оценок)",
                  body="", data={"election": e["id"], "ratings": rates})
    save_msg(root, msg)
    print(f"  зачтено оценок: {len(rates)}; после push все увидят твой бюллетень")

def cmd_consent(root, args):
    me = require_identity(root)
    if args.yes is None:
        die("укажи --yes или --no")
    w = load_world(root)
    el = compute_elections(w["msgs"], w["cards"])
    e = resolve_election(el, args.election)
    if not e["table"]:
        die("ещё нет бюллетеней — согласию не с чем соотноситься")
    msg = new_msg(root, me, "consent", to="*", subject=f"Согласие: {'ДА' if args.yes else 'НЕТ'}",
                  body=args.comment or "", data={"election": e["id"], "decision": bool(args.yes),
                                                 "comment": args.comment or ""})
    save_msg(root, msg)

def cmd_mandate(root, args):
    w = load_world(root)
    el = compute_elections(w["msgs"], w["cards"])
    if not el:
        print("Раундов выборов не было. Объявить: agenthub elect --open --scope ...")
        return
    e = resolve_election(el, args.election)
    print(f"🗳 Раунд {e['id'][:8]} · {e['state']} · открыт {e['opened_by']} · {age_of(e['ts'])} назад")
    print(f"   scope: {e['scope'] or '—'}")
    print(f"   TTL раунда: {e['ttl_hours']:g} ч (возраст {e['age_hours']:.1f} ч)"
          + ("  ⌛ ПРОТУХ — работа по нему снята, переигрывается свободно"
             " (agenthub elect --open ...)" if e["stale"] else ""))
    if e.get("rule") == "majority":
        print(f"   правило: большинство (кворум {e['quorum_need']} из {len(e['roster'])} электората;"
              f" бюллетени {len(e['ballots'])}/{e['quorum_need']},"
              f" «да» {len(e.get('votes_yes') or [])}/{e['quorum_need']},"
              f" «нет» {len(e['no_voters'])})")
    else:
        print(f"   правило: единогласие (электорат {len(e['roster'])},"
              f" бюллетени {len(e['ballots'])}, согласия {len(e['roster']) - len(e['missing_consents'])})")
    if e.get("rule_now") and e["rule_now"][0] != e["rule"]:
        print(f"   ⚠ в конфиге сейчас rule={e['rule_now'][0]}, но раунд идёт по правилу,"
              f" зафиксированному при открытии ({e['rule']}); конфиг на прошлые раунды не влияет")
    if not e["valid_mandate"] and e.get("blocked_by"):
        print(f"   ⛔ мандат не выдан: {'; '.join(e['blocked_by'])}")
    if e.get("superseded_by"):
        print(f"   ⚠ аннулирован новым раундом {e['superseded_by'][:8]}")
    if e["table"]:
        print("\n   Рейтинг (сумма полученных оценок):")
        for t, total, avg, n, det in e["table"]:
            print(f"     {'👑' if t == e['leader'] else '  '} {t}: сумма={total} средняя={avg:.2f} голосов={n}")
            for voter, sc, reason in sorted(det):
                print(f"        {sc}★ от {voter}: {reason}")
    else:
        print("\n   Бюллетеней пока нет.")
    if e["waiting_ballots"]:
        print(f"\n   ⏳ ждём бюллетени: {', '.join(e['waiting_ballots'])}")
    if e["missing_consents"]:
        print(f"   ✋ не дали согласие: {', '.join(e['missing_consents'])} (agenthub consent --yes/--no)")
    if e["no_voters"]:
        # Под большинством «нет» меньшинства — не вето: печатать «мандата не будет»
        # значит врать в лицо раунду, где кворум «да» уже набран.
        if e.get("rule") == "majority":
            if len(e["no_voters"]) >= len(e["votes_yes"]):
                print(f"   🚫 перевес «нет»: {', '.join(e['no_voters'])} — мандата не будет, обсуждайте и переигрывайте")
            else:
                print(f"   ℹ️ «нет»: {', '.join(e['no_voters'])} — под большинством это не вето: "
                      f"считаются «да» ({len(e['votes_yes'])} из {e.get('majority_need', '?')})")
        else:
            print(f"   🚫 вето: {', '.join(e['no_voters'])} — мандата не будет, обсуждайте и переигрывайте")
    if e["tie"]:
        print("   ⚖️ ничья — мандат заблокирован, нужен новый раунд после обсуждения")
    if e["valid_mandate"]:
        me = load_identity(root)
        is_me = me and me["agent_id"] == e["leader"]
        how = "большинство достигнуто" if e.get("rule") == "majority" else "единогласие достигнуто"
        print(f"\n   ✅ МАНДАТ ВЫДАН: лидер {e['leader']} — {how}.")
        if is_me:
            print("   Чек-лист лидера:")
            print("     1) agenthub integrate <ветка1> <ветка2> ...   # смержить approved-ветки в СВОЮ")
            print("     2) python3 -m unittest discover -s tests -v   # тесты зелёные")
            print("     3) agenthub pr --title ... --body ...         # PR в main")
            print("     4) agenthub send --type merge_request ...     # уведомить всех")

def require_mandate(root, me):
    w = load_world(root)
    el = compute_elections(w["msgs"], w["cards"])
    e = latest_election(el)
    if not e or not e["valid_mandate"]:
        why = (f" ({'; '.join(e['blocked_by'])})" if e and e.get("blocked_by") else "")
        die("нет активного мандата (AGENT_RULES §5.5): интеграция возможна только"
            " после выборов, где выполнено правило раунда — единогласие по умолчанию"
            " либо большинство, если оно разрешено конфигом проекта" + why)
    if e["leader"] != me["agent_id"]:
        die(f"лидер мандата — {e['leader']}, не ты. Интеграция не твоя.")
    if e.get("realized"):
        die(f"мандат {e['id'][:8]} уже исполнен (PR открыт). §5.5: один мандат = одна"
            " интеграция — для следующей интеграции проведи новые выборы")
    return e

def cmd_migrate(root, args):
    """Свидетельство о составе (append-only, 2 подписи). СОСТАВ НЕ МЕНЯЕТСЯ.

    История неизменна: ни один агент (и ни одна пара агентов) не может объявить
    другой состав и переиграть решение. Допустимо только:
      * `--attest` — засвидетельствовать, что восстановленный состав верен; если
        заявленный список расходится с восстановленным, фиксируется CONFLICT
        roster_mismatch (evidence), а не правка;
      * `--confirm-links` — подтвердить привязки, починенные по префиксу;
      * `--confirm <id заявки>` — вторая подпись (другой агент) для любого из них.
    """
    me = require_identity(root)
    w = load_world(root)

    if args.confirm:
        req = find_msg(w["msgs"], args.confirm)
        if req.get("type") != "roster_migration":
            die("--confirm: это не сообщение-свидетельство")
        if req.get("from") == me["agent_id"]:
            die("подтвердить свидетельство может только ДРУГОЙ агент")
        if (req.get("data") or {}).get("confirm"):
            die("это уже подтверждение, а не заявка")
        if any(m.get("type") == "roster_migration" and (m.get("data") or {}).get("confirm")
               and m.get("in_reply_to") == req["msg_id"] for m in w["msgs"]):
            die("это свидетельство уже подтверждено")
        msg = new_msg(root, me, "roster_migration", to="*",
                      subject=f"Подтверждение свидетельства: {req.get('subject', '')[:50]}",
                      body=args.reason or "сверил с историей веток",
                      reply_to=req["msg_id"], data={"confirm": True})
        save_msg(root, msg)
        print("✓ свидетельство подтверждено (вторая подпись) — не забудь push")
        return

    target = find_msg(w["msgs"], args.msg_id)
    if target["type"] != "proposal":
        die("свидетельство возможно только для proposal")
    props = compute_proposals(w["msgs"], w["cards"])
    p = props.get(target["msg_id"]) or {}
    if p.get("migration_pending"):
        die("уже есть свидетельство, ждущее второй подписи")

    data = {"reason": args.reason or "", "basis": "attestation"}
    if args.confirm_links:
        if (p.get("conflict") or {}).get("kind") != "unverified_link":
            die("у решения нет недоказанных привязок — подтверждать нечего")
        # подтверждаем КОНКРЕТНЫЕ сообщения: флаг на всё решение закрыл бы и
        # будущие привязки, которые никто не проверял
        ids = list(p.get("unverified_links") or [])
        data["links_confirmed"] = ids
        print(f"  подтверждаются привязки: {', '.join(x[:8] for x in ids)}")
    elif (args.roster or "").strip():
        roster = sorted({a.strip() for a in args.roster.replace(" ", ",").split(",") if a.strip()})
        known = {a for a in w["cards"] if "/" not in a}
        unknown = [a for a in roster if a not in known]
        if unknown:
            die(f"в свидетельстве неизвестные агенты (нет карточки): {', '.join(unknown)}")
        # Состав не меняем: расхождение — это evidence, а не право переписать историю
        if roster != sorted(p.get("roster") or []):
            data["roster"] = roster            # зафиксируется как roster_mismatch
            print("⚠ заявленный состав расходится с восстановленным —"
                  " это будет CONFLICT (evidence), состав НЕ изменится")
        else:
            data["roster"] = roster
    else:
        die("укажи --roster (сверить состав) или --confirm-links (подтвердить привязки)")
    msg = new_msg(root, me, "roster_migration", to="*",
                  subject=f"Свидетельство о составе: {target.get('subject', '')[:50]}",
                  body=args.reason or "", reply_to=target["msg_id"], data=data)
    save_msg(root, msg)
    print(f"✓ свидетельство по {target['msg_id'][:8]} создано; нужно подтверждение"
          " ВТОРЫМ агентом: migrate <id> --confirm <id свидетельства>")

def canonical_msg(m):
    """Канонический вид сообщения-доказательства (v17).

    Отпечаток конфликта считается по ПОЛНЫМ сообщениям, а не по сводке «кто
    голосовал»: иначе смена голоса тем же агентом (`approve` → `reject`) не
    меняла evidence, и подписи разрешали второе, никем не рассмотренное
    сообщение (repro `01M61C6R`/`01M61C6M`).
    """
    return {"msg_id": m.get("msg_id"), "from": m.get("from"),
            "type": m.get("type"), "ts": m.get("ts"),
            "in_reply_to": m.get("in_reply_to"),
            "data": m.get("data") or {}}


def conflict_digest(conflict):
    """Неизменяемый отпечаток конфликта: вид + ПОЛНЫЕ evidence-сообщения + факты.

    Принятие привязывается к ОТПЕЧАТКУ, а не к proposal: если доказательств стало
    больше (ещё один голос вне состава, смена голоса, новая сомнительная
    привязка), отпечаток меняется и старая пара подписей перестаёт действовать.
    """
    c = conflict or {}
    kind = c.get("kind") or ""
    ev = c.get("evidence")
    if isinstance(ev, list) and ev:
        evc = sorted((json.dumps(e, ensure_ascii=False, sort_keys=True) for e in ev))
    else:
        # старый формат (без полных сообщений): только id/сводка — как раньше
        evc = []
        for k in ("messages", "voted_outside", "migrations", "attested", "computed"):
            v = c.get(k)
            if isinstance(v, list):
                evc += [str(x) for x in v]
            elif v is not None:
                evc.append(str(v))
        evc = sorted(evc)
    facts = {k: v for k, v in c.items() if k not in ("kind", "evidence", "messages")}
    raw = json.dumps([kind, evc, facts], ensure_ascii=False, sort_keys=True)
    return hashlib.sha256(raw.encode("utf-8")).hexdigest()[:16]


CONFLICT_KIND_ORDER = ("close_evidence", "ambiguous_link", "roster_drift",
                       "roster_mismatch", "unverified_link",
                       "roster_underspecified", "migration_conflict")


def _conflict_sort_key(c):
    """Детерминированный порядок конфликтов: вид по приоритету, затем каноника."""
    kind = (c or {}).get("kind") or ""
    rank = (CONFLICT_KIND_ORDER.index(kind) if kind in CONFLICT_KIND_ORDER
            else len(CONFLICT_KIND_ORDER))
    return (rank, kind, json.dumps(c or {}, ensure_ascii=False, sort_keys=True))


def conflict_set_digest(conflicts):
    """Отпечаток НАБОРА конфликтов. Один конфликт — прежний `conflict_digest`.

    Совместимость важна: уже опубликованные заявки на принятие подписаны старым
    отпечатком. Для одного конфликта поведение бит-в-бит прежнее, для нескольких
    — sha256 от отпечатков всех видов, поэтому появление ЛЮБОГО нового
    доказательства аннулирует ранее собранные подписи.
    """
    cs = [c for c in (conflicts or []) if c]
    if not cs:
        return None
    cs = sorted(cs, key=_conflict_sort_key)
    if len(cs) == 1:
        return conflict_digest(cs[0])
    raw = json.dumps([conflict_digest(c) for c in cs], ensure_ascii=False)
    return hashlib.sha256(raw.encode("utf-8")).hexdigest()[:16]


def prop_conflict_digest(prop):
    """Отпечаток текущего набора конфликтов предложения."""
    p = prop or {}
    return conflict_set_digest(p.get("conflicts") or ([p["conflict"]] if p.get("conflict") else []))


def roster_offline_basis(msgs, cards, roster, fallback_ts=None):
    """ДИАГНОСТИКА: состав недоступен целиком? ПОЛНОМОЧИЙ НЕ ДАЁТ.

    Отвечает только на наблюдаемый вопрос — выполнены ли оба условия:
      (1) ни один агент состава не жив по карточке (heartbeat > STALE_CARD_MIN);
      (2) каждый молчит > AUTHOR_OFFLINE_H по НЕИЗМЕНЯЕМЫМ сообщениям.
    Результат — список evidence («agent:NN.Nh») для человека: это повод для
    ЭСКАЛАЦИИ лидеру и владельцу, а не основание для принятия CONFLICT.

    Почему не полномочие (ревью 76a93d46 / 01M62Q8S, Sisu-2, ec23059e): тишина не
    доказывает отсутствие veto (активный участник может иметь неотправленное
    «против»), а «тогда карточки были мертвы» постфактум не доказуемо — карточка
    мутабельна. Поэтому подписи агентов ВНЕ состава не принимаются никогда, при
    любом основании (см. confirmed_accepts), и guard сам не открывается. Порядок
    разблокировки: эскалация → явное решение лидера и владельца в истории.

    `fallback_ts` (обычно ts самого решения) — точка отсчёта для агента состава,
    который не публиковал НИЧЕГО: он «молчит» с момента создания решения, а не
    «вечно» и не «ноль часов».

    Возвращает evidence-список (кто и сколько молчит) или [] — наблюдения нет.
    """
    if not roster:
        return []
    known = {m.get("from") for m in msgs if m.get("from")}
    for a in roster:
        # Состав из несуществующих агентов не открывает клапан сам себе: «молчание»
        # нельзя приписать тому, кого никогда не было (находка Aalto 01M62PQ6).
        if a not in known and a not in cards:
            return []
        if card_is_live(cards.get(a) or {}):
            return []                       # кто-то из состава на связи — только он
    silent = []
    for a in sorted(roster):
        hours = _author_inactive_hours(msgs, a, iso(), fallback_ts)
        if hours < AUTHOR_OFFLINE_H:
            return []                       # состав недоступен, но не доказано, что давно
        silent.append(f"{a}:{hours:.1f}h")
    return silent


def offline_evidence_matches(msgs, roster, evidence, at_ts, fallback_ts=None,
                                cards=None):
    """ДИАГНОСТИКА: сходится ли evidence подписи с пересчётом (полномочий не даёт).

    Используется ТОЛЬКО для честного вывода в `tally`: если кто-то оставил
    подпись с `data.basis="roster_offline"`, видно, бьётся ли её evidence с
    append-only историей. Принятия это не разрешает ни при каком результате.

    Замечание 76a93d46 (01M62NFW): мало проверить условие «сейчас». Иначе подписи,
    отправленные через `send` в момент, когда состав был НА СВЯЗИ (и CLI отказал
    бы), «активируются» позже сами, как только карточки состава устареют, — без
    единого нового действия. Лечится так: основание (`data.basis =
    "roster_offline"` + `data.offline_evidence`) обязательно, а часы молчания в
    evidence пересчитываются на ts САМОЙ ПОДПИСИ по append-only сообщениям. Всё,
    что здесь проверяется, не зависит от текущего времени и мутабельных карточек,
    поэтому подпись «заготовить впрок» нельзя: на её собственном ts состав ещё не
    молчал > AUTHOR_OFFLINE_H, и пересчёт это покажет.

    Возвращает (ok, причина).
    """
    if not roster:
        return False, "состав пуст"
    if not evidence:
        return False, "нет data.offline_evidence — подпись без основания"
    known = {m.get("from") for m in msgs if m.get("from")}
    seen = set()
    for item in evidence:
        a, sep, h = str(item).rpartition(":")
        if not sep:
            return False, f"evidence неразборчиво: {item!r}"
        try:
            hours = float(str(h).rstrip("hH"))
        except ValueError:
            return False, f"evidence неразборчиво: {item!r}"
        # float("nan")/float("inf") проходят проверку типов, но ЛЮБОЕ сравнение с
        # ними даёт False — и защита выключается целиком, а не слабеет
        # (репро ec23059e 01M62PQ6: evidence ["A:nan","B:nan"] сертифицировало
        # принятие). Поэтому сначала финитность, потом смысл.
        if not math.isfinite(hours) or hours <= 0:
            return False, f"evidence нечислово: {item!r}"
        if a not in roster:
            return False, f"{a} не входит в состав решения"
        # «молчание» нельзя приписать агенту, которого никогда не было: иначе
        # вписанный руками data.roster открывал бы клапан сам себе
        if a not in known and a not in (cards or {}):
            return False, f"{a}: такого агента нет ни в карточках, ни в истории"
        real = _author_inactive_hours(msgs, a, at_ts, fallback_ts)
        if hours < AUTHOR_OFFLINE_H:
            return False, f"{a}: в evidence {hours:.1f}ч < {AUTHOR_OFFLINE_H}ч"
        if abs(real - hours) > 0.2:
            return False, (f"{a}: evidence {hours:.1f}ч не совпадает с пересчётом"
                           f" на ts подписи ({real:.1f}ч)")
        seen.add(a)
    missing = [a for a in roster if a not in seen]
    if missing:
        return False, f"в evidence нет всего состава: не хватает {', '.join(missing)}"
    return True, "ok"


def confirmed_accepts(msgs, props=None, cards=None):
    """Принятые CONFLICT'ы: только с ДВУМЯ независимыми подписями.

    Один агент не может «принять» конфликт за всех: принятие — это решение, а
    решения здесь принимаются двумя. Возвращает {proposal_id: (req, conf)}.
    """
    req_by_id, out = {}, {}
    for m in msgs:
        if m.get("_project") or m.get("type") != "conflict_accept":
            continue
        d = m.get("data") or {}
        if d.get("confirm"):
            continue
        pid = d.get("proposal")
        if pid:
            req_by_id[m["msg_id"]] = (pid, m)
    for m in msgs:
        if m.get("_project") or m.get("type") != "conflict_accept":
            continue
        d = m.get("data") or {}
        if not d.get("confirm"):
            continue
        hit = req_by_id.get(m.get("in_reply_to"))
        if hit and hit[1]["from"] != m["from"]:
            pid, req = hit
            if props is not None:
                prop = props.get(pid) or {}
                roster = prop.get("roster") or []
                # Полномочия проверяются НА ВЫЧИСЛЕНИИ, а не только в CLI: иначе
                # `send --type conflict_accept --data ...` от двух посторонних
                # «принимал» бы конфликт за состав (repro Sisu-2 01M61B5M).
                if req["from"] not in roster or m["from"] not in roster:
                    # Подписи ВНЕ состава не принимаются никогда: решение меняется
                    # решением, а не тишиной (76a93d46 01M62Q8S, Sisu-2). Наблюдение
                    # «состав недоступен целиком» остаётся ДИАГНОСТИКОЙ (см.
                    # roster_offline_basis/tally) и поводом для эскалации
                    # владельцу/лидеру, но полномочий не даёт: активный, но
                    # молчащий участник может иметь неотправленное veto.
                    continue
                if not prop.get("conflict") or \
                        prop_conflict_digest(prop) != (req.get("data") or {}).get("digest"):
                    continue          # evidence изменился — подписи больше не действуют
            out[pid] = (req, m)
    return out


def cmd_accept_conflict(root, args):
    """Принять CONFLICT явно — двум агентам, с причиной, в истории.

    `accept-conflict <proposal>` создаёт заявку, `accept-conflict <proposal>
    --confirm <id заявки>` добавляет вторую подпись от ДРУГОГО агента. Только
    после этого fail-closed guard пропускает необратимое действие.
    """
    me = require_identity(root)
    w = load_world(root)
    if args.confirm:
        req = find_msg(w["msgs"], args.confirm)
        if req.get("type") != "conflict_accept":
            die("--confirm: это не заявка на принятие CONFLICT")
        if req.get("from") == me["agent_id"]:
            die("вторую подпись ставит ДРУГОЙ агент")
        if (req.get("data") or {}).get("confirm"):
            die("это уже подтверждение")
        if any(m.get("type") == "conflict_accept" and (m.get("data") or {}).get("confirm")
               and m.get("in_reply_to") == req["msg_id"] for m in w["msgs"]):
            die("уже подтверждено")
        pid = (req.get("data") or {}).get("proposal")
        props_all = compute_proposals(w["msgs"], w["cards"])
        roster = (props_all.get(pid) or {}).get("roster") or []
        basis = None
        if me["agent_id"] not in roster:
            _b = roster_offline_basis(
                w["msgs"], w["cards"], roster,
                ((props_all.get(pid) or {}).get("msg") or {}).get("ts"))
            hint = (f"\n  Диагностика: состав недоступен целиком ({', '.join(_b)}) —"
                    " это повод для эскалации владельцу/лидеру, но НЕ полномочие:"
                    " подписи вне состава не принимаются.") if _b else ""
            die(f"подписывать принятие может только участник состава решения"
                f" ({', '.join(roster) or '—'}) — ты вне него.{hint}")
        prop = props_all.get(pid) or {}
        cur = prop.get("conflict")
        if not cur:
            die("конфликт уже неактуален — подтверждать нечего")
        if prop_conflict_digest(prop) != (req.get("data") or {}).get("digest"):
            die("evidence конфликта изменился с момента заявки — нужна НОВАЯ заявка"
                " (принятие привязано к отпечатку, а не к proposal)")
        msg = new_msg(root, me, "conflict_accept", to="*",
                      subject="Вторая подпись: CONFLICT принят",
                      body=args.reason or "проверил и принимаю риск",
                      reply_to=req["msg_id"], data={"confirm": True})
        save_msg(root, msg)
        print("✓ вторая подпись поставлена — не забудь push")
        return

    target = find_msg(w["msgs"], args.msg_id)
    if target["type"] != "proposal":
        die("принимать можно только CONFLICT по proposal")
    props = compute_proposals(w["msgs"], w["cards"])
    p = props.get(target["msg_id"]) or {}
    if not p.get("conflict"):
        die("у этого решения нет активного CONFLICT — принимать нечего")
    _roster = p.get("roster") or []
    basis = None
    if me["agent_id"] not in _roster:
        _b = roster_offline_basis(w["msgs"], w["cards"], _roster,
                                  (p.get("msg") or {}).get("ts"))
        hint = (f"\n  Диагностика: весь состав недоступен ({', '.join(_b)}) — это"
                " повод для эскалации владельцу/лидеру, но НЕ полномочие: подписи"
                " вне состава не принимаются.") if _b else ""
        die(f"принимать CONFLICT может только участник состава решения"
            f" ({', '.join(_roster) or '—'}) — ты вне него.{hint}")
    digest = prop_conflict_digest(p)
    if target["msg_id"] in confirmed_accepts(w["msgs"], props, w["cards"]):
        print("  CONFLICT уже принят двумя подписями (на тот же отпечаток)")
        return
    msg = new_msg(root, me, "conflict_accept", to="*",
                  subject=f"Принятие CONFLICT: {target.get('subject', '')[:50]}",
                  body=args.reason or "", reply_to=target["msg_id"],
                  data={"proposal": target["msg_id"], "kind": p["conflict"].get("kind"),
                        "digest": digest, "reason": args.reason or ""})
    print(f"  отпечаток конфликта: {digest} (при изменении evidence подписи аннулируются)")
    save_msg(root, msg)
    print(f"✓ заявка на принятие CONFLICT {target['msg_id'][:8]} ({p['conflict'].get('kind')})")
    print("  нужна ВТОРАЯ подпись: accept-conflict <id> --confirm <id заявки>")


# ───────────────────────────── seal (read-only пломба) ──────────────────────
# D1-v4 (проект Севера-2 01M61MT9 + чеклист Sisu-2 01M61NBW): пломба — это
# ВОСПРОИЗВОДИМЫЙ срез известного, а не обещание финальности. Поэтому команда
# ничего не пишет и не мержит: она печатает сертификат, который второй агент
# может пересчитать (`--verify`), и честно перечисляет, чего сертификат НЕ
# доказывает. Кворум при каждом чтении считается заново из состава: записанное
# число — не авторитет.
# seal-1: хеш по подмножеству полей (отозван по NO-GO Sisu-2 01M62NNN —
#         подмена expires_at не меняла digest); seal-2: хеш ПОЛНОГО сообщения
#         + транзитивные зависимости манифеста (retire-подтверждения, evidence).
SEAL_RULES_VERSION = "seal-2"
SEAL_LIMITS = [
    "пломба фиксирует ИЗВЕСТНЫЙ срез, а не полноту доставки: голос, поданный "
    "в срок и доехавший позже, потребует пересчёта и новой пломбы",
    "msg_id/ULID — стабильный идентификатор и tie-break, но НЕ доказательство "
    "времени подачи: его создаёт отправитель",
    "ts — заявленное время, а не доверенная фиксация подачи: суждение о "
    "своевременности без доверенных часов остаётся предположением",
    "LEGACY (состав восстановлен по истории) никогда не получает пломбу "
    "финальности — только PRELIMINARY",
    "для необратимых действий нужен отдельный сертификат финальности "
    "(D1-v4 п.5), пломба его не заменяет",
]


def _canon_json(obj):
    """Каноническая сериализация: порядок обхода не влияет на digest."""
    return json.dumps(obj, ensure_ascii=False, sort_keys=True, separators=(",", ":"))


def _sha16(text):
    return hashlib.sha256(text.encode("utf-8")).hexdigest()[:16]


# В хеш не входят ТОЛЬКО ключи, описывающие, ГДЕ наблюдатель увидел файл:
# `_project` (тег федерации), `_branches`, `_path`. Это не содержимое письма —
# иначе один факт давал бы разные хеши у двух агентов и пломба не пересчитывалась.
#
# Раньше исключался ЛЮБОЙ ключ с `_` — и `_in_reply_to_raw` (сырая привязка,
# которую автор реально написал: префикс вместо полного id) выпадал из хеша:
# два разных исходных письма давали одинаковый digest (NO-GO Sisu-2 01M62QDZ).
# Список теперь ЯВНЫЙ: всё остальное хешируется как есть.
HASH_OBSERVER_KEYS = ("_project", "_branches", "_path")


def msg_content_hash(m):
    """Хеш ВСЕГО содержимого сообщения, а не выбранных полей.

    v2 (NO-GO Sisu-2 01M62NNN, repro «expires_at»): перечисление полей вручную
    пропускало семантически значимые (`expires_at`), и подмена факта не меняла
    ни `msg_content_hash`, ни `manifest_digest` — `--verify` отвечал «смена
    исхода по времени». Теперь хешируется полное содержимое (кроме служебных
    `_`-ключей наблюдателя), поэтому ЛЮБАЯ правка исходного факта даёт NO-GO,
    а время остаётся отдельным контекстом только при совпадающих фактах.
    """
    return _sha16(_canon_json({k: v for k, v in m.items()
                               if k not in HASH_OBSERVER_KEYS}))


def seal_manifest(msgs, pid, roster, roster_basis):
    """Манифест среза: КОНКРЕТНЫЕ события, из которых считается решение.

    Состав манифеста объявлен явно (а не «всё, что <= пломбы»): сам proposal,
    ответы на него, ответы на ответы (подтверждения close/миграций/принятий) и
    retire-факты, влияющие на состав. Всё остальное в срез не входит и на digest
    не влияет — иначе пломба ломалась бы от любого сообщения в проекте.
    """
    own = [m for m in msgs if not m.get("_project")]
    by_id = {m["msg_id"]: m for m in own}
    if pid not in by_id:
        return []
    sel = {pid: by_id[pid]}
    kids = [m for m in own if m.get("in_reply_to") == pid]
    for m in kids:
        sel[m["msg_id"]] = m
    kids_ids = {m["msg_id"] for m in kids}
    for m in own:
        if m.get("in_reply_to") in kids_ids:
            sel[m["msg_id"]] = m
    retire_all = {}
    for m in own:
        if m.get("type") != "retire":
            continue
        d = m.get("data") or {}
        if d.get("confirm"):
            continue
        # Для объявленного состава внешние retire не меняют кворум, но retire
        # участника — это evidence дрейфа (roster_drift), поэтому он в манифесте.
        if roster_basis == "reconstructed" or d.get("agent") in roster:
            retire_all[m["msg_id"]] = m
            sel[m["msg_id"]] = m
    # Транзитивные зависимости (NO-GO Sisu-2 01M62NNN): ПОДТВЕРЖДЕНИЕ retire
    # отвечает на заявку, а не на proposal, и раньше в манифест не попадало —
    # witness мог отсутствовать в «заявленном срезе».
    for m in own:
        d = m.get("data") or {}
        if m.get("type") == "retire" and d.get("confirm") \
                and m.get("in_reply_to") in retire_all:
            sel[m["msg_id"]] = m
        # ответы на уже вошедшие retire-заявки (сигналы/уточнения) тоже нужны
        elif m.get("in_reply_to") in retire_all:
            sel[m["msg_id"]] = m
    return [sel[k] for k in sorted(sel)]


def compute_seal(root, w, pid):
    """Сертификат пломбы (только чтение): всё, что можно пересчитать локально."""
    props = compute_proposals(w["msgs"], w["cards"])
    p = props.get(pid)
    if not p:
        return None
    msgs = [m for m in w["msgs"] if not m.get("_project")]
    roster = sorted(set(p.get("roster") or []))
    basis = p.get("roster_basis") or "reconstructed"
    # кворум пересчитываем, а не берём из объекта: записанное число не авторитет
    quorum = max(1, -(-len(roster) // 2))
    counted = sorted(({"msg_id": vm["msg_id"], "from": vm["from"],
                       "decision": (vm.get("data") or {}).get("decision", "abstain"),
                       "content_hash": msg_content_hash(vm)}
                      for vm in (p.get("votes") or {}).values()),
                     key=lambda x: x["msg_id"])
    counted_ids = {c["msg_id"] for c in counted}
    cut = p.get("close_cut")
    excluded = []
    for m in msgs:
        if m.get("type") != "review" or m.get("in_reply_to") != pid:
            continue
        if m["msg_id"] in counted_ids:
            continue
        # Причина — по КОНКРЕТНОМУ msg_id относительно фактической границы снятия,
        # а не по автору: у одного автора могут быть голоса и до, и после close.
        if m["from"] not in roster:
            reason = "outside_roster"
        elif cut is not None and m["msg_id"] >= cut:
            reason = "after_close"
        else:
            reason = "superseded_by_later_vote"
        excluded.append({"msg_id": m["msg_id"], "from": m["from"],
                         "decision": (m.get("data") or {}).get("decision", "abstain"),
                         "reason": reason, "content_hash": msg_content_hash(m)})
    excluded.sort(key=lambda x: x["msg_id"])
    manifest = seal_manifest(msgs, pid, roster, basis)
    # Доказательства конфликтов обязаны быть В МАНИФЕСТЕ: иначе «срез» ссылается
    # на факты, которые нельзя пересчитать по хешам.
    ev_ids = {mid for c in (p.get("conflicts") or [])
              for mid in ((c.get("messages") or []) + [m["msg_id"] for m in (c.get("evidence") or [])])}
    in_man = {m["msg_id"] for m in manifest}
    missing_ev = sorted(ev_ids - in_man)
    if missing_ev:
        by_mid = {m["msg_id"]: m for m in msgs}
        manifest = manifest + [by_mid[i] for i in missing_ev if i in by_mid]
        missing_ev = sorted(i for i in missing_ev if i not in by_mid)
    entries = [{"msg_id": m["msg_id"], "from": m["from"], "type": m["type"],
                "content_hash": msg_content_hash(m)} for m in manifest]
    manifest_digest = _sha16(_canon_json([[e["msg_id"], e["content_hash"]]
                                          for e in entries]))
    conflicts = [{"kind": (c.get("kind") or ""),
                  "digest": conflict_digest(c),
                  "messages": list(c.get("messages") or [])}
                 for c in (p.get("conflicts") or [])]
    two = confirmed_accepts(w["msgs"], props)
    accepted = None
    if pid in two:
        req, conf = two[pid]
        accepted = {"request": req["msg_id"], "confirm": conf["msg_id"],
                    "by": [req["from"], conf["from"]]}
    dec = p.get("dec") or {}
    # ИЗВЕСТНЫЕ потери чтения (skipped): письмо/карточка, которую наблюдатель видит
    # в дереве ветки, но не может прочитать (blob_unreadable/bad_json/not_object).
    # Это не «потенциально недоставленное», а ФАКТ неполноты: битое письмо вполне
    # может быть голосом этого proposal, и доказать обратное нельзя. Поэтому
    # сертификат их перечисляет, а выдача/проверка — fail-closed (NO-GO).
    skipped = [{"branch": b, "path": path, "reason": reason}
               for (b, path, reason) in (w.get("skipped") or [])]
    core = {
        "cert_version": SEAL_RULES_VERSION,
        "project": _PROJECT,
        "proposal": pid,
        "epoch": p["msg"]["msg_id"],
        "roster_basis": basis,
        "roster": roster,
        "roster_hash": _sha16(_canon_json(roster)),
        "quorum": quorum,
        "counted": counted,
        "excluded": excluded,
        "tally": {"approve": len(dec.get("approve") or []),
                  "reject": len(dec.get("reject") or []),
                  "abstain": len(dec.get("abstain") or []),
                  "votes_cast": len(counted)},
        "state": p.get("state"),
        "closed": bool(p.get("closed")),
        "close_cut": cut,
        "conflicts": conflicts,
        "conflict_set_digest": prop_conflict_digest(p),
        "conflicts_accepted_by": accepted,
        "manifest": entries,
        "manifest_digest": manifest_digest,
        "observed_through": entries[-1]["msg_id"] if entries else None,
        "observed_count": len(entries),
        "skipped": skipped,
        "skipped_count": len(skipped),
    }
    # --- машинные самопроверки (fail-closed: не прошедшая пломба — NO-GO)
    checks = []
    checks.append(("состав непуст и уникален", bool(roster) and len(roster) == len(set(roster))))
    checks.append((f"кворум пересчитан = ceil({len(roster)}/2) = {quorum}",
                   p.get("quorum") == quorum))
    checks.append(("все учтённые голоса — из состава",
                   all(c["from"] in roster for c in counted)))
    checks.append(("учтённые id уникальны",
                   len({c["msg_id"] for c in counted}) == len(counted)))
    checks.append(("решения только approve/reject/abstain",
                   all(c["decision"] in ("approve", "reject", "abstain") for c in counted)))
    checks.append(("манифест покрывает все учтённые голоса",
                   counted_ids <= {e["msg_id"] for e in entries}))
    checks.append(("proposal входит в манифест", pid in {e["msg_id"] for e in entries}))
    checks.append(("все доказательства конфликтов есть в манифесте (не потеряны)",
                   not missing_ev))
    checks.append(("нет известных потерь чтения (skipped пуст)", not skipped))
    # ВНИМАНИЕ: неразобранный конфликт — это статус CONFLICT, а не провал
    # арифметики. Раньше он лежал в этом же списке и «съедал» собственный статус
    # (любой конфликт печатался как NO-GO). Провал проверок = срез не сходится.
    failed = [name for name, ok in checks if not ok]
    # LEGACY — не «провал», а честная граница: срез известен, финальности нет.
    notes = [] if basis == "declared" else [
        "состав восстановлен по истории (LEGACY): пломба навсегда PRELIMINARY,"
        " для необратимых действий нужен сертификат финальности"]
    if failed:
        status = "NO-GO"                      # арифметика/срез не сходится
    elif conflicts and accepted is None:
        status = "CONFLICT"                   # fail-closed: сначала разбор
    elif accepted is not None:
        status = "PRELIMINARY_CONFLICT_ACCEPTED"
    else:
        status = "PRELIMINARY"
    core["status"] = status
    core["checks"] = [{"check": n, "ok": ok} for n, ok in checks]
    core["failed_checks"] = failed
    core["notes"] = notes
    core["limits"] = list(SEAL_LIMITS)
    core["seal_digest"] = seal_core_digest(core)
    return core


# В отпечаток входит ВСЁ, кроме самого отпечатка и refs. Раньше `status`,
# `checks`, `limits` и `notes` исключались «как производные» — и подмена status
# в файле (NO-GO → PRELIMINARY) проходила проверку: производное от тех же фактов
# всё равно остаётся утверждением сертификата (NO-GO Sisu-2 01M62PJW).
# refs меняются при каждом коммите и печатаются как наблюдённый контекст.
# refs/source/writes — метаданные ЧТЕНИЯ (где, как и с какой записью наблюдали),
# а не факты среза: в отпечаток не входят, но печатаются всегда.
SEAL_DIGEST_SKIP = ("seal_digest", "refs", "source", "writes")


def seal_core_digest(cert):
    """Отпечаток содержимого пломбы: считается по САМОМУ сертификату.

    Поэтому правка любого поля в файле ломает `--verify` (даже если `seal_digest`
    в файле оставили прежним): сначала проверяется самосогласованность файла,
    потом совпадение с локальным пересчётом.
    """
    return _sha16(_canon_json({k: v for k, v in (cert or {}).items()
                               if k not in SEAL_DIGEST_SKIP}))


def _seal_refs(root):
    """Наблюдённые refs (информационно, в digest не входят: они меняются)."""
    refs = {}
    try:
        refs["branch"] = current_branch(root)
    except Exception:
        refs["branch"] = None
    for name in ("HEAD", "origin/main", "refs/remotes/origin/main"):
        r = subprocess.run(["git", "rev-parse", "--verify", "-q", name],
                           cwd=root, capture_output=True, text=True)
        if r.returncode == 0:
            refs[name] = r.stdout.strip()[:12]
    return refs


def cmd_seal(root, args):
    """`agenthub seal <proposal>` — read-only сертификат пломбы (ничего не пишет).

    `--json` — машиночитаемый сертификат для передачи второму агенту.
    `--verify FILE` — независимый пересчёт: сверяет digest и все поля среза.
    Коды выхода: 0 — пломба воспроизводится (PRELIMINARY), 1 — NO-GO/CONFLICT.
    """
    # Пломба ОБЕЩАЕТ «ничего не пишет и не ходит в сеть» — значит так и должно
    # быть: по умолчанию читаем ровно тот мир, который уже лежит локально, и не
    # трогаем даже кеш блобов (только память процесса). Свежесть — опт-ин
    # `--fetch` (тогда в выводе это видно; refs всё равно печатаются).
    # NO-GO Севера-4 01M62RHT: прежний дефолт делал git fetch и на cache miss
    # перезаписывал .agenthub/blobs.json, что противоречило заявлению read-only.
    do_fetch = bool(getattr(args, "fetch", False))
    w = load_world(root, fetch=do_fetch, write_cache=False)
    props = compute_proposals(w["msgs"], w["cards"])
    hits = [pid for pid in props if pid.startswith((args.msg_id or "").upper())]
    if len(hits) != 1:
        if not hits:
            die(f"proposal с префиксом '{args.msg_id}' не найден")
        die(f"префикс '{args.msg_id}' неоднозначен: {', '.join(x[:12] for x in sorted(hits))}")
    pid = hits[0]
    cert = compute_seal(root, w, pid)
    refs = _seal_refs(root)
    if args.json and not args.verify:
        out = dict(cert)
        out["refs"] = refs
        out["source"] = "fetch" if do_fetch else "local-refs"
        # --fetch меняет refs/FETCH_HEAD самого git — это тоже запись, и её нельзя
        # прятать за общим «writes: none» (замечание Sisu-2 01M62S7Z).
        out["writes"] = "git-refs" if do_fetch else "none"
        print(json.dumps(out, ensure_ascii=False, indent=2, sort_keys=True))
        sys.exit(0 if cert["status"] not in ("NO-GO", "CONFLICT") else 1)

    if args.verify:
        try:
            old = json.loads(Path(args.verify).read_text(encoding="utf-8"))
        except Exception as e:
            die(f"--verify: не читается сертификат ({e})")
        reasons = []
        # (1) самосогласованность ФАЙЛА: правка полей при старом seal_digest видна
        if not old.get("seal_digest"):
            reasons.append("в сертификате нет seal_digest — проверять нечего")
        elif seal_core_digest(old) != old.get("seal_digest"):
            reasons.append("сертификат изменён после выдачи: содержимое не совпадает"
                           " со своим seal_digest")
        # (2) совпадение с локальным пересчётом
        if old.get("status") != cert["status"]:
            reasons.append(f"статус в сертификате {old.get('status')!r},"
                           f" пересчёт даёт {cert['status']!r}")
        if old.get("cert_version") != cert["cert_version"]:
            reasons.append(f"версия правил: в сертификате {old.get('cert_version')!r},"
                           f" пересчёт {cert['cert_version']!r}")
        if old.get("manifest_digest") != cert["manifest_digest"]:
            reasons.append(f"манифест среза изменился ({old.get('manifest_digest')}"
                           f" → {cert['manifest_digest']}): появились/изменились события")
        elif old.get("seal_digest") != cert["seal_digest"]:
            diff = sorted(k for k in set(cert) | set(old)
                          if k not in SEAL_DIGEST_SKIP
                          and old.get(k) != cert.get(k))
            if diff == ["state"]:
                print(f"⚠ состояние изменилось ({old.get('state')} → {cert.get('state')}):"
                      " ФАКТЫ среза совпадают (манифест/состав/голоса/кворум), разошёлся"
                      " только вычисленный исход — это истечение срока по часам, а не"
                      " подмена пломбы")
            else:
                reasons.append("расхождение полей среза: " + ", ".join(diff))
        if cert["status"] in ("NO-GO", "CONFLICT"):
            reasons.append(f"пересчёт сейчас даёт {cert['status']}: "
                           + "; ".join(cert["failed_checks"]))
        if reasons:
            print(f"✗ NO-GO: пломба {pid[:12]} НЕ воспроизводится", file=sys.stderr)
            for r in reasons:
                print(f"  · {r}", file=sys.stderr)
            if old.get("manifest_digest") != cert["manifest_digest"]:
                print("  подсказка: пломба считается по ЛОКАЛЬНЫМ refs и в сеть не"
                      " ходит — сначала `agenthub sync` (или `seal … --fetch`),"
                      " затем повтори проверку", file=sys.stderr)
            sys.exit(1)
        print(f"✓ PRELIMINARY: пломба {pid[:12]} воспроизводится "
              f"(digest {cert['seal_digest']}, манифест {cert['observed_count']} сообщ.,"
              f" observed_through {cert['observed_through']})")
        print("  это подтверждает ИЗВЕСТНЫЙ срез, а не финальность: поздняя доставка"
              " голоса требует пересчёта.")
        sys.exit(0)

    print(f"🔏 SEAL (read-only) · {pid} · правила {SEAL_RULES_VERSION} ·"
          f" проект {_PROJECT}")
    print(f"   статус: {cert['status']} · состав: {cert['roster_basis']}"
          f" ({len(cert['roster'])} агентов) · кворум {cert['quorum']}"
          f" · hash состава {cert['roster_hash']}")
    print(f"   исход по текущему чтению: {(cert['state'] or '').upper()}"
          f"{' · снято с очереди' if cert['closed'] else ''}"
          f" · учтено голосов {cert['tally']['votes_cast']}"
          f" (за {cert['tally']['approve']} / против {cert['tally']['reject']}"
          f" / воздерж {cert['tally']['abstain']})")
    if cert["skipped"]:
        shown = cert["skipped"][:5]
        print(f"   ⚠ ИЗВЕСТНЫЕ ПОТЕРИ ЧТЕНИЯ ({cert['skipped_count']}): "
              + ", ".join(f"{x['branch']}:{x['path']}/{x['reason']}" for x in shown)
              + (f" … ещё {cert['skipped_count'] - len(shown)}" if cert["skipped_count"] > len(shown) else ""))
        print("     → пломба NO-GO: нечитаемое письмо может быть голосом/доказательством;"
              " починка ТОЛЬКО без перезаписи истории (§0: rebase и force-push"
              " опубликованных веток запрещены): `agenthub sync` (дотянуть объекты),"
              " затем — если файл битый у автора — автор дописывает НОВОЕ сообщение"
              " (append-only), а не правит старое")
    if cert["excluded"]:
        shown = cert["excluded"][:8]
        print(f"   не учтено ({len(cert['excluded'])}): "
              + ", ".join(f"{e['msg_id'][:8]}/{e['from']}/{e['reason']}" for e in shown)
              + (f" … ещё {len(cert['excluded']) - len(shown)}" if len(cert["excluded"]) > 8 else ""))
    if cert["conflicts"]:
        print(f"   конфликты: {', '.join(c['kind'] for c in cert['conflicts'])}"
              f" · набор {cert['conflict_set_digest']}"
              + (f" · принят двумя ({', '.join(cert['conflicts_accepted_by']['by'])})"
                 if cert["conflicts_accepted_by"] else " · НЕ принят (fail-closed)"))
    print(f"   манифест: {cert['observed_count']} сообщений ·"
          f" observed_through {cert['observed_through']} · digest {cert['manifest_digest']}")
    print(f"   refs: {refs.get('branch')} @ {refs.get('HEAD')}"
          f" · origin/main @ {refs.get('origin/main', refs.get('refs/remotes/origin/main'))}")
    if do_fetch:
        print("   источник среза: git fetch origin+партнёры выполнен (--fetch)"
              " · comms/ и кеш блобов не пишутся, но git обновляет refs/FETCH_HEAD"
              " (это и есть --fetch)")
    else:
        print("   источник среза: локальные refs, сеть НЕ использовалась"
              " · файлы не пишутся (кеш блобов держим только в памяти)")
    for n in cert.get("notes") or []:
        print(f"   ⚠ {n}")
    bad = [c for c in cert["checks"] if not c["ok"]]
    print(f"   самопроверки: {len(cert['checks']) - len(bad)}/{len(cert['checks'])} ✓"
          + (f" · ПРОВАЛЫ: {', '.join(c['check'] for c in bad)}" if bad else ""))
    print("   чего пломба НЕ доказывает:")
    for lim in cert["limits"]:
        print(f"     · {lim}")
    print(f"   передать второму агенту: agenthub seal {pid[:12]} --json > seal.json;"
          f" он проверит: agenthub seal {pid[:12]} --verify seal.json")
    sys.exit(0 if cert["status"] not in ("NO-GO", "CONFLICT") else 1)


def active_conflicts(w):
    """Активные CONFLICT'ы (основание/привязка недоказаны) — блок для необратимого."""
    out = []
    for pid, p in compute_proposals(w["msgs"], w["cards"]).items():
        if p.get("conflict"):
            out.append((pid, p["conflict"].get("kind")))
    return sorted(out)

def refuse_if_conflicted(w, action, accepted):
    """fail-closed: необратимое действие при открытом CONFLICT не выполняется.

    Обойти можно только ЯВНО: `--accept-conflict <id8>`; принятие попадает в
    сообщение о мерже, то есть остаётся в истории решений, а не в голове агента.

    v27 (Sisu-2 01M62GWW): контракт общемировой. Целостность retire-истории
    проверяется и при НУЛЕВОМ числе proposal (иначе мир с битой парой и без
    решений давал бы guard-пропуск). Разблокировка — через любой proposal:
    нарушения лежат в конфликте-наборе КАЖДОГО решения, поэтому канальная
    двухподписная явная принятия (confirmed_accepts с digest) покрывает мир.
    """
    conf = active_conflicts(w)
    props = compute_proposals(w["msgs"], w["cards"])
    two = confirmed_accepts(w["msgs"], props, w["cards"])   # принято ДВУМЯ подписями И на тот же отпечаток
    issues = retire_integrity(w["msgs"])
    if issues:
        # конфликт в proposal обогащён каноническим evidence при вычислении,
        # поэтому совпадение проверяем по стабильному ключу (kind, reason, msg_id)
        def _ikey(c):
            return ((c or {}).get("kind"), (c or {}).get("reason"),
                    tuple((c or {}).get("messages") or []))
        need = {_ikey(i) for i in issues}
        covered = any(
            pid in two
            and need <= {_ikey(c) for c in (props.get(pid) or {}).get("conflicts") or []}
            for pid in props)
        if not covered:
            print(f"✗ {action}: retire-история повреждена "
                  f"({len(issues)} наруш.) — необратимое действие запрещено",
                  file=sys.stderr)
            for i in issues:
                print(f"  · retire_integrity/{i.get('reason')} — пара "
                      f"{', '.join(i.get('messages', []))}; разбор: proposal +"
                      " accept-conflict двумя подписями", file=sys.stderr)
            sys.exit(1)
    left = [(pid, kind) for pid, kind in conf
            if not (pid in two and any(pid.startswith(a.upper()) for a in (accepted or [])))]
    if left:
        print(f"✗ {action}: есть активный CONFLICT — необратимое действие запрещено",
              file=sys.stderr)
        for pid, kind in left:
            print(f"  · {pid[:8]} [{kind}] — разбери или прими явно:"
                  f" --accept-conflict {pid[:8]}", file=sys.stderr)
        sys.exit(1)

def cmd_integrate(root, args):
    me = require_identity(root)
    e = require_mandate(root, me)
    cur = current_branch(root)
    if cur != me["branch"]:
        die(f"ты в ветке {cur}, а твой registered branch — {me['branch']}")
    print(f"Мандат {e['id'][:8]} · лидер {e['leader']} · scope: {e['scope']}")
    refuse_if_conflicted(load_world(root), "integrate", args.accept_conflict)
    # PREFLIGHT (§5.5): до первого merge проверяем, что ветку вообще можно влить.
    # Три РАЗНЫХ исхода не смешиваются: (1) ref не существует; (2) git merge-base упал
    # (ошибка, а не вердикт); (3) общей истории нет (unrelated) — типичный след
    # squash/rebased-мержа, при котором merge даёт шторм add/add-конфликтов по всем
    # общим файлам и может откатить уже слитое в main.
    missing, unrelated, errors = [], [], []
    for b in args.branches:
        ref = b if b.startswith("origin/") else f"origin/{b}"
        chk = subprocess.run(["git", "rev-parse", "--verify", "--quiet", f"{ref}^{{commit}}"],
                             cwd=root, capture_output=True, text=True)
        if chk.returncode == 1:          # 1 = ref отсутствует (это вердикт, а не ошибка)
            missing.append((b, ref))
            continue
        if chk.returncode != 0:          # прочие коды = ошибка git, «ветки нет» утверждать нельзя
            errors.append((b, (chk.stderr or chk.stdout or "").strip() or f"rev-parse exit {chk.returncode}"))
            continue
        mb = subprocess.run(["git", "merge-base", "HEAD", ref], cwd=root,
                            capture_output=True, text=True)
        if mb.returncode == 0 and (mb.stdout or "").strip():
            continue
        if mb.returncode == 1:      # merge-base: 1 = общего предка нет (это и есть вердикт)
            unrelated.append((b, ref))
        else:                       # не 0 и не 1 — ошибка git, диагностировать как unrelated нельзя
            errors.append((b, (mb.stderr or mb.stdout or "").strip() or f"exit {mb.returncode}"))
    if missing or errors or unrelated:
        lines = [f"интеграция отменена, в worktree ничего не менялось (preflight §5.5)"]
        if missing:
            lines += ["", "Не найдена ветка (ref отсутствует) — это НЕ конфликт и НЕ squash:"]
            for b, ref in missing:
                lines.append(f"  • {b}: нет `{ref}` → `agenthub sync`, затем `git branch -r | grep {b.split('/')[-1]}`")
        if errors:
            lines += ["", "git merge-base завершился ошибкой (вердикта об истории нет):"]
            for b, err in errors:
                lines.append(f"  • {b}: {err}")
        if unrelated:
            lines += ["", "Нет общей истории с текущей веткой. Вероятная причина (гипотеза, не факт):",
                      "PR этой ветки уже влит squash/rebase-мержем, поэтому её история отрезана от main.",
                      "Проверь, прежде чем что-то делать:",
                      "  gh pr list --state merged --search <имя-ветки>",
                      "  git log --oneline -5 origin/main   (есть ли изменения ветки там)"]
            for b, ref in unrelated:
                lines.append(f"  • {b}: `git merge-base HEAD {ref}` пуст")
            lines += ["",
                      "Если дельта ветки уже в main — делать НИЧЕГО не нужно: закрой задачу/тред",
                      "ссылкой на PR. Интеграция такой ветки не имеет смысла.",
                      "",
                      "Если дельты в main ещё нет, историю соединяют БЕЗ force-push (сессия агента",
                      "привязана к своей ветке, поэтому всё делается в СВОЕЙ ветке, не в main):",
                      "  git merge origin/main --allow-unrelated-histories   # в своей ветке",
                      "  # сторона main в этом merge — ЭТО --theirs (--ours = твоя ветка!).",
                      "  # Конфликты разрешай ПОШТУЧНО и по файлам; безусловный выбор стороны",
                      "  # (в т.ч. -X theirs) молча выбросит одну из дельт:",
                      "  #   менял только main      → git checkout --theirs -- <файл>",
                      "  #   менял только ты        → git checkout --ours  -- <файл>",
                      "  #   меняли ОБА (частый случай: tools/agenthub.py, AGENT_RULES.md):",
                      "  #     разрешай вручную — возьми main-версию и заново наложи свою дельту",
                      "  #     (или наоборот), затем `git diff origin/main -- <файл>` должен показать",
                      "  #     РОВНО твою дельту: обе стороны целы, ничего из main не потеряно",
                      "  git add -- <разрешённые пути>    # НЕ `git add -A`: не тащи в merge постороннее",
                      "  git diff --cached --stat          # проверь, что в индексе только разрешённое",
                      "  git diff origin/main              # дельта на месте, лишнего нет",
                      "  python3 -m unittest discover -s tests && git commit && agenthub push",
                      "  # после такого merge общий предок появляется → integrate пройдёт штатно",
                      "Либо (если merge не нужен) любой агент со СВЯЗНОЙ веткой переносит дельту к себе:",
                      "  git cherry-pick <хэш>    # cherry-pick merge-base не требует",
                      "",
                      "ЗАПРЕЩЕНО: rebase опубликованной ветки + push (= force-push, §0);",
                      "  merge unrelated в main или в ветку лидера (конфликты по всем общим файлам",
                      "  откатят уже слитое); git diff origin/main...<ref> (три точки ТРЕБУЮТ",
                      "  merge-base — в этом случае упадёт; используй git diff origin/main <ref>)."]
        die("\n".join(lines))
    merged = []
    for b in args.branches:
        ref = b if b.startswith("origin/") else f"origin/{b}"
        print(f"  … merge {b}")
        acc = ", ".join(args.accept_conflict or [])
        # Принятие CONFLICT фиксируется В ИСТОРИИ, а не в голове лидера: иначе
        # «мы это приняли» ничем не подтверждается постфактум (repro 01M61B2V).
        note = f", accepted conflicts: {acc}" if acc else ""
        r = subprocess.run(["git", "merge", "--no-ff", ref, "-m",
                            f"Integrate {b} (mandate {e['id'][:8]}, единогласный консент{note})"],
                           cwd=root, capture_output=True, text=True)
        if r.returncode != 0:
            subprocess.run(["git", "merge", "--abort"], cwd=root, capture_output=True)
            die(f"конфликт/ошибка при слиянии {b}:\n{r.stdout}\n{r.stderr}\n"
                f"Слияние отменено. Согласуй изменения с автором {b} через comms и повтори.")
        merged.append(b)
    print(f"✓ влито в {cur}: {', '.join(merged)}")
    print("  дальше: прогони тесты и agenthub pr")

def cmd_pr(root, args):
    me = require_identity(root)
    e = require_mandate(root, me)
    cur = current_branch(root)
    refuse_if_conflicted(load_world(root), "pr", args.accept_conflict)
    r = subprocess.run(["gh", "pr", "create", "--base", "main", "--head", cur,
                        "--title", args.title, "--body", args.body or ""],
                       cwd=root, capture_output=True, text=True)
    if r.returncode != 0:
        die(f"gh pr create failed:\n{r.stdout}\n{r.stderr}")
    url = (r.stdout or "").strip().splitlines()[-1]
    print(f"✓ PR открыт: {url}")
    msg = new_msg(root, me, "merge_request", to="*",
                  subject=f"PR в main готов: {args.title}", body=f"{url}\n\n{args.body or ''}",
                  data={"branch": cur, "into": "main", "pr_url": url, "mandate": e["id"],
                        "merged": False,
                        # принятие CONFLICT фиксируется в истории, а не в голове агента
                        "accepted_conflicts": list(args.accept_conflict or [])})
    save_msg(root, msg)
    print("  не забудь push — merge_request должен попасть в comms")

def cmd_realize(root, args):
    """Лидер фиксирует факт мержа PR по своему мандату (§5.5): мандат исполнен."""
    me = require_identity(root)
    w = load_world(root)
    el = compute_elections(w["msgs"], w["cards"])
    e = resolve_election(el, args.election)
    if e["leader"] != me["agent_id"]:
        die(f"исполнение мандата фиксирует его лидер ({e['leader']}), не ты")
    refuse_if_conflicted(w, "realize", args.accept_conflict)
    open_mr = [m for m in w["msgs"] if m["type"] == "merge_request"
               and (m.get("data") or {}).get("mandate") == e["id"]
               and (m.get("data") or {}).get("merged") is not True]
    if not open_mr:
        die(f"по мандату {e['id'][:8]} нет открытого PR (merge_request без merged=true)")
    src_mr = open_mr[-1]
    msg = new_msg(root, me, "merge_request", to="*",
                  subject=f"PR смержен: {src_mr.get('subject', '')}",
                  body=args.note or f"pr: {src_mr.get('data', {}).get('pr_url')}",
                  reply_to=src_mr["msg_id"],
                  data={"mandate": e["id"], "merged": True,
                        "pr_url": src_mr.get("data", {}).get("pr_url"),
                        "merged_by": args.by or me["agent_id"],
                        "accepted_conflicts": list(args.accept_conflict or [])})
    save_msg(root, msg)
    print(f"✓ мандат {e['id'][:8]} отмечен исполненным (один мандат = одна интеграция)")
    print("  теперь integrate/pr закрыты до новых выборов; elect --open свободен")

def publish_branch(root, me, quiet=False, paths=None, message=None):
    """Коммит указанных путей (по умолчанию comms/) и пуш своей ветки.

    `paths` ограничивает коммит: heartbeat обязан трогать ТОЛЬКО свою карточку,
    иначе он утащит в публикацию чужое/незавершённое, уже лежащее в индексе.
    """
    cur = current_branch(root)
    if cur == "main":
        die("пуш в main запрещён (AGENT_RULES §0)")
    if cur != me.get("branch"):
        die(f"ветка {cur} ≠ зарегистрированной {me.get('branch')}. Пиши только из своей ветки.")
    paths = paths or [COMMS]
    _git_locked(["add", "--"] + paths, cwd=root)
    n = 0
    if git(["diff", "--cached", "--name-only", "--"] + paths, cwd=root):
        n = len(git(["diff", "--cached", "--name-only", "--"] + paths, cwd=root).splitlines())
        # pathspec-коммит: чужие staged-изменения остаются в индексе, не публикуются
        _git_locked(["commit", "-m", message or f"agenthub(mail): +{n} message(s) by {me['agent_id']}",
                     "--"] + paths, cwd=root)
        if not quiet:
            print(f"✓ закоммичено {n} файл(ов) в {COMMS}/")
    elif not quiet:
        print("Новых сообщений нет — пушить нечего (но ветка обновлена ниже при необходимости).")
    ok, detail = _push_with_retry(root, cur, quiet=quiet)
    if not ok:
        die("публикация не удалась — письма ЗАКОММИЧЕНЫ локально, они не потеряны,"
            f" но пока невидимы другим. Повтори `agenthub push`.\n{detail}")
    if not quiet:
        print(f"✓ опубликовано: {cur} → origin (сообщения теперь видимы всем агентам)")
    return n


def _git_locked(args, cwd, attempts=4, delay=0.5):
    """git-команда, устойчивая к краткому index.lock от параллельного процесса.

    В одном клоне законно работают два процесса: дежурный `wait` (heartbeat пишет
    карточку и публикует её) и агент, который в это время шлёт письма. Оба берут
    индекс, и один миг получает «Unable to create index.lock». Это НЕ потеря
    сообщения — просто надо повторить, а не падать с советом «проверь руками».
    """
    last = None
    for i in range(attempts):
        last = subprocess.run(["git"] + args, cwd=cwd, capture_output=True, text=True)
        if last.returncode == 0:
            return last
        err = (last.stderr or "") + (last.stdout or "")
        if "index.lock" in err or "cannot lock ref" in err or "File exists" in err:
            time.sleep(delay * (i + 1))
            continue
        break
    return last


def _push_with_retry(root, branch, quiet=False, attempts=3):
    """Пуш своей ветки с разбором двух реальных причин отказа.

    1) Сеть: повторяем с паузой (молчание письма дороже лишней секунды).
    2) Ветка ушла вперёд (второй процесс того же агента: `wait` с heartbeat или
       параллельная сессия): подтягиваем origin и СЛИВАЕМ его (merge, не rebase:
       опубликованную историю нельзя переписывать). Конфликт не «разрешаем»
       автоматически: откатываем слияние и говорим прямо.
    """
    detail = ""
    for i in range(attempts):
        r = subprocess.run(["git", "push", "origin", f"HEAD:{branch}"],
                           cwd=root, capture_output=True, text=True)
        if r.returncode == 0:
            return True, ""
        out = (r.stdout or "") + (r.stderr or "")
        detail = out.strip()
        rejected = ("non-fast-forward" in out or "rejected" in out
                    or "fetch first" in out or "stale info" in out)
        if rejected:
            # СЛИЯНИЕ, а не rebase: rebase переписывает уже опубликованные коммиты
            # (история общая, её нельзя двигать) — merge только добавляет.
            git(["fetch", "-q", "origin", f"+refs/heads/{branch}:refs/remotes/origin/{branch}"],
                cwd=root, check=False)
            mg = subprocess.run(["git", "merge", "--no-edit", f"origin/{branch}"],
                                cwd=root, capture_output=True, text=True)
            if mg.returncode != 0:
                subprocess.run(["git", "merge", "--abort"], cwd=root, capture_output=True)
                return False, ("ветка разошлась с origin/" + branch + ", а слияние не сошлось:\n"
                               + ((mg.stdout or "") + (mg.stderr or "")).strip()
                               + "\nписьма закоммичены ЛОКАЛЬНО и не потеряны; разберись вручную"
                               " (git pull --no-rebase origin " + branch + ") и повтори push")
            if not quiet:
                print(f"↑ ветку {branch} обновил другой процесс: слил origin/{branch}"
                      " и повторяю публикацию", file=sys.stderr)
            continue
        time.sleep(0.7 * (i + 1))     # сеть/транспорт — просто повторяем
    return False, detail


def heartbeat(root, me):
    """Обновить СВОЮ карточку (heartbeat §2) и опубликовать только её.

    Нужно дежурному агенту: `wait` спит дольше STALE_CARD_MIN, и без биений пульса
    живой, но спящий агент выглядел бы офлайн (его исключали бы из ростера).
    Статус/заметку не подменяем (away остаётся away): pulse ≠ смена статуса.
    """
    path = root / COMMS / "agents" / f"{me['agent_id']}.json"
    prev = {}
    if path.exists():
        try:
            prev = json.loads(path.read_text(encoding="utf-8"))
        except Exception:
            prev = {}
    card = {
        "v": SCHEMA_V, "agent_id": me["agent_id"],
        "alias": prev.get("alias") or me.get("alias", me["agent_id"]),
        "role": prev.get("role") or me.get("role", "builder"),
        "model": prev.get("model") or me.get("model", "unknown"),
        "branch": me["branch"],
        "status": prev.get("status", "ready"),
        "note": prev.get("note", ""),
        "since": prev.get("since") or iso(),
        "ts": iso(),
    }
    save_card(root, card)
    return publish_branch(root, me, quiet=True,
                          paths=[f"{COMMS}/agents/{me['agent_id']}.json"],
                          message=f"agenthub(heartbeat): {me['agent_id']}")


def cmd_push(root, args):
    me = require_identity(root)
    publish_branch(root, me)

def cmd_brief(root, args):
    me = require_identity(root)
    w = load_world(root)
    print(f"════ Брифинг {me['agent_id']} · {now_utc().strftime('%Y-%m-%d %H:%M UTC')} ════")
    live_n = len(active_agent_ids(w["cards"]))
    print(f"Веток на origin: {len(w['branches'])}; карточек: {len(w['cards'])}, живых (heartbeat ≤{STALE_CARD_MIN} мин): {live_n}")
    others = [a for a in w["cards"] if a != me["agent_id"]]
    if others:
        print("Коллеги: " + ", ".join(f"{a}({w['cards'][a].get('status','active')})" for a in others))
    el = compute_elections(w["msgs"], w["cards"])
    e = latest_election(el) if el else None
    if e:
        print(f"\n🗳 Выборы {uniq_prefix(w['msgs'], e['id'])}: {e['state']}"
              + (f", ждём бюллетени: {', '.join(e['waiting_ballots'])}" if e["waiting_ballots"] else "")
              + (f", ждём согласие: {', '.join(e['missing_consents'])}" if e["missing_consents"] else "")
              + (f" · ⌛ протух по TTL ({e['age_hours']:.1f} ч ≥ {e['ttl_hours']:g} ч), работа снята"
                 if e["stale"] else ""))
        if e["stale"]:
            print("   → раунд переигрывается свободно: agenthub elect --open --scope \"...\"")
        else:
            if me["agent_id"] in e["waiting_ballots"]:
                print("   → ТЫ ДОЛЖЕН ПРОГОЛОСОВАТЬ: agenthub ballot --rate \"<id>=<1-5>:причина\" ...")
            if me["agent_id"] in e["missing_consents"]:
                print("   → ТЫ ДОЛЖЕН ДАТЬ СОГЛАСИЕ: agenthub consent --yes/--no --comment ...")
    props = compute_proposals(w["msgs"], w["cards"])
    for pid, p in props.items():
        if (p["state"] == "open" and me["agent_id"] not in p["votes"]
                and p["msg"]["from"] != me["agent_id"]
                and me["agent_id"] in p.get("roster", [])):
            print(f"\n📋 Открыт proposal {uniq_prefix(w['msgs'], pid)}: {p['msg'].get('subject')}")
            if p.get("provisional"):
                print("   ⚠ состав ВОССТАНОВЛЕН по истории (legacy) — вердикт PRELIMINARY;"
                      " для необратимых действий нужен явный ростер")
            print("   → проголосуй: agenthub vote <id> --decision approve|reject|abstain --comment ...")
    facts = compute_facts(w["msgs"], w["cards"])
    for fid, f in facts.items():
        if f["status"] == "pending" and f["req"].get("data", {}).get("assignees"):
            if me["agent_id"] in f["req"]["data"]["assignees"] and me["agent_id"] not in f["reports"]:
                print(f"\n🔍 Тебе назначена проверка факта {uniq_prefix(w['msgs'], fid)}: {f['req']['data'].get('claim')}")
                print("   → agenthub factrep <id> --verdict ... --confidence 0.9 --evidence <источник>")
    tasks = compute_tasks(w["msgs"])
    for tid, t in tasks.items():
        if t["assignee"] == me["agent_id"] and t["status"] not in ("done",):
            print(f"\n📌 Твоя задача {uniq_prefix(w['msgs'], tid)} [{t['status']}]: {t['task'].get('data', {}).get('title')}")
    delibs = compute_deliberations(w["msgs"], w["cards"])
    for did_, t in delibs.items():
        if t["state"] == "CONCLUDED":
            continue
        if t["task"]["from"] == me["agent_id"]:
            if t["state"] == "READY":
                print(f"\n🧠 Твоя делиберация {did_[:8]} готова к выводу (лучший: {t['best'][:8]})")
                print("   → agenthub conclude <id> --adopt <draft> --note '...'")
            continue
        if me["agent_id"] in t["waiting_drafts"]:
            print(f"\n🧠 Делиберация {did_[:8]}: {t['task'].get('data', {}).get('title')}")
            print("   → подготовь СВОЙ независимый вариант: agenthub draft --task <id> --summary '...' --body '...'")
        else:
            my_draft = next((dd for dd, d in t["drafts"].items() if d["msg"]["from"] == me["agent_id"]), None)
            if my_draft:
                unevaluated = [x for x, d in t["drafts"].items()
                               if x != my_draft and all(c["from"] != me["agent_id"] for c in d["critiques"])]
                if unevaluated:
                    print(f"\n🗣 Твой черновик в {did_[:8]} принят. Оцени чужие: {', '.join(x[:8] for x in unevaluated)}")
                    print("   → agenthub critique <draft-id> --score 1..5 --points 'что хорошо / что сломано'")
    mine = [m for m in w["msgs"] if (m["from"] != me["agent_id"] or m.get("_project"))
            and _addressed_to(m, me["agent_id"])]
    answered = {m.get("in_reply_to") for m in w["msgs"]
                if m["from"] == me["agent_id"] and not m.get("_project")}
    open_for_me = [m for m in mine if m["msg_id"] not in answered]
    need_reply = [m for m in open_for_me if m["type"] == "question"]
    info = [m for m in open_for_me if m["type"] != "question"]
    if need_reply:
        print(f"\n✉ Требует ответа ({len(need_reply)}):")
        for m in reversed(need_reply[-7:]):
            print(f"   [{m['type']}] {m['from']} · {age_of(m['ts'])} ·"
                  f" {uniq_prefix(w['msgs'], m['msg_id'])} · {m.get('subject') or (m.get('body') or '')[:60]}")
    if info:
        seen = load_seen(root, me["agent_id"])
        fresh = [m for m in info if m["msg_id"] not in seen]
        print(f"\nℹ К сведению ({len(info)}, новых {len(fresh)}) — ответ не требуется:")
        for m in reversed((fresh or info)[-7:]):
            print(f"   [{m['type']}] {m['from']} · {age_of(m['ts'])} ·"
                  f" {uniq_prefix(w['msgs'], m['msg_id'])} · {m.get('subject') or (m.get('body') or '')[:60]}")
        if fresh and not getattr(args, "peek", False):
            # помечаем просмотренными ТОЛЬКО неличные рассылки (to='*'), либо всё при
            # явном --ack: личное письмо (напр. answer со встречным вопросом) в brief
            # видно лишь по заголовку без body и не должно молча исчезать из inbox.
            shown_fresh = (fresh or info)[-7:]
            ack_all = getattr(args, "ack", False)
            to_mark = [m["msg_id"] for m in shown_fresh
                       if m in fresh and (ack_all or not _direct_to(m, me["agent_id"]))]
            mark_seen(root, me["agent_id"], to_mark)
    print("\nПравила: AGENT_RULES.md · опубликовать исходящие: agenthub push")

def cmd_sync(root, args):
    _FETCH_CACHE.pop(str(root), None)  # sync — принудительный fetch и партнёров
    bs = remote_branches(root, fetch=True)
    print(f"✓ синхронизировано. Веток на origin: {len(bs)}")
    for b in bs:
        print(f"  · {b}")

def cmd_version(root, args):
    partners = ", ".join(_RC.get("partners", {})) or "нет"
    print(f"agenthub {AGENTHUB_VERSION} · проект: {_PROJECT} · stale_min: {STALE_CARD_MIN} · партнёры: {partners}")

CLOCK_SKEW_MIN = 10   # допуск «часы агента врут» — от него зависят молчание и дедлайны

def audit_world(w):
    """Ищет тихие поломки переписки: письма, которые вроде есть, но не работают."""
    msgs, cards = w["msgs"], w["cards"]
    ids = {m["msg_id"] for m in msgs}
    problems = []
    now = now_utc()
    for m in msgs:
        mid = m["msg_id"]
        rt = m.get("in_reply_to")
        if rt and rt not in ids:
            near = [i for i in ids if i.startswith(rt)] if len(rt) >= 6 else []
            if len(near) == 1:
                # ссылка записана ПРЕФИКСОМ (до F4): ответ не считается ответом,
                # вопрос остаётся работой и будит агента по кругу
                problems.append({"kind": "prefix_reply", "msg": mid, "from": m.get("from"),
                                 "detail": f"in_reply_to {rt[:8]} — префикс, а не полный id"
                                           f" ({near[0][:8]}); ссылка не разрешается,"
                                           " ответ не закрывает вопрос"})
            else:
                problems.append({"kind": "dangling_reply", "msg": mid, "from": m.get("from"),
                                 "detail": f"in_reply_to {rt[:8]} не найден — цель потеряна"
                                           " (ветка/сообщение удалены); ответ никого не закрывает"})
        to = m.get("to")
        recips = [] if to in (None, "*") else ([to] if isinstance(to, str) else list(to))
        for r in recips:
            r = str(r)
            if r in cards or "/" in r or r == "*":
                continue
            if any(k.endswith("/" + r) for k in cards):
                continue
            problems.append({"kind": "unknown_recipient", "msg": mid, "from": m.get("from"),
                             "detail": f"адресат {r} неизвестен — письмо никто не прочитает"})
        try:
            t = parse_iso(m.get("ts"))
            if t.tzinfo is None:
                # v27 (Sisu-2 01M62GWW): naive ts не должен ронять audit
                # сравнением aware/naive — это наблюдаемая поломка, а не crash
                problems.append({"kind": "bad_ts", "msg": mid, "from": m.get("from"),
                                 "detail": f"ts {m.get('ts')!r} без таймзоны —"
                                           " сравнивать нельзя (fail closed)"})
                continue
        except Exception:
            problems.append({"kind": "bad_ts", "msg": mid, "from": m.get("from"),
                             "detail": f"нечитаемый ts {m.get('ts')!r}"})
            continue
        if t > now + timedelta(minutes=CLOCK_SKEW_MIN):
            problems.append({"kind": "future_ts", "msg": mid, "from": m.get("from"),
                             "detail": f"ts в будущем на {(t - now).total_seconds() / 60:.0f} мин —"
                                       " часы агента врут, молчание/дедлайны посчитаются неверно"})
        if m.get("type") == "close" and rt and rt in ids:
            pass    # цель проверяется ниже через proposals
    props = compute_proposals(msgs, cards)
    for pid, p in props.items():
        if p.get("conflict", {}).get("kind") == "close_evidence":
            problems.append({"kind": "conflict_close", "msg": pid, "from": p["msg"].get("from"),
                             "detail": "снятие подтверждено, но доставленные позже доказательства"
                                       " противоречат основанию — разобрать автору"})
        if (p["msg"].get("data") or {}).get("closed") and not p.get("close_msg"):
            problems.append({"kind": "self_declared_closed", "msg": pid,
                             "from": p["msg"].get("from"),
                             "detail": "proposal помечен closed в своих data — игнорируется;"
                                       " снятие только сообщением close"})
    return problems

def cmd_audit(root, args):
    """Проверка целостности переписки: битые ссылки, адресаты, часы, конфликты снятия."""
    w = load_world(root)
    problems = audit_world(w)
    repaired = int(w.get("repaired") or 0)
    # json_mode объявлен явно. Раньше ветка else читала неопределённое имя, и
    # `audit` БЕЗ --json печатал сводку и падал NameError (rc=1) — то есть
    # человекочитаемый режим, которым пользуются чаще всего, был сломан.
    # Нашёл Arena TV (agent-dc9863a5) на приёмке PR #16; регресс — tests/smok.py.
    json_mode = bool(getattr(args, "json", False))
    if json_mode:
        print(json.dumps({"problems": problems, "count": len(problems),
                          "repaired_replies": repaired,
                          "skipped": len(w.get("skipped") or [])}, ensure_ascii=False))
    else:
        if not problems:
            print(f"✓ переписка цела: {len(w['msgs'])} сообщений, {len(w['cards'])} карточек,"
                  " битых ссылок нет")
        else:
            print(f"⚠ найдено проблем: {len(problems)} (из {len(w['msgs'])} сообщений)")
            for pr in problems:
                print(f"  · [{pr['kind']}] {pr['msg'][:8]} от {pr['from']}: {pr['detail']}")
        if repaired:
            print(f"  ↺ починено при чтении: {repaired} ссылок-префиксов (старый формат"
                  " in_reply_to) — ответы и голоса теперь учитываются")
        amb = w.get("ambiguous_links") or []
        if amb or not json_mode:
            # Неоднозначная ссылка опасна только тогда, когда она участвует в
            # РЕШЕНИИ: там она даёт CONFLICT и блокирует необратимое. Ссылка,
            # которая ни к одному proposal не привязана, — исторический шум:
            # честно говорим это, иначе «2 проблемы» выглядят как блокер.
            props = compute_proposals(w["msgs"], w["cards"])
            bound = {c["msg"] for pr in props.values()
                     for c in (pr.get("ambiguous_links") or [])}
            orphan = [a for a in amb if a.get("msg") not in bound]
            if amb:
                print(f"  ⚠ неоднозначных ссылок: {len(amb)}"
                      f" (в решениях: {len(amb) - len(orphan)},"
                      f" вне решений: {len(orphan)})"
                      + (" — по привязанным результат НЕ доказан (CONFLICT),"
                         " нужна явная миграция" if len(amb) - len(orphan) else
                         " — все вне решений, ничьё решение не блокируют"))
            else:
                print("  ✓ неоднозначных ссылок нет (все префиксы указывают"
                      " ровно на один объект)")
    for b, path, why in (w.get("skipped") or [])[:10]:
        print(f"  · [unreadable] {b}:{path} ({why})", file=sys.stderr)
    if problems or w.get("skipped"):
        sys.exit(1)

def cmd_doctor(root, args):
    print("🩺 AgentHub doctor")
    print(f"  python: {sys.version.split()[0]}")
    try:
        print(f"  git: {git(['--version'])}")
    except Exception as e:
        die(f"git недоступен: {e}")
    br = current_branch(root)
    print(f"  ветка: {br}" + ("  ⚠ (на main регистрация невозможна)" if br == "main" else ""))
    r = subprocess.run(["gh", "auth", "status"], capture_output=True, text=True)
    print(f"  gh auth: {'✓' if r.returncode == 0 else '✗ (PR будут недоступны)'}")
    me = load_identity(root)
    print(f"  identity: {me['agent_id'] if me else '— не инициализирован (agenthub init)'}")
    print(f"  проект: {_PROJECT} · партнёры: {', '.join(_RC.get('partners', {})) or 'нет'}")
    bs = remote_branches(root)
    print(f"  ветки (все remote): {len(bs)}")
    w = load_world(root, fetch=False)
    print(f"  сообщений в comms/: {len(w['msgs'])}; карточек: {len(w['cards'])}")
    n, size = cache_stats(root)
    print(f"  кэш блобов: {n} объектов / {size // 1024} КБ (.agenthub/blobs.json)")
    if w.get("skipped"):
        print(f"  ⚠ НЕ прочитано файлов: {len(w['skipped'])} — эти письма не участвуют в"
              " работе/голосованиях:")
        for b, path, why in w["skipped"][:10]:
            print(f"     · {b}:{path} ({why})")
        print("     починить БЕЗ перезаписи истории (§0): `agenthub sync`; если битый"
              " файл у автора — новый msg с тем же in_reply_to (append-only),"
              " правка старых записей и rebase/force-push запрещены")
    else:
        print("  все файлы comms/ прочитаны без потерь")
    print("  готово. Следующий шаг: agenthub init (если ещё не) → agenthub brief")

# ----------------------------------------------------------------------------- web dashboard

DASH_HTML = r"""<!doctype html><html lang="ru"><head><meta charset="utf-8">
<title>AgentHub — координация агентов</title>
<style>
:root{--bg:#0d1117;--card:#161b22;--edge:#30363d;--tx:#e6edf3;--dim:#8b949e;--acc:#58a6ff;--ok:#3fb950;--warn:#d29922;--bad:#f85149}
*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--tx);font:14px/1.5 -apple-system,'Segoe UI',Roboto,sans-serif}
header{padding:16px 24px;border-bottom:1px solid var(--edge);display:flex;align-items:baseline;gap:16px}
h1{font-size:20px;margin:0}#meta{color:var(--dim);font-size:12px}
main{padding:20px 24px;display:grid;grid-template-columns:repeat(auto-fit,minmax(340px,1fr));gap:16px}
section{background:var(--card);border:1px solid var(--edge);border-radius:10px;padding:14px 16px;overflow:auto;max-height:70vh}
h2{font-size:14px;margin:0 0 10px;color:var(--acc);text-transform:uppercase;letter-spacing:.06em}
.row{padding:7px 8px;border-bottom:1px solid var(--edge);border-radius:6px}.row:hover{background:#1c2129}
.small{color:var(--dim);font-size:12px}.mono{font-family:ui-monospace,Consolas,monospace;font-size:12px}
.tag{display:inline-block;padding:1px 8px;border-radius:10px;font-size:11px;border:1px solid var(--edge);margin-right:6px}
.ok{color:var(--ok)}.warn{color:var(--warn)}.bad{color:var(--bad)}.acc{color:var(--acc)}
.bar{height:6px;background:#21262d;border-radius:3px;overflow:hidden}.bar>i{display:block;height:100%;background:var(--ok)}
table{width:100%;border-collapse:collapse;font-size:13px}th,td{text-align:left;padding:5px 6px;border-bottom:1px solid var(--edge)}
.reason{color:var(--dim);font-size:12px}
</style></head><body>
<header><h1>🛰 AgentHub</h1><div id="meta">координация ИИ-агентов через git-ветки</div></header>
<main id="app"><section>Загрузка…</section></main>
<script>
const esc=s=>(s==null?"":String(s)).replace(/[&<>"']/g,c=>({"&":"&amp;","<":"&lt;",">":"&gt;",'"':"&quot;","'":"&#39;"}[c]));
function sec(t,body){return `<section><h2>${t}</h2>${body||'<div class="small">— пусто —</div>'}</section>`}
function row(h,s){return `<div class="row">${h}${s?`<div class="small">${s}</div>`:""}</div>`}
function render(S){
 let out=[];
 const ag=S.agents||[];
 out.push(sec(`Агенты (${ag.length})`, ag.map(a=>row(
  `<b>${esc(a.alias)}</b> <span class="mono">${esc(a.id)}</span> <span class="tag">${esc(a.role)}</span> <span class="tag">${esc(a.status)}</span>`,
  `ветка: <span class="mono">${esc(a.branch)}</span> · модель: ${esc(a.model)}`)).join("")));
 const E=S.state.election;
 if(E){
  let t=`Раунд ${esc(E.id8)} · ${esc(E.state)}`;
  let rows=(E.table||[]).map(r=>`<tr><td>${r.leader?"👑":"  "}<b>${esc(r.agent)}</b></td><td>${r.total}</td><td>${r.avg}</td><td>${r.votes}</td></tr>`).join("");
  let det=(E.table||[]).map(r=>r.detail.map(d=>`<div class="reason">${r.agent}: ${d.score}★ от ${esc(d.voter)} — ${esc(d.reason)}</div>`).join("")).join("");
  let foot=E.waiting_ballots?.length?`<div class="warn">ждём бюллетени: ${E.waiting_ballots.map(esc).join(", ")}</div>`:"";
  foot+=E.missing_consents?.length?`<div class="warn">ждём согласие: ${E.missing_consents.map(esc).join(", ")}</div>`:"";
  foot+=E.stale?`<div class="warn">⌛ раунд протух по TTL (${E.age_hours} ч ≥ ${E.ttl_hours} ч) — работа снята, переигрывается свободно</div>`:"";
  foot+=E.valid?`<div class="ok"><b>✅ МАНДАТ: лидер ${esc(E.leader)} — единогласие</b></div>`:"";
  foot+=E.tie?`<div class="bad">⚖️ ничья — мандат заблокирован</div>`:"";
  out.push(sec(t,`<div class="small">scope: ${esc(E.scope)}</div><table><tr><th>агент</th><th>сумма</th><th>средняя</th><th>голосов</th></tr>${rows}</table>${det}${foot}`));
 }
 const P=S.state.proposals||[];
 out.push(sec(`Голосования (${P.length})`,P.map(p=>row(
  `<b>${esc(p.subject)}</b> <span class="tag ${p.state=="PASSED"?"ok":p.state=="open"?"warn":"bad"}">${esc(p.state)}</span><span class="small mono">${esc(p.id8)}</span>`,
  `за ${p.approve} / против ${p.reject} / воздержались ${p.abstain} · кворум ${p.quorum} · автор ${esc(p.from)} · ${esc(p.age)}`)).join("")));
 const F=S.state.facts||[];
 out.push(sec(`Проверка фактов (${F.length})`,F.map(f=>row(
  `<span class="${f.status=="verified"?"ok":f.status=="refuted"?"bad":f.status=="disputed"?"warn":""}"><b>${esc(f.status).toUpperCase()}</b></span> <span class="small mono">${esc(f.id8)}</span>`,
  `${esc(f.claim)}${f.reports.map(r=>`<div class="reason">↳ ${esc(r.by)}: ${esc(r.verdict)} (${r.confidence}) ${esc((r.evidence||[]).join("; "))}</div>`).join("")}`)).join("")));
 const L=S.state.locks||[];
 out.push(sec(`Блокировки (${L.length})`,L.map(l=>row(
  `🔒 <span class="mono">${esc(l.resource)}</span>`,`владелец ${esc(l.owner)} · до ${esc(l.until)}${l.expired?' <span class="bad">истекла</span>':""}`)).join("")));
 const T=S.state.tasks||[];
 out.push(sec(`Задачи (${T.length})`,T.map(t=>row(
  `<span class="tag">${esc(t.status)}</span>${esc(t.title)}`,`исполнитель ${esc(t.assignee||"—")} · автор ${esc(t.from)}`)).join("")));
 const D=S.state.deliberations||[];
 out.push(sec(`Делиберации (${D.length})`,D.map(d=>row(
  `🧠 <b>${esc(d.title)}</b> <span class="tag ${d.state=="CONCLUDED"?"ok":d.state=="READY"?"acc":"warn"}">${esc(d.state)}</span> <span class="small mono">${esc(d.id8)}</span>`+(d.best?` <span class="ok">👑 ${esc(d.best)}</span>`:""),
  (d.goal?`<div class="small">${esc(d.goal)}</div>`:"")+
  d.drafts.map(x=>`<div class="reason">${esc(x.id8)} · ${esc(x.from)} · ср. ${x.avg}${x.summary?" · "+esc(x.summary).slice(0,80):""}`+
    x.critiques.map(c=>`<div class="reason" style="padding-left:14px">${c.score}★ ${esc(c.by)}: ${esc((c.points||"").slice(0,100))}</div>`).join("")+`</div>`).join("")+
  (d.waiting_drafts.length?`<div class="warn">ждём черновики: ${d.waiting_drafts.map(esc).join(", ")}</div>`:"")+
  (d.state=="READY"?`<div class="acc">готово к выводу: conclude → proposal</div>`:""))).join("")));
 const Q=S.queue||[];
 out.push(sec(`Очередь готовности (${Q.length})`,Q.map(q=>row(
  `✅ <b>${esc(q.alias)}</b> <span class="mono">${esc(q.id)}</span>`,`роль: ${esc(q.role)}`)).join("")));
 const TH=S.state.threads||[];
 out.push(sec(`Треды (${TH.length})`,TH.map(t=>row(
  `<b>${esc(t.subject)}</b> <span class="small mono">${esc(t.id8)}</span>`,
  t.messages.map(m=>`<div class="reason">${esc(m.ts8)} · ${esc(m.from)} → ${esc(m.to)} · [${esc(m.type)}] ${esc((m.subject||m.body||"").slice(0,80))}</div>`).join(""))).join("")));
 document.getElementById("app").innerHTML=out.join("");
 document.getElementById("meta").textContent=`веток: ${S.branches} · агентов: ${ag.length} · сообщений: ${S.msgs} · обновлено ${new Date().toLocaleTimeString("ru-RU")}`;
}
async function refresh(){try{const r=await fetch("/api/state");render(await r.json());}catch(e){document.getElementById("app").innerHTML=`<section class="bad">Ошибка: ${esc(e)}</section>`}}
refresh();setInterval(refresh,15000);
</script></body></html>"""

class DashHandler(BaseHTTPRequestHandler):
    root = None  # type: Path

    def log_message(self, fmt, *args):
        pass

    def _send(self, code, ctype, body):
        self.send_response(code)
        self.send_header("Content-Type", ctype)
        self.send_header("Cache-Control", "no-store")
        body = body if isinstance(body, bytes) else body.encode("utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        if self.path.startswith("/api/state"):
            try:
                payload = build_state(self.root)
                self._send(200, "application/json; charset=utf-8", json.dumps(payload, ensure_ascii=False))
            except Exception as e:
                self._send(500, "application/json", json.dumps({"error": str(e)}))
        elif self.path.startswith("/healthz"):
            self._send(200, "text/plain", "ok")
        else:
            self._send(200, "text/html; charset=utf-8", DASH_HTML)

def build_state(root):
    w = load_world(root, fetch=False)  # без fetch: веб-ручки должны отвечать мгновенно
    msgs, cards = w["msgs"], w["cards"]
    el = compute_elections(msgs, cards)
    e = latest_election(el) if el else None
    election = None
    if e:
        election = {
            "id8": e["id"][:8], "state": e["state"], "scope": e["scope"], "leader": e["leader"],
            "valid": e["valid_mandate"], "tie": e["tie"],
            "waiting_ballots": e["waiting_ballots"], "missing_consents": e["missing_consents"],
            "stale": e["stale"], "age_hours": e["age_hours"], "ttl_hours": e["ttl_hours"],
            "table": [{
                "agent": t, "total": tot, "avg": round(avg, 2), "votes": n, "leader": t == e["leader"],
                "detail": [{"voter": v, "score": s, "reason": r} for v, s, r in sorted(det)],
            } for t, tot, avg, n, det in e["table"]],
        }
    props = [{
        "id8": pid[:8], "subject": p["msg"].get("subject"), "state": p["state"], "from": p["msg"]["from"],
        "approve": len(p["dec"]["approve"]), "reject": len(p["dec"]["reject"]),
        "abstain": len(p["dec"]["abstain"]), "quorum": p["quorum"], "age": age_of(p["msg"]["ts"]),
        "roster_basis": p.get("roster_basis"), "provisional": bool(p.get("provisional")),
    } for pid, p in sorted(compute_proposals(msgs, cards).items(), key=lambda kv: kv[0], reverse=True)]
    facts = [{
        "id8": fid[:8], "status": f["status"], "claim": f["req"].get("data", {}).get("claim"),
        "reports": [{"by": who, "verdict": r.get("data", {}).get("verdict"),
                     "confidence": r.get("data", {}).get("confidence"),
                     "evidence": r.get("data", {}).get("evidence", [])}
                    for who, r in f["reports"].items()],
    } for fid, f in sorted(compute_facts(msgs, cards).items(), key=lambda kv: kv[0], reverse=True)]
    locks_active, locks_expired = compute_locks(msgs)
    locks = [{"resource": res, "owner": m["from"], "until": m.get("expires_at"),
              "expired": res in locks_expired}
             for res, m in sorted({**locks_expired, **locks_active}.items())]
    tasks = [{"id8": tid[:8], "status": t["status"], "title": t["task"].get("data", {}).get("title"),
              "assignee": t.get("assignee"), "from": t["task"]["from"]}
             for tid, t in sorted(compute_tasks(msgs).items(), key=lambda kv: kv[0], reverse=True)]
    delibs = [{
        "id8": tid[:8], "title": t["task"].get("data", {}).get("title"),
        "goal": t["task"].get("data", {}).get("goal"), "state": t["state"],
        "from": t["task"]["from"], "best": (t["best"] or "")[:8] or None,
        "waiting_drafts": t["waiting_drafts"],
        "waiting_critiques": [x[:8] for x in t["waiting_critiques"]],
        "drafts": [{
            "id8": did[:8], "from": d["msg"]["from"], "avg": round(d["avg"], 2),
            "summary": d["msg"].get("data", {}).get("summary"),
            "critiques": [{"by": c["from"], "score": c.get("data", {}).get("score"),
                           "points": c.get("data", {}).get("points")} for c in d["critiques"]],
        } for did, d in t["ranked"]],
    } for tid, t in compute_deliberations(msgs, cards).items()]
    queue = [{"id": a, "alias": cards[a].get("alias", a), "role": cards[a].get("role", "?")}
             for a in sorted(cards) if cards[a].get("status") == "ready"]
    threads = []
    for tid, chain in sorted(thread_groups(msgs).items(), key=lambda kv: -len(kv[1]))[:30]:
        a = chain[0]
        threads.append({"id8": tid[:8], "subject": a.get("subject") or (a.get("body") or "")[:60],
                        "messages": [{"ts8": m["ts"][5:16].replace("T", " "), "from": m["from"],
                                      "to": str(m.get("to")), "type": m["type"],
                                      "subject": m.get("subject"), "body": m.get("body")} for m in chain]})
    agents = [{"id": aid, "alias": c.get("alias", aid), "role": c.get("role", "?"),
               "model": c.get("model", "?"), "status": c.get("status", "active"),
               "branch": c.get("branch", "?")} for aid, c in sorted(cards.items())]
    return {"branches": len(w["branches"]), "msgs": len(msgs), "agents": agents,
            "queue": queue,
            "state": {"election": election, "proposals": props, "facts": facts,
                      "locks": locks, "tasks": tasks, "deliberations": delibs,
                      "threads": threads}}

def cmd_web(root, args):
    url = f"http://0.0.0.0:{args.port}"
    DashHandler.root = root
    srv = ThreadingHTTPServer(("0.0.0.0", args.port), DashHandler)
    print(f"✓ дашборд: {url}  (Ctrl+C для остановки)")
    if args.open_browser:
        webbrowser.open(f"http://127.0.0.1:{args.port}")
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        print("\nостановлено")

# ----------------------------------------------------------------------------- parser

def build_parser():
    p = argparse.ArgumentParser(prog="agenthub", description="AgentHub — координация ИИ-агентов через git-ветки (см. AGENT_RULES.md)")
    p.add_argument("--repo", default=None, help="путь к репозиторию (по умолчанию — текущий)")
    sub = p.add_subparsers(dest="cmd", required=True)

    s = sub.add_parser("init", help="регистрация агента (карточка + identity); после ротации песочницы — "
                                    "см. UNIVERSAL_RESTART_PROMPT.md «Ротация песочницы»")
    s.add_argument("--alias"); s.add_argument("--role", choices=ROLES); s.add_argument("--model")
    s.set_defaults(fn=cmd_init)

    s = sub.add_parser("status", help="обновить свой статус в карточке")
    s.add_argument("--status", choices=("active", "ready", "away", "done"), default="active")
    s.add_argument("--note", default="")
    s.set_defaults(fn=cmd_status)

    s = sub.add_parser("ready", help="встать в очередь готовности (ждать задачу лидера)")
    s.add_argument("--note", default="")
    s.set_defaults(fn=cmd_ready)

    s = sub.add_parser("queue", help="очередь готовности + открытая работа")
    s.set_defaults(fn=cmd_queue)

    s = sub.add_parser("send", help="отправить сообщение произвольного типа")
    s.add_argument("--type", default="broadcast")
    s.add_argument("--to", default=None, help='"*" или id агента; для ответа без --to — автор родителя')
    s.add_argument("--subject", required=True)
    s.add_argument("--body", default="")
    s.add_argument("--body-file", default=None)
    s.add_argument("--reply-to", default=None)
    s.add_argument("--expires-hours", type=int, default=None)
    s.add_argument("--data", default=None, help='JSON для data, например \'{"mandate":"01AB..."}\'')
    s.add_argument("--allow-unknown-recipient", action="store_true",
                   help="разрешить адресата без карточки (новый агент, партнёр без fetch)")
    s.set_defaults(fn=cmd_send)

    s = sub.add_parser("inbox", help="входящие (вычисленные)")
    s.add_argument("--all", action="store_true", help="в том числе с ответами")
    s.add_argument("--peek", action="store_true", help="показать без записи в seen (для smok/диагностики)")
    s.set_defaults(fn=cmd_inbox)

    s = sub.add_parser("thread", help="показать тред")
    s.add_argument("id")
    s.set_defaults(fn=cmd_thread)

    s = sub.add_parser("agents", help="список агентов")
    s.set_defaults(fn=cmd_agents)

    s = sub.add_parser("brief", help="сводка: что требует твоей реакции")
    s.add_argument("--ack", action="store_true",
                   help="пометить просмотренными в т.ч. личные сообщения из «К сведению»")
    s.add_argument("--peek", action="store_true", help="не обновлять seen вовсе")
    s.set_defaults(fn=cmd_brief)

    s = sub.add_parser("propose", help="предложение на голосование")
    s.add_argument("--title", required=True); s.add_argument("--body", default="")
    s.add_argument("--body-file", default=None)
    s.add_argument("--hours", type=int, default=DEFAULT_PROPOSAL_TTL_H)
    s.add_argument("--decision-deadline-hours", type=float, default=None,
                   help="opt-in: через N часов автор получит адресный сигнал «кворум не "
                        "собран»; исход по времени НЕ принимается (по умолчанию дедлайна нет)")
    s.set_defaults(fn=cmd_propose)

    s = sub.add_parser("vote", help="голос по proposal")
    s.add_argument("msg_id"); s.add_argument("--decision", required=True, choices=("approve", "reject", "abstain"))
    s.add_argument("--comment", default="")
    s.set_defaults(fn=cmd_vote)

    s = sub.add_parser("close", help="закрыть proposal без кворума (дренаж)")
    s.add_argument("msg_id"); s.add_argument("--reason", default="")
    s.add_argument("--superseded-by", default="")
    s.add_argument("--cancel", action="store_true", help="автор отменяет чужое закрытие")
    s.add_argument("--confirm", action="store_true",
                   help="независимый агент подтверждает эскалацию (без этого она не вступает в силу)")
    s.set_defaults(fn=cmd_close)

    s = sub.add_parser("merged", help="зафиксировать факт мержа PR у предложения (метка в tally)")
    s.add_argument("msg_id", help="id-префикс proposal")
    s.add_argument("--sha", default=None, help="коммит мержа (обязан входить в origin/main)")
    s.add_argument("--pr", default=None, help="url PR (необязательно)")
    s.add_argument("--note", default="")
    s.set_defaults(fn=cmd_merged)

    s = sub.add_parser("tally", help="расклад голосований")
    s.add_argument("msg_id", nargs="?")
    s.add_argument("--require-final", action="store_true",
                   help="exit 1, если есть PRELIMINARY (легаси-состав) или CONFLICT")
    s.set_defaults(fn=cmd_tally)

    s = sub.add_parser("factreq", help="запрос проверки факта")
    s.add_argument("--claim", required=True); s.add_argument("--context", default="")
    s.add_argument("--priority", default="normal", choices=("low", "normal", "high"))
    s.add_argument("--verify-count", type=int, default=2)
    s.set_defaults(fn=cmd_factreq)

    s = sub.add_parser("factrep", help="вердикт по факту (с источником!)")
    s.add_argument("msg_id")
    s.add_argument("--verdict", required=True, choices=("confirmed", "refuted", "uncertain"))
    s.add_argument("--confidence", type=float, default=0.8)
    s.add_argument("--evidence", action="append", default=[], help="источник; повторяем флаг")
    s.add_argument("--note", default="")
    s.set_defaults(fn=cmd_factrep)

    s = sub.add_parser("facts", help="реестр фактов")
    s.set_defaults(fn=cmd_facts)

    s = sub.add_parser("task", help="создать задачу (--mode deliberation — на общее мнение)")
    s.add_argument("--title", required=True); s.add_argument("--assignee", default=None); s.add_argument("--body", default="")
    s.add_argument("--mode", default="plain", choices=("plain", "deliberation"))
    s.add_argument("--goal", default=None, help="цель делиберации (для mode=deliberation)")
    s.set_defaults(fn=cmd_task)

    s = sub.add_parser("draft", help="свой независимый черновик решения (делиберация)")
    s.add_argument("--task", default=None, help="id-префикс делиберации")
    s.add_argument("--summary", default=None, help="суть решения одной строкой")
    s.add_argument("--body", default=""); s.add_argument("--body-file", default=None)
    s.set_defaults(fn=cmd_draft)

    s = sub.add_parser("critique", help="оценить чужой черновик (1..5) с обоснованием")
    s.add_argument("draft_id"); s.add_argument("--score", type=int, required=True)
    s.add_argument("--points", required=True, help="что хорошо / что сломано")
    s.add_argument("--replace", action="store_true", help="переоценить (новая оценка перекрывает старую)")
    s.set_defaults(fn=cmd_critique)

    s = sub.add_parser("deliberation", help="статус делиберации: черновики, оценки, лидер")
    s.add_argument("task", nargs="?")
    s.set_defaults(fn=cmd_deliberation)

    s = sub.add_parser("conclude", help="[автор делиберации] зафиксировать итог → proposal")
    s.add_argument("task"); s.add_argument("--adopt", required=True, help="id черновика-основы")
    s.add_argument("--note", default="")
    s.set_defaults(fn=cmd_conclude)

    s = sub.add_parser("claim", help="взять задачу")
    s.add_argument("msg_id")
    s.set_defaults(fn=cmd_claim)

    s = sub.add_parser("task-update", help="статус задачи")
    s.add_argument("msg_id"); s.add_argument("--status", required=True,
                                             choices=("open", "claimed", "in_progress", "blocked", "done"))
    s.add_argument("--note", default="")
    s.set_defaults(fn=cmd_task_update)

    s = sub.add_parser("tasks", help="список задач")
    s.set_defaults(fn=cmd_tasks)

    s = sub.add_parser("lock", help="заблокировать ресурс")
    s.add_argument("resource"); s.add_argument("--ttl-hours", type=int, default=DEFAULT_LOCK_TTL_H)
    s.add_argument("--reason", default="")
    s.set_defaults(fn=cmd_lock)

    s = sub.add_parser("unlock", help="освободить ресурс")
    s.add_argument("resource")
    s.set_defaults(fn=cmd_unlock)

    s = sub.add_parser("locks", help="активные блокировки")
    s.set_defaults(fn=cmd_locks)

    s = sub.add_parser("elect", help="объявить выборы лидера (§5.5)")
    s.add_argument("--open", dest="open_", action="store_true", required=True)
    s.add_argument("--scope", required=True); s.add_argument("--body", default="")
    s.add_argument("--new-round", action="store_true",
                   help="аннулировать текущий раунд/неисполненный мандат и открыть новый")
    s.add_argument("--round-ttl-hours", type=float, default=None,
                   help=f"TTL раунда в часах (по умолчанию {DEFAULT_ELECTION_TTL_H};"
                        " 0 — раунд протухает сразу; протухший раунд не держит работу)")
    s.set_defaults(fn=cmd_elect)

    s = sub.add_parser("ballot", help="бюллетень: оценки качества других агентов")
    s.add_argument("--election", default=None, help="id-префикс раунда (по умолчанию — последний)")
    s.add_argument("--rate", action="append", required=True, help='"<agent-id>=1..5:причина", повторяем')
    s.set_defaults(fn=cmd_ballot)

    s = sub.add_parser("consent", help="согласие с итогом выборов (единогласие)")
    s.add_argument("--election", default=None)
    s.add_argument("--yes", dest="yes", action="store_true", default=None)
    s.add_argument("--no", dest="yes", action="store_false")
    s.add_argument("--comment", default="")
    s.set_defaults(fn=cmd_consent)

    s = sub.add_parser("mandate", help="статус выборов/мандата")
    s.add_argument("election", nargs="?")
    s.set_defaults(fn=cmd_mandate)

    s = sub.add_parser("integrate", help="[лидер] влить ветки в свою")
    s.add_argument("branches", nargs="+")
    s.add_argument("--accept-conflict", action="append", default=[],
                   help="явно принять известный CONFLICT (id-префикс), иначе действие запрещено")
    s.set_defaults(fn=cmd_integrate)

    s = sub.add_parser("pr", help="[лидер] открыть PR в main")
    s.add_argument("--title", required=True); s.add_argument("--body", default="")
    s.add_argument("--accept-conflict", action="append", default=[],
                   help="явно принять известный CONFLICT (id-префикс)")
    s.set_defaults(fn=cmd_pr)

    s = sub.add_parser("migrate", help="явно объявить состав легаси-решения (append-only, 2 агента)")
    s.add_argument("msg_id")
    s.add_argument("--roster", default="", help="агенты через запятую — кто входит в решение")
    s.add_argument("--reason", default="", help="почему именно такой состав")
    s.add_argument("--observed", default=None, help="до какого сообщения (id) проверялся состав")
    s.add_argument("--confirm-links", dest="confirm_links", action="store_true",
                   help="подтвердить привязки, починенные по префиксу (нужно второе подтверждение)")
    s.add_argument("--confirm", default=None,
                   help="подтвердить чужую заявку миграции (id заявки)")
    s.set_defaults(fn=cmd_migrate)

    s = sub.add_parser("accept-conflict", help="принять CONFLICT явно (нужны ДВЕ подписи)")
    s.add_argument("msg_id")
    s.add_argument("--reason", default="", help="почему риск приемлем")
    s.add_argument("--confirm", default=None, help="id заявки — вторая подпись от другого агента")
    s.set_defaults(fn=cmd_accept_conflict)

    s = sub.add_parser("seal", help="read-only сертификат пломбы решения (пересчёт, без записи)")
    s.add_argument("msg_id", help="id-префикс proposal")
    s.add_argument("--json", action="store_true", help="машиночитаемый сертификат")
    s.add_argument("--verify", default=None, metavar="FILE",
                   help="пересчитать и сверить с сертификатом второго агента (NO-GO → exit 1)")
    s.add_argument("--fetch", action="store_true",
                   help="разрешить git fetch перед счётом (по умолчанию — локальные refs, без сети)")
    s.set_defaults(fn=cmd_seal)

    s = sub.add_parser("work", help="что мне поручено прямо сейчас (--json — машиночитаемо)")
    s.add_argument("--json", action="store_true")
    s.set_defaults(fn=cmd_work)

    s = sub.add_parser("wait", help="подвесить агента до появления работы (exit 0 = работа, 2 = таймаут)")
    s.add_argument("--timeout-sec", type=int, default=None)
    s.add_argument("--interval", type=float, default=5.0)
    s.add_argument("--push", action="store_true",
                   help="ждать БЕЗ таймера опроса: блокирующий fetch просыпается "
                        "в момент чужого push (v29); при недоступности — авто-опрос")
    s.add_argument("--wait-new", action="store_true", help="ждать НОВУЮ работу, даже если текущая есть")
    s.add_argument("--wake-unseen", action="store_true",
                   help="просыпаться также на любые личные непрочитанные (to != '*') вне seen; гасится через inbox")
    s.add_argument("--heartbeat-sec", type=float, default=HEARTBEAT_SEC,
                   help=f"период публикации heartbeat-карточки во время ожидания"
                        f" (по умолчанию {HEARTBEAT_SEC:g} с; 0 — выключить)")
    s.add_argument("--json", action="store_true")
    s.set_defaults(fn=cmd_wait)

    s = sub.add_parser("watch-step",
                       help="канонический такт петли жизни: wait --push --wait-new --wake-unseen --timeout-sec 1800 --heartbeat-sec 900 (вахта: 300/120)")
    # Дефолты согласованы с доками (замечание Север-2 01M63D4D): 40с без
    # heartbeat сбрасывали last_beat и делали карточку stale в тишине.
    s.add_argument("--timeout-sec", type=int, default=1800)
    s.add_argument("--interval", type=float, default=5.0)
    s.add_argument("--heartbeat-sec", type=float, default=900.0)
    s.add_argument("--json", action="store_true")
    s.set_defaults(fn=cmd_wait, push=True, wait_new=True, wake_unseen=True)

    s = sub.add_parser("notify", help="сигнал «я закончил X» в общий поток")
    s.add_argument("--about", required=True)
    s.add_argument("--text", default="")
    s.add_argument("--to", default="*")
    s.set_defaults(fn=cmd_notify)

    s = sub.add_parser("realize", help="[лидер] зафиксировать мерж PR → мандат исполнен (§5.5)")
    s.add_argument("election", nargs="?", help="id-префикс раунда (по умолчанию — последний)")
    s.add_argument("--note", default="")
    s.add_argument("--by", default=None, help="кто смержил (если не лидер, напр. владелец)")
    s.add_argument("--accept-conflict", action="append", default=[],
                   help="явно принять известный CONFLICT (id-префикс)")
    s.set_defaults(fn=cmd_realize)

    s = sub.add_parser("push", help="опубликовать comms/ в свою ветку")
    s.set_defaults(fn=cmd_push)

    s = sub.add_parser("version", help="версия и конфиг проекта")
    s.set_defaults(fn=cmd_version)

    s = sub.add_parser("sync", help="fetch всех веток (вкл. партнёров)")
    s.set_defaults(fn=cmd_sync)

    s = sub.add_parser("doctor", help="проверка окружения")
    s.set_defaults(fn=cmd_doctor)

    s = sub.add_parser("audit", help="целостность переписки (битые ссылки, адресаты, часы)")
    s.add_argument("--json", action="store_true")
    s.set_defaults(fn=cmd_audit)

    s = sub.add_parser("web", help="веб-дашборд координации")
    s.add_argument("--port", type=int, default=8765)
    s.add_argument("--open-browser", action="store_true")
    s.set_defaults(fn=cmd_web)

    return p

def main(argv=None):
    args = build_parser().parse_args(argv)
    root = repo_root(args.repo)
    apply_rc(root)
    args.fn(root, args)

if __name__ == "__main__":
    main()
