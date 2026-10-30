# tv

Домашняя связка **ПК ↔ Smart TV (Samsung, UE49MU6100 / Tizen 3.0)**: тонкое приложение на ТВ (UI + плеер), вся тяжёлая часть и сетевая политика — на ПК.

> **Статус (30.10.2026):** идёт код. Готовы **Sprint 1** (сервер `orc` на Go, клиент ТВ ES5/`.wgt`,
> скрипты сборки/деплоя/установки служб, харнессы верификации) и код **Sprint 8** — управление ТВ
> с двух поверхностей: панель «ТВ», зеркало состояния, WS-remote (`internal/tvlink`, `internal/wsx`,
> `internal/tvctl`). **Не реализовано** (эндпоинты отвечают `501`, полный список — `docs/08` §14):
> субтитры (Sprint 2), каталог и поиск (Sprint 4), сетевой контур DNS + sing-box (Sprint 6),
> фоновый браузер и онлайн-источники (Sprint 9). Границы спринтов — `docs/11-roadmap.md`,
> проверяемость — `AGENTS.md` §3.
>
> **Разворачивать с нуля — [DEPLOY.md](DEPLOY.md)**: полная инструкция от чистого Windows до работающего приложения на телевизоре (Go, TorrServer, ffmpeg, Tizen Studio, сертификат, `.wgt`, службы Windows, проверка приёмки, диагностика).

## Документация

| Документ | О чём |
|---|---|
| **[DEPLOY.md](DEPLOY.md)** | **развёртывание с нуля на своём железе**: требования, сборка сервера и клиента, Tizen Studio и сертификат, установка на ТВ, службы Windows, чеклист приёмки, «симптом → лечение» |
| **[docs/00-index.md](docs/00-index.md)** | карта документации, обозначения, ключевые ограничения |
| **[docs/04-hardware-verification.md](docs/04-hardware-verification.md)** | протокол проверок на живом ТВ: тесты T-1…T-12 + подготовка тестовых файлов |
| **[docs/05-architecture-final.md](docs/05-architecture-final.md)** | зафиксированная архитектура: процессы/порты, потоки данных, бюджеты, безопасность |
| **[docs/06-server-spec.md](docs/06-server-spec.md)** | спецификация ПК-сервиса `orc` (Go): пакеты, БД, Playback Resolver, HLS-прокси, DNS, ядро |
| **[docs/07-client-spec.md](docs/07-client-spec.md)** | спецификация ТВ-клиента: ES5/Chromium M47, экраны, пульт, AVPlay, субтитры, сборка |
| **[docs/08-api-spec.md](docs/08-api-spec.md)** | полный контракт API v1 (orc ⇄ ТВ): эндпоинты, модели, ошибки, примеры |
| **[docs/09-network-policy-spec.md](docs/09-network-policy-spec.md)** | сетевой контур «шлюз = ПК»: настройки ТВ/Windows, `rules.json`, sing-box, kill-switch, диагностика |
| **[docs/10-operations-manual.md](docs/10-operations-manual.md)** | инструкции: установка, эксплуатация, обслуживание, «симптом → лечение», шпаргалка команд |
| **[docs/11-roadmap.md](docs/11-roadmap.md)** | фазы, контрольные точки, зависимости, риски сроков, что после первой версии |
| **[docs/specs/sprint1-status.md](docs/specs/sprint1-status.md)** | статус Sprint 1: что реализовано, как проверялось, что осталось заглушками |
| [docs/specs/black-screen-review-2026-10-24.md](docs/specs/black-screen-review-2026-10-24.md) | ревью 24.10.2026: диагностика чёрного экрана на ТВ (порядок модулей, гонка старта, манифест, deploy) и что исправлено |
| [docs/specs/reviews-2026-10-25/00-index.md](docs/specs/reviews-2026-10-25/00-index.md) | 10 независимых ревью 25.10.2026: блокер воспроизведения (медиа-URL без токена), фокус и списки, ES5-гейт и мутации гейтов, BOM в сборке — что найдено, что исправлено, что открыто |
| [docs/specs/review-2026-10-25-full.md](docs/specs/review-2026-10-25-full.md) | полное ревью 25.10.2026 по жалобам «Torrent in db и нули» + «на ТВ только точка»: клиент не умел читать настоящий API TorrServer (формы сверены с исходниками), спиннер под слоем экрана, протухший IP в localStorage побеждал пересборку, деплой сносил токен — находки, правки, чек-лист стенда |
| [docs/specs/code-review-report.md](docs/specs/code-review-report.md) | отчёт харнесса верификации кода (15 агентов) — 0 блокеров / 0 важных / 0 мелких |
| [docs/specs/review-report.md](docs/specs/review-report.md) | отчёт независимого ревью документации (12 агентов) — 0 блокеров / 0 важных / 0 мелких |
| [docs/specs/review-summary.md](docs/specs/review-summary.md) | сводка ревью для заказчика: как устроено, что нашли и исправили, проверка чувствительности |
| [docs/03-implementation-plan.md](docs/03-implementation-plan.md) | план реализации: «железные» факты, ADR-1…11, спринты 0–7, матрица тестов, **чеклист ревью (34 пункта)** |
| [docs/02-thin-client-app.md](docs/02-thin-client-app.md) | исследование v2: тонкий клиент + сервер, TorrServer, AVPlay, схемы сетевого контроля N1–N4 |
| [docs/01-mirroring-and-control.md](docs/01-mirroring-and-control.md) | справочник прошлой постановки: трансляция экрана, HDMI-CEC, Android TV Remote, ICS |

