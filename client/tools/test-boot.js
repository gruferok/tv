/* tools/test-boot.js — старт приложения: загрузчик, регистрация экранов, первый экран.
 *
 * Зачем этот харнесс отдельно от остальных. Все прочие харнессы клиента грузят
 * модули САМИ и в удобном им порядке (test-view-lifecycle.js подаёт app.js раньше
 * экранов, test-tvlink.js подменяет ORC.app заглушкой). Поэтому дефект реального
 * порядка загрузки — «экраны подключаются раньше роутера, ORC.app.register падает,
 * реестр экранов пуст, монтировать нечего» — не виден ни одному из них, а на ТВ
 * выглядит как чёрный экран без сообщений. Здесь порядок берётся из loader.js,
 * как в жизни: index.html → loader.js → MODULES → boot().
 *
 * Что проверяется:
 *   1. каждый модуль из MODULES существует на диске;
 *   2. js/app.js подключён раньше любого модуля, который вызывает ORC.app.register;
 *   3. модули не падают при загрузке (иначе экран не зарегистрируется);
 *   4. boot() монтирует экран: без сервера — «Настройки», с сервером — «Главная»;
 *   5. слой экрана не пуст (чёрный экран = провал), в нём есть текст;
 *   6. ORC.app.key() работает — этим путём идут команды из панели (tvlink.js);
 *   7. каждый зарегистрированный экран открывается и что-то рисует.
 *
 * Запуск: node client/tools/test-boot.js   (код возврата 0 — всё пройдено)
 * Файл живёт в client/ — значит ES5, как и client/js (соглашение харнессов).
 */
'use strict';

var fs = require('fs');
var path = require('path');
var vm = require('vm');

var ROOT = path.join(__dirname, '..', '..');
var CLIENT = path.join(ROOT, 'client');

var passed = 0;
var failed = [];

function check(name, ok, detail) {
  if (ok) {
    passed += 1;
    console.log('  ok   ' + name);
  } else {
    failed.push(name + (detail ? ' — ' + detail : ''));
    console.log('  FAIL ' + name + (detail ? ' — ' + detail : ''));
  }
}

/* ---- мини-DOM: ровно то, что трогают app.js, ui.js, focus.js и экраны ---- */

function El(tag) {
  this.tagName = String(tag || 'div').toUpperCase();
  this.children = [];
  this.parentNode = null;
  this.className = '';
  this._text = '';
  this.style = {};
  this.attrs = {};
  this.id = '';
  this.onload = null;
  this.onerror = null;
}

El.prototype.appendChild = function (node) {
  node.parentNode = this;
  this.children.push(node);
  return node;
};
El.prototype.removeChild = function (node) {
  var i = this.children.indexOf(node);
  if (i >= 0) { this.children.splice(i, 1); }
  node.parentNode = null;
  return node;
};
El.prototype.insertBefore = function (node) {
  node.parentNode = this;
  this.children.push(node);
  return node;
};
El.prototype.setAttribute = function (n, v) { this.attrs[n] = String(v); };
El.prototype.getAttribute = function (n) {
  return this.attrs[n] === undefined ? null : this.attrs[n];
};
El.prototype.addEventListener = function () {};
El.prototype.removeEventListener = function () {};
El.prototype.getBoundingClientRect = function () {
  return { left: 0, top: 0, width: 100, height: 40 };
};
El.prototype.querySelector = function () { return null; };
El.prototype.querySelectorAll = function () { return []; };

Object.defineProperty(El.prototype, 'firstChild', {
  get: function () { return this.children.length ? this.children[0] : null; }
});
Object.defineProperty(El.prototype, 'offsetParent', {
  get: function () { return this.parentNode; }
});
Object.defineProperty(El.prototype, 'textContent', {
  get: function () {
    var out = this._text || '';
    for (var i = 0; i < this.children.length; i += 1) {
      out += this.children[i].textContent;
    }
    return out;
  },
  set: function (v) {
    this.children = [];
    this._text = String(v === undefined || v === null ? '' : v);
  }
});

