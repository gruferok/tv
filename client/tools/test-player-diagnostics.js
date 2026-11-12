/* Регрессия: prepareAsync callback управляет стартом, READY до callback не
   маскируется под playing, а timeout/ошибки безопасно журналируются и закрывают сессию. */
var assert = require('assert');
var fs = require('fs');
var path = require('path');
var vm = require('vm');

var source = fs.readFileSync(path.join(__dirname, '..', 'js', 'player.js'), 'utf8');
var reports = [];
var playErrors = [];
var stopped = [];
var timers = {};
var intervals = {};
var timerId = 0;
var avState = 'IDLE';
var listener = null;

var avplay = {
  open: function (url) { avplay.openedUrl = url; avState = 'OPENING'; },
  setDisplayRect: function () {},
  setListener: function (value) { listener = value; },
  prepareAsync: function (success, error) {
    avplay.prepareSuccess = success;
    avplay.prepareError = error;
  },
  play: function () { avState = 'PLAYING'; },
  pause: function () {},
  stop: function () { avState = 'IDLE'; },
  close: function () { avState = 'IDLE'; },
  seekTo: function (ms, okCb) { if (okCb) { okCb(); } },
  getState: function () { return avState; }
};
var playRequests = [];
var api = {
  play: function (request) {
    playRequests.push(request);
    return Promise.resolve({
      session: 's-test', mode: 'direct', reason: 'torrent source',
      fileId: request.source.type === 'torrent' ? (request.source.fileId || 1) : undefined,
      stream: 'http://192.168.1.10:8002/api/v1/file/id?token=do-not-log',
      durationSec: 0, startPositionSec: 0
    });
  },
  heartbeat: function () { return Promise.resolve({ action: 'none' }); },
  playError: function (session, body) {
    playErrors.push({ session: session, body: body });
    return Promise.resolve({ accepted: true });
  },
  stop: function (session, position) {
    stopped.push({ session: session, position: position });
    return Promise.resolve(null);
  },
  progress: function () { return Promise.resolve(null); }
};
var localResume = { pos: 120, dur: 3600 };
var ORC = {
  api: api,
  ui: {
    toast: function () {},
    formatTime: function (sec) { return String(sec); }
  },
  store: {
    resume: function () { return localResume; },
    clearResume: function () {},
    setResume: function () {}
  },
  boot: { report: function (stage, message, detail) {
    reports.push({ stage: stage, message: message, detail: detail });
  } }
};
var windowStub = {
  ORC: ORC,
  webapis: { avplay: avplay },
  console: { warn: function () {}, log: function () {}, error: function () {} },
  setTimeout: function (fn, delay) {
    timerId += 1;
    timers[timerId] = { fn: fn, delay: delay };
    return timerId;
  },
  clearTimeout: function (id) { delete timers[id]; },
  setInterval: function (fn, delay) {
    timerId += 1;
    intervals[timerId] = { fn: fn, delay: delay };
    return timerId;
  },
  clearInterval: function (id) { delete intervals[id]; }
};
var object = { setAttribute: function () {}, appendChild: function () {} };
var video = { className: '', appendChild: function () {} };
var documentStub = {
  getElementById: function (id) {
    if (id === 'av-player') { return object; }
    if (id === 'video') { return video; }
    return { className: '' };
  },
  createElement: function () { return object; }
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
  String: String,
  Number: Number,
  Math: Math,
  console: windowStub.console
};

function flush() {
  return Promise.resolve().then(function () { return Promise.resolve(); });
}

vm.runInNewContext(source, context, { filename: 'client/js/player.js' });
assert.ok(/var PREPARE_TIMEOUT_MS = 20000;/.test(source), 'обычный таймаут остаётся 20 секунд');
assert.ok(/var TORRENT_PREPARE_TIMEOUT_MS = 60000;/.test(source), 'торренту даём до 60 секунд на Range-данные');

/* ---- «С начала»: явный 0 не путается с «не задано» ------------------------
   Регрессия (ревью 6 §9, rev/2.md X-21): startPositionSec || 0 не различал
   явный ноль и отсутствие значения, и кнопка «С начала» начинала со старой
   сохранённой позиции. */
