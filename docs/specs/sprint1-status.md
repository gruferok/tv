# Sprint 1 — статус (каркас + деплой)

**Дата:** 15.10.2026 · **Ветка:** `arena/e73caad6-tv` · **Этап:** код, Sprint 1 (по `docs/03` §3)
**Проверка:** харнесс `tools/code-review` — 15 агентов, итог **0 блокеров / 0 важных / 0 мелких**,
12 «к сведению» (это запланированные на Sprint 2/4/6 заглушки и ещё не используемые группы API).
**Развёртывание:** [`DEPLOY.md`](../../DEPLOY.md) — пошаговая инструкция от чистого Windows до
приложения на ТВ (включая то, чего в этой версии ещё нет: DNS, ядро, каталог).

---

## 1. Что сделано

### Сервер (Go, `cmd/orc` + `internal/*`)

| Пакет | Что внутри |
|---|---|
| `cmd/orc` | точка входа: флаги, graceful shutdown, установка службы Windows / systemd-подсказка |
| `internal/config` | `orc.config.json` по `docs/06` §3, валидация, токен, профиль ТВ `UE49MU6100` |
| `internal/log` | slog + JSON по дням, кольцо 500 записей для API, маскировка секретов |
| `internal/store` | SQLite (WAL, миграции, бэкап), репозитории библиотеки/раздач/сессий/настроек |
| `internal/jobs` | очередь фоновых задач с прогрессом (скан, постеры, preload) |
| `internal/fsmedia` | «полка»: разрешённые корни, листинг, Range-раздача файлов |
| `internal/hls` | HLS-прокси: master/media-плейлисты, сегменты, keyframe-выравнивание |
| `internal/playback` | Resolver (direct/remux/transcode) + реестр сессий |
| `internal/torrent` | клиент TorrServer (loopback), magnet/torrent, preload, удаление с кэшем |
| `internal/api` | HTTP API на трёх листенерах (`:8000` API/UI, `:8001` HLS, `:8002` файлы) |
| `web/` | веб-морда для ПК (embed): состояние, раздачи, файлы, сеть-заглушка |

Работающие ручки: `health`, `tv-profile`, `config` (GET/PUT), `jobs/{id}`, `meta/schema`,
`files`, `library/scan`, `continue`, `history`, `favorites`, `torrents` (+`upload`, `preload`,
удаление с `dropCache`), `play`, `progress`, `play/{s}/heartbeat|stop|error`, `art/{name}`,
`logs`, `auth/token/rotate`, `debug/metrics`, `debug/bundle` (zip без секретов), `file/{id}`,
`hls/{session}/{file}`.
Заглушки `501` (по плану): `home`, `catalog/*`, `search`, `subs/*`, `net/*`.

### Клиент ТВ (ES5, `.wgt`)

* `client/index.html` — слои `#video / #layer-overlay / #layer-view / #layer-menu / #layer-modal`;
* `client/loader.js` — «тонкий загрузчик»: порядок модулей в одном месте;
* `client/css/base.css` — тема на px, без CSS-переменных, grid и sticky;
* `client/js/` — `theme`, `keys` (карта пульта + `registerKeyBatch`), `store` (адрес/токен,
  настройки, позиции, учёт кэша постеров 48 МБ), `api` (XHR, таймауты 10/30/15 с, `X-Req-Id`),
  `ui` (примитивы, список и карусель с окном рендера), `focus` (геометрия, стек групп),
  `player` (AVPlay-цикл), `subs` (свой оверлей WebVTT), `vkbd` (виртуальная клавиатура), `net` (диагностика);
* `client/js/views/` — `home`, `files`, `downloads` (+ экран файлов раздачи), `catalog`,
  `search`, `card`, `settings`, `player`;
* `client/config.xml` (id `Jellyfin01.App`, `required_version 3.0`, privilege `tv.inputdevice`,
  `allow-navigation` подставляет сборка), `client/es5-banned.json` — единственный источник
  запретов, `client/tools/lint-es5.js` — линт-гейт сборки, `client/assets/icon.png` (заглушка-иконка),
  `client/version.json`, `client/package.json`.

### Скрипты (`tools/`)

`build-client.ps1` (линт-гейт → бандл → `config.xml` с версией и адресом → `tizen package` → `client/dist/orc-tv.wgt`),
`deploy.ps1` (sdb connect → install → run), `install-services.ps1` (службы orc и TorrServer,
файрвол только для локальной подсети, маршрутизация IPv4), `net-check.ps1` (8 проверок контура,
`-Json` для отчёта), `backup.ps1` (zip конфигов/БД/логов, хранение 8 версий), `tv.env.example`.

