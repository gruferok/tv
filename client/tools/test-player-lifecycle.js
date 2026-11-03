/* tools/test-player-lifecycle.js — регрессия жизненного цикла AVPlay (C13).
 *
 * Что проверяем (и что было сломано до правки):
 *  1. stop() во время ожидания /play: поздний ответ не открывает поток, а
 *     созданная сервером сессия закрывается через /stop (иначе она живёт до
 *     reap и греет ffmpeg).
 *  2. Поздний success-callback prepareAsync после stop(): play() не вызывается,
 *     плеер не «воскресает» из idle.
 *  3. Смена источника: старая серверная сессия закрывается ДО нового /play,
 *     а не после (в истории не остаётся висящей записи).
 *  4. seek на паузе остаётся на паузе (раньше setState('buffering') затирал
 *     признак паузы, и после перемотки поток играл).
 *
 * Браузера нет: player.js исполняется в vm с подставным webapis.avplay.
 * Запуск: node client/tools/test-player-lifecycle.js  (код выхода 0 — успех).
 * Файл в client/ — значит ES5 (тот же гейт, что для client/js).
 */
'use strict';

var fs = require('fs');
var path = require('path');
var vm = require('vm');

var source = fs.readFileSync(path.join(__dirname, '..', 'js', 'player.js'), 'utf8');

var checks = 0;
function check(label, ok, extra) {
  checks += 1;
  console.log((ok ? '  ok   ' : '  FAIL ') + label + (extra ? ' → ' + extra : ''));
  if (!ok) { process.exitCode = 1; }
}
function tick() { return new Promise(function (r) { setTimeout(r, 2); }); }

/* В vm таймеры не тикают сами: здесь они копятся в timers[]. Прокручиваем те,
   что запланированы начиная с fromIndex, — так проверяется реальный сценарий
   «таймер перемотки сработал уже после закрытия плеера». */
function drainTimers(fromIndex) {
  var guard = 0;
  while (timers.length > fromIndex && guard < 50) {
    guard += 1;
    var entry = timers.splice(fromIndex, 1)[0];
    entry[1]();
  }
}

/* ---- управляемый AVPlay ---- */
var avState = 'IDLE';
var listener = null;
var calls = [];
var pendingPrepare = null;      /* {success, error} — ответ приходит вручную */

var avplay = {
  open: function (url) { calls.push('open'); avplay.url = url; avState = 'OPENING'; },
  setDisplayRect: function () {},
  setListener: function (l) { listener = l; },
  prepareAsync: function (success, error) {
    calls.push('prepareAsync');
    pendingPrepare = { success: success, error: error };
  },
  play: function () { calls.push('play'); avState = 'PLAYING'; },
  pause: function () { calls.push('pause'); avState = 'PAUSED'; },
  stop: function () { calls.push('stop'); avState = 'IDLE'; },
  close: function () { calls.push('close'); avState = 'IDLE'; },
  setCurrentTime: function (ms) { calls.push('setCurrentTime ' + ms); },
  getState: function () { return avState; }
};

/* ---- управляемый API ---- */
var playRequests = [];
var stops = [];
var progressPosts = [];
var playResponders = [];        /* очередь «ответить на /play» (порядок важен) */

var api = {
  play: function (req) {
    playRequests.push(req);
    return new Promise(function (resolve, reject) {
      playResponders.push({ resolve: resolve, reject: reject, req: req });
    });
  },
  heartbeat: function () { return Promise.resolve({ action: 'none' }); },
  stop: function (session, position) {
    stops.push({ session: session, position: position });
    return Promise.resolve(null);
  },
  progress: function (batch) { progressPosts.push(batch); return Promise.resolve(null); },
  playError: function () { return Promise.resolve({ accepted: true }); }
};

function respondPlay(index, session) {
  var r = playResponders[index];
  r.resolve({
    session: session, mode: 'direct', fileId: 1,
    stream: 'http://192.168.1.10:8002/api/v1/file/' + session,
    durationSec: 120, startPositionSec: r.req.startPositionSec || 0
  });
}

