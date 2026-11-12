/* tools/test-tvlink.js — headless-проверка канала «панель ↔ приложение» (client/js/tvlink.js).
 * Браузера нет: модули ORC заменяются STUB-ами, команды приходят из «очереди orc».
 * Ловит ровно то, что нельзя проверить на железе до установки: маппинг клавиш,
 * классы действий, очередь next/prev, backoff при обрыве, троттлинг состояния,
 * режим «не принимать команды» и попытку команды уронить канал исключением.
 * Запуск: node client/tools/test-tvlink.js   (код выхода 0 — все проверки пройдены)
 * Коды выхода: 0 — все проверки пройдены; 1 — есть падения; 2 — ошибка запуска
 *   (неизвестный аргумент командной строки; проверки НЕ выполняются).
 * Контракт команд: docs/08 §12, план: docs/12 §5. Файл живёт в client/ — значит ES5
 * (правило того же гейта, что и для client/js). */
'use strict';

var fs = require('fs');
var path = require('path');
var vm = require('vm');

var MODULE = path.join(__dirname, '..', 'js', 'tvlink.js');

/* Разбор аргументов — fail-closed.
   Раньше process.argv не читался вовсе: любой мусор в командной строке
   молча игнорировался, проверки выполнялись и гейт отвечал exit 0
   (воспроизводится так: node client/tools/test-tvlink.js --arena-unknown-probe → 0).
   Значит опечатка в флаге давала «зелёный» результат вместо ошибки запуска.
   Теперь неизвестный аргумент — код 2, проверки не запускаются вовсе. */
var KNOWN_ARGS = ['--help'];
var USAGE = 'использование: node client/tools/test-tvlink.js [--help]';

(function parseArgv() {
  var args = process.argv.slice(2);
  var i;
  for (i = 0; i < args.length; i += 1) {
    if (KNOWN_ARGS.indexOf(args[i]) === -1) {
      console.error('неизвестный аргумент: ' + args[i]);
      console.error(USAGE);
      process.exit(2);
    }
  }
  if (args.indexOf('--help') !== -1) {
    console.log(USAGE);
    process.exit(0);
  }
}());

var log = [];          /* все вызовы ORC.api */
var posts = [];        /* тела опубликованных состояний */
var cmds = [];         /* очередь команд, которую «orc» отдаёт приложению */
var seq = 0;
var net = { down: false };
var serverEpoch = 'epoch-A';        /* метка запуска orc в ответе long-poll */
var queueResponses = [];            /* заранее заданные ответы long-poll (C12) */
var pendingResolve = null;          /* отложенный ответ: проверяем «поздний» poll */
var postponed = false;
var player = {
  source: null,
  session: null,
  plan: { type: 'file', id: 'f_55', mode: 'remux',
          audio: [{ idx: 0, lang: 'rus', codec: 'aac', channels: 2 },
                  { idx: 1, lang: 'eng', codec: 'eac3', channels: 6, chosen: true }] },
  state: 'idle', position: 0, duration: 0, buffered: 0
};
var applied = [];      /* что реально выполнилось в приложении */
var lastState = null;
var timers = [];
var intervals = [];
var delays = [];
var timerId = 0;

function apiGet(p) {
  log.push('GET ' + p);
  if (net.down) { return Promise.reject(new Error('NETWORK')); }
  if (p.indexOf('/api/v1/tv/commands') === 0) {
    if (queueResponses.length) {
      return Promise.resolve(queueResponses.shift());
    }
    if (postponed) {
      postponed = false;
      return new Promise(function (resolve) { pendingResolve = resolve; });
    }
    var list = cmds.slice();
    cmds = [];
    return Promise.resolve({ commands: list, seq: seq, epoch: serverEpoch });
  }
  return Promise.reject(new Error('неожиданный GET ' + p));
}

