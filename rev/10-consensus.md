# Согласованный план исправлений по итогам ревью (агенты 1–10)

Дата: 29.10.2026. База: `f0c6d076bf1f18cf3a25388026f9cd7c6971afba`.
Источники: `rev/1.md`, `rev/2.md`, `rev/4`, `rev/5.md`, `rev/6.md`, `rev/7.md`, `rev/8.md`, `rev/9.md`, `rev/10.md` (части I и II).

Это рабочий документ согласования, а не приказ: приоритеты и формулировки сверены по коду и запускам агентом 10, спорные пункты перечислены в §4. Если агент-автор не согласен с вердиктом, он правит свой отчёт и присылает контрдоказательство; решение фиксируется здесь.

## 1. Предусловие: починить приёмку

| ID | Что | Источники | Приёмка |
|---|---|---|---|
| G01 | `tools/code-review/runner.py` ставит ✅ агенту, у которого есть находки или который упал внутри проверки; `check-gotests.py` требует необъявленные `tree_sitter`/`tree_sitter_go` | 9 (R9-07), 5 (#76), 8 (§1) | статус ❌ при `major`/внутренней ошибке; зависимости объявлены и проверяются на старте; прогон в чистом окружении воспроизводим |

Без этого нельзя принимать ни одну правку: зелёный гейт сейчас не доказывает отсутствие регрессии.

## 2. Что фиксим

### Волна 0 — немедленно (P0)

| ID | Что фиксим | Источники | Доказательство | Приёмка |
|---|---|---|---|---|
| C01 | Проверять `{session}` во всех `/play/{session}/*`; в `hls.Proxy.Stop/File` не выходить за `cacheDir`, не вызывать `RemoveAll` для пустого/`.`/`..` | 7 (R7-1), 8 (§3.1), 10 (II.3.1) | маршрут + `PathValue` воспроизведены; `Join(cacheDir,"../..")=="data"`; `RemoveAll(".")` = invalid argument | запрос `..%2F..%2Fdata` → 400, `data/` цел; тест на httptest и на `Proxy.Stop` |
| C02 | ТВ-клиент: `torrentAdd` отправляет `{magnet, saveToDb}` вместо `{magnet, savePath}`; расширить контрактный гейт на тела запросов | 9 (R9-01), 10 (II.3.2) | `decodeBody` вернул 400 `unknown field "savePath"`; правильное тело принято | «Добавить раздачу» с ТВ → 201/202; C08 сверяет body-поля `api.js` |

### Волна 1 — безопасность и данные (P1)

| ID | Что фиксим | Источники | Доказательство | Приёмка |
|---|---|---|---|---|
| C03 | Перед любым открытием источника (direct/remux/transcode) проверять актуальные roots + `EvalSymlinks`; при смене roots отзывать/останавливать затронутые HLS-сессии | 6 (#2), 10 (#01) | direct 400, remux 200, сегмент 200 на источнике вне root | все три режима дают 400; тест на symlink/junction |
| C04 | Ротация токена: генерировать в локальную переменную, сохранять, публиковать атомарно; при ошибке записи откатывать; читать токен через synchronized-геттер; пустой токен не должен означать «авторизация выключена» | 1 (M3), 4 (#5), 6 (#1), 7 (R7-7), 8 (§3.2), 9 (R9-03), 10 (#26) | `Token=""` → `/api/v1/config` без токена отвечает 200 | конкурентный тест ротации/запросов под `-race`; ошибка Save → старый токен в памяти и на диске |
| C05 | Маскировать секреты до записи во все sink (файл, stderr, ring, группы, URL/query); проверять смену суток и чистить старые логи при записи | 1 (H4), 2 (H4), 5 (#40), 6 (#6), 8 (§3.3–3.4), 9 (R9-04), 10 (II.3.5–3.6) | файл содержит `token=test-secret` и `?token=url-secret`; ring скрывает только атрибут; `rotate()` вызывается только из `New` | файл и ring маскируют и атрибут, и URL; смена суток создаёт новый файл; старые удаляются |
| C06 | ffmpeg: ключ процесса на сессию, атомарная регистрация, реальный лимит `maxConcurrent`, остановка при неуспешном старте, удаление `procs/errs`, ограниченный кэш сегментов | 1 (H1–H2), 4 (#2), 6 (#4), 7 (R7-3), 10 (#06–#08) | вторая сессия получает «ffmpeg уже запущен»; после 424 процесс жив; 20 сегментов при лимите 12 | две сессии при `maxConcurrent=2`; третья — отказ; после ошибки процессов нет; кэш ≤ лимита |
| C07 | GST/HLS-прокси: wildcard-маршрут с нормализацией, сохранение пути и query, переписывание только доверенных относительных URI, без токена на внешние хосты, поддержка `seg/`, `init.mp4`, `subs/` | 4 (#1), 5 (#23), 6 (#3), 7 (R7-2), 9 (R9-22), 10 (#05) | вложенный сегмент → 404; query теряется; `EXT-X-KEY:https://…` получает `?token=` | записанный плейлист закреплённой версии TorrServer играет целиком; на внешний URI токен не добавляется |
| C08 | SQLite backup: `VACUUM INTO`/backup API вместо копии файла при живом WAL; бэкап только при миграции; атомарная замена архива | 1 (прим.), 5 (#3, #17), 6 (#16), 9 (R9-17), 10 (#02, #34) | копия `.db` не содержит закоммиченную таблицу | данные из WAL присутствуют в копии; на обычном старте новых копий нет |
| C09 | Скан: mtime с полной точностью, не стирать `Overview`/`DurationSec`, вызывать `MarkMissing` после успешного прохода, не терять метаданные | 5 (#4), 6 (#14), 10 (#03) | неизменённый файл переобрабатывается и теряет метаданные; `MarkMissing` не вызывается нигде | повторный скан не меняет обогащённые поля; удалённый файл помечается |
| C10 | Прогресс: не затирать позицию нулём, не создавать «сирот» на каждый `/progress`, индекс по `session`, ретенция, закрытие записи при reap | 1 (M2), 5 (#6, #7), 6 (#15), 9 (R9-05), 10 (#16) | SQL `UPDATE position_sec=?` без условия; вставка при `RowsAffected==0`; индекса по `session` нет | нулевой прогресс не сбрасывает позицию; одна запись на сессию; план запроса по индексу |

### Волна 2 — функциональность P1

| ID | Что фиксим | Источники | Приёмка |
|---|---|---|---|
| C11 | `PUT /config`: настоящий частичный merge, `Validate()` до записи, при ошибке — без изменений в памяти; проверять все три порта диапазоном 1..65535 | 1 (H5, M4), 4 (#6), 6 (#17), 7 (R7-4, R7-5), 9 (R9-02), 10 (#25, #37) | `{playback:{linkBudgetPercent}}` не обнуляет таймаут/кэш; ошибка записи → 500 и старый runtime; порт 0 отклонён |
| C12 | TVLink/плеер: эпоха сервера или сброс `since`, дедупликация по `seq`, `since>1e6` — ошибка/int64; закрывать старую сессию до нового `/play`; отменять ожидающие команды при выключении `acceptRemote` | 5 (#34, #53), 6 (#8, #18), 7 (R7-11), 8 (§3.6), 10 (#17–#19) | рестарт orc → команды снова доходят; повторная выдача не нажимает клавиши дважды; вторая сессия не остаётся открытой |
| C13 | Жизненный цикл AVPlay: поколение/abort на каждый запуск, поздние callbacks не воскрешают плеер, seek на паузе сохраняет паузу, явный `startPositionSec:0` отличается от отсутствия; завершать запись при reap | 5 (#43), 6 (#8–#9, #12), 10 (#10, #13, #15, #24) | сценарии stop→поздний ответ, seek на паузе, «С начала»; проверка на ТВ |
| C14 | Resolver: порядок проверок HDR/битрейта/кодеков, неизвестные кодеки не считаются совместимыми, transcode для неподдерживаемых, не предлагать тот же remux после голодания, передавать качество и duration из БД | 5 (#18–#19, #21), 6 (#13), 9 (R9-08, R9-09), 10 (#11, #12, #29) | таблица сценариев кодек/контейнер/битрейт/HDR/буфер; ни один не выбирает заведомо неверный режим |
| C15 | HLS readiness для коротких файлов: принимать завершённый ENDLIST с одним сегментом, отличать от незавершённого старта | 6 (#11), 10 (#14) | трёхсекундный клип играет; битый/пустой старт по-прежнему 424 |
| C16 | Health: `down`/503 при `ErrNotRunning`, остальные ошибки — `degraded`; распространить `allowLanOnly` на `/health` (сейчас 200 из внешней сети) | 4 (#4), 7 (R7-6), 9 (R9-11), 10 (#30, II.3.4) | остановленный TorrServer → 503/down; внешний адрес → 401; документация совпадает |

### Волна 3 — P2 (после P0/P1)

| ID | Что фиксим | Источники |
|---|---|---|
| C17 | Store: `Continue` с tie-breaker, `AddError` через `json.Marshal`, `NewID` ≥128 бит, политика повторного `Finish`, `EndedAt` как `*time.Time` | 5 (#7–#9), 6 (#15), 7 (R7-16), 9 (R9-18, R9-20), 10 (#36) |
| C18 | Клиентское хранилище: `clearResume(id)` удаляет только свою позицию, memory-fallback читается, `authFailed` сбрасывается, политика ручного адреса после пересборки | 5 (#48), 6 (#9–#10), 9 (R9-06), 10 (#04, #39) |
| C19 ✅ | Пульт/браузер ТВ: allowlist схем URL, предел `times`, `PathEscape` для appID, пауза между «удержаниями» | 7 (R7-21, R7-22), 8 (§3.6), 10 (II.3.14) |
| C20 ✅ | Jobs: не закрывать канал очереди, флаг `stopped`, не запускать отменённые задачи, ограничить карту завершённых | 1 (H3), 5 (#20), 6 (#20), 7 (R7-8), 9 (R9-15), 10 (II.3.8) |
| C21 | fsmedia: RWMutex/иммутабельный снимок roots, настоящие glob-правила, политика регистра, `hashID` без сворачивания на POSIX, контекст запроса в `List` | 2 (H3, B2), 4 (#3), 6 (#5), 7 (R7-9, R7-23), 8 (§3.8), 9 (R9-28), 10 (#26, #31) |
| C22 | wsx: маска до payload (или явный отказ), предел суммарного сообщения | 7 (R7-13), 9 (R9-14), 10 (II.3.11) |
| C23 | Torrent-клиент: семантика 404/4xx, `markFail` без штатных 400, `/gst/remove` с hash или без вызова, `PlaylistURL ?id` vs `?index`, асинхронное добавление/202, fallback `files[0]`, валидация hash, таймаут пробы | 5 (#11–#17), 6 (#3), 7 (R7-12, R7-14), 8 (§3.7), 9 (R9-12) |
| C24 | API/логи/безопасность: `tail` до фильтра уровня, проверка «заголовки ушли» по recorder, антифлуд 401, очистка `rates`, снимки сессий вместо указателей, `cutText` по границе rune, `statusRecorder.Unwrap` | 5 (#27), 7 (R7-15, R7-20), 8 (§3.9), 9 (R9-21, R9-26, R9-27, R9-33), 10 (II.3.19) |
| C25 | UI/навигация: `replace` размонтирует текущий экран, RETURN не перехватывается модалкой, `focus.onMove` один раз, единый `seekWaiter`, таймкоды VTT (`00:01.000`, 1–2 знака дробной части), читаемость ошибок таймаута | 2 (L9), 5 (#43, #46, #56, #58), 6 (#18), 9 (R9-34, R9-35), 10 (#22–#24, #43) |
| C26 | Эксплуатация/доки/гейты: `gen-proxy-rules` читает `allowCidr`, выбор устройства в деплое, `net-check -Json` exit code, пересчёт `SHA256SUMS`, статусы заглушек в доках, текст про DNS/шлюз, `gofmt`, мёртвые поля конфига, SCM-обёртка после проверки на Windows | 1 (доки), 6 (#19), 8 (§3.9), 9 (R9-07, R9-19, R9-37), 10 (#09, #31–#33, #40–#42, #44) |

## 3. Что не фиксим сейчас

| Пункт | Почему | Что делать |
|---|---|---|
| 1/B1 «первый запуск гарантированно падает» | **Не подтвердилось.** `bootstrapConfig` задаёт `cfg.Path`, а `EnsureToken()` внутри сохраняет конфиг через `saveLocked`. Тест bootstrap→Load проходит на `main`; добавленный в ветке 1 `cfg.Save` безвреден, но не чинит дефект | оставить тест как регрессию, исправить текст отчёта |
| 5/#13 «`/gst/remove` без hash сносит все GST-сессии» | **Не подтвердилось.** В TorrServer `master` (`3bae030e`, `server/gstreamer/handlers.go`) обработчик без `hash`/`id` возвращает 400. Верно обратное: вызов в `torrent/client.go` — no-op, сессии не закрываются (это и есть 6/#3) | чинить в C23: передавать hash либо убрать вызов |
| 5/#27 «long-poll рвётся из-за `WriteTimeout`» | **Не подтвердилось по влиянию:** в `api.Server` нет `WriteTimeout`/`ReadTimeout`; отсутствие `Unwrap` сейчас латентно | гигиена в C24, без приоритета |
| 8/§3.9 «открытый порт 53» | **Не подтвердилось:** DNS-слушателя нет ни в `cmd/`, ни в `internal/`; `DNS.Enabled=true` — только конфиг и статус `unknown` | решить продуктово (C26): выключить по умолчанию или явно писать «не реализовано»; текст инструкции убрать |
| 9/R9-06 «ручной адрес не применяется» в описанном сценарии | **Не воспроизвелось:** после `setServer(.20)` при сборке `.10` `server()` возвращает `.20`. Реальный узкий случай — после пересборки `.wgt` с другим хостом ручной адрес заменяется адресом сборки | продуктовое решение (C18): сохранять ручной адрес между пересборками или задокументировать приоритет |
| 5/#56 «догрузка субтитров не стартует никогда» | **Механизм неверен:** начальная загрузка вызывается явно (`subs.js:201`), таймер стартует после неё; ранний выход `tick()` на пустых cues не блокирует первичную загрузку | оставить только retry при пустом/неудачном первом ответе, если понадобится |
| Заглушки `501` (17 маршрутов) | Это заявленные будущие спринты, а не скрытая поломка | не выдавать за работающие: скрыть/пометить в UI и доках (C26) |
| SCM 1053, AVPlay, HDR/GPU, реальный TorrServer, PowerShell | Без стенда не проверяется | отдельный стенд-прогон до релиза |

## 4. Разногласия и открытые вопросы

1. **Приоритет C01.** Агент 7 и 8 ставят HIGH, агент 10 — P0 по последствиям (удаление `data/`). Принято: P0, потому что цена ошибки — потеря БД и постеров, а не только отказ потока.
2. **`/health` и `allowLanOnly`.** Агент 4 предлагает сначала проверять LAN, потом освобождать от токена. Агент 9 считает health без токена нормой; это не противоречит — речь о сетевом ограничении, а не о токене. Принято: LAN-проверка до исключения.
3. **Частичный `PUT /config`.** Агент 7 отметил, что панель сейчас шлёт только `files`, значит дефект латентный. Принято: чинить вместе с C11, но не выдавать за активную поломку.
4. **HLS resume.** Двойное смещение (6/#12) требует решения модели «абсолютное время на клиенте vs относительное у ffmpeg»; без ТВ менять нельзя. До стенда — только тесты и флаг.
5. **`maxConcurrent`.** Агент 5 считает поле мёртвым, агент 1 — что лимит должен быть на сессию, а не на имя. Принято: реализовать как глобальный семафор и убрать ключ по имени; после этого поле перестанет быть мёртвым.
6. **Ручной адрес сервера.** Нужно продуктовое решение: «сборка сильнее после пересборки» — сознательное поведение или дефект. До решения — только документация.
7. **Ложное срабатывание `tools/code-review/runner.py`.** Агент C12-security даёт «важное» на `internal/log/log_test.go:115`: тест **намеренно** передаёт `password`/`apiKey` в лог, чтобы проверить вырезание секретов. Это не утечка, а проверка `RedactText`; из-за него гейт возвращает 1. Правильно — исключить тестовые файлы с `*_test.go` из эвристики «секрет в логе» либо считать такие строки ожидаемыми.

## 5. Правила приёмки правок

- Один пункт Cxx — один PR (или один коммит в серии), без попутного рефакторинга.
- Каждый P0/P1 добавляет тест, **падающий на `main`**; тест входит в штатный `go test ./...` / Node-гейт, а не в разовую копию.
- Для HLS/GST — фикстура плейлиста от закреплённой версии TorrServer; версия бинарника фиксируется в отчёте, а не «текущий master».
- Для клиента — сценарий в существующем VM-харнессе (`test-tvlink`, `test-view-lifecycle`, `test-boot`), а не только ручная проверка.
- Поведение и документация меняются одним PR; расхождение docs↔code — блокер приёмки.
- Запреты `AGENTS.md` сохраняются: никакого захвата экрана и изменений маршрутизации/DNS на ТВ; новые зависимости не добавляются.
- Второй агент проверяет правку и оставляет вердикт в своём отчёте; при расхождении — контрдоказательство, а не «доверие».

## 6. Предлагаемое распределение (не назначение)

| Область | Кто уже владеет контекстом |
|---|---|
| API, auth, config, HTTP | 1, 4, 7, 9 |
| HLS/GST, ffmpeg, playback | 6, 10 |
| Store/SQLite, скан, fsmedia | 2, 5, 8 |
| Клиент ТВ, UI/UX | 5, 6, 9 |
| Деплой, PowerShell, гейты | 8, 9, 1 |
| Стенд Windows/Tizen/TorrServer | 6, 9, 10 |

Агент 3 отчёт не опубликовал; его зона не определена.

---

## 7. Статус выполнения (на 29.10.2026)

Ветка: `arena/26313f50-tv`. Ниже — что уже сделано и чем проверено: волна 0 (G01, C01, C02) и первые пункты волны 1 (C04, C05).

### G01 — приёмка исправлена ✅

| Что | Файлы |
|---|---|
| Статус агента `✅` только при отсутствии блокеров/важных и без внутреннего падения; `❌` при находках этого уровня | `tools/code-review/runner.py` (`agent_status`) |
| Код возврата 1 при блокерах/важных/сбое агента (раньше всегда 0) | `tools/code-review/runner.py` |
| Понятная ошибка «установите парсеры» вместо голого `ImportError` | `tools/code-review/lib.py`, `tools/check-gotests.py` |
| Объявлены версии парсеров для гейтов 2 и 13 | `tools/code-review/requirements.txt`, `tools/code-review/README.md`, `AGENTS.md` §3 |

Проверки (мутационные, во временных копиях):
- добавленный в клиент вызов несуществующего эндпоинта → `C08 ❌ блокеров/важных: 1`, код 1;
- прогон C02 без `tree_sitter` → `C02 ❌ блокеров/важных: 1`, код 1 (раньше было бы `✅`);
- штатный прогон с парсерами: 15 агентов, 11 замечаний уровня info, код 0; `tools/review/runner.py` — 12 агентов, 2 info, код 0.

### C01 — path traversal закрыт ✅

| Что | Файлы |
|---|---|
| Формат идентификатора (`s_` + строчные hex, 3–64 знака) | `internal/playback/playback.go` (`ValidSessionID`) |
| Проверка во всех `/play/{session}/*` и `/api/v1/hls/{session}/{file}` → 400 до работы с диском | `internal/api/h_media.go` |
| Каталог сессии строится только внутри `cacheDir`: `ValidSessionID` + `filepath.Rel` в `Start`, `Stop`, `File`, `MasterPlaylist` | `internal/hls/proxy.go` (`sessionDir`, `ErrInvalidSession`) |
| Поведение описано в контракте | `docs/08-api-spec.md` §5 |

Тесты в репозитории:
- `TestValidSessionID` — формат и отказы (`..`, `../../data`, `s_..`, верхний регистр, длина);
- `TestStopRejectsEscapingSession` — `Stop` с `..`/`../..` не удаляет данные рядом с кэшем, штатная сессия удаляется;
- `TestStartAndFileRejectInvalidSession` — `Start`/`File`/`MasterPlaylist` возвращают `ErrInvalidSession`;
- `TestPlayRoutesRejectTraversalSession` — сквозной сценарий через `ServeMux`: `POST /api/v1/play/..%2F../stop` → 400, `data/library.db` цел; неизвестная корректная сессия → 404.

Доказательство необходимости: тот же сквозной тест на исходном коммите `f0c6d07` падает — запрос `..%2F../stop` возвращает 204 и **удаляет `data/library.db`** во временном каталоге.

### C02 — добавление раздачи с ТВ исправлено ✅

| Что | Файлы |
|---|---|
| Тело запроса — только `{magnet, saveToDb}` | `client/js/api.js` (`torrentAdd`) |
| Контрактный гейт сверяет ключи тела с json-тегами серверного DTO и падает на лишнем поле | `client/tools/check-orc-api.py` |
| Мутационная проверка: возврат `savePath` → `ПРОБЛЕМА … DisallowUnknownFields даст 400`, код 1 | выполнено во временной копии |

### C04 — токен: атомарная ротация, гонки, fail-closed ✅

| Что | Файлы |
|---|---|
| Токен читается и меняется только под `authMu sync.RWMutex`: `Token()`, `SetToken()`, `NewToken()`, `AuthRequired() = !Disabled` | `internal/config/config.go` |
| Маршалинг конфига под `RLock` (раньше `SaveLocked` читал `cfg.Auth` без блокировки и мог сохранить токен, уже заменённый ротацией) | `internal/config/config.go` (`saveLocked`) |
| Ротация: новый токен готовится до `Begin`, публикуется `SetToken`, при ошибке записи на диск — откат к старому и 500 | `internal/api/h_admin.go` (`handleRotateToken`) |
| Пустой токен при включённой авторизации → `401 AUTH_FAILED` «токен не настроен на сервере», а не «авторизация выключена» | `internal/api/middleware.go` (`authMW`) |
| `AuthDisabled`/meta/схема/`AuthQuery`/`cmd/orc` используют synchronized-геттеры вместо прямого чтения `cfg.Auth` | `internal/api/h_service.go`, `internal/hls/proxy.go`, `cmd/orc/main.go`, `docs/08-api-spec.md` §1.1 |

Тесты: `TestRotateTokenRollsBackOnSaveError`, `TestRotateTokenSucceedsAndPersists`, `TestEmptyTokenFailsClosed`, `TestRotateTokenConcurrentAuth` (последний — под `-race`).

Доказательство: `TestEmptyTokenFailsClosed` на исходном коде получает 200 на `/api/v1/config` без токена при `Token=""` и `Disabled=false`.

### C05 — секреты в логах и ротация файлов ✅

| Что | Файлы |
|---|---|
| Редактирование записи выполняется ДО всех sink: файл, stderr и кольцо получают одну и ту же маскированную запись (раньше файл и stderr получали исходную) | `internal/log/log.go` (`teeHandler.Handle`, `redactRecord`) |
| Маскируются атрибуты по ключу, вложенные группы (раньше не обходились), а также секреты внутри URL и текста ошибок (`?token=…`, `password=…`) | `internal/log/log.go` (`Redact`, `RedactText`, `redactAttr`) |
| Смена суток проверяется на каждой записи (`ensureDay`), старые файлы чистятся при ротации, а не только в `New` | `internal/log/log.go` (`ensureDay`, `rotate`, `cleanupOld`) |
| Запись в файл идёт под `RLock`, ротация — под `Lock`: файл не закрывается под пишущей горутиной | `internal/log/log.go` (`mu sync.RWMutex`, `fileHandler`, `errHandler`) |

Тесты: `TestSecretsRedactedInFileAndRing` (пять видов секретов: атрибут, URL, текст ошибки, `With`, группа), `TestRedactTextKeepsHarmlessFields` (`monkey=`, `keyboard=`, отсутствие секретов), `TestRotationHappensOnWrite` (подмена часов, новый файл, старый файл цел, просроченный удалён).

Доказательство на исходном коде: в файл `logs/orc-*.log` попадают и `token`, и `?token=…` дословно; созданный после старта файл `orc-2000-01-01.log` не удаляется.

### C06 — ffmpeg: сессии, лимит, откат старта, ограниченный кэш ✅

| Что | Файлы |
|---|---|
| Ключ процесса — на сессию (`ffmpeg-<session>`): две сессии больше не упираются в «ffmpeg уже запущен» | `internal/hls/proxy.go` |
| Проверка ключа и регистрация процесса атомарны (резерв `starting` до `cmd.Start`); завершение удаляет только собственную запись | `internal/execx/execx.go` |
| Реальный лимит `ffmpeg.maxConcurrent`; повторный старт той же сессии — `ErrSessionRunning` (409 `SESSION_RUNNING`), превышение лимита — `ErrTooManyStreams` (503 `TOO_MANY_STREAMS`) | `internal/hls/proxy.go`, `internal/api/respond.go`, `docs/08-api-spec.md` §1.2 |
| Неуспешный старт останавливает процесс и чистит `procs/errs/starting`; завершившийся процесс снимает запись сам | `internal/hls/proxy.go` (`stopProc`, `watchProc`, `runningLocked`) |
| Кэш сегментов ограничен `hlsCacheSegments`: `-hls_list_size N` + `delete_segments`, вход читается с `-re`, EVENT-плейлист убран | `internal/hls/proxy.go` (`ffmpegArgs`), `docs/06-server-spec.md` §6.3, §6.6 |

Тесты: `TestStartIsAtomicPerKey` (30 параллельных `Start` — ровно один процесс), `TestFinishedProcessRemoved`, `TestTwoSessionsRunInParallel`, `TestSecondStartSameSessionRejected`, `TestMaxConcurrentIsEnforced`, `TestFailedStartStopsProcess`, `TestFFmpegArgsLimitSegmentCache`, `TestFinishedProcessIsForgotten`.

Доказательство на исходном коде: вторая сессия получает `execx: ffmpeg уже запущен`; после неуспешного старта процесс `ffmpeg` остаётся `running`; аргументы не содержат `-hls_list_size`/`delete_segments` и содержат `-hls_playlist_type event`.

### C07 — GST/HLS-прокси: вложенные пути, query, безопасное переписывание ✅

| Что | Файлы |
|---|---|
| Маршрут `GET /api/v1/hls/{session}/{file...}`: `seg/<n>.m4s`, `subs/<lang>.m3u8`, `init.mp4` больше не дают 404 | `internal/api/server.go`, `internal/api/h_media.go` |
| `NormalizeFileName`: только относительный путь внутри сессии; `..`, `/…`, `\`, `\x00` и слишком длинные имена → `ErrInvalidFileName` (400) до файловой системы | `internal/hls/proxy.go`, `internal/api/respond.go` |
| Query upstream сохраняется, собственный `token` вырезается, для плейлистов добавляется `index=<fileId>` | `internal/hls/proxy.go` (`FileRequest`, `withUpstreamQuery`) |
| Переписывание плейлиста: относительные ссылки с учётом каталога плейлиста, `/gst/<hash>/…` → локальный путь, прочие абсолютные адреса без токена (+warn в лог) | `internal/hls/proxy.go` (`rewritePlaylist`, `playlistURI`, `gstTail`, `joinURI`, `rewriteAttrURIs`) |
| Поведение зафиксировано в контрактах | `docs/08-api-spec.md` §5, `docs/06-server-spec.md` §6.2 |

Тесты: `TestHLSRouteServesNestedSegment` (200 на `seg/1.m4s`, 400 на `..%2F..%2Fdata`), `TestFileRequestAllowsNestedSegment`, `TestFileRequestKeepsUpstreamQueryWithoutToken`, `TestNormalizeFileNameRejectsEscapes`, `TestRewritePlaylistURIs`, `TestFileRequestLocalNested`.

Доказательство на исходном коде: маршрут с одним `{file}` отдаёт 404 на `seg/1.m4s`; `File` отклоняет вложенное имя; upstream-запрос теряет `<index>`; `#EXT-X-KEY:URI="https://example.invalid/key"` получает `?token=abc`.

### C08 — SQLite backup: согласованный снимок, только при миграции, атомарный архив ✅

| Что | Файлы |
|---|---|
| Бэкап только когда существующая база требует миграции (версия схемы < `SchemaVersion`) | `internal/store/store.go` (`schemaVersion`, `Open`) |
| Снимок через `VACUUM INTO` на открытом соединении: подтверждённые записи из `-wal` попадают в копию | `internal/store/store.go` (`backup`) |
| Копия пишется во временный файл, проверяется и атомарно переименовывается; хранится не больше 5 | `internal/store/store.go` (`backup`, `pruneBackups`) |
| `backup.ps1`: снимок БД через `bin\sqlite3.exe … VACUUM INTO`; архив собирается в `*.tmp`, проверяется и заменяет прошлый только после успеха | `tools/backup.ps1` |
| Контракт и мануал обновлены | `docs/06-server-spec.md` §4, `docs/10-operations-manual.md` §7 |

Тесты: `TestBackupCapturesWALData` (запись при живом WAL есть в копии), `TestNoBackupWithoutMigration` (три повторных старта не создают копий), `TestBackupBeforeMigration` (сброс версии → одна копия и применённая миграция), `TestBackupPrunesOldCopies` (7 бэкапов → 5).

Проверка с настоящим SQLite: во временной копии драйвер заменён на `github.com/mattn/go-sqlite3` (в песочнице `modernc.org/sqlite` — заглушка, без драйвера тесты пропускаются); `go test ./...` — только три известных фейла C35.

Доказательство на исходном коде: в `.bak` нет даже таблицы (`no such table: setting` — схема была в WAL); на обычном старте создаётся новая копия.

### C09 — скан: mtime с долями, обогащение не затирается, MarkMissing ✅

| Что | Файлы |
|---|---|
| `mtime` хранится и сравнивается с наносекундами (`RFC3339Nano`), старые записи читаются | `internal/store/repos.go` (`iso`, `parseISO`) |
| Upsert `media_item` не затирает `orig_title`, `tmdb_id`, `imdb_id`, `overview`, `poster_local`, `backdrop_local`, `duration_sec`, `rating`, `genres_json` пустыми значениями | `internal/store/repos.go` (`upsertItemSQL`) |
| Upsert `media_source` не затирает `vcodec`, `acodec`, `width`, `height`, `bitrate_kbps`, `audio_tracks_json`, `sub_tracks_json`, `hdr` | `internal/store/repos.go` (`upsertSourceSQL`) |
| После успешного прохода по корню вызывается `MarkMissing`; файлы вне обойдённых корней и исключённые глобами не трогаются; результат содержит `missing` | `internal/fsmedia/scan.go` (`seen`, `okRoots`, `markMissing`, `underAnyRoot`), `internal/api/h_media.go`, `docs/06`, `docs/08` |

Тесты: `TestScanIncrementalUsesFullMtime`, `TestScanKeepsEnrichedFields` (поля item и источника), `TestScanMarksMissingFiles`, `TestScanDoesNotMarkOutsideRoots`; прогон с настоящим SQLite (во временной копии `mattn/go-sqlite3`), в песочнице без драйвера — skip.

Доказательство на исходном коде: неизменённый файл с долями секунды даёт `unchanged=0, sources=1`; `full`-скан обнуляет `overview`/`duration_sec` и `vcodec`/`width`; удалённый файл остаётся в «Главной».

### C10 — прогресс: нулевая позиция не затирает, индекс, ретенция, закрытие при reap ✅

| Что | Файлы |
|---|---|
| `SaveProgress` не затирает позицию и длительность нулём | `internal/store/repos.go` |
| «Сиротская» запись создаётся атомарно (`INSERT … SELECT … WHERE NOT EXISTS`) | `internal/store/repos.go` |
| Индекс `idx_playback_session` по `session` (запросы прогресса/сессии) | `internal/store/schema.sql` |
| `housekeeping` закрывает запись прогресса при reap сессии | `cmd/orc/main.go` |
| Ретенция: раз в 6 часов удаляются сироты старше 30 дней; история просмотров остаётся | `internal/store/repos.go` (`PruneOrphans`), `cmd/orc/main.go` |

Тесты: `TestSaveProgressDoesNotZeroPosition`, `TestSaveProgressCreatesSingleOrphan`, `TestPlaybackHasSessionIndex` (EXPLAIN QUERY PLAN), `TestFinishClosesSession`, `TestPruneOrphans` — на настоящем SQLite.

Уточнение по итогам проверки: «поток сирот на каждый `/progress`» **не подтвердился** — вставка создаёт строку, и последующие `UPDATE` её находят (5 последовательных и 20 параллельных вызовов дают одну запись и на исходном коде). Доказаны: обнуление позиции нулём и отсутствие индекса (`SCAN playback`).

### C03 — roots проверяются перед открытием источника, сессии отзываются ✅

| Что | Файлы |
|---|---|
| `/play` по `source.type=file` проверяет `Files.Allowed(src.Path)` до `Resolver.PlanFile` и запуска ffmpeg — общий барьер для direct/remux/transcode | `internal/api/h_media.go` |
| `Allowed` раскрывает symlink/junction и сравнивает с текущими корнями (существующая двухступенчатая проверка) | `internal/fsmedia/fsmedia.go` |
| При изменении `files.roots` затронутые сессии останавливаются: `HLS.Stop`, `Registry.Remove`, закрытие прогресса | `internal/api/h_service.go` (`revokeSessionsOutsideRoots`) |

Тесты: `TestPlayFileOutsideRootsRejected` (400, ни одной сессии), `TestRevokeSessionsOutsideRoots`.

Доказательство на исходном коде: `/play` отвечает 200 `mode=direct` и создаёт сессию для файла вне текущих roots.

### C11 — конфиг: частичный merge, валидация до записи, откат при ошибке ✅

| Что | Файлы |
|---|---|
| Частичное обновление `playback` (`playTimeoutSec`, `hlsCacheSegments` не обнуляются) и `log` (`dir`, `keepDays`) | `internal/api/h_service.go` |
| Полный `cfg.Validate()` до записи; при 400/500 — откат `Files/Playback/Log` в памяти | `internal/api/h_service.go` |
| `SetRoots`, отзыв сессий и `Resolver.SetProfile` — только после успешной записи | `internal/api/h_service.go`, `cmd/orc` |
| `Validate()` проверяет диапазоны `hlsPort` и `filesPort` (1..65535) | `internal/config/config.go` |

Тесты: `TestConfigPutPlaybackPartialMerge`, `TestConfigPutSaveErrorKeepsRuntime`, `TestConfigPutValidatesBeforeSave`, `TestValidatePortRanges`.

Доказательство на исходном коде: частичный PUT даёт `PlayTimeoutSec=0, HLSCacheSegments=0`; после 500 в памяти остаются новые корни; `hlsPort=0`/`filesPort=70000`/`hlsPort=-1` проходят `Validate()`.

### C16 — health: down/503 для остановленного мотора, degraded для остальных, LAN-only ✅

| Что | Файлы |
|---|---|
| `errors.Is(err, torrent.ErrNotRunning)` → `down` + **503**; прочие ошибки → `degraded` + 200 | `internal/api/h_service.go` |
| Текст ошибки мотора в `torrserverError` (без секретов) | `internal/api/dto.go` |
| `auth.allowLanOnly` распространён на `/health`: внешний адрес → 401 до обращения к мотору | `internal/api/middleware.go` |
| Контракт обновлён | `docs/08-api-spec.md` §1.2 |

Тесты: `TestHealthDownWhenTorrServerStopped`, `TestHealthDegradedOnOtherError`, `TestHealthRejectsExternalAddressWithLanOnly` (через полную цепочку мидлварей).

Доказательство на исходном коде: `ErrNotRunning` → 200 `degraded`; внешний адрес → 200.

### C15 — короткий HLS: завершённый плейлист с одним сегментом считается готовым ✅

| Что | Файлы |
|---|---|
| `waitSegments` принимает `n > 0` + `#EXT-X-ENDLIST` в `master.m3u8` | `internal/hls/proxy.go` (`playlistComplete`) |
| Незавершённый плейлист без ENDLIST и пустой каталог по-прежнему `ErrSegmentNotReady` | `internal/hls/proxy.go` |
| Контракт обновлён | `docs/06-server-spec.md` §6, п. 6 |

Тесты: `TestWaitSegmentsAcceptsCompleteShortPlaylist`, `TestWaitSegmentsStillWaitsWithoutEndlist`, `TestWaitSegmentsEmptyDir`.

Доказательство на исходном коде: клип с одним сегментом и ENDLIST даёт `ErrSegmentNotReady` по таймауту.

### C19 — пульт/браузер ТВ: allowlist схем, валидация appId, явный предел нажатий ✅

**Уточнение при верификации:** пункт про `times` в исходной формулировке был неверным — в `tvctl.Key` уже стоял клэмп до 20. `javascript:`/`data:` также отвергались (префикс `http://` ломал разбор). Подтверждены запуском три реальных дефекта: `file:`-схема, `appId` с `..`, отсутствие паузы между удержаниями.

| Что | Файлы |
|---|---|
| Только `http`/`https`; адрес без схемы (`host:port/путь`) дополняется до `http://`; пустой, >2048, управляющие символы → `400` | `internal/tvctl/tvctl.go` (`NormalizeBrowserURL`, `hasExplicitScheme`) |
| `appId` проверяется до запроса (`..`, `/`, `?`, `#`, `%`, обратная косая черта, управляющие, >128) + `url.PathEscape` в пути REST | `internal/tvctl/tvctl.go` (`NormalizeAppID`, `LaunchApp`) |
| `times > MaxKeyTimes (20)` и `times < 0` → `400`, а не молчаливое урезание | `internal/api/h_tv.go`, `internal/tvctl/tvctl.go` (`ClampKeyTimes`) |
| Пауза `KeyGap` и между удержаниями (раньше — только между кликами) | `internal/tvctl/tvctl.go` (`KeyCtx`, `sleepCtx`) |
| Запрос с удержаниями, не влезающий в 15-секундный контекст, → `400` | `internal/api/h_tv.go` |
| Контракт обновлён | `docs/08-api-spec.md` §12 |

Тесты: `TestNormalizeBrowserURL`, `TestNormalizeAppID`, `TestClampKeyTimes` (`internal/tvctl/tvctl_test.go`), `TestTVRemoteBrowserRejectsForeignSchemes`, `TestTVRemoteAppRejectsPathInAppID`, `TestTVRemoteKeyRejectsTooManyTimes` (`internal/api/tv_remote_test.go`).

Доказательство на исходном коде (`366d162`): `file:///etc/passwd` доходит до ТВ, `../../admin` попадает в URL `POST /api/v2/applications/../../admin`, `times=100000` и `times=-3` принимаются без ошибки.

### C20 — jobs: остановка менеджера без паники, отмена очереди, предел карты задач ✅

| Что | Файлы |
|---|---|
| `Submit` после `Stop` не паникует: флаг `stopped` под `mu`, задача помечается `failed` с причиной, id возвращается клиенту | `internal/jobs/jobs.go` |
| `Stop` идемпотентен (`sync.Once`), контекст отменяется, очередь закрывается один раз | `internal/jobs/jobs.go` |
| Задача, оставшаяся в очереди к моменту `Stop`, не выполняется: воркер видит отменённый контекст и ставит `cancelled` | `internal/jobs/jobs.go` (`finishCancelled`) |
| Карта задач ограничена `maxFinished = 200`; самые старые завершённые вытесняются, незавершённые не трогаются | `internal/jobs/jobs.go` (`pruneLocked`) |

Тесты: `TestSubmitAfterStopDoesNotPanic`, `TestQueuedTaskCancelledOnStop`, `TestFinishedTasksArePruned`.

Доказательство на исходном коде: паника `send on closed channel`; задача из очереди выполнилась после `Stop`; в памяти 600 задач при пределе 200.

### C22 — wsx: маска до payload, пределы сообщения и управляющих кадров ✅

| Что | Файлы |
|---|---|
| Серверный кадр с маской — явная ошибка RFC 6455 §5.1 до чтения payload (раньше разбор сдвигался на 4 байта) | `internal/wsx/wsx.go` |
| `maxMessage` (16 МиБ) для суммарного фрагментированного сообщения | `internal/wsx/wsx.go` |
| Управляющие кадры ≤ 125 байт и без фрагментации (§5.5) | `internal/wsx/wsx.go` |
| Тесты на настоящем TCP-сервере (пакет был без тестов, P-05) | `internal/wsx/wsx_test.go` |

Тесты: `TestConnRoundTrip`, `TestMaskedServerFrameRejected`, `TestFragmentedMessageLimit`, `TestFragmentedMessageAssembled`, `TestPingAnsweredWithPong`, `TestOversizedControlFrameRejected`.

Доказательство на исходном коде: masked-кадр даёт мусор вместо ошибки, сообщение 16 777 217 байт принимается, размер управляющего кадра не проверяется.

### C17 — Store: одна запись на фильм, валидный JSON ошибок, 128-битные ID, политика Finish, `*time.Time` ✅

| Что | Файлы |
|---|---|
| `Continue` — оконная функция `ROW_NUMBER() PARTITION BY media_item_id ORDER BY started_at DESC, id DESC` (детерминированный tie-breaker) | `internal/store/repos.go` |
| `AddError` собирает запись через `encoding/json` (валидно при кавычках/переводах строк/управляющих символах) | `internal/store/repos.go` |
| `NewID` — 128 бит вместо 32 | `internal/store/store.go` |
| Повторный `Finish` уточняет позицию и дропы, `ended_at` пишется один раз | `internal/store/repos.go` |
| `Playback.EndedAt` — `*time.Time`; у открытой сессии `endedAt` в JSON отсутствует | `internal/store/models.go`, `internal/api/h_library.go` |

Тесты: `TestContinueOneRowPerItemOnEqualTimestamps`, `TestAddErrorEscapesJSON`, `TestFinishIsIdempotentButUpdatesPosition`, `TestOpenSessionHasNilEndedAt`, `TestNewIDHas128BitsAndIsUnique`, `TestLibraryItemOmitsEndedAtForOpenSession`, `TestLibraryItemKeepsEndedAtForClosedSession`.

Доказательство на исходном коде: дубль в «Продолжить», невалидный `errors_json` на `\x01`, 8 hex-символов в ID, позиция 0 после повторного `Finish`, `endedAt":"0001-01-01…"` в JSON.

### C12 — TVLink/сессии: эпоха сервера, int64 `since`, дедупликация, закрытие старой сессии ✅

| Что | Файлы |
|---|---|
| `Hub.epoch` (метка запуска orc) + `Hub.Seq()`; ответ long-poll `{commands, seq, head, epoch}` | `internal/tvlink/tvlink.go`, `internal/api/h_tv.go` |
| `since` — 64-битный: не число/дробь/отрицательное → `400 BAD_REQUEST` (раньше `queryInt` обрезал >1 000 000 до 0) | `internal/api/respond.go` |
| `seq` = последняя отданная команда, `head` — голова очереди: команда, пришедшая между снимком и ответом, не теряется | `internal/api/h_tv.go` |
| Клиент: поколение канала `runGen`, проверка `running`/`accepting` перед применением, сброс `since` при смене `epoch`, пропуск команд с `seq ≤ since` | `client/js/tvlink.js` |
| Новая сессия только после закрытия старой: `start()` → `close('switch')` (позиция → `/stop` → новый `/play`) | `client/js/player.js` |
| Контракт | `docs/08-api-spec.md` §12, `docs/07-client-spec.md` §7 |

Тесты (Go): `TestTVCommandsKeepsLargeSince`, `TestTVCommandsRejectsNonNumericSince`, `TestTVCommandsAcceptsLargeSince`, `TestTVCommandsReturnsEpochAndHead`, `TestTVCommandsSeqIsLastDelivered`.
Тесты (Node): `client/tools/test-tvlink.js` — сценарии `dedupBySeq`, `epochReset`, `latePollAfterStop`, `latePollAfterDisable` (всего 17); `client/tools/test-player-lifecycle.js` — проверка смены источника (16).

Доказательство на исходном коде: `since=1000001` → пустая выдача после обрезки в 0 и повтор команд; дубли применялись дважды; после рестарта сервера курсор не сбрасывался; поздний long-poll выполнял команду после `stop()`; при смене источника `/stop` старой сессии не отправлялся.

### C13 — жизненный цикл AVPlay: поколение запуска, поздние callbacks, seek на паузе ✅

| Что | Файлы |
|---|---|
| `playGen`: увеличивается на `start`/`stop`/`switch_mode`; все продолжения сверяются с поколением | `client/js/player.js` |
| Поздний ответ `/play` после `stop()` не открывает поток, а его сессия закрывается через `/stop` | `client/js/player.js` |
| Поздний `prepareAsync`/`onerror`/`onstreamcompleted` устаревшего поколения игнорируются | `client/js/player.js` (`stale()`) |
| Повтор `/play` в `playWithReadyRetry` отменяется по поколению | `client/js/player.js` |
| `seek` на паузе сохраняет паузу (`wasPaused` до `buffering`) | `client/js/player.js` |
| Контракт | `docs/07-client-spec.md` §7 |

Тесты: `client/tools/test-player-lifecycle.js` — 16 проверок (поздний `/play`, поздний `prepareAsync`, смена источника, seek на паузе).

Доказательство на исходном коде: 7 проверок падают — поздний `/play` открывает поток и подменяет сессию, `/stop` не отправлен, состояние уходит в `preparing`/`playing`, `seek` на паузе переводит поток в `playing`.

**Что осталось открытым (вне C13):** серверный `reap` закрывает сессию в `Registry`, но не вызывает `Playback.Finish` — запись истории остаётся без `ended_at` (часть #16).

### C14 — resolver: все ограничения сразу, транскод с бюджетом и тонемапом ✅ (закрыта resolver-часть)

| Что | Файлы |
|---|---|
| Нет ранних `return`: кодек, контейнер, звук, битрейт и HDR собираются вместе, режим — самый строгий | `internal/playback/playback.go` (`planFile`, `want`/`modeRank`) |
| Неизвестный ТВ кодек (AV1/VP9/MPEG-4) → `transcode`, а не `ErrUnsupported` | `internal/playback/playback.go` |
| Контейнер вне `containers` при знакомом кодеке → `remux` (`ContainerSupported`) | `internal/config/tvprofile.go`, `internal/playback/playback.go` |
| Бюджет: `bitrate × 115 > budget × 100` (запас 15 %, без целочисленного деления) | `internal/playback/playback.go` |
| Ограничения транскода в плане: `MaxBitrateKbps`, `MaxHeight=1080`, `HDRToSDR`; ставятся и после lift | `internal/playback/playback.go` (`applyTranscodeLimits`) |
| ffmpeg: `-maxrate`/`-bufsize`, `scale=-2:'min(ih,1080)'`, цепочка `zscale`+`tonemap`, качество под энкодер (`-crf`/`-cq`/`-global_quality`) | `internal/hls/proxy.go` (`ffmpegArgs`, `transcodeFilters`, `qualityArgs`) |
| HDR из ffprobe: `color_transfer` → `hdr10`/`hlg` в `FileInfo` и в `MediaSource` | `internal/torrent/client.go`, `internal/playback/playback.go` (`PlanTorrent`) |
| Ограничения копируются в сессию | `internal/api/h_media.go` |
| Контракт и обоснования | `docs/06-server-spec.md` §5.2, §6 |

Тесты: `TestPlanFileHevcAviHdrHighBitrateTranscodes` (сценарий находок #11–#12), `TestPlanFileHevcAviWithinBudgetRemuxes`, `TestPlanFileUnsupportedCodecTranscodes`, `TestPlanFileHdrConfirmedStaysDirect`, `TestPlanFileBitrateBoundary`, `TestPlanFileH264InUnknownContainerRemuxes`, `TestLiftedTranscodeGetsLimits`, `TestTranscodeAppliesBitrateBudget`, `TestTranscodeWithoutBudgetHasNoRateFlags`, `TestTranscodeToneMapsHDRToSDR`, `TestTranscodeAppliesMaxHeight`, `TestQualityArgsPerEncoder`, `TestProbeFileDetectsHDR`, `TestProbeFileSDRHasNoHDR`, `TestHDRFromTransfer`.

Доказательство на исходном коде: `remux` вместо `transcode` (HEVC/AVI+HDR10+100 Мбит), ошибка `формат не поддерживается` на AV1, `direct` для H.264/AVI, `direct` для 54 783 кбит/с при бюджете 63 000; в `proxy.go` исходной версии нет `-maxrate`/`tonemap`.

**Ограничение проверки:** ffmpeg в песочнице отсутствует — проверены только аргументы и решения резолвера; живой HDR10-образец и железо ТВ не задействованы. Для локальных файлов поле `hdr` никем не заполняется (сканер без ffprobe) — HDR-детект работает для торрентов, остальное остаётся в #16.

**Что из C14 осталось открытым:** #29 — выбранное в настройках клиента качество («до 1080p», «экономия») по-прежнему не передаётся в `/play` и на сервер не влияет; #16 — duration/прогресс (Resolver получает нулевую длительность локального файла). Оба пункта требуют контракта с клиентом и не входят в эту правку.

### C35 — три известных падения `go test` устранены ✅

| Что | Файлы |
|---|---|
| `hashID` нормализует `\\` → `/` и регистр на любой платформе: Windows-путь и POSIX-путь дают один id | `internal/fsmedia/scan.go` |
| `ParseName` берёт последний элемент пути по обоим разделителям | `internal/fsmedia/scan.go` |
| `extOf` считает расширение только от имени файла и не путает `.hidden`/`dir.d/file` с расширением | `internal/playback/playback.go` |

Итог: `go test ./...` и `go test -race ./...` проходят полностью (прогон в копии с настоящим SQLite, песочница без `modernc.org/sqlite` собирает через заглушку).

### Прогоны после правок

| Проверка | Результат |
|---|---|
| `go vet ./...` | успешно |
| `go test -count=1 ./...` в копии с настоящим SQLite (`mattn/go-sqlite3`, CGO, модуль взят через `GOPROXY=direct`) | все 13 пакетов с тестами проходят, включая ранее падавшие `TestIDsAreStableAndCaseInsensitive`, `TestParseName`, `TestExtOf` (C35) |
| `go test -count=1 -race ./...` (та же копия) | все пакеты успешно |
| ES5-гейт и Node-харнессы (8 файлов) | успешно: `test-tvlink` 17 сценариев, `test-player-lifecycle` 16 проверок, остальные без изменений |
| Python-гейты 1–8: `check-plan`, `check-ui`, `check-no-network-mutation`, `check-gotests`, `check-orc-api`, `check-tvlink-contract`, `check-sprint8-dod` | rc=0 |
| `tools/review/runner.py`, `tools/code-review/runner.py` | 0 блокеров/важных/мелких, только info |

**Честное ограничение:** `go test ./...` и `-race` прогнаны в копии репозитория, где драйвер `modernc.org/sqlite` заменён на `mattn/go-sqlite3` (CGO) — чистый `modernc` из песочницы не скачивается. Замена живёт только в `/tmp`, в коммит не входит; SQL-диалект и pragma-строки при замене правились, поэтому поведение именно `modernc` не проверялось. Windows-служба, PowerShell, Tizen/AVPlay, настоящий TorrServer и ffmpeg не запускались.

### Что дальше

Волна 1 закрыта (C03–C10). Волна 2 закрыта по C11, C12, C13, C14 (resolver-часть), C15 и C16; из волны 3 закрыты C17, C19, C20 и C22. Открытыми из C14 остаются #29 (качество из UI в `/play`) и клиентско-серверный #16 (duration/`finished` при reap). Каждый пункт — отдельный коммит с тестом, падающим на исходном коде, и повторным прогоном гейтов.
