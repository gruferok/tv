# tv

Домашняя связка **ПК ↔ Smart TV (Samsung Tizen)**: тонкий клиент на ТВ, тяжёлая серверная часть на ПК.

## Документация

- **[docs/02-thin-client-app.md](docs/02-thin-client-app.md)** — основная постановка (v2): тонкий клиент на ТВ + сервер на ПК.
  Торрент-стриминг без докачки (TorrServer), 4K/AVPlay, локальные файлы с ПК, маршрутизация и фильтрация трафика ТВ (Throne/sing-box), 4 варианта архитектуры целиком, план этапов и чеклист подводных камней.
- [docs/01-mirroring-and-control.md](docs/01-mirroring-and-control.md) — исследование предыдущей постановки: трансляция экрана ПК на ТВ, управление ПК с пульта ТВ (HDMI-CEC, Android TV Remote v2), ICS/шлюз и общие подводные камни. Используется как справочник по сети и CEC.

## Кратко о целевом варианте

```
ТВ (Samsung Tizen, .wgt-приложение: UI + AVPlay)
      │  HTTP/HLS/JSON API, 1 Гбит LAN
ПК (Windows): оркестратор (каталог TMDB, библиотека, субтитры)
              ├─ TorrServer — P2P + HTTP/HLS, ремукс/транскод на лету
              ├─ ffmpeg/GStreamer — DTS→AAC, HDR→SDR, AV1→H.264 (NVENC/QSV)
              └─ Throne/sing-box — правила «сервис → VPN/напрямую» + DNS-фильтрация
```
