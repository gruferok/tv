#!/usr/bin/env python3
"""C13 — AVPlay-цикл: stop/open при смене режима, seek, жизненный цикл сессии."""

import os
import re
import sys

sys.path.insert(0, os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")))
from lib import finding, js_files, main, read  # noqa: E402


def run(root):
    out = []
    player_rel = "client/js/player.js"
    if player_rel not in js_files(root):
        out.append(finding("info", player_rel, 0, "Клиентский player.js ещё не написан",
                           "Проверка AVPlay-цикла включится вместе с клиентом (docs/07 §7).",
                           "Реализовать обёртку над webapis.avplay: open/prepareAsync/setCurrentTime/stop."))
        return out
    text = read(root, player_rel)
    checks = [
        ("stop()", r"avplay\.stop\s*\(", "нет вызова stop() — сессия AVPlay останется висеть"),
        ("open(", r"avplay\.open\s*\(", "нет open() — плеер не запустится"),
        ("prepareAsync", r"prepareAsync\s*\(", "нет prepareAsync()"),
        ("setListener", r"setListener\s*\(", "нет setListener() — события плеера не обрабатываются"),
        ("onstreamcompleted", r"onstreamcompleted", "нет обработки окончания потока"),
        ("onerror", r"onerror", "нет обработки ошибок AVPlay"),
    ]
    for name, rx, msg in checks:
        if not re.search(rx, text):
            out.append(finding("major", player_rel, 0, f"AVPlay: {msg}", f"Не найдено «{name}».",
                               "См. жизненный цикл в docs/07 §7."))
    # Смена режима обязана пересоздавать сессию: stop() → POST /play → open().
    if re.search(r"switch_mode", text):
        # Остановка и открытие могут быть и в хелперах (stopAvplay()/openStream()),
        # важно, что в ветке смены режима есть и закрытие, и открытие потока.
        if not re.search(r"\w*stop\w*\s*\([\s\S]{0,900}?\w*open\w*\s*\(", text):
            out.append(finding("major", player_rel, 0, "Смена режима без пересоздания сессии",
                               "AVPlay не умеет менять кодек/поток на лету: нужен stop() → новый /play → open().",
                               "Реализовать последовательность из docs/07 §7 п.7."))
    # Запрещено играть видео через <video>
    if re.search(r"document\.createElement\(\s*['\"]video", text.replace("'", '"')) or "<video" in text:
        out.append(finding("major", player_rel, 0, "Видео через <video>", "Tizen 3.0 не умеет HLS/4K/HDR в <video>.",
                           "Только AVPlay (docs/07 §2)."))
    # seek должен ждать oncurrentplaytime, а не «стрелять и забывать».
    if re.search(r"setCurrentTime", text) and "oncurrentplaytime" not in text:
        out.append(finding("minor", player_rel, 0, "seek без ожидания oncurrentplaytime",
                           "Без подтверждения позиции seek на Tizen 3.0 может «промахнуться» (только keyframe).",
                           "Ждать oncurrentplaytime с повторами (docs/07 §7 п.6)."))
    return out


if __name__ == "__main__":
    main("C13-avplay", run)
