# API v1 — полный контракт (orc ⇄ ТВ-клиент)


**Статус:** контракт v1 (прошёл независимое ревью); изменения — через версионирование (см. §10).
**Базовый URL:** `http://<IP ПК>:8000` (LAN). **Формат:** JSON (UTF-8), кроме потоков/плейлистов/субтитров.
**Версия:** пути `/api/v1/...`; при несовместимых изменениях — `/api/v2/...` и обе версии живут параллельно, пока клиенты на ТВ не обновятся (ADR-9 позволяет обновлять бандл без переустановки, но совместимость всё равно держим).

---

## 0. Карта портов и эндпоинтов

| Порт | Кто слушает | Что обслуживает |
|---|---|---|
| **8000** | orc (API) | всё `/api/v1/...` (JSON), веб-морда `/`, клиентский бандл `/client/*` |
| **8001** | orc (потоки) | `/api/v1/hls/{session}/…` (манифест и сегменты), `/api/v1/subs/…vtt` |
| **8002** | orc (файлы) | `/api/v1/file/{id}` — Range-отдача локальных файлов |
| 53 (UDP+TCP) | orc (DNS) | DNS для ТВ (не HTTP) |
| 8090 | TorrServer | только loopback, наружу не выходит |
| 26101 | ТВ (sdb) | установка/запуск приложения через Tizen Studio (`tizen install/run`) — участвует только в развёртывании |
| 8080 | тестовый HTTP-сервер | только Sprint 0 (замер скорости, T-2); в проде не используется |

## 1. Общие правила

### 1.1 Авторизация
```
Authorization: Bearer <token>
```
* Токен — 32+ hex-символа, генерируется при первом старте orc, хранится в `config/orc.config.json` (поле `auth.token`), вводится один раз в настройках приложения на ТВ (`Settings → Сервер → Токен`).
* Все эндпоинты кроме `GET /api/v1/health` требуют токен.
* Второе исключение — `POST /api/v1/client-log` (журнал клиента ТВ, §8.2): клиент
  присылает причину падения ДО того, как человек ввёл или исправил токен, иначе
  сообщение «неверный токен» никогда не доедет до ПК. Компенсация: тело ≤16 КиБ,
  ≤30 сообщений в минуту с одного адреса, запись только в журнал и кольцевой
  буфер (50 записей), чтение журнала — по токену.
* Неверный токен → `401 AUTH_FAILED`.
* Пустой `auth.token` при `auth.disabled = false` — это «токен не настроен», и сервер
  отвечает `401 AUTH_FAILED` (fail closed), а не пускает без проверки. `auth.disabled = true`
  выключает проверку явно.
* `POST /api/v1/auth/token/rotate` готовит новый токен целиком и публикует его только вместе
  с успешной записью конфига: при ошибке записи остаётся прежний токен, а клиенту уходит
  `500`. Окна, в котором API доступен без токена, нет.
* Медиа-URL (`/api/v1/hls/*`, `/api/v1/subs/*`, `/api/v1/art/*`, `/api/v1/file/*`) принимают токен
  в query: `?token=<token>`. Причина — AVPlay и WebView не умеют отдавать заголовки для `open()`/`<img>`.
  Ответ `/play` уже содержит готовые ссылки с токеном (и переписанный плейлист тоже), клиенту
  достаточно их открыть. Для остальных эндпоинтов токен **только** в `Authorization` — иначе он
  утекал бы в историю браузера и `Referer`.

### 1.2 Ошибки
```json
{ "error": { "code": "TV_UNSUPPORTED_CODEC", "message": "MKV/VP9 не поддерживается", "details": { "vcodec": "vp9" } } }
```
| HTTP | `code` | Когда |
|---|---|---|
| 400 | `BAD_REQUEST` | некорректные параметры |
| 401 | `AUTH_FAILED` | нет/неверный токен |
| 404 | `NOT_FOUND` | нет объекта (media/torrent/session) |
| 409 | `CONFLICT` | раздача уже добавлена; файл занят; лимит вкладок `browser.maxTabs` исчерпан |
| 409 | `DRM_PROTECTED` | сервис защищён DRM, используйте приложение ТВ |
| 409 | `TV_UNSUPPORTED_CODEC` | кодек/контейнер не поддержан ТВ и не подлежит ремуксу |
| 409 | `BITRATE_TOO_HIGH` | битрейт выше бюджета канала и транскод недоступен |
| 409 | `SESSION_RUNNING` | ffmpeg этой сессии уже запущен (повторный `/play` до `/stop`) |
| 424 | `SOURCE_NOT_READY` | нет пиров/первых секунд у торрента (UI: «подготовка…») |
| 424 | `TORRENT_NO_PIECES` | куски недоступны (нет сидов) |
| 500 | `INTERNAL` | ошибка сервера (см. логи). `message` — одна понятная фраза, техническая причина — в `details.reason` |
| 501 | `FORWARDING_DISABLED_BY_POLICY` | изменение IP-форвардинга ОС отклонено политикой проекта (`docs/13`, ADR-19) |
| 503 | `NET_RULE_BLOCKED` | правило сети заблокировало запрос |
| 503 | `UPSTREAM_DOWN` | TorrServer/ядро/ffmpeg не запущены. `message` — «TorrServer не запущен на ПК…», `details.hint` — что нажать |
| 503 | `TOO_MANY_STREAMS` | достигнут `ffmpeg.maxConcurrent` (по умолчанию 2); освободить слот — `/play/{session}/stop` |

### 1.3 Идемпотентность и таймауты
* `GET`/`DELETE` — идемпотентны; `POST /play` можно вызывать повторно при сбое (orc вернёт ту же/новую сессию по `Retry-After`).
* Таймауты клиента: JSON-запросы — 10 с; `/play` — 30 с (сервер может ждать первых кусков); плейлисты — 15 с.
* Долгие операции (`library/scan`, `torrents/{hash}/preload`) возвращают `jobId` и опрашиваются `GET /api/v1/jobs/{id}`.
* Результат `library/scan` содержит `files`, `dirs`, `skipped`, `unchanged`, `items`, `sources`, `missing`
  (сколько источников помечено отсутствующими), `roots`, `warnings`, `mode`.

---

## 2. Служебные

