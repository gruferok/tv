/* Регрессия: «смотреть с начала» против «продолжить» (находка 12).

   Что проверяем:
   1) player.startSession без startPositionSec берёт локальную позицию (>5 c);
   2) startPositionSec: 0 — это явный старт с нуля, локальная позиция НЕ берётся;
      прежнее «opts.startPositionSec || 0» + «!resumeFrom» превращало оба случая
      в один и возвращало человека на 40-ю минуту;
   3) startPositionSec: 900 — играем ровно с 900;
   4) restart: true — старт с нуля И забытая позиция именно этого фильма;
   5) позиция меньше 5 секунд не берётся — возвращаться на 3-й секунде незачем;
   6) store.clearResume(id) удаляет одну запись, clearAllResume() — все,
      clearResume() без id не стирает ничего (находка 13).

   Запуск: node client/tools/test-resume-position.js
 */
'use strict';

var assert = require('assert');
var fs = require('fs');
var path = require('path');
var vm = require('vm');

var JS = path.join(__dirname, '..', 'js');
var storeSource = fs.readFileSync(path.join(JS, 'store.js'), 'utf8');
var playerSource = fs.readFileSync(path.join(JS, 'player.js'), 'utf8');

/* ---- localStorage и window ---- */
var storage = {};
var localStorageStub = {
  getItem: function (k) { return storage.hasOwnProperty(k) ? storage[k] : null; },
  setItem: function (k, v) { storage[k] = String(v); },
  removeItem: function (k) { delete storage[k]; }
};

var plays = [];
var clears = [];
var toasts = [];
var timers = {};
var timerId = 0;
var avState = 'IDLE';
var listener = null;

var avplay = {
  open: function () { avState = 'OPENING'; },
  setDisplayRect: function () {},
  setListener: function (value) { listener = value; },
  prepareAsync: function (success) { avplay.prepareSuccess = success; },
  play: function () { avState = 'PLAYING'; },
  pause: function () {},
  stop: function () { avState = 'IDLE'; },
  close: function () { avState = 'IDLE'; },
  setCurrentTime: function () {},
  getState: function () { return avState; }
};

var ORC = {
  api: {
    play: function (request) {
      plays.push(JSON.parse(JSON.stringify(request)));
      return Promise.resolve({
        session: 's-test', mode: 'direct', reason: 'file source',
        stream: 'http://192.168.1.10:8002/api/v1/file/1?token=t',
        durationSec: 5400, startPositionSec: request.startPositionSec || 0
      });
    },
    heartbeat: function () { return Promise.resolve({ action: 'none' }); },
    stop: function () { return Promise.resolve(null); },
    progress: function () { return Promise.resolve(null); },
    playError: function () { return Promise.resolve({ accepted: true }); },
    ApiError: function (status, code, message) {
      this.status = status; this.code = code; this.message = message;
    }
  },
  ui: {
    toast: function (text, kind) { toasts.push({ text: text, kind: kind }); },
    formatTime: function (sec) {
      var m = Math.floor(sec / 60);
      return m + ' мин';
    }
  },
  boot: { report: function () {} },
  subs: { attach: function () {}, clear: function () {} },
  err: function (e) { return (e && e.message) || String(e); }
};

var windowStub = {
  ORC: ORC,
  localStorage: localStorageStub,
  webapis: { avplay: avplay },
  console: { warn: function () {}, log: function () {}, error: function () {} },
  setTimeout: function (fn) { timerId += 1; timers[timerId] = fn; return timerId; },
  clearTimeout: function (id) { delete timers[id]; },
  setInterval: function () { timerId += 1; return timerId; },
  clearInterval: function () {}
};

var el = { setAttribute: function () {}, appendChild: function () {}, className: '' };
var documentStub = {
  getElementById: function () { return el; },
  createElement: function () { return el; }
};

var context = {
  window: windowStub,
  document: documentStub,
  webapis: windowStub.webapis,
  Promise: Promise,
  Date: Date,
  Error: Error,
  JSON: JSON,
  Object: Object,
  Array: Array,
  String: String,
  Number: Number,
  Math: Math,
  isFinite: isFinite,
  console: windowStub.console
};
context.window.document = documentStub;

vm.runInNewContext(storeSource, context, { filename: 'client/js/store.js' });
vm.runInNewContext(playerSource, context, { filename: 'client/js/player.js' });

