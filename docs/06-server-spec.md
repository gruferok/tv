# Спецификация серверной части (orc, Go)


**Статус:** спецификация к реализации (Sprint 1+); прошла независимое ревью, схема sing-box/TorrServer сверена с исходниками 15.10.2026.
**Что это:** ПК-сервис, который делает «всю тяжёлую работу»: торренты без полной загрузки, каталог, локальные файлы, субтитры, ремукс/транскод, маршрутизация и политика трафика ТВ.
**Стек:** Go 1.22+ (ADR-4), `net/http`, `database/sql` + SQLite (ADR-5), `os/exec` для ffmpeg/TorrServer/sing-box. Один бинарник `orc.exe`, служба Windows.

---

## 1. Назначение и границы

| Делает | Не делает |
|---|---|
| HTTP API для ТВ (док. 08), веб-морда, раздача клиентского бандла | собственный P2P-движок (это TorrServer) |
| Playback Resolver: выбор режима воспроизведения | собственную реализацию VPN-протоколов (это sing-box) |
| HLS-прокси, Range-сервер файлов, сессии | транскод «на всякий случай» |
| Каталог TMDB, поиск по трекерам, сканер диска, субтитры | хранение медиатеки на ТВ |
| Управление дочерними процессами (TorrServer, sing-box, ffmpeg) и watchdog | публикация сервисов в интернет |
| DNS-сервис для ТВ, генератор конфига ядра из `rules.json`, kill-switch | тонкая настройка правил «за заказчика» (правила задаёт он) |

---

## 2. Структура пакетов

```
cmd/orc/main.go            # флаги: --config, --install-service, --migrate, --debug
internal/config/           # загрузка/валидация orc.config.json, дефолты, миграции конфига
internal/log/              # структурированные логи (slog): файл + кольцевой буфер для API
internal/api/              # роутер, мидлварь (токен, CORS для веб-морды), обработчики, DTO
internal/store/            # sqlite: подключение, миграции, репозитории, транзакции
internal/catalog/          # TMDB-клиент, кэш, парсер имён, сопоставление, постеры
internal/search/           # torznab (Jackett/Prowlarr), локальный поиск по индексу
internal/scan/             # обход диска, ffprobe-обогащение, инкрементальный скан
                           # (базовый обход уже работает: internal/fsmedia/scan.go —
                           #  пишет media_source/media_item; ffprobe и TMDB — Sprint 4)
internal/playback/         # resolver, сессии, метрики, авто-переключение режимов
internal/hls/              # генератор/переписыватель плейлистов, раздача сегментов, кэш HLS
internal/torrent/          # адаптер к TorrServer + preload/watchdog/статистика
internal/fsmedia/          # Range-сервер, «полка», лимиты корней, выдача файлов
internal/subtitles/        # детект/извлечение дорожек, конвертация srt/ass→vtt, сегментация
internal/net/              # статус сети/прокси, диагностика, kill-switch, правила маршрутизации
internal/dns/              # DNS-сервер для ТВ (UDP/TCP), политика, фильтр, кэш, журнал
internal/jobs/             # очередь фоновых задач (скан, постеры, прогрев, очистка)
internal/execx/            # запуск и надзор дочерних процессов (ffmpeg, torrserver, sing-box)
internal/version/          # версия, commit, дата сборки
internal/tvlink/           # канал «панель ↔ приложение»: очередь команд, зеркало состояния (ADR-14)
internal/tvctl/            # ТВ как устройство: WS-remote Samsung, WOL, запуск приложений (docs/12 §5.6)
internal/browser/          # фоновый Chrome (CDP 127.0.0.1, окно за пределами экранов / headless, сниффинг потоков, MV3)
internal/wsx/              # минимальный WebSocket-клиент (RFC 6455) на stdlib: ТВ и CDP Chrome
web/                       # веб-морда (статика, вшита через embed.FS)
                           #   index.html, app.js (морда), tv.js (раздел «ТВ»: зеркало, пульт, ТВ-уровень)
```

Правило: **никакой пакет не обращается к чужим таблицам БД напрямую** — только через `store`. Внешние системы (TorrServer, ядро, ffmpeg, TMDB, torznab) спрятаны за интерфейсами в своих пакетах, чтобы их можно было подменить в тестах.

---

## 3. Конфигурация (`config/orc.config.json`)

