# Отчёт верификации кода orc

Прогон: 2026-10-24 00:13:29 · агентов: 15 · замечаний: 12 (блокеров 0, важных 0, мелких 0, к сведению 12)

Метод: каждый агент — отдельный процесс в изолированной копии репозитория; агенты запускаются параллельно и не видят выводов друг друга. Проверка идёт по документации-контракту (`docs/…`), а не по памяти: расхождение кода и спеки — это и есть находка. Воспроизвести: `python3 tools/code-review/runner.py`.

## Сводка по агентам

| Агент | Мандат | Замечаний | Статус | Секунд |
|---|---|---|---|---|
| C01-structure | структура кода: файлы, пакеты, соответствие docs/06 §2 | 7 | ✅ | 0.1 |
| C02-goparse | синтаксис Go (tree-sitter): разбор без ошибок, форматирование, мусор | 0 | ✅ | 0.4 |
| C03-symbols | кросс-пакетные ссылки: импорты, символы, дубликаты объявлений | 0 | ✅ | 0.6 |
| C04-routes | маршруты API в коде ⇄ docs/08 (полнота и отсутствие лишнего) | 1 | ✅ | 0.1 |
| C05-config | конфигурация: структуры кода ⇄ пример orc.config.json в docs/06 §3 | 0 | ✅ | 0.1 |
| C06-schema | схема БД: schema.sql ⇄ docs/06 §4 и SQL в репозиториях | 0 | ✅ | 0.1 |
| C07-es5 | клиент ТВ: ES5-совместимость и banned-список | 0 | ✅ | 1.1 |
| C08-contract | контракт клиент ↔ сервер: вызовы эндпоинтов и поля ответов | 0 | ✅ | 0.1 |
| C09-ports | адреса и порты: канон 8000/8001/8002/53/8090, LAN 192.168.1.0/24 | 0 | ✅ | 0.2 |
| C10-integrations | интеграции: маршруты TorrServer и ключи sing-box ⇄ docs/06 §7 и docs/09 | 0 | ✅ | 0.1 |
| C11-powershell | PowerShell-скрипты: синтаксис-эвристики, tv.env, канонический набор | 1 | ✅ | 0.1 |
| C12-security | безопасность: авторизация, секреты в логах, loopback TorrServer, LAN-only | 0 | ✅ | 0.1 |
| C13-avplay | AVPlay-цикл: stop/open при смене режима, seek, жизненный цикл сессии | 0 | ✅ | 0.1 |
| C14-docsync | синхронизация «код ↔ доки»: константы и упомянутые документы существуют | 0 | ✅ | 0.1 |
| C15-client-api |  | 3 | ✅ | 0.7 |

## К сведению (12)

- **Много неиспользуемых методов ORC.api** — `client/js/` _(C15-client-api, уверенность: high)_
  - Не вызываются: TIMEOUTS, abortAll, baseUrl, config, configPut, del, favorites, history, job, netConnections, netRules, netRulesPresets
  - → Проверить, не осталось ли мёртвого кода после рефакторинга.
- **Много неиспользуемых методов ORC.focus** — `client/js/` _(C15-client-api, уверенность: high)_
  - Не вызываются: activate, currentGroup, move, paint, popTo, stackSize
  - → Проверить, не осталось ли мёртвого кода после рефакторинга.
- **Много неиспользуемых методов ORC.player** — `client/js/` _(C15-client-api, уверенность: high)_
  - Не вызываются: AVPLAY_ERRORS, HEARTBEAT_MS, close, humanError, setBuffered, setDroppedFrames
  - → Проверить, не осталось ли мёртвого кода после рефакторинга.
- **Часть эндпоинтов — заглушки 501** — `internal/api/server.go:102` _(C04-routes, уверенность: high)_
  - Заглушки: GET /api/v1/home, GET /api/v1/catalog/{kind}, GET /api/v1/search, GET /api/v1/net/status, GET /api/v1/net/rules, PUT /api/v1/net/rules, GET /api/v1/net/rules/presets, POST /api/v1/net/check, GET /api/v1/net/whoami, GET /api/v1/net/connections, POST /api/v1/net/forwarding, POST /api/v1/browser/open, GET /api/v1/browser/{id}, DELETE /api/v1/browser/{id}, POST /api/v1/browser/{id}/input, POST /api/v1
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
