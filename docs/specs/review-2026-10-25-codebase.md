# Полное ревью всего кода репозитория (25.10.2026)

**Статус:** готов — ревью завершено, найденные дефекты исправлены, все 15 гейтов зелёные.

Проверены все пакеты Go (`cmd/orc`, `internal/api`, `internal/config`, `internal/execx`,
`internal/fsmedia`, `internal/hls`, `internal/jobs`, `internal/log`, `internal/playback`,
`internal/store`, `internal/torrent`, `internal/tvctl`, `internal/tvlink`, `internal/version`,
`internal/wsx`), тонкий клиент ТВ (`client/index.html`, `client/loader.js`, `client/css/base.css`,
`client/js/*.js`, `client/js/views/*.js`), встроенная веб-панель (`web/index.html`, `web/app.js`,
`web/tv.js`, `web/style.css`, `web/web.go`), PowerShell-инструменты (`tools/*.ps1`) и тестовые
харнессы (`*_test.go`, `client/tools/*.js`).

---

## 1. Найденные и исправленные дефекты

### 1.1. Команда «на ТВ» из веб-панели запускала AVPlay под непрозрачным экраном меню (`client/js/tvlink.js`, `client/js/views/player.js`)

* **Симптом:** когда на телевизоре открыт любой обычный экран (`home`, `downloads`, `files`, `settings`), нажатие кнопки «на ТВ» в веб-панели (`POST /api/v1/tv/commands {action: "play", args: {source: ...}}`) не открывало экран плеера: картинка видео не появлялась (или был слышен только звук за меню), не монтировались панель управления `#player-ui` и субтитры `ORC.subs`, а кнопка `BACK` закрывала приложение вместо остановки просмотра.
* **Причина:** `applyPlay`, `moveQueue` (`next`/`prev`) и `applyTrack` (`kind: "audio"`) в `client/js/tvlink.js` вызывали `ORC.player.start(source, ...)` напрямую в обход `ORC.playback.start(source, ...)`. В результате `ORC.app.go('player', ...)` не вызывался: слой `#layer-view` (`z-index: 20`, непрозрачный фон `#0b0d10`) не получал класс `.transparent` и перекрывал `#video` (`z-index: 1`).
* **Правка:**
  * В `client/js/tvlink.js` введена обёртка `startPlayback(source, opts, failMsg)`, которая вызывает `ORC.playback.start(source, opts)` (а в изолированном харнессе `test-tvlink.js` без `views/player.js` откатывается к `ORC.player.start`).
  * В `client/js/views/player.js` `ORC.playback.start` использует `ORC.app.replace('player', ...)`, если экран `player` уже активен (`next`/`prev`/смена звуковой дорожки), чтобы не раздувать стек истории переходов и выходить по `BACK` в один шаг.

### 1.2. Нарушение порядка чтения маски и payload в RFC 6455 (`internal/wsx/wsx.go`)

* **Симптом:** при получении маскированного WebSocket-кадра (`masked == true`) первые 4 байта данных терялись, а полезная нагрузка расшифровывалась неверным ключом.
* **Причина:** в `Conn.readMessage` (`internal/wsx/wsx.go:318-330`) сначала вызывался `io.ReadFull(c.br, payload)` и только после него — `io.ReadFull(c.br, mask[:])`. По RFC 6455 §5.2 4-байтовый `Masking-key` идёт сразу после длины кадра и строго **перед** `Payload Data`.
* **Правка:** чтение `mask[:]` перенесено перед чтением `payload`. Добавлен `internal/wsx/wsx_test.go` (`TestReadMaskedFrame`, `TestReadUnmaskedExtendedFrame`).

### 1.3. Отказ запуска второго `ffmpeg` при `switch_mode` и смене аудиодорожки (`internal/hls/proxy.go`)