```jsonc
{
  "version": 1,
  "auth": { "token": "…64 hex…", "allowLanOnly": true },
  "http": { "apiPort": 8000, "hlsPort": 8001, "filesPort": 8002, "bind": "0.0.0.0" },
  "dns": { "enabled": true, "listen": "0.0.0.0:53", "allowCidr": ["192.168.1.0/24"],
           "upstreams": ["192.168.1.1", "1.1.1.1"], "blocklist": ["ads", "telemetry"], "cacheSec": 600 },
  "core": { "kind": "singbox", "binary": "bin/sing-box.exe", "configPath": "config/core.generated.json",
            "rulesPath": "config/rules.json", "profilesDir": "config/vpn-profiles", "autoStart": true,
            "killSwitch": { "enabled": true, "action": "stop-services" } },
  "delivery": { "mode": "direct", "proxyAddr": "" },
  "torrserver": { "binary": "bin/torrserver.exe", "addr": "127.0.0.1:8090", "user": "orc", "pass": "…",
                 "cacheSizeMb": 512, "diskCacheMb": 4096, "preloadPercent": 5, "disableUpload": true },
  "ffmpeg": { "path": "bin/ffmpeg.exe", "hwaccel": "auto", "h264Encoder": "auto", "maxConcurrent": 2 },
  "files": { "roots": ["D:\\Movies", "D:\\Series"], "excludeGlobs": ["**/sample/**"], "extensions": [".mkv",".mp4",".avi",".ts",".m4v",".mov"] },
  "catalog": { "provider": "tmdb", "baseUrl": "https://api.themoviedb.org/3", "tmdbKey": "…",
               "language": "ru-RU", "posterWidth": 1280, "cacheDir": "data/posters" },
  "search": { "torznab": [ { "name":"Jackett", "url":"http://127.0.0.1:9117/api/v2.0/indexers/all/results/torznab/api", "apiKey":"…" } ] },
  // бюджет битрейта = maxLinkMbps × linkBudgetPercent/100 = 90 × 70 % = 63 Мбит/с
  // (ровно это значение стоит в tv-profile.maxBitrateMbps; менять оба поля только вместе)
  "playback": { "linkBudgetPercent": 70, "segmentSec": 4, "playTimeoutSec": 20, "hlsCacheSegments": 12 },
  "jobs": { "scanCron": "0 4 * * *", "posterPrefetch": true, "cacheCleanupDays": 14 },
  "log": { "level": "info", "dir": "logs", "keepDays": 14, "connectionsLog": true },
  // фоновый браузер: доставка онлайн-контента без захвата экрана (docs/12 §4, ADR-17).
  // remoteDebugPort — только 127.0.0.1 (ADR-16); binary = "" — автопоиск chrome.exe.
  "browser": { "binary": "", "launchMode": "user-session", "profileDir": "data/browser",
               "remoteDebugPort": 9222, "extensionsDir": "config/extensions", "offscreen": true,
               "windowX": -3000, "windowY": 0, "windowW": 1920, "windowH": 1080,
               "muteAudio": true, "hardwareAcceleration": true,
               "sniffPatterns": ["\\.m3u8", "\\.mpd", "\\.ism/Manifest", "\\.ts(\\?|$)", "\\.mp4(\\?|$)"],
               "sniffTimeoutSec": 20, "recipesPath": "config/browser.recipes.json",
               "maxTabs": 2, "idleStopSec": 900 },
  // ТВ как управляемое устройство (docs/12 §5.6) и оверрайды декодера:
  // WS-remote 8001 (ws) / 8002 (wss+token), MAC — для Wake-on-LAN, appId — наше приложение;
  // hdr10: "unknown"|"supported"|"unsupported", disableHevc/disableH264, maxBitrateOverrideMbps (0 — из linkBudgetPercent).
  "tv": { "ip": "192.168.1.60", "port": 8001, "token": "", "mac": "",
          "appId": "Jellyfin01.App", "browserAppId": "org.tizen.browser", "keyDelayMs": 120,
          "hdr10": "unknown", "disableHevc": false, "disableH264": false, "maxBitrateOverrideMbps": 0 },
  // канал «панель ↔ приложение» (docs/12 §5.4, ADR-14): long-poll команд и частота состояния
  // stateHz пока не читается кодом (клиент публикует 1 Гц, панель опрашивает 1 Гц) —
  // поле оставлено как зарезервированное, см. ревью 10 от 25.10.2026, п.9.2
  "tvlink": { "longPollSec": 30, "stateHz": 1, "commandTtlSec": 300 }
}
```

Валидация: неизвестные поля — предупреждение; отсутствующие обязательные — ошибка старта; порт занят — понятная ошибка с подсказкой (кто занял: `Get-NetTCPConnection`).
Диапазоны, которые проверяются при старте: `tv.port` — только 8001 (ws) или 8002 (wss + токен),
`tvlink.longPollSec` 5–60, `tvlink.stateHz` 1–10, `tvlink.commandTtlSec` ≥ 30; пустой `tv.ip` — не
ошибка (ТВ можно описать потом), но команды уровня ТВ будут честно отвечать 503 `UPSTREAM_DOWN`.

**Как считаются относительные пути** (важно при развёртывании): все относительные пути из конфига
(`bin/…`, `data/…`, `logs`, `config/core.generated.json`) разрешаются от **корня установки** — это
родитель каталога с конфигом, потому что конфиг штатно лежит в `<корень>\config\orc.config.json`
(раскладка — `docs/05` §5). Пример: `config\torrserver.binary = "bin/torrserver.exe"` при конфиге
`C:\tv\config\orc.config.json` означает `C:\tv\bin\torrserver.exe`, а `log.dir = "logs"` — `C:\tv\logs`.
Если конфиг положить в другой каталог (или прямо в корень), корнем станет сам этот каталог.
Проверить фактические пути можно по стартовому логу (`logs\orc-ГГГГММДД.log`, событие `orc запускается`
с полем `config`) и по наличию созданных каталогов `data\` и `logs\` рядом с `config\`.

---

## 4. Данные (SQLite, схема v1)

```sql
-- медиа
media_item(id TEXT PK, kind TEXT, title TEXT, orig_title TEXT, year INT, tmdb_id INT, imdb_id TEXT,
           overview TEXT, poster_local TEXT, backdrop_local TEXT, duration_sec INT, rating REAL,
           genres_json TEXT, created_at TEXT, updated_at TEXT);
