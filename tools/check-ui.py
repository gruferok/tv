#!/usr/bin/env python3
"""Харнесс оформления интерфейса (docs/14 P-34/P-35).

Проверяет то, что легко потерять при правках и что не видно в юнит-тестах:

* морда на ПК (web/): нет внешних шрифтов и библиотек (должна работать offline),
  есть состояния фокуса с клавиатуры, контраст текста по WCAG AA, есть варианты
  тостов (ок/ошибка), учтён prefers-reduced-motion, нет голого 100vh под зумом;
* клиент на ТВ (client/css/base.css): 10-футовые нормы — кегль основного текста
  не меньше 24 px, safe-zone (отступ от краёв не меньше 48 px), тёмная тема,
  явные состояния фокуса для всех интерактивных классов;
* разметка (web/index.html): нет инлайновых стилей вне белого списка, все id,
  которые использует JS, существуют, каждый контрол подключён к коду.

Палитра и правила оформления — docs/14 P-34 и web/style.css (единственный
источник правды по токенам).

Прогон: python3 tools/check-ui.py
Селф-тест: python3 tools/check-ui.py --selftest (псевдоним --expect-fail)
"""
import io
import os
import re
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))

WEB_CSS = os.path.join(ROOT, 'web', 'style.css')
WEB_HTML = os.path.join(ROOT, 'web', 'index.html')
TV_CSS = os.path.join(ROOT, 'client', 'css', 'base.css')

# Практики 10-футового UI: кегль, safe-zone, контраст (источники — docs/14 P-35).
TV_MIN_BODY_PX = 24      # меньше 24 px с трёх метров не читается
TV_SAFE_ZONE_PX = 48     # 5 % от 1080 — overscan
PC_MIN_BODY_PX = 14
MIN_CONTRAST = 4.5       # WCAG AA для основного текста
MIN_CONTRAST_LARGE = 3.0  # крупный текст, акцент и третичные подсказки


def lum(rgb):
    lin = [c / 12.92 if c <= 0.03928 else ((c + 0.055) / 1.055) ** 2.4 for c in rgb]
    return 0.2126 * lin[0] + 0.7152 * lin[1] + 0.0722 * lin[2]


def parse_color(value):
    """#rgb/#rrggbb → (r, g, b) в 0..1; rgb(a)/rgba(…) → то же + альфа."""
    v = value.strip()
    # Шесть цифр ПЕРЕД тремя: иначе у #22c55e матчится #22c и цвет считается
    # неверно (контраст тогда — fiction, а не измерение).
    m = re.search(r'#([0-9a-fA-F]{6}|[0-9a-fA-F]{3})(?![0-9a-zA-Z])', v)
    if m:
        h = m.group(1)
        if len(h) == 3:
            h = ''.join(c * 2 for c in h)
        try:
            return (int(h[0:2], 16) / 255.0, int(h[2:4], 16) / 255.0,
                    int(h[4:6], 16) / 255.0, 1.0)
        except ValueError:
            return None
    m = re.search(r'rgba?\(\s*([\d.]+)\s*,\s*([\d.]+)\s*,\s*([\d.]+)\s*(?:,\s*([\d.]+)\s*)?\)', v)
    if m:
        return (int(m.group(1)) / 255.0, int(m.group(2)) / 255.0,
                int(m.group(3)) / 255.0,
                float(m.group(4)) if m.group(4) is not None else 1.0)
    return None


def composite(fg, bg):
    """Наложить полупрозрачный fg на непрозрачный bg — иначе контраст пилюли
    посчитать нечем."""
    a = fg[3]
    return tuple(fg[i] * a + bg[i] * (1 - a) for i in range(3))


def contrast(fg, bg):
    a, b = lum(fg), lum(bg)
    hi, lo = max(a, b), min(a, b)
    return (hi + 0.05) / (lo + 0.05)


def css_vars(text):
    """Переменные :root { --name: value; } → словарь."""
    out = {}
    for m in re.finditer(r'--([\w-]+)\s*:\s*([^;]+);', text):
        out[m.group(1)] = m.group(2).strip()
    return out