### `GET /api/v1/health` — без токена
```json
{ "orc":"ok", "torrserver":"ok", "core":"ok", "dns":"ok", "browser":"ok", "ffmpeg":"ok", "version":"1.0.0",
  "services": {
    "torrserver": {"state":"ok"},
    "core":       {"state":"ok"},
    "dns":        {"state":"ok"},
    "browser":    {"state":"degraded", "reason":"исполняемый файл Chrome/Edge не найден — онлайн-источники недоступны", "restarts":1},
    "ffmpeg":     {"state":"ok"}
  },
  "memory": { "allocBytes": 18432000, "sysBytes": 35651584, "soak30m": "runtime" },
  "net": { "link_mbps": 94, "forwarding": "enabled", "lan_if": "Ethernet" },
  "uptime_sec": 12834 }
```
Значения `"ok" | "degraded" | "down" | "disabled" | "unknown"`. Клиент показывает красный/жёлтый/зелёный индикатор на экране «Настройки → Диагностика».
* `down` — TorrServer не отвечает на своём порту (`ErrNotRunning`), HTTP-код ответа **503**;
* `degraded` — служба ответила ошибкой или недоступен бинарник (`ffmpeg`/`browser`), orc продолжает работу, код **200**, а точная причина передаётся в `services[name].reason` и профильных полях `*Error` (без секретов);
* фоновый `Watchdog` (`internal/jobs/watchdog.go`, `internal/browser/launch.go`) перезапускает упавшие управляемые службы с экспоненциальным backoff и публикует счётчик `restarts` / `lastRestartAt` в `services`;
* `memory.soak30m` возвращает `"runtime"` — отсутствие роста памяти за 30 минут подтверждается на физическом стенде;
* при `auth.allowLanOnly=true` запрос из внешней сети получает **401 `AUTH_FAILED`** — health не является публичным пробником.

### `GET /api/v1/tv-profile`
```json
{ "model": "Samsung UE49MU6100", "tizen": "3.0", "maxLinkMbps": 90,
  "containers": ["mkv","mp4","ts"], "video": {"h264":true,"hevc":true,"hdr10":"unknown","maxBitrateMbps":63},
  "audio": {"aac":true,"ac3":true,"eac3":true,"dts":"unknown","transcode":["dts","truehd","flac"]},
  "hls": {"preferred":"ts","segmentSec":4,"keyframeAligned":true},
  "subtitles": {"mode":"overlay"}, "network": {"gatewayMode":"pc","dnsMode":"pc"} }
```
Профиль создаётся по итогам Sprint 0 (`04-hardware-verification.md`) и правится в веб-морде без пересборки клиента.

### `GET /api/v1/jobs/{id}`
```json
{ "id":"j_12", "kind":"library_scan", "state":"running", "progress":0.42, "message":"Сканирую D:\\Movies", "result":null }
```
`state`: `queued|running|done|failed|cancelled`.

---

## 3. Каталог и библиотека

### `GET /api/v1/home?limit=20` — «Главная / Что посмотреть» клиента (реализовано)
```json
{ "limit": 20,
  "sections": [
    { "id":"continue", "title":"Продолжить", "items":[
        { "id":"m_3f2a1b0c9d8e","mediaItemId":"m_3f2a1b0c9d8e","title":"Дюна","poster":"dune.jpg","year":2021,
          "kind":"file","sourceId":"f_77aa10cc3b21","playable":true,
          "source":{"type":"file","id":"f_77aa10cc3b21"},
          "path":"D:\\Movies\\Дюна.2021.mkv","progress":0.34,
          "positionSec":3120,"durationSec":9180,"badge":"52:00" } ] },
    { "id":"torrents", "title":"Раздачи", "items":[
        { "id":"9f8a…","hash":"9f8a…","kind":"torrent","title":"Dune.2021.2160p","poster":"",
          "source":{"type":"torrent","hash":"9f8a…","fileId":0},"progress":0.12,"badge":"12 %" } ] },
    { "id":"files",    "title":"Файлы на ПК", "items":[ ] },
    { "id":"online",   "title":"Онлайн", "items":[ ] }
  ],
  "continue":[ … ], "torrents":[ … ], "files":[], "online":[],
  "status": {
    "torrserver":"degraded", "fileRoots":[], "sources":0, "catalog":false,
    "hints":["TorrServer не запущен на ПК — раздачи недоступны (запустите службу torrserver)",
             "не заданы папки с фильмами: веб-морда → «Файлы» → папки (files.roots)"]
  }
}
```
Параметр `limit` задаёт лимит элементов на каждую из четырёх канонических секций (`continue`, `torrents`, `files`, `online`; по умолчанию `20`, границы `1..100`). Пустые секции возвращаются пустым срезом `[]` и не ломают морду или ТВ-клиент. Каждый элемент несёт единую форму (`id`, `title`, `poster`, `progress`, `source`) и совместимые поля `kind`: `file` → `POST /api/v1/play {type:"file", id: sourceId}`;
`torrent` → `POST /api/v1/play {type:"torrent", hash, fileId}` (если `playable:true`), иначе экран «Загрузки»;
`online` → `POST /api/v1/play {type:"online", browserId, url}`;
`media` — карточка каталога (Sprint 4). `status.hints` — готовые фразы для экрана ТВ: причины пустоты считает сервер, чтобы в морде и в приложении не было двух разных списков.

### `GET /api/v1/catalog/movie|tv?page=1&genre=…`
Белый список разделов: `movie` и `tv` (любой иной раздел возвращает `400 BAD_REQUEST`). Отдаёт объект `{ "kind": "movie", "page": 1, "items": [ {id,kind,title,year,poster,rating,overviewShort,inLibrary} ], "degraded": false, "warning": "…" }` (пагинация по 20 карточек, настраивается через `?limit=1..50`). Локальная библиотека SQLite объединяется с внешним провайдером (`config.catalog.provider`, `baseUrl`, `tmdbKey`), а постеры кэшируются в `config.catalog.cacheDir` и раздаются через `/api/v1/art/{name}`. При отсутствии ключа или отказе провайдера маршрут не падает, а возвращает локальные карточки и файлы с `degraded: true`.

### `GET /api/v1/catalog/{id}`
Детали карточки (`m_…`, `tmdb_…`, `src_…`), локальные файлы, раздачи TorrServer, позиция просмотра и сезоны:
```json
{ "id":"m_101","kind":"movie","title":"Дюна","year":2021,"overview":"…","poster":"p_a1b2c3d4.jpg","backdrop":"…",
  "runtimeSec":9300,"rating":8.0,"positionSec":1800,"durationSec":9300,"progress":0.19,
  "sources":[
    {"type":"file","id":"f_55","path":"D:\\Movies\\Dune.2021.mkv","size":48234127360,"vcodec":"hevc","acodec":"eac3","hdr":"hdr10","bitrateMbps":62,"positionSec":1800},
    {"type":"torrent","hash":"9f8a…","title":"Dune.2021.2160p.WEB-DL","seeds":34,"fileId":2,"size":19327352832,"vcodec":"hevc","acodec":"eac3","bitrateMbps":24}
  ] }
```
Для сериалов: `"seasons":[{"n":1,"episodes":[{"n":3,"title":"…","sources":[…]}]}]`.

