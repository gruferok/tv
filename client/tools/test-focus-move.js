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

/* ---- Фейковый DOM для проверки реальных ui.List, ui.Carousel и views/home.js ---- */

var CODES = {
  LEFT: 37, RIGHT: 39, UP: 38, DOWN: 40, ENTER: 13, RETURN: 10009,
  RED: 403, GREEN: 404, YELLOW: 405, BLUE: 406, TOOLS: 200, INFO: 457
};

function DomEl(tag) {
  this.tagName = String(tag || 'div').toUpperCase();
  this.children = [];
  this.firstChild = null;
  this.parentNode = null;
  this.offsetParent = {};
  this.offsetWidth = 220;
  this.className = '';
  this.textContent = '';
  this.style = {};
  this.attrs = {};
}
DomEl.prototype.appendChild = function (child) {
  child.parentNode = this;
  this.children.push(child);
  this.firstChild = this.children[0] || null;
  return child;
};
DomEl.prototype.removeChild = function (child) {
  var idx = this.children.indexOf(child);
  if (idx >= 0) {
    this.children.splice(idx, 1);
    child.parentNode = null;
  }
  this.firstChild = this.children[0] || null;
  return child;
};
DomEl.prototype.setAttribute = function (k, v) { this.attrs[k] = String(v); };
DomEl.prototype.getAttribute = function (k) {
  return this.attrs[k] === undefined ? null : this.attrs[k];
};
DomEl.prototype.getBoundingClientRect = function () {
  return { left: 0, top: 0, width: 200, height: 48 };
};

function loadUiEnv() {
  var layers = {};
  var doc = {
    createElement: function (tag) { return new DomEl(tag); },
    createTextNode: function (txt) {
      var n = new DomEl('#text');
      n.textContent = String(txt);
      return n;
    },
    getElementById: function (id) {
      if (!layers[id]) {
        layers[id] = new DomEl('div');
        layers[id].id = id;
      }
      return layers[id];
    }
  };
  var registered = {};
  var win = {
    document: doc,
    setTimeout: setTimeout,
    clearTimeout: clearTimeout,
    ORC: {
      keys: { CODES: CODES },
      app: {
        register: function (name, factory) { registered[name] = factory; },
        go: function () {}
      },
      playback: { start: function () {} },
      store: {
        addPosterBytes: function () {},
        posterBudgetExceeded: function () { return false; },
        server: function () { return { url: 'http://127.0.0.1:8000' }; }
      },
      err: function (e) { return String((e && e.message) || e || ''); },
      api: {
        home: function () { return Promise.resolve({ sections: [], status: { hints: [] } }); }
      }
    }
  };
  win.window = win;
  var sandbox = { window: win, document: doc, Promise: Promise };
  vm.createContext(sandbox);
  vm.runInContext(fs.readFileSync(SRC, 'utf8'), sandbox, { filename: 'focus.js' });
  vm.runInContext(fs.readFileSync(path.join(ROOT, 'client', 'js', 'ui.js'), 'utf8'), sandbox, { filename: 'ui.js' });
  vm.runInContext(fs.readFileSync(path.join(ROOT, 'client', 'js', 'views', 'home.js'), 'utf8'), sandbox, { filename: 'views/home.js' });
  return { ORC: win.ORC, doc: doc, registered: registered };
}

/* 5: пустой VirtualList (ui.List) + цветные кнопки, ENTER и стрелки */
(function () {
  var env = loadUiEnv();
  var box = env.doc.createElement('div');
  var invoked = 0;
  var list = env.ORC.ui.List(box, {
    id: 'empty-downloads',
    render: function (item) { return env.ORC.ui.el('div', '', item.title); },
    onEnter: function () { invoked += 1; },
    onKey: function () { invoked += 1; return true; }
  });
  env.ORC.focus.push(list.group);
  list.setItems([]);

  var threw = null;
  var res = [];
  try {
    res.push(env.ORC.focus.key(CODES.RED, {}));
    res.push(env.ORC.focus.key(CODES.YELLOW, {}));
    res.push(env.ORC.focus.key(CODES.BLUE, {}));
    res.push(env.ORC.focus.key(CODES.ENTER, {}));
    res.push(env.ORC.focus.key(CODES.UP, {}));
    res.push(env.ORC.focus.key(CODES.DOWN, {}));
    res.push(env.ORC.focus.key(CODES.LEFT, {}));
    res.push(env.ORC.focus.key(CODES.RIGHT, {}));
    res.push(env.ORC.focus.activate({}));
    list.group.onEnter(null);
    res.push(list.group.onKey(CODES.RED, null, {}));
    list.group.onMove('down');
  } catch (e) {
    threw = e;
  }
  check('пустой List: нажатия RED/YELLOW/BLUE/ENTER/стрелок без исключений',
    threw === null, threw ? String(threw.stack || threw) : '');
  check('пустой List: все вызовы focus.key/activate вернули false',
    res.every(function (v) { return v === false; }), JSON.stringify(res));
  check('пустой List: пользовательские onEnter/onKey не вызывались', invoked === 0);
}());

