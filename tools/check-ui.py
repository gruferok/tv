#!/usr/bin/env python3
"""Харнесс оформления интерфейса (docs/14 P-34/P-35).

Проверяет то, что легко потерять при правках и что не видно в юнит-тестах:

* морда на ПК (web/): нет внешних шрифтов и библиотек (должна работать offline),
  есть состояния фокуса с клавиатуры, контраст текста по WCAG AA, есть варианты
  тостов (ок/ошибка), учтён prefers-reduced-motion;
* клиент на ТВ (client/css/base.css): 10-футовые нормы — кегль основного текста
  не меньше 24 px, safe-zone (отступ от краёв не меньше 48 px), тёмная тема,
  явные состояния фокуса для всех интерактивных классов;
* разметка (web/index.html): нет инлайновых стилей вне белого списка, все id,
  которые использует JS, существуют, есть lang/title/viewport.

Прогон: python3 tools/check-ui.py
Селф-тест: python3 tools/check-ui.py --selftest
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
MIN_CONTRAST_LARGE = 3.0


def lum(hexcolor):
    h = hexcolor.lstrip('#')
    if len(h) == 3:
        h = ''.join(c * 2 for c in h)
    if len(h) != 6:
        return None
    try:
        rgb = [int(h[i:i + 2], 16) / 255.0 for i in (0, 2, 4)]
    except ValueError:
        return None
    lin = [c / 12.92 if c <= 0.03928 else ((c + 0.055) / 1.055) ** 2.4 for c in rgb]
    return 0.2126 * lin[0] + 0.7152 * lin[1] + 0.0722 * lin[2]


def contrast(fg, bg):
    a, b = lum(fg), lum(bg)
    if a is None or b is None:
        return None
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


def px(value, vars_):
    v = resolve(value, vars_)
    m = re.fullmatch(r'(\d+(?:\.\d+)?)px', v)
    return float(m.group(1)) if m else None


def hexof(value, vars_):
    v = resolve(value, vars_)
    m = re.search(r'#[0-9a-fA-F]{3,6}', v)
    return m.group(0) if m else None


def check_panel_css(problems):
    if not os.path.exists(WEB_CSS):
        problems.append('web/style.css отсутствует')
        return
    text = io.open(WEB_CSS, encoding='utf-8').read()
    vars_ = css_vars(text)

    # 1. offline: никаких внешних шрифтов и библиотек
    for m in re.finditer(r'@import|url\(\s*["\']?https?://', text):
        problems.append('web/style.css: внешний ресурс (%s) — морда должна '
                        'работать offline' % m.group(0))
        break

    # 2. доступность с клавиатуры
    if ':focus-visible' not in text:
        problems.append('web/style.css: нет правил :focus-visible — управление '
                        'с клавиатуры не видно')

    # 3. кегль основного текста
    body = re.search(r'body\s*\{[^}]*font:\s*(\d+)px', text)
    if not body:
        problems.append('web/style.css: не найден font-size тела документа')
    elif int(body.group(1)) < PC_MIN_BODY_PX:
        problems.append('web/style.css: кегль тела %s px < %d px'
                        % (body.group(1), PC_MIN_BODY_PX))

    # 4. контраст основных пар
    pairs = [
        ('--text', '--bg', MIN_CONTRAST, 'основной текст на фоне'),
        ('--text', '--surface', MIN_CONTRAST, 'основной текст на карточке'),
        ('--muted', '--surface', MIN_CONTRAST, 'приглушённый текст на карточке'),
        ('--text-dim', '--surface', MIN_CONTRAST, 'второй уровень текста'),
        ('--accent', '--bg', MIN_CONTRAST_LARGE, 'акцент на фоне'),
        ('--ok', '--ok-bg', MIN_CONTRAST_LARGE, 'статус ok'),
        ('--warn', '--warn-bg', MIN_CONTRAST_LARGE, 'статус warn'),
        ('--bad', '--bad-bg', MIN_CONTRAST_LARGE, 'статус bad'),
    ]
    for fg, bg, need, what in pairs:
        f = hexof(vars_.get(fg.lstrip('-'), ''), vars_)
        b = hexof(vars_.get(bg.lstrip('-'), ''), vars_)
        if not f or not b:
            problems.append('web/style.css: не разобрал цвет %s/%s' % (fg, bg))
            continue
        ratio = contrast(f, b)
        if ratio is not None and ratio < need:
            problems.append('web/style.css: контраст %s = %.2f:1 < %.1f:1 (%s / %s)'
                            % (what, ratio, need, f, b))

    # 5. варианты тостов — иначе ошибка выглядит как успех
    if '.toast.ok' not in text or '.toast.err' not in text:
        problems.append('web/style.css: у тоста нет вариантов ok/err — ошибка '
                        'неотличима от успеха')

    # 6. уважение к настройке «меньше движения»
    if 'prefers-reduced-motion' not in text:
        problems.append('web/style.css: не учтён prefers-reduced-motion')

    # 7. пустое состояние и спиннер занятости
    if '.empty' not in text:
        problems.append('web/style.css: нет стиля пустого состояния')
    if 'aria-busy' not in text:
        problems.append('web/style.css: нет состояния занятости кнопки')


def check_tv_css(problems):
    if not os.path.exists(TV_CSS):
        problems.append('client/css/base.css отсутствует')
        return
    text = io.open(TV_CSS, encoding='utf-8').read()
    vars_ = css_vars(text)

    # 1. кегль основного текста — 10-футовая норма
    body = re.search(r'font-size\s*:\s*(\d+(?:\.\d+)?)px', text)
    if not body:
        problems.append('client/css/base.css: не найден font-size')
    elif float(body.group(1)) < TV_MIN_BODY_PX:
        problems.append('client/css/base.css: основной кегль %s px < %d px — '
                        'с трёх метров не читается'
                        % (body.group(1), TV_MIN_BODY_PX))

    # 2. safe-zone: отступ контейнера экрана от краёв
    screen = re.search(r'\.screen\s*\{[^}]*padding\s*:\s*([^;]+);', text)
    if not screen:
        problems.append('client/css/base.css: не найден padding .screen — '
                        'нет защищённой зоны от overscan')
    else:
        nums = [int(n) for n in re.findall(r'(\d+)px', screen.group(1))]
        if nums and min(nums) < TV_SAFE_ZONE_PX:
            problems.append('client/css/base.css: safe-zone %s px < %d px — '
                            'края могут обрезаться' % (min(nums), TV_SAFE_ZONE_PX))

    # 3. состояния фокуса для всех интерактивных классов
    for cls in ('focusable', 'list-item', 'pbtn', 'vkbd-key'):
        if not re.search(r'\.%s\.focused' % cls, text):
            problems.append('client/css/base.css: нет состояния фокуса .%s.focused'
                            % cls)

    # 4. тёмная тема (светлый текст на тёмном фоне)
    bg = hexof(vars_.get('bg', vars_.get('background', '')), vars_)
    fg = hexof(vars_.get('text', vars_.get('fg', '')), vars_)
    # ключи variables в css_vars сохраняются без ведущих «--»
    if bg and fg and lum(bg) > lum(fg):
        problems.append('client/css/base.css: светлый фон при тёмном тексте — '
                        'на ТВ читается хуже')

    # 5. тонкие линии: бордер фокуса не тоньше 2 px
    if re.search(r'border\s*:\s*1px\s+solid\s+var\(--accent', text):
        problems.append('client/css/base.css: рамка фокуса 1 px — на ТВ '
                        'исчезает, нужно не меньше 2 px')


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
    for name in ('client/index.html',):
        path = os.path.join(ROOT, name)
        if os.path.exists(path):
            tused |= classes_used(io.open(path, encoding='utf-8').read())
    for root, _, files in os.walk(os.path.join(ROOT, 'client', 'js')):
        for fn in sorted(files):
            if fn.endswith('.js'):
                tused |= classes_used(io.open(os.path.join(root, fn),
                                             encoding='utf-8').read())
    for missing in sorted(tused - tdefined):
        problems.append('client/css/base.css: класс .%s используется в коде, '
                        'но не описан в CSS' % missing)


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
            (WEB_CSS, lambda t: t.replace('--muted: #9aa3b2;', '--muted: #4a4f5a;')),
            (WEB_CSS, lambda t: t.replace('font: 15px/1.55', 'font: 12px/1.55')),
            (TV_CSS, lambda t: t.replace('font-size: 24px;', 'font-size: 16px;')),
            (TV_CSS, lambda t: t.replace('.focusable.focused', '.focusable.zfocused')),
            (WEB_HTML, lambda t: t.replace('id="tv-pad"', 'id="tv-padx"')),
            (WEB_CSS, lambda t: t.replace('.tv-ok {', '.tv-okx {')),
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
            if os.path.basename(src) == 'style.css':
                check_panel_css(problems)
                check_classes(problems)
            elif os.path.basename(src) == 'index.html':
                check_html(problems)
            else:
                check_tv_css(problems)
            if problems:
                caught += 1
            # возвращаем
            if os.path.basename(src) == 'style.css':
                WEB_CSS = saved
            elif os.path.basename(src) == 'index.html':
                WEB_HTML = saved
            else:
                TV_CSS = saved
        if caught < 7:
            print('СЕЛФ-ТЕСТ ПРОВАЛЕН: поймано %d из 7 поломок' % caught)
            return 1
        print('Селф-тест: харнесс поймал все 7 поломок (чувствительность в порядке)')
        return 0
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


def main():
    if '--selftest' in sys.argv:
        return selftest()
    problems = []
    check_panel_css(problems)
    check_tv_css(problems)
    check_classes(problems)
    check_html(problems)
    for p in problems:
        print('  ПРОБЛЕМА:', p)
    if problems:
        print('оформление не соответствует правилам: %d проблем(ы)' % len(problems))
        return 1
    print('оформление морды и клиента соответствует правилам '
          '(offline, фокус с клавиатуры, контраст, 10-футовые нормы, id на месте)')
    return 0


if __name__ == '__main__':
    sys.exit(main())