### `GET /api/v1/search?q=dune&scope=all|tmdb|tv|torrents|files&page=1`
```json
{ "q":"dune", "scope":"all", "page":1,
  "tmdb":[ {"id":"m_101","kind":"movie","title":"Дюна","year":2021,"poster":"p_a1b2c3d4.jpg","rating":8.0,"inLibrary":true} ],
  "torrents":[ {"hash":"9f8a…","title":"Dune.2021.2160p.WEB-DL","magnet":"magnet:?xt=…","size":19327352832,"seeds":34,"quality":"2160p","audio":["eac3","aac"],"inLibrary":true} ],
  "files":[ {"id":"f_55","name":"Dune.2021.mkv","path":"D:\\Movies","size":48234127360} ] }
```
Области `scope` проверяются по белому списку (`all`, `tmdb`, `movie`, `tv`, `torrents`, `files`; иначе `400 BAD_REQUEST`). `tmdb` совмещает локальную библиотеку (регистронезависимо, включая кириллицу) с внешним провайдером; `torrents` объединяет активные раздачи TorrServer и Torznab-индексеры (`config.search.torznab`); поля `seeds`/`quality` — лучшие усилия, могут быть `null`.

### `GET /api/v1/files?path=D:\\Movies&sort=name|date|size`
Листинг для «полки»: `{ "path":"D:\\Movies", "entries":[ {"type":"dir"|"file","name":"…","id":"f_55","size":…,"mtime":…} ] }`
Ограничение: orc отдаёт только разрешённые корни (`config.files.roots`), попытка выйти за них → `400 BAD_REQUEST`.

### `POST /api/v1/library/scan { "roots": ["D:\\Movies","D:\\Series"], "mode":"full|incremental" }`
→ `{ "jobId":"j_12" }`.

Скан рекурсивно обходит корни и **записывает** найденные файлы в каталог (`media_source` + `media_item`):
без этого у файла нет id, `/play` его не находит, а «Продолжить»/«История» пусты.
`roots: []` означает «взять сохранённые `config.files.roots`»; если и там пусто, задача
падает с `BAD_REQUEST` и текстом про `files.roots` (раньше «успешно» находила 0 файлов).
`mode:"incremental"` (по умолчанию) пропускает файлы, у которых в каталоге уже есть источник
с теми же `size` и `mtime`; `mode:"full"` перезаписывает всё.

Результат задачи (`GET /api/v1/jobs/{id}` → `result`):
```json
{ "files":128,"dirs":41,"skipped":7,"unchanged":120,"items":8,"sources":8,
  "roots":["D:\\Movies"],"mode":"incremental","warnings":["пропущено: D:\\Movies\\old (нет доступа)"] }
```
Идентификаторы источников детерминированы (`f_` + sha256 от пути), поэтому повторный скан
обновляет те же строки, а не плодит дубликаты.

---

## 4. Торренты

### `GET /api/v1/torrents`
```json
[ { "hash":"9f8a…","title":"Dune.2021.2160p","state":"downloading","progress":0.12,
    "downBps":12400000,"upBps":0,"seeds":34,"peers":8,"stat":3,"inDb":false,
    "files":[ {"id":2,"path":"Dune.2021.2160p.mkv","size":19327352832} ] } ]
```
* `stat` — числовой статус TorrServer, `inDb` — раздача есть только в его БД
  (`stat: 5`, «Torrent in db») и в память мотора не загружена.
* **Почему это важно.** У такой раздачи TorrServer отдаёт `downBps: 0`, `seeds: 0`,
  `peers: 0` — не потому, что раздача мёртвая, а потому, что мотор её не поднял.
  orc при выдаче списка просит мотор поднять такие раздачи (`action: get`):
  не больше 4 параллельных запросов, общий бюджет 3 с, одна раздача — не чаще
  раза в 30 с. Поднятие в TorrServer асинхронное: настоящие скорости/сиды
  появляются со **следующего** опроса списка (панель и ТВ опрашивают раз в 3 с).
  Пока раздача не поднялась, элемент приходит с `inDb: true`, и интерфейс пишет
  «в базе, не запущена» вместо нулей (issue 1 прогона 2026-10-25; формы ответов
  TorrServer сверены с исходниками в ревью того же дня). Веб-панель отдельно показывает
  `seeds` и `peers`; при ошибке обновления списка причина остаётся видимой в секции раздач.

### `POST /api/v1/torrents { "magnet": "magnet:?xt=…", "saveToDb": true }`
→ `201` с объектом раздачи (как выше). Если метаданные ещё не получены — `state":"metadata"` и клиент опрашивает раз в 1–2 с (до 30 с), затем `424 TORRENT_NO_PIECES`, если сидов нет.

### `GET /api/v1/torrents/{hash}`
То же, что элемент списка, но с деталями файлов и дорожек (после ffprobe/probe).

### `POST /api/v1/torrents/{hash}/preload { "fileId": 2, "seconds": 60 }`
Поднимает раздачу в моторе TorrServer (для «только в БД» — `action: get`, именно
он запускает подъём) и запускает настоящий preload мотора
(`GET /stream?link=…&index=…&preload`): без читателя/preload поднятая раздача
куски не качает и скорости остаются по нулям. `fileId: 0` — крупнейший файл
раздачи; `seconds` — пожелание, объём прогрева определяет сам TorrServer
(CacheSize × PreloadCache%). → `202`
`{ "hash": "…", "fileId": 2, "preloading": true }`. Задачи (`jobId`) не создаёт:
прогрев асинхронен внутри мотора, результат (скорость, пиры, прогресс) виден
следующими опросами списка. Тот же preload orc запускает сам после успешного
`POST /api/v1/torrents` и загрузки `.torrent`, а также перед просмотром.

### `DELETE /api/v1/torrents/{hash}?dropCache=true`
Удаление раздачи из TorrServer полностью (`action: rem` — мотор, его база и кэш
на диске). «Только из списка» не бывает: `action: drop` лишь выгрузил бы раздачу
из памяти, и сохранённая в базе вернулась бы в список. `dropCache` оставлен для
совместимости и влияет только на предварительное закрытие GStreamer-сессии
**этой раздачи**: orc зовёт `GET /gst/remove?hash=<hash>` мотора (хеш обязателен —
без него мотор отвечает 400 и сессия остаётся жить).

---

## 5. Воспроизведение

