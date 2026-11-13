# План работ до «проект готов» (edition 1, для автономного агента)

**Статус:** план к исполнению. Выполняется автономным агенентом **без согласований**:
каждое решение уже принято и зафиксировано в документации, поэтому у агента нет
права спрашивать — только исполнять пункты и гонять самопроверки.

**Как читать:** пункты `P-01…P-38` идут по порядку, зависимости указаны в каждом.
Формат пункта машино-читаемый — его проверяет `tools/check-plan.py` (гейт 14 из
[`AGENTS.md`](../AGENTS.md) §3). Пункт закрыт, когда его самопроверка и все гейты
зелёные, а изменение закоммичено в ветку текущей сессии, заданную Arena.

**Что значит «всё сделано»** (из [`docs/11`](11-roadmap.md) §6, с поправкой
на запрет форвардинга):

1. Приложение на ТВ ставится одной командой, обновляется, живёт между перезагрузками.
2. 4K HEVC из торрента и с диска — играет, перематывается, с субтитрами и звуком.
3. Каталог / поиск / локальные файлы / онлайн — в одном интерфейсе, с постерами и «продолжить».
4. Трафик ТВ идёт через ПК **напрямую по адресу ПК**; при желании интернет ТВ — через
   прокси-клиент ПК (см. [`docs/13`](13-proxy-routing-for-orc.md) §6).
   **Параметры маршрутизации Windows не трогаются никогда.**
5. Управление одинаково с пульта ТВ и с веб-панели на ПК (зеркало, ключи, «отправить на ТВ»).
6. Юнит-тесты есть для каждого пакета; всё, что можно проверить без железа, зелёное.
7. Инструкции, бэкапы, чек-лист реального тестирования — готовы.

---

## Фаза 0. Оформление под агентную систему

### P-01 · `AGENTS.md` — регламент для агента
- **Цель:** один файл с правилами работы: окружение, запреты, гейты, порядок исполнения плана.
- **Файлы:** создать `AGENTS.md`.
- **Самопроверка:** `python3 tools/check-plan.py` (план ссылается на него) + `python3 tools/review/runner.py`.
- **Приёмка:** в файле есть: список инструментов/оборудования, которые нужно установить или подключить; таблица запретов с указанием проверяющего харнесса; точные команды всех гейтов; порядок «взял пункт → реализовал → самопроверка → коммит»; правило, что агент сам устанавливает доступные инструменты и выполняет все проверки без физического оборудования.
- **Запрещено:** правила, противоречащие `docs/06`/`docs/08`; требования согласований с заказчиком.
- **Зависит от:** —
- **Проверка:** headless
- **Статус:** сделано в этом коммите.

### P-02 · `llms.txt` — карта проекта для агента
- **Цель:** агент за один fetch получает карту документации, кода и харнессов.
- **Файлы:** создать `llms.txt`.
- **Самопроверка:** `python3 tools/check-plan.py` (проверяет, что все ссылки из `llms.txt` существуют).
- **Приёмка:** формат `llms.txt` (H1, цитата-описание, разделы со списками ссылок и пометками); каждая ссылка ведёт на существующий файл; разделы: документация, код службы, клиент и морда, харнессы, опционально.
- **Запрещено:** ссылки на несуществующие файлы; дублирование содержания документов.
- **Зависит от:** P-01
- **Проверка:** headless
- **Статус:** сделано в этом коммите.

### P-03 · `docs/14-plan-full.md` — этот план
- **Цель:** закрыть все 18 заглушек маршрутов, добавить тесты и сдачу; план машино-читаем.
- **Файлы:** создать `docs/14-plan-full.md`.
- **Самопроверка:** `python3 tools/check-plan.py`.
- **Приёмка:** каждый пункт имеет поля Цель / Файлы / Самопроверка / Приёмка / Запрещено / Зависит от / Проверка; номера уникальны и идут по порядку; покрыты все 18 заглушек из `internal/api/server.go`; ни один пункт не требует согласования; ни один пункт не нарушает запреты `AGENTS.md` §2.
- **Запрещено:** пункты без измеримой приёмки («улучшить», «подправить»); пункты, зависящие от будущих пунктов с бóльшим номером (кроме явно помеченных).
- **Зависит от:** P-01
- **Проверка:** headless
- **Статус:** сделано: `python3 tools/check-plan.py` rc=0 (38 пунктов, покрытие заглушек полное), `--selftest` ловит 3 проблемы в испорченном плане.

### P-04 · `tools/check-plan.py` — харнесс проверки плана
- **Цель:** план нельзя незаметно испортить: харнесс ловит дырки в покрытии, битые ссылки, запрещённые действия.
- **Файлы:** создать `tools/check-plan.py`.
- **Самопроверка:** `python3 tools/check-plan.py` (должен быть зелёным на готовом плане и красным на нарочно испорченной копии — проверяется флагом `--expect-fail`).
- **Приёмка:** парсит пункты `### P-NN`; проверяет полноту полей, уникальность номеров, существование файлов из поля «Файлы» (кроме помеченных «создать»), существование ссылок из `llms.txt`, покрытие всех заглушек `notImplemented(...)` из `internal/api/server.go`, отсутствие в плане запрещённых строк (`Set-NetIPInterface`, `IPEnableRouter`, `netsh ... forwarding`, «захват экрана», «спросить заказчика», «согласовать»), наличие у каждого пункта непустой самопроверки; `--expect-fail` на копии с нарошной ошибкой даёт ненулевой код.
- **Запрещено:** харнесс, который всегда зелёный (проверять чувствительность через `--expect-fail`).
- **Зависит от:** P-01
- **Проверка:** headless
- **Статус:** сделано: харнесс ловит битые ссылки, дубликаты номеров, запрещённые строки; `--selftest` (псевдоним `--expect-fail`) rc=0 и печатает пойманные проблемы; неизвестный ключ даёт rc=2, а не молчаливое «зелено».

---

## Фаза 1. Тестовая инфраструктура