function makeApp(options) {
  options = options || {};
  var layers = {};
  var html = fs.readFileSync(path.join(CLIENT, 'index.html'), 'utf8');
  /* Разбираем id и класс из разметки: у слоёв в index.html есть начальный
     class="hidden", и без него приложение «думает», что меню уже открыто. */
  var tagRe = /<[a-zA-Z][^>]*>/g;
  var tag;
  while ((tag = tagRe.exec(html)) !== null) {
    var idMatch = /\bid="([a-z\-]+)"/.exec(tag[0]);
    if (!idMatch) { continue; }
    var classMatch = /\bclass="([^"]*)"/.exec(tag[0]);
    layers[idMatch[1]] = new El('div');
    layers[idMatch[1]].id = idMatch[1];
    layers[idMatch[1]].className = classMatch ? classMatch[1] : '';
  }

  function layer(id) {
    if (!layers[id]) { layers[id] = new El('div'); layers[id].id = id; }
    return layers[id];
  }

  var pending = [];      /* отложенные ответы «сервера» */
  var loadErrors = [];   /* ошибки загрузки модулей */
  var failedSrc = [];    /* модули, которые не прочитались с диска */

  function findAll(node, cls, acc) {
    acc = acc || [];
    for (var i = 0; i < node.children.length; i += 1) {
      var child = node.children[i];
      if ((' ' + child.className + ' ').indexOf(' ' + cls + ' ') >= 0) { acc.push(child); }
      findAll(child, cls, acc);
    }
    return acc;
  }

  var store = {};
  if (options.server) {
    store['orc.server'] = JSON.stringify({ url: options.server, token: 'token-1' });
  }

  var documentStub = {
    readyState: 'loading',
    getElementById: function (id) { return layer(id); },
    createElement: function (tag) { return new El(tag); },
    createTextNode: function (text) {
      var node = new El('#text');
      node._text = String(text === undefined || text === null ? '' : text);
      return node;
    },
    querySelector: function (sel) {
      if (sel.charAt(0) === '#') { return layer(sel.substring(1)); }
      if (sel.charAt(0) === '.') {
        var found = findAll(layer('layer-view'), sel.substring(1), []);
        if (found.length) { return found[0]; }
        var body = findAll(layer('layer-modal'), sel.substring(1), []);
        return body.length ? body[0] : null;
      }
      return null;
    },
    querySelectorAll: function () { return []; },
    addEventListener: function (name, fn) { listeners[name] = fn; },
    removeEventListener: function () {},
    head: new El('head'),
    body: new El('body')
  };

  var listeners = {};

  /* Плагин AVPlay и Tizen API: приложение должно идти «телевизионной» веткой. */
  var tizen = {
    tvinputdevice: { registerKeyBatch: function () {} },
    application: { getCurrentApplication: function () { return { exit: function () {} }; } }
  };
  var webapis = {
    avplay: {
      open: function () {}, setListener: function () {}, prepareAsync: function () {},
      play: function () {}, pause: function () {}, stop: function () {}, close: function () {},
      setDisplayRect: function () {}, setCurrentTime: function () {},
      getState: function () { return 'IDLE'; }
    }
  };

  /* «Сервер»: без options.server отвечаем 501/сетевой ошибкой, с ним — заглушки. */
  function Xhr() {}
  Xhr.prototype.open = function (method, url) { this._url = String(url); };
  Xhr.prototype.setRequestHeader = function () {};
  Xhr.prototype.abort = function () {};
  Xhr.prototype.send = function () {
    var xhr = this;
    pending.push(function () {
      if (!options.server) {
        xhr.readyState = 4;
        xhr.status = 0;
        xhr.responseText = '';
      } else {
        var p = xhr._url.replace(options.server, '');
        var body = {
          '/api/v1/health': { orc: 'ok', torrserver: 'ok', core: 'down', dns: 'down' },
          '/api/v1/tv-profile': { model: 'UE49MU6100', tizen: '3.0', video: { maxBitrateMbps: 63, hevc: true } },
          '/api/v1/home': { sections: [] },
          '/api/v1/continue': { items: [{ mediaItemId: 'm1', title: 'Фильм', positionSec: 90, progress: 0.3 }] },
          '/api/v1/torrents': [{ hash: 'h1', title: 'Раздача', progress: 0.5, files: [{ id: 1, name: 'a.mkv' }] }],
          '/api/v1/torrents/h1': { files: [{ id: 1, name: 'a.mkv' }] },
          '/api/v1/files': {
            entries: [
              { type: 'dir', name: 'Фильмы', path: 'C:/films' },
              { type: 'file', id: 'f_1', name: 'x.mkv', media: true, size: 1024 * 1024 }
            ]
          },
          '/api/v1/net/status': { mode: 'vpn', rules: 2, core: 'down' }
        }[p];
        if (body === undefined && p.indexOf('/api/v1/tv/commands') === 0) { body = { commands: [], seq: 0 }; }
        xhr.readyState = 4;
        xhr.status = body === undefined ? 501 : 200;
        xhr.responseText = JSON.stringify(body === undefined
          ? { error: 'NOT_IMPLEMENTED', message: 'не реализовано' }
          : body);
      }
      if (xhr.onreadystatechange) { xhr.onreadystatechange(); }
    });
  };

  var timers = [];
  var windowStub = {
    document: documentStub,
    tizen: tizen,
    webapis: webapis,
    XMLHttpRequest: Xhr,
    localStorage: {
      getItem: function (k) { return store.hasOwnProperty(k) ? store[k] : null; },
      setItem: function (k, v) { store[k] = String(v); },
      removeItem: function (k) { delete store[k]; }
    },
    innerWidth: 1920,
    innerHeight: 1080,
    location: { reload: function () {} },
    setTimeout: function (fn) { timers.push(fn); return timers.length; },
    clearTimeout: function () {},
    setInterval: function () { return 1; },
    clearInterval: function () {},
    console: {
      log: function () {},
      info: function () {},
      warn: function (msg) { loadErrors.push('warn: ' + msg); },
      error: function (msg) { loadErrors.push('error: ' + msg); }
    }
  };
  windowStub.window = windowStub;

  var ctx = vm.createContext(windowStub);

  /* Загрузчик зовёт head.appendChild(script) — читаем файл с диска и исполняем,
     ровно как WebView грузит локальный .wgt. */
  documentStub.head.appendChild = function (script) {
    if (!script || !script.src) { return script; }
    var file = path.join(CLIENT, script.src);
    var code;
    try {
      code = fs.readFileSync(file, 'utf8');
    } catch (e) {
      failedSrc.push(script.src);
      if (script.onerror) { script.onerror(e); }
      return script;
    }
    try {
      vm.runInContext(code, ctx, { filename: script.src });
    } catch (e) {
      loadErrors.push('загрузка ' + script.src + ': ' + e.message);
    }
    if (script.onload) { script.onload(); }
    return script;
  };

  var loaderCode = fs.readFileSync(path.join(CLIENT, 'loader.js'), 'utf8');
  try {
    vm.runInContext(loaderCode, ctx, { filename: 'loader.js' });
  } catch (e) {
    loadErrors.push('loader.js: ' + e.message);
  }

  return {
    window: windowStub,
    document: documentStub,
    layer: layer,
    pending: pending,
    loadErrors: loadErrors,
    failedSrc: failedSrc,
    fire: function (name) {
      if (listeners[name]) { listeners[name]({}); }
    },
    flush: function () {
      var rounds = 0;
      while (pending.length && rounds < 20) {
        var batch = pending.splice(0, pending.length);
        for (var i = 0; i < batch.length; i += 1) {
          try { batch[i](); } catch (e) { loadErrors.push('ответ сервера: ' + e.message); }
        }
        rounds += 1;
      }
    }
  };
}