### `POST /api/v1/play`
```json
// запрос (forceMode опционален: "remux" | "transcode"; quality опционален: "auto" | "up1080" | "up4k" | "save")
{ "source": { "type":"torrent", "hash":"9f8a…", "fileId":2 },
  "audioTrack": 0, "subsTrack": "ru", "startPositionSec": 1420, "forceMode": "transcode", "quality": "auto" }
// или
{ "source": { "type":"file", "id":"f_55" }, "audioTrack": 1, "quality": "up1080" }
```
```json
// ответ 200
{ "session":"s_7f3a", "mode":"remux", "fileId":2,
  "stream":"http://192.168.1.10:8001/api/v1/hls/s_7f3a/master.m3u8",
  "durationSec":9300, "startPositionSec":1420, "baseOffsetSec":0, "reason":"audio dts→aac",
  "audio":[ {"idx":0,"lang":"rus","codec":"dts","channels":6,"chosen":false},
            {"idx":1,"lang":"eng","codec":"aac","channels":2,"chosen":true} ],
  "subs":[ {"lang":"ru","title":"Форсированные","url":"http://192.168.1.10:8001/api/v1/subs/s_7f3a/ru.vtt","default":true} ],
  "files":[ {"id":2,"path":"Dune.2021.2160p.mkv"} ] }
```
Поведение:
* В ответе на torrent `fileId` — фактически выбранный сервером файл (`fileId == 0` выбирает крупнейший видеофайл; явно запрошенный `fileId > 0`, отсутствующий в `files`, даёт `404 NOT_FOUND`); при file-пути поле опускается.
* `mode`: `direct` (прогрессивная отдача файла, `:8002`), `remux` (видео копия + аудио-транскод, HLS/TS), `transcode` (полный транскод HLS/TS). Для торрента `direct` — тот же адрес `:8002/api/v1/file/<sourceId>`: orc проксирует Range-запросы ТВ в `GET /play/<hash>/<id>` TorrServer, который докачивает куски по мере чтения — фильм смотрится, пока качается, GST для этого режима не нужен. В `remux`/`transcode` для торрента `orc` запускает локальный `ffmpeg` поверх `GET /play/<hash>/<id>` TorrServer (проксирование `/gst/` с `index=<fileId>` сохраняется как запасной путь). Опциональный `forceMode` (`"remux"` | `"transcode"`; иное значение → `400 BAD_REQUEST`) поднимает минимальный режим источника в `Resolver`. Опциональный `quality` (`"auto"` | `"up1080"` | `"up4k"` | `"save"`; иное значение → `400 BAD_REQUEST`) применяет пользовательский пресет качества (`up1080` перекодирует потоки > 1080p до 1080p, `save` ограничивает поток потолком 20 Мбит/с и 1080p).
* Если первых кусков ещё нет — сервер держит запрос до `playTimeoutSec` (по умолчанию 20 с), затем `424 SOURCE_NOT_READY` (клиент показывает «Подготавливаю поток…» и повторяет).
* `startPositionSec` учитывается для direct (Range) и для remux/transcode (смещение в ffmpeg/сегментах). Поле `baseOffsetSec` сообщает фактическое серверное смещение начала потока: `startPositionSec` при запуске локального `ffmpeg -ss` (для файлов и торрентов через `InputURL`), и `0` для `direct` и fallback-проксирования `/gst/`.

### `GET /api/v1/hls/{session}/master.m3u8`
Плейлист, сгенерированный/переписанный orc; сегменты указывают на `seg-<n>.ts` на `:8001`. Заголовки: `Cache-Control: no-store`.

### `GET /api/v1/hls/{session}/{file...}`
`seg-*.ts`, `init.mp4` (если fMP4), `index.m3u8`, а также вложенные пути TorrServer:
`seg/<n>.m4s`, `subs/<lang>.m3u8`, `subs/<lang>.vtt`. `{file...}` — относительный путь внутри сессии:
`..`, абсолютные и корневые пути отвергаются с `400 BAD_REQUEST` до обращения к файловой системе.
Query сохраняется и передаётся upstream (`video.m3u8?audio=2`); собственный `token` orc в TorrServer
не пересылается. Если сегмент ещё не готов (торрент не докачал) — сервер держит соединение до 15 с,
затем `503 SOURCE_NOT_READY`.

Переписывание плейлиста: относительные ссылки становятся путями внутри сессии с учётом каталога
плейлиста (`subs/ru.m3u8` + `chunk.m4s` → `subs/chunk.m4s`), хвост `/gst/<hash>/…` — локальным путём,
любой другой абсолютный адрес остаётся как есть и **не получает** `token` (иначе `#EXT-X-KEY:URI="https://…"`
уносил бы токен orc на чужой хост).

`{session}` — идентификатор, который вернул `POST /play`: префикс `s_` и строчные hex-символы
(до 64 знаков). Значение другого формата отвергается с `400 BAD_REQUEST` до любых операций с
файловой системой: этот же id используется как имя каталога кэша (`data/cache/hls/<session>`),
а остановка сессии удаляет его рекурсивно.

### `POST /api/v1/progress`
Батч прогресса (клиент шлёт раз в 10 с, можно пачкой за оффлайн-период):
```json
{ "items": [ { "session":"s_7f3a", "positionSec":845.2, "durationSec":9300, "state":"playing" } ] }
```
→ `200 { "saved": 1 }`. Сессия может быть уже закрыта — сервер сохраняет позицию в историю и не считает это ошибкой.

### `POST /api/v1/play/{session}/heartbeat`
Каждые 10 с: `{ "positionSec": 845.2, "bufferedSec": 12.0, "droppedFrames": 0, "state":"playing|paused|buffering|stopped" }`
→ `{ "action":"none|switch_mode|stop", "mode":"transcode", "reason":"bitrate drop" }` — сервер может попросить клиента перезапустить сессию в другом режиме (плавный переход ADR-1/3.4).

#### 5.1 Как сервер решает про `switch_mode`

* `bufferedSec` — **измеренный** объём буфера. Клиент, который не умеет его
  измерить (AVPlay на Tizen), присылает `0`; это значит «неизвестно», а не
  «голодает». Признак голодания — `bufferedSec > 0 && bufferedSec < 2` **или**
  `state: "buffering"`.
* `state: "paused"`/`"preparing"` — не повод перестраивать поток.
* Торрент-сессии буферизация режим не переключает: ещё качающийся фильм
  голодает из-за роя, а не формата; remux ждёт те же куски. Дропы кадров и у
  торрента переключают (это уже декодер ТВ).
* Режим поднимается на один шаг: `direct → remux → transcode`; в `transcode`
  расти некуда, поэтому `switch_mode` больше не выдаётся.
* Шаг `remux → transcode` требует трёх heartbeat подряд с признаками голодания
  (счётчик `generation` сбрасывается первым же здоровым heartbeat).
* После выдачи `switch_mode` сервер запоминает «пол» режима для источника
  (`source`, до 10 минут): следующий `POST /play` того же файла вернёт режим не
  ниже поднятого. Без этого сервер снова выбирал `direct` по тем же
  характеристикам файла, и клиент перестраивал поток бесконечно.