### P-05 · Юнит-тесты для существующих пакетов (Go, без новых зависимостей)
- **Цель:** `go test ./...` в рабочей среде агента реально проверяет каждый пакет; каждая тема имеет тест.
- **Файлы:** создать `internal/config/config_test.go`, `internal/tvlink/tvlink_test.go`, `internal/tvctl/tvctl_test.go`, `internal/wsx/wsx_test.go`, `internal/hls/hls_test.go`, `internal/fsmedia/fsmedia_test.go`, `internal/torrent/torrent_test.go`, `internal/playback/playback_test.go`, `internal/store/store_test.go`, `internal/api/api_test.go`, `internal/execx/execx_test.go`, `internal/log/log_test.go`, `internal/jobs/jobs_test.go`, `internal/version/version_test.go`.
- **Самопроверка:** `go test ./... && python3 tools/check-gotests.py && python3 tools/code-review/runner.py --jobs 8`.
- **Приёмка:** `go test ./...` и `tools/check-gotests.py` зелёные; каждый пакет из `docs/06` §2 имеет `_test.go`; все тестовые файлы парсятся tree-sitter; имена тестовых функций уникальны; в тестах нет обращений к сети кроме `127.0.0.1`; нет внешних зависимостей; `wsx` тестируется против настоящего WebSocket-сервера, поднятого внутри теста на stdlib (рукопожатие + кадры), а не против мока-заглушки.
- **Запрещено:** testify и любые внешние модули; тесты, требующие физического ТВ/стенда или файлов вне `t.TempDir()`; тесты без утверждений.
- **Зависит от:** P-04
- **Проверка:** headless + runtime
- **Статус:** сделано: `go test ./...` 14/14 ok, `go test -race ./...` 14/14 ok (0 DATA RACE), `tools/check-gotests.py` — 196 тестовых функций в 14 пакетах, rc=0.
- **Пояснение:** tree-sitter и статические харнессы дополняют `go test ./...`, но не заменяют его. Если Go отсутствует, агент устанавливает или собирает тулчейн; заказчику передаётся только проверка, невозможность которой подтверждена документированными неудачами всех практически доступных способов.

### P-06 · `tools/check-gotests.py` — дополнительный статический гейт Go-тестов
- **Цель:** дополнительно к `go test ./...` находить непокрытые пакеты, битые тестовые файлы, дубликаты тестов и запрещённые сетевые вызовы.
- **Файлы:** создать `tools/check-gotests.py`.
- **Самопроверка:** `python3 tools/check-gotests.py` + `python3 tools/check-gotests.py --expect-fail` на испорченной копии (ненулевой код).
- **Приёмка:** сверяет список пакетов с `docs/06` §2 и `c01_structure.py`; парсит каждый `*_test.go` tree-sitter; проверяет наличие `func Test...`; ищет в тестах запрещённое (`http://` кроме `127.0.0.1`, `golang.org/x/`, `testify`); печатает сводку «пакет → число тестов»; падает, если пакет с кодом остался без тестов. Этот гейт не считается заменой компиляции и исполнения тестов Go.
- **Зависит от:** P-04
- **Проверка:** headless
- **Статус:** сделано: `python3 tools/check-gotests.py` rc=0 — 196 тестовых функций в 14 пакетах, пакетов без тестов нет; `--selftest` ловит 4 поломки на копии; `--expect-fail` принимается как псевдоним `--selftest`, неизвестный ключ даёт rc=2 (раньше молча игнорировался — гейт с опечаткой был всегда зелёным).

### P-07 · Мок телевизора `tools/mock-tv/` (Python, stdlib)
- **Цель:** дать заказчику и агенту живой тренажёр ТВ без железа: проверять протокол WS-remote, запуск приложений, раздачу HLS/Range.
- **Файлы:** создать `tools/mock-tv/mock_tv.py`.
- **Самопроверка:** `python3 tools/mock-tv/mock_tv.py --selftest`.
- **Статус:** сделано (Orca-8c9, ветка `arena/8c9bec63-tv`). Реализация на stdlib:
  REST `/api/v2/` и `/api/v2/applications/<id>`, HLS + Range (`206`, `Content-Range`),
  WS `/api/v2/channels/samsung.remote.control` (`ms.remote.control` Click/Press/Release,
  `ms.channel.emit` `ed.apps.launch`), токен паринга в `data.token`; wss поднимается
  только при наличии `tools/mock-tv/localhost.pem`, иначе порт пропускается с пометкой.
  Самопроверка — 17 проверок (suffix-range «bytes=-N», 416 с Content-Range на пустой и мусорный Range, ping/pong без ложного «bad json»), журнал пишется в `tools/mock-tv/last-run.json` (локальный артефакт прогона: device_id, порты и тайминги — поэтому файл в git не хранится).
- **Приёмка:** поднимает на `127.0.0.1`: WS-сервер (порты 8001 ws; 8002 — wss, если найден сертификат `tools/mock-tv/localhost.pem`, иначе пропуск с пометкой), REST `GET /api/v2/` (device-info), `POST /api/v2/applications/<appId>`, приёмник HLS/Range с журналом запросов; реализует метод `ms.remote.control` (Click/Press/Release), `ms.channel.emit` (`ed.apps.launch`), присылает токен паринга в ответе (`data.token`); селф-тест соединяется собственным клиентом, шлёт ключ и запуск приложения и сверяет журнал; всё пишет в `tools/mock-tv/last-run.json` (в git не коммитится — артефакт прогона).
- **Запрещено:** слушать не `127.0.0.1`; внешние зависимости; реальные обращения в интернет.
- **Зависит от:** P-04
- **Проверка:** headless

### P-08 · Мок CDP `tools/mock-cdp/` (Python, stdlib)
- **Цель:** тренажёр для фонового браузера: проверить сниффинг потоков без Chrome.
- **Файлы:** создать `tools/mock-cdp/cdp_mock.py`.
- **Самопроверка:** `python3 tools/mock-cdp/cdp_mock.py --selftest`.
- **Приёмка:** WebSocket на `127.0.0.1:9222`; отвечает на `Target.createTarget`, `Target.attachToTarget`, `Page.navigate`, `Runtime.evaluate`, `Network.enable`; по навигации на URL из списка `tools/mock-cdp/pages.json` присылает синтетические `Network.responseReceived` с адресами `.m3u8`/`.mpd` и мастер-плейлистом с несколькими качествами; селф-тест соединяется, навигирует и проверяет, что получил события с ожидаемыми URL.
- **Запрещено:** запускать настоящий Chrome; выходить за `127.0.0.1`.
- **Зависит от:** P-04
- **Проверка:** headless
- **Статус:** сделано: `tools/mock-cdp/cdp_mock.py` и `pages.json` строго на `127.0.0.1` (`--selftest` 7 проверок: `/json/version`, `Target.*`, `hls-direct`, `hls-master` 480p/1080p/2160p, `dash`, `Extensions.loadUnpacked` MV3/MV2, DRM).

---

## Фаза 2. Спринт 9 — фоновый браузер (заглушки `Sprint 9`)