* **Симптом:** при переключении режима `remux → transcode` по сигналу `switch_mode` или при смене звуковой дорожки во время HLS-просмотра запрос `POST /api/v1/play` падал с `500 INTERNAL` (`execx: ffmpeg уже запущен`).
* **Причина:** клиент (`client/js/player.js:244`) сначала запрашивает новую сессию `/api/v1/play` и только после успешного ответа останавливает старую (`/api/v1/play/{old}/stop`). При этом `hls.Proxy.Start` регистрировал все процессы `ffmpeg` в `execx.Supervisor` под одним и тем же константным именем `Name: "ffmpeg"`, тогда как `Supervisor.Start` отвергает запуск, если процесс с таким `Name` ещё работает.
* **Правка:** процесс регистрируется под уникальным именем сессии `Name: "ffmpeg-" + s.ID` (согласованно с `p.procs[s.ID]` и логом `ffmpeg-<id>.log`).

### 1.4. Потеря `fileId` в HLS-плейлисте многофайловых торрентов (`internal/hls/proxy.go`)

* **Симптом:** при просмотре выбранной серии многофайловой раздачи через HLS (`remux`/`transcode`) `MasterPlaylist` и вариантные `.m3u8` запрашивали у TorrServer `/gst/<hash>/master.m3u8` без `?id=<fileId>`, из-за чего всегда отдавался файл по умолчанию вместо выбранного `s.FileID`.
* **Причина:** в отличие от `torrent.Client.PlaylistURL` (`/gst/%s/master.m3u8?id=%d`), `hls.Proxy.MasterPlaylist` и `hls.Proxy.File` не передавали `s.FileID`.
* **Правка:** при `s.FileID > 0` к запросу плейлиста в TorrServer добавляется `?id=<s.FileID>`. Добавлен тест `TestMasterPlaylistPassesFileID` в `internal/hls/proxy_test.go`.

### 1.5. Нулевая длительность `DurationSec` в таблице `playback` при старте локального файла (`internal/api/h_media.go`)

* **Симптом:** при запуске локального файла (`source.type == "file"`) в таблицу `playback` при старте сессии всегда записывался `duration_sec = 0`, даже если длительность фильма известна в `media_item`.
* **Причина:** в `handlePlay` (`internal/api/h_media.go`) `s.d.Resolver.PlanFile(ctx, src, 0, ...)` вызывался с `durationSec = 0` **до** того, как `duration` считывалась из `s.d.Store.Media.Item(ctx, src.MediaItemID)`, а `persistPlaybackStart` брал `plan.Duration`.
* **Правка:** чтение `duration` из `Media.Item` перенесено перед вызовом `PlanFile(ctx, src, duration, ...)`.

### 1.6. Канал управления `tvlink` не запускался после первого ввода адреса сервера на ТВ (`client/js/views/settings.js`)

* **Симптом:** при холодном старте без настроенного адреса сервера `app.js` открывает экран `settings` и выходит до вызова `ORC.tvlink.start()`. После того как пользователь вводил адрес сервера и токен на экране «Настройки», `ORC.tvlink.start()` нигде не вызывался — веб-панель продолжала писать «ТВ молчит» до перезапуска приложения.
* **Правка:** в `client/js/views/settings.js` при сохранении адреса сервера (`editServer`) и токена (`editToken`) вызывается перезапуск `ORC.tvlink` (`stop` + `start`), что сразу поднимает канал и сбрасывает накопленный backoff.

### 1.7. Мёртвое окно до 1,5 с у кнопок «на ТВ» после каждого обновления таблицы раздач (`web/app.js`, `web/tv.js`)

* **Симптом:** таблица раздач в веб-панели перерисовывается каждые 3 с (`tbody.innerHTML = ...`), а обработчики `onclick` на кнопки `[data-send]` («на ТВ») навешивались отдельным таймером раз в 1,5 с. В результате до половины времени после каждого опроса (и сразу после фильтрации или открытия папки в «Файлах на ПК») клик по кнопке «на ТВ» ничего не делал.
* **Правка:** `web/tv.js` экспортирует `window.orc.bindSend = bindSendButtons`, а `web/app.js` вызывает его синхронно сразу после `renderTorrents()` и `loadFiles()` (плюс экранирует `data-send` в `loadFiles` через `escapeHtml`).

