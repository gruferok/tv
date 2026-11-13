/* tools/test-view-lifecycle.js — headless-проверка жизненного цикла экранов клиента.
 * Браузера нет: модули ORC заменяются STUB-ами, загрузка данных управляемая
 * (отложенные ответы API).
 *
 * Ловит ровно тот дефект, который не виден ни в одном другом харнесе: экран,
 * который уходит со стека, но чей отложенный ответ API приходит позже —
 * такой колбэк перерисовывает слой поверх НОВОГО экрана и забирает фокус.
 * Сценарий обычный: открыли экран, передумали, нажали BACK — а через полсекунды
 * поверх открывается старый экран, и стек приложения с ним рассинхронизирован.
 *
 * Запуск: node client/tools/test-view-lifecycle.js   (код выхода 0 — всё пройдено)
 * Файл живёт в client/ — значит ES5, как и client/js (соглашение harness-ов).
 */
'use strict';

var fs = require('fs');
var path = require('path');
var vm = require('vm');

var ROOT = path.join(__dirname, '..', '..');

/* ---- фейковый DOM: ровно то, что трогают app.js и экраны ---- */

function El(tag) {
  this.tagName = String(tag || 'div').toUpperCase();
  this.children = [];
  this.parentNode = null;
  this.className = '';
  this.textContent = '';
  this.style = {};
  this.attrs = {};
}
El.prototype.appendChild = function (node) {
  node.parentNode = this;
  this.children.push(node);
  return node;
};
El.prototype.setAttribute = function (n, v) { this.attrs[n] = String(v); };
El.prototype.getAttribute = function (n) {
  return this.attrs[n] === undefined ? null : this.attrs[n];
};
El.prototype.getBoundingClientRect = function () {
  return { left: 0, top: 0, width: 100, height: 20 };
};

var layers = {};
function layer(id) {
  if (!layers[id]) { layers[id] = new El('div'); layers[id].id = id; }
  return layers[id];
}

var documentStub = {
  getElementById: function (id) { return layer(id); },
  createElement: function (t) { return new El(t); },
  addEventListener: function () {},
  querySelector: function () { return null; },
  querySelectorAll: function () { return []; }
};

function subtreeText(node) {
  var out = node.textContent || '';
  for (var i = 0; i < node.children.length; i += 1) {
    out += ' ' + subtreeText(node.children[i]);
  }
  return out;
}

/* ---- отложенные ответы API ---- */

function defer() {
  var d = { resolve: null, reject: null, promise: null };
  d.promise = new Promise(function (res, rej) { d.resolve = res; d.reject = rej; });
  return d;
}

var pending = {};        /* имя метода → отложенный ответ */
function apiMethod(name) {
  return function () {
    var d = defer();
    pending[name] = d;
    return d.promise;
  };
}

/* ---- заглушки модулей ORC ---- */

var focusCalls = [];
var focusStub = {
  push: function (g) { focusCalls.push('push:' + (g && g.id)); return g; },
  pop: function (id) { focusCalls.push('pop:' + id); return true; },
  popTo: function () {},
  setNodes: function (id) { focusCalls.push('setNodes:' + id); },
  clear: function () { focusCalls.push('clear'); },
  focusNode: function () { focusCalls.push('focusNode'); },
  focusFirst: function () { focusCalls.push('focusFirst'); return null; },
  current: function () { return null; },
  currentGroup: function () { return null; },
  key: function () { return false; },
  move: function () { return false; },
  activate: function () { return false; },
  stackSize: function () { return 0; },
  paint: function () {}
};

var modals = [];
var toasts = [];

var CODES = {
  LEFT: 37, RIGHT: 39, UP: 38, DOWN: 40, ENTER: 13, RETURN: 10009, MENU: 18,
  EXIT: 10182, HOME: 10135, PLAY: 415, PAUSE: 19, STOP: 413, REWIND: 412,
  FF: 417, RED: 403, GREEN: 404, YELLOW: 405, BLUE: 406, TOOLS: 200,
  INFO: 457, CH_UP: 427, CH_DOWN: 428, DIGIT_0: 48
};