### P-09 · `internal/browser`: конфиг и валидация
- **Цель:** поля браузера из `docs/06` §3 читаются и проверяются до запуска.
- **Файлы:** создать `internal/browser/config.go`; править `internal/config/config.go`, `docs/06` §3.
- **Самопроверка:** `python3 tools/code-review/runner.py --jobs 8 && python3 tools/review/runner.py`.
- **Приёмка:** структура `Browser` читается из конфига и валидируется: `binary` (пусто = автопоиск `chrome.exe`/`msedge.exe` по стандартным путям), `launchMode` ∈ `user-session|headless`, `profileDir`, `remoteDebugPort` ∈ 1024..65535 и биндится только на `127.0.0.1`, `extensionsDir`, `offscreen`, `windowX/Y/W/H`, `muteAudio`, `hardwareAcceleration`, `sniffPatterns` (непустой список), `recipesPath`, `maxTabs` ∈ 1..8, `idleStopSec` ∈ 30..86400; ошибки валидации — `ErrBadInput`; `Default()` и пример конфига совпадают с json-тегами.
- **Запрещено:** значения по умолчанию, не читаемые кодом; порт отладки на внешнем интерфейсе.
- **Зависит от:** P-04
- **Проверка:** headless
- **Статус:** сделано: `internal/browser/config.go`, `SniffTimeoutSec` (20 с) и полная проверка `Config.Browser` в `internal/config/config.go` (`TestValidateBrowserSection`), синхронизированная с `config/orc.config.example.json` и `docs/06`.

### P-10 · `internal/browser`: запуск и удержание процесса
- **Цель:** Chrome живёт в фоне, окно не видно на экранах, не мешает ПК.
- **Файлы:** создать `internal/browser/launch.go`; править `cmd/orc/main.go`, `docs/06` §2.
- **Самопроверка:** `python3 tools/code-review/runner.py --jobs 8 && python3 tools/check-gotests.py`.
- **Приёмка:** `user-session` — запуск в активной сессии пользователя (`WTSGetActiveConsoleSessionId` → `WTSQueryUserToken` → `CreateProcessAsUser`, `lpDesktop = winsta0\default`) с окном за пределами экранов (`--window-position=-3000,0`) и `Browser.setWindowBounds` для удержания; `headless` — `--headless=new`; аргументы: `--user-data-dir=<profileDir>`, `--remote-debugging-port=<port>` (только `127.0.0.1`), `--load-extension=<extensionsDir>` + `--disable-extensions-except=<extensionsDir>`, `--mute-audio` при `muteAudio`, `--no-first-run`, `--no-default-browser-check`, `--disable-features=...` только необходимое; watchdog перезапускает процесс при падении с backoff 1→20 с; простой `idleStopSec` гасит браузер; `--load-extension` для branded-сборок с 137 не поддерживается — в лог и морду уходит понятное предупреждение с текстом из `docs/12` §7.
- **Зависит от:** P-09
- **Проверка:** headless + runtime
- **Статус:** сделано: `internal/browser/launch.go` и `tabs.go` (`--remote-debugging-address=127.0.0.1`, увод окна за пределы экранов + `Browser.setWindowBounds`, `--headless=new`, `--mute-audio`, watchdog backoff 1→20 с, автоостановка по `idleStopSec`, интеграция в `cmd/orc/main.go` и `KillSwitch`).

### P-11 · `internal/browser`: клиент CDP поверх `internal/wsx`
- **Цель:** управлять браузером по DevTools Protocol без внешних зависимостей.
- **Файлы:** создать `internal/browser/cdp.go`.
- **Самопроверка:** `python3 tools/check-gotests.py && python3 tools/code-review/runner.py --jobs 8`.
- **Приёмка:** получение `webSocketDebuggerUrl` с `http://127.0.0.1:<port>/json/version`; подключение через `wsx.Dial`; отправка команд с `id`, разбор ответов по `id`; подписка на события (`Network.responseReceived`, `Network.webSocketFrameReceived`, `Page.frameNavigated`); таймаут команды 10 с; `Target.createTarget` + `Target.attachToTarget` с `flatten:true`; сессионный `sessionId` в кадрах; обработка `Target.detached`; тест против мока из P-08.
- **Зависит от:** P-09, P-08
- **Проверка:** headless
- **Статус:** сделано: `internal/browser/cdp.go` поверх `internal/wsx` строго на `127.0.0.1`, таймаут команды 10 с, мультиплексирование по `id` и `sessionId`, асинхронные подписки на события и обработка `Target.detachedFromTarget`.

### P-12 · `internal/browser`: сниффинг адреса потока
- **Цель:** из открытой страницы плеера вытащить реальный адрес HLS/DASH.
- **Файлы:** создать `internal/browser/sniff.go`.
- **Самопроверка:** `python3 tools/check-gotests.py && python3 tools/code-review/runner.py --jobs 8`.
- **Приёмка:** маски из `sniffPatterns` компилируются один раз, применяются к URL из `Network.responseReceived` и к телу мастер-плейлиста (если тело доступно); выбирается лучшее качество (максимальная полоса/разрешение из `#EXT-X-STREAM-INF`, иначе последний вариант); результат — структура с `url`, `kind` (`hls|dash|file`), `quality`, `referer`, `cookies` (из `Network.getCookies`); события мока P-08 дают ожидаемый выбор; DRM-содержимое распознаётся и даёт понятный отказ в морду.
- **Зависит от:** P-11
- **Проверка:** headless + runtime
- **Статус:** сделано: `internal/browser/sniff.go` (`Sniffer`, `ParseMasterM3U8` с выбором лучшего `BANDWIDTH`/разрешения, сбор `Referer`/`User-Agent`/`Cookie` без логирования секретов, распознавание DRM `ErrDRMProtected`).

### P-13 · `internal/browser`: расширения и вкладки
- **Цель:** пользовательские расширения (блокировщики рекламы) работают без правок кода.
- **Файлы:** создать `internal/browser/extensions.go`, `internal/browser/tabs.go`.
- **Самопроверка:** `python3 tools/check-gotests.py && python3 tools/review/runner.py`.
- **Приёмка:** каталог `config/extensions/` читается, каждая распакованная MV3-расширение подключается; `reload-extensions` перезапускает браузер с сохранением профиля; число живых вкладок ≤ `maxTabs`, лишние закрываются (`Target.closeTarget`); в логе — какие расширения подключились, какие отвергнуты (и почему: MV2, битый манифест).
- **Зависит от:** P-10, P-11
- **Проверка:** headless + runtime
- **Статус:** сделано: `internal/browser/extensions.go` и `tabs.go` (сканирование MV3 и отклонение MV2 с причиной, подключение через CDP `Extensions.loadUnpacked`, пул вкладок с защитой `maxTabs`).