### 1.8. Гонки данных при сохранении конфигурации и смене `files.roots` (`cmd/orc/main.go`, `internal/fsmedia/fsmedia.go`)

* **Симптом:**
  1. Колбэк сохранения токена паринга ТВ в `cmd/orc/main.go` менял `cfg.TV.Token` и вызывал `cfg.Save(cfg.Path)` без `cfg.Begin()` / `cfg.End()`, конкурируя с `PUT /api/v1/config` и ротацией токена.
  2. `fsmedia.Server.SetRoots` при `PUT /api/v1/config` менял `s.cfg.Roots`, `ExcludeGlobs` и `Extensions` без мьютекса параллельно с чтениями из HTTP-обработчиков (`Roots`, `Allowed`, `IsMediaFile`, `List`).
* **Правка:** в `cmd/orc/main.go` добавлены `cfg.Begin()` / `defer cfg.End()`; в `fsmedia.Server` добавлен `sync.RWMutex` и тест `TestSetRootsConcurrent`.

---

## 2. Сводка по проверенным подсистемам без замечаний

* **Контур безопасности и сетевых ограничений (`AGENTS.md` §1):** в коде и скриптах отсутствуют изменения маршрутизации Windows (`IPEnableRouter`, `Set-NetIPInterface -Forwarding`, `New-NetNat`, отменённый `ICS`) и захват экрана ПК.
* **Авторизация и middleware (`internal/api/middleware.go`):** сравнение токена в константное время (`subtle.ConstantTimeCompare`), query-токен `?token=` разрешён строго для `GET`/`HEAD` и только на медиа-путях (`/api/v1/hls/`, `/api/v1/subs/`, `/api/v1/art/`, `/api/v1/file/`).
* **Файловая полка (`internal/fsmedia`):** двухступенчатая защита `Allowed` (лексическая проверка префикса + `filepath.EvalSymlinks` для защиты от выхода за корень через симлинк/junction).
* **Жизненный цикл экранов ТВ (`client/js/views/*.js`):** все асинхронные экраны защищены флагом `alive` при размонтировании (проверено `client/tools/test-view-lifecycle.js`).
* **Совместимость с Chromium M47 / Tizen 3.0:** весь клиентский JS в `client/` и `web/` проходит `lint-es5.js`; CSS ТВ-клиента не использует CSS-переменные, Grid и `position: sticky`.

---

## 3. Результаты прогона 15 гейтов верификации

1. `python3 tools/review/runner.py` — **0 блокеров, 0 важных, 0 мелких**.
2. `python3 tools/code-review/runner.py --jobs 8` — **0 блокеров, 0 важных, 0 мелких**.
3. `node client/tools/lint-es5.js` — **пройдено (23 файла)**.
4. `node client/tools/test-tvlink.js` — **пройдено (13 сценариев)**.
5. `node client/tools/test-tv-panel.js` — **пройдено (23 проверки)**.
6. `node client/tools/test-web-app.js` — **пройдено (58 проверок)**.
7. `node client/tools/test-view-lifecycle.js` — **пройдено (39 проверок)**.
8. `node client/tools/test-boot.js` — **пройдено (93 проверки)**.
9. `python3 tools/check-orc-api.py` — **пройдено (43 маршрута)**.
10. `python3 tools/check-tvlink-contract.py` — **пройдено**.
11. `python3 tools/check-sprint8-dod.py` — **пройдено**.
12. `python3 tools/check-no-network-mutation.py` — **пройдено**.
13. `python3 tools/check-ui.py` — **пройдено**.
14. `python3 tools/check-gotests.py` — **пройдено (87 тестовых функций в 12 пакетах)**.
15. `python3 tools/check-plan.py` — **пройдено**.
