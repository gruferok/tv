# Развёртывание orc с нуля на своём железе (Windows + Samsung Tizen)

**Кому адресовано:** вам или вашему агенту, который будет разворачивать проект на домашнем ПК
с нуля — от чистого Windows до работающего приложения на телевизоре.
**Что это:** полная инструкция «как из этого архива получить работающую систему».
**Версия кода:** Sprint 1 (16.10.2026), ветка `arena/e73caad6-tv`, HEAD `f3653d6`.
**Читать рядом:** `docs/10-operations-manual.md` (эксплуатация), `docs/06-server-spec.md`
(спецификация сервера), `docs/07-client-spec.md` (клиент), `docs/08-api-spec.md` (API),
`docs/09-network-policy-spec.md` (сетевой контур), `docs/specs/sprint1-status.md` (что сделано).

---

## 0. Что получится в итоге

```
Телевизор Samsung UE49MU6100 (Tizen 3.0)
  приложение orc TV (.wgt): меню, пульт, AVPlay-плеер, список файлов, раздачи, настройки
        │  HTTP/JSON + HLS по локальной сети
        ▼
ПК с Windows: сервер orc (Go, одиночный orc.exe)
        ├─ :8000  API + веб-морда (панель управления в браузере)
        ├─ :8001  HLS-потоки (в т.ч. через ffmpeg для локальных файлов)
        ├─ :8002  раздача файлов с диска (HTTP Range)
        └─ :8090  TorrServer (только loopback) — торренты, стрим по ходу загрузки
```

### 0.1. Что уже работает в этой версии (Sprint 1)

| Работает | Как проверить |
|---|---|
| Сервер `orc`: API, веб-морда, БД SQLite, логи, задачи, раздача файлов, HLS-прокси | `GET /api/v1/health`, `http://localhost:8000` |
| Торренты через TorrServer: список, добавление magnet/.torrent, preload, удаление, плейлист | веб-морда → «Раздачи»; ТВ → «Загрузки» |
| Просмотр локальных файлов с диска ПК (Range, HLS через ffmpeg) | веб-морда → «Файлы»; ТВ → «Файлы» |
| Клиент ТВ: меню, фокус пульта, экраны «Файлы», «Загрузки», «Настройки», плеер AVPlay, субтитры-оверлей, виртуальная клавиатура, позиции просмотра | приложение на ТВ |
| Скрипты: сборка `.wgt`, установка на ТВ, службы Windows, проверка сети, бэкап | `tools\*.ps1` |

### 0.2. Чего ещё НЕТ (важно, чтобы не искать несуществующие проблемы)

| Не реализовано | Как проявляется | Когда будет |
|---|---|---|
| **DNS-сервер на ПК (`:53`)** | `health.dns = "unknown"`, порт 53 не слушается | Sprint 6 |
| **Ядро sing-box: VPN/direct/block, правила трафика** | `health.core = "unknown"`, `/api/v1/net/*` отвечает `501 NOT_IMPLEMENTED` | Sprint 6 |
| **Каталог, поиск, TMDB, постеры** | экраны ТВ «Каталог»/«Поиск» и веб-морда показывают «ещё не реализовано»; `/api/v1/home`, `/catalog/*`, `/search` → `501` | Sprint 2–4 |
| Транскод тяжелых случаев (HEVC→H.264, HDR→SDR, аудио-дорожки) | включаются только базовые режимы `direct`/`remux` | Sprint 3–5 |
| Авто-обновление клиента с ПК без переустановки | версия `.wgt` обновляется вручную (`build-client.ps1` + `deploy.ps1`) | Sprint 5 |
| Правила `rules.json`, профили VPN | файлы не читаются; кладите их позже | Sprint 6 |

> **Главное следствие для сети.** Пока нет DNS-сервера и ядра, **шлюз и DNS телевизора должны
> остаться как есть (роутер)**. Не переводите ТВ на «шлюз = ПК» из `docs/10` §4 — без ядра и DNS
> телевизор останется без интернета. Сетевой контур включается только в Sprint 6, порядок — в
> `docs/09-network-policy-spec.md`.

---

## 1. Требования

