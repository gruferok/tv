/* client/tools/test-subs-vtt.js — проверка парсера WebVTT и оконной подгрузки (client/js/subs.js).
 *
 * Регрессии:
 *   1) VTT без часов («01:23.456 --> 01:26.000»), дробная часть не из трёх цифр («00:00:01.5»),
 *      VTT с запятой вместо точки (SRT-подобный вывод конвертеров), BOM и NOTE/STYLE блоки.
 *   2) Оконная подгрузка (P-26):
 *      - старт на Resume = 3600 с сразу запрашивает окно [3600, 4200];
 *      - пустое первое окно 0..600 (немое вступление) при приближении позиции к 550 с
 *        подгружает следующее окно [600, 1200];
 *      - перемотка (seek) на 1825 с перезагружает целевое окно [1800, 2400].
 *
 * Запуск: node client/tools/test-subs-vtt.js */

'use strict';

var fs = require('fs');
var path = require('path');
var vm = require('vm');
var assert = require('assert');

var requestedUrls = [];
var responsesByUrl = {};
var intervalCallbacks = [];
var subsLayerChildren = [];

var sandbox = {
  window: null,
  document: {
    getElementById: function (id) {
      if (id !== 'subs-layer') { return null; }
      return {
        children: subsLayerChildren,
        appendChild: function (node) { subsLayerChildren.push(node); }
      };
    }
  },
  Number: Number,
  String: String,
  Math: Math,
  Promise: Promise,
  setInterval: function (fn) {
    intervalCallbacks.push(fn);
    return intervalCallbacks.length;
  },
  clearInterval: function () {}
};
sandbox.window = sandbox;
sandbox.ORC = {
  store: {
    settings: function () { return { subsLang: 'ru', subsDelaySec: 0, subsBg: true }; },
    saveSettings: function () {}
  },
  ui: {
    clear: function (el) {
      if (el && el.children) { el.children.length = 0; }
    },
    el: function (tag, cls, text) {
      return { tag: tag, className: cls, textContent: text };
    },
    toast: function () {},
    plural: function () { return 'строк'; }
  },
  api: {
    text: function (url) {
      requestedUrls.push(url);
      if (Object.prototype.hasOwnProperty.call(responsesByUrl, url)) {
        return Promise.resolve(responsesByUrl[url]);
      }
      return Promise.resolve('WEBVTT\n\n');
    }
  },
  err: function (e) { return String(e); },
  theme: { applyFromSettings: function () {} }
};

var src = fs.readFileSync(path.join(__dirname, '..', 'js', 'subs.js'), 'utf8');
vm.runInNewContext(src, sandbox, { filename: 'subs.js' });
var parseVTT = sandbox.ORC.subs.parseVTT;

/* 1. Полный формат с часами и тремя знаками миллисекунд. */
var full = parseVTT('WEBVTT\n\n00:01:02.500 --> 00:01:05.750\nПривет, мир\n');
assert.strictEqual(full.length, 1);
assert.strictEqual(full[0].start, 62.5);
assert.strictEqual(full[0].end, 65.75);
assert.strictEqual(full[0].text, 'Привет, мир');

/* 2. Короткий формат MM:SS.mmm (без часов) — частый вывод конвертеров из SRT. */
var noHours = parseVTT('WEBVTT\n\n01:23.456 --> 01:26.000 align:middle\n<i>Строка без часов</i>\n');
assert.strictEqual(noHours.length, 1, 'реплика без часов должна парситься');
assert(Math.abs(noHours[0].start - 83.456) < 1e-6, 'start=' + noHours[0].start);
assert.strictEqual(noHours[0].end, 86);
assert.strictEqual(noHours[0].text, 'Строка без часов');

