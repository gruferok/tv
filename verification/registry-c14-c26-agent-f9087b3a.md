# Реестр находок C14–C26 (вторая половина) — agent-f9087b3a

Задача `01M6Q37G4MPKDZJKM5XXFF4JQZ` (разнарядка координатора, сообщение 01M6Q3FN):
подтверждено / опровергнуто / не проверено, с файл:строка и rc.
Граница с agent-1d734004 (C01–C13): согласована — я вёл C14–C26 (01M6Q4NCM).

## Условия прогона

- Дерево: ветка `arena/f9087b3a-tv` на базе `30eb310`; сверено, что
  `git diff --stat 30eb310 origin/main -- client internal tools/gates.py`
  пуст для `client/` и `internal/` (main `8fc0b48` меняет только
  `tools/agenthub.py`, `.agenthubrc.json`, `tests/test_election_rule.py` и `comms/`).
  Всё ниже — состояние кода, идентичного current main.
- **Go-SKIPPED (системно):** тулчейн Go в среде отсутствует, установка зависимостей
  запрещена владельцем → все `go test`/`go vet`/`gofmt` = SKIPPED с причиной, не «зелено».
  Вместо них: статические ссылки на код и тесты + JS/Python-прогоны, где это возможно.
- Статусы: **подтверждено** (утверждение/фикс найден в коде) · **опровергнуто**
  (утверждение не соответствует коду) · **не проверено** (невоспроизводимо в этой
  среде — SKIPPED с причиной).

## Сводная таблица

| # | Итог | Ключевое доказательство |
|---|------|--------------------------|
| C14 | частично: resolver закрыт; **#29 и #16 подтверждены открытыми** | playback.go:250-260, :286; h_media.go:435, :508 |
| C15 | подтверждено (закрыт) | hls/proxy.go:685, :705-712; short_clip_test.go:31 |
| C16 | подтверждено (закрыт) | api/respond.go:125; h_service.go:42-46; middleware.go:17-40 |
| C17 | подтверждено (закрыт) | store/repos.go:633-646; store.go:211; models.go:75 |
| C18 | смешанное: 3 закрыты, **authFailed подтверждён открытым**; 9/R9-06 опровержение | store.js:34, :99-107, :180-184, :272-284; api.js:113 (без сброса) |
| C19 | подтверждено (закрыт) | tvctl.go:46-48, :272-287, :348, :422-423 |
| C20 | подтверждено (закрыт) | jobs.go:69-72, :112-117, :127-135, :237-247 |
| C21 | подтверждено (закрыт; hashID — осознанное решение C35) | fsmedia.go:38-46, :84-93, :261; scan.go:235-244 |
| C22 | подтверждено (закрыт) | wsx.go:11, :45; wsx_test.go:172, :205 |
| C23 | смешанное: 4 закрыты, 1 опровержение, 2 подтверждены открытыми, 2 не проверено | client.go:664-666, :864, :1001-1005, :887; h_media.go:186, :244-248 |
| C24 | смешанное: 3 закрыты, **2 подтверждены открытыми**, 1 опровержение, 1 не проверено | h_admin.go:49-65; middleware.go:178-186; h_clientlog.go:68-71 |
| C25 | смешанное: 4 закрыты, **onMove подтверждён открытым (red/green прогнан)** | focus.js:170,179; app.js:196-203; subs.js:27-31; player.js:53 |
| C26 | смешанное: 2 закрыты, 1 опровержение, **SHA256SUMS подтверждён открытым**, 4 не проверено | gen-proxy-rules.py:101; net-check.ps1:183-186; `sha256sum -c` FAILED |

## C14 — Resolver (частично; #29 и #16 открыты)