### P-14 · API `/api/v1/browser/*` (6 маршрутов)
- **Цель:** морда открывает страницу плеера и получает поток.
- **Файлы:** создать `internal/api/h_browser.go`; править `internal/api/server.go`, `internal/api/deps` (`internal/api/server.go`), `docs/08` §13.
- **Самопроверка:** `python3 tools/code-review/runner.py --jobs 8 && python3 tools/review/runner.py && python3 tools/check-plan.py`.
- **Приёмка:** `POST /api/v1/browser/open` `{url}` → `{id,state}`; `GET /api/v1/browser/{id}` → состояние + найденный поток; `DELETE` — закрыть; `POST /api/v1/browser/{id}/input` — клик/ввод/скролл; `POST /api/v1/browser/{id}/window` — размер/позиция окна (в пределах экранов не выводим); `POST /api/v1/browser/{id}/reload-extensions`; пустой/некорректный `url` → `400 BAD_REQUEST` (`tvctl.ErrBadInput`-стиль, см. `docs/08` §12); нет браузера в системе → `503 UPSTREAM_DOWN` с текстом из `docs/12` §7; все 6 маршрутов описаны в `docs/08` §13; заглушек `Sprint 9` в `server.go` не осталось.
- **Зависит от:** P-12, P-13
- **Проверка:** headless + runtime
- **Статус:** сделано: `internal/api/h_browser.go` + `browser_test.go`, все 6 маршрутов `/api/v1/browser/*` заменены с заглушек на рабочие обработчики (`400`, `404`, `409 CONFLICT`/`DRM_PROTECTED`, `424`, `503 UPSTREAM_DOWN`), в `server.go` остались только 2 заглушки Sprint 4 (`/catalog/{kind}`, `/search`).

### P-15 · Сквозной путь «онлайн → ТВ»
- **Цель:** страница плеера, отрендеренная на ПК, превращается в поток на ТВ.
- **Файлы:** править `internal/playback`, `internal/api/h_media.go`, `client/js/views/`, `web/tv.js`, `docs/08` §5.
- **Самопроверка:** `python3 tools/check-gotests.py && node client/tools/test-tvlink.js && python3 client/tools/check-orc-api.py`.
- **Приёмка:** `source:{type:"online",url}` → открыть вкладку → дождаться сниффинга → отдать поток в `playback` как сессию (по аналогии с `file`/`torrent`) → HLS на ТВ; с пульта и из панели запуск одинаков («отправить на ТВ»); таймаут сниффинга настраиваемый (по умолчанию 20 с), по истечении — понятная ошибка в морду; документирован в `docs/08` §5 (`type:"online"`) и `docs/12` §5.
- **Зависит от:** P-14
- **Проверка:** headless + runtime
- **Статус:** сделано: `playback.Resolver.PlanOnline`, `case "online"` в `POST /api/v1/play` с ожиданием до `browser.sniffTimeoutSec` (20 с) и передачей `Referer`/`Cookie`/`User-Agent` в `ffmpeg` HLS, экран `client/js/views/online.js` (ES5) и блок «Онлайн-источник» в `web/tv.js`.

### P-16 · Расширения: инструкция и проверка совместимости
- **Цель:** заказчик сам ставит блокировщик рекламы и понимает ограничения.
- **Файлы:** править `docs/12` §7, `docs/07` §9.
- **Самопроверка:** `python3 tools/review/runner.py`.
- **Приёмка:** описаны: куда класть распакованные MV3-расширения, что MV2 не поддерживается (источники из `docs/12` §12), поведение в `headless`, ограничение `--load-extension` в branded-сборках Chrome с 137, проверка «расширение подключилось» по логу и по `chrome://extensions` через CDP.
- **Зависит от:** P-13
- **Проверка:** headless
- **Статус:** сделано: добавлена подробная инструкция в `docs/12` §7.1 (папка `config/extensions/`, запрет MV2 со ссылкой на таймлайн Chrome 138/139, удаление `--load-extension` с Chrome 137 и подключение через `Extensions.loadUnpacked`, `headless`, проверка по логу и `chrome://extensions`) и уточнение в `docs/07` §9.

---

## Фаза 3. Спринт 10 — единая точка входа (заглушки `Sprint 4` частично)

### P-17 · `GET /api/v1/home` — «что посмотреть»
- **Цель:** один список: продолжить, торренты, файлы, онлайн.
- **Файлы:** править `internal/api/server.go`, `internal/api/h_library.go`, `internal/api/dto.go`, `docs/08`.
- **Самопроверка:** `python3 tools/code-review/runner.py --jobs 8 && python3 tools/review/runner.py`.
- **Приёмка:** маршрут перестаёт быть заглушкой; ответ содержит секции `continue`, `torrents`, `files`, `online` с единой формой элемента (id, заголовок, постер, прогресс, источник); лимит на секцию настраиваемый (по умолчанию 20); пустые секции не ломают морду; маршрут описан в `docs/08`.
- **Зависит от:** P-04
- **Проверка:** headless + runtime
- **Статус:** сделано: `GET /api/v1/home?limit=20` в `internal/api/h_home.go` и `dto.go` возвращает все четыре секции (`continue`, `torrents`, `files`, `online`) с единой формой `HomeItem` (`id`, `title`, `poster`, `progress`, `source`) и настраиваемым лимитом (`1..100`, по умолчанию `20`); покрыто `internal/api/home_test.go`.

### P-18 · Мастер раздачи в панели на ПК
- **Цель:** magnet → выбор файла → смотреть, не открывая торрент-клиент.
- **Файлы:** править `web/app.js`, `web/index.html`, `web/style.css`, `docs/07`.
- **Самопроверка:** `node client/tools/lint-es5.js && node client/tools/test-tv-panel.js && python3 client/tools/check-orc-api.py`.
- **Приёмка:** ввод magnet/ссылки, список файлов раздачи с размерами, выбор файла (`fileId:0` = самый большой), кнопка «смотреть здесь» и «отправить на ТВ»; прогресс предзагрузки; отмена; ES5 чист; все вызовы `ORC.*` существуют.
- **Зависит от:** P-17
- **Проверка:** headless + runtime
- **Статус:** сделано: мастер раздачи `#torrent-wizard` в `web/index.html`, `web/style.css` и `web/app.js` (ввод `magnet:`/хеша, список файлов с размерами, выбор файла с `fileId:0` по умолчанию, предзагрузка 60 с, локальный плеер «Смотреть здесь», «Отправить на ТВ» и «Отмена» с остановкой сессии); покрыто в `client/tools/test-web-app.js`.

### P-19 · Единый экран на ТВ
- **Цель:** то же самое с пульта.
- **Файлы:** править `client/js/views/home.js`, `client/js/app.js`, `client/loader.js`, `docs/07`.
- **Самопроверка:** `node client/tools/lint-es5.js && node client/tools/test-tvlink.js && python3 client/tools/check-orc-api.py`.
- **Приёмка:** экран «Что посмотреть» с теми же секциями, навигация с пульта (фокус, Back, Enter), запуск любого источника; новых модулей в `MODULES` загрузчика согласованы с диском; зеркало не ломается.
- **Зависит от:** P-17, P-18
- **Проверка:** headless + runtime
- **Статус:** сделано: обновлён `client/js/views/home.js` («Главная — Что посмотреть», поддержка единого `source` для `file`/`torrent`/`online`/`media`, фильтрация пустых каруселей, быстрые цветные клавиши к загрузкам/файлам/онлайну и подгрузка постеров через `ORC.api.art`).