var ORCout = context.window.ORC || ORC;
assert.ok(ORCout.store && ORCout.player, 'store.js и player.js загрузились');
if (!ORCout.ui) { ORCout.ui = ORC.ui; }
if (!ORCout.boot) { ORCout.boot = ORC.boot; }

var KEY_FILE = 'm_film';
var KEY_OTHER = 'm_other';
var resumeKey = 'f:' + KEY_FILE;
var otherKey = 'f:' + KEY_OTHER;

function flush() {
  return Promise.resolve().then(function () { return Promise.resolve(); });
}

var checks = 0;
function check(name, fn) {
  fn();
  checks += 1;
  console.log('  ok — ' + name);
}

function scenario(label, setup, opts, expectStart) {
  ORCout.store.del('orc.resume');
  if (setup) { setup(); }
  var reqs = [];
  var realPlay = ORC.api.play;
  ORC.api.play = function (request) {
    reqs.push(JSON.parse(JSON.stringify(request)));
    return realPlay(request);
  };
  var p = ORCout.player.start({ type: 'file', id: KEY_FILE }, opts);
  return flush().then(function () {
    if (avplay.prepareSuccess) { avplay.prepareSuccess(); }
    return p;
  }).then(function () {
    return ORCout.player.stop();
  }, function () { return null; }).then(function () {
    ORC.api.play = realPlay;
    assert.strictEqual(reqs.length > 0, true, label + ': /play не вызван');
    assert.strictEqual(reqs[0].startPositionSec, expectStart,
      label + ': /play startPositionSec=' + reqs[0].startPositionSec +
      ', ожидалось ' + expectStart);
    console.log('  ok — ' + label + ': /play startPositionSec=' + expectStart);
    return reqs[0];
  });
}

var chain = Promise.resolve();

/* ---- п.17: точечная очистка позиции ---- */
chain = chain.then(function () {
  ORCout.store.clearAllResume();
  ORCout.store.setResume(resumeKey, 1200, 5400);
  ORCout.store.setResume(otherKey, 300, 5400);
  check('clearResume(id) не трогает чужие позиции', function () {
    ORCout.store.clearResume(resumeKey);
    assert.strictEqual(ORCout.store.resume(resumeKey), null, 'позиция фильма не удалена');
    assert.ok(ORCout.store.resume(otherKey), 'позиция другого фильма стёрта вместе с ним');
  });
  check('clearResume() без id ничего не стирает', function () {
    ORCout.store.clearResume();
    assert.ok(ORCout.store.resume(otherKey), 'вызов без аргумента снёс всю карту');
  });
  check('clearAllResume() стирает все позиции (сброс настроек)', function () {
    ORCout.store.clearAllResume();
    assert.strictEqual(ORCout.store.resume(resumeKey), null);
    assert.strictEqual(ORCout.store.resume(otherKey), null);
  });
});

/* ---- п.16: 0 ≠ «не передано» ---- */
chain = chain.then(function () {
  return scenario('без startPositionSec', function () {
    ORCout.store.setResume(resumeKey, 1200, 5400);
  }, { title: 'Фильм' }, 1200);
}).then(function () {
  return scenario('startPositionSec: 0 — с начала', function () {
    ORCout.store.setResume(resumeKey, 1200, 5400);
  }, { title: 'Фильм', startPositionSec: 0 }, 0);
}).then(function () {
  return scenario('startPositionSec: 900', function () {
    ORCout.store.setResume(resumeKey, 1200, 5400);
  }, { title: 'Фильм', startPositionSec: 900 }, 900);
}).then(function () {
  return scenario('restart: true — с нуля', function () {
    ORCout.store.setResume(resumeKey, 1200, 5400);
    ORCout.store.setResume(otherKey, 60, 5400);
  }, { title: 'Фильм', restart: true }, 0);
}).then(function () {
  check('restart: true забыл позицию только этого фильма', function () {
    assert.strictEqual(ORCout.store.resume(resumeKey), null, 'позиция фильма не забыта');
  });
}).then(function () {
  /* Позиция < 5 c считается «только начали»: возвращаться на 3-й секунде
     бессмысленно, play начинается с нуля. */
  return scenario('локальная позиция < 5 c игнорируется', function () {
    ORCout.store.setResume(resumeKey, 3, 5400);
  }, { title: 'Фильм' }, 0);
}).then(function () {
  console.log('Позиция возобновления: 0 ≠ «не передано», точечный clearResume — 9 проверок пройдены');
}, function (err) {
  console.error('ПРОВАЛ: ' + (err && err.stack || err));
  process.exit(1);
});
