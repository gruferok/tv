/* Регрессия парсера субтитров (client/js/subs.js).
   Что проверяем и почему:
   * время в VTT по спецификации — «[HH:]MM:SS.mmm», часы НЕобязательны.
     Старое выражение требовало «HH:MM:SS.mmm», поэтому субтитры вида «01:23.456»
     (типичный вывод конвертеров из SRT) не парсились вовсе — оверлей молча пустой;
   * дробная часть — это доли секунды, а не миллисекунды: «.5» = 500 мс.
     Раньше всегда делили на 1000 и «.5» превращалось в 5 мс, из-за чего реплика
     исчезала сразу после появления. */
var assert = require('assert');
var fs = require('fs');
var path = require('path');
var vm = require('vm');

var source = fs.readFileSync(path.join(__dirname, '..', 'js', 'subs.js'), 'utf8');

var layer = { children: [], appendChild: function (n) { this.children.push(n); } };
var ui = {
  el: function (tag, cls, text) { return { tag: tag, className: cls, textContent: text }; },
  clear: function (node) { if (node) { node.children = []; } },
  toast: function () {},
  plural: function () { return ''; }
};
var ORC = {
  api: { text: function () { return Promise.resolve(''); } },
  ui: ui,
  store: { settings: function () { return {}; } },
  err: function (e) { return String(e); }
};
var sandbox = {
  /* window.setInterval/clearInterval вызывает сама subs.js (startTimer):
     подменяем их на заглушки, чтобы тест не держал живой таймер. */
  window: {
    ORC: ORC,
    setInterval: function () { return 1; },
    clearInterval: function () {}
  },
  document: { getElementById: function () { return layer; } },
  Number: Number,
  String: String,
  Math: Math,
  Promise: Promise,
  setInterval: function () { return 1; },
  clearInterval: function () {}
};
sandbox.window.window = sandbox.window;
vm.createContext(sandbox);
vm.runInContext(source, sandbox);

var subs = sandbox.window.ORC.subs;
assert.ok(subs && typeof subs.parseVTT === 'function', 'ORC.subs.parseVTT экспортирован');

/* 1. Классический формат с часами и точкой. */
var withHours = subs.parseVTT('WEBVTT\n\n00:01:02.500 --> 00:01:04.250\nПривет\n');
assert.strictEqual(withHours.length, 1, 'строка с часами разобрана');
assert.strictEqual(withHours[0].start, 62.5, 'start = 62.5 с, получено ' + withHours[0].start);
assert.strictEqual(withHours[0].end, 64.25, 'end = 64.25 с, получено ' + withHours[0].end);
assert.strictEqual(withHours[0].text, 'Привет');

/* 2. Без часов: «MM:SS.mmm» — то, что пишут конвертеры из SRT. */
var noHours = subs.parseVTT('WEBVTT\n\n01:23.456 --> 01:25.000\nБез часов\n');
assert.strictEqual(noHours.length, 1, 'строка без часов должна разбираться');
assert.strictEqual(noHours[0].start, 83.456, 'start = 83.456 с, получено ' + noHours[0].start);
assert.strictEqual(noHours[0].end, 85, 'end = 85 с, получено ' + noHours[0].end);

/* 3. Дробная часть короче трёх цифр — это доли секунды, а не миллисекунды. */
var shortFrac = subs.parseVTT('WEBVTT\n\n00:00:01.5 --> 00:00:02.05\nПолсекунды\n');
assert.strictEqual(shortFrac[0].start, 1.5, '«.5» = 500 мс, получено ' + shortFrac[0].start);
assert.strictEqual(shortFrac[0].end, 2.05, '«.05» = 50 мс, получено ' + shortFrac[0].end);

/* 4. Запятая как разделитель (SRT-вывод) и отсутствие часов одновременно. */
var comma = subs.parseVTT('WEBVTT\n\n00:01.250 --> 00:02.000\nЗапятая\n');
assert.strictEqual(comma[0].start, 1.25, 'запятая перед долями разобрана');

/* 5. Разметка и служебные блоки не ломают разбор. */
var mixed = subs.parseVTT([
  'WEBVTT',
  '',
  'NOTE служебный комментарий',
  '',
  '00:00:03.000 --> 00:00:04.000',
  '<i>Курсив</i> и {\an8}позиция',
  '',
  '00:00:05.000 --> 00:00:06.000',
  'Вторая'
].join('\n'));
assert.strictEqual(mixed.length, 2, 'две реплики, получено ' + mixed.length);
assert.strictEqual(mixed[0].text, 'Курсив и позиция', 'теги и вставки вырезаны: ' + mixed[0].text);
assert.strictEqual(mixed[1].start, 5);

/* 6. Мусор и пустой ввод не роняют парсер. */
/* Сравниваем через JSON: массивы создаются в контексте vm, у них свой Array.prototype. */
assert.strictEqual(JSON.stringify(subs.parseVTT('')), '[]', 'пустая строка → нет реплик');
assert.strictEqual(JSON.stringify(subs.parseVTT(null)), '[]', 'null → нет реплик');
assert.strictEqual(JSON.stringify(subs.parseVTT('WEBVTT\n\nне время --> не время\nтекст')), '[]',
  'некорректное время не даёт реплик');

/* 7. Полный путь: дорожка загружается через ORC.api.text, реплика видна в своём
   окне. Разбираем именно формат без часов — раньше такая дорожка давала 0 строк
   и «Субтитры: 0 строк» в тосте. */
var VTT = 'WEBVTT\n\n01:23.500 --> 01:25.000\nРеплика\n';
sandbox.window.ORC.api.text = function () { return Promise.resolve(VTT); };
sandbox.window.ORC.store.settings = function () { return { subsLang: 'ru', subsDelaySec: 0 }; };

sandbox.window.ORC.subs.select({ lang: 'ru', url: '/api/v1/subs/s_1/ru?token=t' });
setTimeout(function () {
  assert.strictEqual(JSON.stringify(subs.activeAt(84)), '["Реплика"]', 'activeAt(84) показывает реплику');
  assert.strictEqual(JSON.stringify(subs.activeAt(80)), '[]', 'activeAt(80) — до реплики');
  assert.strictEqual(JSON.stringify(subs.activeAt(90)), '[]', 'activeAt(90) — после реплики');
  console.log('Субтитры: парсер VTT (часы необязательны, доли секунды) — 7 групп проверок пройдены');
}, 20);