---

## Фаза 4. Спринт 6 — сетевой контур **без** форвардинга (заглушки `Sprint 6`)

### P-20 · `POST /api/v1/net/forwarding` — вывести из эксплуатации
- **Цель:** маршрут больше не обещает включение проброса — это запрещено.
- **Файлы:** создать `internal/api/h_net.go`; править `internal/api/server.go`, `docs/08`, `docs/09` §7.
- **Самопроверка:** `python3 tools/check-no-network-mutation.py && python3 tools/review/runner.py`.
- **Приёмка:** маршрут отвечает `501 NOT_IMPLEMENTED` с кодом `FORWARDING_DISABLED_BY_POLICY` и текстом, что параметры маршрутизации Windows не изменяются (и почему); в `docs/08` это зафиксировано; `tools/check-no-network-mutation.py` зелёный.
- **Запрещено:** любые команды `Set-NetIPInterface`/`Set-ItemProperty`/`netsh` в коде, скриптах и доках.
- **Зависит от:** P-04
- **Проверка:** headless
- **Статус:** сделано: `POST /api/v1/net/forwarding` в `internal/api/h_net.go` читает тело через `http.MaxBytesReader` и отвечает `501 FORWARDING_DISABLED_BY_POLICY` со ссылкой на `docs/13`.

### P-21 · `internal/net`: статус, whoami, check, connections
- **Цель:** диагностика сети без права менять систему.
- **Файлы:** создать `internal/net/`, `internal/api/h_net.go`; править `internal/api/server.go`, `docs/08`, `docs/06` §2.
- **Самопроверка:** `python3 tools/check-gotests.py && python3 tools/code-review/runner.py --jobs 8`.
- **Приёмка:** `GET /api/v1/net/status` — интерфейсы, IP, маска, шлюз, канал (Мбит/с), выбранный LAN-интерфейс, `delivery.mode`; `GET /api/v1/net/whoami` — внешний адрес «напрямую» и «через прокси ПК» (настраиваемый URL проверки); `POST /api/v1/net/check` — проверка узла (TCP connect + таймаут); `GET /api/v1/net/connections` — активные соединения из состояния orc (HLS-сессии, браузер, торренты); всё только чтение, никаких изменений системы; каждый маршрут описан в `docs/08`; пакет внесён в `docs/06` §2 и `c01_structure.py`.
- **Зависит от:** P-20
- **Проверка:** headless + runtime
- **Статус:** сделано: пакет `internal/net` (`status.go`, `check.go`, инъектируемый `Prober` для юнит-тестов без сокетов) и обработчики `GET /api/v1/net/status`, `GET /api/v1/net/whoami`, `POST /api/v1/net/check`, `GET /api/v1/net/connections`.

### P-22 · Правила сети и пресеты (без маршрутизации)
- **Цель:** заказчик настраивает, что куда идёт, не трогая Windows.
- **Файлы:** создать `internal/net/rules.go`; править `internal/api/server.go`, `config/rules.json` (пример), `docs/09`, `docs/08`.
- **Самопроверка:** `python3 tools/check-gotests.py && python3 tools/review/runner.py`.
- **Приёмка:** `GET/PUT /api/v1/net/rules` читают и пишут `config/rules.json` (атомарная запись, валидация схемы, откат при битом файле); `GET /api/v1/net/rules/presets` — пресеты, ни один из которых не содержит действий над маршрутизацией Windows; правила описывают: куда идёт трафик ТВ (напрямую/через прокси ПК), какие домены блокировать, какой upstream DNS; изменение правил не требует прав администратора.
- **Зависит от:** P-21
- **Проверка:** headless + runtime
- **Статус:** сделано: `internal/net/rules.go`, `config/rules.json`, защита инварианта `lan-direct` (`400 VALIDATION_ERROR`), атомарная запись `.tmp` + `.bak` с автооткатом, пресеты и экспорт для Throne/sing-box и mihomo.

### P-23 · Kill-switch = остановка сервисов (не маршрутизация)
- **Цель:** fail-closed без вмешательства в систему.
- **Файлы:** править `internal/net/`, `internal/api/h_service.go`, `internal/config/config.go`, `docs/06`, `docs/09` §7.
- **Самопроверка:** `python3 tools/check-gotests.py && python3 tools/check-no-network-mutation.py`.
- **Приёмка:** `core.killSwitch.action` ∈ `stop-services|block-all`; реализация `stop-services`: при падении ядра/сервиса orc останавливает свои службы (DNS, HLS) и пишет событие + красный статус в морду; `block-all` запрещает новые соединения илив on; параметры маршрутизации Windows не трогаются; в `docs/06` §3 и примере конфига значение по умолчанию `stop-services`.
- **Зависит от:** P-22
- **Проверка:** headless + runtime
- **Статус:** сделано: `internal/net/killswitch.go` (`stop-services` | `block-all`, запрет `disable-forwarding` в `Config.Validate`), остановка внутренних служб без мутации ОС и отражение в `/api/v1/health` и `/api/v1/net/status`.

### P-24 · DNS-сервис orc
- **Цель:** ТВ резолвит `orc.local` и локальные имена, реклама режется, утечек нет.
- **Файлы:** создать `internal/dns/`, `internal/api/h_net.go` (доп.), `docs/08`, `docs/06` §2.
- **Самопроверка:** `python3 tools/check-gotests.py && python3 tools/code-review/runner.py --jobs 8`.
- **Приёмка:** слушает `dns.listen` (по умолчанию `0.0.0.0:53`), отвечает только клиентам из `dns.allowCidr`; локальные имена (`orc.local`, имена хостов ПК) отвечаются самим; внешние имена — через `dns.upstreams` с кэшем `dns.cacheSec`; `dns.blocklist` режет по суффиксам; UDP и TCP; пакет внесён в `docs/06` §2 и `c01_structure.py`; тесты: кэш, блок-лист, allowCidr, отказ от чужого клиента.
- **Зависит от:** P-21
- **Проверка:** headless + runtime
- **Статус:** сделано: пакет `internal/dns` (RFC 1035 UDP+TCP, ACL `dns.allowCidr`, локальный `orc.local`, суффиксный блок-лист с журналом в SQLite, TTL-кэш, нефатальная ошибка привязки `:53`).