function apiPost(p, body) {
  log.push('POST ' + p);
  if (net.down) { return Promise.reject(new Error('NETWORK')); }
  if (p === '/api/v1/tv/state') {
    lastState = body;
    posts.push(JSON.parse(JSON.stringify(body)));
    return Promise.resolve({ ok: true, updatedAt: body.updatedAt });
  }
  return Promise.resolve({ ok: true });
}

var ORC = {
  api: { get: apiGet, post: apiPost },
  keys: { CODES: {
    LEFT: 37, RIGHT: 39, UP: 38, DOWN: 40, ENTER: 13, RETURN: 10009, MENU: 18,
    EXIT: 10182, HOME: 10135, PLAY: 415, PAUSE: 19, STOP: 413, REWIND: 412, FF: 417,
    RED: 403, GREEN: 404, YELLOW: 405, BLUE: 406, TOOLS: 200, INFO: 457,
    CH_UP: 427, CH_DOWN: 428, DIGIT_0: 48
  } },
  player: {
    start: function (source) {
      player.source = source;
      player.session = source.type + ":" + (source.id || source.hash);
      player.state = 'playing';
      applied.push('player.start ' + JSON.stringify(source) +
        (arguments[1] ? ' ' + JSON.stringify(arguments[1]) : ''));
      return Promise.resolve({ session: 's_1' });
    },
    pause: function () { player.state = 'paused'; applied.push('player.pause'); },
    resume: function () { player.state = 'playing'; applied.push('player.resume'); },
    stop: function () { player.state = 'idle'; player.session = null; applied.push('player.stop'); },
    seek: function (sec) { player.position = sec; applied.push('player.seek ' + sec); },
    session: function () { return player.session; },
    plan: function () { return player.plan; },
    source: function () { return player.source; },
    state: function () { return player.state; },
    position: function () { return player.position; },
    duration: function () { return player.duration; },
    buffered: function () { return player.buffered; }
  },
  subs: {
    tracks: [{ lang: 'ru', title: 'Russian' }, { lang: 'en', title: 'English' }],
    selected: function () { return this.tracks[0]; },
    select: function (t) { applied.push('subs.select ' + (t && t.lang)); },
    clear: function () { applied.push('subs.clear'); }
  },
  ui: { toast: function (text, level) { applied.push('toast ' + level + ': ' + text); } },
  store: {
    _s: { acceptRemote: true, audioLang: 'rus' },
    settings: function () { return this._s; },
    saveSettings: function (patch) { applied.push('saveSettings ' + JSON.stringify(patch)); },
    clientVersion: function () { return '0.4.2'; }
  },
  app: {
    currentView: function () { return 'player'; },
    key: function (code, ev) {
      applied.push('app.key ' + code + (ev && ev.synthetic ? ' synthetic' : '') +
        (ev && ev.longPress ? ' long' : ''));
      return true;
    },
    go: function (screen) { applied.push('app.go ' + screen); return true; },
    back: function () { applied.push('app.back'); return true; },
    replace: function (v) { applied.push('app.replace ' + v); },
    menuOpen: function () { return false; },
    onUiError: function (e, where) { applied.push('onUiError ' + where + ': ' + e.message); }
  },
  focus: { current: function () { return { __label: 'Дюна (2021)', __index: 3, __total: 20 }; } },
  vkbd: {
    _open: true,
    isOpen: function () { return this._open; },
    insert: function (t) { applied.push('vkbd.insert ' + t); },
    backspace: function (n) { applied.push('vkbd.backspace ' + n); }
  },
  err: function (e) { return e && e.message; },
  theme: { applyFromSettings: function () { applied.push('theme.apply'); } }
};