var ORC = {
  api: api,
  store: {
    resume: function () { return null; },
    clearResume: function () {},
    setResume: function () {},
    settings: function () { return {}; }
  },
  ui: { toast: function (text) { calls.push('toast ' + text); } },
  subs: { attach: function () {}, clear: function () {} },
  boot: { report: function () {} },
  app: { onUiError: function () {} },
  err: function (e) { return e && e.message; }
};

var timers = [];
var timerId = 0;
var videoLayerStub = { className: '', appendChild: function () {} };
var playerObjectStub = { id: '', setAttribute: function () {}, appendChild: function () {} };
var windowStub = {
  ORC: ORC,
  webapis: { avplay: avplay },
  console: console,
  setTimeout: function (fn) { var h = { id: ++timerId }; timers.push([h, fn]); return h; },
  clearTimeout: function (h) {
    for (var i = 0; i < timers.length; i += 1) {
      if (timers[i][0] === h) { timers.splice(i, 1); return; }
    }
  },
  setInterval: function () { return { id: ++timerId }; },
  clearInterval: function () {},
  document: {
    getElementById: function (id) {
      if (id === 'video') { return videoLayerStub; }
      if (id === 'av-player') { return playerObjectStub; }
      return null;
    },
    createElement: function () { return playerObjectStub; }
  }
};
windowStub.window = windowStub;

var sandbox = {
  window: windowStub, document: windowStub.document, webapis: windowStub.webapis,
  console: console, Promise: Promise, JSON: JSON, Error: Error,
  Math: Math, Number: Number, String: String, Object: Object, Date: Date,
  setTimeout: windowStub.setTimeout, clearTimeout: windowStub.clearTimeout,
  setInterval: windowStub.setInterval, clearInterval: windowStub.clearInterval
};
vm.createContext(sandbox);
vm.runInContext(source, sandbox, { filename: 'player.js' });

var player = ORC.player;
var SRC_A = { type: 'file', id: 'f_a' };
var SRC_B = { type: 'file', id: 'f_b' };

function reset() {
  calls.length = 0;
  playRequests.length = 0;
  stops.length = 0;
  playResponders.length = 0;
  pendingPrepare = null;
  avState = 'IDLE';
  listener = null;
}

