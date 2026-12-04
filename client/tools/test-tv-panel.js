/* Headless-проверка раздела «ТВ» веб-панели (web/tv.js) — node, без браузера.
 *
 * Зачем: панель — вторая поверхность управления (docs/12 §5), и её ошибки не
 * видны ни в Go-коде, ни в клиенте ТВ. Харнесс поднимает минимальный DOM,
 * подменяет window.orc.api и прогоняет состояния зеркала, «сейчас играет»,
 * клавиатуру-пульт и мост ленты данных (window.orc.tvNow).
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
  this.className = '';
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

var IDS = ['tv-state-line', 'sys-tv', 'stat-screen', 'tv-mirror', 'tv-now', 'tv-seek',
  'tv-pos', 'tv-dur', 'tv-pp', 'tv-stop', 'tv-back10',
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
  /* Режим no-bridge: морда не загрузилась и мост window.orc.api не отдан.
     Раздел «ТВ» должен сказать об этом, а не умереть на первом опросе. */
  window.orc = mode === 'no-bridge' ? {
    escapeHtml: function (s) { return String(s); },
    toast: function () {}
  } : {
    api: function (p, opts) {
      apiCalls.push({ path: p, body: opts && opts.body, retries: opts && opts.retries });
      if (p.indexOf('/api/v1/tv/commands') === 0 && mode === 'cmds-down') {
        var down = new Error('ТВ молчит');
        down.code = 'UPSTREAM_DOWN';
        return Promise.reject(down);
      }
      if (p.indexOf('/api/v1/tv/state') !== 0) { return Promise.resolve({ ok: true }); }
      if (mode === 'auth') {
        var e = new Error('Неверный токен');
        e.code = 'AUTH_FAILED';
        return Promise.reject(e);
      }
      if (mode === 'down') { return Promise.reject(new Error('fetch failed')); }
      if (mode === 'playing') {
        return Promise.resolve({
          has: true, stale: false, ageMs: 100,
          state: {
            app: { version: '0.4.2', screen: 'home' },
            ui: { focusLabel: 'Дюна', listIndex: 3, listTotal: 20, menu: 'hidden' },
            play: {
              active: true, session: 's1', kind: 'file',
              title: 'Дюна. Часть вторая', positionSec: 65, durationSec: 3600,
              state: 'playing', mode: 'direct', audio: 'rus', subs: 'eng',
              bufferedSec: 12,
              subsTracks: [{ idx: 0, lang: 'eng', title: 'English' },
                           { idx: 1, lang: 'rus', title: 'Русский' }],
              audioTracks: [{ idx: 0, lang: 'rus', codec: 'ac3', channels: 6,
                             chosen: true }]
            },
            net: { rttMs: 1, orcReachable: true }, accepting: true
          }
        });
      }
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
  return { byId: byId, document: document, orc: window.orc };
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
  var env = makeEnv(mode, calls);
  return new Promise(function (resolve) {
    setTimeout(function () {
      var line = env.byId['tv-state-line'].innerHTML;
      expects.forEach(function (e) { check(e[0] + ' (' + mode + ')', e[1](line), line); });
      resolve();
    }, 80);
  });
}

/* ---- клавиатура как пульт ----
   Правки ревью rev.8: Enter/Space на кнопке в фокусе не должны делать два дела
   сразу, а тост-подтверждение не должно врать при молчащем ТВ. */
function fakeKey(key, tag) {
  return {
    key: key, target: { tagName: tag },
    ctrlKey: false, altKey: false, metaKey: false,
    preventDefault: function () { this.defaultPrevented = true; }
  };
}

function runKeyboard() {
  var calls = [];
  var env = makeEnv('live', calls);
  var toasts = [];
  env.orc.toast = function (msg) { toasts.push(msg); };
  var commands = function () { return calls.filter(function (c) { return c.path === '/api/v1/tv/commands'; }); };
  var tick = function () { return new Promise(function (r) { setTimeout(r, 20); }); };
  var kd = function (ev) { return env.document.onkeydown(ev); };
  var before = 0;

  return Promise.resolve()
    .then(function () {
      /* 1. Enter на кнопке в фокусе — клавишу забирает браузер, ТВ молчит. */
      kd(fakeKey('Enter', 'BUTTON'));
      return tick();
    })
    .then(function () {
      check('Enter на кнопке не шлёт «OK» на ТВ', commands().length === 0,
            JSON.stringify(commands()));

      /* 2. Enter на теле страницы — крестовина работает. */
      kd(fakeKey('Enter', 'BODY'));
      return tick();
    })
    .then(function () {
      var last = commands()[commands().length - 1];
      check('Enter вне кнопок шлёт «OK» на ТВ',
            !!last && last.body && last.body.key === 'enter',
            JSON.stringify(last));

      /* 3. Стрелки после клика по кнопке по-прежнему ведут ТВ. */
      kd(fakeKey('ArrowUp', 'BUTTON'));
      return tick();
    })
    .then(function () {
      var last = commands()[commands().length - 1];
      check('стрелка работает и при фокусе на кнопке',
            !!last && last.body && last.body.key === 'up', JSON.stringify(last));

      /* 4. В поле ввода клавиша остаётся полю. */
      before = commands().length;
      kd(fakeKey('a', 'INPUT'));
      kd(fakeKey('Enter', 'INPUT'));
      return tick();
    })
    .then(function () {
      check('в поле ввода клавиши не уходят на ТВ',
            commands().length === before, 'было ' + before + ', стало ' + commands().length);

      /* 5. Пробел вне кнопок — пауза/продолжение. */
      kd(fakeKey(' ', 'BODY'));
      return tick();
    })
    .then(function () {
      var acts = calls.filter(function (c) {
        return c.path === '/api/v1/tv/commands' && c.body && c.body.action;
      });
      check('пробел шлёт действие pause/resume', acts.length >= 1,
            JSON.stringify(acts[acts.length - 1]));

      /* 6. Тост-подтверждение приходит только после ответа сервера.
         Отдельное окружение: tv.js захватывает мост orc.api один раз при
         загрузке, поэтому подменить его на живом экземпляре нельзя. */
      var env2 = makeEnv('cmds-down', []);
      var toasts2 = [];
      env2.orc.toast = function (msg) { toasts2.push(msg); };
      env2.document.onkeydown(fakeKey('ArrowDown', 'BODY'));
      return tick().then(function () {
        check('при отказе сервера тост-подтверждение не показывается',
              toasts2.length === 0, 'тостов: ' + toasts2.length);
      });
    });
}

/* ---- «сейчас играет» и терминальная строка (ред. rev.11) ---- */
function runPlaying() {
  var env = makeEnv('playing', []);
  return new Promise(function (resolve) {
    setTimeout(function () {
      var now = env.byId['tv-now'].innerHTML;
      check('«сейчас играет»: заголовок из зеркала',
            now.indexOf('Дюна. Часть вторая') >= 0, now.slice(0, 80));
      check('«сейчас играет»: режим, звук, субтитры, буфер',
            now.indexOf('режим direct') >= 0 && now.indexOf('буфер 12 с') >= 0,
            now.slice(0, 160));
      check('позиция и длительность человекочитаемы',
            env.byId['tv-pos'].textContent === '01:05'
            && env.byId['tv-dur'].textContent === '1:00:00',
            env.byId['tv-pos'].textContent + ' / ' + env.byId['tv-dur'].textContent);
      check('ползунок перемотки заполнен и доступен',
            env.byId['tv-seek'].max === '3600'
            && env.byId['tv-seek'].value === '65'
            && env.byId['tv-seek'].disabled === false,
            env.byId['tv-seek'].max + ' / ' + env.byId['tv-seek'].value);
      check('кнопка паузы подписана под состояние',
            env.byId['tv-pp'].textContent === '⏸ пауза',
            env.byId['tv-pp'].textContent);
      check('субтитры списком из зеркала, а не индексом вслепую',
            env.byId['tv-subs'].innerHTML.indexOf('Русский') >= 0
            && env.byId['tv-subs'].disabled === false,
            env.byId['tv-subs'].innerHTML.slice(0, 80));
      check('морда узнаёт, что играет — мост tvNow',
            !!env.orc.tvNow && env.orc.tvNow.title === 'Дюна. Часть вторая',
            JSON.stringify(env.orc.tvNow));
      check('строка состояния: ТВ на связи зелёным',
            env.byId['sys-tv'].textContent === 'на связи'
            && env.byId['sys-tv'].className === 'v live',
            env.byId['sys-tv'].textContent + ' / ' + env.byId['sys-tv'].className);
      check('статистика: экран приложения',
            env.byId['stat-screen'].textContent === 'home',
            env.byId['stat-screen'].textContent);
      check('кнопки пульта имеют доступные русские подписи (title/aria-label)',
            env.byId['tv-keys'].innerHTML.indexOf('aria-label="Перемотка назад"') >= 0
            && env.byId['tv-keys'].innerHTML.indexOf('title="Цифра 0"') >= 0,
            env.byId['tv-keys'].innerHTML.slice(0, 160));
      resolve();
    }, 80);
  });
}

function runRefreshHook() {
  var calls = [];
  var env = makeEnv('live', calls);
  return new Promise(function (resolve) {
    setTimeout(function () {
      var before = calls.filter(function (c) { return c.path === '/api/v1/tv/state'; }).length;
      check('мост экспортирует orc.refreshTv()', typeof env.orc.refreshTv === 'function');
      Promise.resolve(env.orc.refreshTv ? env.orc.refreshTv() : null).then(function () {
        var after = calls.filter(function (c) { return c.path === '/api/v1/tv/state'; }).length;
        check('orc.refreshTv() немедленно опрашивает зеркало ТВ', after > before,
              before + ' → ' + after);
        resolve();
      });
    }, 80);
  });
}

run('no-bridge', [
  ['нет моста от морды → «Морда не загрузилась»', function (l) {
    return l.indexOf('Морда не загрузилась') >= 0;
  }],
  ['и не вечное «смотрю…»', function (l) { return l.indexOf('смотрю') < 0; }]
]).then(function () {
  return run('auth', [
  ['отказ по токену → «Нужен токен»', function (l) { return l.indexOf('Нужен токен') >= 0; }],
  ['и не «ТВ молчит»', function (l) { return l.indexOf('ТВ молчит') < 0; }]
  ]);
})
.then(function () {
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
  return runPlaying();
}).then(function () {
  return runKeyboard();
}).then(function () {
  return runRefreshHook();
}).then(function () {
  var calls = [];
  var env = makeEnv('live', calls);
  var toasts = [];
  env.orc.toast = function (msg) { toasts.push(msg); };
  return new Promise(function (resolve) {
    setTimeout(function () {
      Promise.resolve(env.orc.sendToTv({ type: 'file', path: 'C:\\WORKS\\clip.mkv' })).then(function () {
        var sent = calls.filter(function (c) {
          return c.path === '/api/v1/tv/commands' && c.body && c.body.action === 'play';
        });
        check('sendToTv отправляет файл по path без скана',
              sent.length === 1 && sent[0].body.args && sent[0].body.args.source
              && sent[0].body.args.source.path === 'C:\\WORKS\\clip.mkv'
              && toasts.length >= 1,
              JSON.stringify(sent));
        resolve();
      });
    }, 80);
  });
}).then(function () {
  console.log(bad === 0 ? '\nПанель: все проверки пройдены (' + ok + ')'
                        : '\nЕСТЬ ПАДЕНИЯ (' + bad + ')');
  process.exit(bad === 0 ? 0 : 1);
});