---

## 2. Как собрать и запустить

```powershell
# сервер (Windows)
go build -o bin\orc.exe .\cmd\orc
.\bin\orc.exe --config config\orc.config.json      # первый запуск создаёт токен в конфиге

# клиент
Copy-Item tools\tv.env.example tools\tv.env        # указать TV_IP и ORC_HOST
.\tools\build-client.ps1 -Version 0.4.2            # → client\dist\orc-tv.wgt
.\tools\deploy.ps1                                 # поставить и запустить на ТВ

# службы и сетевой контур
.\tools\install-services.ps1 -OrcPath C:\tv\bin\orc.exe -Config C:\tv\config\orc.config.json
.\tools\net-check.ps1
```

На ТВ: Dev Mode (меню приложения → 12345 → Developer mode, перезагрузка), партнёрский сертификат
в Tizen Studio, шлюз и DNS телевизора — адрес ПК (`docs/10` §1, §12).

---

## 3. Верификация (как проверялось)

```
python3 tools/code-review/runner.py --jobs 8 --snapshot sprint1-client
```

14 агентов, каждый — отдельный процесс в изолированной копии репозитория, проверка идёт
по контракту из `docs/`:

| Агент | Мандат |
|---|---|
| C01 | структура пакетов по `docs/06` §2, состав `client/` и `tools/` |
| C02 | Go-парсинг (tree-sitter): синтаксис, импорты |
| C03 | символы: неизвестные квалификаторы, дубли с учётом build-тегов |
| C04 | маршруты кода ↔ `docs/08` |
| C05 | ключи конфига ↔ `docs/06` §3 |
| C06 | SQL ↔ `docs/06` §4 |
| C07 | ES5 клиента по `client/es5-banned.json` |
| C08 | вызовы клиента ↔ таблица маршрутов сервера |
| C09 | адреса и порты (`docs/08` §0, `docs/09`) |
| C10 | TorrServer и sing-box: только проверенные маршруты и ключи |
| C11 | PowerShell: канонический набор, балансы, отсутствие хардкода адресов |
| C12 | безопасность: токен, loopback TorrServer, корни файлов, секреты в логах |
| C13 | AVPlay-цикл: `open/prepareAsync/setListener/stop`, смена режима, seek |
| C14 | константы кода ↔ документы (макс. битрейт, порты, сегменты) |
| C15 | внутренний API клиента: `ORC.<модуль>.<метод>` против определений (ловит опечатки, из-за которых экран падает в рантайме) |

История прогонов по этому этапу: 47 → 19 → 14 → **8** замечаний, все важные закрыты.

**Найдено и исправлено по итогам верификации (две правки — в самом харнессе, потому что
расхождение было ложным):**

1. `internal/api/server.go` — маршруты `art/{name}`, `continue`, `history`, `favorites`,
   `logs`, `auth/token/rotate`, `torrents/upload` числились в `docs/08`, но не были
   зарегистрированы: реализованы (`internal/api/h_art.go`, `h_library.go`, `h_admin.go`).
2. `GET /api/v1/torrents` — сервер отвечал объектом `{torrents, downBps, upBps}`, а `docs/08` §4
   обещает массив раздач. Верна документация (контракт уже согласован): сервер приведён к массиву,
   веб-морда и клиент считают итоговые скорости сами.
3. `debug/bundle` — в коде был JSON, в `docs/08` §8.1 — zip: реализован zip без секретов.
4. `DELETE /torrents/{hash}` — параметр приведён к документированному `dropCache=true`.
5. `POST /library/scan` — тело приведено к `{roots, mode}` (`docs/08` §3).
6. `POST /play` — клиент больше не отправляет недокументированное поле `quality` (профиль
   качества сервер учитывает сам, `docs/07` §7).
7. `client/js/player.js` — в первой версии не вызывался `prepareAsync()`: поток не готовился
   (нашёл агент C13 при разборе AVPlay-цикла, повторно проверено агентом после правки).
   Добавлен вместе с `setListener` и `onprepared`.
8. `client/es5-banned.json` — правило `async` ловило свойство `script.async` (находка C07) (оно есть в M47):
   правило уточнено до ключевого слова (`async function`, `async (`); гейт после правки
   по-прежнему падает на `const`, `=>`, `async function`, `await`, `fetch` (проверено мутацией).