def resolve(value, vars_):
    """var(--x) → значение, иначе сама строка."""
    for _ in range(3):
        m = re.fullmatch(r'var\((--[\w-]+)\)', value.strip())
        if not m:
            return value.strip()
        value = vars_.get(m.group(1), '')
    return value.strip()


def token(name, vars_):
    """Цвет токена как rgba-кортеж (с альфой).

    Ключи в css_vars сохраняются без ведущих «--», поэтому обращение идёт по
    lstrip('-') — иначе любой токен «не разбирается» и гейт врёт."""
    v = resolve(vars_.get(name.lstrip('-'), ''), vars_)
    return parse_color(v)


def px(value, vars_):
    v = resolve(value, vars_)
    m = re.fullmatch(r'(\d+(?:\.\d+)?)px', v)
    return float(m.group(1)) if m else None


def check_panel_css(problems, text, vars_):
    # 0. бесшовная лента: сдвиг -50% обязан считать поправку на gap
    check_marquee(problems, text)

    # 1. offline: никаких внешних шрифтов и библиотек
    for m in re.finditer(r'@import|url\(\s*["\']?https?://', text):
        problems.append('web/style.css: внешний ресурс (%s) — морда должна '
                        'работать offline' % m.group(0))
        break

    # 1a. шрифты, если объявлены, — только свои
    for m in re.finditer(r"@font-face\s*\{[^}]*src\s*:\s*url\('?([^)']+)'?\)", text):
        src = m.group(1)
        if src.startswith(('http://', 'https://', '//')):
            problems.append('web/style.css: @font-face тянет шрифт извне (%s) — '
                            'морда обязана работать offline' % src)

    # 2. доступность с клавиатуры
    if ':focus-visible' not in text:
        problems.append('web/style.css: нет правил :focus-visible — управление '
                        'с клавиатуры не видно')

    # 3. кегль и шрифт тела документа
    body = re.search(r'body\s*\{[^}]*font-size\s*:\s*(\d+)px', text)
    if not body:
        problems.append('web/style.css: не найден font-size тела документа')
    elif int(body.group(1)) < PC_MIN_BODY_PX:
        problems.append('web/style.css: кегль тела %s px < %d px'
                        % (body.group(1), PC_MIN_BODY_PX))
    if not re.search(r"body\s*\{[^}]*font-family:\s*var\(--font-mono\)", text):
        problems.append('web/style.css: тело документа должно быть набрано '
                        'моноширинным UI-шрифтом (var(--font-mono))')

    # 3a. дисплейный шрифт используется хотя бы для одного заголовка
    if 'var(--font-display)' not in text:
        problems.append('web/style.css: дисплейный шрифт (var(--font-display)) '
                        'не используется нигде')

    # 3b. кикер — подпись раздела языка «//»
    if not re.search(r'\.kicker\s*\{', text) or "content: '//'" not in text:
        problems.append('web/style.css: нет стиля кикера .kicker с префиксом //')

    # 4. варианты тостов — иначе ошибка выглядит как успех
    if '.toast.ok' not in text or '.toast.err' not in text:
        problems.append('web/style.css: у тоста нет вариантов ok/err — ошибка '
                        'неотличима от успеха')

    # 5. уважение к настройке «меньше движения»
    if 'prefers-reduced-motion' not in text:
        problems.append('web/style.css: не учтён prefers-reduced-motion')

    # 6. пустое состояние и спиннер занятости
    if '.empty' not in text:
        problems.append('web/style.css: нет стиля пустого состояния')
    if 'aria-busy' not in text:
        problems.append('web/style.css: нет состояния занятости кнопки')

    # 7. зум: браузер не пересчитывает vh под zoom — голый 100vh вылезет за экран
    for m in re.finditer(r'(?<!calc\()(?:min-|max-)?height\s*:\s*100vh', text):
        problems.append('web/style.css: голый 100vh под зумом вылезет за экран — '
                        'пишите calc(100vh / var(--vgz, 1))')
        break