* `action: "stop"` сервер выдаёт, когда клиент сам прислал `state: "stopped"`;
  сессия при этом закрывается, HLS-ресурсы освобождаются, а запись в `playback`
  получает `ended_at`.

### `POST /api/v1/play/{session}/stop`
`{ "positionSec": 845.2, "reason":"user|error|end" }` → `204`. `{session}` проверяется по тому же формату (`s_` + hex): иначе `400 BAD_REQUEST` — id уходит в удаление каталога кэша. Пишет в `playback`, останавливает ffmpeg/TorrServer-стрим, освобождает сессию. Тело можно не присылать (или прислать `positionSec: 0`): нулевая позиция **не** затирает ранее сохранённую, иначе «Продолжить просмотр» начинал фильм с начала.

### `POST /api/v1/play/{session}/error`
`{ "code":"AVPLAY_ERROR", "message":"…", "details":{…} }` — для авто-фолбэка и логов.
Heartbeat и error тоже требуют формат `s_` + hex и отвечают `400` на иное значение.

**Онлайн-источник (Спринт 9, ADR-12 — реализовано).** В `source` поддерживается `type: "online"` — адрес потока,
извлечённый фоновым Chrome: `{"type":"online","browserId":"b_1"}` (уже открытая вкладка) либо
`{"type":"online","url":"https://…"}` (orc откроет страницу сам и при неудаче ожидания закроет временную вкладку).
Сервер ожидает сниффинга потока до `browser.sniffTimeoutSec` (по умолчанию 20 с): если поток ещё не извлечён —
`424 SOURCE_NOT_READY`; если обнаружена защита DRM — `409 DRM_PROTECTED`; при активном аварийном `KillSwitch` —
`503 NET_RULE_BLOCKED`. Найденный HLS/DASH-поток передаётся в `playback.Resolver.PlanOnline` (`remux` по умолчанию,
`transcode` при превышении бюджета канала или пресетах `up1080`/`save`) и запускается локальным `ffmpeg` с заголовками
`Referer`/`Cookie`/`User-Agent` без их записи в лог, отдавая ТВ стандартный HLS-поток на `:8001`. Позиция и история
сохраняются в каталог (`media_source.type = "online"`), обеспечивая перемотку и «Продолжить просмотр».

### `GET /api/v1/subs/{session}/{lang}` и `GET /api/v1/subs/{session}/{lang}.vtt` (на `:8001`)
WebVTT для активной сессии `session` (внешний sidecar-файл или извлечённая через `ffmpeg` встроенная текстовая дорожка, сконвертированные из SRT/ASS/SSA в UTF-8 без BOM и кэшированные в `data/subtitles/<sha256>.vtt`). Заголовок: `Content-Type: text/vtt; charset=utf-8`. Полный `.vtt` отдаётся через `http.ServeContent` с поддержкой `Range` (`206 Partial Content`); опциональные параметры `?from=<sec>&to=<sec>` возвращают реплики, пересекающиеся с интервалом `[from, to]` в абсолютной шкале времени фильма (`400 BAD_REQUEST` при некорректных границах). Неизвестная сессия или отсутствующий язык `{lang}` (с нормализацией `rus/russian` → `ru`, суффиксы `ru-forced`, `ru-2`) отвечает `404 NOT_FOUND`.

### `GET /api/v1/subs/{session}/{lang}.json` (на `:8001`, опционально, для отладки)
JSON-массив реплик `[{ "start": 1.25, "end": 4.5, "text": "…" }]` (с поддержкой того же окна `?from=<sec>&to=<sec>`).

---

## 6. Прогресс, история, избранное

### `GET /api/v1/continue?limit=20` — «Продолжить»
```json
{ "items": [ { "mediaItemId":"m_3f2a1b0c9d8e", "mediaSourceId":"f_77aa10cc3b21",
               "session":"s_9", "mode":"direct", "startedAt":"2026-10-25T18:03:11Z",
               "positionSec":3120, "durationSec":9180, "title":"Дюна", "progress":0.34 } ] }
```
Правила выбора: только записи с заполненным `mediaItemId` (поэтому торрент-сессии тоже заводятся
в каталоге), позиция > 30 с, и на фильм — **строго последняя** запись (`MAX(started_at)`),
иначе просмотр продолжался бы не с того места.

### `GET /api/v1/history?limit=50` — история просмотров
Тот же формат `{ "items": [...] }`, новые записи первыми, без ограничения по позиции.
Записи без `mediaItemId` в историю не попадают (это сессии, не привязанные к каталогу).

### Избранное
| Метод | Путь | Тело/Ответ |
|---|---|---|
| `POST` | `/api/v1/favorites { "mediaId":"m_101", "on":true }` | `204` |
| `GET` | `/api/v1/favorites` | список |

---

## 7. Сеть и политика (ADR-8, ADR-11)

### `GET /api/v1/net/status`
```json
{ "forwarding":"enabled", "core":{"state":"running","since":"2026-10-15T09:00:00Z","restarts":0},
  "dns":{"state":"running","queriesLastHour":412},
  "clients":[ {"ip":"192.168.1.60","name":"TV","rules":"default"} ],
  "defaults":{"unknown":"direct"}, "lastSwitch":{"at":"…","reason":"core restart → forwarding off"} }
```

### `GET /api/v1/net/rules`
```json
{ "version":1, "groups":[ … ], "rules":[ … ], "defaults": { "lan":"direct", "unknown":"direct" } }
```
(формат = `rules.json`, см. `09-network-policy-spec.md` §6.3)

### `PUT /api/v1/net/rules`
Принимает полный объект `rules.json`; валидирует и **применяет**: генерирует конфиг ядра, перезапускает его, отвечает:
```json
{ "applied":true, "coreRestarted":true, "warnings":[ {"code":"DNS_VPN_OVERLAP","message":"Домен в двух группах — приоритет у первой"} ] }
```
Некорректные правила → `400 BAD_REQUEST`, конфиг не применяется (атомарность: сначала валидация, потом запись, потом рестарт ядра).

### `GET /api/v1/net/rules/presets`
Шаблоны групп (стриминг/банки/реклама/торренты/игры) — заготовки для UI.

### `POST /api/v1/net/check { "target":"netflix.com" }`
```json
{ "target":"netflix.com", "matchedRule":"r1", "via":"vpn", "exitIp":"203.0.113.9", "dns":"vpn", "ms":142 }
```
Дополнительно поддерживается `{"target":"8.8.8.8"}` и `{"target":"http://…", "method":"GET"}`.

