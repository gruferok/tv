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
 *   4. app.js после первого экрана зовёт ORC.boot.done() — но заглушка снимается
 *      только если в слое экрана (#layer-view) есть что читать. Иначе остаётся
 *      текст «экран пуст»: именно так «приложение стартовало, а на экране пусто»
 *      и выглядело со стороны пользователя (жалоба «только точка в углу»);
 *   5. стадия запуска и причина падения уходят на ПК (POST /api/v1/client-log,
 *      docs/08 §8.2): у ТВ нет консоли, и читать причину должен ПК.
 *
 * Ничего не грузит и не зависит от других модулей: работает, даже если все
 * остальные файлы пакета побиты.
 */
(function () {
  window.ORC = window.ORC || {};

  var LOG_LIMIT = 40;   /* модулей 20 + служебные строки: журнал нужен целиком */
  var WATCHDOG_MS = 15000;
  /* Сколько ждём ответа сервера на отчёт. Отчёт — best effort: он не имеет права
     задерживать показ экрана или висеть в очереди WebView. */
  var REPORT_MS = 5000;
  var REPORT_LIMIT = 40;         /* всего загрузочных отчётов за запуск */
  var REPORT_STAGE_LIMIT = 5;    /* и не больше пяти на одну загрузочную стадию */
  /* Рантайм-стадии живут часами во время просмотра и навигации: пожизненный
     потолок 5 ослеплял диагностику после шестой ошибки за вечер. Для них —
     дедупликация одинаковых событий окном 60 с и скользящая квота 15/мин. */
  var RUNTIME_STAGES = { view: true, keys: true, tvlink: true, player: true };
  var DEDUP_WINDOW_MS = 60000;
  var DEDUP_MAX_KEYS = 64;
  var RUNTIME_WINDOW_LIMIT = 15;
  var reported = 0;
  var stageCounts = {};
  var dedupEntries = {};
  var dedupOrder = [];
  var runtimeSentAt = [];
  var SERVER_KEY = 'orc.server';   /* тот же ключ, что в js/store.js */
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

  /* serverInfo() — адрес и токен orc для отчётов.
     Порядок источников:
       1. ORC.store.server(), если store.js уже загрузился — там живёт вся
          логика приоритета (сборка vs localStorage, см. js/store.js);
       2. localStorage напрямую (сторожа грузят РАНЬШЕ store.js);
       3. version.json сборки (хост/порт из tools/tv.env) — иначе на свежей
          установке, где localStorage ещё пуст, отчёты о самом первом (и
          самом интересном) падении не доезжали до ПК вообще: сервер молчал,
          и по панели было не отличить «приложение не запустилось» от
          «приложение не может постучаться» (ревью 25.10.2026).
     Нет адреса нигде — нет отчёта: молча выходим. */
  var buildServerCache = null;
  var buildServerTried = false;

  function buildServerInfo() {
    if (buildServerTried) { return buildServerCache; }
    buildServerTried = true;
    if (!window.XMLHttpRequest) { return null; }
    try {
      var xhr = new window.XMLHttpRequest();
      xhr.open('GET', 'version.json', false);
      xhr.send(null);
      if (xhr.status === 200 || xhr.status === 0) {
        var v = JSON.parse(String(xhr.responseText).replace(/^\uFEFF/, ''));
        if (v && v.host) {
          var port = parseInt(v.apiPort, 10);
          if (!(port > 0 && port < 65536)) { port = 8000; }
          buildServerCache = { url: 'http://' + String(v.host) + ':' + port, token: '' };
        }
      }
    } catch (e) { /* нет version.json — отчётов до загрузки store.js не будет */ }
    return buildServerCache;
  }

  function trimSlash(url) {
    var out = String(url || '');
    while (out.length > 1 && out.charAt(out.length - 1) === '/') {
      out = out.substring(0, out.length - 1);
    }
    return out;
  }

  function serverInfo() {
    try {
      if (window.ORC && window.ORC.store && window.ORC.store.server) {
        var fromStore = window.ORC.store.server();
        if (fromStore && fromStore.url) {
          return { url: trimSlash(fromStore.url), token: fromStore.token ? String(fromStore.token) : '' };
        }
        return null;
      }
    } catch (e0) { /* store ещё не готов — читаем сами */ }
    var raw;
    var cfg;
    try {
      raw = window.localStorage.getItem(SERVER_KEY);
    } catch (e) {
      return buildServerInfo();
    }
    if (raw) {
      try {
        cfg = JSON.parse(raw);
      } catch (e2) {
        cfg = null;
      }
      if (cfg && cfg.url) {
        return { url: trimSlash(cfg.url), token: cfg.token ? String(cfg.token) : '' };
      }
    }
    return buildServerInfo();
  }

  function nowMs() {
    var D = (window && window.Date) ? window.Date : Date;
    return D.now ? D.now() : new D().getTime();
  }

  function isRuntimeStage(key) {
    return !!(RUNTIME_STAGES[key] || key.indexOf('player-') === 0);
  }

  function parseRuntimeArgs(stage, arg1, arg2, arg3, argCount) {
    var code = '';
    var where = '';
    var msg = '';
    var detailText = '';
    var detailObj = null;
    if (argCount >= 4) {
      code = String(arg1 === undefined || arg1 === null ? '' : arg1);
      msg = String(arg2 === undefined || arg2 === null ? '' : arg2);
      if (arg3 && typeof arg3 === 'object') {
        detailObj = arg3;
        where = String(arg3.where || '');
        try { detailText = JSON.stringify(arg3); } catch (e0) { detailText = String(arg3); }
      } else {
        detailText = String(arg3 === undefined || arg3 === null ? '' : arg3);
        where = detailText.substring(0, 120);
      }
    } else {
      msg = String(arg1 === undefined || arg1 === null ? '' : arg1);
      if (arg2 && typeof arg2 === 'object') {
        detailObj = arg2;
        code = String(arg2.code || '');
        where = String(arg2.where || '');
        try { detailText = JSON.stringify(arg2); } catch (e1) { detailText = String(arg2); }
      } else {
        detailText = String(arg2 === undefined || arg2 === null ? '' : arg2);
        if (detailText.charAt(0) === '{') {
          try {
            var parsed = JSON.parse(detailText);
            if (parsed && typeof parsed === 'object') {
              detailObj = parsed;
              code = String(parsed.code || '');
              where = String(parsed.where || '');
            }
          } catch (e2) { /* обычный текст */ }
        }
        if (!where && !detailObj) { where = detailText.substring(0, 120); }
      }
    }
    return {
      key: String(stage || '') + '|' + code + '|' + where + '|' + msg,
      message: msg,
      detailText: detailText,
      detailObj: detailObj
    };
  }

  function attachSuppressedCount(parsed, suppressed) {
    if (!(suppressed > 0)) { return parsed.detailText; }
    if (parsed.detailObj && typeof parsed.detailObj === 'object') {
      var copy = {};
      var k;
      for (k in parsed.detailObj) {
        if (Object.prototype.hasOwnProperty.call(parsed.detailObj, k)) {
          copy[k] = parsed.detailObj[k];
        }
      }
      copy.suppressedRepeats = suppressed;
      try { return JSON.stringify(copy); } catch (e) { /* fallback ниже */ }
    }
    return parsed.detailText
      ? (parsed.detailText + ' (подавлено повторов: ' + suppressed + ')')
      : ('подавлено повторов: ' + suppressed);
  }

  /* report() — отправить состояние клиента на ПК (POST /api/v1/client-log).
     Зачем: у телевизора нет консоли, и любая ошибка старта умирала на ТВ. Теперь
     причина приезжает в журнал orc и в панель, и её видно с ПК (docs/08 §8.2).
     Загрузочные стадии ограничены жёсткими порогами (5 на стадию, 40 за запуск);
     рантайм-стадии дедуплицируются окном 60 с со скользящей квотой 15/мин. */
  function report(stage, message, detail) {
    var key = String(stage || 'boot');
    var runtime = isRuntimeStage(key);
    var parsed = parseRuntimeArgs(key, message, detail, arguments[3], arguments.length);
    var suppressedRepeats = 0;
    var now = nowMs();

    if (!runtime) {
      if (reported >= REPORT_LIMIT) { return; }
      if ((stageCounts[key] || 0) >= REPORT_STAGE_LIMIT) { return; }
    } else {
      var entry = dedupEntries[parsed.key];
      if (entry && (now - entry.lastSentAt) < DEDUP_WINDOW_MS) {
        entry.suppressed += 1;
        return;
      }
      while (runtimeSentAt.length && (now - runtimeSentAt[0]) >= DEDUP_WINDOW_MS) {
        runtimeSentAt.shift();
      }
      if (runtimeSentAt.length >= RUNTIME_WINDOW_LIMIT) {
        if (entry) { entry.suppressed += 1; }
        return;
      }
    }

    var srv = serverInfo();
    if (!srv || !window.XMLHttpRequest) { return; }

    if (!runtime) {
      stageCounts[key] = (stageCounts[key] || 0) + 1;
    } else {
      var existing = dedupEntries[parsed.key];
      if (existing) {
        suppressedRepeats = existing.suppressed;
        existing.lastSentAt = now;
        existing.suppressed = 0;
      } else {
        if (dedupOrder.length >= DEDUP_MAX_KEYS) {
          var evicted = dedupOrder.shift();
          delete dedupEntries[evicted];
        }
        dedupOrder.push(parsed.key);
        dedupEntries[parsed.key] = { lastSentAt: now, suppressed: 0 };
      }
      runtimeSentAt.push(now);
    }

    var text = attachSuppressedCount(parsed, suppressedRepeats);
    var payload = {
      stage: String(stage || ''),
      message: String(parsed.message || '').substring(0, 500),
      detail: String(text || '').substring(0, 4000),
      version: String((window.ORC && window.ORC.clientVersion) || ''),
      state: state,
      env: env().substring(0, 600)
    };
    if (suppressedRepeats > 0) {
      payload.suppressedRepeats = suppressedRepeats;
    }
    try {
      var xhr = new window.XMLHttpRequest();
      xhr.open('POST', srv.url + '/api/v1/client-log', true);
      xhr.setRequestHeader('Content-Type', 'application/json');
      if (srv.token) { xhr.setRequestHeader('Authorization', 'Bearer ' + srv.token); }
      xhr.timeout = REPORT_MS;
      xhr.send(JSON.stringify(payload));
      if (!runtime) { reported += 1; }
    } catch (e3) {
      /* Журнал не должен мешать показу причины на экране. */
    }
  }

  /* corner(text) — строка в левом верхнем углу экрана запуска.
     Она нужна ровно для одного: отличить «страница не отрисовалась вообще»
     (тогда на ТВ видна только точка заставки самого телевизора) от «наши слои
     нарисованы, но пустые». Это первый вопрос при разборе «пустого экрана». */
  function corner(text) {
    setText('boot-corner', text);
  }

  /* screenRendered() — нарисован ли хоть один экран.
     ORC.boot.done() вызывается из app.js; раньше он убирал заглушку безусловно,
     и если первый экран не смонтировался (пустой реестр views, упавший mount),
     человек оставался с чёрным полем и без единой строки текста. */
  function screenRendered(layer) {
    layer = layer || node('layer-view');
    if (!layer) { return false; }
    if (layer.children && layer.children.length) { return true; }
    if (layer.childNodes && layer.childNodes.length) { return true; }
    return layer.textContent ? String(layer.textContent).length > 0 : false;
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
    corner('orc TV · ' + String(text).substring(0, 90));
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
    corner('orc TV · ОШИБКА · ' + message.substring(0, 80));
    /* Та же причина — на ПК: на ТВ её прочитает не каждый, а панель и журнал
       orc покажут её оператору (docs/08 §8.2). */
    report('fail', message + (where ? ' [' + where + ']' : ''),
      body + tail + '\n' + env());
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
    if (state === 'ready') { return; }    /* повторный вызов ничего не меняет */
    /* Успех — это не «app.js дошёл до этой строки», а «на экране есть что читать».
       Пустой слой экрана при снятой заглушке и был тем самым «пустым экраном с
       точкой в углу»: приложение считало себя запущенным, а рисовать было нечего. */
    if (!screenRendered()) {
      fail('старт прошёл, но экран пуст: ни один экран не отрисовался ' +
        '(проверьте регистрацию экранов и первый ORC.app.go)', 'done');
      return;
    }
    state = 'ready';
    if (watchdog) { window.clearTimeout(watchdog); watchdog = null; }
    layout(false);
    log.push('старт завершён');
    report('ready', 'старт завершён', log.join(' → '));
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
    /* screenRendered(layer) — «на экране есть что читать». Открыт наружу, чтобы
       харнесс проверял предикат без подмены DOM. */
    screenRendered: screenRendered,
    /* report(stage, message, detail) — отправить состояние на ПК. Им пользуется
       и app.js: ошибка экрана обязана дойти до журнала, а не исчезнуть в тосте. */
    report: report,
    env: env,
    WATCHDOG_MS: WATCHDOG_MS
  };

  layout(true);
  corner('orc TV · клиент запускается');
  setText('boot-status', 'запуск…');
  setText('boot-detail', env());
  /* Первый отчёт: если он не доехал до ПК (нет адреса сервера/нет сети), в панели
     будет видно, что клиент молчит, — это тоже диагноз (пункт «ТВ не стартует»). */
  report('boot', 'клиент запускается', env());
}());