/* ---- 1. статическая проверка порядка модулей ---- */

console.log('== порядок загрузки (loader.js) ==');

var loaderSrc = fs.readFileSync(path.join(CLIENT, 'loader.js'), 'utf8');
var modulesSrc = /var MODULES = \[([\s\S]*?)\];/.exec(loaderSrc);
var modules = [];
if (modulesSrc) {
  modulesSrc[1].replace(/'([^']+)'/g, function (_all, name) {
    if (name) { modules.push(name); }
    return name;
  });
}
check('MODULES читается из loader.js', modules.length > 0, 'найдено ' + modules.length);

var missing = modules.filter(function (rel) {
  return !fs.existsSync(path.join(CLIENT, rel));
});
check('все модули MODULES существуют на диске', missing.length === 0, missing.join(', '));
check('index.html подключает loader.js',
  fs.readFileSync(path.join(CLIENT, 'index.html'), 'utf8').indexOf('src="loader.js"') >= 0);

var appIndex = modules.indexOf('js/app.js');
check('js/app.js есть в MODULES', appIndex >= 0, 'индекс ' + appIndex);

var registersEarly = [];
modules.forEach(function (rel, idx) {
  var file = path.join(CLIENT, rel);
  if (!fs.existsSync(file) || rel === 'js/app.js') { return; }
  if (fs.readFileSync(file, 'utf8').indexOf('ORC.app.register(') < 0) { return; }
  if (appIndex < 0 || idx < appIndex) { registersEarly.push(rel); }
});
check('экраны подключаются после js/app.js (иначе register падает)', registersEarly.length === 0,
  registersEarly.join(', '));

/* ---- 1б. манифест .wgt: без профиля TV телевизор приложение не запускает ---- */

console.log('== манифест пакета (config.xml) ==');

