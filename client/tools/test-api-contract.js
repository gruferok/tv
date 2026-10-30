/* Проверка тел ORC.api в контракте с DTO сервера: node client/tools/test-api-contract.js. */
'use strict';

var assert = require('assert');
var fs = require('fs');
var path = require('path');
var vm = require('vm');

var SOURCE = path.join(__dirname, '..', 'js', 'api.js');
var DTO_SOURCE = path.join(__dirname, '..', '..', 'internal', 'api', 'dto.go');
var source = fs.readFileSync(SOURCE, 'utf8');
var dtoSource = fs.readFileSync(DTO_SOURCE, 'utf8');
var addDTO = /type AddTorrentRequest struct \{([\s\S]*?)\n\}/.exec(dtoSource);
assert.ok(addDTO, 'server AddTorrentRequest DTO must exist');
var dtoKeys = {};
var tagRE = /json:\"([^,\"]+)/g;
var tag;
while ((tag = tagRE.exec(addDTO[1]))) { dtoKeys[tag[1]] = true; }
var requests = [];

function FakeXHR() {
  this.headers = {};
  this.readyState = 0;
  this.status = 0;
  this.responseText = '';
  requests.push(this);
}
FakeXHR.prototype.open = function (method, url) {
  this.method = method;
  this.url = url;
};
FakeXHR.prototype.setRequestHeader = function (name, value) { this.headers[name] = value; };
FakeXHR.prototype.send = function (body) {
  this.body = body;
  this.readyState = 4;
  this.status = 201;
  this.responseText = '{}';
  if (this.onreadystatechange) { this.onreadystatechange(); }
};

var window = {
  ORC: {
    store: {
      server: function () { return { url: 'http://orc.test', token: 'token' }; }
    }
  }
};
var context = vm.createContext({ window: window, XMLHttpRequest: FakeXHR, Promise: Promise, Date: Date });
vm.runInContext(source, context, { filename: SOURCE });

function checkBody(saveToDb, expected) {
  return window.ORC.api.torrentAdd('magnet:?xt=urn:btih:abc', saveToDb).then(function () {
    var req = requests[requests.length - 1];
    assert.strictEqual(req.method, 'POST');
    assert.strictEqual(req.url, 'http://orc.test/api/v1/torrents');
    var body = JSON.parse(req.body);
    assert.deepStrictEqual(Object.keys(body).sort(), ['magnet', 'saveToDb']);
    Object.keys(body).forEach(function (key) {
      assert.ok(dtoKeys[key], 'client body field ' + key + ' is absent from AddTorrentRequest');
    });
    assert.strictEqual(body.magnet, 'magnet:?xt=urn:btih:abc');
    assert.strictEqual(body.saveToDb, expected);
  });
}

checkBody(undefined, true)
  .then(function () { return checkBody(false, false); })
  .then(function () { console.log('API contract tests: ok'); })
  .catch(function (err) { console.error(err.stack || err); process.exitCode = 1; });