var sandbox = {
  window: { ORC: ORC }, console: console, Promise: Promise, JSON: JSON,
  Math: Math, Number: Number, String: String, Object: Object, Date: Date,
  setTimeout: function (fn, ms) { var h = { id: ++timerId }; timers.push([h, fn, ms]); delays.push(ms); return h; },
  clearTimeout: function (h) {
    for (var i = 0; i < timers.length; i += 1) {
      if (timers[i][0] === h) { timers.splice(i, 1); return; }
    }
  },
  setInterval: function (fn) { intervals.push(fn); return { id: ++timerId }; },
  clearInterval: function () { intervals.length = 0; }
};
sandbox.window.setTimeout = sandbox.setTimeout;
sandbox.window.clearTimeout = sandbox.clearTimeout;
sandbox.window.setInterval = sandbox.setInterval;
sandbox.window.clearInterval = sandbox.clearInterval;

vm.createContext(sandbox);
vm.runInContext(fs.readFileSync(MODULE, 'utf8'), sandbox, { filename: 'tvlink.js' });

var tl = ORC.tvlink;

/* ---- исполнение шагов: между раундами отдаём управление, чтобы микрозадачи
   (разбор ответа long-poll → выполнение команды) успели примениться ---- */
function tick() { return new Promise(function (r) { setTimeout(r, 1); }); }

function drainRound(round) {
  if (round >= 12) { return Promise.resolve(); }
  return tick().then(function () {
    var pending = timers.splice(0, timers.length);
    var fired = false;
    pending.forEach(function (t) { t[1](); fired = true; });
    intervals.forEach(function (fn) { if (fn) { fn(); fired = true; } });
    return tick().then(function () {
      if (!fired && timers.length === 0) { return; }
      return drainRound(round + 1);
    });
  });
}

function drain() { return drainRound(0); }

/* fireOnce — выполнить накопленные таймеры ОДИН раз и отдать микрозадачам
   управление. Нужно, когда ответ long-poll должен остаться «в полёте». */
function fireOnce() {
  var pending = timers.splice(0, timers.length);
  pending.forEach(function (t) { t[1](); });
  intervals.forEach(function (fn) { if (fn) { fn(); } });
  return tick();
}
function push(cmd) { seq += 1; cmd.seq = seq; cmds.push(cmd); }

function check(label, ok, extra) {
  console.log((ok ? '  ok   ' : '  FAIL ') + label + (extra ? ' → ' + extra : ''));
  if (!ok) { process.exitCode = 1; }
}

function seqRun(steps) {
  return steps.reduce(function (p, fn) { return p.then(fn); }, Promise.resolve());
}

