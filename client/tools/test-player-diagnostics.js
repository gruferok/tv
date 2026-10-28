/* Регрессия: таймаут подготовки торрентного потока оставляет полезный,
   очищенный от query-токена отчёт и закрывает серверную сессию. */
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
  prepareAsync: function () {},
  play: function () { avState = 'PLAYING'; },
  pause: function () {},
  stop: function () { avState = 'IDLE'; },
  close: function () { avState = 'IDLE'; },
  setCurrentTime: function () {},
  getState: function () { return avState; }
};
var api = {
  play: function () {
    return Promise.resolve({
      session: 's-test', mode: 'direct', reason: 'torrent source',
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
var ORC = {
  api: api,
  store: { resume: function () { return null; }, clearResume: function () {}, setResume: function () {} },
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

var start = ORC.player.start({ type: 'torrent', hash: 'hash-test', fileId: 4 }, {});
flush().then(function () {
  var pendingId;
  var pending;
  Object.keys(timers).forEach(function (id) {
    if (timers[id].delay === 60000) { pendingId = id; pending = timers[id]; }
  });
  assert.ok(pending, 'для torrent direct установлен увеличенный таймаут');
  pending.fn();
  return start.then(function () {
    throw new Error('start должен завершиться ошибкой таймаута');
  }, function (err) {
    assert.ok(/60 с/.test(err.message), 'пользовательский текст указывает правильный таймаут');
    var report = reports.filter(function (r) { return r.stage === 'player-prepare-failed'; })[0];
    assert.ok(report, 'таймаут ушёл в client-log');
    var details = JSON.parse(report.detail);
    assert.strictEqual(details.mode, 'direct');
    assert.strictEqual(details.avplayState, 'OPENING');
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
        console.log('Плеер: все проверки диагностики подготовки пройдены');
      });
    });
  });
}).catch(function (err) {
  console.error(err && err.stack ? err.stack : err);
  process.exitCode = 1;
});