/* 3. Неполная дробная часть (1 и 2 цифры) + запятая вместо точки + BOM + NOTE. */
var mixed = parseVTT(
  '\uFEFFWEBVTT\n\n' +
  'NOTE комментарий конвертера\n\n' +
  '1\n00:00:01.5 --> 00:00:03.25\nПервая\n\n' +
  '2\n00:04,1 --> 00:06,05\nВторая\n'
);
assert.strictEqual(mixed.length, 2, 'обе реплики со смешанной дробью должны парситься');
assert.strictEqual(mixed[0].start, 1.5);
assert.strictEqual(mixed[0].end, 3.25);
assert.strictEqual(mixed[1].start, 4.1);
assert(Math.abs(mixed[1].end - 6.05) < 1e-6, 'end=' + mixed[1].end);

function flushPromises() {
  return new Promise(function (resolve) { setImmediate(resolve); });
}

function runTick() {
  assert(intervalCallbacks.length > 0, 'таймер синхронизации должен быть запущен');
  intervalCallbacks[intervalCallbacks.length - 1]();
}

var sessionId = 's_demo';
var baseTrackUrl = '/api/v1/subs/' + sessionId + '/ru.vtt';
var curTime = 3600;

/* Сценарий A: старт воспроизведения с позиции Resume = 3600 с. */
requestedUrls.length = 0;
responsesByUrl[baseTrackUrl + '?from=3600&to=4200'] =
  'WEBVTT\n\n01:00:01.000 --> 01:00:05.000\nРеплика на часе\n\n';

sandbox.ORC.subs.start(function () { return curTime; });
sandbox.ORC.subs.select({ lang: 'ru', url: baseTrackUrl, default: true });
assert.strictEqual(requestedUrls.length, 1);
assert.strictEqual(
  requestedUrls[0],
  baseTrackUrl + '?from=3600&to=4200',
  'при Resume=3600 с должно сразу запрашиваться окно [3600, 4200]'
);

flushPromises().then(function () {
  curTime = 3602;
  runTick();
  assert.strictEqual(subsLayerChildren.length, 1);
  assert.strictEqual(subsLayerChildren[0].textContent, 'Реплика на часе');

  /* Сценарий B: пустое первое окно 0..600 (немое вступление), затем догрузка 600..1200. */
  sandbox.ORC.subs.clear();
  requestedUrls.length = 0;
  curTime = 0;
  responsesByUrl[baseTrackUrl + '?from=0&to=600'] = 'WEBVTT\n\n';
  responsesByUrl[baseTrackUrl + '?from=600&to=1200'] =
    'WEBVTT\n\n00:10:10.000 --> 00:10:15.000\nПосле немого вступления\n\n';

  sandbox.ORC.subs.start(function () { return curTime; });
  sandbox.ORC.subs.select({ lang: 'ru', url: baseTrackUrl, default: true });
  return flushPromises();
}).then(function () {
  assert.strictEqual(requestedUrls[0], baseTrackUrl + '?from=0&to=600');

  curTime = 550; /* pos > loadedTo - 60 (550 > 540), хотя cues.length === 0 */
  runTick();
  assert.strictEqual(
    requestedUrls[requestedUrls.length - 1],
    baseTrackUrl + '?from=600&to=1200',
    'даже при пустом 0..600 подход к 550 с обязан запросить [600, 1200]'
  );
  return flushPromises();
}).then(function () {
  curTime = 612;
  runTick();
  assert.strictEqual(subsLayerChildren.length, 1);
  assert.strictEqual(subsLayerChildren[0].textContent, 'После немого вступления');

  /* Сценарий C: перемотка (seek) на 1825 с перезагружает целевое окно [1800, 2400]. */
  responsesByUrl[baseTrackUrl + '?from=1800&to=2400'] =
    'WEBVTT\n\n00:30:20.000 --> 00:30:30.000\nПосле перемотки\n\n';
  curTime = 1825;
  runTick();
  assert.strictEqual(
    requestedUrls[requestedUrls.length - 1],
    baseTrackUrl + '?from=1800&to=2400',
    'перемотка на 1825 с должна запросить окно [1800, 2400]'
  );
  return flushPromises();
}).then(function () {
  runTick();
  assert.strictEqual(subsLayerChildren.length, 1);
  assert.strictEqual(subsLayerChildren[0].textContent, 'После перемотки');
  console.log('subs.js VTT parser + windowing: OK');
}).catch(function (err) {
  console.error(err);
  process.exit(1);
});