var lists = {};
function fakeList(box, opts) {
  var list = { items: [], group: { id: 'list-' + opts.id, nodes: [] } };
  lists[opts.id] = list;
  list.setItems = function (items) {
    list.items = items || [];
    focusCalls.push('setNodes:list-' + opts.id);
  };
  list.setEmpty = function () {};
  list.focusIndex = function () { focusCalls.push('focusIndex:' + opts.id); };
  return list;
}

function fakeCarousel(box, opts) {
  var car = { nodes: [], items: [] };
  car.setItems = function (items) {
    car.items = items || [];
    car.nodes = car.items.map(function () { return new El('div'); });
  };
  return car;
}

var playerStub = {
  on: function () { return function () {}; },
  start: apiMethod('player.start'),
  stop: function () {},
  state: function () { return 'idle'; },
  position: function () { return 0; },
  duration: function () { return 0; },
  buffered: function () { return 0; },
  isBuffering: function () { return false; },
  plan: function () { return {}; },
  session: function () { return null; },
  source: function () { return null; },
  seekBy: function () {},
  seek: function () {},
  togglePause: function () {},
  pause: function () {},
  resume: function () {},
  switchMode: function () { return Promise.resolve(); },
  droppedFrames: function () { return 0; }
};

var savedServers = [];
var lastConfirmYes = null;

var ORC = {
  api: {
    home: apiMethod('home'),
    continueWatching: apiMethod('continueWatching'),
    torrents: apiMethod('torrents'),
    files: apiMethod('files'),
    catalog: apiMethod('catalog'),
    catalogItem: apiMethod('catalogItem'),
    search: apiMethod('search'),
    tvProfile: apiMethod('tvProfile'),
    health: apiMethod('health'),
    tokenRotate: apiMethod('tokenRotate'),
    browserGet: apiMethod('browserGet'),
    browserOpen: apiMethod('browserOpen'),
    browserClose: apiMethod('browserClose'),
    browserWindow: apiMethod('browserWindow'),
    browserReloadExtensions: apiMethod('browserReloadExtensions'),
    art: function (p) { return '/art?path=' + encodeURIComponent(String(p || '')); }
  },
  keys: { CODES: CODES, init: function () {}, on: function () {} },
  focus: focusStub,
  ui: {
    el: function (tag, className, text) {
      var node = documentStub.createElement(tag);
      if (className) { node.className = className; }
      if (text !== undefined && text !== null) { node.textContent = String(text); }
      return node;
    },
    clear: function (node) {
      node.children.forEach(function (c) { c.parentNode = null; });
      node.children.length = 0;
    },
    text: function (node, val) {
      if (!node) { return; }
      node.children.length = 0;
      node.textContent = String(val);
    },
    spinner: function () {},
    toast: function (msg) { toasts.push(String(msg)); },
    modal: function (opts) { modals.push(opts && opts.title); },
    confirm: function (title, text, onYes) { modals.push(title); lastConfirmYes = onYes; },
    List: fakeList,
    Carousel: fakeCarousel,
    poster: function () { return new El('div'); },
    progressBar: function () { return new El('div'); },
    formatTime: function (s) { return '00:00'; },
    formatSize: function (b) { return String(b); },
    formatSpeed: function (b) { return String(b); }
  },
  store: {
    settings: function () {
      return { quality: 'auto', subsFontPx: 32, subsBg: true, subsDelaySec: 0,
               subsLang: 'ru', acceptRemote: true, audioLang: 'rus' };
    },
    server: function () { return { url: 'http://192.168.1.10:8000', token: 'tok' }; },
    setServer: function (url, tok) { savedServers.push({ url: url, token: tok }); },
    saveSettings: function () {},
    isConfigured: function () { return true; },
    setLastView: function () {},
    lastView: function () { return 'home'; },
    loadClientVersion: function () {},
    clientVersion: function () { return '0.4.2'; },
    cacheState: function () { return { bytes: 0 }; },
    clearCacheState: function () {},
    del: function () {},
    KEYS: { SERVER: 's', SETTINGS: 'x', RESUME: 'r' }
  },
  subs: {
    start: function () {}, stop: function () {}, clear: function () {},
    select: function () {}, applyStyle: function () {}, setDelay: function () {},
    tracks: [], selected: function () { return null; }
  },
  player: playerStub,
  vkbd: { isOpen: function () { return false; }, open: function () {} },
  theme: { applyFromSettings: function () {} },
  tvlink: { start: function () {}, stop: function () {} },
  err: function (e) { return (e && e.message) || String(e); }
};

