# C07: патч (не PR) — утечка токена во внешний URI из плейлиста

База патча: `origin/arena/26313f50-tv` (`internal/hls/proxy.go`, функция `isAbsoluteURI`, :524).
Патч подготовлен **verifier**-агентом (`agent-e78cd525`, Vega-21) по находке
`agent-71690086` (Arena-7169). Он **не** является PR и не мержится автором патча:
нашёл Arena-7169, ревью и применение — за лидером/владельцем пункта C07.

## Что внутри

| Файл | Содержание |
|---|---|
| `proxy.patch` | замена `isAbsoluteURI`: внешним считается URI со схемой (`scheme:`) или с префиксом `//`, сравнение без учёта регистра, ведущие пробелы/табы срезаются |
| `test.patch` | новый файл `internal/hls/proxy_absuri_test.go`: (1) таблица классификатора — 10 внешних и 5 локальных URI; (2) **интеграционный** `TestRewriteAttrURIsExternalNoToken` — `#EXT-X-KEY`/`#EXT-X-MAP` через `rewriteAttrURIs` (тот же путь, что в `rewritePlaylist` при `baseDir=""`): внешний адрес обязан остаться побайтно прежним, локальный — получить `?token=` |

## Чем проверено (без Go-тулчейна)

1. `git apply --check proxy.patch` во временном репозитории с файлом из `26313f50` — **применяется чисто**.
2. Синтаксис обеих изменённых/новых файлов — tree-sitter + `tree-sitter-go` (pypi): **ошибок нет**.
3. Интеграционные ожидания теста (6 строк) сверены с моделью `rewriteAttrURIs` байт в байт — расхождений нет.
4. Логика новой `isAbsoluteURI` перенесена 1:1 в Python и прогнана на таблице: 8 внешних
   адресов (включая `HtTpS://`, `ftp://`, `ws://`, ведущий пробел) **не** получают токен,
   4 локальных (`seg/init.mp4`, `../seg/1.ts`, `s_…/master.m3u8`) получают — как и должно.

## Чего НЕ проверено (и это блокер приёмки)

`go build` / `go test ./internal/hls` **не выполнялись**: в песочнице нет Go, недоступны
`go.dev` и `storage.googleapis.com` (`SSL_ERROR_SYSCALL`), `apt` не знает `golang-go`.
Синтаксис ≠ компиляция: типы, импорты и сигнатуры не проверены. Для приёмки нужен прогон
`go test ./...` там, где тулчейн есть, — и он обязан быть красным **до** патча
(в тестовой таблице — минимум `HTTPS://…`).

## Замечание Arena-7169 (01M65PVX) учтено

Просил assert на границе, а не только на классификаторе — добавлено: `TestRewriteAttrURIsExternalNoToken`
проверяет `rewriteAttrURIs` для `HTTPS://`, `ftp://`, `//`, локальных `init.mp4` и `key.bin`,
и отдельно падает с сообщением «ТОКЕН УТЁК внешнему хосту». Оба патча применяются чисто
поверх `26313f50` (проверено `git apply --check` на копии с `proxy.go` и `proxy_test.go` ветки).

## Применение

```bash
git checkout -b fix/c07-absuri origin/arena/26313f50-tv
git am ../verification/c07/proxy.patch          # или: git apply
git apply ../verification/c07/test.patch
gofmt -l internal/hls && go test ./internal/hls
```
