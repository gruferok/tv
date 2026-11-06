/* tools/test-focus-move.js — регрессия C25: focus.move() дёргал group.onMove дважды.
 *
 * Дефект: js/focus.js вызывал group.onMove(dir) ДО смены фокуса (старый узел, лишний вызов)
 * и ещё раз ПОСЛЕ focusNode(). Первый вызов бесполезен: onMove подтягивает окно списка
 * к текущему узлу, а до смены текущий узел уже виден.
 *
 * Проверяем на фейковом DOM (браузера нет):
 *   1) одно перемещение = ровно один вызов onMove;
 *   2) в этом вызове ORC.focus.current() уже новый узел (окно подтягивается к нему);
 *   3) нет соседа в направлении — фокус не меняется и onMove не вызывается;
 *   4) без текущего узла move() ставит фокус на первый, без лишнего onMove.
 *
 * Запуск: node client/tools/test-focus-move.js   (код выхода 0 — всё пройдено)
 * ES5, как и client/js (соглашение harness-ов).
 */
'use strict';

var fs = require('fs');
var path = require('path');
var vm = require('vm');

var ROOT = path.join(__dirname, '..', '..');
var SRC = path.join(ROOT, 'client', 'js', 'focus.js');

function makeNode(x, y, index) {
  return {
    __index: index,
    className: '',
    parentNode: { id: 'row' },
    offsetParent: {},
    getBoundingClientRect: function () {
      return { left: x, top: y, width: 100, height: 40 };
    }
  };
}

function loadFocus() {
  var sandbox = { window: {} };
  sandbox.window.window = sandbox.window;
  vm.createContext(sandbox);
  vm.runInContext(fs.readFileSync(SRC, 'utf8'), sandbox, { filename: 'focus.js' });
  return sandbox.window.ORC.focus;
}

var failures = 0;
var passes = 0;

function check(name, cond, detail) {
  if (cond) {
    passes += 1;
    console.log('  ok   ' + name);
  } else {
    failures += 1;
    console.log('  FAIL ' + name + (detail ? ' — ' + detail : ''));
  }
}

/* Строка из трёх узлов: 0 — 1 — 2 по горизонтали, шаг 200 px. */
function scenario() {
  var focus = loadFocus();
  var nodes = [makeNode(0, 0, 0), makeNode(200, 0, 1), makeNode(400, 0, 2)];
  var calls = [];
  var group = {
    id: 'row-test',
    nodes: nodes,
    onMove: function (dir) {
      var cur = focus.current();
      calls.push({ dir: dir, current: cur ? cur.__index : null });
    }
  };
  focus.push(group);
  return { focus: focus, nodes: nodes, calls: calls, group: group };
}

console.log('test-focus-move (C25: onMove дважды в focus.move)');

/* 1–2: одно перемещение вправо */
(function () {
  var s = scenario();
  var before = s.focus.current();
  check('стартовый фокус на первом узле', before === s.nodes[0]);
  var ok = s.focus.move('right');
  check('move(right) вернул true', ok === true);
  check('перемещение: ровно один вызов onMove',
    s.calls.length === 1,
    'вызовов: ' + s.calls.length + ' ' + JSON.stringify(s.calls));
  check('фокус переехал на второй узел', s.focus.current() === s.nodes[1]);
  if (s.calls.length === 1) {
    check('onMove видит уже новый текущий узел (index 1)',
      s.calls[0].current === 1,
      'current=' + s.calls[0].current);
    check('onMove получил направление right', s.calls[0].dir === 'right');
  }
}());

/* 3: край — соседа нет */
(function () {
  var s = scenario();
  s.focus.move('right'); /* 0 → 1 */
  s.focus.move('right'); /* 1 → 2 */
  s.calls.length = 0;
  var ok = s.focus.move('right'); /* 2 → нет соседа */
  check('край: move вернул false (нет соседа, группа без trap/onEdge)', ok === false);
  check('край: onMove не вызывался', s.calls.length === 0,
    'вызовов: ' + s.calls.length);
  check('край: фокус остался на последнем узле', s.focus.current() === s.nodes[2]);
}());

/* 4: нет текущего узла — фокус на первый, без вызова onMove */
(function () {
  var s = scenario();
  s.focus.clear();
  s.calls.length = 0;
  var ok = s.focus.move('down');
  check('без текущего: move вернул true (focusFirst)', ok === true);
  check('без текущего: фокус на первом узле', s.focus.current() === s.nodes[0]);
  check('без текущего: onMove не вызывался', s.calls.length === 0,
    'вызовов: ' + s.calls.length);
}());

console.log('');
console.log('итого: ' + passes + ' ok, ' + failures + ' FAIL');
process.exit(failures === 0 ? 0 : 1);