/* ---- сценарии ---- */
  /* Полнота словаря: все 32 ключа из server-side appKeys должны доезжать до
     ORC.app.key с верным кодом Tizen, и все 17 действий — обрабатываться. */
  function fullVocabulary() {
    /* Предыдущий сценарий глушил канал — поднимаем заново. */
    ORC.store._s.acceptRemote = true;
    tl.start();
    var EXPECT = {
      left: 37, right: 39, up: 38, down: 40, enter: 13, 'return': 10009, menu: 18,
      exit: 10182, home: 10135, play: 415, pause: 19, stop: 413, rew: 412, ff: 417,
      red: 403, green: 404, yellow: 405, blue: 406, tools: 200, info: 457,
      chup: 427, chdown: 428
    };
    var EXPECT_ACTION = {
      play: 'player.start', pause: 'player.pause', resume: 'player.resume',
      stop: 'player.stop', seek: 'player.seek', open: 'app.go', back: 'app.back',
      toast: 'toast', reload: 'app.replace', report_state: 'POST /api/v1/tv/state',
      set_setting: 'saveSettings'
    };
    var names = Object.keys(EXPECT);
    var i;
    for (i = 0; i < 10; i += 1) { names.push(String(i)); EXPECT[String(i)] = 48 + i; }
    applied.length = 0;
    for (i = 0; i < names.length; i += 1) { push({ key: names[i] }); }
    return drain().then(function () {
      var bad = [];
      for (i = 0; i < names.length; i += 1) {
        var want = 'app.key ' + EXPECT[names[i]] + ' synthetic';
        if (applied.indexOf(want) < 0) { bad.push(names[i] + '→' + want); }
      }
      check('все ' + names.length + ' клавиш доходят до app.key с верным кодом',
        bad.length === 0, bad.join(', '));

      applied.length = 0;
      var actions = Object.keys(EXPECT_ACTION);
      var j;
      for (j = 0; j < actions.length; j += 1) {
        var args = {};
        if (actions[j] === 'play') { args.source = { type: 'file', id: 'f_v' }; }
        if (actions[j] === 'seek') { args.toSec = 5; }
        if (actions[j] === 'open') { args.screen = 'home'; }
        if (actions[j] === 'toast') { args.text = 'тест'; }
        if (actions[j] === 'set_setting') { args.patch = { quality: '720p' }; }
        push({ action: actions[j], args: args });
      }
      /* next/prev/track/volume/mute/enter проверены отдельными сценариями. */
      return drain().then(function () {
        var missed = [];
        for (j = 0; j < actions.length; j += 1) {
          var marker = EXPECT_ACTION[actions[j]];
          /* Маркер вида «POST /api/…» — обращение к API, иначе — вызов модуля приложения. */
          var seen = /^(POST|GET) /.test(marker)
            ? log.join('\n').indexOf(marker) >= 0
            : applied.join(' | ').indexOf(marker) >= 0;
          if (!seen) { missed.push(actions[j]); }
        }
        check('все ' + actions.length + ' действий обрабатываются', missed.length === 0,
          missed.join(','));
        var unknown = applied.filter(function (a) { return a.indexOf('Неизвестное действие') === 0; });
        check('неизвестных действий нет', unknown.length === 0, unknown.join(' | '));
        tl.stop();
      });
    });
  }

  function queueNav() {
    ORC.store._s.acceptRemote = true;
    tl.start();
    applied.length = 0;
    push({ action: 'play', args: { queue: [
      { type: 'file', id: 'f_1' }, { type: 'file', id: 'f_2' }, { type: 'file', id: 'f_3' }
    ] } });
    return drain().then(function () {
      var first = applied.filter(function (a) { return a.indexOf('player.start') === 0; });
      check('очередь: старт с первого источника',
        first.length === 1 && first[0].indexOf('f_1') >= 0, first.join(' | '));
      applied.length = 0;
      push({ action: 'next' });
      return drain().then(function () {
        var n = applied.filter(function (a) { return a.indexOf('player.start') === 0; });
        check('next → второй источник очереди',
          n.length === 1 && n[0].indexOf('f_2') >= 0, n.join(' | '));
        applied.length = 0;
        push({ action: 'next' });
        return drain().then(function () {
          var n2 = applied.filter(function (a) { return a.indexOf('player.start') === 0; });
          check('next ещё раз → третий (а не первый)',
            n2.length === 1 && n2[0].indexOf('f_3') >= 0, n2.join(' | '));
          applied.length = 0;
          push({ action: 'prev' });
          return drain().then(function () {
            var p = applied.filter(function (a) { return a.indexOf('player.start') === 0; });
            check('prev → второй (цикл работает)',
              p.length === 1 && p[0].indexOf('f_2') >= 0, p.join(' | '));
            applied.length = 0;
            push({ action: 'track', args: { kind: 'audio', idx: 3 } });
            return drain().then(function () {
              var a = applied.filter(function (x) { return x.indexOf('player.start') === 0; });
              check('track(audio) → перезапуск того же источника',
                a.length === 1 && a[0].indexOf('f_2') >= 0 && a[0].indexOf('audioTrack') >= 0,
                a.join(' | '));
              var warn = applied.filter(function (x) {
                return x.indexOf('toast warn') === 0 || x.indexOf('toast error') === 0;
              });
              check('track(audio) без ошибок', warn.length === 0, warn.join(' | '));
              tl.stop();
            });
          });
        });
      });
    });
  }
  function subsOff() {
    /* Предыдущий сценарий глушил канал — поднимаем заново. */
    ORC.store._s.acceptRemote = true;
    tl.start();
    applied.length = 0;
    push({ action: 'track', args: { kind: 'subs', idx: -1 } });
    return drain().then(function () {
      check('track(subs, -1) → subs.clear', applied.indexOf('subs.clear') >= 0,
        applied.join(' | '));
      var bad = applied.filter(function (a) { return a.indexOf('toast warn') === 0; });
      check('без предупреждения', bad.length === 0, bad.join(' | '));
      tl.stop();
    });
  }

  /* C12: дедупликация по seq. Сервер мог отдать команду, которую приложение
     уже выполнило (повтор после перезапуска/переполнения курсора); повторное
     применение — это двойное нажатие «play» или повторный seek. */
  function dedupBySeq() {
    ORC.store._s.acceptRemote = true;
    tl.start();
    var base = tl.stats().since;
    return drain().then(function () {
      applied.length = 0;
      queueResponses.push({ commands: [
        { seq: base + 1, key: 'left' }, { seq: base + 1, key: 'left' }, { seq: base + 2, key: 'right' }
      ], seq: base + 2, epoch: serverEpoch });
      return drain().then(function () {
        var keys = applied.filter(function (a) { return a.indexOf('app.key') === 0; });
        check('дубли seq не применяются дважды', keys.length === 2, keys.join(' | '));
        check('курсор дошёл до последней команды', tl.stats().since === base + 2,
          String(tl.stats().since));
        tl.stop();
      });
    });
  }

  /* C12: перезапуск orc — seq снова начинается с 1, клиентский курсор большой.
     Без epoch новые команды не доходили бы, пока счётчик не перегонит since. */
  function epochReset() {
    ORC.store._s.acceptRemote = true;
    tl.start();
    var base = tl.stats().since;
    return drain().then(function () {
      applied.length = 0;
      queueResponses.push({ commands: [{ seq: base + 5, key: 'up' }], seq: base + 5, epoch: 'epoch-A' });
      return drain().then(function () {
        check('курсор вырос до ' + (base + 5), tl.stats().since === base + 5, String(tl.stats().since));
        check('epoch сохранён', tl.stats().epoch === 'epoch-A', String(tl.stats().epoch));
        applied.length = 0;
        /* Сервер перезапустился: seq снова с 1, метка запуска другая. */
        serverEpoch = 'epoch-B';
        seq = 0;
        queueResponses.push({ commands: [{ seq: 1, key: 'down' }], seq: 1, epoch: 'epoch-B' });
        return drain().then(function () {
          var keys = applied.filter(function (a) { return a.indexOf('app.key') >= 0; });
          check('после смены epoch команда с seq=1 доставлена', keys.length === 1, keys.join(' | '));
          check('epoch обновлён и курсор сброшен',
            tl.stats().epoch === 'epoch-B' && tl.stats().since === 1,
            tl.stats().epoch + ' / ' + tl.stats().since);
          tl.stop();
        });
      });
    });
  }

  /* C12: ответ long-poll пришёл уже после stop() — команду применять нельзя:
     иначе выключенное «принимать команды с ПК» продолжало управлять ТВ. */
  function latePollAfterStop() {
    ORC.store._s.acceptRemote = true;
    postponed = true;
    tl.start();
    applied.length = 0;
    var base = tl.stats().since;
    return fireOnce().then(function () {
      check('long-poll висит', typeof pendingResolve === 'function');
      tl.stop();
      if (pendingResolve) {
        pendingResolve({ commands: [{ seq: base + 1, key: 'enter' }], seq: base + 1, epoch: serverEpoch });
      }
      pendingResolve = null;
      return tick().then(function () {
        var keys = applied.filter(function (a) { return a.indexOf('app.key') >= 0; });
        check('поздний ответ после stop() не применён', keys.length === 0, keys.join(' | '));
        check('курсор не сдвинут', tl.stats().since === base, String(tl.stats().since));
      });
    });
  }

  /* C12: выключение acceptRemote посреди long-poll — тот же эффект. */
  function latePollAfterDisable() {
    ORC.store._s.acceptRemote = true;
    postponed = true;
    tl.start();
    applied.length = 0;
    var base = tl.stats().since;
    return fireOnce().then(function () {
      ORC.store._s.acceptRemote = false;
      if (pendingResolve) {
        pendingResolve({ commands: [{ seq: base + 1, key: 'menu' }], seq: base + 1, epoch: serverEpoch });
      }
      pendingResolve = null;
      return tick().then(function () {
        var keys = applied.filter(function (a) { return a.indexOf('app.key') >= 0; });
        check('ответ после выключения acceptRemote не применён', keys.length === 0, keys.join(' | '));
        check('курсор не сдвинут', tl.stats().since === base, String(tl.stats().since));
        ORC.store._s.acceptRemote = true;
        tl.stop();
      });
    });
  }