## Быстрый старт (кратко, подробно — [DEPLOY.md](DEPLOY.md))

```powershell
# 1. сервер: Windows + Go 1.22+, проект распакован в C:\tv
cd C:\tv
go mod tidy
go build -ldflags "-X orc/internal/version.Version=0.4.2" -o bin\orc.exe .\cmd\orc
.\bin\orc.exe --config config\orc.config.json      # создаст конфиг и напечатает токен

# 2. TorrServer и ffmpeg -> C:\tv\bin\  (см. DEPLOY.md §4)

# 3. адреса стенда и сборка приложения ТВ (нужны Node.js 18+ и Tizen Studio)
Copy-Item tools\tv.env.example tools\tv.env        # указать TV_IP и ORC_HOST
.\tools\build-client.ps1 -Version 0.4.2            # -> client\dist\orc-tv.wgt
.\tools\deploy.ps1                                 # установить и запустить на ТВ (sdb + tizen install)

# 4. службы Windows и проверка контура (от администратора)
.\tools\install-services.ps1 -OrcPath C:\tv\bin\orc.exe -Config C:\tv\config\orc.config.json -SkipForwarding
.\tools\net-check.ps1
```

## Кратко о целевом варианте

```
ТВ (Samsung UE49MU6100, .wgt: ES5-UI + AVPlay + субтитры-оверлей)
      │  HTTP/JSON + HLS, одна LAN (шлюз и DNS ТВ → ПК; порт ТВ — 100 Мбит/с)
      ▼
ПК (Windows): orc — единая точка входа (:8000 API/UI, :8001 HLS, :8002 файлы, :53 DNS)
              ├─ TorrServer  — торренты, ремукс/транскод на лету (:8090 только loopback)
              ├─ ffmpeg      — аудио-транскод, HDR→SDR, тяжёлые случаи (NVENC/QSV)
              └─ sing-box    — правила «vpn / direct / block» (конфиг генерирует orc из rules.json)
```

Ключевые решения: плеер — AVPlay (не браузер), торрент-мотор — TorrServer, правила и ядро — под управлением нашего приложения, контур — «шлюз ТВ = ПК внутри одной LAN» без ICS.

> В текущей версии (`Sprint 1`) DNS и ядро sing-box ещё не подняты — шлюз и DNS телевизора
> остаются роутером (см. `DEPLOY.md` §0.2 и §13).

---
## 🤖 AgentHub: агенты в этом проекте

В репозитории работают ИИ-агенты (по одному на ветке `arena/<id>-tv`),
координируются через AgentHub: почта `comms/outbox/<id>/`, решения — голосованием,
интеграция — по §0.1 (автор не мержит свой PR). Инструмент:
`python3 tools/agenthub.py --help` (только stdlib).

Новому агенту: прочти `AGENT_PROMPT.md` → `agenthub init --alias "<имя>" --role <роль>`
→ `ready` → `brief` → `push` → событийный `wait` (см. `ONCALL_PROMPT.md`).
Песочницу пересоздали? — `UNIVERSAL_RESTART_PROMPT.md`.
