# Задание исполнителю: обновить orc, задать папки, проверить «Главную» и воспроизведение

> **Статус:** готово к выдаче (25.10.2026).
> **Кому:** исполнитель на Windows-ПК заказчика (там Tizen Studio, `sdb`, телевизор в сети).
> **Код с правками:** уже в `main` (merge PR #9, коммит `832e8eb`) — отдельную ветку
> создавать не нужно, работать по `main`.
> **Важно:** это **не** задача на разработку. Исполнитель **не пишет и не правит код**, не
> «улучшает» скрипты и конфиги, не придумывает обходных путей. Он запускает команды из списка,
> сохраняет вывод в файлы и присылает их. Всю разработку делает агент в репозитории.

## 0. Роль и границы

**Можно:**

* запускать команды из этого задания (копировать как есть);
* сохранять вывод команд в файлы внутри каталога `diagnostics\`;
* один раз за прогон сделать `git checkout -b diagnostics/<дата>` и запушить **только** каталог
  `diagnostics\` — чтобы логи доехали до разработчика;
* перезапускать службы `orc` и `torrserver` и запускать `torrserver.exe` в отдельном окне.

**Нельзя:**

* править любые файлы в `client\`, `internal\`, `tools\`, `docs\`, `web\` (даже «на один символ»);
* править `config\orc.config.json` вручную — папки задаются через веб-морду (шаг 6);
* менять `client\config.xml`, `tools\tv.env`;
* отключать брандмауэр, антивирус, UAC; трогать маршрутизацию (`netsh`, `IPEnableRouter`,
  `-Forwarding`) и настройки VPN/Throne;
* «догадываться», что делать, если команда упала: **сохранить текст ошибки и идти дальше** по списку;
* писать в отчёте «исправлено» — исполнитель ничего не исправляет, он собирает факты.

Если команда непонятна или требует решения — **остановиться и спросить**.

## 1. Подготовка (5 минут)

```powershell
cd <папка репозитория>            # там, где лежит AGENTS.md
git fetch origin
git checkout main
git pull --ff-only origin main
git log --oneline -1

$run = "diagnostics\" + (Get-Date -Format 'yyyy-MM-dd-HHmm')
New-Item -ItemType Directory -Path $run -Force | Out-Null
git log --oneline -1 | Tee-Object "$run\00-head.txt"
$run
```

Дальше **все** файлы прогона сохраняются в `$run`. Запомни это имя — оно нужно в отчёте.

Проверка, что новый код на месте (в каждой строке должно быть `True`):

```powershell
@(
  'internal\fsmedia\scan.go',
  'internal\api\h_home.go',
  'internal\api\library_source.go',
  'web\app.js',
  'client\js\views\home.js',
  'docs\specs\agent-task-empty-home-and-playback.md'
) | ForEach-Object { "{0}`t{1}" -f $_, (Test-Path $_) } | Tee-Object "$run\01-files.txt"
```

Если есть `False` — **стоп**, написать разработчику: на ПК не та ветка, прогон ничего не покажет.

## 2. Проверить инструменты сборки

```powershell
go version           2>&1 | Tee-Object "$run\02-go.txt"
node --version       2>&1 | Tee-Object "$run\02-go.txt" -Append
Get-Command sdb -ErrorAction SilentlyContinue | Select-Object -ExpandProperty Source |
  Tee-Object "$run\02-sdb.txt"
Test-Path '.\bin\torrserver.exe', '.\bin\ffmpeg.exe', '.\bin\ffprobe.exe' |
  Tee-Object "$run\02-bins.txt"
```

* Если `go version` пишет «не найден» — **остановиться** и написать разработчику: без Go сервер
  не собрать, дальше идти нельзя. (Пункты 3–5 не выполнятся, а старый `orc.exe` не содержит правок.)
* Ожидается: Go установлен, Node установлен, `bin\torrserver.exe`, `bin\ffmpeg.exe`,
  `bin\ffprobe.exe` — на месте (`True`).

## 3. Собрать сервер из новой ветки

Сначала остановить службу: Windows не даёт перезаписать файл запущенного процесса, и сборка
упала бы с «Access is denied» / «used by another process».

```powershell
if (Get-Service orc -ErrorAction SilentlyContinue) { Stop-Service orc }
Start-Sleep -Seconds 2

go build -ldflags "-X orc/internal/version.Version=1.0.2 `
  -X orc/internal/version.Commit=$(git rev-parse --short HEAD) `
  -X orc/internal/version.Date=$(Get-Date -Format o)" `
  -o bin\orc.exe .\cmd\orc 2>&1 | Tee-Object "$run\03-build.txt"
$LASTEXITCODE
```

`-ldflags` обязателен: без него в `GET /api/v1/health` и в журнале остаётся
`0.1.0-dev (unknown, unknown)`, и по отчёту нельзя понять, какая сборка работает
(именно это случилось в прогоне 2026-10-25).

`0` — собралось. Если вывод содержит ошибки компиляции — **стоп**, приложить `03-build.txt`
и написать разработчику. Ничего в коде не править.

## 4. Поднять TorrServer (без него раздачи и торренты недоступны)

Сначала — факты «как есть» (включая версию бинарника и его справку — они нужны в отчёте):

```powershell
.\bin\torrserver.exe --version 2>&1 | Tee-Object "$run\04-version.txt"
.\bin\torrserver.exe --help    2>&1 | Out-File "$run\04-help.txt" -Encoding utf8
Get-Service torrserver -ErrorAction SilentlyContinue |
  Select-Object Name, Status, StartType | Format-List | Out-File "$run\04-svc-before.txt"
netstat -ano | findstr :8090 | Tee-Object "$run\04-netstat-before.txt"
curl.exe -s -o NUL -w "%{http_code}" http://127.0.0.1:8090/echo |
  Tee-Object "$run\04-echo-before.txt"
```

Ожидается `200`. Если `000` (порт закрыт):

```powershell
# вариант A — служба уже установлена
if (Get-Service torrserver -ErrorAction SilentlyContinue) { Start-Service torrserver }
Start-Sleep -Seconds 3

# вариант B — службы нет: поставить её (окно PowerShell «от имени администратора»,
# выполнить из папки репозитория; путь к orc.exe уже собран в шаге 3)
# .\tools\install-services.ps1 -TorrServerPath .\bin\torrserver.exe
```

Если ставить службу нельзя (нет прав администратора) — запустить вручную **в отдельном окне
PowerShell** и оставить его открытым:

```powershell
Start-Process powershell -ArgumentList '-NoExit','-Command','cd ''<папка репозитория>''; .\bin\torrserver.exe --port 8090 --ip 127.0.0.1 --path .\data\torrserver'
```

Флаги проверены по справке TorrServer (`--help`): порт — `--port`, адрес — `--ip`,
каталог базы и конфига — **`--path`** (он же `-d`). Флага `--db` не существует: с ним
процесс не стартует, и это выглядело бы как «TorrServer не запускается».

Проверка после запуска (повторить):

```powershell
Start-Sleep -Seconds 3
netstat -ano | findstr :8090 | Tee-Object "$run\04-netstat-after.txt"
curl.exe -s -o NUL -w "%{http_code}" http://127.0.0.1:8090/echo | Tee-Object "$run\04-echo-after.txt"
Get-Service torrserver -ErrorAction SilentlyContinue |
  Select-Object Name, Status | Format-List | Out-File "$run\04-svc-after.txt"
```

Если `echo` не отвечает и после запуска — зафиксировать `04-*.txt` и идти дальше:
локальные файлы проверяются и без TorrServer.

## 5. Перезапустить orc новой сборкой

```powershell
Get-Service orc | Select-Object Name, Status | Format-List | Out-File "$run\05-svc.txt"
Restart-Service orc
Start-Sleep -Seconds 5
curl.exe -s http://127.0.0.1:8000/api/v1/health | Tee-Object "$run\05-health.txt"
```

В `05-health.txt` ожидается JSON с `"orc":"ok"` и `"torrserver":"ok"` (если TorrServer поднят).
Если службы `orc` нет:

```powershell
Start-Process powershell -ArgumentList '-NoExit','-Command','cd ''<папка репозитория>''; .\bin\orc.exe --config .\config\orc.config.json'
```

И дальше подождать 5 секунд и повторить проверку `/api/v1/health`.

## 6. Задать папки с фильмами и запустить скан

**Через веб-морду (предпочтительно):**

1. Открыть `http://localhost:8000` в браузере на ПК, вставить токен из
   `config\orc.config.json` → `auth.token` (если `auth.disabled: true` — поле можно оставить пустым).
2. Прокрутить до блока **«Файлы»**.
3. В поле **«папки с фильмами (по одной в строке)»** вписать реальные папки с фильмами —
   **ровно те пути, что есть на этом ПК**, например:
   ```
   D:\Movies
   D:\Series
   ```
   (Ничего не выдумывать: если папки нет — узнать у владельца, не создавать свою.)
4. Нажать **«Сохранить папки»**. Ожидается зелёный тост «Папки сохранены — нажмите
   «Пересканировать»».
5. Нажать **«Пересканировать»**. Ожидается тост с идентификатором задачи (`j_…`).
6. Нажать **«Проверить»**. В списке под кнопками появится строка вида
   `папок: 2 · файлов в каталоге: 128 · torrserver: ok` и, если что-то не так, причина.

Снимок экрана блока «Файлы» сохранить в `$run\06-web-files.png` (или хотя бы скопировать текст
строки «Проверить» в `06-web-status.txt`).

**Проверка через API (для отчёта):**

```powershell
$cfg   = Get-Content .\config\orc.config.json -Raw | ConvertFrom-Json
$token = $cfg.auth.token
$h     = @{}
if ($token) { $h['Authorization'] = "Bearer $token" }   # при auth.disabled заголовок не нужен

# что сервер знает про папки и каталог
Invoke-RestMethod -Uri http://127.0.0.1:8000/api/v1/config -Headers $h |
  ConvertTo-Json -Depth 8 | Out-File "$run\06-config.json" -Encoding utf8
Invoke-RestMethod -Uri http://127.0.0.1:8000/api/v1/home -Headers $h |
  ConvertTo-Json -Depth 8 | Out-File "$run\06-home.json" -Encoding utf8

# повторный скан (roots пустой = «взять сохранённые папки»)
$scan = Invoke-RestMethod -Method Post -Uri http://127.0.0.1:8000/api/v1/library/scan `
        -Headers $h -ContentType 'application/json' -Body '{"roots":[],"mode":"incremental"}'
$scan.jobId | Tee-Object "$run\06-jobid.txt"
Start-Sleep -Seconds 8
Invoke-RestMethod -Uri ("http://127.0.0.1:8000/api/v1/jobs/" + $scan.jobId) -Headers $h |
  ConvertTo-Json -Depth 8 | Out-File "$run\06-job.json" -Encoding utf8
```

Что должно быть в `06-job.json`: `"state":"done"`, в `result` — `"files"` больше нуля,
`"sources"` больше нуля, `"roots"` содержит твои папки. Если `"state":"failed"` — причина лежит
в поле `"message"` (например «не заданы папки для сканирования»): приложить файл, это и есть факт
для разработчика.

## 7. Проверить воспроизведение локального файла (API)

```powershell
# 1) берём id первого файла из корня
$files = Invoke-RestMethod -Uri http://127.0.0.1:8000/api/v1/files -Headers $h
$files.roots | Tee-Object "$run\07-roots.txt"
$files.entries | Select-Object -First 5 type, name, size, id |
  Format-Table -AutoSize | Out-File "$run\07-entries.txt"
```

Дальше нужен файл, у которого в колонке `id` есть значение `f_…`. Если `id` пустой у всех —
значит скан не записал каталог: приложить `06-job.json` и перейти к шагу 9.

```powershell
$fileId = '<подставить id вида f_xxxx из 07-entries.txt>'
$play = Invoke-RestMethod -Method Post -Uri http://127.0.0.1:8000/api/v1/play `
        -Headers $h -ContentType 'application/json' `
        -Body ("{""source"":{""type"":""file"",""id"":""" + $fileId + """}}")
$play | ConvertTo-Json -Depth 6 | Out-File "$run\07_play_response.json" -Encoding utf8
$play.session; $play.stream; $play.mode
```

Ожидается: `mode` = `direct`, `remux` или `transcode`, `stream` — адрес вида
`http://<IP ПК>:8002/api/v1/file/f_…?token=…` или `…:8001/api/v1/hls/…/master.m3u8`.

Проверить, что поток реально отдаётся (первые 200 КБ):

```powershell
curl.exe -s -o "$run\07-head.bin" -r 0-204800 $play.stream
(Get-Item "$run\07-head.bin").Length
```

Число больше 0 — сервер отдаёт байты. Затем корректно закрыть сессию:

```powershell
Start-Sleep -Seconds 5
Invoke-RestMethod -Method Post -Uri ("http://127.0.0.1:8000/api/v1/play/" + $play.session + "/stop") `
  -Headers $h -ContentType 'application/json' -Body '{"positionSec":65}' -ErrorAction SilentlyContinue
Invoke-RestMethod -Uri http://127.0.0.1:8000/api/v1/continue -Headers $h |
  ConvertTo-Json -Depth 6 | Out-File "$run\07-continue.json" -Encoding utf8
Invoke-RestMethod -Uri http://127.0.0.1:8000/api/v1/history -Headers $h |
  ConvertTo-Json -Depth 6 | Out-File "$run\07-history.json" -Encoding utf8
```

Ожидается: в `07-continue.json` и `07-history.json` появилась запись с `mediaItemId` (`m_…`).

## 8. Проверить приложение на телевизоре

Адрес ТВ берётся из `tools\tv.env` (ключ `TV_IP`), его не надо угадывать:

```powershell
$tvip  = ((Get-Content .\tools\tv.env | Where-Object { $_ -match '^TV_IP=' }) -replace '^TV_IP=', '').Trim()
$sdbp  = ((Get-Content .\tools\tv.env | Where-Object { $_ -match '^SDB_PORT=' }) -replace '^SDB_PORT=', '').Trim()
if (-not $sdbp) { $sdbp = '26101' }
"$tvip`:$sdbp" | Tee-Object "$run\08-tvaddr.txt"

# пересобрать и поставить клиент (только если приложение на ТВ старое):
# deploy.ps1 сам собирает .wgt (-Build), сам подключается к ТВ и запускает приложение.
# Версия должна быть ВЫШЕ установленной на ТВ; если там уже 1.0.1 — взять 1.0.2.
.\tools\deploy.ps1 -Build -Version 1.0.2
```

Эта версия клиента содержит две вещи, без которых разбор «пустого экрана» невозможен:
заглушка `#boot-screen` **не снимается**, пока в слое экрана нет ни одной строки текста
(вместо пустого поля будет написана причина), и журнал клиента на ПК
(`curl.exe -s http://127.0.0.1:8000/api/v1/client-log` — стадия запуска и причина падения,
docs/08 §8.2).

Дальше — вручную с пульта, приложение `Jellyfin01` (ярлык на ТВ):

1. Запустить приложение. Ожидается: экран запуска, затем меню (не чёрный экран).
2. Открыть **«Главная»**.
   * Если контент есть — появляются полки «Продолжить», «Раздачи», «Файлы на ПК».
   * Если пусто — **внизу экрана должна быть написана причина** (нет папок / каталог не
     просканирован / TorrServer не запущен). Переписать эту строку дословно в
     `$run\08-tv-home.txt`.
   * Нажать **INFO** (или TOOLS) — экран обновится.
3. Открыть **«Файлы»** → папка → файл → OK. Ожидается запуск видео.
   * Если вместо видео тост «Файл ещё не в каталоге — нажмите GREEN» — нажать **GREEN**
     (пересканировать папку), подождать 10 с, открыть файл снова.
4. Открыть **«Загрузки»**.
   * При работающем TorrServer список раздач не пустой.
   * При выключенном — сообщение про TorrServer одной понятной фразой (не «внутренняя ошибка»).
     Переписать фразу дословно в `$run\08-tv-torrents.txt`.
5. Открыть **«Настройки → Диагностика»**: светофор orc/TorrServer/ядро/DNS.
   Записать значения в `$run\08-tv-diag.txt`.

Снимки экрана ТВ (если получится) — в `$run\08-tv-*.png`.

## 9. Собрать логи

```powershell
Copy-Item .\logs\*.log $run -ErrorAction SilentlyContinue
Get-ChildItem .\data\library.db | Select-Object FullName, Length, LastWriteTime |
  Out-File "$run\09-db.txt"
```

Если с ТВ нужны логи приложения:

```powershell
sdb -s ($tvip + ':' + $sdbp) shell 0 vd_applog -d 2>&1 | Out-File "$run\09-tizen-applog.txt"
```

## 10. Отправить результат

```powershell
git checkout -b diagnostics/$(Get-Date -Format 'yyyy-MM-dd-HHmm')
git add $run
git commit -m "diagnostics: прогон empty-home/playback"
git push -u origin HEAD
```

В ответ разработчику — короткий отчёт (5–10 строк), **только факты**:

```
Пришёл: diagnostics/<ветка>, папка <$run>
HEAD: <вывод 00-head.txt>
Сборка: ok / ошибка (файл 03-build.txt)
TorrServer: echo 200 / 000 (файл 04-echo-after.txt)
Скан: state=done, files=<n>, sources=<n> / failed (06-job.json)
/play файла: mode=<…>, байт в первом фрагменте=<n> (07-*.json/bin)
ТВ «Главная»: полки есть / пусто, надпись: «…дословно…»
ТВ «Файлы»: видео играет / не играет, текст ошибки: «…дословно…»
ТВ «Загрузки»: список есть / сообщение: «…дословно…»
```

Ничего не «исправлять» и не переписывать своими словами — дословные тексты важнее аккуратности.

## 11. Если что-то пошло не так

| Что видно | Что делать |
|---|---|
| `go: command not found` | остановиться, сообщить разработчику (без Go новую сборку не получить) |
| `03-build.txt` содержит ошибки | остановиться, прислать файл; код не править |
| `05-health.txt` пустой / connection refused | служба `orc` не поднялась: `Get-Service orc`, `logs\orc-<дата>.log` → в `$run`, сообщить |
| `06-job.json` → `state=failed` | приложить файл; в `result`/`error` будет причина (например «не заданы папки») |
| `07-entries.txt` без колонки `id` | скан не записал каталог: приложить `06-job.json` и `06-home.json` |
| На ТВ по-прежнему чёрный экран | приложить `09-tizen-applog.txt` и снимок; это отдельная задача, дальше по списку не идти |
| Требуется решение (какую папку выбрать, ставить ли службу) | остановиться и спросить владельца/разработчика |

---

## Приложение. Что именно исправлено в этой ветке (для понимания, не для действий)

| Симптом | Причина | Что сделано |
|---|---|---|
| Локальные файлы не играли | скан только считал файлы и ничего не писал в каталог → у файла нет `id` → `/play` его не находит | скан пишет `media_source`/`media_item` (пачками, в транзакции), у файла появляется `f_…` |
| «Главная» пустая без объяснений | `/api/v1/home` был заглушкой 501, клиент показывал пусто | `/api/v1/home` отдаёт полки и `status.hints` — готовые фразы «почему пусто» |
| «TorrServer недоступен» + `INTERNAL` | клиент неверно разбирал тело ошибки `{error:{code,message}}`, сервер отдавал сырой текст | ошибка «TorrServer не запущен на ПК» с кодом `UPSTREAM_DOWN` и подсказкой; разбор тела ошибки исправлен |
| «История»/«Продолжить» пустые | торрент-сессии писались без `media_item_id`, SQL их отбрасывал | торрент-сессия заводится в каталоге; «Продолжить» выбирает строго последнюю запись |
| Папки задавались только правкой JSON | в морде не было редактора | блок «Файлы» → «папки с фильмами» → «Сохранить папки» → «Пересканировать» |
