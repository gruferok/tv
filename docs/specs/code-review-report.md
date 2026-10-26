# Отчёт верификации кода orc

Прогон: 2026-10-25 23:51:09 · агентов: 15 · замечаний: 33 (блокеров 0, важных 24, мелких 0, к сведению 9)

Метод: каждый агент — отдельный процесс в изолированной копии репозитория; агенты запускаются параллельно и не видят выводов друг друга. Проверка идёт по документации-контракту (`docs/…`), а не по памяти: расхождение кода и спеки — это и есть находка. Воспроизвести: `python3 tools/code-review/runner.py`.

## Сводка по агентам

| Агент | Мандат | Замечаний | Статус | Секунд |
|---|---|---|---|---|
| C01-structure | структура кода: файлы, пакеты, соответствие docs/06 §2 | 7 | ✅ | 0.0 |
| C02-goparse | синтаксис Go (tree-sitter): разбор без ошибок, форматирование, мусор | 1 | ✅ | 0.1 |
| C03-symbols | кросс-пакетные ссылки: импорты, символы, дубликаты объявлений | 1 | ✅ | 0.1 |
| C04-routes | маршруты API в коде ⇄ docs/08 (полнота и отсутствие лишнего) | 1 | ✅ | 0.1 |
| C05-config | конфигурация: структуры кода ⇄ пример orc.config.json в docs/06 §3 | 0 | ✅ | 0.1 |
| C06-schema | схема БД: schema.sql ⇄ docs/06 §4 и SQL в репозиториях | 0 | ✅ | 0.1 |
| C07-es5 | клиент ТВ: ES5-совместимость и banned-список | 0 | ✅ | 0.2 |
| C08-contract | контракт клиент ↔ сервер: вызовы эндпоинтов и поля ответов | 0 | ✅ | 0.1 |
| C09-ports | адреса и порты: канон 8000/8001/8002/53/8090, LAN 192.168.1.0/24 | 0 | ✅ | 0.2 |
| C10-integrations | интеграции: маршруты TorrServer и ключи sing-box ⇄ docs/06 §7 и docs/09 | 0 | ✅ | 0.1 |
| C11-powershell | PowerShell-скрипты: синтаксис-эвристики, tv.env, канонический набор | 1 | ✅ | 0.1 |
| C12-security | безопасность: авторизация, секреты в логах, loopback TorrServer, LAN-only | 0 | ✅ | 0.1 |
| C13-avplay | AVPlay-цикл: stop/open при смене режима, seek, жизненный цикл сессии | 0 | ✅ | 0.1 |
| C14-docsync | синхронизация «код ↔ доки»: константы и упомянутые документы существуют | 0 | ✅ | 0.0 |
| C15-client-api |  | 22 | ✅ | 0.0 |

## Важно (24)

- **Агент упал при проверке** — `` _(C02-goparse, уверенность: high)_
  - Traceback (most recent call last):   File "/home/user/tv/tools/code-review/lib.py", line 265, in main     findings = run(root) or []                ^^^^^^^^^   File "/home/user/tv/tools/code-review/agents/c02_goparse.py", line 21, in run     root_node = parse_go(text)                 ^^^^^^^^^^^^^^   File "/home/user/tv/tools/code-review/lib.py", line 97, in parse_go     return go_parser().parse(source.encode("utf-8")).root_node            ^^^^^^^^^^^   File "/home/user/tv/tools/code-review/lib.py", line 88, in go_parser     from tree_sitter import Language, Parser  # импорт внутри функции: аг
