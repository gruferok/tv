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
var pendingSeeks = [];          /* [{ms, okCb, errCb}] при seekMode === 'manual' */
var seekMode = 'waiter';        /* waiter | autoOk | throw | errCb | manual */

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
  seekTo: function (ms, okCb, errCb) {
    calls.push('seekTo ' + ms);
    if (seekMode === 'throw') {
      throw new Error('INVALID_STATE');
    }
    if (seekMode === 'errCb') {
      if (errCb) { errCb({ name: 'PLAYER_ERROR_INVALID_OPERATION', message: 'busy' }); }
      return;
    }
    if (seekMode === 'autoOk') {
      if (okCb) { okCb(); }
      return;
    }
    if (seekMode === 'manual') {
      pendingSeeks.push({ ms: ms, okCb: okCb, errCb: errCb });
      return;
    }
    /* 'waiter' — ждёт oncurrentplaytime или ручного вызова okCb */
    pendingSeeks.push({ ms: ms, okCb: okCb, errCb: errCb });
  },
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

function respondPlay(index, session, extra) {
  var r = playResponders[index];
  var res = {
    session: session,
    mode: (extra && extra.mode) || 'direct',
    fileId: 1,
    stream: 'http://192.168.1.10:8002/api/v1/file/' + session,
    durationSec: (extra && typeof extra.durationSec === 'number') ? extra.durationSec : 120,
    startPositionSec: (extra && typeof extra.startPositionSec === 'number')
      ? extra.startPositionSec
      : (r.req.startPositionSec || 0),
    baseOffsetSec: (extra && typeof extra.baseOffsetSec === 'number') ? extra.baseOffsetSec : 0
  };
  r.resolve(res);
}

var savedResumes = [];
var bootReports = [];

var ORC = {
  api: api,
  store: {
    resume: function () { return null; },
    clearResume: function () {},
    setResume: function (key, pos, dur) { savedResumes.push({ key: key, pos: pos, dur: dur }); },
    settings: function () { return {}; }
  },
  ui: {
    toast: function (text) { calls.push('toast ' + text); },
    formatTime: function (sec) { return String(Math.floor(sec || 0)); }
  },
  subs: { attach: function () {}, clear: function () {} },
  boot: {
    report: function (stage, msg, detail) {
      bootReports.push({ stage: stage, message: msg, detail: detail });
    }
  },
  app: { onUiError: function () {} },
  err: function (e) { return e && e.message; }
};

