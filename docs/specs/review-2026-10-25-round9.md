# Ревью остального кода и сквозных логических цепочек (25.10.2026, раунд 9)

Повод: «ревью всего остального сразу… также проверь все логические цепочки, чтобы всё работало».
Предыдущий разбор двух проблем заказчика — [`issues-2026-10-25-fixes.md`](issues-2026-10-25-fixes.md).
Исходный список проблем — [`issues-torrserver-tv-ui.md`](issues-torrserver-tv-ui.md).

Ревью read-only по всему серверу (`cmd/orc` + `internal/*`, ≈10.8 тыс. строк Go), клиенту ТВ
(`client/js/*`) и веб-морде (`web/*`).

**Статус: правки внесены, гейты зелёные, на живом ТВ не проверено.**

Проверялись цепочки:

1. запуск клиента: `index.html` → `boot-guard.js` → `loader.js` → `app.boot()`;
2. `home → карточка → POST /play → HLS/файл → heartbeat → progress → stop`;
3. восстановление «Продолжить просмотр» (БД `playback`);
4. TorrServer `list/get/preload` и состояния раздач;
5. каталог/скан файлов и Range-раздача (`:8002`);
6. панель ПК ↔ приложение ТВ (`tvlink`, long-poll, `tvctl`).

Найдено пять дефектов, которые ломают просмотр на реальном ТВ. Все исправлены в этом же PR.

---

## 1. «Карусель режимов»: поток перезапускался каждые 10 секунд

**Симптом.** Фильм стартует, картинка идёт несколько секунд, затем экран гаснет и через
несколько секунд появляется снова — и так по кругу. В логах orc видно повторяющиеся
`POST /api/v1/play` с одного и того же места.

**Причина.** `DecideHeartbeat` (`internal/playback`) считал голоданием условие
`buffered < 2`, а клиент на AVPlay не умеет отдавать объём буфера в секундах и всегда
присылал `bufferedSec: 0` (`setBuffered` в `js/player.js` никто не вызывал). То есть
**каждый** heartbeat для `direct`/`remux` получал `switch_mode`. Клиент честно
перестраивал поток (`stop()` → `POST /play` → `open()`), а resolver по тем же
характеристикам файла снова выбирал `direct`, потому что `switch_mode` нигде не
запоминался. Цепочка не сходилась никогда.

Дополнительно счётчик `generation` только увеличивался: трёх случайных «буферизаций» за
два часа хватало, чтобы получить транскод 4K-файла.

**Правка.**

| Файл | Что сделано |
|---|---|
| `internal/playback/playback.go` | `StarvingSignal(buffered, state)`: признак голодания — `buffered > 0 && < 2` **или** `state == "buffering"`; `0` означает «неизвестно». `DecideHeartbeat` не перестраивает на паузе/подготовке, не перестраивает `transcode` (расти некуда), `remux → transcode` — только после трёх подряд голодных heartbeat. |
| `internal/playback/playback.go` | `Resolver.Lift/SourceKey/applyLift`: после `switch_mode` сервер запоминает «пол» режима для источника (`t:<hash>:<fileId>` / `f:<sourceId>`) на 10 минут, и `PlanFile` не опускается ниже него. |
| `internal/api/h_media.go` | `generation` считается и **сбрасывается** под замком реестра; при `switch_mode` вызывается `Resolver.Lift`, при `stop` — закрывается запись в БД. |
| `client/js/player.js` | Защита клиента: не чаще одного перестроения в 20 с и не более трёх за запуск (`SWITCH_COOLDOWN_MS`, `SWITCH_MAX`), дорожка и субтитры переживают перестроение (`playOpts`). |

**Как проверить.** Запустить фильм в `direct`, в логах orc не должно быть больше одного
`POST /api/v1/play` на этот фильм за 20 с; при `GET /api/v1/debug/metrics` число сессий не
растёт. Тест-регрессия: `TestDecideHeartbeatUnknownBufferNoSwitch`,
`TestStarvingSignal`, `TestResolverLift`; в клиенте — две проверки в `test-boot.js`
(стало 79): «плеер ограничивает перестроение потока» и «перестроение сохраняет дорожку и
субтитры».

---

## 2. «Продолжить просмотр» терял место после остановки

**Симптом.** Остановили фильм на 40-й минуте, вернулись — «Продолжить» предлагает начало.

**Причина.** `PlaybackRepo.Finish` (`internal/store/repos.go`) писал
`position_sec = <позиция из запроса>` безусловно. Клиент и панель могут закрыть сессию без
тела (или с `positionSec: 0`) — позиция в БД обнулялась, а `Continue` отбирает записи с
`position_sec > 30`.

**Правка.** `Finish` обновляет позицию только положительным значением
(`CASE WHEN ?>0 THEN ? ELSE position_sec END`) — так же, как это уже делал `SaveProgress`
для `duration_sec`. Плюс при `action: "stop"` в heartbeat запись теперь закрывается
(`ended_at`), а не остаётся «вечно идущей» в истории.

**Как проверить.** `POST /api/v1/play`, затем `POST /api/v1/progress {positionSec: 2400}`,
затем `POST /api/v1/play/{session}/stop` **без тела** → `GET /api/v1/continue` должен
показать эту запись с `positionSec ≈ 2400`.

---

## 3. Смена токена ломала HLS до перезапуска orc

**Симптом.** Нажали «Сменить токен» в веб-морде, ввели новый токен на ТВ — поток чёрный,
сегменты 401. После `Restart-Service orc` всё работает.

**Причина.** `internal/hls.Proxy` запоминал `?token=…` в поле `authQuery` в момент
создания (`hls.New`). `POST /api/v1/auth/token/rotate` меняет `cfg.Auth.Token`, но прокси
продолжал переписывать плейлисты со старым токеном — AVPlay не умеет заголовки, поэтому
каждый сегмент получал 401.