| Что | Зачем | Минимум | Где взять |
|---|---|---|---|
| Windows 10/11 x64, права администратора | службы, файрвол, порты | — | уже есть |
| **Go 1.22+** | собрать `orc.exe` из исходников | 1.22 | <https://go.dev/dl/> (msi) или `winget install GoLang.Go` |
| **Node.js 18+** | линт-гейт клиента, сборка бандла | 18 | <https://nodejs.org/> или `winget install OpenJS.NodeJS.LTS` |
| **TorrServer** | торренты и стрим по ходу загрузки | v1.2.x+ | <https://github.com/YouROK/TorrServer/releases> → *TorrServer-windows-amd64.exe* |
| **ffmpeg + ffprobe** | HLS для локальных файлов (ремукс) | 6.x+ | <https://www.gyan.dev/ffmpeg/builds/> (essentials) или `winget install Gyan.FFmpeg` |
| **Tizen Studio + TV Extensions + Samsung Certificate Extension** | собрать и подписать `.wgt` | 4.6 или 5.x | <https://developer.samsung.com/smarttv/develop/getting-started/setting-up-sdk/installing-tv-sdk.html> |
| JDK для Tizen Studio | установщик Tizen требует Java | как скажет инсталлятор (для 4.6 — JDK 8/11, для 5.x — JDK 17) | <https://adoptium.net/> |
| Телевизор Samsung UE49MU6100, кабель LAN, пульт | приёмник | — | уже есть |

Не нужно для Sprint 1: `sing-box.exe`, VPN-профили, ключ TMDB, `rules.json`.

Интернет на ПК нужен только на этапе установки (скачать Go/Node/TorrServer/ffmpeg/Tizen Studio)
и один раз при `go mod tidy` (скачивается драйвер SQLite).

---

## 2. Раскладка каталогов (соблюдать!)

Все относительные пути из конфига считаются от **корня установки**, а корнем считается родитель
каталога `config\` (см. `docs/06` §3, `docs/05` §5). Поэтому штатная раскладка такая:

```
C:\tv\                                  ← корень установки = корень репозитория
  config\orc.config.json                ← конфиг (создаётся сам при первом запуске)
  config\orc.config.example.json        ← пример со всеми полями (из репозитория)
  bin\orc.exe, bin\torrserver.exe, bin\ffmpeg.exe, bin\ffprobe.exe
  data\library.db, data\posters\, data\cache\hls\
  logs\orc-2026-10-16.log, logs\ffmpeg-*.log
  client\                               ← исходники приложения ТВ
  tools\                                ← скрипты сборки/деплоя + tools\tv.env
  docs\                                 ← эта документация