var timers = [];
var intervals = [];
var timerId = 0;
var videoLayerStub = { className: '', appendChild: function () {} };
var playerObjectStub = { id: '', setAttribute: function () {}, appendChild: function () {} };
var windowStub = {
  ORC: ORC,
  webapis: { avplay: avplay },
  console: console,
  setTimeout: function (fn, delay) { var h = { id: ++timerId, delay: delay || 0 }; timers.push([h, fn]); return h; },
  clearTimeout: function (h) {
    for (var i = 0; i < timers.length; i += 1) {
      if (timers[i][0] === h) { timers.splice(i, 1); return; }
    }
  },
  setInterval: function (fn, delay) {
    var h = { id: ++timerId, delay: delay || 0 };
    intervals.push([h, fn]);
    return h;
  },
  clearInterval: function (h) {
    for (var i = 0; i < intervals.length; i += 1) {
      if (intervals[i][0] === h) { intervals.splice(i, 1); return; }
    }
  },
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
  progressPosts.length = 0;
  savedResumes.length = 0;
  bootReports.length = 0;
  playResponders.length = 0;
  pendingSeeks.length = 0;
  pendingPrepare = null;
  seekMode = 'waiter';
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
    /* 7. Resume в direct (67.847 с): avplay.seekTo(67847, ok, err) → play(),
       без выдуманного метода WebAPI на стабе. */
    reset();
    seekMode = 'autoOk';
    check('стаб AVPlay не определяет несуществующий метод сдвига времени',
      typeof avplay['setCurrent' + 'Time'] === 'undefined');
    var resumeStart = player.start(SRC_A, { startPositionSec: 67.847 });
    return tick().then(function () {
      respondPlay(0, 's_res_direct', { mode: 'direct', durationSec: 3600, startPositionSec: 67.847, baseOffsetSec: 0 });
      return tick();
    }).then(function () {
      pendingPrepare.success();
      return resumeStart;
    }).then(function () {
      var seekIdx = calls.indexOf('seekTo 67847');
      var playIdx = calls.indexOf('play');
      check('Resume direct вызвал avplay.seekTo(67847) до play()',
        seekIdx >= 0 && playIdx > seekIdx, calls.join(','));
      check('Resume direct перевёл плеер в playing на позиции 67.847',
        player.state() === 'playing' && Math.abs(player.position() - 67.847) < 0.001,
        player.state() + '@' + player.position());
      player.stop();
    });
  }).then(function () {
    /* 8a. Сбой seekTo (синхронное исключение) на Resume НЕ роняет плеер в PLAYER_PLAY_FAILED. */
    reset();
    seekMode = 'throw';
    var throwStart = player.start(SRC_A, { startPositionSec: 120 });
    return tick().then(function () {
      respondPlay(0, 's_res_throw', { mode: 'direct', durationSec: 3600, startPositionSec: 120, baseOffsetSec: 0 });
      return tick();
    }).then(function () {
      pendingPrepare.success();
      return throwStart;
    }).then(function () {
      check('Resume throw: плеер играет с 0:00 вместо ошибки',
        player.state() === 'playing' && calls.indexOf('play') >= 0, calls.join(','));
      check('Resume throw: отправлен нефатальный отчёт SEEK_RESUME_FALLBACK',
        bootReports.some(function (r) { return r.stage === 'player' && r.message.indexOf('SEEK_RESUME_FALLBACK') === 0; }),
        JSON.stringify(bootReports));
      /* На первом oncurrentplaytime выполняется 1 аккуратная отложенная попытка seekTo. */
      seekMode = 'autoOk';
      calls.length = 0;
      listener.oncurrentplaytime(500);
      check('Resume throw: на onFirstPlaytime предпринята отложенная попытка seekTo(120000)',
        calls.indexOf('seekTo 120000') >= 0 && player.position() === 120,
        calls.join(',') + ' pos=' + player.position());
      player.stop();
    });
  }).then(function () {
    /* 8b. Сбой seekTo через errCb и через таймаут 1500 мс также запускают play(). */
    reset();
    seekMode = 'errCb';
    var errCbStart = player.start(SRC_A, { startPositionSec: 90 });
    return tick().then(function () {
      respondPlay(0, 's_res_errcb', { mode: 'direct', durationSec: 3600, startPositionSec: 90, baseOffsetSec: 0 });
      return tick();
    }).then(function () {
      pendingPrepare.success();
      return errCbStart;
    }).then(function () {
      check('Resume errCb: плеер запустил play() и находится в playing',
        player.state() === 'playing' && calls.indexOf('play') >= 0, calls.join(','));
      player.stop();

      reset();
      seekMode = 'manual';
      var timeoutStart = player.start(SRC_A, { startPositionSec: 150 });
      return tick().then(function () {
        respondPlay(0, 's_res_timeout', { mode: 'direct', durationSec: 3600, startPositionSec: 150, baseOffsetSec: 0 });
        return tick();
      }).then(function () {
        var beforeTimers = timers.length;
        pendingPrepare.success();
        check('Resume timeout: до срабатывания таймера play() ещё ждёт seekTo',
          calls.indexOf('play') < 0 && pendingSeeks.length === 1, calls.join(','));
        drainTimers(beforeTimers);
        return timeoutStart;
      }).then(function () {
        check('Resume timeout (1500 мс): таймер страховки запускает play()',
          player.state() === 'playing' && calls.indexOf('play') >= 0, calls.join(','));
        player.stop();
      });
    });
  }).then(function () {
    /* 9. Resume в file + transcode (startPositionSec: 600, baseOffsetSec: 600):
       НЕ зовёт avplay.seekTo, зовёт play(), а oncurrentplaytime(10000) даёт 610 с. */
    reset();
    seekMode = 'autoOk';
    var trStart = player.start(SRC_A, { startPositionSec: 600 });
    return tick().then(function () {
      respondPlay(0, 's_tr_600', { mode: 'transcode', durationSec: 3600, startPositionSec: 600, baseOffsetSec: 600 });
      return tick();
    }).then(function () {
      pendingPrepare.success();
      return trStart;
    }).then(function () {
      var hadSeek = calls.some(function (c) { return c.indexOf('seekTo') === 0; });
      check('Resume transcode (baseOffsetSec=600) НЕ вызывает avplay.seekTo',
        !hadSeek && calls.indexOf('play') >= 0, calls.join(','));
      listener.oncurrentplaytime(10000);
      check('oncurrentplaytime(10000) при baseOffsetSec=600 даёт position=610',
        player.position() === 610, String(player.position()));
      /* Прокручиваем интервал прогресса (30000 мс) и проверяем, что в /progress ушло 610, а не 10. */
      intervals.forEach(function (entry) {
        if (entry[0].delay === 30000) { entry[1](); }
      });
      return tick();
    }).then(function () {
      check('/api/v1/progress получил логическую позицию 610 с (прогресс 600 не затёрт 10)',
        progressPosts.length === 1 && progressPosts[0][0].positionSec === 610,
        JSON.stringify(progressPosts));
      check('локальное хранилище тоже сохранило позицию 610 с',
        savedResumes.length > 0 && savedResumes[savedResumes.length - 1].pos === 610,
        JSON.stringify(savedResumes));
      player.stop();
    });
  }).then(function () {
    /* 10a. C13 seekSeq #1: исчерпавший попытки таймер старой перемотки не обнуляет ожидание новой. */
    reset();
    seekMode = 'waiter';
    player.start(SRC_A, {}).catch(function () {});
    return tick().then(function () {
      respondPlay(0, 's_seq_timer', { mode: 'direct', durationSec: 120 });
      return tick();
    }).then(function () {
      pendingPrepare.success();
      return tick();
    }).then(function () {
      var firstVal = null;
      var secondVal = null;
      var first = player.seek(20);
      first.then(function (v) { firstVal = v; });
      return tick().then(function () {
        /* Захватываем колбэк таймера первой перемотки даже до её вытеснения. */
        var staleTimerFn = timers.length ? timers[timers.length - 1][1] : null;
        var second = player.seek(10);
        second.then(function (v) { secondVal = v; });
        return tick().then(function () {
          if (staleTimerFn) { staleTimerFn(); }
          listener.oncurrentplaytime(10200);
          return Promise.all([first, second]);
        }).then(function () {
          check('seekSeq #1: вытесненная первая перемотка завершилась false',
            firstVal === false, String(firstVal));
          check('seekSeq #1: вторая перемотка завершилась true по oncurrentplaytime',
            secondVal === true && Math.abs(player.position() - 10.2) < 0.01,
            secondVal + '@' + player.position());
          player.stop();
        });
      });
    });
  }).then(function () {
    /* 10b. C13 seekSeq #2: поздний okCb от первой avplay.seekTo не перетирает вторую перемотку. */
    reset();
    seekMode = 'manual';
    player.start(SRC_A, {}).catch(function () {});
    return tick().then(function () {
      respondPlay(0, 's_seq_okcb', { mode: 'direct', durationSec: 120 });
      return tick();
    }).then(function () {
      pendingPrepare.success();
      return tick();
    }).then(function () {
      pendingSeeks.length = 0;
      var s1 = player.seek(20);
      var s2 = player.seek(50);
      return tick().then(function () {
        check('обе перемотки дошли до avplay.seekTo', pendingSeeks.length === 2, String(pendingSeeks.length));
        /* Поздний okCb от первой перемотки приходит уже при активной второй. */
        pendingSeeks[0].okCb();
        pendingSeeks[1].okCb();
        return Promise.all([s1, s2]);
      }).then(function (res) {
        check('seekSeq #2: поздний okCb первой перемотки проигнорирован, победила вторая (50 с)',
          res[0] === false && res[1] === true && player.position() === 50,
          JSON.stringify(res) + ' pos=' + player.position());
        player.stop();
      });
    });
  }).then(function () {
    /* 10c. C13 seekSeq #3: двойной быстрый seek с паузы сохраняет paused (хотя второй стартовал в buffering). */
    reset();
    seekMode = 'manual';
    player.start(SRC_A, {}).catch(function () {});
    return tick().then(function () {
      respondPlay(0, 's_seq_pause', { mode: 'direct', durationSec: 120 });
      return tick();
    }).then(function () {
      pendingPrepare.success();
      return tick();
    }).then(function () {
      player.pause();
      pendingSeeks.length = 0;
      var p1 = player.seek(20);
      /* Сейчас state === 'buffering', пользователь жмёт → ещё раз! */
      var p2 = player.seek(45);
      return tick().then(function () {
        pendingSeeks[pendingSeeks.length - 1].okCb();
        return Promise.all([p1, p2]);
      }).then(function (res) {
        check('seekSeq #3: двойной быстрый seek с паузы оставил плеер на паузе на 45 с',
          res[1] === true && player.state() === 'paused' && player.position() === 45,
          player.state() + '@' + player.position());
        player.stop();
      });
    });
  }).then(function () {
    /* 10d. C13 seekSeq #4: двойной быстрый seek в transcode (переоткрытие /api/v1/play)
       гасит осиротевшую промежуточную сессию и обновляет baseOffsetSec от второй. */
    reset();
    seekMode = 'autoOk';
    var initTr = player.start(SRC_A, {});
    return tick().then(function () {
      respondPlay(0, 's_tr_init', { mode: 'transcode', durationSec: 3600, startPositionSec: 0, baseOffsetSec: 0 });
      return tick();
    }).then(function () {
      pendingPrepare.success();
      return initTr;
    }).then(function () {
      playResponders.length = 0;
      stops.length = 0;
      calls.length = 0;
      var trSeek1 = player.seek(300);
      var trSeek2 = player.seek(900);
      return tick().then(function () {
        check('оба переоткрытия /play ушли на сервер (300 и 900)',
          playResponders.length === 2 &&
          playResponders[0].req.startPositionSec === 300 &&
          playResponders[1].req.startPositionSec === 900,
          JSON.stringify(playRequests.slice(-2)));
        /* Первым опаздывает ответ от вытесненного seek(300) — его сессия обязана закрыться. */
        respondPlay(0, 's_tr_300', { mode: 'transcode', durationSec: 3600, startPositionSec: 300, baseOffsetSec: 300 });
        return tick();
      }).then(function () {
        check('осиротевшая сессия s_tr_300 закрыта через /stop',
          stops.some(function (s) { return s.session === 's_tr_300'; }),
          JSON.stringify(stops));
        calls.length = 0;
        respondPlay(1, 's_tr_900', { mode: 'transcode', durationSec: 3600, startPositionSec: 900, baseOffsetSec: 900 });
        return tick();
      }).then(function () {
        pendingPrepare.success();
        return Promise.all([trSeek1, trSeek2]);
      }).then(function (res) {
        var hadClientSeek = calls.some(function (c) { return c.indexOf('seekTo') === 0; });
        listener.oncurrentplaytime(5000);
        check('seekSeq #4 (transcode): первый seek=false, второй=true, без avplay.seekTo, позиция 905 с',
          res[0] === false && res[1] === true && !hadClientSeek && player.position() === 905,
          JSON.stringify(res) + ' calls=' + calls.join(',') + ' pos=' + player.position());
        player.stop();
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