### `GET /api/v1/net/whoami?target=netflix.com`
Диагностика «какой у меня внешний IP»: сервер выполняет запрос через контур **по правилам** и возвращает:
```json
{ "target":"netflix.com", "via":"vpn", "exitIp":"203.0.113.9", "matchedRule":"r1", "ms":142 }
```
Без параметра — через `direct`; используется экраном «Сеть» и тестом утечек.

### `GET /api/v1/net/connections?limit=100&filter=vpn|direct|block`
Последние соединения из `logs/connections.jsonl` (для UI «что куда ходило»).

### `POST /api/v1/net/forwarding { "enabled":false }`
Изменение системного IP-форвардинга ОС отклонено политикой проекта (ADR-19, `docs/13`): сервер читает тело с ограничением размера и отвечает `501 FORWARDING_DISABLED_BY_POLICY` с подсказкой использовать `delivery.mode = "pc-proxy"` или правила внутри прокси-клиента.

---

## 8. Веб-морда (для ПК)

Статика на `:8000/` (`app.js`, `app.css`, `index.html`), использует тот же API плюс:

| Метод | Путь | Назначение |
|---|---|---|
| `POST` | `/api/v1/auth/token/rotate` | перегенерировать токен (нужно заново ввести на ТВ) |
| `GET` | `/api/v1/logs?tail=200&level=…` | хвост логов для админки: `GET /api/v1/logs` отдаёт `{entries, file}` |
| `GET` | `/api/v1/config` | конфиг orc без секретов (порты, пути, бюджет битрейта) |
| `PUT` | `/api/v1/config` | правка «живых» настроек: корни файлов, бюджет битрейта, логи |
| `POST` | `/api/v1/torrents/upload` | загрузка `.torrent`-файла (multipart) |
| `GET` | `/api/v1/art/{name}` | постеры/фоны из `data/posters` (ресайз под ТВ — Sprint 4) |

---

## 8.1 Диагностика и метрики (для веб-морды и отчётов)

| Метод | Путь | Назначение |
|---|---|---|
| `GET` | `/api/v1/debug/metrics` | активные сессии, кэш HLS, CPU/RAM процессов, гистограмма старта видео, перезапуски ядра |
| `POST` | `/api/v1/debug/bundle` | **zip** для разбора проблем: конфиг без секретов, хвост логов, сессии, задачи, состояние торрент-мотора. **Токены, ключ TMDB, пароли и VPN-профили вырезаются** |
| `GET` | `/api/v1/jobs/{id}` | статус фоновых задач (скан, постеры, preload) |

## 8.2 Журнал клиента ТВ (без токена на запись)

| Метод | Путь | Назначение |
|---|---|---|
| `POST` | `/api/v1/client-log` | клиент ТВ присылает стадию запуска, этап AVPlay или причину ошибки: `{stage, message, detail, version, state, env}` → `202 {stored:true}`; при превышении частоты — `202 {stored:false, reason}` (для клиента это не ошибка). Стадии `player-plan`, `player-open`, `player-prepared`, `player-play`, `player-first-playtime`, `player-buffer`, `player-error`, `player-prepare-failed` содержат JSON-контекст (source/hash, выбранный fileId, режим/reason, состояние AVPlay, результат prepare callback, elapsed/timeout); URL всегда без query-токена. JSON-детали попадают также в дневной журнал orc с рекурсивной маскировкой секретных ключей. |
| `GET` | `/api/v1/client-log` | последние 50 сообщений: `{entries: [{time, stage, message, detail, version, state, env, client}], lastAt}` — читает веб-морда (раздел «Клиент ТВ») и оператор |
| `GET` | `/api/v1/ws/events` | **совместимость**: сборки клиента ≤1.0.0 опрашивают этот путь и получали `404` каждые 3–5 с (~8 800 строк в журнале orc за сутки). Отдаётся `200 {events: [], note}`; маршрут удаляется, когда все сборки обновятся |

Подробности JSON для стадий `player-*` показываются в веб-морде и сохраняются в
`logs/orc-YYYY-MM-DD.log` (после маскировки полей token/password/secret). Клиент
не пишет каждый progress-тик: фиксируются только начало открытия, успешная
подготовка, переходы буферизации и ошибки/таймауты.

Зачем: у телевизора нет консоли. Раньше любая ошибка старта (не загрузился модуль,
пустой экран, недоступный orc, неверный токен) умирала на ТВ, и на ПК не оставалось
ничего. Теперь причина попадает в журнал orc (`WARN «сообщение клиента ТВ»`) и в
кольцевой буфер, а морда показывает её на ПК.

## 9. Потоковые эндпоинты (не JSON)

| Путь | Тип | Особенности |
|---|---|---|
| `GET /api/v1/file/{id}` (на `:8002`) | `video/*`, `application/octet-stream` | `Range` обязателен; `Accept-Ranges: bytes`; отдаём чанками 1 МБ; поддержка `HEAD` |
| `GET /api/v1/hls/{session}/master.m3u8` | `application/vnd.apple.mpegurl` | `no-store` |
| `GET /api/v1/hls/{session}/seg-*.ts` | `video/mp2t` | кэшируем последние N сегментов на диск в `data/cache/hls/<session>/` |
| `GET /api/v1/subs/{session}/{lang}.vtt` (на `:8001`) | `text/vtt; charset=utf-8` | UTF-8 без BOM, `Range` (`206 Partial Content`) и окно `?from=<sec>&to=<sec>`; клиент рисует субтитры сам (свой оверлей) |
| `GET /api/v1/art/{name}` | `image/jpeg` | из `data/posters`, `Cache-Control: max-age=86400` |

---

## 10. Версионирование и совместимость

1. Клиент при старте запрашивает `/health` и сравнивает `version` с локально зашитой `minApiVersion`; если сервер старее — экран «Обновите сервер».
2. Изменения, ломающие совместимость (удаление полей, смена семантики), — только через `/api/v2/` + 3 месяца жизни старой версии.
3. Все новые поля — опциональные; клиент обязан игнорировать неизвестные.
4. `GET /api/v1/meta/schema` (опционально) — JSON-схемы моделей, чтобы клиент мог валидировать в отладке.

---

## 11. Примеры (curl)

```bash
TOKEN=…; HOST=http://192.168.1.10:8000
curl -s $HOST/api/v1/health
curl -s -H "Authorization: Bearer $TOKEN" $HOST/api/v1/home
curl -s -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
     -d '{"magnet":"magnet:?xt=urn:btih:9f8a…"}' $HOST/api/v1/torrents
curl -s -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
     -d '{"source":{"type":"torrent","hash":"9f8a…","fileId":2}}' $HOST/api/v1/play
curl -s -H "Authorization: Bearer $TOKEN" -o /dev/null -w '%{http_code}\n' \
     "$HOST:8001/api/v1/hls/s_7f3a/master.m3u8"
```

---

## 12. Управление ТВ: панель ↔ приложение (Спринт 8, ADR-14)