```

Например, `ffmpeg.path = "bin/ffmpeg.exe"` при конфиге `C:\tv\config\orc.config.json`
означает именно `C:\tv\bin\ffmpeg.exe`.

Можно положить проект в другой каталог (`D:\tv`) — тогда так же меняются все пути в командах.
Не запускайте `orc.exe` «из произвольного места» с относительным `--config`: путь к конфигу
лучше указывать целиком.

---

## 3. Шаг 1. Сборка сервера

```powershell
cd C:\tv
go version                  # ожидается go1.22 или новее
go mod tidy                 # один раз: скачает modernc.org/sqlite и создаст go.sum
go build -ldflags "-X orc/internal/version.Version=0.4.2 -X orc/internal/version.Commit=local -X orc/internal/version.Date=2026-10-16" -o bin\orc.exe .\cmd\orc
.\bin\orc.exe --version
```

Ожидаемый результат последней команды: `0.4.2 (local, 2026-10-16)`.

Если `go: command not found` — закройте и откройте PowerShell заново (переменная PATH).
Если `go mod tidy` ругается на сеть — включите доступ к `proxy.golang.org` либо
`$env:GOPROXY="https://proxy.golang.org,direct"`.

Параметры командной строки `orc.exe` (полный список — `orc.exe --help`):

| Флаг | Что делает |
|---|---|
| `--config <путь>` | путь к `orc.config.json` (по умолчанию `config\orc.config.json`) |
| `--version` | печатает версию и выходит |
| `--gen-token` | печатает токен доступа (тот же, что на ТВ) и выходит |
| `--migrate` | применяет миграции БД и выходит |
| `--debug` | подробные логи + дублирование в консоль |
| `--install-service` | установить orc службой Windows: скрипт ищется рядом (`<папка orc.exe>\..\tools\install-services.ps1`), конфиг берётся по умолчанию. Нужны права администратора; если ваш конфиг лежит в другом месте — запускайте скрипт вручную (шаг 10) |

---

## 4. Шаг 2. Внешние программы: TorrServer и ffmpeg

```powershell
# TorrServer: скачанный файл переименовать в torrserver.exe и положить в bin\
# ffmpeg: распаковать архив, ffmpeg.exe и ffprobe.exe — в bin\
C:\tv\bin\torrserver.exe
C:\tv\bin\ffmpeg.exe
C:\tv\bin\ffprobe.exe
```

Запуск TorrServer вручную для проверки (порт только на loopback, база — в `data\`):

```powershell
.\bin\torrserver.exe --port 8090 --db .\data\torrserver.db
# проверить, что слушает только loopback:
netstat -ano | findstr :8090        # ожидается 127.0.0.1:8090
```

Важно: **orc не запускает TorrServer сам** (в этой версии). Автозапуск делает служба `torrserver`
из `tools\install-services.ps1` (шаг 10) или запуск вручную. Пока TorrServer не поднят,
`/api/v1/health` вернёт `503` и `"torrserver":"down"` — это нормально, локальные файлы работают и так.

Проверка ffmpeg: `.\bin\ffmpeg.exe -version` (первая строка — версия сборки).
ffmpeg нужен для HLS-воспроизведения **локальных** файлов; торрент-потоки отдаёт TorrServer.

---

## 5. Шаг 3. Конфиг и первый запуск сервера

```powershell
cd C:\tv
.\bin\orc.exe --config config\orc.config.json
```

Первый запуск сам создаёт `config\orc.config.json` с токеном и печатает его в консоль:

```
создан новый конфиг: config\orc.config.json
токен доступа (введите на ТВ в «Настройки → Сервер»): 6f1c…64 hex…
```

Токен можно посмотреть в любой момент: `.\bin\orc.exe --config config\orc.config.json --gen-token`.

Что заполнить руками в `config\orc.config.json` (шаблон всех полей — `config\orc.config.example.json`):

| Поле | Значение | Обязательно? |
|---|---|---|
| `files.roots` | папки с фильмами/сериалами, например `["D:\\Movies","D:\\Series"]` | да, иначе «Файлы» пустые |
| `torrserver.pass` | пароль TorrServer (любой длинный); тот же впишите при запуске TorrServer | для торрентов |
| `dns.allowCidr` | ваша подсеть, по умолчанию `192.168.1.0/24` | если сеть другая |
| `dns.upstreams` | ваш роутер + резерв, по умолчанию `192.168.1.1`, `1.1.1.1` | поля читаются с Sprint 6 |
| `catalog.tmdbKey` | понадобится в Sprint 2, сейчас можно оставить пустым | нет |
| `core.*`, `search.*`, `dns.policyMode` | сейчас не используются (Sprint 6) | нет |

Остановка сервера — `Ctrl+C` в консоли. Для постоянной работы — служба (шаг 10).

---

## 6. Шаг 4. Проверка API и веб-морды

```powershell
curl.exe -s http://localhost:8000/api/v1/health        # curl.exe есть в Windows 10+
curl.exe -s http://localhost:8000/api/v1/tv-profile
# для любителей PowerShell: Invoke-RestMethod http://localhost:8000/api/v1/tv-profile
```

Ожидаемо (при запущенном TorrServer): `"orc":"ok"`, `"torrserver":"ok"`, `"core":"unknown"`,
`"dns":"unknown"`, `"version":"0.4.2 (…)","net":{"link_mbps":90,"forwarding":"unknown","lan_if":""}`.
`core/dns: unknown` и `forwarding: unknown` — это честный ответ Sprint 1, а не ошибка.

Без TorrServer тот же запрос вернёт HTTP 503 и `"torrserver":"down"` (`Invoke-RestMethod`
на 503 бросит ошибку — тело проще смотреть через `curl.exe -s`).

Веб-морда: откройте `http://localhost:8000` — панель покажет состояние, поле токена
(`config\orc.config.json` → `auth.token`), список раздач (кнопка «Добавить» с magnet),
браузер файлов и кнопку сканирования библиотеки.
Авторизация: токен нужен для всех `/api/v1/*`, кроме `/api/v1/health`.

Проверка с телевизора (когда он в сети): `http://192.168.1.10:8000/api/v1/health`

---

## 7. Шаг 5. Подготовка клиента (Node.js и адреса стенда)

```powershell
cd C:\tv
node --version                     # ожидается v18 или новее
node client\tools\lint-es5.js      # линт-гейт: ожидается "чисто" и код возврата 0
Copy-Item tools\tv.env.example tools\tv.env
notepad tools\tv.env               # поправить TV_IP, ORC_HOST, LAN_CIDR под свою сеть
```

