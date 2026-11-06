# Отчёт верификации кода orc

Прогон: 2026-11-06 00:20:02 · агентов: 15 · замечаний: 23 (блокеров 0, важных 0, мелких 12, к сведению 11)

Метод: каждый агент — отдельный процесс в изолированной копии репозитория; агенты запускаются параллельно и не видят выводов друг друга. Проверка идёт по документации-контракту (`docs/…`), а не по памяти: расхождение кода и спеки — это и есть находка. Воспроизвести: `python3 tools/code-review/runner.py`.

## Сводка по агентам

| Агент | Мандат | Замечаний | Статус | Секунд |
|---|---|---|---|---|
| C01-structure | структура кода: файлы, пакеты, соответствие docs/06 §2 | 8 | ✅ | 0.1 |
| C02-goparse | синтаксис Go (tree-sitter): разбор без ошибок, форматирование, мусор | 1 | ✅ | 0.8 |
| C03-symbols | кросс-пакетные ссылки: импорты, символы, дубликаты объявлений | 0 | ✅ | 1.0 |
| C04-routes | маршруты API в коде ⇄ docs/08 (полнота и отсутствие лишнего) | 1 | ✅ | 0.1 |
| C05-config | конфигурация: структуры кода ⇄ пример orc.config.json в docs/06 §3 | 0 | ✅ | 0.0 |
| C06-schema | схема БД: schema.sql ⇄ docs/06 §4 и SQL в репозиториях | 0 | ✅ | 0.1 |
| C07-es5 | клиент ТВ: ES5-совместимость и banned-список | 0 | ✅ | 1.8 |
| C08-contract | контракт клиент ↔ сервер: вызовы эндпоинтов и поля ответов | 0 | ✅ | 0.1 |
| C09-ports | адреса и порты: канон 8000/8001/8002/53/8090, LAN 192.168.1.0/24 | 10 | ✅ | 0.4 |
| C10-integrations | интеграции: маршруты TorrServer и ключи sing-box ⇄ docs/06 §7 и docs/09 | 0 | ✅ | 0.2 |
| C11-powershell | PowerShell-скрипты: синтаксис-эвристики, tv.env, канонический набор | 1 | ✅ | 0.2 |
| C12-security | безопасность: авторизация, секреты в логах, loopback TorrServer, LAN-only | 0 | ✅ | 0.2 |
| C13-avplay | AVPlay-цикл: stop/open при смене режима, seek, жизненный цикл сессии | 0 | ✅ | 0.1 |
| C14-docsync | синхронизация «код ↔ доки»: константы и упомянутые документы существуют | 0 | ✅ | 0.2 |
| C15-client-api |  | 2 | ✅ | 1.1 |

## Мелкое (12)

- **Хардкод адреса ПК** — `internal/api/health_test.go:46` _(C09-ports, уверенность: high)_
  - rec := getHealth(srv, "192.168.1.10:5000")
  - → Ссылки на потоки собираются из адреса запроса (hostOf) — иначе ТВ по Wi-Fi не подключится.
- **Хардкод адреса ПК** — `internal/api/health_test.go:58` _(C09-ports, уверенность: high)_
  - rec := getHealth(srv, "192.168.1.10:5000")
  - → Ссылки на потоки собираются из адреса запроса (hostOf) — иначе ТВ по Wi-Fi не подключится.
- **Хардкод адреса ПК** — `internal/api/health_test.go:78` _(C09-ports, уверенность: high)_
  - rec = getHealth(srv, "192.168.1.10:5000")
  - → Ссылки на потоки собираются из адреса запроса (hostOf) — иначе ТВ по Wi-Fi не подключится.
- **Хардкод адреса ПК** — `internal/api/token_rotate_test.go:40` _(C09-ports, уверенность: high)_
  - check.RemoteAddr = "192.168.1.10:5000"
  - → Ссылки на потоки собираются из адреса запроса (hostOf) — иначе ТВ по Wi-Fi не подключится.
- **Хардкод адреса ПК** — `internal/api/token_rotate_test.go:86` _(C09-ports, уверенность: high)_
  - req.RemoteAddr = "192.168.1.10:5000"
  - → Ссылки на потоки собираются из адреса запроса (hostOf) — иначе ТВ по Wi-Fi не подключится.
- **Хардкод адреса ПК** — `internal/api/token_rotate_test.go:126` _(C09-ports, уверенность: high)_
  - req.RemoteAddr = "192.168.1.10:5000"
  - → Ссылки на потоки собираются из адреса запроса (hostOf) — иначе ТВ по Wi-Fi не подключится.
- **Хардкод адреса ПК** — `internal/api/tv_commands_test.go:28` _(C09-ports, уверенность: high)_
  - req.RemoteAddr = "192.168.1.10:5000"
  - → Ссылки на потоки собираются из адреса запроса (hostOf) — иначе ТВ по Wi-Fi не подключится.
- **Хардкод адреса ПК** — `internal/api/tv_remote_test.go:29` _(C09-ports, уверенность: high)_
  - req.RemoteAddr = "192.168.1.10:5000"
  - → Ссылки на потоки собираются из адреса запроса (hostOf) — иначе ТВ по Wi-Fi не подключится.