def check_marquee(problems, text):
    """Бесшовная лента: дублированный набор едет сдвигом на -50%, но при
    `gap` между элементами ширина ленты — два набора ПЛЮС зазор между ними,
    и на стыке каждые 42 с виден прыжок. Сдвиг обязан считать поправку.

    Ищем финальный кадр любой анимации: `to { … }` — всегда стоп ключевого
    кадра, вложенных скобок внутри нет, поэтому `[^}]*` здесь безопасен."""
    for m in re.finditer(r'\bto\s*\{([^}]*)\}', text):
        decl = m.group(1)
        if 'translateX(-50%)' in decl and 'calc' not in decl:
            problems.append('web/style.css: финальный кадр анимации едет на '
                            'голый -50%% — при gap на стыке прыжок в половину '
                            'зазора; нужен translateX(calc(-50% - 17px))')


def check_contrast(problems, vars_):
    """Контраст основных пар. Полупрозрачные фоны (пилюли) накладываем на --void."""
    bg_solid = token('--void', vars_)
    if bg_solid is None:
        problems.append('web/style.css: не разобрал токен --void')
        return
    surface = token('--surface', vars_) or bg_solid

    def solid(name, default=None):
        c = token(name, vars_)
        return c if c else default

    pairs = [
        ('--white', bg_solid, MIN_CONTRAST, 'основной текст на фоне'),
        ('--white', surface, MIN_CONTRAST, 'основной текст на карточке'),
        ('--gray', surface, MIN_CONTRAST, 'вторичный текст на карточке'),
        ('--gray2', surface, MIN_CONTRAST_LARGE, 'третичный текст (подсказки)'),
        ('--pink', bg_solid, MIN_CONTRAST_LARGE, 'акцент на фоне'),
        ('--pink', surface, MIN_CONTRAST_LARGE, 'акцент на карточке'),
    ]
    # Статусные пилюли: цвет текста на полупрозрачном фоне поверх --void.
    for text_tok, bg_tok, what in (('--green-live', '--ok-bg', 'статус ok'),
                                   ('--yellow', '--warn-bg', 'статус warn'),
                                   ('--red', '--bad-bg', 'статус bad')):
        fg = solid(text_tok)
        bg_raw = token(bg_tok, vars_)
        if fg is None or bg_raw is None:
            problems.append('web/style.css: не разобрал цвет %s/%s' % (text_tok, bg_tok))
            continue
        pairs.append((None, composite(bg_raw, bg_solid), MIN_CONTRAST_LARGE,
                      what, fg))

    for item in pairs:
        if len(item) == 5:
            _, bg, need, what, fg = item
        else:
            fg_tok, bg, need, what = item
            fg = solid(fg_tok)
            if fg is None:
                problems.append('web/style.css: не разобрал цвет %s' % fg_tok)
                continue
        bg_rgb = bg if isinstance(bg, tuple) and len(bg) == 3 else bg[:3]
        ratio = contrast(fg[:3], bg_rgb)
        if ratio < need:
            problems.append('web/style.css: контраст %s = %.2f:1 < %.1f:1'
                            % (what, ratio, need))


