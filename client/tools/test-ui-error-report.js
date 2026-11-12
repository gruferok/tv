/* test-ui-error-report.js — регрессии лимитера рантайм-ошибок в boot-guard.js
 * и сброса ORC.api.authFailed (C18).
 *
 * Что проверяется:
 *   1. 6 разных ошибок интерфейса ('view') подряд доходят до /api/v1/client-log все 6;
 *   2. 10 одинаковых ошибок ('view') за 1 с дедуплицируются в ровно 1 запрос;
 *   3. скользящая квота RUNTIME_WINDOW_LIMIT = 15/мин ограничивает шторм разных ошибок;
 *   4. сдвиг времени на > 60000 мс снова открывает отправку и для того же ключа
 *      (с приложением подавленных повторов), и для минутной квоты;
 *   5. загрузочные стадии по-прежнему ограничены REPORT_STAGE_LIMIT = 5;
 *   6. C18: 401 выставляет ORC.api.authFailed = true, публичный /api/v1/health (200)
 *      оставляет true, а защищённый 200 или смена токена/адреса сбрасывает в false.
 *
 * Запуск: node client/tools/test-ui-error-report.js  (rc 0 — пройдено)
 */
'use strict';

var fs = require('fs');
var path = require('path');
var vm = require('vm');

var CLIENT = path.join(__dirname, '..', '..', 'client');
var BOOT_SRC = path.join(CLIENT, 'js', 'boot-guard.js');
var STORE_SRC = path.join(CLIENT, 'js', 'store.js');
var API_SRC = path.join(CLIENT, 'js', 'api.js');

var passed = 0;
var failed = [];

function check(name, ok, detail) {
  if (ok) {
    passed += 1;
    console.log('  ok   ' + name);
  } else {
    failed.push(name + (detail ? ' — ' + detail : ''));
    console.log('  FAIL ' + name + (detail ? ' — ' + detail : ''));
  }
}

/* --- мини-окружение для boot-guard.js с управляемыми часами --- */
function makeBootEnv(initialNow) {
  var clock = initialNow || 100000;
  var posts = [];
  var store = { 'orc.server': JSON.stringify({ url: 'http://127.0.0.1:8000', token: 't' }) };
  var timers = [];

  function Element() {
    this.className = '';
    this.style = {};
    this.childNodes = [];
  }
  Element.prototype.appendChild = function (n) { this.childNodes.push(n); return n; };
  Element.prototype.setAttribute = function () {};
  Element.prototype.addEventListener = function () {};

  var documentStub = {
    getElementById: function () { return new Element(); },
    createElement: function () { return new Element(); },
    querySelector: function () { return new Element(); },
    querySelectorAll: function () { return []; },
    addEventListener: function () {},
    body: new Element(),
    documentElement: new Element()
  };

  function Xhr() {
    this.readyState = 0;
    this.status = 0;
    this.responseText = '';
  }
  Xhr.prototype.open = function (method, url) { this._method = method; this._url = url; };
  Xhr.prototype.setRequestHeader = function () {};
  Xhr.prototype.addEventListener = function () {};
  Xhr.prototype.send = function (body) {
    posts.push({ method: this._method || 'GET', url: String(this._url || ''), body: String(body || '') });
    this.readyState = 4;
    this.status = 200;
    this.responseText = '{}';
    if (this.onreadystatechange) { this.onreadystatechange(); }
  };

  function FakeDate() {
    this._t = clock;
  }
  FakeDate.prototype.getTime = function () { return this._t; };
  FakeDate.now = function () { return clock; };

  var windowStub = {
    Date: FakeDate,
    document: documentStub,
    XMLHttpRequest: Xhr,
    localStorage: {
      getItem: function (k) { return store.hasOwnProperty(k) ? store[k] : null; },
      setItem: function (k, v) { store[k] = String(v); },
      removeItem: function (k) { delete store[k]; }
    },
    navigator: { userAgent: 'test' },
    innerWidth: 1920,
    innerHeight: 1080,
    location: { reload: function () {} },
    setTimeout: function (fn) { timers.push(fn); return timers.length; },
    clearTimeout: function () {},
    setInterval: function () { return 1; },
    clearInterval: function () {},
    console: { log: function () {}, info: function () {}, warn: function () {}, error: function () {} }
  };
  windowStub.window = windowStub;

  var ctx = vm.createContext(windowStub);
  vm.runInContext(fs.readFileSync(BOOT_SRC, 'utf8'), ctx, { filename: 'boot-guard.js' });

  return {
    W: windowStub,
    posts: posts,
    advanceMs: function (delta) { clock += delta; }
  };
}

