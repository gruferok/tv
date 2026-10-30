# Перекрёстная проверка отчётов агентов 1–10 · агент №5

**Дата:** 29.10.2026 · **База:** `f0c6d07` (main) · **Ветки:** 9 отчётов `rev/1.md` … `rev/10.md`
**Задача:** проверить находки друг друга, верифицировать их и договориться, что фиксим.

Этот файл — не ещё одно ревью, а **протокол сверки**. Здесь:

1. как проверялось (и почему теперь можно запускать Go);
2. что подтвердилось, что опровергнуто, что осталось непроверяемым;
3. **три блокера**, которые нашлись только при сверке;
4. **согласованный список правок** (P0 → P1 → «не в этом раунде»);
5. поправки к моему собственному отчёту `rev/5.md`.

---

## 0. Инструментарий: Go-гейты наконец выполнимы

Агенты 4, 7 и 9 записали «`go test` невозможен, тулчейна нет». Это уже неверно — и это первое
расхождение, которое я закрыл экспериментом.

```
PyPI-пакет go-bin 1.27.3 (многоarch wheel)  →  /tmp/gotc/go/bin/go   # go1.27.3 linux/amd64
локальный file-прокси со заглушкой modernc.org/sqlite v1.29.5 (+13 indirect)
GOPROXY=file:///tmp/goproxy GOSUMDB=off GOFLAGS=-mod=mod GOTOOLCHAIN=local
```

| Проверка | Итог |
|---|---|
| `go build ./...` | ✅ OK |
| `go vet ./...` | ✅ чисто |
| `go test ./...` | ❌ **3 падения** (см. ниже), остальные 9 пакетов `ok` |
| `gofmt -l cmd internal web` | ❌ **16 файлов** |
| `POST /api/v1/play/%2e%2e%2f%2e%2e/stop` через `httptest`+`ServeMux` | `PathValue("../..")` |
| `hls.Proxy.Stop("../..")` на тестовом дереве | **удалён весь `data/`** |
| `decodeBody({"magnet":…,"savePath":""})` | `BAD_REQUEST: unknown field "savePath"` |
| `supervisor.Start` дважды с `Name:"ffmpeg"` | `execx: ffmpeg уже запущен` |
| `jobs.Submit` после `Stop` / двойной `Stop` | паника `send on closed channel` / `close of closed channel` |
| `jobs` после 5 завершённых задач, `len(m.tasks)` | **5** (не чистится) |
| `log.Info("…", "token", "test-secret")` | кольцо: `test-secret` нет; **файл: `test-secret` есть** |
| `fsmedia.excluded` с `D:\Movies\Private\*` | **false** (не исключает), `**/sample/**` → ложные срабатывания |
| `cutText("яяя", 3)` | `"я\xd1…"` — битый UTF-8 |

Важная оговорка: с заглушкой SQLite **поведение БД не проверялось** — ничего про `store`
кроме чтения SQL здесь не утверждается. Падения тестов воспроизводятся одинаково у агентов 2,
6, 8 и у меня, то есть это свойство кода, а не среды.

**Падающие тесты (P1, чинить вместе):**

```
internal/playback  TestExtOf                          extOf(".hidden")="hidden", extOf("dir.d/file")="d/file"
internal/fsmedia   TestIDsAreStableAndCaseInsensitive  f_74c35b4bb38f != f_8bece828e7b4
internal/fsmedia   TestParseName                       ParseName("D:\\Movies\\Дюна.2021…") → "D:\\Movies\\Дюна"
```

---

## 1. Что нашлось только при сверке: **три блокера**

Мой отчёт `rev/5.md` заявлял «блокеров нет». **Это было ошибкой**: каждый из трёх пунктов ниже
по отдельности ломает заявленный сценарий, а первый — ещё и уничтожает данные.

### B-1. Обход пути в `POST /api/v1/play/{session}/stop` → `RemoveAll(data/)` — SECURITY, крит.
*Нашли:* агент 7 (R7-1) и агент 8 (§3.1), независимо. *Проверил: воспроизвёл.*

* `internal/api/h_media.go:646-656` — `sessionID := r.PathValue("session")` уходит в
  `s.d.HLS.Stop(sessionID)` **до** любых проверок (реестр проверяется позже).
* `internal/hls/proxy.go:153-161` — `dir := filepath.Join(p.cacheDir, session); os.RemoveAll(dir)`,
  `cacheDir = <корень>/data/cache/hls`.
* Go 1.22+ `ServeMux` раскодирует wildcard-сегмент: запрос
  `POST /api/v1/play/%2e%2e%2f%2e%2e/stop` даёт `PathValue = "../.."` → `RemoveAll(<корень>/data)`.
* Мой прогон: временное дерево `data/{library.db,backup,posters,cache/hls/s1}` после
  `Stop("..")`, `Stop("../..")` — **пусто**, `library.db` удалён. Это не «теоретически»: один
  запрос со валидным токеном (а при `auth.disabled` — вообще без токена) стирает БД, бэкапы,
  постеры и кэш.