def check_tv_css(problems):
    if not os.path.exists(TV_CSS):
        problems.append('client/css/base.css отсутствует')
        return
    text = io.open(TV_CSS, encoding='utf-8').read()
    vars_ = css_vars(text)

    body = re.search(r'font-size\s*:\s*(\d+(?:\.\d+)?)px', text)
    if not body:
        problems.append('client/css/base.css: не найден font-size')
    elif float(body.group(1)) < TV_MIN_BODY_PX:
        problems.append('client/css/base.css: основной кегль %s px < %d px — '
                        'с трёх метров не читается'
                        % (body.group(1), TV_MIN_BODY_PX))

    screen = re.search(r'\.screen\s*\{[^}]*padding\s*:\s*([^;]+);', text)
    if not screen:
        problems.append('client/css/base.css: не найден padding .screen — '
                        'нет защищённой зоны от overscan')
    else:
        nums = [int(n) for n in re.findall(r'(\d+)px', screen.group(1))]
        if nums and min(nums) < TV_SAFE_ZONE_PX:
            problems.append('client/css/base.css: safe-zone %s px < %d px — '
                            'края могут обрезаться' % (min(nums), TV_SAFE_ZONE_PX))

    for cls in ('focusable', 'list-item', 'pbtn', 'vkbd-key'):
        if not re.search(r'\.%s\.focused' % cls, text):
            problems.append('client/css/base.css: нет состояния фокуса .%s.focused'
                            % cls)

    bg = hexof(vars_.get('bg', vars_.get('background', '')), vars_)
    fg = hexof(vars_.get('text', vars_.get('fg', '')), vars_)
    if bg and fg and lum(parse_color(bg)[:3]) > lum(parse_color(fg)[:3]):
        problems.append('client/css/base.css: светлый фон при тёмном тексте — '
                        'на ТВ читается хуже')

    if re.search(r'border\s*:\s*1px\s+solid\s+var\(--accent', text):
        problems.append('client/css/base.css: рамка фокуса 1 px — на ТВ '
                        'исчезает, нужно не больше 2 px')


def hexof(value, vars_):
    v = resolve(value, vars_)
    m = re.search(r'#[0-9a-fA-F]{3,6}', v)
    return m.group(0) if m else None


# «kind» — имя переменной в шаблоне `'<span class="pill ' + kind + '">'`,
# вариант пилюли приходит подстановкой (ok/warn/bad), а не литералом.
IGNORED = {'kind'}


def classes_used(code):
    """Классы, которые встречаются в разметке/коде как строковые литералы."""
    found = set(re.findall(r'class="([^"$]+)"', code))
    out = set()
    for chunk in found:
        for c in chunk.split():
            if re.fullmatch(r'[\w-]+', c) and c not in IGNORED:
                out.add(c)
    return out


def check_classes(problems):
    """Каждый использованный класс должен быть описан в CSS: незакрашенная
    кнопка или «молчащий» статус — это ровно такой дефект."""
    css = io.open(WEB_CSS, encoding='utf-8').read()
    defined = set(re.findall(r'\.([a-z][\w-]*)', css))
    used = set()
    for name in ('web/index.html', 'web/app.js', 'web/tv.js'):
        path = os.path.join(ROOT, name)
        if os.path.exists(path):
            used |= classes_used(io.open(path, encoding='utf-8').read())
    for missing in sorted(used - defined):
        problems.append('web/style.css: класс .%s используется в коде, но не '
                        'описан в CSS' % missing)

    tcss = io.open(TV_CSS, encoding='utf-8').read()
    tdefined = set(re.findall(r'\.([a-z][\w-]*)', tcss))
    tused = set()
    for root, _, files in os.walk(os.path.join(ROOT, 'client', 'js')):
        for fn in sorted(files):
            if fn.endswith('.js'):
                tused |= classes_used(io.open(os.path.join(root, fn),
                                             encoding='utf-8').read())
    for missing in sorted(tused - tdefined):
        problems.append('client/css/base.css: класс .%s используется в коде, '
                        'но не описан в CSS' % missing)