Одна очередь команд на две поверхности: пульт ТВ и панель на ПК шлют **одинаковые** команды
(`input {key}` — клавиша уровня приложения, `action {…}` — смысловое действие), приложение
применяет их в своём ядре навигации и отвечает состоянием. Панель — «второй пульт» плюс
действия уровня контента; логика не дублируется.

| Метод | Путь | Тело / ответ | Кто вызывает |
|---|---|---|---|
| `GET` | `/api/v1/tv/state` | `{has, stale, ageMs, state:{app, ui, play, net, accepting, updatedAt}}` — зеркало ТВ (форма ниже) | панель (опрос 1 Гц) |
| `POST` | `/api/v1/tv/state` | приложение → `{app, ui, play, net, accepting}` (+`updatedAt`) → `{ok, updatedAt}` | приложение |
| `GET` | `/api/v1/tv/commands?since=<seq>` | long-poll ≤ `tvlink.longPollSec` (30 с): `{commands:[{seq, key\|action, args, text, holdMs}], seq, head, epoch}`; команда отдаётся сразу, не дожидаясь таймаута | приложение |
| `POST` | `/api/v1/tv/commands` | `{"key":"up"}` либо `{"action":"play","args":{…}}` либо `{"text":"…"}` (+`holdMs`) → `{seq}`; `key` вместе с `action` — `400` | панель |
| `POST` | `/api/v1/tv/remote/key` | `{ "key":"KEY_VOLUP", "times":1, "hold":false }` — ключ ТВ-уровня (WS-remote ТВ, порт 8001/8002 ТВ) | панель |
| `POST` | `/api/v1/tv/remote/app` | `{ "appId":"Jellyfin01.App" }` — запустить приложение ТВ (в т.ч. своё) | панель |
| `POST` | `/api/v1/tv/remote/browser` | `{ "url":"https://…" }` — открыть URL в браузере ТВ | панель |
| `POST` | `/api/v1/tv/power` | `{ "state":"on"|"off" }` — WOL (on) или `KEY_POWER` (off) | панель |
| `GET` | `/api/v1/tv/info` | device-info ТВ: модель, версия прошивки, DUID, разрешение (диагностика) | панель |

Команды приложения (`action`): `play {source}` (+необязательная очередь `args.queue` для next/prev),
`pause`, `resume`, `stop`, `seek {toSec}`, `next`, `prev`,
`open {screen, params}` (экраны: `home`, `files`, `downloads`, `catalog`, `search`, `card`, `settings`,
`player`, `online`), `back`, `enter`, `volume {delta}`, `mute {on}` (громкость приложения),
`track {kind, idx}` (`kind`: `audio`|`subs`), `toast {text, level}`, `reload`, `report_state`,
`set_setting {patch}`. Набор закрывает всё, что умеет пульт: одна и та же функция доступна и с пульта,
и из панели. Неизвестный `key`/`action` — `400 BAD_REQUEST` (проверка на сервере, `tvlink.appKeys` /
`tvlink.appActions`).

Команда `text` — ввод текста в открытую на ТВ виртуальную клавиатуру (`client/js/vkbd.js`);
спецзначение `"\b"` — стереть символ. Длиннее 512 символов текст обрезается на клиенте.

**Курсор `since` и метка запуска `epoch` (ревью 10, C12).** `since` — 64-битное целое ≥ 0;
не число, дробь или отрицательное значение → `400 BAD_REQUEST` (раньше параметр молча обрезался
до 0 при значении > 1 000 000, и приложение повторно применяло последние команды).
`seq` в ответе — номер последней **отданной** команды (курсор двигается только по ней),
`head` — текущая голова очереди (диагностика), `epoch` — метка запуска orc.
`seq` живёт в памяти и после перезапуска начинается с 1, поэтому приложение обязано сравнить
`epoch` со своим и при несовпадении сбросить курсор в 0; команды с `seq ≤ since` не применяются.

Состояние (`POST`/`GET /api/v1/tv/state`), которое приложение публикует раз в секунду:

```jsonc
{
  "app":  { "version": "0.4.2", "screen": "player", "screenParams": {} },
  "ui":   { "focusLabel": "Дюна (2021)", "listIndex": 3, "listTotal": 20, "menu": "hidden" },
  "play": { "active": true, "session": "s_7f3a", "kind": "online", "title": "…",
            "positionSec": 845.2, "durationSec": 9300, "state": "playing",
            "mode": "remux", "audio": "rus", "subs": "ru",
            "subsTracks": [{ "idx": 0, "lang": "ru", "title": "Russian" }],
            "audioTracks": [{ "idx": 1, "lang": "ru", "codec": "eac3", "channels": 6,
                              "chosen": true }],
            "bufferedSec": 12 },
  "net":  { "rttMs": 4, "orcReachable": true },
  "accepting": true
}
```

`GET` добавляет служебные поля: `has` — приложение хоть раз присылало состояние, `stale` — данные
устарели (молчание дольше `tvlink.StaleAfter` — 5 с, при `tvlink.stateHz = 1` это пять
пропущенных отправок), `ageMs` — возраст последнего состояния. Панель
обязана различать «ТВ молчит», «ТВ устарел» и «ТВ не принимает команды» (`accepting: false` —
пользователь выключил «Команды с ПК» в настройках приложения) — иначе зеркало врёт.

`play.subsTracks` и `play.audioTracks` — списки дорожек, которые приложение прислало в зеркале
(субтитры из `client/js/subs.js`, звук из ответа `/play`). Панель показывает их списками и шлёт
`track {kind:"subs"|"audio", idx}`; `idx: -1` при `kind:"subs"` — «выключить субтитры».
Индекс дорожки звука — номер из `/play` (`audio[].idx`), а не позиция в списке.

Уровень ТВ (WS-remote самого телевизора, `internal/tvctl`) — то, чего приложение ТВ сделать не может:
громкость, питание, запуск чужих приложений. Эти маршруты ходят к ТВ напрямую, поэтому отвечают
`503 UPSTREAM_DOWN`, если ТВ выключен или не описан в конфиге.

