/* Headless-проверка локального хранилища клиента: node client/tools/test-store.js. */
'use strict';

var assert = require('assert');
var fs = require('fs');
var path = require('path');
var vm = require('vm');

var SOURCE = path.join(__dirname, '..', 'js', 'store.js');
var source = fs.readFileSync(SOURCE, 'utf8');

function makeStore(options) {
  options = options || {};
  var values = options.values || {};
  var storage = {
    getItem: function (key) {
      return Object.prototype.hasOwnProperty.call(values, key) ? values[key] : null;
    },
    setItem: function (key, value) {
      if (options.failWrites) { throw new Error('quota'); }
      values[key] = String(value);
    },
    removeItem: function (key) {
      if (options.failWrites) { throw new Error('unavailable'); }
      delete values[key];
    }
  };
  var window = { ORC: {}, localStorage: storage };
  var context = vm.createContext({ window: window, console: console });
  vm.runInContext(source, context, { filename: SOURCE });
  return { store: window.ORC.store, values: values };
}

(function testClearResumeOnlyRemovesRequestedMedia() {
  var env = makeStore();
  env.store.setResume('movie-a', 10, 100);
  env.store.setResume('movie-b', 20, 200);
  assert.strictEqual(env.store.clearResume('movie-a'), true);
  assert.strictEqual(env.store.resume('movie-a'), null);
  assert.deepStrictEqual(JSON.parse(JSON.stringify(env.store.resume('movie-b'))), {
    pos: 20, dur: 200, at: env.store.resume('movie-b').at
  });
  assert.strictEqual(env.store.clearResume(), false, 'clearing all must require the explicit API');
  assert.ok(env.store.resume('movie-b'), 'an omitted media key must not erase other resume entries');
}());

(function testStorageFallbackIsReadableAndReportsPersistenceFailure() {
  var key = 'orc.resume';
  var env = makeStore({
    failWrites: true,
    values: (function () {
      var old = {};
      old[key] = JSON.stringify({ 'movie-a': { pos: 5, dur: 100, at: 1 } });
      return old;
    }())
  });
  assert.strictEqual(env.store.setResume('movie-a', 42, 100), false,
    'setResume must report that localStorage persistence failed');
  assert.strictEqual(env.store.resume('movie-a').pos, 42,
    'the in-memory fallback must win over stale localStorage data');
  assert.strictEqual(env.store.clearResume('movie-a'), false,
    'clearResume must report failed persistence');
  assert.strictEqual(env.store.resume('movie-a'), null,
    'the in-memory tombstone must hide the stale localStorage value');
}());

console.log('store tests: ok');