/* 6: пустой Carousel и полка Home без элементов */
(function () {
  var env = loadUiEnv();
  var box = env.doc.createElement('div');
  var carInvoked = 0;
  var car = env.ORC.ui.Carousel(box, {
    id: 'empty-car',
    render: function (item) { return env.ORC.ui.el('div', '', item.title); },
    onEnter: function () { carInvoked += 1; },
    onKey: function () { carInvoked += 1; return true; }
  });
  env.ORC.focus.push(car.group);
  car.setItems([]);

  var threw = null;
  try {
    env.ORC.focus.key(CODES.RED, {});
    env.ORC.focus.key(CODES.LEFT, {});
    env.ORC.focus.key(CODES.RIGHT, {});
    env.ORC.focus.activate({});
    car.group.onEnter(null);
    car.group.onKey(CODES.BLUE, null, {});
    car.group.onMove();
  } catch (e) {
    threw = e;
  }
  check('пустой Carousel: ENTER/onKey/onMove без исключений',
    threw === null, threw ? String(threw.stack || threw) : '');
  check('пустой Carousel: колбэки не вызывались', carInvoked === 0);

  /* Полка Home: и при sections=[], и при секции с пустым items=[] */
  var homeThrew = null;
  env.ORC.api.home = function () {
    return Promise.resolve({
      sections: [{ id: 'empty-sec', title: 'Пустая полка', items: [] }],
      status: { hints: [] }
    });
  };
  var homeView = env.registered.home({});
  var layer = env.doc.getElementById('layer-view');
  homeView.mount(layer);
  try {
    env.ORC.focus.key(CODES.RED, {});
    env.ORC.focus.key(CODES.ENTER, {});
    env.ORC.focus.activate({});
    var g = env.ORC.focus.currentGroup();
    if (g && g.onEnter) {
      g.onEnter(null);
      g.onEnter({ __index: 0 });
      g.onEnter({ __index: 42 });
    }
  } catch (e) {
    homeThrew = e;
  }
  check('пустая полка Home: ENTER/onKey/выход за границы без исключений',
    homeThrew === null, homeThrew ? String(homeThrew.stack || homeThrew) : '');
}());

/* 7: устаревший node.__index после уменьшения массива items */
(function () {
  var env = loadUiEnv();
  var box = env.doc.createElement('div');
  var seen = [];
  var list = env.ORC.ui.List(box, {
    id: 'shrinking-list',
    render: function (item) { return env.ORC.ui.el('div', '', item.title); },
    onEnter: function (item, idx) { seen.push('enter:' + idx + ':' + (item && item.title)); },
    onKey: function (code, item, idx) { seen.push('key:' + idx + ':' + (item && item.title)); return true; }
  });
  env.ORC.focus.push(list.group);
  list.setItems([{ title: 'a' }, { title: 'b' }, { title: 'c' }]);
  var staleNode = list.nodes[2]; /* __index === 2 */
  /* Имитируем сжатие данных до 1 элемента при сохранившемся старом узле в руках вызывающего */
  list.items = [{ title: 'only-one' }];

  var carBox = env.doc.createElement('div');
  var car = env.ORC.ui.Carousel(carBox, {
    id: 'shrinking-car',
    render: function (item) { return env.ORC.ui.el('div', '', item.title); },
    onEnter: function (item, idx) { seen.push('car-enter:' + idx); },
    onKey: function (code, item, idx) { seen.push('car-key:' + idx); return true; }
  });
  car.setItems([{ title: 'x' }, { title: 'y' }]);
  var staleCarNode = car.nodes[1]; /* __index === 1 */
  car.items = [{ title: 'x' }];

  var threw = null;
  var keyRes = true;
  var carKeyRes = true;
  try {
    list.group.onEnter(staleNode);
    list.group.onEnter({ __index: -1 });
    list.group.onEnter({});
    keyRes = list.group.onKey(CODES.RED, staleNode, {});
    list.group.onMove('down');

    car.group.onEnter(staleCarNode);
    car.group.onEnter({ __index: -1 });
    carKeyRes = car.group.onKey(CODES.YELLOW, staleCarNode, {});
  } catch (e) {
    threw = e;
  }
  check('устаревший __index: без исключений в List и Carousel',
    threw === null, threw ? String(threw.stack || threw) : '');
  check('устаревший __index: onKey вернул false вне границ items',
    keyRes === false && carKeyRes === false);
  check('устаревший __index: колбэки не получили undefined-элемент',
    seen.length === 0, JSON.stringify(seen));
}());

console.log('');
console.log('итого: ' + passes + ' ok, ' + failures + ' FAIL');
process.exit(failures === 0 ? 0 : 1);