- **Агент упал при проверке** — `` _(C03-symbols, уверенность: high)_
  - Traceback (most recent call last):   File "/home/user/tv/tools/code-review/lib.py", line 265, in main     findings = run(root) or []                ^^^^^^^^^   File "/home/user/tv/tools/code-review/agents/c03_symbols.py", line 76, in run     pkgs = collect_packages(root)            ^^^^^^^^^^^^^^^^^^^^^^   File "/home/user/tv/tools/code-review/agents/c03_symbols.py", line 37, in collect_packages     for name, kind in go_declarations(text).items():                       ^^^^^^^^^^^^^^^^^^^^^   File "/home/user/tv/tools/code-review/lib.py", line 140, in go_declarations     root = parse_go(source
- **JS не разобран для проверки API клиента** — `client/js/api.js` _(C15-client-api, уверенность: high)_
  - нет esprima
  - → Проверить синтаксис (ES5) — см. агент C07.
- **JS не разобран для проверки API клиента** — `client/js/app.js` _(C15-client-api, уверенность: high)_
  - нет esprima
  - → Проверить синтаксис (ES5) — см. агент C07.
- **JS не разобран для проверки API клиента** — `client/js/boot-guard.js` _(C15-client-api, уверенность: high)_
  - нет esprima
  - → Проверить синтаксис (ES5) — см. агент C07.
- **JS не разобран для проверки API клиента** — `client/js/focus.js` _(C15-client-api, уверенность: high)_
  - нет esprima
  - → Проверить синтаксис (ES5) — см. агент C07.
- **JS не разобран для проверки API клиента** — `client/js/keys.js` _(C15-client-api, уверенность: high)_
  - нет esprima
  - → Проверить синтаксис (ES5) — см. агент C07.
- **JS не разобран для проверки API клиента** — `client/js/net.js` _(C15-client-api, уверенность: high)_
  - нет esprima
  - → Проверить синтаксис (ES5) — см. агент C07.
- **JS не разобран для проверки API клиента** — `client/js/player.js` _(C15-client-api, уверенность: high)_
  - нет esprima
  - → Проверить синтаксис (ES5) — см. агент C07.
- **JS не разобран для проверки API клиента** — `client/js/store.js` _(C15-client-api, уверенность: high)_
  - нет esprima
  - → Проверить синтаксис (ES5) — см. агент C07.
- **JS не разобран для проверки API клиента** — `client/js/subs.js` _(C15-client-api, уверенность: high)_
  - нет esprima
  - → Проверить синтаксис (ES5) — см. агент C07.
- **JS не разобран для проверки API клиента** — `client/js/theme.js` _(C15-client-api, уверенность: high)_
  - нет esprima
  - → Проверить синтаксис (ES5) — см. агент C07.
- **JS не разобран для проверки API клиента** — `client/js/tvlink.js` _(C15-client-api, уверенность: high)_
  - нет esprima
  - → Проверить синтаксис (ES5) — см. агент C07.
- **JS не разобран для проверки API клиента** — `client/js/ui.js` _(C15-client-api, уверенность: high)_
  - нет esprima
  - → Проверить синтаксис (ES5) — см. агент C07.
- **JS не разобран для проверки API клиента** — `client/js/views/card.js` _(C15-client-api, уверенность: high)_
  - нет esprima
  - → Проверить синтаксис (ES5) — см. агент C07.
- **JS не разобран для проверки API клиента** — `client/js/views/catalog.js` _(C15-client-api, уверенность: high)_
  - нет esprima
  - → Проверить синтаксис (ES5) — см. агент C07.
- **JS не разобран для проверки API клиента** — `client/js/views/downloads.js` _(C15-client-api, уверенность: high)_
  - нет esprima
  - → Проверить синтаксис (ES5) — см. агент C07.
- **JS не разобран для проверки API клиента** — `client/js/views/files.js` _(C15-client-api, уверенность: high)_
  - нет esprima
  - → Проверить синтаксис (ES5) — см. агент C07.
- **JS не разобран для проверки API клиента** — `client/js/views/home.js` _(C15-client-api, уверенность: high)_
  - нет esprima
  - → Проверить синтаксис (ES5) — см. агент C07.
- **JS не разобран для проверки API клиента** — `client/js/views/player.js` _(C15-client-api, уверенность: high)_
  - нет esprima
  - → Проверить синтаксис (ES5) — см. агент C07.
- **JS не разобран для проверки API клиента** — `client/js/views/search.js` _(C15-client-api, уверенность: high)_
  - нет esprima
  - → Проверить синтаксис (ES5) — см. агент C07.
- **JS не разобран для проверки API клиента** — `client/js/views/settings.js` _(C15-client-api, уверенность: high)_
  - нет esprima
  - → Проверить синтаксис (ES5) — см. агент C07.
- **JS не разобран для проверки API клиента** — `client/js/vkbd.js` _(C15-client-api, уверенность: high)_
  - нет esprima
  - → Проверить синтаксис (ES5) — см. агент C07.
- **JS не разобран для проверки API клиента** — `client/loader.js` _(C15-client-api, уверенность: high)_
  - нет esprima
  - → Проверить синтаксис (ES5) — см. агент C07.

## К сведению (9)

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