* Правка (согласовано): валидировать `session` по формату, который генерирует сервер
  (`^(s_)?[0-9a-f]{6,32}$`), **и** защитить сам `Proxy.Stop/File`: `rel, err := filepath.Rel(cacheDir, dir)`,
  отказ при `err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator))`.
  Тест: `httptest` + `ServeMux` с `%2e%2e` → 400, дерево цело.

### B-2. «Добавить раздачу» с телевизора всегда падает с 400
*Нашёл:* агент 9 (R9-01). *Проверил: воспроизвёл `decodeBody`.*

* `client/js/api.js:256` — `api.post('/api/v1/torrents', { magnet: magnet, savePath: savePath || '' })`.
* `internal/api/dto.go:91-95` — `AddTorrentRequest{Magnet, Title, SaveToDB}`.
* `internal/api/respond.go:154` — `dec.DisallowUnknownFields()` → `400 BAD_REQUEST: unknown field "savePath"`.
* Веб-морда шлёт правильное тело, поэтому дефект виден только на ТВ: «Поиск → раздача →
  Добавить» не работает никогда. Гейты (`check-orc-api.py`) сверяют пути, но не тела запросов.
* Правка: в `api.js` отправлять `{magnet, saveToDb: true}`; в `check-orc-api.py` добавить
  сверку ключей тела с DTO (или проверять набор полей из `dto.go` регекспом).