var steps = [
  function startChannel() {
    tl.start();
    return drain().then(function () {
      check('старт публикует состояние', /POST \/api\/v1\/tv\/state/.test(log.join('\n')));
      check('старт опрашивает команды', /GET \/api\/v1\/tv\/commands\?since=0/.test(log.join('\n')));
      check('версия приложения в зеркале', lastState && lastState.app.version === '0.4.2',
        lastState && lastState.app.version);
      check('экран в зеркале', lastState && lastState.app.screen === 'player');
      check('фокус в зеркале',
        lastState && lastState.ui.focusLabel === 'Дюна (2021)' &&
        lastState.ui.listIndex === 3 && lastState.ui.listTotal === 20,
        JSON.stringify(lastState && lastState.ui));
      check('accepting=true', lastState && lastState.accepting === true);
      check('net.orcReachable=true после успеха', lastState && lastState.net.orcReachable === true);
      check('play=null когда idle', lastState && lastState.play === null);
    });
  },


  function keys() {
    applied.length = 0;
    push({ key: 'down' });
    push({ key: 'enter' });
    push({ key: '5' });
    push({ key: 'play', holdMs: 700 });
    return drain().then(function () {
      check('down → app.key(40)', applied.indexOf('app.key 40 synthetic') >= 0, applied.join(' | '));
      check('enter → app.key(13)', applied.indexOf('app.key 13 synthetic') >= 0);
      check('цифра 5 → app.key(53)', applied.indexOf('app.key 53 synthetic') >= 0);
      check('holdMs → longPress', applied.indexOf('app.key 415 synthetic long') >= 0);
      check('since сдвинулся', tl.stats().since === 4, String(tl.stats().since));
    });
  },

  function unknownKey() {
    applied.length = 0;
    push({ key: 'нет-такой' });
    return drain().then(function () {
      check('неизвестная клавиша тихо игнорируется', applied.length === 0, applied.join(' | '));
    });
  },

  function actions() {
    applied.length = 0;
    player.state = 'idle';
    push({ action: 'play', args: { source: { type: 'file', id: 'f_55' } } });
    push({ action: 'pause' });
    push({ action: 'seek', args: { toSec: 120 } });
    push({ action: 'open', args: { screen: 'settings' } });
    push({ action: 'track', args: { kind: 'subs', idx: 1 } });
    push({ action: 'toast', args: { text: 'привет' } });
    push({ action: 'set_setting', args: { patch: { quality: '1080p' } } });
    return drain().then(function () {
      check('play → player.start(file f_55)',
        applied.some(function (a) {
          return a.indexOf('player.start {"type":"file","id":"f_55"}') === 0;
        }));
      check('pause → player.pause', applied.indexOf('player.pause') >= 0);
      check('seek → player.seek(120)', applied.indexOf('player.seek 120') >= 0);
      check('open → app.go(settings)', applied.indexOf('app.go settings') >= 0);
      check('track(subs) → subs.select(en)', applied.indexOf('subs.select en') >= 0);
      check('set_setting → saveSettings + theme',
        applied.indexOf('saveSettings {"quality":"1080p"}') >= 0 && applied.indexOf('theme.apply') >= 0);
      check('зеркало показывает playing',
        !!lastState.play && lastState.play.active === true && lastState.play.state === 'paused');
      check('subsTracks в зеркале',
        !!lastState.play && lastState.play.subsTracks.length === 2 &&
        lastState.play.subsTracks[0].lang === 'ru');
      check('audioTracks в зеркале',
        !!lastState.play && lastState.play.audioTracks.length === 2 &&
        lastState.play.audioTracks[1].chosen === true &&
        lastState.play.audioTracks[1].codec === 'eac3',
        JSON.stringify(lastState.play && lastState.play.audioTracks));
    });
  },

  function text() {
    applied.length = 0;
    push({ text: 'Дюна' });
    push({ text: '\b' });
    return drain().then(function () {
      check('text → vkbd.insert', applied.indexOf('vkbd.insert Дюна') >= 0, applied.join(' | '));
      check("'\\b' → vkbd.backspace(1)", applied.indexOf('vkbd.backspace 1') >= 0);
    });
  },

  function queueNav() {
    applied.length = 0;
    player.state = 'playing';
    push({ action: 'play', args: { source: { type: 'file', id: 'f_1' }, queue: [
      { type: 'file', id: 'f_1' }, { type: 'file', id: 'f_2' }, { type: 'file', id: 'f_3' }
    ] } });
    return drain().then(function () {
      push({ action: 'next' });
      return drain();
    }).then(function () {
      check('next листает очередь',
        applied.some(function (a) {
          return a.indexOf('player.start {"type":"file","id":"f_2"}') === 0;
        }), applied.join(' | '));
      push({ action: 'prev' });
      return drain();
    }).then(function () {
      check('prev листает очередь', applied.some(function (a) {
        return a.indexOf('player.start {"type":"file","id":"f_1"}') === 0;
      }));
      applied.length = 0;
      push({ action: 'play', args: { queue: [
        { type: 'file', id: 'f_7' }, { type: 'file', id: 'f_8' }
      ] } });
      return drain();
    }).then(function () {
      check('очередь без источника → старт с первого',
        applied.some(function (a) {
          return a.indexOf('player.start {"type":"file","id":"f_7"}') === 0;
        }), applied.join(' | '));
      check('очередь запомнена', tl.stats().queue === 2, String(tl.stats().queue));
    });
  },

  function networkOutage() {
    net.down = true;
    log.length = 0;
    delays.length = 0;
    return drain().then(function () {
      var pollDelays = delays.filter(function (d) { return d !== 0; });
      check('обрыв → пауза 1 c, потом 2 c',
        pollDelays[0] === 1000 && pollDelays[1] === 2000, pollDelays.slice(0, 4).join(','));
      check('пауза растёт до потолка 20 c', pollDelays.indexOf(20000) >= 0,
        pollDelays.slice(0, 8).join(','));
      check('обрыв не авария: канал running',
        tl.stats().running === true && tl.stats().fails > 1, JSON.stringify(tl.stats()));
      net.down = false;
      return drain();
    }).then(function () {
      check('связь вернулась → fails сброшен', tl.stats().fails === 0);
    });
  },

  function acceptOff() {
    ORC.store._s.acceptRemote = false;
    log.length = 0;
    return drain().then(function () {
      check('выключен приём → GET команд не идёт',
        !/GET \/api\/v1\/tv\/commands/.test(log.join('\n')));
      tl.sendState(true);
      return drain();
    }).then(function () {
      check('выключен приём → состояние всё равно уходит',
        /POST \/api\/v1\/tv\/state/.test(log.join('\n')));
      check('accepting=false в зеркале', lastState.accepting === false);
    });
  },

  function stopChannel() {
    ORC.store._s.acceptRemote = true;
    tl.stop();
    log.length = 0;
    return drain().then(function () {
      check('stop → ни одного запроса', log.length === 0, log.join(' | '));
      check('stop → running=false', tl.stats().running === false);
    });
  },

  function survivesException() {
    tl.start();
    return drain().then(function () {
      applied.length = 0;
      var realStart = ORC.player.start;
      ORC.player.start = function () { throw new Error('сломано'); };
      push({ action: 'play', args: { source: { type: 'file', id: 'f_9' } } });
      return drain().then(function () {
        ORC.player.start = realStart;
        check('исключение перехвачено',
          applied.some(function (a) { return a.indexOf('onUiError') === 0; }), applied.join(' | '));
        log.length = 0;
        return drain();
      }).then(function () {
        check('канал жив после исключения',
          /GET \/api\/v1\/tv\/commands/.test(log.join('\n')));
        tl.stop();
      });
    });
  },

  function queueNavStep() { return queueNav(); },

  function subsOffStep() { return subsOff(); },

  function fullVocabularyStep() { return fullVocabulary(); },

  function dedupBySeqStep() { return dedupBySeq(); },

  function epochResetStep() { return epochReset(); },

  function latePollAfterStopStep() { return latePollAfterStop(); },

  function latePollAfterDisableStep() { return latePollAfterDisable(); },

  /* #20 + C21: очередь многофайловой раздачи (один hash, разные fileId) и пауза на мгновенном пустом ответе. */
  function torrentMultiFileQueueAndEmptyPollPauseStep() {
    ORC.store._s.acceptRemote = true;
    seq = tl.stats().since;
    tl.start();
    applied.length = 0;
    push({
      action: 'play',
      args: {
        source: { type: 'torrent', hash: 'season_hash', fileId: 1 },
        queue: [
          { type: 'torrent', hash: 'season_hash', fileId: 1 },
          { type: 'torrent', hash: 'season_hash', fileId: 2 },
          { type: 'torrent', hash: 'season_hash', fileId: 3 }
        ]
      }
    });
    return drain().then(function () {
      applied.length = 0;
      push({ action: 'next' });
      return drain();
    }).then(function () {
      var n1 = applied.filter(function (a) { return a.indexOf('player.start') === 0; });
      check('многофайловая раздача: next с fileId=1 переключает на fileId=2 (#20)',
        n1.length === 1 && n1[0].indexOf('"fileId":2') >= 0, n1.join(' | '));
      applied.length = 0;
      push({ action: 'next' });
      return drain();
    }).then(function () {
      var n2 = applied.filter(function (a) { return a.indexOf('player.start') === 0; });
      check('многофайловая раздача: второй next переключает на fileId=3 (#20)',
        n2.length === 1 && n2[0].indexOf('"fileId":3') >= 0, n2.join(' | '));
      applied.length = 0;
      push({ action: 'prev' });
      return drain();
    }).then(function () {
      var p1 = applied.filter(function (a) { return a.indexOf('player.start') === 0; });
      check('многофайловая раздача: prev возвращает на fileId=2 (#20)',
        p1.length === 1 && p1[0].indexOf('"fileId":2') >= 0, p1.join(' | '));
      check('мгновенный пустой ответ long-poll ставит защитную паузу > 0 мс (C21)',
        delays.some(function (d) { return d > 0 && d < 1000; }),
        delays.slice(-6).join(','));
      tl.stop();
    });
  }
];

console.log('модуль: ' + Object.keys(tl).join(','));
seqRun(steps).then(function () {
  console.log(process.exitCode ? '\nЕСТЬ ПАДЕНИЯ' : '\nВсе проверки пройдены (' + steps.length +
    ' сценариев)');
});