media_source(id TEXT PK, media_item_id TEXT, type TEXT,            -- file | torrent
             path TEXT, size INT, mtime TEXT,                    -- для file
             torrent_hash TEXT, file_index INT,                  -- для torrent
             container TEXT, vcodec TEXT, acodec TEXT, width INT, height INT,
             bitrate_kbps INT, audio_tracks_json TEXT, sub_tracks_json TEXT, hdr TEXT);
torrent(hash TEXT PK, magnet TEXT, title TEXT, save_path TEXT, added_at TEXT, last_seen TEXT,
        state TEXT, progress REAL, down_bps INT, up_bps INT, seeds INT, peers INT,
        selected_file INT, quality TEXT);
playback(id TEXT PK, media_item_id TEXT, media_source_id TEXT, session TEXT, mode TEXT,
         started_at TEXT, ended_at TEXT, position_sec REAL, duration_sec REAL,
         dropped_frames INT, errors_json TEXT);
subtitle(id TEXT PK, media_source_id TEXT, lang TEXT, title TEXT, source TEXT,  -- file|embedded|opensubtitles
         format TEXT, path TEXT, vtt_path TEXT, is_default INT);
-- сеть и правила
net_rule_log(id INTEGER PK, ts TEXT, client_ip TEXT, domain TEXT, dst TEXT, port INT,
             protocol TEXT, rule_id TEXT, group_id TEXT, outbound TEXT, bytes INT);
net_event(id INTEGER PK, ts TEXT, kind TEXT, message TEXT, details_json TEXT);  -- рестарты ядра, kill-switch
setting(key TEXT PK, value_json TEXT);
job(id TEXT PK, kind TEXT, state TEXT, progress REAL, message TEXT,
    started_at TEXT, finished_at TEXT, result_json TEXT);
schema_version(version INT, applied_at TEXT);
```

Индексы: `media_item(tmdb_id)`, `media_source(media_item_id)`, `media_source(torrent_hash,file_index)`, `playback(media_item_id, started_at DESC)`, `net_rule_log(ts)`, `net_rule_log(domain)`.
Политика ретенции: `net_rule_log` — 14 дней (настройка), `playback` — бессрочно (это история просмотра), `media_source` для удалённых файлов — помечается `missing`, не удаляется сразу. Пометку ставит сам скан после успешного прохода по корню: файл, который не встретился и отсутствует на диске, получает `missing=1`; файлы вне обойдённых корней и найденные, но исключённые глобами, не трогаются.

Инкрементальный скан сравнивает `size` и `mtime` с точностью до наносекунд (`RFC3339Nano`): иначе файл с долями секунды считался изменённым на каждом проходе. Повторный скан не затирает обогащённые поля (описание, постер, длительность, рейтинг, TMDb ID) пустыми значениями — ни в режиме `incremental`, ни в `full`.

---

## 5. Playback Resolver (ядро логики)

### 5.1 Входы
`source` (файл/торрент-файл), дорожки (из `ffprobe` локально или через TorrServer `/ffp/<hash>/<id>`), `tvProfile` (док. 04), текущая загрузка канала/CPU, предпочтения пользователя (качество/экономия).

### 5.2 Алгоритм
```
1. Определить контейнер, видеокодек, аудиодорожки, битрейт, HDR, число каналов.
2. Проверить бюджет канала: bitrate * 1.15 ≤ maxLinkMbps * linkBudgetPercent/100?
      нет → кандидат на transcode (или явный отказ BITRATE_TOO_HIGH с предложением 1080p)
3. Контейнер/видео/аудио совместимы с профилем ТВ?
      да  → DIRECT (progressive, если контейнер это позволяет; иначе HLS-ремукс copy)
4. Видео совместимо, аудио — нет (или выбрана несовместимая дорожка)?
      да  → REMUX_VIDEO_COPY + TRANSCODE_AUDIO (aac, сохранить число каналов до 5.1)