### P-25 · Режим доставки `delivery.mode` и связка с прокси-клиентом
- **Цель:** оба способа доставки работают, выбор — в конфиге.
- **Файлы:** править `internal/config/config.go`, `internal/net/`, `docs/13`, `docs/06` §3, `config/orc.config.example.json`, `tools/gen-proxy-rules.py`.
- **Самопроверка:** `python3 tools/check-plan.py && python3 tools/check-no-network-mutation.py && python3 tools/review/runner.py`.
- **Приёмка:** поле `delivery.mode` ∈ `direct|pc-proxy` (по умолчанию `direct`); режим виден в `net/status` и в морде; в `docs/13` §6 описаны шаги для `pc-proxy` (прокси ПК + настройка ТВ) и для `direct`; `tools/gen-proxy-rules.py` печатает правила под выбранный режим; ни один режим не требует изменений параметров маршрутизации Windows.
- **Зависит от:** P-21, P-22
- **Проверка:** headless + runtime
- **Статус:** сделано: `Config.Delivery` (`direct` | `pc-proxy`, `proxyAddr`), поддержка в `PUT /api/v1/config`, `net/status`, подсказка в морде (`web/app.js`) и учёт режима в `tools/gen-proxy-rules.py`.

---

## Фаза 5. Спринты 2 и 4 — субтитры, каталог, поиск

### P-26 · `GET /api/v1/subs/{session}/{lang}` — субтитры
- **Цель:** внешние и встроенные субтитры доезжают до ТВ.
- **Файлы:** создать `internal/subtitles/`, `internal/api/h_subs.go`; править `internal/api/server.go`, `internal/playback`, `internal/fsmedia`, `client/js/subs.js`, `docs/08`.
- **Самопроверка:** `python3 tools/check-gotests.py && python3 tools/code-review/runner.py --jobs 8`.
- **Приёмка:** маршрут перестаёт быть заглушкой; отдаёт WebVTT (`text/vtt`) с правильными `Content-Type` и `Range`; умеет SRT и ASS/SSA → WebVTT (конвертация времени и тегов); язык из `{lang}`; отсутствие языка → `404` с кодом; документирован в `docs/08`.
- **Зависит от:** P-04
- **Проверка:** headless + runtime
- **Статус:** сделано: пакет `internal/subtitles` (UTF-8/UTF-16/CP1251/CP1252, SRT/ASS/SSA→WebVTT, кэш `data/subtitles/<sha256>.vtt`, sidecar + `ffmpeg`), `GET /api/v1/subs/{session}/{lang}` (`.vtt`, `.json`, `Range` 206, `?from=&to=`), оконная подгрузка в `client/js/subs.js`.

### P-27 · Каталог: провайдер и маппинг
- **Цель:** карточки с постерами, связанные с локальными файлами и торрентами.
- **Файлы:** создать `internal/catalog/`, `internal/api/h_catalog.go`; править `internal/api/server.go`, `docs/08`, `docs/06` §2.
- **Самопроверка:** `python3 tools/check-gotests.py && python3 tools/code-review/runner.py --jobs 8`.
- **Приёмка:** провайдер за настройкой (`catalog.provider`, ключ в конфиге, базовый URL); маппинг «имя файла → карточка» (год, разрешение, сезон/серия); постеры кэшируются в `catalog.cacheDir` и отдаются через `/api/v1/art/{name}`; отказ провайдера не ломает экран (морда показывает файлы без карточек); пакет внесён в `docs/06` §2 и `c01_structure.py`; тесты: разбор имени, кэш постеров, деградация без провайдера.
- **Зависит от:** P-17
- **Проверка:** headless + runtime
- **Статус:** сделано: создан пакет `internal/catalog` (`parse.go`, `posters.go`, `tmdb.go`, `catalog.go`, `catalog_test.go`), добавлены `catalog.provider` и `catalog.baseUrl` в конфиг, кэш постеров в `catalog.cacheDir` для `/api/v1/art/{name}` и мягкая деградация при отказе провайдера.

### P-28 · `GET /api/v1/catalog/{kind}` и `GET /api/v1/search`
- **Цель:** категории и поиск работают.
- **Файлы:** править `internal/api/server.go`, `internal/catalog/catalog.go` (новый в P-27), `internal/api/h_catalog.go` (новый в P-27), `docs/08`.
- **Самопроверка:** `python3 tools/check-gotests.py && python3 tools/review/runner.py`.
- **Приёмка:** оба маршрута перестают быть заглушками; `{kind}` из белого списка; поиск по названию с пагинацией; результаты совмещены с локальной библиотекой; оба маршрута описаны в `docs/08`.
- **Зависит от:** P-27
- **Проверка:** headless + runtime
- **Статус:** сделано: реализованы `GET /api/v1/catalog/{kind}` (разделы `movie`/`tv` из белого списка + детали карточки `{id}` с источниками, сезонами и прогрессом) и `GET /api/v1/search` (совмещение локальной БД, провайдера каталога, TorrServer и Torznab с пагинацией); покрыто `internal/api/catalog_test.go`.

### P-29 · Экраны каталога и поиска на ТВ
- **Цель:** тем же интерфейсом управляют с пульта.
- **Файлы:** править `client/js/views/catalog.js`, `client/js/views/search.js`, `client/js/views/card.js`, `client/js/app.js`, `docs/07`.
- **Самопроверка:** `node client/tools/lint-es5.js && node client/tools/test-tvlink.js && python3 client/tools/check-orc-api.py`.
- **Приёмка:** категории, поиск (виртуальная клавиатура), карточка с «смотреть»/«продолжить»; навигация с пульта; ES5 чист; новые вызовы `ORC.*` существуют.
- **Зависит от:** P-28, P-19
- **Проверка:** headless + runtime
- **Статус:** сделано: обновлены `client/js/views/catalog.js`, `search.js`, `card.js` и `api.js` (фильтр жанров и разделов, пагинация `CH+/CH−`, автозапрос при смене вкладки поиска, кнопки «Продолжить с MM:SS» и «Смотреть» в карточке, сезоны/серии и подгрузка постеров через `ORC.api.art`).

---

## Фаза 6. Спринт 11 — устойчивость и сдача

### P-30 · Watchdog и деградация в `/health`
- **Цель:** сбой виден и лечится сам.
- **Файлы:** править `internal/api/h_service.go`, `internal/browser/launch.go` (новый в P-10), `internal/jobs`, `docs/08`.
- **Самопроверка:** `python3 tools/check-gotests.py && python3 tools/code-review/runner.py --jobs 8`.
- **Приёмка:** `/health` показывает состояние каждой службы (браузер, ffmpeg, torrserver, DNS, ядро) с деградацией (`degraded` + причина); watchdog перезапускает упавшие с backoff; рост памяти за 30 мин не считается (нет данных — помечаем как runtime); поведение описано в `docs/08`.
- **Зависит от:** P-14, P-23
- **Проверка:** headless + runtime
- **Статус:** сделано: реализован `internal/jobs/watchdog.go` (перезапуск служб с экспоненциальным backoff + `watchdog_test.go`), расширен `internal/browser` (`Health`, `WatchdogCheck`, `WatchdogRestart`, `BackoffWithCap`) и `GET /api/v1/health` (`services` для `browser`, `ffmpeg`, `torrserver`, `dns`, `core` с причиной деградации и счётчиком перезапусков + `memory.soak30m = "runtime"`).