function startFromBeginning() {
  return Promise.resolve().then(function () {
  playRequests.length = 0;
  ORC.player.start({ type: 'file', id: 'f-zero' }, { startPositionSec: 0 });
  return flush().then(function () {
    assert.ok(playRequests.length > 0, 'запрос /play ушёл');
    assert.strictEqual(playRequests[0].startPositionSec, 0,
      'явный startPositionSec=0 — это «с начала», а не сохранённая позиция');
    playRequests.length = 0;
    ORC.player.start({ type: 'file', id: 'f-resume' }, {});
    return flush().then(function () {
      assert.ok(playRequests.length > 0, 'второй запрос /play ушёл');
      assert.strictEqual(playRequests[0].startPositionSec, localResume.pos,
        'без startPositionSec плеер продолжает с сохранённой позиции');
      console.log('Плеер: стартовая позиция различает «с начала» и «продолжить»');
    });
  });
  });
}

var start = ORC.player.start({ type: 'torrent', hash: 'hash-test', fileId: 0 }, {});
flush().then(function () {
  var pendingId;
  var pending;
  Object.keys(timers).forEach(function (id) {
    if (timers[id].delay === 60000) { pendingId = id; pending = timers[id]; }
  });
  assert.ok(pending, 'для torrent direct установлен увеличенный таймаут');
  avState = 'READY';
  listener.onbufferingstart();
  listener.onbufferingcomplete();
  assert.strictEqual(ORC.player.state(), 'buffering',
    'bufferingcomplete до success-callback не должен выдавать подготовку за playing');
  pending.fn();
  return start.then(function () {
    throw new Error('start должен завершиться ошибкой таймаута');
  }, function (err) {
    assert.ok(/60 с/.test(err.message), 'пользовательский текст указывает правильный таймаут');
    var report = reports.filter(function (r) { return r.stage === 'player-prepare-failed'; })[0];
    assert.ok(report, 'таймаут ушёл в client-log');
    var details = JSON.parse(report.detail);
    assert.strictEqual(details.mode, 'direct');
    assert.strictEqual(details.sourceHash, 'hash-test', 'исходник можно сопоставить с серверным логом');
    assert.strictEqual(details.fileId, 1, 'лог использует fileId, разрешённый сервером, а не нулевой sentinel клиента');
    assert.strictEqual(details.prepareCallbackReceived, false, 'таймаут явно отмечает отсутствие callback подготовки');
    assert.strictEqual(details.buffering, false, 'таймаут фиксирует, завершилась ли буферизация');
    assert.strictEqual(details.avplayState, 'READY', 'AVPlay уже READY, хотя prepareAsync success не пришёл');
    assert.strictEqual(details.playerState, 'buffering', 'buffer-complete больше не маскируется под playing');
    assert.strictEqual(details.timeoutMs, 60000);
    assert.ok(details.stream.indexOf('token=') < 0, 'токен отсутствует в URL диагностики');
    assert.strictEqual(playErrors[0].body.code, 'AVPLAY_PREPARE_TIMEOUT');
    assert.strictEqual(stopped[0].session, 's-test', 'подготовительная серверная сессия закрыта');
    assert.strictEqual(ORC.player.session(), null);
    assert.strictEqual(ORC.player.state(), 'error', 'состояние плеера отражает таймаут');

    var prepareFailures = reports.filter(function (r) { return r.stage === 'player-prepare-failed'; }).length;
    var startAfterAvplayError = ORC.player.start({ type: 'torrent', hash: 'hash-test', fileId: 4 }, {});
    return flush().then(function () {
      var timerIsPending = Object.keys(timers).some(function (id) { return timers[id].delay === 60000; });
      assert.ok(timerIsPending, 'вторая подготовка также установила таймер');
      listener.onerror({
        name: 'PLAYER_ERROR_CONNECTION_FAILED',
        message: 'connection failed: http://192.168.1.10:8002/api/v1/file/id?token=error-secret'
      });
      return startAfterAvplayError.then(function () {
        throw new Error('AVPlay error должен отклонить start');
      }, function (error) {
        assert.ok(/подключиться к потоку/.test(error.message), 'ошибка AVPlay дошла до вызывающего');
        assert.strictEqual(Object.keys(timers).some(function (id) { return timers[id].delay === 60000; }), false,
          'после onerror таймер подготовки очищен');
        assert.strictEqual(reports.filter(function (r) { return r.stage === 'player-prepare-failed'; }).length,
          prepareFailures, 'onerror не маскируется последующим ложным таймаутом');
        assert.ok(reports.some(function (r) { return r.stage === 'player-error'; }), 'AVPlay error ушёл в client-log');
        assert.strictEqual(JSON.stringify(reports).indexOf('error-secret'), -1, 'query токен из сообщения AVPlay не журналируется');
        assert.strictEqual(JSON.stringify(playErrors).indexOf('error-secret'), -1, 'query токен не уходит в play/error');

        var successfulStart = ORC.player.start({ type: 'file', id: 'f-test' }, {});
        return flush().then(function () {
          assert.strictEqual(typeof avplay.prepareSuccess, 'function', 'success callback передан в prepareAsync');
          assert.strictEqual(Object.keys(timers).some(function (id) { return timers[id].delay === 20000; }), true,
            'обычный файл сохраняет таймаут 20 секунд');
          avState = 'READY';
          avplay.prepareSuccess();
          return successfulStart.then(function () {
            assert.strictEqual(ORC.player.state(), 'playing', 'успешный callback запускает AVPlay и разрешает start');
            assert.strictEqual(avState, 'PLAYING');
            assert.ok(reports.some(function (r) { return r.stage === 'player-prepared'; }), 'готовность AVPlay записана');
            assert.ok(reports.some(function (r) { return r.stage === 'player-play'; }), 'вызов play записан');
            listener.oncurrentplaytime(1000);
            listener.oncurrentplaytime(2000);
            assert.strictEqual(reports.filter(function (r) { return r.stage === 'player-first-playtime'; }).length, 1,
              'первое продвижение времени записано один раз');
            return ORC.player.stop().then(function () {
              var failedPrepare = ORC.player.start({ type: 'file', id: 'f-bad' }, {});
              return flush().then(function () {
                avplay.prepareError({
                  name: 'PLAYER_ERROR_CONNECTION_FAILED',
                  message: 'prepare failed: http://user:pass@stream.example.invalid/file?token=prepare-secret'
                });
                return failedPrepare.then(function () {
                  throw new Error('prepareAsync error callback должен отклонить start');
                }, function (error) {
                  assert.ok(/prepareAsync/.test(error.message), 'ошибка prepareAsync дошла до вызывающего');
                  assert.strictEqual(Object.keys(timers).some(function (id) { return timers[id].delay === 20000; }), false,
                    'prepareAsync error callback очищает таймер');
                  assert.strictEqual(JSON.stringify(reports).indexOf('prepare-secret'), -1,
                    'URL credentials/query из prepareAsync error не журналируются');
                  assert.strictEqual(JSON.stringify(playErrors).indexOf('prepare-secret'), -1,
                    'секрет из prepareAsync error не уходит в play/error');
                  var prepareErrorEntry = reports.filter(function (r) { return r.stage === 'player-prepare-failed'; }).pop();
                  assert.ok(prepareErrorEntry, 'ошибка prepareAsync попала в client-log');
                  assert.strictEqual(JSON.parse(prepareErrorEntry.detail).prepareCallbackReceived, false,
                    'ошибка callback подготовки явно отличима от успеха');
                  assert.strictEqual(JSON.parse(prepareErrorEntry.detail).errorCode, 'PLAYER_ERROR_CONNECTION_FAILED');
                  assert.strictEqual(JSON.stringify(reports).indexOf('user:pass'), -1,
                    'userinfo URL не попадает в диагностический журнал');
                  console.log('Плеер: все проверки диагностики подготовки пройдены');
                });
              });
            });
          });
        });
      });
    });
  });
}).then(function () { return startFromBeginning(); }).catch(function (err) {
  console.error(err && err.stack ? err.stack : err);
  process.exitCode = 1;
});
