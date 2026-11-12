/* js/subs.js — собственный субтитровый оверлей (docs/07 §8).
   setExternalSubtitlePath на Tizen 3.0 стабильно не работает, поэтому: загружаем
   VTT (окно ±10 минут от текущей позиции), парсим регулярными выражениями без
   DOMParser и рисуем в #subs-layer со синхронизацией раз в 250 мс. */
(function () {
  var ORC = (window.ORC = window.ORC || {});

  var TICK_MS = 250;
  var WINDOW_SEC = 600;      /* окно выборки сегмента субтитров (±10 мин) */
  var MAX_WINDOW_SEC = 43200;/* защитный потолок автодогрузки (12 ч), если длительность неизвестна */

  var cues = [];
  var trackUrl = '';
  var timer = null;
  var getTime = null;
  var delaySec = 0;
  var loadedFrom = 0;
  var loadedTo = 0;
  var lastKey = '';
  var selected = null;      /* включённая дорожка — её показывает панель в зеркале ТВ */
  /* loading — запрос догрузки уже в полёте. Без флага тик 250 мс запускал
     новый load() на каждом обороте, пока не придёт ответ: те же реплики
     добавлялись по 2-4 раза (ревью 10 от 25.10.2026, п.1.1). */
  var loading = false;
  var failedTarget = '';

  function subsLayer() { return document.getElementById('subs-layer'); }

  /* TIMING — строка времени VTT. Часы необязательны: в спецификации это
     «[HH:]MM:SS.mmm», и многие конвертеры (в том числе наш из SRT) пишут
     «01:23.456». Старое выражение требовало часы и ждало ровно три цифры
     дробной части, поэтому такие субтитры не парсились вовсе. */
  var TIMING = /(?:(\d{1,3}):)?(\d{1,2}):(\d{2})[.,](\d{1,3})\s*-->\s*(?:(\d{1,3}):)?(\d{1,2}):(\d{2})[.,](\d{1,3})/;

  /* fracToSec(digits) — «5» → 0.5 с, «50» → 0.5 с, «500» → 0.5 с.
     Раньше дробная часть делилась на 1000 всегда: «.5» давало 5 мс вместо
     500 мс, и реплика пропадала почти сразу после появления. */
  function fracToSec(digits) {
    var d = String(digits || '0');
    while (d.length < 3) { d = d + '0'; }
    return Number(d) / 1000;
  }

  /* parseVTT(text) → [{start, end, text}] */
  function parseVTT(text) {
    var out = [];
    if (!text) { return out; }
    var blocks = String(text).replace(/\r\n/g, '\n').replace(/\r/g, '\n').split('\n\n');
    var i;
    for (i = 0; i < blocks.length; i += 1) {
      var lines = blocks[i].split('\n');
      var j;
      for (j = 0; j < lines.length; j += 1) {
        var m = TIMING.exec(lines[j]);
        if (!m) { continue; }
        var start = (m[1] ? Number(m[1]) * 3600 : 0) + Number(m[2]) * 60 + Number(m[3]) + fracToSec(m[4]);
        var end = (m[5] ? Number(m[5]) * 3600 : 0) + Number(m[6]) * 60 + Number(m[7]) + fracToSec(m[8]);
        var parts = lines.slice(j + 1);
        var textPart = '';
        var k;
        for (k = 0; k < parts.length; k += 1) {
          if (!parts[k].length) { break; }
          textPart = textPart ? textPart + ' ' + parts[k] : parts[k];
        }
        /* Убираем разметку: ASS-оформление сервер теряет сам, а теги <i>/<b> и
           фигурные вставки стилей оверлею не нужны. */
        textPart = textPart.replace(/<[^>]+>/g, '').replace(/\{[^}]*\}/g, '').replace(/\s+/g, ' ');
        textPart = textPart.replace(/^\s+|\s+$/g, '');
        if (textPart) { out.push({ start: start, end: end, text: textPart }); }
        break;
      }
    }
    return out;
  }

  function activeAt(sec) {
    var out = [];
    var i;
    for (i = 0; i < cues.length; i += 1) {
      if (sec >= cues[i].start + delaySec && sec <= cues[i].end + delaySec) { out.push(cues[i].text); }
    }
    return out;
  }

  function render(linesList) {
    var key = linesList.join('\u0001');
    if (key === lastKey) { return; }
    lastKey = key;
    var layer = subsLayer();
    if (!layer) { return; }
    ORC.ui.clear(layer);
    var i;
    for (i = 0; i < linesList.length; i += 1) {
      var line = ORC.ui.el('div', 'subs-line', linesList[i]);
      var settings = ORC.store.settings();
      if (settings.subsBg === false) { line.className = 'subs-line subs-bg-off'; }
      layer.appendChild(line);
    }
  }

  function maxWindowCeiling() {
    if (ORC.player && typeof ORC.player.duration === 'function') {
      var dur = Number(ORC.player.duration()) || 0;
      if (dur > 0) { return dur + WINDOW_SEC; }
    }
    return MAX_WINDOW_SEC;
  }

  function tick() {
    if (!getTime) { return; }
    var pos = Number(getTime()) || 0;
    if (pos < 0) { pos = 0; }
    /* Проверка границ окна идёт ДО проверки cues.length: при немом вступлении
       (cues пустой в 0..600) или после перемотки за пределы [loadedFrom, loadedTo]
       клиент обязан подтянуть нужное окно (P-26). */
    if (trackUrl && !loading && loadedTo > 0) {
      if (pos < loadedFrom || pos > loadedTo) {
        var seekFrom = Math.floor(pos / WINDOW_SEC) * WINDOW_SEC;
        var seekTarget = withWindow(trackUrl, seekFrom, seekFrom + WINDOW_SEC);
        if (seekTarget !== failedTarget) {
          load(trackUrl, seekFrom, seekFrom + WINDOW_SEC, false);
        }
      } else if (pos > loadedTo - 60 && loadedTo < maxWindowCeiling()) {
        var nextFrom = Math.floor(loadedTo);
        var nextTo = nextFrom + WINDOW_SEC;
        var nextTarget = withWindow(trackUrl, nextFrom, nextTo);
        if (nextTarget !== failedTarget) {
          load(trackUrl, nextFrom, nextTo, true);
        }
      }
    }
    if (!cues.length && !lastKey) { return; }
    render(activeAt(pos));
  }

  function startTimer() {
    if (timer) { return; }
    timer = window.setInterval(tick, TICK_MS);
  }

  function stopTimer() {
    if (timer) { window.clearInterval(timer); timer = null; }
  }

  function withWindow(url, fromSec, toSec) {
    if (fromSec === undefined || fromSec === null) { return url; }
    var sep = url.indexOf('?') >= 0 ? '&' : '?';
    return url + sep + 'from=' + fromSec + '&to=' + toSec;
  }

  /* load(url, fromSec, toSec, append) — загрузить и распарсить VTT. */
  /* cueKey — подпись реплики: по ней отсеиваем повторы при догрузке окна. */
  function cueKey(c) { return c.start + '|' + c.end + '|' + c.text; }

  function mergeCues(base, extra) {
    var seen = {};
    var out = [];
    var i;
    for (i = 0; i < base.length; i += 1) {
      var kb = cueKey(base[i]);
      if (!seen[kb]) { seen[kb] = true; out.push(base[i]); }
    }
    for (i = 0; i < extra.length; i += 1) {
      var ke = cueKey(extra[i]);
      if (!seen[ke]) { seen[ke] = true; out.push(extra[i]); }
    }
    out.sort(function (a, b) { return a.start - b.start; });
    return out;
  }

  function load(url, fromSec, toSec, append) {
    if (!url) { return Promise.resolve(0); }
    if (!append) {
      trackUrl = url;
      loadedFrom = typeof fromSec === 'number' ? fromSec : 0;
      loadedTo = typeof toSec === 'number' ? toSec : 0;
    }
    var target = withWindow(append ? trackUrl : url, fromSec, toSec);
    loading = true;
    var request;
    try {
      request = ORC.api.text(target);
    } catch (e) {
      loading = false;
      failedTarget = target;
      ORC.ui.toast('Не удалось загрузить субтитры: ' + ORC.err(e), 'warn');
      return Promise.resolve(0);
    }
    return request.then(function (text) {
      failedTarget = '';
      var parsed = parseVTT(text);
      if (append) {
        cues = mergeCues(cues, parsed);
        if (typeof toSec === 'number' && toSec > loadedTo) { loadedTo = toSec; }
      } else {
        cues = parsed;
        if (typeof fromSec === 'number') { loadedFrom = fromSec; }
        if (typeof toSec === 'number') { loadedTo = toSec; }
      }
      if (!append || parsed.length > 0) {
        ORC.ui.toast('Субтитры: ' + parsed.length + ' ' + ORC.ui.plural(parsed.length, 'строка', 'строки', 'строк'), 'info', 2500);
      }
      return parsed.length;
    }).catch(function (err) {
      failedTarget = target;
      ORC.ui.toast('Не удалось загрузить субтитры: ' + ORC.err(err), 'warn');
      return 0;
    }).then(function (n) {
      loading = false;
      return n;
    });
  }

  ORC.subs = {
    parseVTT: parseVTT,
    activeAt: activeAt,

    /* attach(session, subsList) — запомнить дорожки из ответа /play. */
    attach: function (session, subsList) {
      ORC.subs.tracks = subsList || [];
      ORC.subs.session = session || '';
      var settings = ORC.store.settings();
      var want = settings.subsLang || '';
      if (!want || want === 'off') { ORC.subs.clear(); return; }
      var i;
      for (i = 0; i < ORC.subs.tracks.length; i += 1) {
        if (ORC.subs.tracks[i].lang === want) {
          ORC.subs.select(ORC.subs.tracks[i]);
          return;
        }
      }
      for (i = 0; i < ORC.subs.tracks.length; i += 1) {
        if (ORC.subs.tracks[i].default) {
          ORC.subs.select(ORC.subs.tracks[i]);
          return;
        }
      }
    },

    tracks: [],
    session: '',

    /* selected() — включённая дорожка (null — субтитры выключены). */
    selected: function () { return selected; },

    /* select(track) — включить дорожку {lang, url}. */
    select: function (track) {
      if (!track || !track.url) { ORC.subs.clear(); return; }
      var curPos = 0;
      if (typeof getTime === 'function') {
        curPos = Number(getTime()) || 0;
        if (curPos < 0) { curPos = 0; }
      }
      var startFrom = Math.floor(curPos / WINDOW_SEC) * WINDOW_SEC;
      selected = track;
      cues = [];
      lastKey = '';
      failedTarget = '';
      load(track.url, startFrom, startFrom + WINDOW_SEC, false).then(function () { startTimer(); });
      startTimer();
    },

    /* start(getTimeFn) — начать синхронизацию с плеером (getCurrentTime). */
    start: function (getTimeFn) {
      getTime = getTimeFn;
      delaySec = ORC.store.settings().subsDelaySec || 0;
      startTimer();
    },

    stop: stopTimer,

    /* setDelay(sec) — смещение −5…+5 с из настроек. */
    setDelay: function (sec) {
      delaySec = Math.max(-5, Math.min(5, Number(sec) || 0));
      lastKey = '';
      ORC.store.saveSettings({ subsDelaySec: delaySec });
    },

    /* applyStyle() — пересобрать тему и перерисовать строки. */
    applyStyle: function () {
      ORC.theme.applyFromSettings(ORC.store.settings());
      lastKey = '';
    },

    clear: function () {
      selected = null;
      cues = [];
      trackUrl = '';
      loadedFrom = 0;
      loadedTo = 0;
      lastKey = '';
      loading = false;
      failedTarget = '';
      stopTimer();
      var layer = subsLayer();
      if (layer) { ORC.ui.clear(layer); }
    }
  };
}());