### P-31 · `DEPLOY.md` и инструкция восстановления
- **Цель:** заказчик поднимает систему после выключения питания сам.
- **Файлы:** править `DEPLOY.md`, `docs/10-operations-manual.md`.
- **Самопроверка:** `python3 tools/review/runner.py`.
- **Приёмка:** пошаговая установка (службы, конфиг, клиент на ТВ), таблица «симптом → лечение», резервное копирование и восстановление (`tools/backup.ps1`), явное напоминание, что параметры маршрутизации Windows не трогаются.
- **Зависит от:** P-25, P-30
- **Проверка:** headless
- **Статус:** сделано: актуализированы `DEPLOY.md` (§0, §15, §15.1) и `docs/10-operations-manual.md` (§8, §9) — порядок автоподъёма после выключения питания, бэкап и восстановление через `tools/backup.ps1`, расширенная таблица «симптом → лечение» и явный запрет изменения параметров маршрутизации Windows.

### P-32 · Матрица приёмки `docs/03` §6 — все пункты закрыты
- **Цель:** ни одного висящего T-задания.
- **Файлы:** править `docs/03-implementation-plan.md`.
- **Самопроверка:** `python3 tools/review/runner.py`.
- **Приёмка:** каждая строка матрицы имеет вердикт «зелёный» или «осознанно принято как ограничение» с причиной; T-21…T-28 закрыты результатами Спринта 8–11; ни одной строки без вердикта.
- **Зависит от:** P-19, P-25, P-29, P-30
- **Проверка:** headless
- **Статус:** сделано: все строки матрицы `docs/03-implementation-plan.md` §6 и §6.1 (`T-21…T-28`) закрыты явными вердиктами («зелёный» с указанием модулей/тестов либо «осознанно принято как ограничение» с причиной и разделением со стендовыми проверками).

### P-33 · Финальный прогон и сдача
- **Цель:** всё проверяемое в рабочей среде агента зелёное, отчёты на месте, изменения сохранены в ветке текущей сессии.
- **Файлы:** править `docs/specs/*.md` (отчёты харнессов), `docs/11-roadmap.md`.
- **Самопроверка:** все гейты из `AGENTS.md` §3 подряд + `python3 tools/check-plan.py`, включая фактический `go test ./...`.
- **Приёмка:** `tools/review/runner.py` без важных замечаний/блокеров; `tools/code-review/runner.py` без важных замечаний/блокеров; ES5-гейт и все клиентские харнессы чисты; `go test ./...` выполнен; `check-gotests.py`, `check-plan.py` и остальные гейты зелёные; отчёты обновлены. Агент сам устанавливает инструменты, нужные для этих проверок. На реальный стенд передаются только сценарии, требующие физического ПК/ТВ.
- **Зависит от:** P-32
- **Проверка:** headless
- **Статус:** сделано: обновлён статус `docs/11-roadmap.md` и отчёты `docs/specs/*.md`; установлен компилятор Go 1.22.10, выполнены `gofmt`, `go build ./...`, `go vet ./...`, `go test -race ./...` по всем 19 пакетам и все 17 гейтов `AGENTS.md` §3 (`0` блокеров / `0` важных замечаний).

---

## Фаза 7. Интерфейс (доведение до «красиво и удобно»)

### P-34 · Морда на ПК: дизайн-система и удобство
- **Цель:** панелью легко пользоваться: читаемая типографика, явные состояния, никаких «молчаливых» ошибок.
- **Файлы:** править `web/style.css`, `web/index.html`, `web/app.js`, `web/tv.js`.
- **Самопроверка:** `python3 tools/check-ui.py && node client/tools/test-tv-panel.js && python3 tools/review/runner.py`.
- **Приёмка:** дизайн-система на CSS-переменных (поверхность, текст, смысловые цвета, радиусы, тени); состояния кнопок (основная/опасная/успех, занятость через `aria-busy`); статусы-пилюли вместо сырых строк; таблицы с зеброй, залипающей шапкой и моноширинным хешем; пустые состояния; тосты с вариантами ok/err вместо `alert()`; фильтр раздач; метки времени у ползунка перемотки; навигация по разделам; safe-zone и `prefers-reduced-motion`; контраст текста не ниже WCAG AA; морда работает offline (без внешних шрифтов и библиотек).
- **Запрещено:** внешние шрифты/библики/CDN; инлайновые стили вне белого списка; `alert()` для ошибок.
- **Зависит от:** P-33
- **Проверка:** headless
- **Статус:** сделано в этом коммите.

### P-35 · Клиент на ТВ и харнесс оформления
- **Цель:** 10-футовые нормы проверяются машиной, а не на глаз.
- **Файлы:** создать `tools/check-ui.py`; править `client/css/base.css`, `AGENTS.md`, `llms.txt`.
- **Самопроверка:** `python3 tools/check-ui.py --selftest && python3 tools/check-plan.py`.
- **Приёмка:** харнесс проверяет: offline-ограничение морды, наличие `:focus-visible`, кегли (морда ≥ 14 px, клиент ≥ 24 px), safe-zone клиента ≥ 48 px, состояния фокуса всех интерактивных классов, тёмную тему, контраст по WCAG AA, варианты тостов, `prefers-reduced-motion`, отсутствие инлайновых стилей и битых id; селф-тест ломает шесть правил по очереди и требует, чтобы все шесть были пойманы; гейт внесён в `AGENTS.md` §3 и в карту `llms.txt`.
- **Запрещено:** харнесс, который всегда зелёный; ослабление существующих норм ради зелёного прогона.
- **Зависит от:** P-34
- **Проверка:** headless
- **Статус:** сделано в этом коммите.