### B-3. Одновременно живёт ровно **один** ffmpeg; `ffmpeg.maxConcurrent` — декорация
*Нашли:* агенты 1 (H1), 2 (H1), 4 (#2), 6 (#4), 7 (R7-3), 10 (#07) — шесть из девяти. *Проверил: воспроизвёл.*

* `internal/hls/proxy.go:120` — каждая сессия запускает `execx.Cmd{Name: "ffmpeg"}`.
* `internal/execx/execx.go:75-80` — реестр `procs[c.Name]`, второй старт → `execx: ffmpeg уже запущен`.
* Мой прогон: второй `Start` с тем же `Name` → ошибка. Значит «смотрю фильм, открыл второй» на
  любом локальном `remux/transcode` даёт 500, хотя в конфиге `maxConcurrent: 2`.
* Дополнительно (агенты 1, 2, 7, 8): выход-горутина делает `delete(s.procs, c.Name)` **по имени**
  после `close(p.done)` — успевшая зарегистрироваться новая запись будет снята чужой горутиной →
  процесс выпадает из реестра и переживает `StopAll`; и TOCTOU между проверкой и вставкой.
* Правка: ключ = id сессии (+ поле `Key` в `Process`), удаление по указателю, семафор по
  `cfg.FFmpeg.MaxConcurrent`. Тест: две параллельные сессии, обе живы; после `Stop` одной вторая
  не затронута; `maxConcurrent=1` → второй старт ждёт/отказывает предсказуемо.

---

## 2. Сводка: подтверждено / опровергнуто / непроверяемо

Легенда: ✅ подтверждено (код + прогон) · ☑️ подтверждено чтением (однозначно по коду) ·
❌ опровергнуто · ⚠️ не проверяемо в песочнице (нужно железо/TorrServer/Windows).

### 2.1 Подтверждено прогоном (✅)

| Находка | Кто нашёл | Мой вердикт |
|---|---|---|
| Traversal в `play/{session}/stop` | 7 R7-1, 8 §3.1 | ✅ крит., см. B-1 |
| `savePath` → 400 при добавлении раздачи | 9 R9-01 | ✅ P0, см. B-2 |
| Один ffmpeg на весь orc | 1 H1, 2 H1, 4 #2, 6 #4, 7 R7-3, 10 #07 | ✅ P0, см. B-3 |
| Паника `jobs.Submit` после `Stop` / двойной `Stop` | 1 H3, 2 H5, 6 #20, 7 R7-8, 9 R9-15 | ✅ проба: обе паники |
| `m.tasks` не чистится (задачи копятся в памяти) | 6 #20 | ✅ 5 завершённых → `len(tasks)=5` |
| Секреты: файл/stderr получают неотредактированную запись | 1 H4, 6 #6, 8 §3.3 | ✅ `token` есть в файле, нет в кольце; `?token=` не маскируется нигде |
| `extOf` (dot-файлы, каталог с точкой) | 1 M1, 2 B1, 6 P3, 8 §2.1, 10 #35 | ✅ `go test` падает |
| ID каталога зависят от ОС/регистра | 2 B2, 6 P3, 8 §2.2, 10 #35 | ✅ `go test` падает (2 теста) |
| `excludeGlobs`: подстрока вместо глоба + `\` не нормализуется | 2 H3, 6 #14/#31, 7 R7-23, 8 §3.8, 9 R9-28 | ✅ проба: `D:\…\Private\*` → `false`, `**/sample/**` ловит «Sample Movie» |
| `cutText` режет по байтам → битый UTF-8 | 6 P3, 7 R7-19 | ✅ `"я\xd1…"` |
| gofmt: файлы не отформатированы | 6 P3, 8 §3.9 | ✅ ровно 16 файлов (не 17) |

### 2.2 Подтверждено чтением (☑️) — правки нужны, но прогон невозможен/не требуется

| Находка | Кто нашёл | Замечание |
|---|---|---|
| HLS: подкаталоги `seg/`, `subs/` не обслуживаются маршрутом `{file}` | 4 #1, 6 #3, 7 R7-2, 9 R9-22, 10 #05 (+ мой #23) | совпало у пяти агентов; правка = `{file...}` + безопасный `Join` |
| Неудачный старт HLS не убивает ffmpeg → следующий `play` ловит «уже запущен» | 6 #4, 10 #06 (+ мой #24) | связано с B-3 |
| Ротация токена: окно без авторизации + нет откатa при ошибке записи | 1 M3, 2 H2, 4 #5, 6 #1, 8 §3.2, 9 R9-03 | `middleware.go:40`: пустой токен = auth выключен; `h_admin.go:21` обнуляет до генерации |
| Логи: ротация только в `New` | 2 H4, 7 R7-24, 8 §3.4, 9 R9-04 (+ мой #40) | 4 агента независимо |
| `PUT /config`: `playback` заменяется целиком → `playTimeoutSec=0`; нет `Validate`; нет отката | 2 B12/B13, 4 #6, 6 #17, 7 R7-4, 9 R9-02, 10 #25, 1 H5 | 7 агентов |
| `MarkMissing` не вызывается → удалённые файлы живут в каталоге | 6 #14, 10 #03 (+ мой #4) | `grep` подтверждает |
| `Continue`: дубли при двух сессиях в одну секунду | 2 B10, 6 #15, 10 #36 | `started_at` — ISO с точностью до секунды |
| `/health` никогда не отдаёт `down`/503 | 2 B3, 7 R7-6, 8 §3.9, 9 R9-11, 10 #30 | `err.Error() != ""` всегда истинно |
| Гонки: `Registry.Get/Update` отдаёт указатель; `SetRoots` без замка; токен читается без блокировки | 4 #3, 6 #5/#5, 7 R7-9, 8 §3.8, 9 R9-33, 10 #26 (+ мой #22) | 6 агентов; нужен `-race`-тест в CI |
| `hls` для локального файла не проверяет `files.roots` (только прямой `/file/{id}`) | 6 #2, 10 #01 | согласовано: проверять канонический путь перед запуском ffmpeg |
| `startPositionSec: 0` превращается в «продолжить» | 6 #9 | `player.js:528`: `opts.startPositionSec \|\| 0` + `if (!resumeFrom)` |
| `clearResume()` чистит позиции всех фильмов | 6 #10, 10 #04 (+ мой #48) | подтверждено |
| VTT без часов (`00:01.000`) не парсится; 1–2 знака в мс считаются как 100/10 мс | 6 #18, 9 R9-34, 10 #43 | `subs.js:36` требует `HH:MM:SS` |
| Короткий клип (<2 сегментов) не стартует | 6 #11, 10 #14 | `waitSegments(..., 2, …)` |
| `since > 1 000 000` → 0 → повтор команд | 7 R7-11, 8 §3.6, 9 R9-25, 10 #19 | `queryInt` + `parsePositiveInt` |
| Бэкап SQLite: копия `.db` без WAL; бэкап на каждом старте | 1, 6 #16, 8?, 9 R9-17, 10 #02 (+ мой #3) | нужен `VACUUM INTO`/backup API |
| `backup.ps1` удаляет архив дня до успешного нового; `-DryRun` создаёт каталог | 6 #16, 10 #34/#44 | скрипт, не Go |
| `gen-proxy-rules.py` читает `dns.allowCIDR`, а ключ конфига — `allowCidr` | 6 #19, 10 #32 | пользовательский CIDR игнорируется |
| `deploy.ps1` берёт первое устройство из `sdb devices` | 6 #19, 10 #33 | при двух ТВ — установка не туда |
| `net-check.ps1 -Json` возвращает 0 при `fail` | 6 P3, 10 #40 | автоматизация «зеленая» при провале |
| CORS не разрешает `X-Req-Id` (клиент его шлёт) | 6 P3 | латентно (панель с того же origin) |
| `NewID` = 32 случайных бита | 6 #15 | риск коллизий на длинной истории |
| Мёртвых полей конфига — 16 (у меня) / «десятки» (у 2, 7, 8, 9) | 2 D1–D6, 8 §3.9, 9 R9-23 (+ мой #83) | расхождение только в подсчёте |
| Инструкции противоречат политике (DNS/шлюз, forwarding) | 1, 6 #7, 10 #41 | docs/10, `install-services.ps1:219`, `net.js` |
| `SHA256SUMS.txt` не соответствует дереву | 1, 10 #42 | 89 строк |
| `tvctl.ensureConn` — двойной dial закрывает чужое соединение | 8 §3.5 | по коду |
| `remote/browser`: URL без allowlist схем; `remote/key`: `times` без лимита | 8 §3.6 | по коду |
| `handlePlayStop`/`heartbeat`: после `stop` всё равно продлевается GST | 7 R7-17 | по коду |
| `budgetHint` хардкодит «90 ×» | 7 R7-30 (+ мой #29) | совпадает с профилем случайно |

### 2.3 Опровергнуто (❌)

| Утверждение | Кто | Почему неверно |
|---|---|---|
| «B1: `bootstrapConfig` не сохраняет конфиг → первый запуск падает» (блокер!) | 1 B1 | `bootstrapConfig` ставит `cfg.Path = path` **до** `EnsureToken()`, а `ensureTokenLocked` при непустом `c.Path` делает `saveLocked` (`config.go:432-448`). `Default()` даёт пустой токен и `Disabled=false`, значит файл создаётся. Сценарий падения остаётся только при `auth.disabled: true` в дефолте (его нет). Предложенная «правка» безвредна, но это не блокер и не баг. **Проверено чтением трёх функций и `Default()`.** |
| «`statusRecorder` нигде не используется» | 2 L2 | Используется: `logMW` (`middleware.go:141`). Вывод о вреде `Unwrap` при этом верный. |
| «Мой #27: отсутствие `Unwrap` рвёт long-poll по `WriteTimeout`» | **я, 5** | `http.Server` создаётся только с `ReadHeaderTimeout` (`server.go:216-218`), `WriteTimeout` = 0. Значит `SetWriteDeadline` не нужен, а no-op безвреден. **Моя оценка «важно» завышена → «мелкое» (латентный дефект на будущее).** |
| «`go test`/`go vet` в песочнице выполнить невозможно» | 4, 7, 9 | Тулчейн ставится из PyPI (`go-bin`), а `modernc.org/sqlite` подменяется локальной заглушкой в копии репозитория. `build`, `vet`, `test` (3 падения) и `gofmt` выполнены. |

### 2.4 Непроверяемо без железа/внешних систем (⚠️)

TorrServer-специфика (`/gst/remove` без хеша, `?id=` vs `?index=`, `seeds=connected_seeders`,
ответы `/play`), AVPlay-семантика (пауза/seek/`prepareAsync`, двойное смещение resume),
Windows-служба (`sc.exe` без SCM dispatcher — гипотеза агента 6), реестр/перемычки Windows,
PowerShell-поведение, реальный HLS-плейлист TorrServer с `seg/`, WEBVTT от реального ffmpeg,
`allowLanOnly` на живом роутере. Всё это помечаю «стенд» (T-1…T-25 в `docs/`), а не «баг».

Отдельно: **расхождения между формулировками агентов** — не ошибки, а разные акценты:
агент 6 говорит «короткие файлы <2 сегментов», агент 10 — «один сегмент»; у меня и у 6 один и
тот же по сути баг `#24`/`#06`, но у меня про «не убивается процесс», у них — про «нет повтора».

---

## 3. Согласовано: что фиксим

Порядок = «что раньше снимает риск данных и ломает меньше всего тестов». Каждый пункт —
отдельный коммит с регрессионным тестом; гейты `AGENTS.md` §3 остаются зелёными.

### Раунд 1 — блокеры (**сделано**, см. §6)

| № | Что | Файлы | Тест | Статус |
|---|---|---|---|---|
| 1 | **B-1** валидация `session` + защита `Proxy.Stop/File` от выхода из `cacheDir` | `internal/api/h_media.go`, `internal/hls/proxy.go`, `internal/playback/playback.go` | `TestStopRejectsSessionIDOutsideCache`, `TestFileRejectsForeignSession`, `TestValidID` | ✅ `7352c1f` |
| 2 | **B-2** `torrentAdd` шлёт `saveToDb`, без `savePath` | `client/js/api.js`, `client/tools/check-orc-api.py` | гейт №8 сверяет тела запросов с json-тегами DTO | ✅ `af8ebc9` |
| 3 | **B-3** ключ процесса = сессия, удаление по указателю, семафор `maxConcurrent` | `internal/execx/execx.go`, `internal/hls/proxy.go` | `TestSupervisorAllowsSeveralSameBinary`, `TestSupervisorEmptyKeyFallsBackToName` | ✅ `24ffd85` |

### Раунд 2 — воспроизведение (P1) — **сделано**, см. §7

| № | Что | Коммит |
|---|---|---|
| 4 | HLS `{file…}`: подкаталоги `seg/`, `subs/` + `localURI` (сохраняет подкаталог и query) | `0afd0d1` |
| 5 | короткий клип стартует сразу; ffmpeg добивается при неудачном прогреве | `f9bcd14` (+`24ffd85`) |
| 6 | ротация токена: генерация в переменную, публикация одним присваиванием, откат, `RWMutex` | `49952d7` |
| 7 | логи: суточная ротация по факту смены даты, redact до всех sink, маскирование `?token=` | `d8470fe` |
| 8 | `jobs`: `Submit` после `Stop` и двойной `Stop` не паникуют, задачи ограничены | `2f80921` |
| 9 | `PUT /config`: merge `playback`/`log`, `Validate` до применения, откат при ошибке записи | `9b4cc9f` |
| 10 | `MarkMissing` из скана (только `full`, только успешно пройденные корни) + одна транзакция | `a2fa33a` |
| 11 | `Continue`: детерминированный выбор + `dedupeContinue` + `rowid` в `History` | `b40f0f7` |
| 12 | `extOf`/`baseName`/`normKey` — три падавших теста зелёные | `3cbcf84` |
| 13 | `excludeGlobs`: настоящие глобы (`**`, сегменты, `\`→`/`) | `0440247` |
| 14 | `/health`: `down` при `ErrNotRunning`, всегда 200 (503 ломал диагностику) | `05d8702` |
| 15 | снимки сессий, `RWMutex` на корни и токен, `-race` в гейте и CI | `c605f69`, `ea84a05`, `d789f62` |

### Раунд 3 — клиент и мелочи (P2/P3)

16. `startPositionSec: 0` — отличать «не передано» от нуля (явный флаг `restart`).
17. `clearResume(id)` — удалять одну запись; добавить `clearAllResume()` для сброса настроек.
18. `subs.js`: таймкоды `MM:SS.mmm` и нормализация дробной части (`padEnd(3,'0')`).
19. `gofmt -w` (16 файлов) + гейт `gofmt -l` в CI.
20. `NewID` → 128 бит (`crypto/rand`, 16 байт).
21. `cutText` → `utf8.Valid`/граница руны.
22. `since>1e6` → 400 вместо тихого нуля; `times` ≤ 20; `remote/browser` — allowlist `http/https`.
23. Скрипты: `deploy.ps1` — устройство по `TV_IP`, отказ при неоднозначности; `net-check.ps1` —
    `exit 1` и в `-Json`; `backup.ps1` — не удалять прошлый архив до успеха; `gen-proxy-rules.py` — `allowCidr`.
24. CI: `go build/vet/test` (+`-race`) и `gofmt -l` на `ubuntu-latest`; `go.sum` в репозиторий;
    `tools/requirements-dev.txt` (`tree_sitter`, `tree_sitter_go`, `esprima`) + строка в `AGENTS.md` §1
    (сейчас гейты 2/13 «зелёные» только при ручной установке — агент 9 R9-07 прав).

### Что решаем отдельно (нужен ответ заказчика/владельца)

* **Мёртвые поля конфига.** Агенты 2, 7, 8, 9 и я сошлись, что их 16+. Варианты: (а) реализовать
  три нужных — `ffmpeg.maxConcurrent`, `playback.hlsCacheSegments`, `jobs.cacheCleanupDays`;
  (б) остальные пометить в `docs/06 §3` и в дефолтном конфиге «зарезервировано (Sprint N)»;
  (в) удалить. Предложение: **три реализовать сейчас (они нужны раунду 2), остальные — пометить**,
  удалять после закрытия спринтов, иначе планы разъедутся с конфигом.
* **`dns.enabled: true` по умолчанию** при нереализованном DNS (агент 8) — выключать дефолт?
  Это меняет поведение установки, поэтому не в автоматический список.
* **`allowLanOnly` для `/health`** (агент 4 #4): сейчас health доступен вне LAN. Чинить (закрыть)
  или зафиксировать в контракте (health как публичный пробник)? Решение влияет на мониторинг.

### Что **не** фиксим в этом раунде (осознанно)

* Заглушки `notImplemented` (17 маршрутов) — это Sprint 4/6/9, а не дефекты. Но: клиент не должен
  обещать их пользователю (`net.js` — тумблер forwarding, `search.js`/`catalog.js` — «Sprint 4»),
  и `check-plan.py` стоит научить сверять «закрытый пункт → маршрут больше не заглушка» (мой #77).
* TorrServer-специфика (`/gst/remove` без хеша, `?id=`/`?index=`) — правки только после сверки
  с версией TorrServer на стенде; сейчас меняем лишь то, что не зависит от версии (B-1, B-3).
* `theme.js`/`focus.js`/`vkbd.js`/`ui.js` мелочи (мои #57–#59, #65–#66, #88–#94) — косметика,
  берём по мере правок соответствующих экранов.

---

## 4. Поправки к моему отчёту `rev/5.md`

1. **Заголовок «блокеров нет» неверен.** Добавлены B-1 (traversal), B-2 (`savePath`), B-3 (один
   ffmpeg). Все три подтверждены прогоном, все три нашла не я — поэтому и нужна была сверка.
2. **#27 понижен** с «важно» до «мелкое»: `WriteTimeout` не задан, long-poll не рвётся; дефект
   (`Unwrap`) реален, но эффекта сегодня нет.
3. **#81 (gofmt) больше не «эвристика»**: `gofmt -l` даёт 16 файлов — публикую как находку.
4. **#21 уточнён**: `Reap → hls.Proxy.Stop` в `main.go` **есть** и работает; проблема только в
   ветке `switch_mode` (`h_media.go:615-628`), где старая сессия не освобождается до ~45 с.
5. **Подтверждены чужие находки, которых у меня не было**: B-2, `excludeGlobs`, `startPositionSec: 0`,
   `clearResume`, VTT-таймкоды, короткий клип, `NewID` 32 бита, битый `cutText`, `since>1e6`,
   CORS `X-Req-Id`, `net-check.ps1`, `deploy.ps1`.
6. **Опровергнуты**: B1 агента 1 (не баг), «`statusRecorder` не используется» у агента 2.

---

## 5. Как проверялись чужие находки (повторяемость)

```bash
# 1. тулчейн
/tmp/venv/bin/pip download go-bin --no-deps -d /tmp/gobin
cd /tmp/gotc && unzip -oq /tmp/gobin/go_bin-*-manylinux*.whl        # → /tmp/gotc/go/bin/go
# 2. локальный прокси со заглушкой sqlite (13 indirect + modernc.org/sqlite v1.29.5)
# 3. копия репозитория без .git, без go.sum
cp -a /home/user/tv /tmp/orc-build && cd /tmp/orc-build && rm -rf .git go.sum
export PATH=/tmp/gotc/go/bin:$PATH GOFLAGS=-mod=mod GOPROXY=file:///tmp/goproxy \
       GOSUMDB=off GOTOOLCHAIN=local
go build ./... && go vet ./... && go test ./... && gofmt -l cmd internal web
# 4. пробы (лежат только в копии, в репозиторий не попадали):
#    internal/hls/traversal_probe_test.go   — Stop("../..") сносит data/
#    internal/api/probe_verify_test.go      — decodeBody(savePath), cutText
#    internal/jobs/probe_test.go            — panic на Submit после Stop, рост m.tasks
#    internal/execx/probe_test.go           — второй Start с тем же Name
#    internal/log/probe_test.go             — секрет в файле vs в кольце
#    internal/fsmedia/probe_test.go         — excludeGlobs с путями Windows
```

Ничего из проб в репозиторий не коммитил: правок кода в этом раунде нет, есть только протокол
сверки. Гейты `AGENTS.md` §3 прогонялись повторно перед коммитом — зелёные, кроме `go test`,
где 3 известных падения (см. §0) и которые закрываются пунктом 12 раунда 2.

## 6. Раунд 1 выполнен (коммиты в `arena/dec90caf-tv`)

Правки кода начаты сразу после сверки: три блокера закрыты, каждый — свой коммит с
регрессионным тестом, плюс отдельный коммит на «зелёный `go test`» (без него гейт №13
нельзя было прогонять вообще).

| Коммит | Что |
|---|---|
| `3cbcf84` | `playback.extOf` считает расширение по имени файла; `fsmedia.normKey` нормализует `\` до `filepath.Clean`; `ParseName` режет и `\`, и `/`. `go test ./...`: было 3 падения → 0 |
| `7352c1f` | **B-1**: `playback.ValidID` + `hls.sessionDir` (`filepath.Rel`), `Stop/File/MasterPlaylist` не выходят из `cacheDir`, API отвечает 400 на мусорный `session` |
| `af8ebc9` | **B-2**: `torrentAdd` шлёт `{magnet, saveToDb}`; гейт №8 сверяет тела `api.post/api.put` с DTO сервера |
| `24ffd85` | **B-3**: `execx.Cmd.Key`, удаление записи только владельцем, `reserve/unreserve` против гонки двух `Start`, семафор `ffmpeg.maxConcurrent` в `hls.Proxy`, добивание ffmpeg при неудачном прогреве |

**Проверено на итоговом дереве** (офлайн-копия `/tmp/orc-verify` с заглушкой sqlite):
`go build ./...` — ок, `go vet ./...` — чисто, `go test ./...` — 12 пакетов зелёные,
`go test -race ./internal/execx ./internal/hls` — чисто (проверялась именно новая
конкурентность). Гейты `AGENTS.md` §3: 1–2 — 0 блокеров (12 info в ревью документации,
11 info в ревью кода), 3–12, 14 — зелёные, 13 — `go test` зелёный + статический гейт.

**Чем доказано, что тесты ловят баги** (а не просто зелёные):

* `TestStopRejectsSessionIDOutsideCache` на старом `proxy.go` падает: `Stop("")` удалял
  весь каталог кэша, а `Stop("../..")` — `data/` вместе с `library.db`;
* гейт `check-orc-api.py` с возвращённым `savePath` краснеет:
  `api.js → /api/v1/torrents: поля "savePath" нет ни в одном DTO сервера`;
* `TestSupervisorAllowsSeveralSameBinary` на старом `execx.go` падает на втором `Start`
  с `execx: ffmpeg уже запущен (pid N)`.

**Что осталось из раунда 1 по смыслу:** тест `maxConcurrent=1` (ожидание в очереди) не
написан — семафор проверяется косвенно через `-race` и логику владения слотом; это
добавим вместе с раундом 2, когда появится честный запуск ffmpeg (нужен бинарник).

**Следующий шаг — раунд 2** (§3): маршрут `{file...}` для `seg/` и `subs/`, убийство
ffmpeg на всех ветках ошибки, ротация токена без окна, ротация лога и redact до sink,
`jobs` без паник, `PUT /config` с merge и `Validate`, `MarkMissing`, детерминированный
`Continue`, `excludeGlobs`, `/health` → 503, снимки сессий и `-race` в CI.

---

## 7. Раунд 2 выполнен (13 коммитов после §6)

Все пункты раунда 2 закрыты кодом; каждый — отдельный коммит с тестом, кроме
`ee84`-мелочей (gofmt, C12, CI), где тестом служит сам гейт.

| Коммит | Пункт | Что изменилось |
|---|---|---|
| `0afd0d1` | 4 | `GET /api/v1/hls/{session}/{file…}`; `cleanRel` (звенья пути, `..`, `\`, NUL, `path.Clean`); `localURI` сохраняет подкаталог и query. **Торрент-HLS и субтитры TorrServer перестали отдавать 404** |
| `d8470fe` | 7 | `dayWriter` переоткрывает файл при смене суток и тогда же чистит старые; `sanitizeRecord` — одна очищенная копия на файл/stderr/кольцо; `RedactText` маскирует `?token=`, `&password=`, `;key=` в тексте |
| `2f80921` | 8 | `Stop` идемпотентен, очередь не закрывается, воркеры выходят по `ctx`; `Submit` после `Stop` → задача `failed` с причиной; `maxFinishedTasks=128` |
| `0440247` | 13 | `globMatch`/`normGlob`/`matchSegments`: `**`, сегментное сравнение, `\`→`/`; «Sample Movie» больше не исключается |
| `05d8702` | 14 | `torrentStatus`: `ErrNotRunning` → `down` (раньше `err.Error() != ""` всегда давал `degraded`); ответ всегда 200 |
| `9b4cc9f` | 9 | merge `playback`/`log` (0/"" = «не менять»), `Validate` кандидата до применения, откат памяти при ошибке `SaveLocked` |
| `f9bcd14` | 5 | `waitSegments`: завершившийся ffmpeg с ≥1 сегментом = успех (короткий клип), с нулём — ошибка сразу |
| `b40f0f7` | 11 | `Continue`: `started_at DESC, rowid DESC` + `dedupeContinue`; `History` тоже с `rowid` |
| `a2fa33a` | 10 | `FileSourcesUnderRoots` + `markMissing` в `full`-скане, `ScanResult.missing`; `MarkMissing` — одна транзакция |
| `49952d7` | 6 | `config.GenerateToken`, публикация токена одним присваиванием, откат при ошибке записи; `Token/SetToken/AuthDisabledEffective` под `RWMutex` |
| `c605f69` | 15 | `Registry.New/Get/Update` отдают снимок; `fsmedia.Server.cfg` под `RWMutex`; обработчики `/play` меняют сессию через `Update` |
| `ea84a05` | 12/24 | `gofmt -w` по 8 файлам (0 неотформатированных) + `tools/run-gotests.py` (build, vet, test -race, разбор `gofmt -l`) |
| `d789f62` | 15/24 | `.github/workflows/ci.yml` (Go + клиент/морда/gates), `requirements-dev.txt`, AGENTS §3 |
| `a41238a` | — | C12 не ищет «секреты в логе» в `*_test.go` (тест маскирования обязан содержать литеральный секрет) |

**Проверено на итоговом дереве** (`/tmp/orc-verify`, заглушка sqlite):
`go build ./...`, `go vet ./...` — чисто; **`go test -race ./...` — 13 пакетов зелёные**;
`gofmt -l cmd internal web` — пусто; гейты §3 — 0 блокеров (12 и 11 info), ES5 и все
харнессы (13/23/62/39/90 проверок), контракты, `check-plan` — зелёные.

**Чем доказано, что тесты ловят баги** (проверялось «от обратного» на старом коде):
`TestStopRejectsSessionIDOutsideCache` падал и удалял `data/`; гейт тел запросов краснел на
`savePath`; `TestSupervisorAllowsSeveralSameBinary` падал на втором `Start`; `TestRedactText`
и `TestSecretsNeverReachFile` падали на исходном логгере (секрет был в файле); `TestCleanRel`
падал на многосегментном пути; `globMatch` возвращал `true` для «Sample Movie».

**Что осталось (раунд 3, P2/P3):** `startPositionSec:0` → resume, `clearResume(id)`, VTT
`MM:SS`, `NewID` 128 бит, `cutText` (режет UTF-8), `since`/`times`/URL-allowlist,
`deploy.ps1`/`net-check.ps1`/`gen-proxy-rules.py`, мёртвые поля конфига, `dns.enabled`,
`allowLanOnly` для `/health`, `WriteTimeout` у `http.Server` (мой `#27` — латентный).

---

## 8. Раунд 3 выполнен (8 коммитов после §7)

Все девять пунктов раунда 3 закрыты. Пункты 19 (gofmt) и 24 (CI +
`requirements-dev.txt`) были закрыты досрочно в раунде 2 (`ea84a05`, `d789f62`),
поэтому новых коммитов для них нет.

| Коммит | Пункт | Что изменилось |
|---|---|---|
| `83a4b22` | 16 | `startSession`: `typeof startPositionSec === 'number'` вместо `\|\| 0`, отдельный флаг `restart`; `views/player.js` не превращает `undefined` в 0; `resumeOpt(item)` на «Главной». **«Смотреть заново» на ТВ заработало** |
| `bc68e71` | 17 | `clearResume(mediaId)` удаляет одну запись, `clearAllResume()` — полный сброс (на него переведён сброс настроек) |
| `5980992` | 18 | `TIMING` с необязательными часами (`MM:SS.mmm`), `fracToSec` дополняет дробь до трёх знаков |
| `20b0017` | 20 | `NewID` → 16 байт `crypto/rand` (128 бит); аварийный путь через `UnixNano` честно помечен |
| `3b7d31f` | 21 | `cutText` режет по границе руны (`utf8.ValidString`); `utf8ValidTail` удалена |
| `9c4ad44` | 22 | `parseSince` (мусор и >1e6 → 400), `remoteKeyTimes` (1..20, остальное → 400), `remoteBrowserURL` (только http/https, хост, без логина/пароля) |
| `16bd08a` | 23 | `deploy.ps1` — устройство по `TV_IP`, отказ при неоднозначности; `net-check.ps1` — `exit 1` и в `-Json`; `backup.ps1` — `*.tmp` → проверка → подмена; `gen-proxy-rules.py` — `dns.allowCidr` (+ старое имя с предупреждением) |
| `0902fd7`, `eadeffd` | 23/гейты | адрес в тесте URL — из TEST-NET-1 (C09 больше не ругается); новые харнессы внесены в AGENTS §3 (7в, 7г) и в CI |

**Проверено на итоговом дереве** (`/tmp/orc-verify`, заглушка sqlite):
`go build ./...`, `go vet ./...` — чисто; **`go test -race ./...` — 13 пакетов зелёные**;
`gofmt -l cmd internal web` — пусто; **гейты §3 — 16 из 16 зелёные**, ревью
документации — 0 блокеров (2 info), ревью кода — **11 info, 0 важных, 0 мелких**
(было 24 важных на входе в раунд 2); харнессы: 13/23/62/39/90 + новые 9
(`test-resume-position.js`) и 7 групп (`test-subs-vtt.js`).

**Чем доказано, что тесты ловят баги** (прогон «от обратного» на коде из `f78a119`):

* старый `player.js` при `startPositionSec: 0` отправил `/play` с `1200` —
  `test-resume-position.js` падает с «startPositionSec=1200, ожидалось 0»;
* старый `store.js` — «`clearAllResume` is not a function», а до правки
  `clearResume(id)` сносил и чужую позицию;
* старый `subs.js` — «строка без часов должна разбираться»;
* старый `cutText`: все 12 комбинаций (2- и 4-байтовые руны, `n=2..5`) дают
  невалидный UTF-8 (`"\xd1\x8f\xd1…"`);
* старый `NewID` — 8 hex-символов вместо 32;
* старое поведение `since`/`times`/URL: `"abc"` → тихий 0, `times=1000000` без
  ошибки, `javascript:alert(1)` принимался;
* старые скрипты — все пять проверок `tools/test-deploy-scripts.py` красные
  (включая «правила всё ещё строятся по дефолтной 192.168.1.0/24»).

**Что осталось (P3 и решения владельца, из §3):** мёртвые поля конфига,
`dns.enabled`, `allowLanOnly` для `/health`, `WriteTimeout` у `http.Server`,
персист `Seq`/`epoch` в `tvlink` (находки 34–36), TorrServer-специфика — только
на стенде.
