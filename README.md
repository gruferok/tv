# tv

Домашняя связка **ПК ↔ Smart TV (Samsung, UE49MU6100 / Tizen 3.0)**: тонкое приложение на ТВ (UI + плеер), вся тяжёлая часть и сетевая политика — на ПК.

> **Статус:** проектирование. Реализация не начата — по решению заказчика сначала полностью документируем и проводим ревью (15.10.2026).

## Документация

| Документ | О чём |
|---|---|
| **[docs/00-index.md](docs/00-index.md)** | карта документации, обозначения, ключевые ограничения |
| **[docs/04-hardware-verification.md](docs/04-hardware-verification.md)** | протокол проверок на живом ТВ: тесты T-1…T-12 + подготовка тестовых файлов |
| **[docs/05-architecture-final.md](docs/05-architecture-final.md)** | зафиксированная архитектура: процессы/порты, потоки данных, бюджеты, безопасность |
| **[docs/06-server-spec.md](docs/06-server-spec.md)** | спецификация ПК-сервиса `orc` (Go): пакеты, БД, Playback Resolver, HLS-прокси, DNS, ядро |
| **[docs/07-client-spec.md](docs/07-client-spec.md)** | спецификация ТВ-клиента: ES5/Chromium M47, экраны, пульт, AVPlay, субтитры, сборка |
| **[docs/08-api-spec.md](docs/08-api-spec.md)** | полный контракт API v1 (orc ⇄ ТВ): эндпоинты, модели, ошибки, примеры |
| **[docs/09-network-policy-spec.md](docs/09-network-policy-spec.md)** | сетевой контур «шлюз = ПК»: настройки ТВ/Windows, `rules.json`, sing-box, kill-switch, диагностика |
| **[docs/10-operations-manual.md](docs/10-operations-manual.md)** | инструкции: установка, эксплуатация, обслуживание, «симптом → лечение», шпаргалка команд |
| **[docs/11-roadmap.md](docs/11-roadmap.md)** | фазы, контрольные точки, зависимости, риски сроков, что после первой версии |
| **[docs/specs/review-report.md](docs/specs/review-report.md)** | отчёт независимого ревью документации (12 агентов) — финальный прогон: 0 блокеров / 0 важных / 0 мелких |
| **[docs/specs/review-summary.md](docs/specs/review-summary.md)** | сводка ревью для заказчика: как устроено, что нашли и исправили, проверка чувствительности |
| [docs/03-implementation-plan.md](docs/03-implementation-plan.md) | план реализации: «железные» факты, ADR-1…11, спринты 0–7, матрица тестов, **чеклист ревью (34 пункта)** |
| [docs/02-thin-client-app.md](docs/02-thin-client-app.md) | исследование v2: тонкий клиент + сервер, TorrServer, AVPlay, схемы сетевого контроля N1–N4 |
| [docs/01-mirroring-and-control.md](docs/01-mirroring-and-control.md) | справочник прошлой постановки: трансляция экрана, HDMI-CEC, Android TV Remote, ICS |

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