### P-36 · Харнесы поведения морды (ревью rev.8)
- **Цель:** логику морды ловит машина, а не глаза ревьюера.
- **Файлы:** создать `client/tools/test-web-app.js`; править `client/tools/test-tv-panel.js`, `AGENTS.md`, `llms.txt`.
- **Самопроверка:** `node client/tools/test-web-app.js && node client/tools/test-tv-panel.js && python3 tools/review/runner.py`.
- **Приёмка:** харнесс морды поднимает минимальный DOM, путь-зависимый мок `fetch` и проверяет: пилюли статусов (ok/degraded/down/unknown/disabled — словарь из `internal/api/h_service.go`), статус в шапке, порты, таблицу раздач (хеш, скорости, итог, кнопка «на ТВ»), фильтр (совпадение, пустое совпадение, сброс), тост ошибки (вариант `err`, текст причины, код), таймер тоста (новый тост снимает таймер предыдущего), занятость кнопки (`disabled` + `aria-busy` на время запроса и снятие после). Харнесс панели получает сценарии клавиатуры-пульта: Enter/Space на кнопке в фокусе не уходят на ТВ, стрелки работают и при фокусе на кнопке, в поле ввода клавиши остаются полю, пробел шлёт pause/resume, при отказе сервера тост-подтверждение не показывается. Оба харнесса внесены в `AGENTS.md` §3 и в `llms.txt`.
- **Запрещено:** харнесс, который дёргает `onclick` напрямую в обход `disabled` — это не модель браузера.
- **Зависит от:** P-35
- **Проверка:** headless
- **Статус:** сделано в этом коммите.

### P-37 · Редизайн морды в стиле «AI-терминал» (rev.8, финал)
- **Цель:** морда выглядит как дорогой высокотехнологичный прибор, а не как таблица админки.
- **Файлы:** править `web/style.css`, `web/index.html`, `web/app.js`, `web/tv.js`, `web/web.go`, `internal/api/webui.go`; создать `web/fonts/`; править `tools/check-ui.py`, `AGENTS.md`, `llms.txt`, `client/css/base.css`.
- **Самопроверка:** `python3 tools/check-ui.py --selftest && node client/tools/test-web-app.js && node client/tools/test-tv-panel.js && python3 tools/review/runner.py`.
- **Приёмка:** палитра-токены (`--void/--deep/--surface/--layer/--pink/--white/--gray/--gray2` + статусные), светлого фона нет ни в одном состоянии; шрифты self-hosted (Bebas Neue — латиница, IBM Plex Mono — латиница и кириллица, OFL 1.1, лицензия в `web/fonts/`), внешних ресурсов нет; терминальная статус-строка (sys/status/orc/latency/uptime/tv/session с живыми часами); дисплейный заголовок с латинским слоганом; блок статистики крупными числами; лента данных с бесшовным циклом и паузой по наведению; кикеры `//` у каждого раздела; крестовина пульта с круглым центром; свечение акцента на интерактиве; масштаб `--vgz` на 1800/2200/2800 px с `calc(100vh / var(--vgz,1))` вместо голого `vh`; `web/web.go` встраивает `fonts/`, `webui.go` отдаёт `font/woff2`; акцент клиента ТВ приведён к брендовому розовому (24 px, safe-zone и фокус не тронуты).
- **Запрещено:** внешние шрифты и CDN; светлый фон в любом состоянии; произвольные цвета вне токенов; понижать порог контраста ради зелёного гейта.
- **Зависит от:** P-36
- **Проверка:** headless
- **Статус:** сделано в этом коммите.

### P-38 · Харнесс жизненного цикла экранов: гонка монтирования (ревью rev.11)
- **Цель:** экран, ушедший со стека, не перерисовывает слой поверх нового — и машина это ловит.
- **Файлы:** создать `client/tools/test-view-lifecycle.js`; править `client/js/views/home.js`, `files.js`, `downloads.js`, `catalog.js`, `card.js`, `search.js`, `settings.js`, `player.js`, `AGENTS.md`, `llms.txt`.
- **Самопроверка:** `node client/tools/test-view-lifecycle.js && node client/tools/lint-es5.js && node client/tools/test-tvlink.js && python3 tools/review/runner.py`.
- **Приёмка:** харнесс поднимает фейковый DOM и заглушки ORC, загружает реальные `app.js` и все восемь экранов и проверяет: экран с отложенным ответом API, ушедший со стека, не перерисовывает слой, не трогает фокус и не лезет модалкой (home/files/downloads/catalog/card/search/settings/player); отложенный отказ плеера не показывает модалку поверх чужого экрана; живой экран ответ рисует; раздача, с которой пришли из home (`{hash}`), получает фокус, и повторный автоопрос его не забирает. Каждый экран несёт флаг `alive` (монтирование/размонтирование). Гейт внесён в `AGENTS.md` §3 (14-й) и в `llms.txt`.
- **Запрещено:** «фикс» через отказ от перерисовки у живого экрана; харнесс без проверки чувствительности (подсаженная мутация должна давать красный).
- **Зависит от:** P-37
- **Проверка:** headless
- **Статус:** сделано в этом коммите.

---

## 7. Что проверяется только на реальном железе (заказчик)

Пункты с пометкой **runtime** здесь закрываются частично: логика и контракты
проверены харнессами, но сценарии ниже требуют ПК заказчика и ТВ. Чек-лист —
в `docs/14` §8 и `docs/10-operations-manual.md`.

| Сценарий | Пункты |
| --- | --- |
| 4K HEVC из торрента играет, seek ≤ 2 с, старт ≤ 8 с | P-15, P-17, P-19 |
| Три разных онлайн-плеера дают поток на ТВ | P-12, P-14, P-15 |
| Блокировщик рекламы реально режет рекламу | P-13, P-16 |
| DRM-сайт даёт понятный отказ | P-12, P-15 |
| Управление с пульта и из панели identчно (зеркало ≤ 1 с, реакция ≤ 300 мс) | P-19, Спринт 8 |
| Режим `pc-proxy`: ТВ ходит в интернет через прокси ПК | P-25, `docs/13` §6 |
| DNS orc: `orc.local` резолвится, реклама режется, утечек нет | P-24 |
| Kill-switch: падение ядра не оставляет «открытый» интернет | P-23 |
| Watchdog: 30-минутный прогон без роста памяти | P-30 |
| Восстановление после выключения питания по инструкции | P-31 |

## 8. Правила цикла ревью (обязательны)

1. **План:** каждый пункт проверяется `tools/check-plan.py`; найденная ошибка
   плана правится сразу, затем проверка повторяется. Цикл «проверка → фикс →
   проверка» повторяется, пока пункт не станет безупречным.
2. **Код:** после реализации пункта гоняются все гейты `AGENTS.md` §3; найденный
   дефект правится, гейты повторяются. Пока по пункту есть ошибки — следующий
   пункт не начинается.
3. **Не ослаблять харнессы.** Если харнесс красный из-за новой осознанной
   нормы — правим харнесс и фиксируем причину в комментарии, но не удаляем
   проверку.
4. **Честность отчётов:** точно указываем выполненные локальные проверки и
   отдельно — только сценарии, для которых реально нужны ПК/ТВ/сеть физического
   стенда. Не заявлять «тесты зелёные» без прогона.
5. **Не делегировать доступные проверки:** агент сам устанавливает/собирает
   недостающие инструменты и исполняет все проверки, возможные без физического
   оборудования. Передача проверки заказчику — крайний случай после фиксации
   конкретных неудачных способов установки и всех ограничений.