| Маршрут | Тело | Что делает |
|---|---|---|
| `POST /api/v1/tv/remote/key` | `{key, times?, hold?}` | ключ ТВ (`KEY_VOLUP`, `KEY_POWER`, …). `times` — повторов, допустимо 1..20; `times > 20` или `times < 0` → `400 BAD_REQUEST` (не молчаливое урезание: панель должна знать, что нажатия не уйдут). `hold: true` — удержание 700 мс; нажатия и удержания разделены паузой `tv.keyDelayMs` (по умолчанию 120 мс), и запрос, который не влезает в 15-секундный контекст, тоже даёт `400` |
| `POST /api/v1/tv/remote/app` | `{appId}` | запустить приложение ТВ по `appId` (`org.tizen.browser`, наш `Jellyfin01.App`). `appId` проверяется до запроса: пустой, длиннее 128 символов, с `..`, `/`, обратной косой чертой, `?`, `#`, `%` или управляющим символом → `400 BAD_REQUEST` (значение уходит в путь REST-запроса к ТВ) |
| `POST /api/v1/tv/remote/browser` | `{url}` | открыть адрес в браузере ТВ. Схемы — только `http`/`https`; адрес без схемы (в т. ч. `host:port/путь`) дополняется до `http://`. `file:`, `javascript:`, `data:` и прочие схемы, пустой адрес, длина > 2048 и управляющие символы → `400 BAD_REQUEST` |
| `POST /api/v1/tv/power` | `{state: "on"｜"off"}` | `on` — Wake-on-LAN (нужен `tv.mac`), `off` — `KEY_POWER` |
| `GET /api/v1/tv/info` | — | device-info ТВ: модель, прошивка, разрешение (диагностика) |

Клавиши приложения (`key` в `POST /api/v1/tv/commands` и в `input {key}`) — имена из `client/js/keys.js`:
`left, right, up, down, enter, return, play, pause, stop, rew, ff, red, green, yellow, blue, tools, info,
menu, chup, chdown, exit, home, 0..9`. Громкость, питание и запуск чужих приложений ТВ — не этот уровень:
они идут через `/api/v1/tv/remote/*` (WS-remote ТВ).

Ошибки: `400 BAD_REQUEST` (неизвестный `key`/`action`, пустая команда, `key` вместе с `action`,
пустой `appId`/`url`, не заполненный `tv.mac` — это ошибка запроса, а не ТВ),
`501 NOT_IMPLEMENTED` (поверхность ТВ не подключена в сборке — в проде не встречается),
`503 UPSTREAM_DOWN` (ТВ не описан в конфиге: `tv.ip` пуст — команда уровня ТВ не выполнена;
либо ТВ не ответил по сети). Очередь команд и зеркало состояния от ТВ-уровня не зависят: они
работают, даже если ТВ выключен, — панель покажет «ТВ молчит».

## 13. Фоновый браузер и онлайн-источники (Спринт 9, ADR-12, ADR-17, ADR-18)

Фоновый Chrome на ПК: окно за пределами экранов в сессии пользователя (BG-1) либо
`--headless=new` (BG-2, если сессии нет). Управление — только через CDP на `127.0.0.1:9222`,
снаружи порт не виден. Расширения пользователя грузятся из `config/extensions/`
(`Extensions.loadUnpacked`), перечитываются без перезапуска браузера.

| Метод | Путь | Тело / ответ | Назначение |
|---|---|---|---|
| `POST` | `/api/v1/browser/open` | `{ "url":"https://…" }` → `{ "id":"b_1", "browserId":"b_1", "state":"pending\|ready\|drm", "url":"…", "title":"…", "windowMode":"hidden", "extraction":{…}, "extensions":[…] }` | открыть страницу в фоне, сразу запустить извлечение потока |
| `GET` | `/api/v1/browser/{id}` | `{ id, browserId, state, url, title, windowMode, extraction:{state, best, candidates[], quality, recipe}, extensions[] }` (`id="list"` возвращает `{"items":[…]}`) | состояние вкладки (или список живых вкладок) и найденный поток |
| `DELETE` | `/api/v1/browser/{id}` | `204` | закрыть вкладку и освободить слот `maxTabs` |
| `POST` | `/api/v1/browser/{id}/input` | `{ "type":"mouse|key|text|scroll", … }` → `204` | слепое управление (вход на сайте, выбор серии, закрытие рекламы) |
| `POST` | `/api/v1/browser/{id}/window` | `{ "mode":"show"|"hide" }` → `204` | показать окно Chrome на экране пользователя (отладка/ручной вход) и вернуть его за пределы экранов |
| `POST` | `/api/v1/browser/{id}/reload-extensions` | `{ "loaded":[…], "failed":[…], "warnings":[…] }` (`id` вкладки или `"all"`) | перечитать распакованные MV3-расширения из `config/extensions/` |

Ошибки: `400 BAD_REQUEST` (пустой/не-`http(s)` `url`, неверный идентификатор или тип ввода),
`404 NOT_FOUND` (вкладка закрыта или не существует), `409 CONFLICT` (исчерпан лимит `browser.maxTabs`),
`424 SOURCE_NOT_READY` (поток ещё не извлечён за `browser.sniffTimeoutSec`),
`503 NET_RULE_BLOCKED` (активен внутренний `KillSwitch`),
`503 UPSTREAM_DOWN` (Chrome/Edge не найден на ПК или порт CDP на `127.0.0.1` не ответил).

DRM: сервисы с защитой (Netflix, ivi, Okko, Kinopoisk 4K) не доставляются — API отвечает
`409 DRM_PROTECTED` с текстом «сервис защищён DRM, используйте приложение ТВ».

## 14. Статус реализации (что ещё отвечает 501)

Эндпоинты, зарегистрированные в коде, но отдающие `501 NOT_IMPLEMENTED` до своего спринта
(клиент обязан показывать «функция в разработке», а не падать):

| Группа | Эндпоинты | Спринт |
|---|---|---|
| Каталог и поиск | `GET /api/v1/catalog/{kind}`, `GET /api/v1/search` | 4 |

Фоновый браузер (§13) и онлайн-источники (`source.type = "online"` в `POST /api/v1/play`, §5)
реализованы в Спринте 9 (`internal/browser`, `internal/api/h_browser.go`, `client/js/views/online.js`,
тренажёр без Chrome: `python3 tools/mock-cdp/cdp_mock.py --selftest`).

Примечание по сетевому контуру (Спринт 6): `GET /api/v1/net/status`, `GET/PUT /api/v1/net/rules`,
`GET /api/v1/net/rules/presets`, `POST /api/v1/net/check`, `GET /api/v1/net/whoami` и
`GET /api/v1/net/connections` реализованы; `POST /api/v1/net/forwarding` осознанно возвращает
`501 FORWARDING_DISABLED_BY_POLICY` по запрету ADR-19 (`docs/13`).

Управление ТВ (§12) и клиентский канал реализованы в Спринте 8: `internal/tvlink` (очередь команд
и зеркало состояния), `internal/tvctl` (WS-remote ТВ: ключи, запуск приложений, браузер, WOL),
`internal/wsx` (свой WebSocket-клиент — без внешних зависимостей), `client/js/tvlink.js`
(приложение: long-poll команд + публикация состояния), раздел «ТВ» веб-панели (`web/tv.js`).
Проверка канала без железа: `node client/tools/test-tvlink.js`.