def check_controls(problems):
    """Каждый интерактивный контрол разметки должен быть подключён в JS.

    Обратная сторона проверки «JS использует несуществующий id»: кнопка, которая
    есть в разметке, но не упоминается в коде, — это мёртвая кнопка. Пользователь
    нажимает, ничего не происходит, и никакой харнесс этого не заметит."""
    if not os.path.exists(WEB_HTML):
        return
    html = io.open(WEB_HTML, encoding='utf-8').read()
    code = ''
    for name in ('app.js', 'tv.js'):
        path = os.path.join(ROOT, 'web', name)
        if os.path.exists(path):
            code += io.open(path, encoding='utf-8').read()

    # Контролы — элементы управления. Секции-якоря и обёртки таблиц исключены:
    # на них нет ни onclick, ни значения, они нужны только для навигации и вёрстки.
    containers = {'auth-panel', 'health-panel', 'torrent-panel', 'files-panel',
                  'tv-panel', 'net-panel', 'main', 'tv-mirror-table',
                  'torrents-table', 'health-table'}
    controls = set()
    for m in re.finditer(r'<(button|input|select|textarea)\b[^>]*\bid="([\w-]+)"', html):
        controls.add(m.group(2))
    for cid in sorted(controls - containers):
        if ("'" + cid + "'") not in code and ('"' + cid + '"') not in code:
            problems.append('web/index.html: контрол #%s есть в разметке, но не '
                            'подключён в app.js/tv.js — мёртвая кнопка' % cid)


def check_client_keys(problems):
    """Экранная клавиатура ТВ: каждая объявленная клавиша должна быть в диспетчере.

    Клавиши объявляются видами (`kind:`), а нажатие разбирает applyKey по
    `service ===`. Опечатка в виде даёт клавишу, которая ничего не делает, —
    на ТВ это особенно больно: вводить логин больше нечем."""
    path = os.path.join(ROOT, 'client', 'js', 'vkbd.js')
    if not os.path.exists(path):
        return
    src = io.open(path, encoding='utf-8').read()
    declared = set(re.findall(r"kind:\s*'([a-z]+)'", src))
    handled = set(re.findall(r"service === '([a-z]+)'", src))
    for kind in sorted(declared - handled):
        problems.append('client/js/vkbd.js: клавиша kind=%s объявлена, но не '
                        'обрабатывается в applyKey' % kind)
    if not declared:
        problems.append('client/js/vkbd.js: не нашёл ни одной объявленной клавиши — '
                        'проверь регулярку харнесса')


def check_html(problems):
    if not os.path.exists(WEB_HTML):
        problems.append('web/index.html отсутствует')
        return
    html = io.open(WEB_HTML, encoding='utf-8').read()

    for need, what in (('<html lang="ru">', 'lang документа'),
                       ('<title>', 'заголовок'),
                       ('name="viewport"', 'viewport')):
        if need not in html:
            problems.append('web/index.html: нет %s' % what)

    # инлайновые стили — только из белого списка (остальное уходит в style.css)
    allowed_inline = ('color: var(--ok)', 'margin-top:12px')
    for m in re.finditer(r'style="([^"]+)"', html):
        if m.group(1).strip() not in allowed_inline:
            problems.append('web/index.html: инлайновый style="%s" — вынесите '
                            'в style.css' % m.group(1))

    # все id, которые использует JS морды, должны существовать
    ids = set(re.findall(r'id="([\w-]+)"', html))
    for js in ('app.js', 'tv.js'):
        path = os.path.join(ROOT, 'web', js)
        if not os.path.exists(path):
            continue
        code = io.open(path, encoding='utf-8').read()
        used = set(re.findall(r"\$\('([\w-]+)'\)", code))
        used |= set(re.findall(r"getElementById\('([\w-]+)'\)", code))
        used |= set(re.findall(r"txt\('([\w-]+)'", code))
        for missing in sorted(used - ids):
            problems.append('web/index.html: %s использует #%s, которого нет '
                            'в разметке' % (js, missing))


