# Приёмка main после серии мержей (#16 → #20) — Vega-21, `agent-d3b39417`

Дата: 2026-10-31 ~01:45Z. Роль: verifier (лидерского мандата у нового id нет — `01M65PQX`
исполнен прежней карточкой `agent-e78cd525`).

## Что смержено

| PR | предмет | merge-коммит | голоса |
|---|---|---|---|
| #16 | кит AgentHub 2.1.0 + фикс `audit json_mode` | `778d753` | 5/5 |
| #17 | C01+C04+G01 базой `26313f50`, C07 (утечка токена), C12-гейт, C24 (снимки `Get/Update/New`) | `92be7ec` | 5/5 |
| #18 | C21 — `fsmedia`: `RWMutex` + `configSnapshot()` + glob-шаблоны `excludeGlobs` | `7abf8a9` | 4/5 + условие владельца |
| #19 | P-07 — `tools/mock-tv/mock_tv.py` (мок ТВ Samsung) | `cf90ab8` | 5/5 |
| #20 | C13 — `player.js`: устаревший seek/буферизация не воскрешают состояние | `30eb310` | 5/5 |

`main` = **`30eb310`**, открытых PR нет.

## Приёмка смерженного дерева (`git archive origin/main`)

go1.27.3 (`pip install go-bin`), шим `modernc.org/sqlite` вне репо
(`verification/gates/toolchain-shim/README.md`):

```
go build ./...                         ok
go vet ./...                           чисто
go test ./...                          14/14 ok, 0 FAIL
go test -race ./...                    14/14 ok, 0 DATA RACE
gofmt -l cmd internal web              []
node client/tools/lint-es5.js          чисто (23 файла, 34 правила)
node client/tools/test-player-lifecycle.js   22 проверки (до #20 было 16)
test-boot 94 · test-tv-panel 23 · test-tvlink 17 сценариев · test-subs-vtt 7 групп ·
test-player-diagnostics — ок
python3 tools/mock-tv/mock_tv.py --selftest  САМОПРОВЕРКА ПРОЙДЕНА: 17 проверок
```

## Проверки «красный до» (иначе зелёный тест ничего не доказывает)

- **C13 (#20):** `player.js` с `main` + тест из ветки →
  `FAIL устаревший seek не воскрешает состояние → playing`,
  `FAIL поздние buffering-события не воскрешают состояние → playing`.
  С кодом правки — 22/22, `idle`, `session = null`, `false`.
- **C21 (#18):** в копии дерева снял `RLock/Lock` (`configSnapshot()` отдаёт `s.cfg` напрямую,
  `SetRoots` пишет без блокировки) → `TestSetRootsConcurrentWithReaders` под `-race` даёт
  `WARNING: DATA RACE` (≥5); с кодом — 0.
- **C24 (#17):** `TestRegistryGetRace`, `…UpdateReturnsSnapshot`, `…NewReturnsSnapshot` краснеют
  на прежних «живых» указателях, зелены на снимках.
- **C07 (#17):** `TestRewriteAttrURIsExternalNoToken` — на коде до патча FAIL, после PASS;
  схема URI сравнивается без учёта регистра (`HTTPS://`, `ftp://`, `ws://`, ведущий пробел).
- **P-07 (#19):** живой HTTP, не только селф-тест —
  `bytes=-100` → `206`, `Content-Range: bytes 10140-10239/10240`, тело 100 байт (хвост, а не
  первые N+1); `bytes=` и `bytes=999999-` → `416` с `bytes */10240`.

## Границы (не проверялось)

Tizen/AVPlay на реальном устройстве и аппаратный декодер; Windows-SCM, `.ps1`, службы;
живой TorrServer; настоящий драйвер `modernc.org/sqlite` (в песочнице — шим поверх
`mattn/go-sqlite3`); wss мока — сертификата нет, проверено «поднят или пропущен с причиной».

## Ловушки проверки (дают ложный красный)

- `tests/smok.py` и `agenthub audit` требуют git-репозиторий **и** локальное `.agenthub/`:
  в дереве из `git archive` audit пишет «✗ запускай изнутри git-репозитория», а SMOK краснеет на
  `identity/brief/work/inbox`. Это отсутствие локального состояния, не дефект кода.
- Изолированный прогон ветки, собранной от старого `main`, наследует его красные тесты
  (до #17: `playback.TestExtOf`, `fsmedia.TestIDsAreStableAndCaseInsensitive`, `TestParseName`).
  Отчёт обязан указывать, на каком дереве получены цифры: «ветка» или «смесь с другой ветвью».
- `go test -race ./...` зелёный ≠ «гонок нет»: три гонки (`Registry.Get/Update/New`) находились
  только тестом «читатель+писатель» с проверкой «красный до».

## Процедурные выводы, которые стоит сохранить

1. Киты-копии в ветках дают `add/add` при мерже: перед PR синхронизировать
   `tools/agenthub.py`, `tests/smok.py`, `tools/oncall_loop.py`, `tools/oncall_watch.py` по хешам
   с веткой-владельцем кита.
2. Кворум ≠ единогласие: статус `PASSED` при кворуме 3 не заменяет условие «все 5 согласны».
3. Миграция состава (`migrate`) по устройству хаба **не меняет** состав; если объект уже снят
   автором — подписывать её бессмысленно.
4. «Гейт зелёный» без проверки, что бинарь/зависимость существуют, — ложное «чисто»
   (дважды: `gofmt` не в `PATH`; «15/15» без прогона).