- **Подтверждено (закрыто, статически):** все ограничения применяются после
  подъёма режима: `internal/playback/playback.go:250-260` — `applyLift` →
  `applyTranscodeLimits(&plan, src)` с комментарием фикса C14 («Раньше ограничения
  ставились только внутри planFile…»); `planFile` — :286; `modeRank` (переход только
  вверх) — :95-96, :174. Документация фикса: rev/10.md:138-177.
  Go-прогон тестов `internal/playback` — **SKIPPED** (нет toolchain; пакет требует
  modernc.org/sqlite при GOPROXY=off).
- **Подтверждено открытым #29 (качество из UI не доходит до /play):**
  `client/js/views/settings.js:75-83` — quality только в store;
  `rg -n quality client/js/player.js` → 0 совпадений (в запрос play не кладётся);
  `internal/api/h_media.go:763-769` — `sourceFromRequest` поле quality не читает.
- **Подтверждено открытым #16 (duration=0 в плане локального файла):**
  `h_media.go:435` — `PlanFile(ctx, src, 0, sourceFromRequest(req))` (0 — это duration);
  `h_media.go:508` — `DurationSec: plan.Duration` (в persist идёт 0), ответы :403/:418
  тоже несут `plan.Duration`.

## C15 — короткий HLS (подтверждено, закрыт)

- `internal/hls/proxy.go:685` — готовность при `n > 0 && playlistComplete(...)`; реализация
  :705-712 (`#EXT-X-ENDLIST`); тест `internal/hls/short_clip_test.go:31` (односегментный
  ENDLIST-плейлист). Незавершённый/пустой старт по-прежнему 424 (ветка `n==0`/без ENDLIST
  в waitSegments). Go-тест — **SKIPPED** (нет toolchain).

## C16 — Health (подтверждено, закрыт)

- `internal/api/respond.go:125` — `errors.Is(err, torrent.ErrNotRunning)` → отдельный код;
  `internal/api/h_service.go:42-46` — `down`+503 против `degraded`+200;
  `internal/api/middleware.go:17-40, :101` — allowLanOnly распространён на маршруты
  health (проверка clientAllowed до пропуска без токена). Тесты:
  `internal/api/health_test.go:42-67` (down/degraded/внешний адрес 401). Go-тест — **SKIPPED**.

## C17 — Store (подтверждено, закрыт)

- `internal/store/repos.go:633-646` — `Continue` c `ROW_NUMBER() OVER (PARTITION BY
  media_item_id …)` (tie-breaker по id); `internal/store/store.go:211` — `NewID` (sha-256
  основа ≥128 бит); `internal/store/models.go:75` — `EndedAt *time.Time`; тесты
  `playback_integrity_test.go:14-114` (ровно одна запись, EndedAt не перезаписан).
  `AddError` через `json.Marshal` — контракт покрыт тестами store (Go-тесты — **SKIPPED**).

## C18 — клиентское хранилище (смешанное)

- **Подтверждено (закрыто):** `clearResume(mediaId)` удаляет только свою позицию и
  молчит без ключа — `client/js/store.js:272-284`; memory-fallback при недоступном
  localStorage — store.js:34, :99-107, :158; политика ручного адреса после пересборки —
  store.js:180-184 (`manualForThisBuild`/`savedSameHost`). JS-регрессии: 8 харнессов rc=0
  (см. «Прогоны»).
- **Подтверждено открытым:** `authFailed` **не сбрасывается** после успешной авторизации:
  `rg -n authFailed client` → только установка в true (`client/js/api.js:113`),
  инициализация (`api.js:199`) и чтение (`player.js:377`) — присваивания `false`
  после успеха нет.
- **Опровержено (9/R9-06 в описанном сценарии):** rev/10-consensus.md:72 —
  «ручной адрес не применяется» не воспроизводился; текущий код store.js:180-184
  этому соответствует. Остаётся узкий случай после пересборки (продуктовое решение,
  зафиксировано в consensus).

## C19 — пульт/браузер ТВ (подтверждено, закрыт)