`tools\tv.env` — единственное место с локальными адресами (в git он не попадает):

```
TV_IP=192.168.1.60       ← адрес телевизора (посмотрите в настройках сети ТВ или в роутере)
ORC_HOST=192.168.1.10    ← адрес ПК; попадёт в config.xml как allow-navigation
LAN_CIDR=192.168.1.0/24  ← подсеть: правила файрвола
```

Закрепите адреса: в роутере привяжите MAC→IP для ПК и ТВ, либо задайте ПК статический адрес.

---

## 8. Шаг 6. Tizen Studio, сертификат и режим разработчика на ТВ

Делается один раз, занимает 30–60 минут. Подробная версия — `docs/10` §2, здесь короткая.

1. **Установите Tizen Studio** через Installer с сайта Samsung (ссылка в §1). В инсталляторе
   выберите **Main SDK** и обязательно **TV Extensions** (галочка расширений для ТВ) —
   оттуда берутся `tizen` и `sdb`. Затем в Package Manager установите
   **Samsung Certificate Extension**.
2. **PATH**: добавьте в переменную `PATH` каталоги `…\tizen-studio\tools` и
   `…\tizen-studio\tools\ide\bin`. Проверка в новом окне PowerShell:
   ```powershell
   tizen version        # ожидается строка с версией Tizen CLI
   sdb version
   ```
3. **Режим разработчика на ТВ**: Smart Hub → **Apps** → наберите на пульте `12345` → включите
   **Developer mode** → **Host PC IP = адрес вашего ПК** (`192.168.1.10`) → нажмите OK и
   перезагрузите ТВ (удерживайте кнопку Power, затем включите).
4. **Подключение**: `sdb connect 192.168.1.60:26101`, затем `sdb devices` — ТВ должен появиться
   со статусом `device`.
5. **Разрешение установки**: Tizen Studio → **Device Manager** → правый клик по телевизору →
   **Permit to install applications**.
6. **Сертификат**: Tizen Studio → **Tools → Certificate Manager → Samsung → TV** → создать
   профиль. Имя профиля — `orc` (именно его использует скрипт сборки по умолчанию).
   *Author* — любое имя, **Distributor — Samsung Partner**, для чего нужно войти в Samsung-аккаунт.
   DUID телевизора подхватится автоматически; если нет — смотрите `docs/10` §2
   (`sdb shell 0 vd_applist`).

Если сертификат/PATH не настроить, шаг 9 упадёт с ошибкой `tizen package` или `sdb` —
это самая частая заминка, ошибки и лечение перечислены в §14.

---

## 9. Шаг 7. Сборка `.wgt`

```powershell
cd C:\tv
.\tools\build-client.ps1 -Version 0.4.2
```

Скрипт по шагам: читает `tools\tv.env` → прогоняет линт-гейт ES5 (падает — значит править
`client\js`, сборка не пойдёт) → копирует файлы в `client\dist\package` → подставляет версию и
адрес ПК в `config.xml` → вызывает `tizen package -t wgt -s orc` → кладёт результат в
`client\dist\orc-tv.wgt`.

Ожидаемое последнее сообщение: `Готово: …\client\dist\orc-tv.wgt (N КБ)`.