function clientLogPosts(env) {
  return env.posts.filter(function (p) {
    return p.method === 'POST' && p.url.indexOf('/api/v1/client-log') >= 0;
  });
}

console.log('== ошибки интерфейса: дедупликация и скользящая квота в boot-guard ==');

/* 1. Шесть разных ошибок интерфейса подряд все доходят до ПК */
(function () {
  var env = makeBootEnv(100000);
  var W = env.W;
  check('boot-guard загрузился и отдал ORC.boot.report',
    !!(W.ORC && W.ORC.boot && typeof W.ORC.boot.report === 'function'));

  var before = clientLogPosts(env).length;
  var N = 6;
  var i;
  for (i = 0; i < N; i += 1) {
    W.ORC.boot.report('view', 'ошибка интерфейса №' + (i + 1), 'where: тест');
  }
  var got = clientLogPosts(env).length - before;
  check('шесть разных отчётов в стадию \'view\' доходят до ПК все шесть',
    got === N,
    'дошло ' + got + ' из ' + N);
}());

/* 2–3. Дедупликация 10 одинаковых за 1 с, сдвиг > 60 с и квота 15/мин */
(function () {
  var env = makeBootEnv(200000);
  var W = env.W;
  var before = clientLogPosts(env).length;
  var i;
  for (i = 0; i < 10; i += 1) {
    env.advanceMs(100);
    W.ORC.boot.report('view', 'одинаковый сбой рендера', 'home.mount строка 155');
  }
  var afterBurst = clientLogPosts(env).length - before;
  check('10 одинаковых ошибок \'view\' за 1 с дают ровно 1 запрос',
    afterBurst === 1,
    'получено запросов: ' + afterBurst);

  /* Сдвиг часов > 60000 мс снова открывает отправку для того же ключа */
  env.advanceMs(60500);
  W.ORC.boot.report('view', 'одинаковый сбой рендера', 'home.mount строка 155');
  var postsNow = clientLogPosts(env);
  check('после > 60 с тот же ключ снова отправляется',
    (postsNow.length - before) === 2,
    'получено запросов: ' + (postsNow.length - before));
  var lastBody = JSON.parse(postsNow[postsNow.length - 1].body);
  check('повторный отчёт содержит счётчик 9 подавленных повторов',
    lastBody.suppressedRepeats === 9 && String(lastBody.detail).indexOf('9') >= 0,
    'тело: ' + JSON.stringify(lastBody));

  /* Квота RUNTIME_WINDOW_LIMIT = 15 в минуту и восстановление после > 60 с */
  env.advanceMs(61000);
  var windowBase = clientLogPosts(env).length;
  for (i = 0; i < 20; i += 1) {
    W.ORC.boot.report('view', 'уникальная ошибка шторма #' + i, 'screen-' + i);
  }
  var inWindow = clientLogPosts(env).length - windowBase;
  check('скользящая квота пропускает ровно 15 рантайм-репортов за 60 с',
    inWindow === 15,
    'пропущено в окне: ' + inWindow);

  env.advanceMs(60001);
  W.ORC.boot.report('player', 'новая ошибка плеера после паузы', '{"where":"seek"}');
  check('после > 60 с минутная рантайм-квота снова открывает отправку',
    (clientLogPosts(env).length - windowBase) === 16,
    'всего после окна: ' + (clientLogPosts(env).length - windowBase));

  /* Загрузочная стадия сохраняет прежний жёсткий порог REPORT_STAGE_LIMIT = 5 */
  var bootStageBase = clientLogPosts(env).length;
  for (i = 0; i < 8; i += 1) {
    W.ORC.boot.report('loader', 'ошибка модуля #' + i, 'mod-' + i);
  }
  var bootStageSent = clientLogPosts(env).length - bootStageBase;
  check('загрузочная стадия сохраняет жёсткий лимит 5 отчётов',
    bootStageSent === 5,
    'отправлено для loader: ' + bootStageSent);
}());

/* --- 4. C18: сброс ORC.api.authFailed --- */
console.log('== C18: сброс ORC.api.authFailed ==');

