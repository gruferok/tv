/* js/boot-guard.js — «сторож запуска» клиента ТВ (docs/07 §2.1).
 *
 * Зачем: приложение на ТВ не имеет консоли. Любая ошибка до первого кадра
 * (не загрузился модуль, упал boot(), пустой localStorage, политика WebView)
 * выглядела одинаково — чёрный экран, и по нему нельзя было понять причину.
 *
 * Правила сторожа:
 *   1. он подключается ПЕРВЫМ, до loader.js и до всех модулей;
 *   2. статическая разметка #boot-screen уже нарисована браузером — значит
 *      «чёрного экрана» не существует: на экране всегда есть текст;
 *   3. любая ошибка (window.onerror, ошибка загрузки <script>, таймаут старта)
 *      печатается на экран вместе с окружением: версия, userAgent, наличие
 *      tizen/avplay, доступность localStorage и список уже загруженных модулей;
 *   4. app.js после успешного первого экрана зовёт ORC.boot.done() — тогда
 *      экран запуска убирается и сторож замолкает.
 *
 * Ничего не грузит и не зависит от других модулей: работает, даже если все
 * остальные файлы пакета побиты.
 */
(function () {
  window.ORC = window.ORC || {};

  var LOG_LIMIT = 40;   /* модулей 20 + служебные строки: журнал нужен целиком */
  var WATCHDOG_MS = 15000;
  var log = [];
  var state = 'loading';      /* loading | ready | failed */
  var watchdog = null;

  function node(id) {
    if (!document || !document.getElementById) { return null; }
    return document.getElementById(id);
  }

  function setText(id, value) {
    var n = node(id);
    if (!n) { return; }
    n.textContent = String(value === undefined || value === null ? '' : value);
  }

  function layout(visible) {
    var screen = node('boot-screen');
    if (!screen || !screen.style) { return; }
    screen.style.display = visible ? 'block' : 'none';
  }

  /* env() — окружение одной строкой: именно это нужно приложить к отчёту об ошибке. */
  function env() {
    var ua = '';
    var parts = [];
    var value;
    try { ua = String((window.navigator && window.navigator.userAgent) || ''); } catch (e) { ua = ''; }
    parts.push('версия ' + ((window.ORC && window.ORC.clientVersion) || 'неизвестна'));
    parts.push('tizen: ' + (window.tizen ? 'есть' : 'нет'));
    try {
      parts.push('avplay: ' + (window.webapis && window.webapis.avplay ? 'есть' : 'нет'));
    } catch (e2) {
      parts.push('avplay: ошибка доступа');
    }
    try {
      window.localStorage.setItem('orc.probe', '1');
      window.localStorage.removeItem('orc.probe');
      parts.push('localStorage: ок');
    } catch (e3) {
      parts.push('localStorage: ОШИБКА (' + (e3 && e3.message ? e3.message : 'нет доступа') + ')');
    }
    parts.push('экран: ' + (window.innerWidth || 0) + 'x' + (window.innerHeight || 0));
    value = parts.join(' · ');
    if (ua) { value += '\nUA: ' + ua.substring(0, 180); }
    return value;
  }

  function status(text) {
    log.push(String(text));
    if (log.length > LOG_LIMIT) { log.shift(); }
    if (state === 'ready') { return; }
    setText('boot-status', text);
  }

  /* fail(err, where) — показать причину. Экран запуска остаётся на экране,
     чтобы её можно было сфотографировать или прочитать с дивана. */
  function fail(err, where) {
    if (state === 'ready') {
      /* Старт прошёл: дальше это обычная ошибка интерфейса, её показывает app.js. */
      log.push('после старта [' + where + ']: ' + describe(err));
      return;
    }
    state = 'failed';
    if (watchdog) { window.clearTimeout(watchdog); watchdog = null; }
    var message = describe(err);
    log.push('ОШИБКА [' + where + ']: ' + message);
    layout(true);
    setText('boot-status', 'orc TV не запустился');
    var body = message + (where ? '  [' + where + ']' : '');
    /* На экран — последние шаги (остальное не влезет), в ORC.boot.log() — всё. */
    var tail = log.length ? ('\n\nшаги: ' + log.slice(-8).join(' → ')) : '';
    setText('boot-detail', body + tail + '\n\n' + env() +
      '\n\nНажмите RETURN — приложение перезапустится.');
    if (window.console && window.console.error) {
      window.console.error('orc boot-guard: ' + message + ' [' + where + ']');
    }
    try {
      if (window.ORC && window.ORC.keys && window.ORC.keys.once) {
        window.ORC.keys.once(function () { window.location.reload(); return true; });
      }
    } catch (e) { /* keys.js ещё не загружен — перезапуск сделает app.js */ }
  }

  function describe(err) {
    if (err === undefined || err === null) { return 'неизвестная ошибка'; }
    if (typeof err === 'string') { return err; }
    var out = err.message ? String(err.message) : String(err);
    if (err.source) { out += ' (' + err.source + ')'; }
    if (err.line) { out += ' строка ' + err.line; }
    return out;
  }

  function done() {
    if (state === 'failed') { return; }   /* ошибку не затираем успехом */
    state = 'ready';
    if (watchdog) { window.clearTimeout(watchdog); watchdog = null; }
    layout(false);
    log.push('старт завершён');
  }

  /* Ранние перехватчики: до загрузки любых модулей, включая app.js. */
  window.onerror = function (message, source, line) {
    fail({ message: message, source: source, line: line }, 'window.onerror');
    return false;
  };

  if (window.addEventListener) {
    /* Ошибки загрузки ресурсов (<script src>, <link href>) не доходят до
       window.onerror — только до фазы перехвата. */
    window.addEventListener('error', function (ev) {
      var target = ev && ev.target;
      if (target && target !== window && (target.src || target.href)) {
        fail('не загрузился ресурс: ' + String(target.src || target.href), 'resource');
      }
    }, true);
    window.addEventListener('unhandledrejection', function (ev) {
      fail((ev && ev.reason) || 'promise отклонён', 'unhandledrejection');
    }, false);
  }

  watchdog = window.setTimeout(function () {
    if (state === 'ready') { return; }
    fail('загрузка не завершилась за ' + (WATCHDOG_MS / 1000) + ' с' +
      ' (модули: ' + (window.ORC && window.ORC.loader && window.ORC.loader.failed
        ? (window.ORC.loader.failed().join(', ') || 'все загружены')
        : 'загрузчик не стартовал') + ')', 'watchdog');
  }, WATCHDOG_MS);

  ORC.boot = {
    state: function () { return state; },
    ready: function () { return state === 'ready'; },
    status: status,
    fail: fail,
    done: done,
    log: function () { return log.slice(); },
    env: env,
    WATCHDOG_MS: WATCHDOG_MS
  };

  layout(true);
  setText('boot-status', 'запуск…');
  setText('boot-detail', env());
}());