5. Иначе → TRANSCODE (h264/hw, bitrate = min(исходный, бюджет), scale до 1080p при перегрузе)
6. Для торрентов: запросить preload (реально — `/stream?…&preload` мотора, §7; объём задают настройки TorrServer, явных «60 с» в его API нет), deadline на приоритет. Режим **direct** для торрента идёт не через HLS, а прямой отдачей с проксированием `/play` (§7): HLS/GST нужен только для remux/transcode.
7. Отдать сессию; при heartbeat-сигналах о дропах/буферизации — перевести в следующий режим (до 1 повышения).
```
Возвращаемое `mode` и `reason` фиксируются в `playback` — это наша аналитика «почему сработал транскод».

**Реализовано 29.10.2026 (ревью 10, C14).** Ограничения собираются все сразу, а режим берётся самый строгий (`direct < remux < transcode`); раннего `return` из ветки «HEVC в неподдерживаемом контейнере» больше нет — он пропускал проверки битрейта и HDR.

| Ограничение | Решение | Что уходит в ffmpeg |
|---|---|---|
| кодек ТВ не понимает (AV1, VP9, MPEG-4) | `transcode` (раньше — ошибка `UNSUPPORTED_FORMAT`) | H.264 (`-c:v libx264`/hw), `-maxrate`/`-bufsize` из бюджета |
| профиль/глубина цвета/DV вне декодера Tizen 3.0 (H.264 10/12-bit Hi10P, 4:2:2/4:4:4, Level > 5.1, > 4K, HEVC 12-bit, Dolby Vision Profile 5 / `dvh1` без HDR10/SDR BL) | `transcode` | 8-bit H.264 (`yuv420p`), `-maxrate`/`-bufsize`, `scale <= 1080p` |
| контейнер не из профиля (`containers`), кодек понимает (HEVC в AVI, H.264 в MPG) | `remux` | `-c:v copy` |
| звук не поддержан / `dts` без подтверждения (T-7) | не ниже `remux` | `-c:a aac -ac 2 -b:a 192k` |
| `bitrate × 1.15 > бюджет` | `transcode` | `-maxrate <бюджет>k -bufsize 2×` |
| `quality = "up1080"` при исходнике > 1080p | `transcode` | `scale=-2:'min(ih,1080)'`, `-maxrate`/`-bufsize` из бюджета |
| `quality = "save"` (экономия 20 Мбит/с) при `> 1080p`, неизвестном битрейте или `bitrate × 1.15 > 20 Мбит/с` | `transcode` | `-maxrate 20000k -bufsize 40000k`, `scale=-2:'min(ih,1080)'` |
| HDR (`smpte2084`/`arib-std-b67` из ffprobe) при `video.hdr10 != "true"` | `transcode` + `HDRToSDR` | `zscale=…,tonemap=hable,…` до масштабирования |
| любой `transcode` | — | `scale=-2:'min(ih,1080)'` (4K на CPU не тянет реальное время) |

Ограничения навешиваются и на **поднятый** режим (lift после `switch_mode`): иначе «транскод» по heartbeat шёл без `-maxrate`. HDR берётся из `color_transfer` ffprobe через `/ffp/<hash>/<id>` (§7); для локальных файлов при первом `POST /api/v1/play` (если `vcodec` пуст или `duration_sec == 0`) запускается ленивый `ffprobe` (таймаут 3 с) с кэшированием кодеков, битрейта, HDR и длительности в SQLite (если `ffprobe` не найден — мягкая деградация к безопасному режиму). Явно переданный `fileId > 0`, отсутствующий в раздаче, возвращает `404 NOT_FOUND` (`fileId == 0` по-прежнему выбирает крупнейший видеофайл).

### 5.3 Таблица решений (пример для UE49MU6100)
| Контейнер | Видео | Аудио | Решение |
|---|---|---|---|
| MKV | HEVC 10-bit | EAC3 5.1 | **direct** (через HLS-ремукс в TS) |
| MKV | HEVC | DTS 5.1 | remux (видео копия) + aac |
| MKV | AV1 | любое | transcode H.264 |
| MP4 | H.264 | AAC | **direct** progressive |
| MKV | HEVC, битрейт 80 Мбит | EAC3 | если канал ≥ 90 Мбит — direct; иначе — transcode до 45 Мбит (или отказ с подсказкой) |
| AVI | Xvid | MP3 | transcode H.264/AAC (или direct, если ТВ играет AVI — по профилю) |
| TS | HEVC | AAC | direct |

---

## 6. HLS-прокси (`internal/hls`)

1. **Сессия** = (source, mode, audioTrack, subs, startPosition, generation). Живёт до `/stop` или 30 с без heartbeat.
2. **Плейлист** от TorrServer (`/gst/<hash>/master.m3u8?index=<fileId>`) или от ffmpeg (`-f hls`) переписывается на наши URL. Вложенные пути (`seg/<n>.m4s`, `subs/<lang>.m3u8`, `init.mp4`) проходят через `GET /api/v1/hls/{session}/{file...}`; query upstream сохраняется, собственный токен orc upstream не передаётся, а внешние абсолютные адреса из плейлиста остаются без токена. Для TorrServer обязателен `index` выбранного файла (синонимы upstream: `id`/`fileID`); без него GST возвращает 400. Добавляется `#EXT-X-MEDIA` для дорожек/субтитров, если несколько языков.
3. **Сегменты**: отдаём по HTTP из кэша сессии (`data/cache/hls/<session>/`), храним последние `hlsCacheSegments` (12 = ~48 с). В аргументах ffmpeg это `-hls_list_size <n>` + `-hls_flags delete_segments`: плейлист скользящий, старые сегменты удаляет сам ffmpeg, ссылок на удалённые файлы в плейлисте нет. Дополнительно ffmpeg читает вход с `-re`: без этого он кодирует быстрее реального времени, окно проскакивает раньше, чем ТВ скачает сегменты, и `delete_segments` удалил бы ещё нужное.
4. **Тонемап HDR** (только transcode): при `HDRToSDR` в `-vf` первой идёт цепочка `zscale=t=linear:npl=100,format=gbrpf32le,zscale=p=bt709,tonemap=tonemap=hable:desat=0,zscale=t=bt709:m=bt709:r=tv,format=yuv420p`, затем `scale=-2:'min(ih,1080)'`. Порядок обязателен: уменьшать кадр до тонемапа нельзя. Тонемап требует ffmpeg со `zscale` (сборка с zimg); без него ffmpeg падает с `No such filter: 'zscale'` — это честнее, чем отдать HDR-поток на SDR-панель с блёклыми цветами.
5. **Keyframe-выравнивание**: для **transcode** задаём `-force_key_frames expr:gte(t,n_forced*4)` + `-hls_time 4` (флаги действуют только при перекодировании). Для **remux** (`-c copy`) границы сегментов берём от существующих keyframe: предварительно сканируем позиции (`ffprobe -show_frames -select_streams v -skip_frame nokey`), режем по ним, либо используем готовые TS-сегменты TorrServer (`/gst/<hash>/...`). Вариант `-hls_flags split_by_time` при `-c copy` даёт «дырявые» границы — применяем только осознанно и проверяем на ТВ (T-5).
6. **Задержка старта**: сессия считается «прогретой», когда есть первых 2 сегмента; до этого `/play` может вернуть 424 → клиент ждёт. Исключение — короткий файл: если ffmpeg уже дописал плейлист (`#EXT-X-ENDLIST`) и есть хотя бы один сегмент, поток готов (иначе клип на 2–3 секунды не запускался вовсе).
7. **Ошибки**: нет сегмента → держим запрос до 15 с → 503 `SOURCE_NOT_READY` (клиент показывает «буферизация», не роняет AVPlay); фатальная ошибка ffmpeg → 500 + событие в `net_event`/`playback.errors`. Повторный `/play` для работающей сессии → 409 `SESSION_RUNNING`; превышение `ffmpeg.maxConcurrent` → 503 `TOO_MANY_STREAMS`. Если ffmpeg не записал первые сегменты, процесс останавливается, а не остаётся жить до `/stop`.
8. **Токен в URL** считается на каждый запрос плейлиста/сегмента, а не запоминается при старте прокси: иначе после `POST /api/v1/auth/token/rotate` ТВ продолжал ходить со старым токеном и получал 401 на сегменты (чёрный экран) до перезапуска orc.
9. **«Пол» режима (mode lift и `forceMode`)**: `Resolver` помнит для источника (`t:<hash>:<fileId>` или `f:<sourceId>`) режим, до которого его уже поднимали по `switch_mode`, по явному `forceMode` (`remux` | `transcode`) в `POST /api/v1/play` или по `POST /api/v1/play/{session}/error` (`NO_VIDEO_TRACK` / `VIDEO_DECODE_FAILED` → сразу `transcode`, прочие ошибки — ступенчато `direct → remux → transcode`), и не опускается ниже 10 минут. Ограничения `-maxrate`/`scale <= 1080p` навешиваются и на поднятый транскод.
10. **Базовое смещение (`baseOffsetSec`) и `ffmpeg` поверх TorrServer HTTP**: для локальных файлов и для торрентов в режимах `remux`/`transcode` `orc` запускает локальный `ffmpeg` (для торрентов — поверх `GET /play/<hash>/<fileId>` с `-reconnect*` и скрытым заголовком `Authorization: Basic` при наличии; проксирование `/gst/` остаётся только fallback'ом при пустых `Path` и `InputURL`). При запуске `ffmpeg` с `-ss <startPositionSec>` (`StartSec > 0`) PTS сегментов начинается с нуля от точки старта, поэтому `PlayResponse.baseOffsetSec` возвращается равным `startPositionSec` (клиент не делает начальный `AVPlay.seekTo`, а считает позицию фильма как `baseOffsetSec + currentTimeMs/1000`). Для `direct` и для fallback-проксирования `/gst/` без `-ss` возвращается `baseOffsetSec: 0`.

---

## 7. Адаптер TorrServer (`internal/torrent`)

| Операция orc | Вызов TorrServer |
|---|---|
| добавить magnet/torrent | REST API TorrServer (`/torrents`, action=add), затем ожидание метаданных (поллинг с backoff до 30 с) |
| список раздач/статистика | `/torrents` (action=list — **голый массив** статусов; скорости/сиды — см. поля ниже) |
| одна раздача / поднятие из БД | `/torrents` (action=get — **один объект** статуса; неизвестный хэш — HTTP 404) |
| список файлов/дорожек | метаданные раздачи (action=get, `file_stats`) + **ffprobe по файлу**: `GET /ffp/<hash>/<id>` (есть не во всех сборках — только «лучшее усилие») |
| HLS-ремукс/транскод | `/gst/<hash>/master.m3u8?index=<fileId>`, затем `video.m3u8`, `init.mp4`, `seg/*.m4s`, `subs/*.m3u8`, `/gst/<hash>/heartbeat`; `index` обязателен для выбора файла |
| прямой поток (режим direct) | `GET /play/<hash>/<id>` — мотор качает куски по мере чтения и поддерживает Range; orc проксирует его на `:8002/api/v1/file/<sourceId>`, ТВ по-прежнему ходит только на наши адреса. Работает на штатном TorrServer без GST — это путь «смотреть, пока качается» |
| preload начала файла | `GET /stream?link=<hash>&index=<id>&preload` — настоящий прогрев кэша мотора (`torr.Preload`, объём = CacheSize × PreloadCache% в настройках TorrServer); запрос долгий, orc держит его в фоне. Запускается при добавлении раздачи, по `POST …/preload` и перед просмотром |
| удаление | `/torrents` (action=**rem** — мотор + БД + кэш). action=drop удалением НЕ является: только выгружает из памяти, раздача из БД возвращается в список |
| настройки (битрейт, HW, HDR→SDR) | `GET/POST /gst/settings`, `GET/POST /settings`, `GET/POST /storage/settings` |
| управление сессиями GStreamer | `/gst/remove?hash=<hash>` (хеш обязателен: без него — 400 и сессия остаётся жить), `/gst/echo` |
| загрузка `.torrent`-файла | `POST /torrent/upload` (ответ — один объект статуса) |
| очистка кэша кусков | `POST /cache` (action) |
| отметка «просмотрено» | `POST /viewed` |
| health | **`GET /echo`** (штатный TorrServer); `/gst/echo` — только у GST-форка |
| поиск | Torznab-эндпоинты TorrServer/Jackett |

**Формы ответов и поля** (сверено с исходниками YouROK/TorrServer, ревью 25.10.2026 —
`docs/specs/review-2026-10-25-full.md`): `action=list` отвечает массивом `[...]`,
`action=get/add` и upload — одним объектом `{...}`, обёртки `{"torrents":[...]}` у
штатного TorrServer нет. В статусе (`server/torr/state/state.go`) скорости —
`download_speed`/`upload_speed` числа с плавающей точкой (байт/с), сиды —
`connected_seeders`, пиры — `total_peers`/`active_peers`, поля `progress` нет
(прогресс = `loaded_size/torrent_size`), нули опускаются (`omitempty`). Раздача
«только в БД» (`stat=5`) поднимается запросом `action=get`, но **асинхронно**: первый
get ещё отвечает статусом из БД, настоящие числа видны со следующего опроса. Мотор
выгружает нечитаемую раздачу из памяти по `TorrentDisconnectTimeout` (по умолчанию,
и при ноле, — 30 с; `server/settings/btsets.go`), поэтому живой список orc касается
**каждой** раздачи через get не реже раза в ~5 с (дроссель на хэш): пока «Загрузки»
открыты, раздачи остаются в моторе с настоящими пирами/сидами; экран закрыли —
опрос прекратился, и мотор сам всё выгрузит. Поднятая, но не читаемая раздача куски
не тянет: качают только читатель (`/play`, `/stream`) и preload — поэтому после
добавления раздачи orc сам запускает preload крупнейшего файла. Подробности и
полевая история — `docs/specs/review-2026-10-25-live-downloads.md`.

Обязательства:
* версия TorrServer **фиксируется в `bin/`** и в `config` (`torrserver.version`); апдейт — только осознанно, с прогоном тестов `internal/torrent`;
* авторизация: TorrServer слушает **только 127.0.0.1**, логин/пароль включён, наружу не виден;
* наблюдение: проверка `GET /echo`; недоступность → `degraded` в `/health` и подсказка в UI
  (в текущей сборке orc **не перезапускает** TorrServer — это делает задача Планировщика Windows `torrserver`
  из `tools\install-services.ps1` либо ручной запуск; см. `docs/10` §8);
* контракт завернут в интерфейс `TorrentEngine` — при смене мотора меняется один пакет.

---

## 8. Правила маршрутизации и управление ядром (`internal/net`) — ADR-11

1. **Вход:** `rules.json` (наш формат, док. 09 §6.3) + профили VPN из `config/vpn-profiles/`.
2. **Генератор:** валидирует (дубликаты, перекрытия, синтаксис доменов/IP), строит `core.generated.json`:
   * TUN inbound (`auto_route`, `strict_route`, `sniff`), DNS-модуль с split-резолвом,
   * отсечки: `ip_is_private`/`ip_cidr` LAN/multicast → `direct` — **жёстко, не редактируется из UI**,
   * outbound: `direct`, `block`, по одному на VPN-профиль,
   * правила из `rules.json` в порядке следования; `final` = `defaults.unknown`.
3. **Жизненный цикл:** старт при загрузке orc (если `core.autoStart`), перезапуск при изменении правил/профилей, остановка по кнопке «Пауза маршрутизации».
4. **Kill-switch:** при падении ядра — fail-closed остановкой наших служб (DNS/HLS) и уведомлением в морде; **параметры маршрутизации Windows (`IPEnableRouter`, `NetIPInterface -Forwarding`) не трогаются никогда** — на ПК работает VPN/прокси-ПО (Throne), для которого проброс ломает интернет (см. `docs/09` §5 и ADR-19 в `docs/03`).
5. **Логи ядра:** читаем stdout/stderr sing-box, пишем `logs/core.log`; опционально парсим `connections` (если включён `experimental.clash_api`) → `net_rule_log` для UI.
6. **Проверка здоровья:** каждые 30 с: TCP-запрос через ядро к контрольному адресу; при провале — ограниченное число перезапусков с backoff (5 с → 15 с → 60 с).

---

## 9. DNS-сервис (`internal/dns`)

* UDP+TCP `:53`, только от `dns.allowCidr`; остальным — `REFUSED`.
* Порядок обработки: локальные записи (`orc.local`, имена из конфига) → blocklist (реклама/телеметрия, по домену/регекспу) → группа `vpn` (резолв через апстрим VPN-профиля) → апстрим-обычный → кэш (TTL из ответа, min 30 с, max 600 с).
* Отдаёт только A/AAAA/CNAME/TXT/HTTPS? — базово A/AAAA/CNAME/PTR; остальные типы — форвард апстриму.
* Журнал: `time, client, qname, qtype, rule, group, answer, ms` (пишется в `net_rule_log` с `protocol="dns"`), ротация 14 дней.
* Фейл-сейф: если DNS-сервис не поднялся — orc всё равно стартует, но `/health` = `dns: down` и UI показывает предупреждение (ТВ без DNS = без интернета).
* DoH/DoT на ТВ — проверяем на прошивке (T-10); если есть и мешает — блокируем исходящий 853/DoH-домены в ядре.

---

## 10. Каталог и сканер (`internal/catalog`, `internal/scan`)

* **Сканер (сейчас — `internal/fsmedia/scan.go`):** обход `files.roots` (искл. `excludeGlobs`),
  шаблоны — по правилам `path.Match` с поддержкой `**` и хвоста пути: `**/sample/**` исключает
  каталог `sample`, но не файл `Dune.Sample.Movie.mkv`; `D:\Movies\Private\**` работает и с
  путём Windows (разделители нормализуются); фильтр по расширениям, запись в `media_source`/`media_item` пачками по 200 в транзакции,
  детерминированные id (`f_`/`m_` + sha256 пути), режимы `incremental` (пропуск неизменённых по
  `size`+`mtime`) и `full`; пустые `roots` → честная ошибка, а не «найдено 0». Полноценный
  `internal/scan` с ffprobe и TMDB — Sprint 4.
* **Определение «фильм/сериал/эпизод»** парсером имён (год, `S01E02`, качество, источник), NFO (если есть) как приоритетный источник, ffprobe — **только для новых/изменённых файлов** (кэш по `path+size+mtime`).
* **Сопоставление:** запрос TMDB (кэш в SQLite, TTL 30 дней), уверенность ≥ 0.8 → автопривязка; ниже — «требует внимания» в веб-морде (ручная привязка).
* **Торренты:** после добавления раздачи файл(ы) проходят тот же парсер; метаданные карточки подтягиваются; в UI раздача отображается как «источник» карточки.
* **Постеры:** скачиваем и ресайзим под 1280×720 (сохраняем оригинал для веб-морды) → `data/posters/`; лимит кэша по `cacheCleanupDays`.
* **Инкремент:** `mode:"incremental"` — только новые/изменённые файлы и раздачи; полный скан — по расписанию `jobs.scanCron`.

---

## 11. Субтитры (`internal/subtitles`)

1. Внешние файлы рядом с видео (`*.vtt`, `*.srt`, `*.ass`, `*.ssa`, `*.<lang>.<ext>` внутри `files.roots`, без символьных ссылок) — берём в первую очередь и ставим выше встроенных дорожек.
2. Встроенные текстовые дорожки (`subrip`/`srt`, `ass`/`ssa`, `webvtt`, `mov_text`, `text`; растровые PGS/VobSub пропускаются) обнаруживаются через `ffprobe` и извлекаются по запросу через `ffmpeg -nostdin -y -i <path|url> -map 0:<idx>` → канонический WebVTT (векторные рисунки ASS `\p1` отбрасываются, шрифты ASS теряем — в подписи дорожки добавляется «упрощённое оформление»).
3. Кодировки: на чистой stdlib снимаем BOM (UTF-8 / UTF-16 LE / UTF-16 BE), эвристически различаем Windows-1251 и Windows-1252, приводим к валидному UTF-8 и `\n`.
4. Отдаём на `:8001` (`GET /api/v1/subs/{session}/{lang}`, `.vtt`, `.json`) либо полный WebVTT через `http.ServeContent` с поддержкой `Range` (`206 Partial Content`, `Content-Type: text/vtt; charset=utf-8`), либо окно `?from=<sec>&to=<sec>` в абсолютной шкале фильма, либо JSON-массив `{start,end,text}`.
5. Кэш: `data/subtitles/<sha256>.vtt` (ключ включает путь/хеш раздачи, размер и `mtime` в наносекундах); при изменении исходного файла ключ обновляется, а устаревший `.vtt` удаляется.
6. Язык: тег дорожки → `NormalizeLang` (`rus/ru/russian/ru-RU` → `ru`, суффиксы `ru-forced`, `ru-2`); приоритет по умолчанию — `subsTrack` из `/play` (если не `off`), затем нефорсированная `ru`, затем `default` контейнера, затем первая дорожка.

---

## 12. Задачи (`internal/jobs`)

| Задача | Триггер | Что делает | Ограничение |
|---|---|---|---|
| `library_scan` | вручную/крон | обход + ffprobe + сопоставление | 1 одновременно, пауза при активном транскоде |
| `poster_prefetch` | после сопоставления | скачивание/ресайз постеров | 4 параллельно |
| `torrent_preload` | `/play` | приоритет первых секунд (deadline) | не более 2 на раздачу |
| `hls_cache_cleanup` | крон/по событию | удаление сессий старше 1 ч | — |
| `cache_cleanup` | крон | кэш постеров/субтитров/логов | по `cacheCleanupDays` |
| `core_healthcheck` | таймер 30 с | см. §8.6 | — |

Все задачи пишут статус в память и в таблицу `job` из схемы §4 (её же использует `GET /api/v1/jobs/{id}`).

---

## 13. Логи, метрики, диагностика

* **Логи:** `logs/orc-YYYY-MM-DD.log`, JSON-строки (`slog`): `time, level, msg, component, reqId, …`; `logs/ffmpeg-<job>.log`. При `log.connectionsLog=true` Range-запросы ТВ к торрентам логируются с `sourceId`, хешем, `fileId`, статусом, `Range`, `Content-Range`, `Content-Type`, количеством отданных байт, длительностью и ошибкой записи; события связываются с `session` по сообщению `сессия воспроизведения запущена`. Ошибки открытия/проксирования пишутся независимо от настройки. События `player-*` с ТВ сохраняются в дневной журнал с безопасным JSON-контекстом и видны в панели `Клиент ТВ`.
* **Метрики (в `/api/v1/debug/metrics`, для веб-морды):** активные сессии, кэш HLS (МБ), RAM/CPU процессов (orc/TorrServer/ffmpeg/sing-box), время старта видео (гистограмма), доля дропов, число перезапусков ядра, топ доменов по правилам.
* **Диагностический бандл** (`POST /api/v1/debug/bundle`): zip с конфигами, хвостом логов, `net/status`, версиями — **токены, ключ TMDB, пароли TorrServer и содержимое VPN-профилей вырезаются/маскируются** (см. §16).
* **Миграции БД:** только вперёд (`--migrate`), автоматически при старте службы; перед миграцией существующей базы orc делает согласованный снимок `library.db` в `data/backup/` (последние 5 копий) через `VACUUM INTO`, а не копированием файла: при журнале WAL подтверждённые записи лежат в `library.db-wal`, и побайтовая копия `.db` их не содержит. Снимок сначала пишется во временный файл и атомарно переименовывается. На обычном старте (схема актуальна) новых копий нет. Тот же принцип в `tools/backup.ps1`: `bin\sqlite3.exe … "VACUUM INTO …"`, иначе — копия `.db` вместе с `-wal`/`-shm` и предупреждение.
* **Трассировка запроса:** заголовок `X-Req-Id` от клиента попадает во все логи, включая вызовы TorrServer/ffmpeg.
* **Маскирование секретов в логах (`internal/log`).** Два инструмента с разным контрактом:
  * `RedactText` — построчный редактор текста (ошибки клиентов, URL, `fmt`-строки). Маскирует значение до конца строки вместе со схемой (`Bearer`/`Basic`/`Digest`) для `Authorization`, `Proxy-Authorization`, `X-Api-Key`; так же для `Cookie`/`Set-Cookie`. Та же «`=`»-форма тех же имён (`authorization=…`, `x-api-key=…`, `proxy-authorization=…`, `cookie=…`, `set-cookie=…`) и JSON-подобные записи `"authorization": "…"`.
  * `RedactJSON` — структурное маскирование для диагностического бандла и `slog`-полей; сохраняет структуру и соседние поля.
  * Ограничения `RedactText`, принятые осознанно: (1) для query-значений (`?token=`, `&key=`, `secret=`) разделители — `&`, пробел, `#`, кавычки, а `;` и `,` считаются частью значения (ключ может их содержать); (2) в inline-записи вида `Authorization: Bearer tok, status=401` хвост скрывается вместе со значением — безопасность выше удобства чтения; (3) `RedactText` не парсит структуру: в многопольной строке `{"note":"Authorization: Bearer abc","keep":"ok"}` останется `{"note":"Authorization: ***"}`, поля после значения теряются — для структур вызывать `RedactJSON`.
  * Замыкающие кавычки и скобки внешнего синтаксиса (`Authorization: Bearer "tok"` → `Authorization: ***"`) сохраняются; кавычки внутри Digest-креденшела частью значения считаются.

---

## 14. Тестирование

| Уровень | Что проверяем | Как |
|---|---|---|
| unit | resolver (все ветки по таблице §5.3), парсер имён, конвертер субтитров, генератор правил | `go test ./...` |
| contract | адаптер TorrServer на фикстурах ответов + живой smoke-тест | `-tags integration` |
| e2e (локально) | `/play` → плейлист → первые сегменты для 3 файлов (mp4/aac, mkv/hevc/eac3, mkv/hevc/dts) | скрипт на Go + ffmpeg-заглушка |
| e2e (живой ТВ) | матрица §6 док. 03 | вручную по чек-листу |
| нагрузка | 3 одновременных 4K-сессии + скан библиотеки | `tools/loadtest.go` |

Обязательные «моки» для разработки без ТВ: `--mock-tv-profile=ue49mu6100`, `--mock-torrent=<папка с файлами>`, `--dry-run-ffmpeg` (печатает команды).

---

## 15. Производительность и ресурсы

| Сценарий | CPU | RAM (orc+ядро) | Диск |
|---|---|---|---|
| 3 × direct/remux 4K | < 10 % | ~120 МБ | кэш HLS ~200 МБ |
| 1 × transcode 4K→H.264 (NVENC) | 5–15 % | +250 МБ (ffmpeg) | +1 ГБ/час |
| 1 × transcode 4K→H.264 (CPU x264 medium) | 60–100 % | +400 МБ | +1 ГБ/час |
| скан 5 000 файлов | пики 20 % | ~200 МБ | +ffprobe-кэш |

Ограничители: `ffmpeg.maxConcurrent` (по умолчанию 2), лимит сессий (по умолчанию 2 на ТВ-клиента), пауза фоновых задач при активном транскоде.

---

## 16. Безопасность

1. Только LAN: `auth.allowLanOnly = true` → отказ в обслуживании запросов не из локальных подсетей.
2. Токен в заголовке; сравнение — `subtle.ConstantTimeCompare`.
3. Торрент-движок и ядро — только loopback, логин/пароль.
4. Логи не содержат токены/ключа TMDB/пароли VPN (маскируются при записи).
5. Разрешённые корни файлов — только из конфига; защита от path traversal (`filepath.Clean` + префиксная проверка).
6. Ограничение скорости отдачи для «полки» — опционально (защита от «качалки» на ТВ).
