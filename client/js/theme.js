/* js/theme.js — единственное место, где в CSS попадают значения из JS.
   Tizen 3.0 / Chromium M47 не умеет CSS-переменные, поэтому «тема» собирается
   как текст и вставляется в <style id="theme-style"> один раз при старте
   (docs/07 §2). Здесь же — масштаб интерфейса для 4K-панели и размер субтитров. */
(function () {
  var ORC = (window.ORC = window.ORC || {});

  var DEFAULTS = {
    scale: 1,
    subsFontPx: 40,
    subsBg: true,
    accent: '#4dabf7',
    baseBg: '#0b0d10',
    panelBg: '#12161c',
    muted: '#9aa4b2'
  };

  function clamp(v, lo, hi) {
    if (v < lo) { return lo; }
    if (v > hi) { return hi; }
    return v;
  }

  function detectScale() {
    /* Веб-вьюха Tizen обычно отдаёт 1920x1080 логических пикселей, но на 4K-панелях
       встречается 3840x2160 — тогда интерфейс строится в тех же px и масштабируется. */
    var w = window.innerWidth || 1920;
    var h = window.innerHeight || 1080;
    var byW = w / 1920;
    var byH = h / 1080;
    var s = Math.min(byW, byH);
    if (s >= 2) { return 2; }
    if (s >= 1.5) { return 1.5; }
    return 1;
  }

  function cssText(vals) {
    var tail = [
      '#subs-layer { bottom: ' + (120 * vals.scale) + 'px; }',
      '.subs-line { font-size: ' + vals.subsFontPx + 'px; }',
      '.focusable.focused { border-color: ' + vals.accent + '; }',
      '.list-item.focused { border-color: ' + vals.accent + '; }',
      '.poster-badge { border-color: ' + vals.accent + '; }'
    ];
    return tail.join('\n');
  }

  function applyToLayers(scale) {
    var ids = ['#video', '#layer-overlay', '#layer-view', '#layer-modal'];
    var transform = scale === 1 ? '' : 'scale(' + scale + ')';
    var i;
    for (i = 0; i < ids.length; i += 1) {
      var node = document.querySelector(ids[i]);
      if (!node) { continue; }
      node.style.webkitTransformOrigin = '0 0';
      node.style.transformOrigin = '0 0';
      node.style.webkitTransform = transform;
      node.style.transform = transform;
    }
    var menu = document.querySelector('#layer-menu');
    if (menu) {
      menu.style.webkitTransform = transform;
      menu.style.transform = transform;
      menu.style.webkitTransformOrigin = '0 0';
      menu.style.transformOrigin = '0 0';
    }
  }

  var current = null;

  ORC.theme = {
    DEFAULTS: DEFAULTS,

    /* apply(opts) — пересобрать тему. opts: {subsFontPx, subsBg, scale}. */
    apply: function (opts) {
      var vals = {
        scale: (opts && opts.scale) || detectScale(),
        subsFontPx: (opts && opts.subsFontPx) || DEFAULTS.subsFontPx,
        subsBg: opts && typeof opts.subsBg === 'boolean' ? opts.subsBg : DEFAULTS.subsBg,
        accent: (opts && opts.accent) || DEFAULTS.accent,
        baseBg: DEFAULTS.baseBg,
        panelBg: DEFAULTS.panelBg,
        muted: DEFAULTS.muted
      };
      vals.subsFontPx = clamp(vals.subsFontPx, 24, 72);
      current = vals;

      var styleNode = document.getElementById('theme-style');
      if (styleNode) {
        styleNode.innerHTML = cssText(vals);
      }
      applyToLayers(vals.scale);

      var subs = document.getElementById('subs-layer');
      if (subs) {
        subs.className = vals.subsBg ? '' : 'subs-bg-off';
      }
      return vals;
    },

    /* applyFromSettings(settings) — тема из настроек пользователя (размер/фон субтитров). */
    applyFromSettings: function (settings) {
      var s = settings || {};
      /* scale из настроек раньше не доезжал до apply() (мёртвое поле).
         Передаём только осмысленное значение: DEFAULT_SETTINGS.scale = 1 не должен
         отменять автоопределение масштаба на 4K-панели. */
      var opts = {
        subsFontPx: s.subsFontPx || DEFAULTS.subsFontPx,
        subsBg: typeof s.subsBg === 'boolean' ? s.subsBg : DEFAULTS.subsBg
      };
      if (typeof s.scale === 'number' && isFinite(s.scale) && s.scale > 0 && s.scale !== 1) {
        opts.scale = s.scale;
      }
      return ORC.theme.apply(opts);
    },

    values: function () { return current; }
  };
}());