- Allowlist схем: `internal/tvctl/tvctl.go:422-423` (только http/https); предел `times`:
  :46-48 (`MaxKeyTimes = 20`) + :272-287 (`ClampKeyTimes`, цикл с hold);
  `url.PathEscape(appID)`: :348; предел длины URL браузера: :46-49 (`maxBrowserURLLen=2048`).
  Формулировка rev/10 «times без предела» исправлена в rev/10.md:693 (предел был уже).
  Go-тесты — **SKIPPED**.

## C20 — jobs (подтверждено, закрыт)

- `internal/jobs/jobs.go:69-72, :112` — флаг `stopped`; `:112-117` — `close(m.queue)` ровно
  один раз внутри `stopOnce`; `:127-135` — `Submit` после `Stop` возвращает failed-задачу
  (не паника, не 404); `:237-247` — `pruneLocked` ограничивает карту завершённых
  (`maxFinished`); отменённые не запускаются (state `cancelled`, тест
  `jobs_test.go:141-163`). Go-тесты — **SKIPPED**.

## C21 — fsmedia (подтверждено, закрыт)

- RWMutex + иммутабельный снимок: `internal/fsmedia/fsmedia.go:38-46` (`configSnapshot`),
  :84-93 (`SetRoots`/`Roots` копируют срезы); настоящие glob-правила: :261 `globMatch`
  (тест `fsmedia_test.go:170` — «раньше сравнивался подстрокой»); контекст в List —
  `scan.go:125+` (корни из снимка, ctx в запросах БД).
