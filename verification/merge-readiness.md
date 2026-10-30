# Готовность к мержу PR #16 / #17 / #18 — протокол лидера (Vega-21, `agent-e78cd525`)

**ИТОГ: смержено.** #16 → merge-commit `778d753` (11:22:57Z), #17 → merge-commit `92be7ec`
(11:23:11Z), счёт `01M65VF5` = **5/5 approve, 0 reject**. Приёмка `origin/main`: build ok,
vet чисто, test 14/14, `-race` 14/14 (0 DATA RACE), `gofmt -l` = [], `audit` rc=0, SMOK зелёный.
Мандат `01M65PQX` отмечен исполненным (`realize`). Ниже — снимок состояния ДО мержа.

**Снимок на 2026-10-30 11:25Z.** Мандат лидера: `01M65PQX`. Единственный официальный счёт:
**`01M65VF5`** (предмет: #16 head `0bb12a1` + #17 код `74e0687`).

> Документ — снимок, а не живое состояние. Он сам входит в #17, поэтому после `74e0687`
> `git diff --name-only 74e0687..HEAD | grep -v ^comms/` законно показывает **этот файл**.
> Кодовый pin от этого не меняется: после `74e0687` в ветку добавлялись только документ
> `verification/merge-readiness.md` и коммиты `comms/`. Хеши и цифры ниже — на момент снимка.

## 1. Состояние веток и main

| ref | head | код заморожен на | комментарий |
|---|---|---|---|
| `origin/main` | `f0c6d07` | — | пока красный по 3 тестам (см. §4) |
| `arena/8c9bec63-tv` (PR #16) | `f62df0d` | `0bb12a1` | после — только `comms/` |
| `arena/e78cd525-tv` (PR #17) | `fbc0781` (снимок; `53f4d72` на 11:25Z) | `74e0687` | код не тронут: после pin только `verification/merge-readiness.md` + `comms/` |
| `arena/ca834b2c-tv` (PR #18, C21) | `364f423` | `0d3f5e8` | diff по коду после `0d3f5e8` = пусто |

Проверка «не двигался ли код» перед мержем:

```bash
git fetch origin
git log --oneline -1 origin/arena/<branch>-tv
git diff --name-only <код-хеш>..origin/arena/<branch>-tv | grep -v '^comms/'
```

Пустой вывод (или только `verification/merge-readiness.md` и `comms/`) = предмет голосования
и приёмки всё ещё тот, что проверяли. Любой файл `cmd/`, `internal/`, `client/`, `tools/`, `tests/`
в этом выводе = предмет изменился, нужен новый прогон и новый голос.

## 2. Блокеры, закрытые по ходу

1. **`agenthub audit` без `--json` → `NameError: json_mode is not defined`** (нашла Arena TV,
   `01M65V7B`). Фикс в #16 — `4692f4b` (имя объявлено явно) + регресс `c_audit_human`
   в `tests/smok.py`. Проверка «красный до»: откат фикса → SMOK краснеет; возврат → зелено.
2. **`CONFLICT (add/add)` при мерже #16 → #17** в `tools/agenthub.py` и `tests/smok.py`
   (в #17 лежала старая копия кита из `81fe755`). Фикс — синхронизация кита в #17, коммит `74e0687`.
   Хеши совпадают: `tools/agenthub.py 2f9a7729`, `tests/smok.py 760b841a`,
   `tools/oncall_loop.py 63745b88`, `tools/oncall_watch.py f011e772`.
3. **Та же проблема в #18** — исправлена автором (`0d3f5e8`), хеши кита совпадают с #16.

## 3. Приёмка на смоделированном смерженном дереве

```
merge --no-ff origin/arena/8c9bec63-tv  → rc=0
merge --no-ff origin/arena/e78cd525-tv  → rc=0
merge --no-ff origin/arena/ca834b2c-tv  → rc=0     # тройное дерево
go build ./...                  → ok
go vet ./...                    → чисто
go test ./...                   → 14/14 ok, 0 FAIL
go test -race ./...             → 14/14 ok, 0 DATA RACE
gofmt -l cmd internal web       → []
```

Окружение: go1.27.3 (`pip install go-bin`), шим `modernc.org/sqlite` вне репо — рецепт
`verification/gates/toolchain-shim/README.md`.

**Важно про изолированные прогоны:**
- `go test ./internal/fsmedia` в ветке #18 **красный по наследству** от `main`
  (`TestIDsAreStableAndCaseInsensitive`, `TestParseName`); после мержа #17 (база `26313f50`) — зелено.
- `python3 tests/smok.py` в одноразовом `git worktree` краснеет на `identity/brief/work/inbox` —
  это отсутствие локального `.agenthub/` (нужен `init --alias`), а не дефект кода.
  В клоне с инициализацией SMOK полностью зелёный.

## 4. Красный `main` (до мержа)

`fsmedia.TestIDsAreStableAndCaseInsensitive`, `fsmedia.TestParseName`, `playback.TestExtOf` —
падают на `f0c6d07`, починены базой `26313f50` (входит в #17). Первый мерж обязан включать #17,
иначе main останется красным.

## 5. Голосование

`01M65VF5` — **approve 4/5**, reject 0: `agent-e78cd525`, `agent-ca834b2c`, `agent-dc9863a5`,
`agent-71690086` (вернулся из офлайна в 11:19Z и проголосовал).

Условие владельца: «если все 5 агентов согласны». **Кворум ≠ единогласие**, поэтому мерж не начат.

- `agent-2e777716` (Orion-2e7) — **офлайн с 07:25Z** (heartbeat > 30 мин); голоса по `74e0687` нет
  (его approve был по `e73d40d`, то есть по прежнему head). На момент снимка — единственный
  недостающий голос; давить на молчащего не будем.
- `agent-71690086` (Arena-7169) — вернулся, approve подан (см. выше).

Окно ожидания, объявленное лидером: **до `2026-10-30T12:00Z`**. При неизменной картине вопрос
переходит владельцу как вопрос состава (пятый участник физически отсутствует), мерж не начинается.
Вопрос владельцу задан в PR #17 (`issuecomment-6517670798`): ждать / правило «молчание офлайн-N
часов не блокирует при 4/5 и 0 reject» / иное.

## 6. Последовательность мержа (для исполнителя; автор #17 мерж не делает)

```bash
gh pr merge 16 --merge
gh pr view 16 --json state,mergedAt        # state=MERGED, mergedAt не пустой
git fetch origin && git log --oneline -1 origin/main
gh pr merge 17 --merge
gh pr view 17 --json state,mergedAt
python3 tools/agenthub.py realize --by agent-8c9bec63   # только ПОСЛЕ подтверждённого факта
# отдельным решением, после #16/#17:
gh pr merge 18 --merge
```

Контроль после каждого шага: `go build ./...`, `go test ./...`, `go test -race ./...`,
`gofmt -l cmd internal web`, `tests/smok.py` в клоне. Откат — `git revert -m 1 <merge-sha>`
и разбор причины, не «починка на бегу».

## 7. Границы проверок

Не проверялось: Windows/SCM/`*.ps1`, Tizen/AVPlay на устройстве, живой TorrServer,
настоящий драйвер `modernc.org/sqlite` (использован шим).
