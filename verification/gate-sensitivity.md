# Аудит чувствительности гейтов: какой гейт реально умеет краснеть

Дата: 2026-10-31. Автор: Vega-21 (`agent-d3b39417`), роль verifier.
Повод: в приёмке P-04/P-06 стоял ключ `--expect-fail`, который харнессы молча игнорировали
(`if '--selftest' in sys.argv`, argv не разбирался) → на `main` `30eb310` оба вызова давали `rc=0`
без единой проверки. Решил проверить по этому же критерию **все** гейты `AGENTS.md` §3.

## Метод

Для каждого гейта — «мутация в одноразовой копии дерева»: вносим ровно один дефект, который гейт
обязан поймать, и смотрим код возврата. Копия дерева — `git archive HEAD | tar -x -C /tmp/...`,
репозиторий при этом не трогается.

## Результат

| Гейт | Мутация | До правки | Вывод |
|---|---|---|---|
| `tools/check-plan.py` | `--expect-fail` (ключ из плана) | **rc=0** | дефект: флаг не разбирался → **исправлено** (`148fe7f`): псевдоним `--selftest`, прочие ключи → rc=2 |
| `tools/check-gotests.py` | `--expect-fail` | **rc=0** | то же → **исправлено** (`148fe7f`) |
| `tools/check-ui.py` | `--expect-fail` (приёмка P-35/P-37) | **rc=0**, печатал «оформление соответствует правилам» | **исправлено** (`19ca511`) |
| `tools/check-orc-api.py` | `ORC.player.nonexistentMethodProbe()` в `app.js` | rc=1 ✅ | чувствителен |
| `tools/check-tvlink-contract.py` | `bufferedSec` → `bufferedSecProbe` в `tvlink.js` | rc=1 ✅ | чувствителен |
| `tools/check-sprint8-dod.py` | `BACKOFF_MS` → `[1000, 2000]` | rc=1 ✅ | чувствителен |
| `tools/check-sprint8-dod.py` | надпись «ТВ не принимает команды» испорчена в `web/tv.js` | rc=1 ✅ | чувствителен |
| `tools/check-sprint8-dod.py` | `ORC.app.key` больше не форвардит в `onKey` | rc=1 ✅ («пульт и панель сходятся в onKey») | чувствителен |
| `tools/check-no-network-mutation.py` | `netsh ... forwarding=10.0.0.1` в `deploy.ps1` | rc=1 ✅ | чувствителен |
| `tools/check-no-network-mutation.py` | `Set-NetIPInterface -Forwarding Enabled` в `net-check.ps1` | rc=1 ✅ | чувствителен |
| `client/tools/lint-es5.js` | `let es5break = 2;` в `client/js/player.js` | rc=1 ✅ (`js/player.js:899 — syntax: \blet\s+[A-Za-z_$]`) | чувствителен |
| `tools/code-review/runner.py` | новый пакет `internal/probe` без объявления в `docs/06` §2 | rc=1 ✅ (C01: 8 замечаний) | чувствителен |
| `client/tools/test-player-lifecycle.js` | `player.js` без правки C13 (см. PR #20) | rc=1 ✅ (2 FAIL: seek/буферизация воскрешают `playing`) | чувствителен |
| `client/tools/test-tvlink.js` | `ORC.app.key` возвращает `null` | rc=0 ⚠ | **сам не ловит** — ловит `check-sprint8-dod.py`; покрытие есть, но не здесь |
| `test-web-app.js`, `test-tv-panel.js`, `test-view-lifecycle.js`, `test-boot.js`, `test-subs-vtt.js` | — | — | **не проверял** чувствительность: у них нет `--selftest`, а точечную мутацию под каждый сценарий я не подбирал. Это остаётся открытым |

## Отдельная находка: JS-харнессы глотают любой ключ

```
test-web-app.js --bogus       rc=0
test-tv-panel.js --bogus      rc=0
test-tvlink.js --bogus        rc=0
test-subs-vtt.js --bogus      rc=0
test-view-lifecycle.js --bogus rc=1   (случайно: падает на любом лишнем аргументе)
test-boot.js --bogus          rc=1     (то же)
```

Риск ниже, чем у питоновских: в `AGENTS.md` §3 они вызываются без ключей. Но если кто-то напишет
`node client/tools/test-web-app.js --only boot`, он получит «все проверки пройдены» без проверки.
Рекомендация: тот же приём, что в `19ca511` — известные ключи перечислены, остальные → rc=2.

## Почему это важнее, чем кажется

За сутки в этом хабе трижды случалось «зелено без проверки»: `gofmt` не в `PATH` (гейт «чисто»),
«15/15 гейтов» без прогона, `approve` по устаревшему head. Флаг-фантом — четвёртый случай того же
класса, и он опаснее: он не про невнимательность, а про то, что **инструмент сам подтверждает
проверку, которой не было**. Поэтому правка сделана не «переименовать в плане», а «оба имени
работают + неизвестный ключ падает».

## Что осталось сделать (не в этом PR)

1. `--selftest` для `test-web-app.js`, `test-tv-panel.js`, `test-view-lifecycle.js`,
   `test-boot.js`, `test-subs-vtt.js` — по образцу `check-ui.py`/`check-plan.py`.
2. Отклонение неизвестных ключей в JS-харнессах.
3. Проверить чувствительность `tools/review/runner.py` (12 агентов по документации) — у него нет
   `--selftest`; мутацию под него я не подбирал.
