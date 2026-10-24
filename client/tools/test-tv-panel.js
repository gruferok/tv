/* Headless-проверка раздела «ТВ» веб-панели (web/tv.js) — node, без браузера.
 *
 * Зачем: панель — вторая поверхность управления (docs/12 §5), и её ошибки не
 * видны ни в Go-коде, ни в клиенте ТВ. Харнесс поднимает минимальный DOM,
 * подменяет window.orc.api и прогоняет состояния зеркала.
 *
 * Запуск: node client/tools/test-tv-panel.js            (все сценарии)
 *         node client/tools/test-tv-panel.js auth       (только отказ по токену)
 *         node client/tools/test-tv-panel.js down       (ТВ молчит)
 *         node client/tools/test-tv-panel.js live       (живое зеркало)
 */
'use strict';

var fs = require('fs');
var path = require('path');
var vm = require('vm');

var PANEL = path.join(__dirname, '..', '..', 'web', 'tv.js');

/* ---- минимальный DOM ---- */

function El(id) {
  this.id = id;
  this.children = [];
  this.attrs = {};
  this.checked = false;
  this.value = '';
  this.disabled = false;
  this.textContent = '';
  this.innerHTML = '';
  this.style = {};
}
El.prototype.getAttribute = function (n) {
  return this.attrs[n] === undefined ? null : this.attrs[n];
};
El.prototype.setAttribute = function (n, v) { this.attrs[n] = String(v); };
El.prototype.addEventListener = function () {};
El.prototype.querySelectorAll = function () { return this.children.slice(); };

var IDS = ['tv-state-line', 'tv-mirror', 'tv-now', 'tv-seek', 'tv-pp', 'tv-stop', 'tv-back10',
  'tv-fwd10', 'tv-back30', 'tv-fwd30', 'tv-prev', 'tv-next', 'tv-subs', 'tv-audio',
  'tv-audio-apply', 'tv-refresh', 'tv-follow', 'tv-text', 'tv-text-send', 'tv-text-bs',
  'tv-power-on', 'tv-power-off', 'tv-app-id', 'tv-app-launch', 'tv-url', 'tv-browser-open',
  'tv-volup', 'tv-voldown', 'tv-mute', 'tv-info', 'tv-log', 'tv-hold', 'tv-from-start',
  'tv-pad', 'tv-keys'];

function makeEnv(mode, apiCalls) {
  var byId = {};
  IDS.forEach(function (id) { byId[id] = new El(id); });
  var document = {
    getElementById: function (id) { return byId[id] || null; },
    querySelectorAll: function () { return []; },
    createElement: function (t) { return new El('new-' + t); },
    addEventListener: function () {},
    documentElement: new El('html')
  };
  var window = {
    setInterval: function () { return 1; },
    clearInterval: function () {},
    setTimeout: function () { return 1; },
    clearTimeout: function () {},
    console: console,
    location: { href: '' }
  };
  window.orc = {
    api: function (p, opts) {
      apiCalls.push({ path: p, body: opts && opts.body, retries: opts && opts.retries });
      if (p.indexOf('/api/v1/tv/state') !== 0) { return Promise.resolve({ ok: true }); }
      if (mode === 'auth') {
        var e = new Error('Неверный токен');
        e.code = 'AUTH_FAILED';
        return Promise.reject(e);
      }
      if (mode === 'down') { return Promise.reject(new Error('fetch failed')); }
      return Promise.resolve({
        has: true, stale: false, ageMs: 100,
        state: {
          app: { version: '0.4.2', screen: 'home' },
          ui: { focusLabel: 'Дюна', listIndex: 3, listTotal: 20, menu: 'hidden' },
          play: null, net: { rttMs: 1, orcReachable: true }, accepting: true
        }
      });
    },
    escapeHtml: function (s) { return String(s); },
    toast: function () {}
  };
  var ctx = vm.createContext({
    window: window, document: document, console: console, Promise: Promise, JSON: JSON,
    Number: Number, String: String, Math: Math, isFinite: isFinite, parseInt: parseInt,
    Object: Object, Array: Array, Error: Error
  });
  ctx.window.document = document;
  vm.runInContext(fs.readFileSync(PANEL, 'utf8'), ctx, { filename: 'tv.js' });
  return byId;
}

/* ---- сценарии ---- */

var ok = 0;
var bad = 0;

function check(name, cond, extra) {
  if (cond) {
    ok += 1;
    console.log('  ok   ' + name);
  } else {
    bad += 1;
    console.log('  FAIL ' + name + (extra ? ' → ' + extra : ''));
  }
}

function run(mode, expects) {
  var calls = [];
  var byId = makeEnv(mode, calls);
  return new Promise(function (resolve) {
    setTimeout(function () {
      var line = byId['tv-state-line'].innerHTML;
      expects.forEach(function (e) { check(e[0] + ' (' + mode + ')', e[1](line), line); });
      resolve();
    }, 80);
  });
}

run('auth', [
  ['отказ по токену → «Нужен токен»', function (l) { return l.indexOf('Нужен токен') >= 0; }],
  ['и не «ТВ молчит»', function (l) { return l.indexOf('ТВ молчит') < 0; }]
]).then(function () {
  return run('down', [
    ['сеть недоступна → «ТВ молчит»', function (l) { return l.indexOf('ТВ молчит') >= 0; }],
    ['без упоминания токена', function (l) { return l.indexOf('Нужен токен') < 0; }]
  ]);
}).then(function () {
  return run('live', [
    ['живое зеркало → «ТВ на связи»', function (l) { return l.indexOf('ТВ на связи') >= 0; }],
    ['экран приложения показан', function (l) { return l.indexOf('home') >= 0; }]
  ]);
}).then(function () {
  console.log(bad === 0 ? '\nПанель: все проверки пройдены (' + ok + ')'
                        : '\nЕСТЬ ПАДЕНИЯ (' + bad + ')');
  process.exit(bad === 0 ? 0 : 1);
});