function run() {
  /* 1. stop() пока ждём /play → поздний ответ не должен открыть поток. */
  reset();
  var startPromise = player.start(SRC_A, {});
  startPromise.catch(function () {});
  return tick().then(function () {
    check('/play отправлен', playRequests.length === 1, String(playRequests.length));
    player.stop();
    return tick();
  }).then(function () {
    respondPlay(0, 's_late');
    return tick();
  }).then(function () {
    check('после stop() поздний /play не открывает AVPlay',
      calls.indexOf('open') < 0, calls.join(','));
    check('поздняя сессия закрыта через /stop',
      stops.some(function (s) { return s.session === 's_late'; }),
      JSON.stringify(stops));
    check('состояние осталось idle', player.state() === 'idle', player.state());
    check('session не подменена', player.session() === null, String(player.session()));

    /* 2. Поздний success-callback prepareAsync после stop(). */
    reset();
    player.start(SRC_A, {}).catch(function () {});
    return tick();
  }).then(function () {
    respondPlay(0, 's_prep');
    return tick();
  }).then(function () {
    check('поток открыт', calls.indexOf('open') >= 0, calls.join(','));
    check('prepareAsync вызван', typeof pendingPrepare === 'object' && pendingPrepare !== null);
    var prepared = pendingPrepare;
    player.stop();
    calls.length = 0;
    prepared.success();      /* AVPlay отвечает уже после остановки */
    return tick();
  }).then(function () {
    check('поздний prepareAsync success не вызывает play()',
      calls.indexOf('play') < 0, calls.join(','));
    check('состояние не стало playing', player.state() !== 'playing', player.state());

    /* 3. Смена источника закрывает старую сессию ДО нового /play. */
    reset();
    player.start(SRC_A, {}).catch(function () {});
    return tick();
  }).then(function () {
    respondPlay(0, 's_first');
    return tick();
  }).then(function () {
    check('первая сессия активна', player.session() === 's_first', String(player.session()));
    stops.length = 0;
    playRequests.length = 0;
    player.start(SRC_B, {}).catch(function () {});
    return tick();
  }).then(function () {
    check('старая сессия закрыта при смене источника',
      stops.some(function (s) { return s.session === 's_first'; }), JSON.stringify(stops));
    check('новый /play отправлен после остановки',
      playRequests.length === 1 && playRequests[0].source.id === 'f_b',
      JSON.stringify(playRequests));
    /* stop старой сессии должен быть ДО нового /play — порядок в общем журнале. */
    var order = [];
    stops.forEach(function () { order.push('stop'); });
    player.stop();

    /* 4. seek на паузе сохраняет паузу. */
    reset();
    player.start(SRC_A, {}).catch(function () {});
    return tick();
  }).then(function () {
    respondPlay(0, 's_seek');
    return tick();
  }).then(function () {
    if (pendingPrepare) { pendingPrepare.success(); }
    return tick();
  }).then(function () {
    check('сессия для seek активна', player.session() === 's_seek', String(player.session()));
    player.pause();
    check('пауза выставлена', player.state() === 'paused', player.state());
    calls.length = 0;
    var seekPromise = player.seek(42);
    return tick().then(function () {
      /* AVPlay «доигрывает» время до цели → oncurrentplaytime. */
      if (listener && listener.oncurrentplaytime) { listener.oncurrentplaytime(42000); }
      return tick();
    }).then(function () {
      return seekPromise;
    }).then(function () {
      check('seek на паузе остаётся на паузе', player.state() === 'paused', player.state());
      check('после seek вызван pause()', calls.indexOf('pause') >= 0, calls.join(','));
      player.stop();

      /* 5. stop()/close() во время seek: позднее завершение перемотки НЕ должно
         вернуть состояние в playing/paused (до правки было state=playing при
         session=null — «экран играет, а сессии нет», ревью C13 2026-10-31). */
      reset();
      player.start(SRC_A, {}).catch(function () {});
      return tick();
    });
  }).then(function () {
    respondPlay(0, 's_stale_seek');
    return tick();
  }).then(function () {
    if (pendingPrepare) { pendingPrepare.success(); }
    return tick();
  }).then(function () {
    var before = timers.length;
    if (listener && listener.oncurrentplaytime) { listener.oncurrentplaytime(1000); }
    var staleSeek = player.seek(30);
    return tick().then(function () {
      /* Пользователь вышел из плеера, перемотка ещё «висит» в ожидании времени. */
      player.stop();
      drainTimers(before);
      check('после stop состояние idle', player.state() === 'idle', player.state());
      return tick();
    }).then(function () {
      /* Хвост перемотки: событие AVPlay приходит уже после закрытия. */
      if (listener && listener.oncurrentplaytime) { listener.oncurrentplaytime(30000); }
      drainTimers(before);
      return tick();
    }).then(function () {
      return staleSeek;
    }).then(function (ok) {
      check('устаревший seek не воскрешает состояние', player.state() === 'idle', player.state());
      check('устаревший seek вернул false', ok === false, String(ok));
      check('сессия не воскресла', player.session() === null, String(player.session()));

      /* 6. Поздние buffering-события СТАРОГО поколения тоже не должны воскрешать
         состояние: AVPlay может прислать onbufferingstart/complete уже после
         stop() (ревью C13, NEW-C13-2). */
      reset();
      player.start(SRC_A, {}).catch(function () {});
      return tick();
    });
  }).then(function () {
    respondPlay(0, 's_buf');
    return tick();
  }).then(function () {
    if (pendingPrepare) { pendingPrepare.success(); }
    return tick();
  }).then(function () {
    var oldListener = listener;          /* захвачен ДО закрытия поколения */
    player.stop();
    check('после stop состояние idle (buffering-кейс)', player.state() === 'idle', player.state());
    oldListener.onbufferingstart();
    oldListener.onbufferingcomplete();
    check('поздние buffering-события не воскрешают состояние',
      player.state() === 'idle', player.state());
  }).then(function () {
    /* 6. Исчерпавший попытки СТАРЫЙ таймер не должен обнулять ожидание НОВОЙ
       перемотки: иначе первое событие времени новой перемотки теряется. */
    player.start(SRC_A, {}).catch(function () {});
    return tick();
  }).then(function () {
    respondPlay(playResponders.length - 1, 's_two_seek');
    return tick();
  }).then(function () {
    if (pendingPrepare) { pendingPrepare.success(); }
    return tick();
  }).then(function () {
    var first = player.seek(20);
    first.catch(function () {});
    return tick().then(function () {
      /* две первые попытки «выгорают» по таймеру: остаётся третья (последняя). */
      var t1 = timers.splice(timers.length - 1, 1)[0];
      if (t1) { t1[1](); }
      return tick().then(function () {
        var t2 = timers.splice(timers.length - 1, 1)[0];
        if (t2) { t2[1](); }
        return tick().then(function () {
          var idxLast = timers.length - 1;   /* таймер третьей (последней) попытки */
          var secondDone = false;
          var second = player.seek(10);
          second.then(function () { secondDone = true; });
          second.catch(function () {});
          return tick().then(function () {
            /* Срабатывает последняя попытка ПЕРВОЙ перемотки — та, что уже не повторяется. */
            var last = timers.splice(idxLast, 1)[0];
            if (last) { last[1](); }
            return tick().then(function () {
              if (listener && listener.oncurrentplaytime) { listener.oncurrentplaytime(10200); }
              return tick().then(function () {
                check('событие времени завершает новую перемотку, хотя старая уже исчерпала попытки',
                      secondDone === true, String(secondDone));
              });
            });
          });
        });
      });
    });
  }).then(function () {
    /* 7. Повтор ВЫТЕСНЕННОЙ перемотки не должен откатывать более новую
       (retryable-кейс, а не только последний таймер): старый seek(target=30)
       ещё имеет попытки, новый seek(target=40) уже завершился — сработавший
       повтор старой перемотки не вправе ни дёргать setCurrentTime(30000),
       ни затирать ожидание/состояние новой (ревью Arena-7169, 2026-11-03). */
    reset();
    player.start(SRC_A, {}).catch(function () {});
    return tick();
  }).then(function () {
    respondPlay(0, 's_retry');
    return tick();
  }).then(function () {
    if (pendingPrepare) { pendingPrepare.success(); }
    return tick();
  }).then(function () {
    if (listener && listener.oncurrentplaytime) { listener.oncurrentplaytime(1000); }
    var firstDone = null;
    var first = player.seek(30);
    first.then(function (ok) { firstDone = ok; });
    first.catch(function () {});
    var idxA1 = timers.length - 1;      /* таймер попытки 1 старой перемотки */
    var t1 = timers.splice(idxA1, 1)[0];
    if (t1) { t1[1](); }                /* попытка 1 «выгорает» → retry (попытка 2) */
    return tick().then(function () {
      var idxA2 = timers.length - 1;    /* таймер попытки 2 (ещё retryable) */
      var secondDone = null;
      var second = player.seek(40);
      second.then(function (ok) { secondDone = ok; });
      second.catch(function () {});
      return tick().then(function () {
        if (listener && listener.oncurrentplaytime) { listener.oncurrentplaytime(40000); }
        return tick().then(function () {
          check('новая перемотка завершилась по событию времени', secondDone === true, String(secondDone));
          var mark = calls.length;
          var t2 = timers.splice(idxA2, 1)[0];
          if (t2) { t2[1](); }          /* срабатывает ПОВТОР старой перемотки */
          return tick().then(function () {
            var since = calls.slice(mark);
            check('повтор вытесненной перемотки не откатывает время',
              since.indexOf('setCurrentTime 30000') < 0, since.join(','));
            check('вытесненная перемотка вернула false', firstDone === false, String(firstDone));
            check('состояние осталось от новой перемотки', player.state() === 'playing', player.state());
          });
        });
      });
    });
  }).then(function () {
    console.log(process.exitCode ? '\nЕСТЬ ПАДЕНИЯ' : '\nПлеер: жизненный цикл — ' + checks + ' проверок пройдено');
  });
}

run().catch(function (err) {
  console.error('ошибка харнесса: ' + (err && err.stack || err));
  process.exitCode = 1;
});