def selftest():
    """Ломаем копии файлов и убеждаемся, что харнесс это замечает."""
    import shutil
    import tempfile
    global WEB_CSS, WEB_HTML, TV_CSS
    tmp = tempfile.mkdtemp(prefix='uicheck-')
    caught = 0
    try:
        for src, mutate in (
            (WEB_CSS, lambda t: t.replace(':focus-visible', ':focus')),
            (WEB_CSS, lambda t: t.replace('--gray: #8a8a9a;', '--gray: #4a4f5a;')),
            (WEB_CSS, lambda t: t.replace('font-size: 14px;', 'font-size: 12px;')),
            # Голого 100vh в файле нет по построению — поломку вносим вставкой.
            (WEB_CSS, lambda t: t.replace('body {', 'body { height: 100vh;', 1)),
            (TV_CSS, lambda t: t.replace('font-size: 24px;', 'font-size: 16px;')),
            (TV_CSS, lambda t: t.replace('.focusable.focused', '.focusable.zfocused')),
            (WEB_HTML, lambda t: t.replace('id="tv-pad"', 'id="tv-padx"')),
            (WEB_HTML, lambda t: t.replace('<button id="net-status"',
                                           '<button id="net-forgot"')),
            (WEB_CSS, lambda t: t.replace('.tv-ok {', '.tv-okx {')),
            # Шов ленты: поправка на gap убрана — на стыке прыжок.
            (WEB_CSS, lambda t: t.replace('translateX(calc(-50% - 17px))',
                                          'translateX(-50%)')),
        ):
            dst = os.path.join(tmp, os.path.basename(src))
            shutil.copy(src, dst)
            io.open(dst, 'w', encoding='utf-8').write(mutate(
                io.open(src, encoding='utf-8').read()))
            saved = {'style.css': WEB_CSS, 'index.html': WEB_HTML,
                     'base.css': TV_CSS}[os.path.basename(src)]
            if os.path.basename(src) == 'style.css':
                WEB_CSS = dst
            elif os.path.basename(src) == 'index.html':
                WEB_HTML = dst
            else:
                TV_CSS = dst
            problems = []
            text = io.open(dst, encoding='utf-8').read()
            vars_ = css_vars(text)
            if os.path.basename(src) == 'style.css':
                check_panel_css(problems, text, vars_)
                check_contrast(problems, vars_)
                check_classes(problems)
            elif os.path.basename(src) == 'index.html':
                check_controls(problems)
                check_html(problems)
            else:
                check_tv_css(problems)
            if problems:
                caught += 1
            if os.path.basename(src) == 'style.css':
                WEB_CSS = saved
            elif os.path.basename(src) == 'index.html':
                WEB_HTML = saved
            else:
                TV_CSS = saved
        if caught < 10:
            print('СЕЛФ-ТЕСТ ПРОВАЛЕН: поймано %d из 10 поломок' % caught)
            return 1
        print('Селф-тест: харнесс поймал все 10 поломок (чувствительность в порядке)')
        return 0
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


SELFTEST_FLAGS = ('--selftest', '--expect-fail')
KNOWN_FLAGS = SELFTEST_FLAGS + ('--help', '-h')


def main():
    unknown = [a for a in sys.argv[1:] if a not in KNOWN_FLAGS]
    if unknown:
        print('check-ui: неизвестный ключ ' + ' '.join(unknown))
        print('известные ключи: ' + ' '.join(KNOWN_FLAGS))
        return 2
    if '--help' in sys.argv or '-h' in sys.argv:
        print('прогон: python3 tools/check-ui.py')
        print('селф-тест чувствительности: --selftest (псевдоним --expect-fail)')
        return 0
    if any(f in sys.argv for f in SELFTEST_FLAGS):
        return selftest()
    problems = []
    if os.path.exists(WEB_CSS):
        text = io.open(WEB_CSS, encoding='utf-8').read()
        vars_ = css_vars(text)
        check_panel_css(problems, text, vars_)
        check_contrast(problems, vars_)
    else:
        problems.append('web/style.css отсутствует')
    check_tv_css(problems)
    check_classes(problems)
    check_controls(problems)
    check_client_keys(problems)
    check_html(problems)
    for p in problems:
        print('  ПРОБЛЕМА:', p)
    if problems:
        print('оформление не соответствует правилам: %d проблем(ы)' % len(problems))
        return 1
    print('оформление морды и клиента соответствует правилам '
          '(offline, фокус с клавиатуры, контраст, 10-футовые нормы, id и классы на месте)')
    return 0


if __name__ == '__main__':
    sys.exit(main())