Полезные ключи: `-Profile <имя>` (если профиль сертификата назван иначе),
`-Bundle -Minify` (собрать и минифицировать бандл через esbuild+babel — требует `npm install`
в `client\`), `-KeepPackage` (оставить распакованный каталог для осмотра).

Что можно проверить в готовом `.wgt` (необязательно):
```powershell
Copy-Item client\dist\orc-tv.wgt client\dist\orc-tv.zip
Expand-Archive client\dist\orc-tv.zip -DestinationPath client\dist\check -Force
Get-Content client\dist\check\config.xml     # не должно остаться __VERSION__ и __ORC_HOST__
```

---

## 10. Шаг 8. Установка приложения на телевизор

```powershell
cd C:\tv
.\tools\deploy.ps1                # поставить уже собранный .wgt
.\tools\deploy.ps1 -Build         # собрать и поставить (когда правили клиент)
```

Скрипт берёт `package` и `tizen:application id` из `client\config.xml` и запускает
именно это приложение (`tizen run -p <id>`). Переопределить можно в `tools\tv.env`
(`TV_PACKAGE`, `TV_APP_ID`), но менять идентификаторы «на глаз» нельзя: приложение
с другим id установится рядом со старым, и на ТВ появятся две иконки.

Скрипт: читает `TV_IP`/`SDB_PORT`/`TV_APP_ID` из `tools\tv.env`, делает `sdb connect`,
`tizen install` и запускает приложение на ТВ.

Ожидаемый результат: сообщение об успешной установке и запуск приложения на экране.
Приложение `orc TV` появится в Smart Hub в разделе недавних приложений.

Логи клиента с ТВ смотрите командами из `docs/10` §11 (раздел «логи ТВ»): приложение пишет
в системный лог Tizen, а фильтр по своему приложению задаётся через `sdb shell` (`dlogutil`).

---

## 11. Шаг 9. Первый запуск на ТВ

1. Приложение при старте, если адрес сервера не задан, само открывает «Настройки → Сервер»
   и показывает подсказку.
2. Введите: **адрес** `http://192.168.1.10:8000` и **токен** из `config\orc.config.json`
   (поле `auth.token`; посмотреть — `.\bin\orc.exe --config config\orc.config.json --gen-token`).
3. OK → «Проверить связь» (кнопка TOOLS на экране настроек): должно появиться состояние
   сервера (orc/TorrServer/ядро/DNS) — светофор берётся из `/api/v1/health`.
4. Откройте боковое меню (кнопка MENU): «Главная», «Файлы», «Загрузки», «Каталог», «Поиск»,
   «Настройки», «Сеть и диагностика», «Выход». Работают «Файлы», «Загрузки», «Настройки»;
   «Главная/Каталог/Поиск» честно сообщают «ещё не реализовано» (Sprint 2–4).
5. «Файлы» → папка из `files.roots` → OK на файле: начнётся воспроизведение через AVPlay
   (сервер поднимает HLS на `:8001`). Поддерживаются 4K HEVC в MKV/MP4/TS, субтитры — оверлеем.

---

## 12. Шаг 10. Службы Windows (автозапуск)

От **имени администратора**:

```powershell
cd C:\tv
.\tools\install-services.ps1 -OrcPath C:\tv\bin\orc.exe -Config C:\tv\config\orc.config.json -SkipForwarding
```

Что делает скрипт: создаёт службу `orc` (автостарт, перезапуск при сбое), создаёт службу
`torrserver` (если `bin\torrserver.exe` на месте), открывает в файрволе порты 8000–8002
**только для вашей подсети** и включает маршрутизацию IPv4.

* `-SkipForwarding` — **рекомендуется сейчас**: маршрутизация нужна только для сетевого контура
  Sprint 6, а до него телевизор ходит в интернет напрямую через роутер.
* `-Uninstall` — удалить службы и правила файрвола (возврат «как было»).
* `-DryRun` — показать план, ничего не меняя.
* Без прав администратора скрипт останавливается с понятным сообщением.
* Правила для портов orc создаются только для вашей подсети `LAN_CIDR` и только в профиле
  сети **Private**: если Windows считает вашу сеть «Общедоступной», правила не сработают —
  см. §15. Правило для порта 53 скрипт тоже создаёт (появится в дело в Sprint 6, сейчас безвредно).

Проверка:

```powershell
Get-Service orc, torrserver
curl.exe -s http://localhost:8000/api/v1/health
Get-Content C:\tv\logs\orc-$(Get-Date -f yyyy-MM-dd).log -Tail 20
```

---

## 13. Шаг 11. Сеть: что делать сейчас, а что позже

Сейчас (Sprint 1) — **ничего не менять в настройках сети телевизора**: DHCP, шлюз и DNS
остаются роутером. Так ТВ сохраняет интернет, а orc отдаёт ему файлы и потоки по обычному LAN.

Проверить контур со стороны ПК:

```powershell
cd C:\tv
.\tools\net-check.ps1             # 8 проверок контура; предупреждения помечены
.\tools\net-check.ps1 -Json       # машинный отчёт
```

`net-check.ps1` проверяет: службу orc, порты и `/health`, маршрутизацию IPv4, правила файрвола,
ответ DNS orc, TorrServer только на loopback, пинг ТВ. Предупреждения про «проброс включён,
а ядро остановлено» в Sprint 1 ожидаемы — ядра ещё нет.

Позже (Sprint 6, вместе с DNS и ядром sing-box) появится контур «шлюз = ПК»: на ТВ вручную
задаются IP/шлюз/DNS = ПК, `install-services.ps1` запускается **без** `-SkipForwarding`,
а правила трафика настраиваются в веб-морде. Полная процедура — `docs/10` §4 и
`docs/09-network-policy-spec.md`. Ничего из этого сейчас делать не нужно.

---

## 14. Проверка приёмки (чеклист)

| # | Проверка | Команда | Ожидаемый результат |
|---|---|---|---|
| 1 | Сервер собран | `.\bin\orc.exe --version` | `0.4.2 (local, 2026-10-16)` |
| 2 | Конфиг создан | `Test-Path C:\tv\config\orc.config.json` | `True`, внутри есть `auth.token` |
| 3 | API отвечает | `curl.exe -s http://localhost:8000/api/v1/health` | `orc: ok` (200 при живом TorrServer; иначе 503 и `torrserver: down` — это ожидаемо) |
| 4 | Профиль ТВ отдаётся | `curl.exe -s http://localhost:8000/api/v1/tv-profile` | внутри `video` — `maxBitrateMbps: 63`, `maxLinkMbps: 90` |
| 5 | Веб-морда открывается | `http://localhost:8000` в браузере | панель «Состояние/Раздачи/Файлы» |
| 6 | Torrents видны | `…/api/v1/torrents` с токеном | массив раздач (или пустой) |
| 7 | Локальные файлы видны | `…/api/v1/files` с токеном | `roots` из конфига и список записей |
| 8 | Линт клиента чист | `node client\tools\lint-es5.js` | код возврата 0, без найденных запретов |
| 9 | `.wgt` собран | `Test-Path client\dist\orc-tv.wgt` | `True`, размер порядка 150 КБ |
| 9а | В манифесте есть профиль TV | `Select-String -Path client\config.xml -Pattern 'tv-samsung'` | строка `<tizen:profile name="tv-samsung"/>` найдена (без неё ТВ не запускает приложение — чёрный экран) |
| 10 | ТВ виден по sdb | `sdb devices` | устройство `192.168.1.60:26101` |
| 11 | Приложение стоит и запускается | `.\tools\deploy.ps1` | сообщение об установке + запуск на ТВ |
| 12 | ТВ видит сервер | «Настройки → Проверить связь» | состояние сервера, без ошибок |
| 13 | Воспроизведение файла | «Файлы» → файл → OK | играет; в `logs\orc-*.log` есть сессия HLS |
| 14 | Торрент играет | «Загрузки» → magnet → файл | прогресс загрузки и воспроизведение |
| 15 | Автозапуск | `Get-Service orc` | `Running`, `Automatic` |

Пункты 1–8 проверяются на ПК, 9–15 — с телевизором.

---

## 15. Диагностика: симптом → причина → лечение

| Симптом | Причина | Лечение |
|---|---|---|
| `не удалось открыть лог`/`порт 8000 занят` | порт занят другой программой | `Get-NetTCPConnection -LocalPort 8000 \| Select OwningProcess`, освободить порт; занявший процесс — `Get-Process -Id <PID>` |
| `конфиг невалиден: …` при старте | правка JSON со синтаксической ошибкой / пустой `dns.allowCidr` | проверить файл (например `Get-Content … \| ConvertFrom-Json`), исправить поле из сообщения |
| `предупреждение: неизвестные поля` | в конфиге лишний ключ | опечатка в имени поля; сверить с `config\orc.config.example.json` |
| `health` 503, `torrserver: down` | TorrServer не запущен / другой порт / неверный пароль | запустить `bin\torrserver.exe --port 8090 --db .\data\torrserver.db`; сверить `torrserver.pass` |
| `health` даёт `dns: unknown`, `core: unknown` | так и должно быть в Sprint 1 | ничего не делать, это Sprint 6 |
| `401 AUTH_FAILED` на API | нет/неверный токен | `--gen-token`, затем заголовок `Authorization: Bearer <токен>` (или `?token=` в GET) |
| 424 `SOURCE_NOT_READY` / `TORRENT_NO_PIECES` | у раздачи ещё нет пиров/начальных кусков | подождать, включить preload; проверить сиды раздачи |
| 409 `TV_UNSUPPORTED_CODEC` / `BITRATE_TOO_HIGH` | файл не по силам профилю ТВ (DTS/высокий битрейт) | выбрать другой файл; транскод-режимы — Sprint 3–5 |
| Приложение на ТВ «не может подключиться» | неверный адрес/токен, ТВ в другой подсети, файрвол | проверить `http://<ПК>:8000/api/v1/health` из браузера ТВ; `net-check.ps1` |
| **Полностью чёрный экран** (нет даже надписи «orc TV»/«запуск…») | приложение не запустилось: 1) в `config.xml` нет `<tizen:profile name="tv-samsung"/>` — ТВ не считает пакет TV-приложением; 2) подпись/`id` не совпали с тем, что ставится; 3) на ТВ стоит другая версия пакета | сначала `\.\tools\diagnose.ps1` (процесс orc, порты, файрвол, `sdb`, свежесть `.wgt`): он проверяет всё сразу; затем `Select-String client\config.xml tv-samsung`; пересобрать `\.\tools\deploy.ps1 -Build`; лог: `sdb -s <TV>:26101 dlog -a Jellyfin01.App \| Select-String 'orc boot-guard'` |
| **Виден экран запуска с ошибкой** («orc TV не запустился», «модуль N/20», «загрузка не завершилась за 15 с») | так работает сторож `js/boot-guard.js` (docs/07 §2.1): причина печатается на экране вместе с версией, `tizen`/`avplay`, `localStorage` и списком шагов | прочитать/сфотографировать текст; если не грузится модуль — пересобрать пакет (в `.wgt` не попал файл); затем `sdb -s <TV>:26101 dlog -a Jellyfin01.App \| Select-String 'orc loader'` |
| **Экран есть, но данные не приходят** (пустые списки, тосты об ошибке) | сервер недоступен: брандмауэр/антивирус режет 8000–8002 для IP телевизора, либо `ORC_HOST` в `tools\tv.env` — не адрес этого ПК | `\.\tools\diagnose.ps1` печатает готовые `New-NetFirewallRule ... -RemoteAddress LocalSubnet` для 8000/8001/8002 и сверяет `ORC_HOST` с адресами ПК |
| **Порядок модулей сломан** (экраны раньше `js/app.js`) | `ORC.app.register` падает, реестр экранов пуст | `node client\tools\test-boot.js` — падает ровно на этом дефекте («слой экрана не пуст: провал») | 1) проверить профиль: `Select-String client\config.xml tv-samsung`; 2) `node client\tools\test-boot.js` — он падает ровно на этом дефекте и печатает «слой экрана не пуст: провал»; 3) пересобрать: `.\tools\deploy.ps1 -Build`; 4) смотреть консоль: `sdb -s <TV>:26101 dlog -a Jellyfin01.App \| Select-String 'orc\|Uncaught\|TypeError'` |
| Чёрный экран только при первом запуске, после настройки сервера — нормально | так и задумано: без адреса сервера приложение открывает «Настройки» | указать «Сервер: адрес» и токен, вернуться на «Главную» |
| Экран виден, но пульт «не работает» (стрелки/OK ничего не делают) | экран смонтировался без активной группы фокуса (например, список наполнили до `ORC.focus.push`) | `node client\tools\test-boot.js` — проверка «фокус переехал на следующую строку»; в экранах порядок: `focus.push` → `setItems` → `focusFirst` |
| `tizen run` не находит приложение после установки | в `tools\deploy.ps1`/`tv.env` id не совпадает с `client\config.xml` | скрипт читает id из `config.xml`; при ручном запуске: `tizen run -p Jellyfin01.App -t <TV>:26101` |
| `sdb devices` пусто | Dev Mode не включён / Host PC IP другой / ТВ перезагружен не был | повторить §8 п.3; `sdb kill-server; sdb start-server; sdb connect …` |
| `tizen package` падает с ошибкой сертификата (`-12`/`-6`) | профиль сертификата не partner / нет разрешения установки | Certificate Manager → пересоздать профиль как **Partner**; Device Manager → Permit to install |
| `tizen`/`sdb` не найдены | PATH не настроен | добавить `…\tizen-studio\tools` и `…\tools\ide\bin` (§8 п.2), перезапустить PowerShell |
| `build-client.ps1` ругается на `ORC_HOST` | нет `tools\tv.env` | `Copy-Item tools\tv.env.example tools\tv.env` и заполнить |
| Линт-гейт падает после правок | в `client\js`/`client\css` появилась конструкция из `client\es5-banned.json` | убрать (обещания, `=>`, `?.`, `class`, CSS-переменные, grid и т.п.) |
| Видео на 4K дёргается | ТВ подключён по Wi-Fi или лимит 100 Мбит/с (Ethernet ТВ) | кабель LAN; бюджет 70 % уже заложен в профиль ТВ |
| `ffmpeg завершился с ошибкой` в логе | нет `bin\ffmpeg.exe`/не та сборка | проверить `.\bin\ffmpeg.exe -version`; путь — `ffmpeg.path` |
| После перезагрузки ПК всё поднялось, но `data\` пустой | служба и консольный запуск используют разные рабочие каталоги/конфиги | всегда указывать `--config C:\tv\config\orc.config.json` и держать раскладку из §2 |
| `net-check.ps1` предупреждает про утечку/проброс | проброс IPv4 включён, ядра нет | запустить `install-services.ps1 -SkipForwarding`; полный контур — Sprint 6 |
| ТВ не видит сервер, хотя с ПК всё работает | сеть Windows помечена «Общедоступной» — правила файрвола для профиля Private не действуют | «Параметры → Сеть → Свойства подключения → Частная сеть» и повторить `install-services.ps1` |
| В логе нет сегодняшней даты | смотрите имя файла `logs\orc-2026-10-16.log` (дата в ISO-виде, не «ДД.ММ.ГГГГ») | — |

Полный разбор аварийных сценариев и восстановления — `docs/10` §8–9.

---

## 16. Что делать дальше

* Эксплуатация каждый день, бэкапы, восстановление после сбоев — `docs/10` §5–9
  (бэкап: `.\tools\backup.ps1`, хранение 8 версий).
* Следующие шаги разработки — `docs/11-roadmap.md`: Sprint 2 — каталог и постеры (TMDB),
  Sprint 3 — транскод и аудио-дорожки, Sprint 4 — поиск и torznab, Sprint 5 — бандл-обновления,
  Sprint 6 — сетевой контур (DNS + sing-box), Sprint 7 — эксплуатация.
* Правки спецификаций — `docs/00-index.md` (карта документов).
* Отчёты верификации кода этого спринта — `docs/specs/code-review-report.md`,
  `docs/specs/sprint1-status.md`, снимки прогонов — `docs/specs/review-sprint1/`,
  `docs/specs/review-sprint1-client/`.

---

## Приложение А. Проверка целостности архива

В корне архива лежит `SHA256SUMS.txt` — контрольные суммы всех файлов проекта.
Проверка на Windows (после распаковки):

```powershell
cd tv-sprint1
Get-Content SHA256SUMS.txt                                   # список сумм
Get-FileHash .\DEPLOY.md -Algorithm SHA256                  # сверить одну из строк
```

Хэш самого архива `tv-sprint1.zip` указан рядом с ним при передаче (в файле-сопровождении и в
описании на Google Диске) — внутрь архива его положить нельзя, он бы изменился от этого.

## Приложение Б. Куда смотреть при разборе кода

| Каталог/файл | Что это |
|---|---|
| `cmd\orc\main.go` | точка входа сервера: флаги, порядок инициализации, адреса портов |
| `internal\config\config.go` | все поля `orc.config.json` со значениями по умолчанию и валидацией |
| `internal\api\server.go` | маршруты HTTP API и три листенера (8000/8001/8002) |
| `internal\torrent\client.go` | адаптер TorrServer (все обращения — loopback + basic-auth) |
| `internal\hls\proxy.go` | HLS-прокси и запуск ffmpeg для локальных файлов |
| `internal\fsmedia\fsmedia.go` | «полка»: разрешённые корни и HTTP Range |
| `web\` | веб-морда (встроена в бинарник через `embed`) |
| `client\js\` | клиент ТВ (ES5), порядок загрузки модулей — `client\loader.js` |
| `tools\*.ps1` | сборка, установка, службы, сеть, бэкап (у каждого — блок с описанием шагов) |
| `docs\` | спецификации 00–11 и отчёты ревью |

## Приложение В. Итоги независимой верификации (для доверия к сборке)

* линт-гейт ES5 клиента: **чисто** (34 правила, источник — `client\es5-banned.json`; покрывает и `client/loader.js`);
* харнесс `tools\code-review`: **15 агентов, 0 блокеров / 0 важных / 0 мелких**, 12 замечаний
  категории «к сведению» — это запланированные заглушки `501` и заготовки будущих спринтов;
* харнесс `tools\review` (документация): 12 агентов, финальный прогон без замечаний;
* чего верификация **не** даёт: Go-код не компилировался и `.wgt` не собирался — Go и Tizen CLI
  недоступны в среде, где готовился архив. Первые сборки на вашем ПК — это и есть проверка
  компиляции; если `go build` или `tizen package` выдаст ошибку, пришлите её текст.