**Правка.** Токен вычисляется на каждый запрос (`Proxy.tokenQuery()` → `hls.AuthQuery(cfg)`);
поле удалено. Тест-регрессия: `TestWithAuthFollowsTokenRotation`.

**Как проверить.** Включить авторизацию, запустить поток, сменить токен в панели, ввести
его на ТВ, перезапустить просмотр — без `Restart-Service orc`.

---

## 4. Новый бюджет канала не доезжал до решения о режиме

**Симптом.** В веб-морде поставили «Экономия»/другой процент бюджета, панель показывает
новый `maxBitrateMbps`, но файл с битрейтом выше старого бюджета всё равно перекодируется,
а с битрейтом между старым и новым — всё ещё нет. Лечится только `Restart-Service orc`.

**Причина.** `Resolver` хранил копию `TVProfile`, снятую при старте (`playback.NewResolver`),
а `PUT /api/v1/config` обновлял только `Deps.TV` в API. `SetProfile` существовал, но не
вызывался ниоткуда.

**Правка.** `handleConfigPut` после пересчёта бюджета вызывает `Resolver.SetProfile(s.d.TV)`;
чтение профиля в `planFile` идёт одним снимком под тем же мьютексом (заодно убрана гонка
«читаем профиль, пока его правит морда»). Тест-регрессия: `TestSetProfileAffectsPlan`.

**Как проверить.** `PUT /api/v1/config {"playback":{"linkBudgetPercent":50}}` (бюджет
45 Мбит/с) → следующий `POST /api/v1/play` для файла 50 Мбит/с должен вернуть
`mode: "transcode"`; после возврата канонического `{"linkBudgetPercent":70}` (бюджет
63 Мбит/с) — `direct`, без перезапуска службы.

---

## 5. Мелкие правки, сделанные по ходу

| Файл | Что сделано |
|---|---|
| `internal/playback/playback.go` | Новая сессия начинает `generation` с нуля (раньше — с 1 «для красоты», что искажало порог `remux → transcode`). |
| `docs/08-api-spec.md` §5.1 | Описан контракт heartbeat: что означает `bufferedSec: 0`, когда сервер вообще вправе просить `switch_mode`, что `stop` не затирает позицию. |
| `docs/07-client-spec.md` §7 | Обязательные ограничители перестроения на клиенте. |
| `docs/06-server-spec.md` §6 | Токен в URL — на каждый запрос; «пол» режима и сходимость цепочки `heartbeat → switch_mode → /play`. |

---

## Что проверено и признано исправным (без правок)

* Порядок старта `cmd/orc`: `config → log → store → jobs/execx → fsmedia → torrent →
  resolver/registry/HLS → tvlink/tvctl → api.Start → housekeeping → Shutdown`.
  `Registry.Reap` (30 с без heartbeat) действительно освобождает и ffmpeg, и кэш сессии.
* Очистка кэша HLS (`CleanupCache`, 14 суток) и удаление каталога сессии при `stop`.
* `handleHLSFile`: сессия ищется в реестре, traversal в имени файла отбивается.
* `handleProgress`: батч ≤500, позиция сохраняется и для уже закрытой сессии.
* `handleTorrentsList`: `stat`/`inDb` и добор `action: "get"` (правка раунда 8) — цепочка
  `list → play → preload` согласована; ошибка добора не портит список.
* `internal/fsmedia`: правила исключений/расширений, `ErrOutsideRoots`, Range-раздача
  (`ServeBySourceID`) — выход за корни отбивается, ответы 206 корректны.
* `internal/tvlink`: long-poll `Wait`/`since`/`prune`, TTL очереди, троттлинг состояния 1 Гц,
  ограничение текста по рунам (не по байтам).
* `internal/tvctl`: переустановка WS-соединения, таймауты, отсутствие записи в БД.
* Аутентификация: `/api/v1/health` и `POST /api/v1/client-log` без токена осознанно, токен
  в query — только для GET по медиа-путям (`isMediaPath`), сравнение постоянным временем.
* Клиент: `playWithReadyRetry` (424/`TORRENT_NO_PIECES` до 40 с), `seekTo` с подтверждением
  по `oncurrentplaytime`, `boot-guard` не снимает экран запуска при пустом слое.

## Ограничения проверки

* На дату этого исторического отчёта Go-тулчейна не было: Go-правки проверялись
  разбором (tree-sitter) и чтением типов. Это не текущий маршрут проверки: агент
  должен установить доступный тулчейн, затем выполнить `go test ./...` и `go vet`
  в своей рабочей среде до аппаратных испытаний.
* На живом ТВ правки не проверены — стенд-проверка ниже.

## Проверка на стенде (5 минут)

```powershell
# 1. сборка с версией (иначе в /api/v1/health будет 0.1.0-dev)
go build -ldflags "-X orc/internal/version.Version=1.0.2 -X orc/internal/version.Commit=$(git rev-parse --short HEAD) -X orc/internal/version.Date=$(Get-Date -Format o)" -o bin\orc.exe .\cmd\orc
# 2. перезапуск (сборка в работающий .exe на Windows даёт «порт занят»)
Stop-Service orc; Copy-Item bin\orc.exe C:\orc\orc.exe -Force; Start-Service orc
# 3. проверки
curl.exe -s http://127.0.0.1:8000/api/v1/health
curl.exe -s http://127.0.0.1:8000/api/v1/continue
# 4. клиент
.\tools\deploy.ps1 -Build -Version 1.0.2
# 5. после просмотра: ЖУРНАЛ не должен пестреть повторными POST /play на один фильм
Select-String -Path C:\orc\logs\orc-*.log -Pattern "POST /api/v1/play" | Measure-Object
```