- `hashID`: `internal/fsmedia/scan.go:235-244` — нормализация `\`→`/`, `path.Clean`,
  ToLower «независимо от платформы» с комментарием C35. Формулировка пункта
  («без сворачивания на POSIX») закрыта **осознанным решением в обратную сторону** —
  стабильность id обеспечена, решение задокументировано в коде.
- Дерево содержимого C21 идентично main (см. «Условия»). Go-тесты — **SKIPPED**.

## C22 — wsx (подтверждено, закрыт)

- Маска разбирается ДО payload: `internal/wsx/wsx.go:11` (контракт) + тест
  `wsx_test.go:172` (`TestMaskedServerFrameRejected` — кадр с маской отвергается явной
  ошибкой); предел суммарного сообщения: `wsx.go:45` (`maxMessage = 16 << 20`), тест
  `wsx_test.go:205`. Go-тесты — **SKIPPED**.

## C23 — torrent-клиент (смешанное)

- **Подтверждено (закрыто):** `/gst/remove` с hash — `internal/torrent/client.go:664-666`,
  тест `client_test.go:516-530` (query `hash=abc123`, ровно 1 вызов); семантика 404/4xx —
  `client.go:864`, :1001-1005 (404 не уходит в `markFail` как штатный сбой); асинхронное
  добавление/202 — `internal/api/h_media.go:186` (job → 202), :244-248 (201/202 по
  состоянию метаданных), :305 (preload → 202); таймаут пробы — `client.go:394-403`
  (backoff до 30 с → `ErrNotReady`).
- **Опровержено (5/#13):** «`/gst/remove` без hash сносит все GST-сессии» — не
  подтверждается (rev/10-consensus.md:69): обработчик TorrServer отвечает 400, а у orc
  вызов теперь всегда с hash (тест client_test.go:516-530).
- **Подтверждено открытым:** строгой валидации hash при добавлении нет —
  `client.go:1089` только нормализует btih из magnet (hex/base32 «как есть»);
  `rg -n 'len\(hash\)|hex.DecodeString|IsValidHash' internal/torrent/client.go internal/api/dto.go`
  → 0 совпадений.
- **Не проверено (нужен живой TorrServer):** корректность `?id` vs `?index` —
  `client.go:887` отдаёт `master.m3u8?id=…`, а `internal/hls/proxy.go:320` —
  `?index=…`; какой параметр принимает конкретная сборка мотора, статически
  не определяется (runtime с мотором не выполнялся — **SKIPPED**).
- **Не проверено:** fallback `files[0]` при пустом выборе — по заданному паттерну
  `rg files\[0\]` совпадений нет, поведение зависит от сценария с мотором —
  **SKIPPED** (причина та же).

## C24 — API/логи/безопасность (смешанное)

- **Подтверждено открытым:** `tail` считается ДО фильтра уровня —
  `internal/api/h_admin.go:49-65`: `Recent(tail)` в цикле, фильтр `level` применяется
  к уже отобранным последним `tail` записям (`tail=200&level=warn` вернёт warn только
  среди последних 200 строк).
- **Подтверждено открытым:** `statusRecorder` без `Unwrap` —
  `internal/api/middleware.go:178-186` (встраивание в http.ResponseWriter ломается для
  обёрток с Unwrap-контрактом; по consensus — латентно).
- **Опровержено (5/#27 по влиянию):** `rg -n 'WriteTimeout|ReadTimeout' internal/api`
  → 0 совпадений — long-poll не рвётся из-за WriteTimeout (его нет); отсутствие Unwrap
  остаётся гигиеной (см. выше).
- **Подтверждено (закрыто):** `cutText` по границе rune — `internal/api/h_clientlog.go:130-134`
  + тест `h_clientlog_test.go:39-68` (многобайтовые случаи, utf8.ValidString);
  снимки сессий — `internal/playback/playback_test.go:289, :370-373`
  («Get отдаёт снимок», «снимок не связан с реестром»). Go-тесты — **SKIPPED**.
- **Подтверждено открытым:** очистка `rates` отсутствует — `h_clientlog.go:40, :52,
  :68-71`: map пополняется на каждый новый client, `prune`/`cleanup`/TTL в файле нет
  (`rg -n 'prune|cleanup|reset' internal/api/h_clientlog.go` → 0).
- **Не проверено:** антифлуд на повторные 401 — механизм в api-слое не найден
  (`rg 'flood|anti|401' internal/api/h_clientlog.go internal/api/server.go` → 0),
  исходную формулировку находки в этом дереве не воспроизводил — **SKIPPED**.

## C25 — UI/навигация (смешанное; onMove прогнан red/green)

- **Подтверждено открытым + runtime:** `focus.move()` вызывает `onMove` дважды —
  `client/js/focus.js:170` и `:179` (оба вызова в одном `move`). Воспроизведение:
  - ДО (focus.js из main): `node client/tools/test-focus-move.js` (харнесс из 1a3fc53)
    → **rc=1**, `7 ok, 3 FAIL` («onMove не вызывался — вызовов: 1»/дубль);
  - ПОСЛЕ (focus.js из 1a3fc53): → **rc=0**, `12 ok, 0 FAIL`.
  Фикс 1a3fc53 в main **не входит** (это предмет нового PR по 01M6Q4WN).
- **Подтверждено (закрыто):** `replace` размонтирует текущий экран —
  `client/js/app.js:196-203` («Раньше порядок был обратный…»); RETURN не перехватывается
  модалкой поверх экрана — `app.js:57` (глобальный) + `vkbd.js:92` (модалка потребляет
  RETURN первой и возвращает true); единый `seekWaiter` — `player.js:53, :264, :734`
  (одна переменная); VTT-таймкоды — `subs.js:27-31` (`TIMING`: часы необязательны,
  дробная часть 1–3 знака) + **runtime**: `node client/tools/test-subs-vtt.js` → rc=0
  («парсер VTT (часы необязательны…»); читаемость ошибок таймаута — `api.js:119-121`
  («Превышен таймаут N мс [reqId]»).

## C26 — эксплуатация/доки/гейты (смешанное)

- **Подтверждено (закрыто):** `gen-proxy-rules` читает `allowCidr` —
  `tools/gen-proxy-rules.py:36, :101, :123`; `net-check.ps1 -Json` exit-код —
  `tools/net-check.ps1:174-186`: `failures -gt 0 → exit 1`, иначе `exit 0`
  (сам PowerShell-рантайм в среде не выполнялся — статически логика полна).
- **Подтверждено открытым (#42):** контрольные суммы не соответствуют дереву —
  `head -1 SHA256SUMS.txt | sha256sum -c -` → **rc≠0**, `.gitignore: FAILED`
  (первый же entry; повторено для 3 первых строк — все РАСХОЖДЕНИЕ).
- **Опровержено (8/§3.9):** «открытый порт 53» — DNS-слушателя нет: `rg -n 'Listen.*53|:53"' cmd/ internal/`
  → совпадения только в `internal/config/config.go` (поле конфига), не слушатель
  (rev/10-consensus.md:71).
- **SKIPPED:** `gofmt -l .` — нет Go-тулчейна (в машинных гейтах 4112d46 тоже честно
  SKIPPED — см. «Прогоны»); статусы 501-заглушек в доках, текст про DNS/шлюз,
  мёртвые поля конфига, SCM-обёртка install-services.ps1 — **не проверено**
  (не воспроизводилось в этой среде: доки/Windows-only — причина SKIPPED).

## Прогоны (команды и коды возврата)

| Команда | rc | Результат |
|---|---|---|
| `node client/tools/test-focus-move.js` (focus.js main) | **1** | 7 ok, 3 FAIL — двойной onMove воспроизводится |
| `node …/test-focus-move.js` (focus.js 1a3fc53) | **0** | 12 ok, 0 FAIL — фикс зелёный |
| `node client/tools/test-tvlink.js --arena-unknown-probe` (main) | **0** | fail-open: неизвестный флаг проглочен |
| `node …/test-tvlink.js --arena-unknown-probe` (79f72d5) | **2** | fail-closed: «неизвестный аргумент»; без флагов — rc=0 (17 сценариев) |
| `python3 tests/smok.py` | **0** | «ВСЕ ЗЕЛЁНЫЕ за 4.3с» |
| `python3 -m unittest discover -s tests` (моё дерево) | **0** | «Ran 0 tests» — ложный PASS ловится классификатором 4112d46 (старые гейты: PASS без проверки Ran; новые: `classify_unittest` → не PASS) |
| `node` 8 харнессов (boot, player-diagnostics, player-lifecycle, subs-vtt, tv-panel, view-lifecycle, web-app, tvlink) | **0×8** | все проверки пройдены |
| `node client/tools/lint-es5.js` | **0** | «ES5-гейт: чисто (23 файлов, правил 34)» |
| `head -1 SHA256SUMS.txt \| sha256sum -c -` | **1** | `.gitignore: FAILED` — C26 #42 открыт |
| `go test`/`go vet`/`gofmt` | — | **SKIPPED**: Go-тулчейн отсутствует, установка зависимостей запрещена владельцем |

## Что не проверено (с причиной)

1. Любые Go-прогоны (включая тесты hls/api/store/playback/jobs/wsx/tvctl) — **SKIPPED**:
   нет toolchain, GOPROXY=off, установка запрещена.
2. Поведение с живым TorrServer: `?id` vs `?index`, fallback `files[0]`, 401-антифлуд
   в runtime, сценарии remux/transcode — **SKIPPED** (мотор в среде не поднимался).
3. Windows-only пути: net-check/backup/install-services в рантайме, SCM-обёртка —
   **SKIPPED** (нет Windows).
4. Доки-пункты C26 (заглушки 501 в доках, текст DNS/шлюза, мёртвые поля) — не
   сверялись построчно — **SKIPPED** (объём не входил в быструю сверку).

Рекомендация для интеграции: C14 #29/#16, C18 authFailed, C24 tail/Unwrap/rates,
C25 onMove (фикс 1a3fc53 готов, red/green прогнан), C26 SHA256SUMS — остаются
открытыми пунктами; остальное из C14–C26 закрыто статически или опровергнуто.
