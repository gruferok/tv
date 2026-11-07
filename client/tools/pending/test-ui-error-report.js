/* test-ui-error-report.js — регресс: ошибки интерфейса не должны тонуть в лимите стадии.
 *
 * Что проверяется.
 *   ORC.boot.report(stage, ...) ограничивает число отчётов на ОДНУ СТАДИЮ:
 *   client/js/boot-guard.js:33 — REPORT_STAGE_LIMIT = 5, :138 — молчаливый return.
 *   При этом client/js/app.js:294 (onUiError) шлёт ВСЕ ошибки интерфейса в одну и ту же
 *   стадию 'view', независимо от источника (where). Итог: шестая и далее ошибки UI
 *   за запуск не доезжают до ПК, хотя пользователь видит их на экране.
 *
 *   Здесь проверяется механизм: N отчётов в одну стадию должны доходить все N.
 *
 * Запуск: node client/tools/test-ui-error-report.js  (rc 0 — пройдено)
 */
'use strict';

var fs = require('fs');
var path = require('path');
var vm = require('vm');

var CLIENT = path.join(__dirname, '..', '..', 'client');
var SRC = path.join(CLIENT, 'js', 'boot-guard.js');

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

/* --- мини-окружение: только то, что нужно boot-guard для report() --- */
function makeEnv() {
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

  var windowStub = {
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
  vm.runInContext(fs.readFileSync(SRC, 'utf8'), ctx, { filename: 'boot-guard.js' });

  return { W: windowStub, posts: posts };
}

function clientLogPosts(env) {
  return env.posts.filter(function (p) {
    return p.method === 'POST' && p.url.indexOf('/api/v1/client-log') >= 0;
  });
}

console.log('== ошибки интерфейса: лимит на стадию не должен их ронять ==');

var env = makeEnv();
var W = env.W;

check('boot-guard загрузился и отдал ORC.boot.report',
  !!(W.ORC && W.ORC.boot && typeof W.ORC.boot.report === 'function'));

var before = clientLogPosts(env).length;

/* Шесть ошибок интерфейса подряд — ровно тот сценарий, в котором тонут сообщения.
   onUiError (app.js:294) шлёт их все в стадию 'view'. */
var N = 6;
var i;
for (i = 0; i < N; i += 1) {
  W.ORC.boot.report('view', 'ошибка интерфейса №' + (i + 1), 'where: тест');
}

var got = clientLogPosts(env).length - before;

check('шесть отчётов в стадию \'view\' доходят до ПК все шесть',
  got === N,
  'дошло ' + got + ' из ' + N + ' (лимит стадии REPORT_STAGE_LIMIT=5, boot-guard.js:33,138)');

console.log('');
if (failed.length) {
  console.log('ПРОВАЛЕНО: ' + failed.length + ' из ' + (passed + failed.length));
  failed.forEach(function (f) { console.log('  ✗ ' + f); });
  process.exit(1);
}
console.log('ВСЁ ПРОЙДЕНО: ' + passed + ' проверок');
process.exit(0);
