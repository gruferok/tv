/* js/keys.js — карта кодов пульта Samsung и диспетчер нажатий (docs/07 §6).
   Часть кнопок не приходит, пока не вызван tizen.tvinputdevice.registerKeyBatch,
   поэтому регистрация обязательна и делается один раз при старте. */
(function () {
  var ORC = (window.ORC = window.ORC || {});

  var CODES = {
    LEFT: 37, UP: 38, RIGHT: 39, DOWN: 40, ENTER: 13, RETURN: 10009,
    PLAY: 415, PAUSE: 19, STOP: 413, REWIND: 412, FF: 417,
    RED: 403, GREEN: 404, YELLOW: 405, BLUE: 406,
    TOOLS: 200, INFO: 457, MENU: 18, CH_UP: 427, CH_DOWN: 428,
    EXIT: 10182, HOME: 10135,
    DIGIT_0: 48, DIGIT_9: 57
  };

  /* Имена, которые нужно зарегистрировать в Tizen (остальные приходят всегда). */
  var REGISTER = [
    'MediaPlay', 'MediaPause', 'MediaStop', 'MediaRewind', 'MediaFastForward',
    'ColorF0Red', 'ColorF1Green', 'ColorF2Yellow', 'ColorF3Blue',
    'Tools', 'Info', 'ChannelUp', 'ChannelDown', 'Menu', 'Exit'
  ];

  /* На десктопе (отладка в браузере ПК) Backspace ведёт себя как Return. */
  var DESKTOP_ALIASES = { 8: CODES.RETURN, 27: CODES.RETURN };

  var handlers = [];
  var started = false;

  function normalize(code) {
    if (DESKTOP_ALIASES[code]) { return DESKTOP_ALIASES[code]; }
    return code;
  }

  function dispatch(code, ev) {
    var i;
    for (i = handlers.length - 1; i >= 0; i -= 1) {
      var res = null;
      try {
        res = handlers[i](code, ev);
      } catch (e) {
        if (ORC.app && ORC.app.onUiError) { ORC.app.onUiError(e, 'keys'); }
      }
      if (res === true) { return true; }
    }
    return false;
  }

  ORC.keys = {
    CODES: CODES,

    /* init() — регистрация кнопок в Tizen + один обработчик keydown. */
    init: function () {
      if (started) { return; }
      started = true;
      try {
        if (window.tizen && tizen.tvinputdevice && tizen.tvinputdevice.registerKeyBatch) {
          tizen.tvinputdevice.registerKeyBatch(REGISTER);
        }
      } catch (e) {
        /* Не критично: часть кнопок просто не придёт, приложение продолжит работу. */
        if (window.console && console.warn) { console.warn('registerKeyBatch: ' + e.message); }
      }

      document.addEventListener('keydown', function (ev) {
        /* Цифры приходят в тех же кодах, что и на клавиатуре ПК — их не переводим. */
        var code = normalize(ev.keyCode);
        var handled = dispatch(code, ev);
        if (handled) {
          ev.preventDefault();
          ev.stopPropagation();
        }
      }, false);
    },

    /* on(fn) — подписаться. fn(code, ev) возвращает true, если нажатие обработано. */
    on: function (fn) {
      handlers.push(fn);
      return function off() {
        var i = handlers.indexOf(fn);
        if (i >= 0) { handlers.splice(i, 1); }
      };
    },

    /* once(fn) — отписаться после первого срабатывания. */
    once: function (fn) {
      var off = ORC.keys.on(function (code, ev) {
        var res = fn(code, ev);
        if (res === true) { off(); }
        return res;
      });
      return off;
    },

    name: function (code) {
      var k;
      for (k in CODES) {
        if (CODES.hasOwnProperty(k) && CODES[k] === code) { return k; }
      }
      return '?' + code;
    }
  };
}());