9. `client/tools/lint-es5.js` — убран shebang (ES5-парсер его не понимает) и добавлена
   терпимость к отсутствующим каталогам.
10. Новый агент C15 нашёл, что позиция просмотра не сохранялась локально (`ORC.store.setResume`
    не вызывался) и учёт кэша постеров не велся: теперь позиция пишется при батчах прогресса,
    выходе из плеера и очищается на финале, а `ORC.ui.poster` считает кэш и предупреждает
    при достижении 48 МБ (docs/07 §10).

Мутационная проверка линт-гейта: файл с `const`/`=>`/`async function`/`await`/`fetch`
останавливает сборку (5 нарушений, код возврата 1).

---

## 4. Что осталось (следующие спринты, по `docs/03`)

* **Sprint 2:** playback через TorrServer `/gst/...`, HLS-прокси с keyframe-выравниванием
  (каркас есть), субтитры-ручка `subs/{session}/{lang}.vtt`, `internal/subtitles`;
* **Sprint 3:** экраны раздач/файлов довести до полного UX (preload, приоритеты);
* **Sprint 4:** `internal/catalog`, `internal/scan`, `internal/search` + ручки `home`,
  `catalog/*`, `search`, постеры (`art` уже отдаёт файлы из `data/posters`);
* **Sprint 5:** обновление бандла с orc (ADR-9) — нужен отдельный эндпоинт раздачи бандла,
  его нет в `docs/08`; предлагаю согласовать и добавить в спеку до реализации;
* **Sprint 6:** `internal/corectl`, `internal/dnssrv`, `internal/netwatch` и ручки `net/*`;
* иконка `client/assets/icon.png` — временная заглушка, заменить на нарисованную.

**Историческое состояние стенда на дату отчёта:** Go-тулчейна и Tizen CLI в образе не
было, поэтому Go-код проверялся парсером, а `.wgt` не собирался. Это не инструкция
передать сборку заказчику: агент должен сначала установить доступный тулчейн и выполнить
сборку/тесты локально. На реальном ТВ остаются только аппаратные проверки.

---

## 5. Правки, сделанные при подготовке инструкции по развёртыванию (16.10.2026)

При написании [`DEPLOY.md`](../../DEPLOY.md) проверялось главное требование: «инструкция и код
не должны расходиться, иначе развернуть не получится». Нашлось расхождение и две мелочи:

1. **`internal/config/config.go` — каталог отсчёта относительных путей.** Было: относительные пути
   разрешались от каталога конфига, то есть при штатном `C:\tv\config\orc.config.json` получались
   `C:\tv\config\bin\ffmpeg.exe`, `C:\tv\config\logs`, `C:\tv\config\data\library.db` — это
   противоречило раскладке `docs/05` §5 (`C:\tv\bin`, `C:\tv\data`, `C:\tv\logs`), `.gitignore`
   и значениям по умолчанию в скриптах (`install-services.ps1 -TorrServerDb C:\tv\data\...`,
   `backup.ps1 -Config C:\tv\config -Data C:\tv\data -Logs C:\tv\logs`). Стало: **корнем установки
   считается родитель каталога с конфигом** (если каталог называется `config`), иначе — сам каталог
   конфига. Правило зафиксировано в `docs/06` §3 и в `DEPLOY.md` §2; поведение предсказуемо и для
   нестандартного расположения конфига.
2. **`config/orc.config.example.json`** — пример со всеми полями и значениями по умолчанию
   (сверено с тегами структур `internal/config`): нужен, чтобы инструкция ссылалась на один
   канонический образец, а не на пересказ.
3. **Мелочи клиента и сборки:** `client/package.json` — скрипт `bundle` собирал `js/app.js`
   вместо `loader.js` (верен `loader.js`: он задаёт порядок модулей); в `client/js/vkbd.js` из
   `applyKey` убран мёртвый код (`var node = state.inputNode; if (node) { … }`).

Правки 2–3 не затрагивают контрактов; правка 1 меняет только раскладку каталогов на диске
(данные и логи ложатся рядом с `config\`), проверена анализом вызовов `cfg.Resolve` по всем
пакетам и внесена в отчёт о развёртывании. После правок повторно прогнаны линт ES5 и харнесс
верификации — см. отчёт `docs/specs/code-review-report.md`.