var timers = [];
var windowStub = {
  ORC: ORC,
  setTimeout: function (fn, ms) { timers.push({ fn: fn, ms: ms }); return timers.length; },
  clearTimeout: function () {},
  setInterval: function (fn, ms) { timers.push({ fn: fn, ms: ms }); return timers.length; },
  clearInterval: function () {},
  addEventListener: function () {},
  console: console,
  location: { reload: function () {} },
  localStorage: { getItem: function () { return ''; }, setItem: function () {} }
};

var ctx = vm.createContext({
  window: windowStub,
  document: documentStub,
  console: console,
  Promise: Promise, JSON: JSON, Number: Number, String: String, Math: Math,
  isFinite: isFinite, parseInt: parseInt, Object: Object, Array: Array,
  Error: Error, Date: Date, encodeURIComponent: encodeURIComponent
});
windowStub.document = documentStub;

/* ---- загрузка реальных модулей ---- */

vm.runInContext(fs.readFileSync(path.join(ROOT, 'client/js/app.js'), 'utf8'), ctx,
                { filename: 'app.js' });
['home.js', 'files.js', 'downloads.js', 'online.js', 'catalog.js', 'card.js', 'search.js',
 'settings.js', 'player.js'].forEach(function (name) {
  vm.runInContext(fs.readFileSync(path.join(ROOT, 'client/js/views', name), 'utf8'),
                  ctx, { filename: name });
});

/* Экран-зонд: его Presence в слое = «на экране сейчас он». */
ORC.app.register('probe', function () {
  return {
    title: 'probe',
    mount: function (lyr) {
      lyr.appendChild(ORC.ui.el('div', 'probe-marker', 'PROBE'));
    },
    unmount: function () {},
    refresh: function () {},
    onKey: function () { return false; }
  };
});

/* Экраны для проверки replace(): считают монтирования и размонтирования.
   Регрессия (ревью 6/10, rev/2.md X-13): replace размонтировал экрок ПОД
   текущим, а сам текущий оставлял жить (таймеры, подписки). */
var life = { mountA: 0, unmountA: 0, mountB: 0, unmountB: 0 };

function lifeView(which) {
  return {
    title: which,
    mount: function (lyr) {
      lyr.appendChild(ORC.ui.el('div', 'life-' + which, 'LIFE-' + which));
      if (which === 'a') { life.mountA += 1; } else { life.mountB += 1; }
    },
    unmount: function () {
      if (which === 'a') { life.unmountA += 1; } else { life.unmountB += 1; }
    },
    refresh: function () {},
    onKey: function () { return false; }
  };
}

ORC.app.register('life-a', function () { return lifeView('a'); });
ORC.app.register('life-b', function () { return lifeView('b'); });

/* ---- сценарии ---- */

var ok = 0;
var bad = 0;

function check(name, cond, extra) {
  if (cond) {
    ok += 1;
    console.log('  ok   ' + name);
  } else {
    bad += 1;
    console.log('  FAIL ' + name + (extra !== undefined ? ' → ' + extra : ''));
  }
}

var tick = function () { return new Promise(function (r) { setTimeout(r, 20); }); };

/* race(name, view, params, apiMethod, resolveWith) — открыть экран с отложенным
   ответом API, уйти на зонд, ответить — экран не имеет права перерисоваться. */
