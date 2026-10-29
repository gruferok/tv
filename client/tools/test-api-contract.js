/* tools/test-api-contract.js — контракт тел запросов клиента ТВ (client/js/api.js).
 * Сервер десериализует тела через decodeBody с DisallowUnknownFields
 * (internal/api/respond.go): лишнее поле в теле = гарантированный 400, и штатные
 * харнессы этого не ловят — они мокают ответы, а не сверяют запросы. Именно так
 * прошёл баг «Добавить раздачу на ТВ всегда падает»: клиент слал savePath, которого
 * нет в AddTorrentRequest (rev/3.md №1, rev/9.md R9-01).
 * Запуск: node client/tools/test-api-contract.js   (код выхода 0 — все проверки пройдены)
 * Таблица ALLOWED ниже — зеркало полей Go-DTO (internal/api/dto.go); расширение
 * DTO требует обновить её. Файл живёт в client/ — значит ES5. */
'use strict';

var fs = require('fs');
var path = require('path');
var vm = require('vm');

var MODULE = path.join(__dirname, '..', 'js', 'api.js');

var requests = [];   /* все ушедшие запросы: {method, url, body} */
var ok = 0;
var failed = 0;

function check(cond, text) {
  if (cond) { ok += 1; console.log('  ok   ' + text); }
  else { failed += 1; console.log('  FAIL ' + text); }
}

/* --- XMLHttpRequest-заглушка: записывает запрос, отвечает 200 {} --- */
function FakeXHR() {
  var self = this;
  this.headers = {};
  this.timeout = 0;
  this.responseText = '{}';
  this.status = 200;
  this.onreadystatechange = null;
  this.onload = null;
  this.onerror = null;
  this.ontimeout = null;
}
FakeXHR.prototype.open = function (method, url) {
  this.method = method;
  this.url = url;
};
FakeXHR.prototype.setRequestHeader = function (k, v) { this.headers[k] = v; };
FakeXHR.prototype.send = function (body) {
  requests.push({ method: this.method, url: this.url, body: body, headers: this.headers });
  var self = this;
  setTimeout(function () {
    if (self.onreadystatechange) { self.readyState = 4; self.onreadystatechange(); }
    if (self.onload) { self.onload(); }
  }, 0);
};
FakeXHR.prototype.abort = function () {};

var sandbox = {
  XMLHttpRequest: FakeXHR,
  window: {
    XMLHttpRequest: FakeXHR,
    localStorage: {
      data: {},
      getItem: function (k) { return this.data[k] === undefined ? null : this.data[k]; },
      setItem: function (k, v) { this.data[k] = String(v); },
      removeItem: function (k) { delete this.data[k]; }
    },
    console: console
  },
  console: console,
  setTimeout: setTimeout,
  clearTimeout: clearTimeout
};
sandbox.window.ORC = {};
sandbox.ORC = sandbox.window.ORC;
vm.createContext(sandbox);
vm.runInContext(fs.readFileSync(MODULE, 'utf8'), sandbox, { filename: MODULE });

var api = sandbox.ORC.api;
if (!api || !api.torrentAdd) {
  console.log('FAIL: ORC.api не выгрузился из ' + MODULE);
  process.exit(1);
}

/* Адрес сервера и токен: api.js ходит туда, что сохранено в store. */
sandbox.ORC.store = {
  server: function () { return { url: 'http://192.168.1.10:8000', token: 'test-token' }; }
};

/* --- Таблица: вызов → разрешённые поля тела (зеркало Go-DTO) --- */
var ALLOWED = [
  {
    name: 'torrentAdd — AddTorrentRequest{magnet,title,saveToDb}',
    call: function () { return api.torrentAdd('magnet:?xt=urn:btih:abc', 'Название'); },
    url: '/api/v1/torrents',
    fields: { magnet: 1, title: 1, saveToDb: 1 }
  },
  {
    name: 'torrentPreload — TorrentPreloadRequest{fileId,seconds}',
    call: function () { return api.torrentPreload('abc123', 2, 30); },
    url: '/api/v1/torrents/abc123/preload',
    fields: { fileId: 1, seconds: 1 }
  },
  {
    name: 'stop — StopRequest{positionSec,reason}',
    call: function () { return api.stop('s1', 42); },
    url: '/api/v1/play/s1/stop',
    fields: { positionSec: 1, reason: 1 }
  },
  {
    name: 'setFavorite — FavoriteRequest{mediaId,on}',
    call: function () { return api.setFavorite('m1', true); },
    url: '/api/v1/favorites',
    fields: { mediaId: 1, on: 1 }
  },
  {
    name: 'heartbeat — HeartbeatRequest{positionSec,bufferedSec,droppedFrames,state}',
    call: function () { return api.heartbeat('s1', { state: 'playing', positionSec: 1 }); },
    url: '/api/v1/play/s1/heartbeat',
    fields: { state: 1, positionSec: 1, bufferedSec: 1, droppedFrames: 1 }
  }
];

function lastRequest() { return requests[requests.length - 1]; }

function runCase(c) {
  requests.length = 0;
  try {
    c.call();
  } catch (e) {
    check(false, c.name + ' — вызов бросил исключение: ' + e.message);
    return;
  }
  var req = lastRequest();
  if (!req) { check(false, c.name + ' — запрос не ушёл'); return; }
  check(req.url.indexOf(c.url) >= 0, c.name + ' — URL ' + req.url);
  var body;
  try {
    body = JSON.parse(req.body || '{}');
  } catch (e) {
    check(false, c.name + ' — тело не является JSON: ' + req.body);
    return;
  }
  var keys = Object.keys(body);
  var unknown = [];
  var i;
  for (i = 0; i < keys.length; i += 1) {
    if (!c.fields[keys[i]]) { unknown.push(keys[i]); }
  }
  check(unknown.length === 0,
    c.name + ' — тело строго по DTO (нет лишних полей' +
    (unknown.length ? ': ' + unknown.join(', ') : '') + ')');
  /* Заголовки авторизации: API, кроме /health и client-log, требует Bearer. */
  check(req.headers.Authorization === 'Bearer test-token',
    c.name + ' — Authorization: Bearer ушёл');
  check(String(req.headers['Content-Type']).indexOf('application/json') === 0,
    c.name + ' — Content-Type: application/json');
}

console.log('== контракт тел запросов client/js/api.js ==');
var i;
for (i = 0; i < ALLOWED.length; i += 1) { runCase(ALLOWED[i]); }

/* Регресс: savePath больше не должен появляться ни в одном теле. */
var banned = [];
for (i = 0; i < requests.length; i += 1) {
  if ((requests[i].body || '').indexOf('savePath') >= 0) { banned.push(requests[i].url); }
}
check(banned.length === 0, 'поле savePath не встречается ни в одном теле запроса');

console.log('');
if (failed) {
  console.log('Контракт тел: ' + failed + ' проверок ПРОВАЛЕНО (ок ' + ok + ')');
  process.exit(1);
}
console.log('Контракт тел: все проверки пройдены (' + ok + ')');
