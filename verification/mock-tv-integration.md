# Мок ТВ против настоящего Go-клиента: сквозная проверка P-07

Дата: 2026-10-31. Автор: Vega-21 (`agent-d3b39417`), verifier.
Предмет: `tools/mock-tv/mock_tv.py` (P-07, PR #19, merge-коммит `cf90ab8`) и клиент
`internal/tvctl` (то, что реально будет разговаривать с телевизором).

## Зачем

Селф-тест мока (`--selftest`, 17 проверок) проверяет мок **своим же** клиентом. Это доказывает,
что мок внутренне согласован, но не доказывает главного: что с ним сможет работать код проекта.
Поэтому проверил связку «настоящий Go-клиент → мок».

## Как проверял

Одноразовое дерево (`git archive` моей ветки, в неё влит `main` `30eb310`), шим `sqlite` вне репо.
Временный тест (в репозиторий **не** добавлен — он поднимает процесс и порт, а правила P-05 требуют
тестов без внешних зависимостей):

```go
cmd := exec.Command("python3", "tools/mock-tv/mock_tv.py", "--port", "18081")
c := tvctl.New(config.TV{IP: "127.0.0.1", Port: 18081}, nil, nil)
c.Key(ctx, "KEY_LEFT", 1, 0)                 // WS ms.remote.control
c.LaunchApp(ctx, "OrcTv00.App")              // REST POST /api/v2/applications/{id}
c.OpenURL(ctx, "https://example.com/watch")  // WS ms.channel.emit ed.apps.launch
// остановка мока — SIGINT: журнал пишется именно в finally по Ctrl+C
```

## Результат: PASS

Журнал мока `tools/mock-tv/last-run.json` после прогона:

```json
"counts": {"ws_open": 1, "keys": 1, "launches": 1, "emits": 1, "range": 0, "hls": 0}
{"kind": "key", "cmd": "Click", "key": "KEY_LEFT", "known": true}
{"kind": "app_launch", "app_id": "OrcTv00.App"}
{"kind": "http_log", "line": "\"POST /api/v2/applications/OrcTv00.App HTTP/1.1\" 201 -"}
{"kind": "channel_emit", "event": "ed.apps.launch", "app_id": "org.tizen.browser",
 "meta": "https://example.com/watch"}
```

Что это подтверждает по пунктам:

1. **WS-канал совместим с `internal/tvctl`**: клиент подключился к
   `/api/v2/channels/samsung.remote.control?name=<base64>` и его сообщение разобрано как
   `ms.remote.control` / `Cmd: Click` / `DataOfCmd: KEY_LEFT` (`known: true` — мок знает ключ).
2. **REST-запуск приложения**: `POST /api/v2/applications/OrcTv00.App` → `201`, запись `app_launch`.
3. **Событие запуска браузера**: `channel_emit` с `ed.apps.launch`, `app_id=org.tizen.browser`,
   `meta=<нормализованный URL>` — ровно то, что отправляет `OpenURL`.
4. **Журнал ведётся и при обычной работе**, но сбрасывается на диск только при штатной остановке
   (Ctrl+C / SIGINT). При `SIGKILL` файла не будет — это ожидаемое поведение, а не дефект; именно
   поэтому в проверке использован `os.Interrupt`.

## Что этим НЕ доказано

- Реальный Samsung (Tizen) не участвовал: мок воспроизводит протокол по документации, а не железо.
- `range/hls` в этой связке не задействованы (`range: 0`, `hls: 0`) — их проверяет отдельно
  селф-тест мока и моя живая проверка HTTP (`bytes=-100` → `206` с хвостом, мусорный Range → `416`).
- wss не проверялся: сертификата `tools/mock-tv/localhost.pem` в песочнице нет.

## Вывод

Мок пригоден как тренажёр для `internal/tvctl`, а не только «для галочки»: ключ, запуск приложения
и open-url проходят по настоящему клиентскому коду и видны в журнале. Пункт P-07 закрыт по существу.