function race(viewName, params, method, resolveWith) {
  var lyr = layer('layer-view');
  ORC.app.go(viewName, params);
  /* Плеер помечает слой, а не наполняет: видео рисует оверлей (#player-ui). */
  check(viewName + ': экран смонтировался',
        lyr.children.length > 0 || lyr.className.indexOf('screen') >= 0,
        'детей: ' + lyr.children.length);
  ORC.app.go('probe');
  var focusBefore = focusCalls.length;
  var modalBefore = modals.length;
  var d = pending[method];
  if (!d) {
    check(viewName + ': запрос ' + method + ' ушёл', false, 'отложенного ответа нет');
    return Promise.resolve();
  }
  d.resolve(resolveWith);
  return tick().then(function () {
    check(viewName + ': после ухода слой не переписан (на нём зонд)',
          lyr.children.length === 1 && lyr.children[0].className === 'probe-marker',
          'детей: ' + lyr.children.length + ' · «' + subtreeText(lyr).slice(0, 60) + '»');
    check(viewName + ': мёртвый экран не трогает фокус',
          focusCalls.length === focusBefore,
          'вызовов фокуса после ухода: ' + (focusCalls.length - focusBefore));
    check(viewName + ': мёртвый экран не лезет модалкой',
          modals.length === modalBefore,
          'модалок: ' + (modals.length - modalBefore));
  });
}

/* happy(name, view, params, method, resolveWith, expectText) — экран, который
   остаётся открытым, ответ обязан отрисовать. Защита от «фикса», ломающего рендер. */
function happy(viewName, params, method, resolveWith, expectText) {
  var lyr = layer('layer-view');
  ORC.app.go(viewName, params);
  var d = pending[method];
  if (!d) {
    check(viewName + ': запрос ' + method + ' ушёл', false, 'отложенного ответа нет');
    return Promise.resolve();
  }
  d.resolve(resolveWith);
  return tick().then(function () {
    var text = subtreeText(lyr);
    check(viewName + ': живой экран рисует данные (' + expectText + ')',
          text.indexOf(expectText) >= 0, text.slice(0, 80));
    ORC.app.go('probe');
  });
}

var HOME_OK = {
  sections: [{ id: 'sec', title: 'Раздел', items: [
    { kind: 'file', id: 'f_1', title: 'Дюна', poster: '', badge: '' }
  ] }]
};