- **Неканонический адрес** — `internal/log/log_test.go:112` _(C09-ports, уверенность: high)_
  - 192.168.1.5: канон — 192.168.1.0/24, 192.168.1.1, 192.168.1.10, 192.168.1.60.
  - → Использовать канон или имя параметра (адрес ПК передаётся клиентом).
- **Хардкод адреса ПК** — `internal/tvctl/tvctl_test.go:96` _(C09-ports, уверенность: high)_
  - {"  http://192.168.1.10:8000/  ", "http://192.168.1.10:8000/"},
  - → Ссылки на потоки собираются из адреса запроса (hostOf) — иначе ТВ по Wi-Fi не подключится.
- **Go-файлы вне заявленной структуры** — `verification/gates/toolchain-shim` _(C01-structure, уверенность: high)_
  - Каталог verification/gates/toolchain-shim не описан в docs/06 §2.
  - → Перенести в internal/<пакет> или описать в спеке.
- **Имя пакета не совпадает с каталогом** — `verification/gates/toolchain-shim/sqlite.go:1` _(C02-goparse, уверенность: high)_
  - package sqlite в каталоге toolchain-shim: читателю тяжело ориентироваться.
  - → Привести к имени каталога.

## К сведению (11)

- **Много неиспользуемых методов ORC.api** — `client/js/` _(C15-client-api, уверенность: high)_
  - Не вызываются: TIMEOUTS, abortAll, baseUrl, config, configPut, del, favorites, history, job, netConnections, netRules, netRulesPresets
  - → Проверить, не осталось ли мёртвого кода после рефакторинга.
- **Много неиспользуемых методов ORC.player** — `client/js/` _(C15-client-api, уверенность: high)_
  - Не вызываются: AVPLAY_ERRORS, HEARTBEAT_MS, close, ensureOutputElement, humanError, setBuffered, setDroppedFrames
  - → Проверить, не осталось ли мёртвого кода после рефакторинга.
- **Часть эндпоинтов — заглушки 501** — `internal/api/server.go:106` _(C04-routes, уверенность: high)_
  - Заглушки: GET /api/v1/catalog/{kind}, GET /api/v1/search, GET /api/v1/net/status, GET /api/v1/net/rules, PUT /api/v1/net/rules, GET /api/v1/net/rules/presets, POST /api/v1/net/check, GET /api/v1/net/whoami, GET /api/v1/net/connections, POST /api/v1/net/forwarding, POST /api/v1/browser/open, GET /api/v1/browser/{id}, DELETE /api/v1/browser/{id}, POST /api/v1/browser/{id}/input, POST /api/v1/browser/{id}/wind
  - → Хранить список в docs/08 (раздел «статус реализации»), чтобы клиент знал, чего ждать.
- **Пакет заявлен, но ещё не реализован** — `internal/catalog` _(C01-structure, уверенность: high)_
  - internal/catalog описан в docs/06 §2; по плану — Sprint 4.
  - → Оставить как есть, пока спринт не начат (это осознанный пробел).
- **Пакет заявлен, но ещё не реализован** — `internal/corectl` _(C01-structure, уверенность: high)_
  - internal/corectl описан в docs/06 §2; по плану — Sprint 6.
  - → Оставить как есть, пока спринт не начат (это осознанный пробел).
- **Пакет заявлен, но ещё не реализован** — `internal/dnssrv` _(C01-structure, уверенность: high)_
  - internal/dnssrv описан в docs/06 §2; по плану — Sprint 6.
  - → Оставить как есть, пока спринт не начат (это осознанный пробел).
- **Пакет заявлен, но ещё не реализован** — `internal/netwatch` _(C01-structure, уверенность: high)_
  - internal/netwatch описан в docs/06 §2; по плану — Sprint 6.
  - → Оставить как есть, пока спринт не начат (это осознанный пробел).
- **Пакет заявлен, но ещё не реализован** — `internal/scan` _(C01-structure, уверенность: high)_
  - internal/scan описан в docs/06 §2; по плану — Sprint 4.
  - → Оставить как есть, пока спринт не начат (это осознанный пробел).
- **Пакет заявлен, но ещё не реализован** — `internal/search` _(C01-structure, уверенность: high)_
  - internal/search описан в docs/06 §2; по плану — Sprint 4.
  - → Оставить как есть, пока спринт не начат (это осознанный пробел).
- **Пакет заявлен, но ещё не реализован** — `internal/subtitles` _(C01-structure, уверенность: high)_
  - internal/subtitles описан в docs/06 §2; по плану — Sprint 2.
  - → Оставить как есть, пока спринт не начат (это осознанный пробел).
- **tv.env создаётся локально** — `tools/tv.env.example` _(C11-powershell, уверенность: high)_
  - tools/tv.env не коммитится (адреса стенда) — в репозитории лежит шаблон.
  - → На стенде: Copy-Item tools\tv.env.example tools\tv.env и указать TV_IP/ORC_HOST.

## Воспроизводимость

```bash
python3 tools/code-review/runner.py            # все проверки
python3 tools/code-review/runner.py --jobs 8   # больше параллелизма
python3 tools/code-review/runner.py --only c03,c04
```