function runAuthFailedScenario() {
  var nextStatus = 200;
  var nextBody = '{}';
  var storeMem = {};

  function ApiXhr() {
    this.readyState = 0;
    this.status = 0;
    this.responseText = '';
    this.headers = {};
  }
  ApiXhr.prototype.open = function (method, url, asyncFlag) {
    this._method = method;
    this._url = url;
    this._async = asyncFlag !== false;
  };
  ApiXhr.prototype.setRequestHeader = function (k, v) { this.headers[k] = v; };
  ApiXhr.prototype.abort = function () {};
  ApiXhr.prototype.send = function () {
    var self = this;
    if (String(this._url || '').indexOf('version.json') === 0) {
      this.readyState = 4;
      this.status = 404;
      this.responseText = '';
      if (this.onreadystatechange) { this.onreadystatechange(); }
      return;
    }
    var st = nextStatus;
    var bd = nextBody;
    setImmediate(function () {
      self.readyState = 4;
      self.status = st;
      self.responseText = bd;
      if (self.onreadystatechange) { self.onreadystatechange(); }
    });
  };

  var win = {
    XMLHttpRequest: ApiXhr,
    localStorage: {
      getItem: function (k) { return storeMem.hasOwnProperty(k) ? storeMem[k] : null; },
      setItem: function (k, v) { storeMem[k] = String(v); },
      removeItem: function (k) { delete storeMem[k]; }
    }
  };
  win.window = win;
  var ctx = vm.createContext({
    window: win,
    XMLHttpRequest: ApiXhr,
    Promise: Promise,
    Date: Date,
    Error: Error,
    JSON: JSON,
    Object: Object,
    String: String,
    Number: Number,
    Math: Math,
    encodeURIComponent: encodeURIComponent,
    parseInt: parseInt
  });
  vm.runInContext(fs.readFileSync(STORE_SRC, 'utf8'), ctx, { filename: 'store.js' });
  vm.runInContext(fs.readFileSync(API_SRC, 'utf8'), ctx, { filename: 'api.js' });

  var ORC = win.ORC;
  ORC.store.setServer('http://127.0.0.1:8000', 'bad-token');

  check('начальное значение ORC.api.authFailed === false', ORC.api.authFailed === false);

  nextStatus = 401;
  nextBody = JSON.stringify({ error: { code: 'AUTH_FAILED', message: 'неверный токен' } });
  return ORC.api.home().then(function () {
    throw new Error('ожидался отказ 401');
  }, function () {
    check('401 на защищённом маршруте выставляет authFailed = true',
      ORC.api.authFailed === true);

    nextStatus = 200;
    nextBody = JSON.stringify({ status: 'ok' });
    return ORC.api.health();
  }).then(function () {
    check('публичный /api/v1/health (200) НЕ сбрасывает authFailed',
      ORC.api.authFailed === true);

    nextStatus = 202;
    nextBody = JSON.stringify({ stored: true });
    return ORC.api.post('/api/v1/client-log', { stage: 'view', message: 'ping' }, { retries: 0 });
  }).then(function () {
    check('публичный /api/v1/client-log (202) НЕ сбрасывает authFailed',
      ORC.api.authFailed === true);

    nextStatus = 200;
    nextBody = JSON.stringify({ sections: [] });
    return ORC.api.home();
  }).then(function () {
    check('успешный 200 на защищённом маршруте сбрасывает authFailed в false',
      ORC.api.authFailed === false);

    nextStatus = 401;
    nextBody = JSON.stringify({ error: { code: 'AUTH_FAILED', message: 'снова 401' } });
    return ORC.api.tvProfile().then(function () {
      throw new Error('ожидался повторный 401');
    }, function () {
      check('повторный 401 снова выставляет authFailed = true',
        ORC.api.authFailed === true);
      ORC.store.setServer('http://127.0.0.1:8000', 'new-token');
      check('смена токена через ORC.store.setServer сбрасывает authFailed в false',
        ORC.api.authFailed === false);
    });
  });
}

runAuthFailedScenario().then(function () {
  console.log('');
  if (failed.length) {
    console.log('ПРОВАЛЕНО: ' + failed.length + ' из ' + (passed + failed.length));
    failed.forEach(function (f) { console.log('  ✗ ' + f); });
    process.exit(1);
  }
  console.log('ВСЁ ПРОЙДЕНО: ' + passed + ' проверок');
  process.exit(0);
}).catch(function (err) {
  console.error(err);
  process.exit(1);
});