Promise.resolve()
  .then(function () {
    console.log('— экран уходит раньше ответа API —');
    return race('home', {}, 'home', HOME_OK);
  })
  .then(function () { return race('files', {}, 'files', { entries: [] }); })
  .then(function () { return race('downloads', {}, 'torrents', []); })
  .then(function () { return race('online', {}, 'browserGet', { items: [{ browserId: 'b_1', title: 'OnlineFilm', extraction: { state: 'ready' } }] }); })
  .then(function () { return race('catalog', {}, 'catalog', []); })
  .then(function () { return race('card', { id: 'm_1' }, 'catalogItem', { sources: [] }); })
  .then(function () { return race('search', { q: 'дюна' }, 'search', { tmdb: [], torrents: [], files: [] }); })
  .then(function () { return race('settings', {}, 'tvProfile', { model: 'UE49MU6100' }); })
  .then(function () { return race('player', { source: { type: 'file', id: 'f_1' } }, 'player.start', { session: 's_1' }); })
  .then(function () {
    /* Плеер: отложенный отказ не имеет право лезть модалкой поверх чужого экрана. */
    var lyr = layer('layer-view');
    ORC.app.go('player', { source: { type: 'file', id: 'f_1' } });
    ORC.app.go('probe');
    var modalBefore = modals.length;
    var d = pending['player.start'];
    if (!d) {
      check('player: запрос start ушёл', false, 'отложенного ответа нет');
      return undefined;
    }
    d.reject(new Error('поток не начался'));
    return tick().then(function () {
      check('player: отложенный отказ не показывает модалку после ухода',
            modals.length === modalBefore,
            'модалок: ' + (modals.length - modalBefore));
    });
  })
  .then(function () {
    console.log('— раздача, с которой пришли, получает фокус —');
    ORC.app.go('downloads', { hash: 'bbb' });
    var d = pending['torrents'];
    if (!d) {
      check('downloads: запрос torrents ушёл', false, 'отложенного ответа нет');
      return undefined;
    }
    d.resolve([{ hash: 'aaa', title: 'Первая' }, { hash: 'bbb', title: 'Вторая' }]);
    return tick().then(function () {
      var calls = focusCalls.filter(function (c) { return c.indexOf('focusIndex:') === 0; });
      check('downloads: фокус на раздачу из home, а не на первую строку',
            calls.length === 1 && calls[0] === 'focusIndex:downloads',
            calls.join(','));
      /* Иначе каждое автообновление (3 с) дёргало бы фокус назад, пока
         пользователь листает список. */
      var interval = null;
      for (var i = timers.length - 1; i >= 0; i -= 1) {
        if (typeof timers[i].fn === 'function' && timers[i].ms === 3000) { interval = timers[i]; break; }
      }
      if (!interval) {
        check('downloads: таймер автообновления запущен', false);
        return undefined;
      }
      interval.fn();
      var d2 = pending['torrents'];
      d2.resolve([{ hash: 'aaa', title: 'Первая' }, { hash: 'bbb', title: 'Вторая' }]);
      return tick().then(function () {
        var again = focusCalls.filter(function (c) { return c.indexOf('focusIndex:') === 0; });
        check('downloads: повторный опрос не забирает фокус обратно',
              again.length === 1, again.join(','));
        ORC.app.go('probe');
      });
    });
  })
  .then(function () {
    console.log('— replace: текущий экран размонтирован, нижний — нет —');
    life.mountA = 0; life.unmountA = 0; life.mountB = 0; life.unmountB = 0;
    ORC.app.go('life-a');
    ORC.app.go('life-b');
    check('replace: оба экрана смонтированы', life.mountA === 1 && life.mountB === 1,
          'a=' + life.mountA + ' b=' + life.mountB);
    /* Считаем размонтирования только от replace: переход go('life-b') по
       правилам размонтирует предыдущий экран — это не дефект. */
    life.unmountA = 0;
    life.unmountB = 0;
    ORC.app.replace('life-a');
    check('replace: текущий экран размонтирован', life.unmountB === 1,
          'unmountB=' + life.unmountB);
    check('replace: экран под ним не тронут', life.unmountA === 0,
          'unmountA=' + life.unmountA);
    check('replace: новый экран смонтирован', life.mountA === 2,
          'mountA=' + life.mountA);
    check('replace: текущий экран — заменённый', ORC.app.currentView() === 'life-a',
          String(ORC.app.currentView()));
  })
  .then(function () {
    console.log('— экран остаётся открытым: ответ рисуется —');
    return happy('home', {}, 'home', HOME_OK, 'Раздел');
  })
  .then(function () { return happy('files', {}, 'files', { entries: [] }, 'Файлы:'); })
  .then(function () { return happy('card', { id: 'm_1' }, 'catalogItem', { sources: [] }, 'Карточка'); })
  .then(function () { return happy('settings', {}, 'tvProfile', { model: 'UE49MU6100' }, 'Настройки'); })
  .then(function () {
    console.log('— ротация токена в Настройках (C15) —');
    savedServers.length = 0;
    lastConfirmYes = null;
    ORC.app.go('settings', {});
    var rotRow = null;
    var items = lists['settings'] && lists['settings'].items || [];
    for (var i = 0; i < items.length; i += 1) {
      if (items[i].id === 'rotate-token') { rotRow = items[i]; break; }
    }
    check('settings: пункт rotate-token присутствует', !!rotRow);
    if (!rotRow) { return undefined; }
    rotRow.action();
    check('settings: rotate-token запрашивает подтверждение', typeof lastConfirmYes === 'function');
    lastConfirmYes();
    var dRot = pending['tokenRotate'];
    check('settings: вызван ORC.api.tokenRotate()', !!dRot);
    ORC.app.go('probe');
    dRot.resolve({ token: 'rotated-secret-99' });
    return tick().then(function () {
      check('settings: новый токен сохранён в ORC.store.setServer',
            savedServers.length === 1 && savedServers[0].token === 'rotated-secret-99',
            JSON.stringify(savedServers));
      check('settings: отложенный ответ tokenRotate после ухода не перерисовывает чужой экран',
            subtreeText(layer('layer-view')).indexOf('PROBE') >= 0);
    });
  })
  .then(function () {
    console.log(bad === 0 ? '\nЖизненный цикл: все проверки пройдены (' + ok + ')'
                          : '\nЕСТЬ ПАДЕНИЯ (' + bad + ')');
    process.exit(bad === 0 ? 0 : 1);
  })
  ['catch'](function (e) {
    console.log('\nХАРНЕС УПАЛ: ' + (e && e.stack ? e.stack : e));
    process.exit(2);
  });