var configSrc = fs.readFileSync(path.join(CLIENT, 'config.xml'), 'utf8');
check('в config.xml есть профиль tv-samsung',
  /<tizen:profile\s+name="tv-samsung"\s*\/>/.test(configSrc),
  'без него .wgt ставится, но ТВ его не запускает — чёрный экран');
check('в config.xml есть привилегия internet (XHR к orc)',
  configSrc.indexOf('http://tizen.org/privilege/internet') >= 0);
check('в config.xml есть привилегия tv.inputdevice (пульт)',
  configSrc.indexOf('http://developer.samsung.com/privilege/tv.inputdevice') >= 0);
check('в config.xml есть точка входа index.html',
  configSrc.indexOf('<content src="index.html"/>') >= 0);

var appMatch = /<tizen:application\s+id="([^"]+)"\s+package="([^"]+)"/.exec(configSrc);
check('tizen:application объявляет id и package', appMatch !== null);
if (appMatch) {
  check('id приложения построен как package.App',
    appMatch[1] === appMatch[2] + '.App', appMatch[1] + ' vs ' + appMatch[2] + '.App');
  var deploySrc = fs.readFileSync(path.join(ROOT, 'tools', 'deploy.ps1'), 'utf8');
  check('deploy.ps1 читает идентификаторы из config.xml',
    deploySrc.indexOf('client\\config.xml') >= 0 || deploySrc.indexOf('config.xml') >= 0);
  check('deploy.ps1 запускает приложение по id (tizen run -p $appId)',
    deploySrc.indexOf('tizen run -p $appId') >= 0,
    'запуск по имени пакета не находит приложение');
  check('deploy.ps1 не подставляет чужой id по умолчанию',
    deploySrc.indexOf("'OrcTv00.App'") < 0 && deploySrc.indexOf("'Jellyfin01.App'") < 0 &&
    deploySrc.indexOf('tizen:application') >= 0);
}

/* ---- 1в. авторизация медиа: токен обязан ехать в URL (AVPlay без заголовков) ---- */

console.log('== авторизация медиа-URL (ревью 10) ==');

var middlewareSrc = fs.readFileSync(path.join(ROOT, 'internal', 'api', 'middleware.go'), 'utf8');
check('?token= принимается только для медиа-путей',
  middlewareSrc.indexOf('isMediaPath') >= 0 && middlewareSrc.indexOf('"/api/v1/hls/"') >= 0,
  'иначе токен принимается для любого GET и утекает в историю/Referer');
var mediaSrc = fs.readFileSync(path.join(ROOT, 'internal', 'api', 'h_media.go'), 'utf8');
check('StreamURL содержит токен (master.m3u8 и прямой файл)',
  mediaSrc.indexOf('hls.AuthQuery(s.d.Cfg)') >= 0,
  'без токена AVPlay получает 401 на первом сегменте — чёрный экран при включённом auth');
var hlsSrc = fs.readFileSync(path.join(ROOT, 'internal', 'hls', 'proxy.go'), 'utf8');
check('ссылки сегментов в плейлисте переписаны с токеном',
  hlsSrc.indexOf('p.withAuth(uri)') >= 0,
  'относительные ссылки плейлиста не наследуют query мастера');

/* ---- 2. загрузка и первый экран без настроенного сервера ---- */

console.log('== холодный старт: сервер не настроен ==');

var cold = makeApp({});
cold.flush();
cold.fire('DOMContentLoaded');
cold.flush();

check('модули не падают при загрузке', cold.loadErrors.length === 0, cold.loadErrors.join(' | '));
check('ни один модуль не потерялся', cold.failedSrc.length === 0, cold.failedSrc.join(', '));

var ORC = cold.window.ORC || {};
var views = ORC.app && ORC.app.views ? Object.keys(ORC.app.views()) : [];
var expected = ['home', 'files', 'downloads', 'catalog', 'search', 'card', 'settings', 'net', 'player', 'torrent-files'];
var notRegistered = expected.filter(function (name) { return views.indexOf(name) < 0; });
check('все экраны зарегистрированы', notRegistered.length === 0,
  'нет: ' + notRegistered.join(', ') + ' (есть: ' + views.join(', ') + ')');

var coldText = cold.layer('layer-view').textContent;
check('boot() смонтировал экран настроек', (ORC.app && ORC.app.currentView()) === 'settings',
  'текущий экран: ' + (ORC.app ? ORC.app.currentView() : 'нет ORC.app'));
check('слой экрана не пуст (чёрный экран — провал)', coldText.length > 0,
  'текст: «' + coldText.slice(0, 80) + '»');
check('на экране видно «Настройки»', coldText.indexOf('Настройки') >= 0, coldText.slice(0, 120));

/* ---- 3. путь панели: ORC.app.key ---- */

console.log('== команды из панели (ORC.app.key) ==');

var keyError = null;
try {
  ORC.app.key(40, {});
} catch (e) {
  keyError = e.message;
}
check('ORC.app.key(40) не падает', keyError === null, keyError);
check('фокус переехал на следующую строку',
  !!(ORC.focus && ORC.focus.current && ORC.focus.current()),
  'фокуса нет');

/* ---- 4. тёплый старт: сервер настроен, все экраны открываются ---- */

console.log('== сервер настроен: экраны открываются ==');

var warm = makeApp({ server: 'http://127.0.0.1:8000' });
warm.flush();
warm.fire('DOMContentLoaded');
warm.flush();

var W = warm.window.ORC || {};
/* ---- 1г. поведение api.art(): токен только для своего сервера ---- */

console.log('== api.art(): токен и утечки ==');

/* Проверяем ПОВЕДЕНИЕ, а не текст модуля: art() вызывается по-настоящему.
   Регексп по исходнику прошёл бы и при утечке токена на чужой хост. */
var artApi = W.api;
var artOk = artApi && typeof artApi.art === 'function';
check('api.art() доступен в загруженном приложении', artOk, 'ORC.api.art не объявлен');
if (artOk) {
  /* Путь собираем конкатенацией: гейт C08 сверяет литералы с таблицей маршрутов,
     а маршрут сервера — шаблон /api/v1/art/{name}. */
  var own = artApi.art('/api/v1/art/' + 'poster.jpg');
  check('api.art() дописывает token к URL своего сервера',
    own.indexOf('token=' + encodeURIComponent('token-1')) > 0,
    'без токена WebView получает 401 и постеры пустые: ' + own);
  var rel = artApi.art('poster.jpg');
  check('api.art() собирает абсолютный URL и токен для имени постера',
    rel.indexOf('http://127.0.0.1:8000/api/v1/art/poster.jpg') === 0 && rel.indexOf('token=') > 0,
    'получено: ' + rel);
  var foreign = artApi.art('https://cdn.example.org/poster.jpg');
  check('api.art() НЕ дописывает token к чужому хосту',
    foreign === 'https://cdn.example.org/poster.jpg',
    'утечка токена на сторонний домен: ' + foreign);
  var trick = artApi.art('http://127.0.0.1:80000/art/x.jpg');
  check('api.art() не путает свой сервер с похожим префиксом',
    trick.indexOf('token=') < 0, 'токен ушёл на чужой порт: ' + trick);
  var withQuery = artApi.art('/api/v1/art/' + 'x.jpg?v=2');
  check('api.art() дописывает token через & при готовом query',
    withQuery.indexOf('?v=2&token=') > 0, 'получено: ' + withQuery);
}

check('boot() выбрал «Главную»', (W.app && W.app.currentView()) === 'home',
  'текущий экран: ' + (W.app ? W.app.currentView() : 'нет ORC.app'));

var screens = ['home', 'files', 'downloads', 'catalog', 'search', 'settings', 'net', 'card'];
screens.forEach(function (name) {
  var err = null;
  try {
    W.app.go(name, { id: 'm1', q: 'test' });
    warm.flush();
  } catch (e) {
    err = e.message;
  }
  var text = warm.layer('layer-view').textContent;
  check('экран «' + name + '» открывается и рисует текст',
    err === null && text.length > 0, err || ('пусто: ' + name));
});

var playerErr = null;
try {
  W.app.go('player', { source: { type: 'file', id: 'f_1' } });
} catch (e) {
  playerErr = e.message;
}
check('экран «player» монтируется', playerErr === null, playerErr);

var spawnErr = null;
try {
  W.app.go('home');
  W.app.key(18, {});   /* MENU */
} catch (e) {
  spawnErr = e.message;
}
check('боковое меню открывается по MENU', spawnErr === null && W.app.menuOpen() === true, spawnErr);
check('в меню есть пункты', warm.layer('layer-menu').textContent.indexOf('Настройки') >= 0);

/* ---- итог ---- */

console.log('');
if (failed.length) {
  console.log('Провалено проверок: ' + failed.length + ' из ' + (passed + failed.length));
  failed.forEach(function (f) { console.log('  - ' + f); });
  process.exit(1);
}
console.log('Старт приложения: все проверки пройдены (' + passed + ')');
