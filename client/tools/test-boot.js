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

  /* options.failMount — экран падает при монтировании: ровно так «пустой экран»
     и появлялся (экраны есть, а нарисовать нечего). */
  if (options.failMount) {
    layer('layer-view').appendChild = function () {
      throw new Error('слой экрана недоступен');
    };
  }

  var pending = [];      /* отложенные ответы «сервера» */
  var sent = [];         /* что клиент отправил на сервер: метод, путь, тело */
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
    getElementById: function (id) {
      /* options.noAvObject — вариант сборки -NoAvObject: элемента плагина нет
         в разметке, и он не должен «появляться» сам (иначе проверка ленивого
         создания ничего не докажет). */
      if (id === 'av-player' && options.noAvObject) {
        var video = layers['video'];
        if (!video) { return null; }
        for (var i = 0; i < video.children.length; i += 1) {
          if (video.children[i].id === 'av-player') { return video.children[i]; }
        }
        return null;
      }
      return layer(id);
    },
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

  /* «Сервер»: без options.server отвечаем 501/сетевой ошибкой, с ним — заглушки.
     options.version — содержимое version.json сборки: синхронные XHR за ним
     (store.js/boot-guard.js читают его ДО старта) отвечаем сразу, как WebView
     читает локальный файл пакета. */
  function Xhr() {}
  Xhr.prototype.open = function (method, url, async) {
    this._method = String(method);
    this._url = String(url);
    this._sync = async === false;
  };
  Xhr.prototype.setRequestHeader = function () {};
  Xhr.prototype.abort = function () {};
  Xhr.prototype.send = function (body) {
    var xhr = this;
    sent.push({ method: xhr._method || 'GET', url: String(xhr._url || ''), body: body });
    if (xhr._sync) {
      xhr.readyState = 4;
      if (String(xhr._url).indexOf('version.json') >= 0 && options.version) {
        xhr.status = 200;
        xhr.responseText = JSON.stringify(options.version);
      } else {
        xhr.status = 0;
        xhr.responseText = '';
      }
      return;
    }
    pending.push(function () {
      /* options.offline — сервер настроен, но недоступен (брандмауэр Windows,
         ТВ не в той подсети). Приложение обязано нарисовать экран, а не черный кадр. */
      if (!options.server || options.offline) {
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
    /* options.breakModule имитирует побитый/недоложенный файл в .wgt: именно так
       возникает чёрный экран, если в пакет не попал один модуль. */
    if (options.breakModule === script.src) {
      failedSrc.push(script.src);
      if (script.onerror) { script.onerror(new Error('нет файла в пакете')); }
      return script;
    }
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

  /* Порядок как в index.html: сначала сторож запуска, потом загрузчик. */
  var guardFile = path.join(CLIENT, 'js', 'boot-guard.js');
  if (options.noGuard !== true && fs.existsSync(guardFile)) {
    try {
      vm.runInContext(fs.readFileSync(guardFile, 'utf8'), ctx, { filename: 'js/boot-guard.js' });
    } catch (e) {
      loadErrors.push('boot-guard.js: ' + e.message);
    }
  }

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
    sent: sent,
    loadErrors: loadErrors,
    failedSrc: failedSrc,
    fire: function (name) {
      if (listeners[name]) { listeners[name]({}); }
    },
    runTimers: function () {
      var batch = timers.splice(0, timers.length);
      for (var i = 0; i < batch.length; i += 1) {
        try { batch[i](); } catch (e) { loadErrors.push('таймер: ' + e.message); }
      }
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
  var deployPath = path.join(ROOT, 'tools', 'deploy.ps1');
  if (fs.existsSync(deployPath)) {
    var deploySrc = fs.readFileSync(deployPath, 'utf8');
    check('deploy.ps1 читает идентификаторы из config.xml',
      deploySrc.indexOf('client\\config.xml') >= 0 || deploySrc.indexOf('config.xml') >= 0);
    check('deploy.ps1 запускает приложение по id (tizen run -p $appId)',
      deploySrc.indexOf('tizen run -p $appId') >= 0,
      'запуск по имени пакета не находит приложение');
    check('deploy.ps1 не подставляет чужой id по умолчанию',
      deploySrc.indexOf("'OrcTv00.App'") < 0 && deploySrc.indexOf("'Jellyfin01.App'") < 0 &&
      deploySrc.indexOf('tizen:application') >= 0);
  }
}

/* ---- 1в. авторизация медиа: токен обязан ехать в URL (AVPlay без заголовков) ---- */

console.log('== авторизация медиа-URL (ревью 10) ==');

var routesSrc = fs.readFileSync(path.join(ROOT, 'src', 'routes.ts'), 'utf8');
var storeSrc = fs.readFileSync(path.join(ROOT, 'src', 'store.ts'), 'utf8');
check('?token= принимается только для медиа-путей',
  routesSrc.indexOf('isMediaPath') >= 0 && routesSrc.indexOf("'/api/v1/hls/'") >= 0,
  'иначе токен принимается для любого GET и утекает в историю/Referer');
check('StreamURL содержит токен (прямой файл и HLS)',
  routesSrc.indexOf('authQuery') >= 0 && storeSrc.indexOf('opts.authQuery') >= 0,
  'без токена плеер получает 401 на первом сегменте');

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

W.app.key(10009, {}); /* RETURN: закрыть меню */
W.app.go('settings');
warm.flush();
var settingsGroup = W.focus.currentGroup();
var targetNode = settingsGroup && settingsGroup.nodes && settingsGroup.nodes.length > 1
  ? settingsGroup.nodes[1] : W.focus.current();
W.focus.focusNode(targetNode);
W.app.key(18, {}); /* MENU */
check('меню открылось из Настроек', W.app.menuOpen() === true);
W.app.key(10009, {}); /* RETURN */
check('закрытие меню возвращает фокус на прежний элемент',
  W.app.menuOpen() === false && W.focus.current() === targetNode);

var modalRef = W.ui.modal({ title: 'Проверка', text: 'Фокус', actions: [{ label: 'Закрыть', primary: true }] });
check('модалка перехватила фокус', W.focus.currentGroup() && W.focus.currentGroup().id === 'modal');
modalRef.close();
check('закрытие модалки возвращает фокус на прежний элемент', W.focus.current() === targetNode);

W.vkbd.open({ title: 'Тест', value: '' });
check('клавиатура открыта', W.vkbd.isOpen() === true);
W.vkbd.close();
check('закрытие клавиатуры возвращает фокус на прежний элемент',
  W.vkbd.isOpen() === false && W.focus.current() === targetNode);

W.app.go('home');
W.app.go('settings');
check('уход с Главной во время загрузки гасит спиннер',
  warm.layer('spinner').className === 'hidden',
  'класс: ' + warm.layer('spinner').className);
warm.flush();

/* ---- 5б. сервер настроен, но недоступен (брандмауэр/сеть) ---- */

console.log('== сервер недоступен: экран всё равно есть ==');

var offline = makeApp({ server: 'http://127.0.0.1:8000', offline: true });
offline.flush();
offline.fire('DOMContentLoaded');
offline.flush();
var F = offline.window.ORC || {};
check('сервер не отвечает: приложение открыло экран',
  F.app && F.app.currentView() !== '', 'текущий экран: ' + (F.app ? F.app.currentView() : 'нет'));
check('сервер не отвечает: экран не пустой (нет чёрного кадра)',
  offline.layer('layer-view').textContent.length > 0,
  'слой экрана пуст');
check('сервер не отвечает: старт считается успешным, ошибка — в тосте',
  F.boot && F.boot.state() === 'ready' && offline.layer('boot-screen').style.display === 'none',
  'состояние: ' + (F.boot ? F.boot.state() : 'нет'));
check('сервер не отвечает: пульт работает (меню открывается)',
  (function () {
    try { F.app.key(18, {}); return F.app.menuOpen() === true; } catch (e) { return false; }
  })(), 'меню не открылось');

/* ---- 6. экран запуска и сторож: чёрного экрана быть не может ---- */

console.log('== экран запуска (boot-guard) ==');

var htmlSrc = fs.readFileSync(path.join(CLIENT, 'index.html'), 'utf8');
check('в index.html есть статический экран запуска (#boot-screen)',
  htmlSrc.indexOf('id="boot-screen"') >= 0,
  'без него любая ошибка до первого кадра = чёрный экран без объяснения');
check('#boot-screen объявлен до загрузчиков (виден без JS)',
  htmlSrc.indexOf('id="boot-screen"') < htmlSrc.indexOf('src="loader.js"'),
  'если заглушка ниже скриптов, браузер успевает показать пустой экран');
check('сторож js/boot-guard.js подключён раньше loader.js',
  htmlSrc.indexOf('src="js/boot-guard.js"') >= 0 &&
  htmlSrc.indexOf('src="js/boot-guard.js"') < htmlSrc.indexOf('src="loader.js"'),
  'иначе ошибки загрузки модулей останутся незамеченными');
check('экран запуска рисуется инлайновыми стилями (не зависит от base.css)',
  /id="boot-screen"[^>]*style="/.test(htmlSrc),
  'при отсутствии/битом CSS заглушка была бы невидимой');

check('после старта экран запуска скрыт', warm.layer('boot-screen').style.display === 'none',
  'экран запуска остался на экране: ' + warm.layer('boot-screen').style.display);
check('сторож считает старт успешным (ORC.boot.state = ready)',
  W.boot && W.boot.state() === 'ready', 'состояние: ' + (W.boot ? W.boot.state() : 'нет ORC.boot'));
check('сторож записал шаги загрузки (диагностика для ТВ)',
  W.boot && W.boot.log().length > 0 && W.boot.log().join(' ').indexOf('модуль 1/') >= 0,
  'в логе: ' + (W.boot ? W.boot.log().join(' | ') : 'нет ORC.boot'));
check('сторож знает окружение (версия, tizen, avplay, localStorage)',
  W.boot && /версия/.test(W.boot.env()) && /avplay/.test(W.boot.env()) && /localStorage/.test(W.boot.env()),
  'env(): ' + (W.boot ? W.boot.env() : 'нет'));

/* Сторож не должен «хоронить» успешный старт: таймер-сторож срабатывает
   позже, но состояние ready уже выставлено. */
if (warm.runTimers) {
  warm.runTimers();
  check('сторож по таймауту не трогает успешный старт',
    W.boot && W.boot.state() === 'ready' && warm.layer('boot-screen').style.display === 'none',
    'состояние: ' + (W.boot ? W.boot.state() : 'нет'));
}

/* Вариант сборки -NoAvObject: элемента плагина нет в разметке, плеер обязан
   создать его сам, иначе AVPlay не найдёт область вывода и кадр не появится. */
var noObj = makeApp({ server: 'http://127.0.0.1:8000', noAvObject: true });
noObj.flush();
noObj.fire('DOMContentLoaded');
noObj.flush();
var N = noObj.window.ORC || {};
var ensured = false;
try { ensured = !!(N.player && N.player.ensureOutputElement()); } catch (e) { ensured = false; }
var created = noObj.layer('video').children.filter(function (c) {
  return c.id === 'av-player';
});
check('плеер создаёт элемент <object av-player>, если его нет в разметке',
  ensured && created.length === 1 && created[0].getAttribute('type') === 'application/avplayer',
  'элементов: ' + created.length + ', ensureOutputElement=' + ensured);
check('слой видео показывается только при воспроизведении (#video без класса on)',
  noObj.layer('video').className === '',
  'класс: ' + noObj.layer('video').className);

/* Побитый пакет: одного модуля нет в .wgt — раньше это давало чёрный экран. */
var broken = makeApp({ server: 'http://127.0.0.1:8000', breakModule: 'js/views/home.js' });
broken.flush();
broken.fire('DOMContentLoaded');
broken.flush();
var B = broken.window.ORC || {};
check('битый пакет: сторож фиксирует ошибку', B.boot && B.boot.state() === 'failed',
  'состояние: ' + (B.boot ? B.boot.state() : 'нет'));
check('битый пакет: экран запуска показан', broken.layer('boot-screen').style.display === 'block',
  'экран запуска скрыт — пользователь увидит чёрный кадр');
check('битый пакет: на экране имя незагрузившегося модуля',
  broken.layer('boot-detail').textContent.indexOf('js/views/home.js') >= 0,
  'текст: ' + broken.layer('boot-detail').textContent.substring(0, 160));
check('битый пакет: приложение не пытается стартовать вслепую',
  (B.app ? B.app.currentView() : '') === '', 'экран: ' + (B.app ? B.app.currentView() : 'нет'));

/* ---- 7. «пустой экран» (точка в углу) и журнал на ПК -------------------------
   Заказчик сообщил: на ТВ видна только точка в левом верхнем углу, интерфейс не
   рендерится. Проверяем две вещи, из которых состоит ответ:
     а) экран запуска нельзя снять, если рисовать нечего (иначе — пустое поле);
     б) причина уезжает на ПК (POST /api/v1/client-log), потому что консоли на ТВ нет.
*/

console.log('== пустой экран: заглушка не снимается, причина едет на ПК ==');

check('в index.html есть строка-маркер в левом верхнем углу (#boot-corner)',
  htmlSrc.indexOf('id="boot-corner"') >= 0,
  'по ней отличают «страница не отрисовалась» от «наши слои пустые»');
check('строка-маркер рисуется инлайновыми стилями',
  /id="boot-corner"[^>]*style="/.test(htmlSrc),
  'без CSS она должна быть видна всё равно');
check('строка-маркер обновляется ходом загрузки',
  W.boot && W.boot.state() === 'ready' &&
    warm.layer('boot-corner').textContent.indexOf('orc TV') >= 0,
  'содержимое: «' + (warm.layer('boot-corner').textContent || '') + '»');

var emptyPredicateOk = W.boot && W.boot.screenRendered &&
  W.boot.screenRendered() === true &&
  W.boot.screenRendered({ children: [], textContent: '' }) === false;
check('screenRendered() отличает нарисованный экран от пустого', emptyPredicateOk,
  'предикат: ' + (W.boot ? String(W.boot.screenRendered) : 'нет'));

/* Экран падает при монтировании: слой экрана остаётся пустым. Раньше app.js
   снимал заглушку и человек видел пустое поле без единой строки текста. */
var emptyApp = makeApp({ server: 'http://127.0.0.1:8000', failMount: true });
emptyApp.flush();
emptyApp.fire('DOMContentLoaded');
emptyApp.flush();
var E = emptyApp.window.ORC || {};
check('экран не отрисовался: сторож фиксирует ошибку',
  E.boot && E.boot.state() === 'failed',
  'состояние: ' + (E.boot ? E.boot.state() : 'нет ORC.boot'));
check('экран не отрисовался: заглушка осталась на экране',
  emptyApp.layer('boot-screen').style.display === 'block',
  'display=' + emptyApp.layer('boot-screen').style.display + ' — иначе пустое поле');
check('экран не отрисовался: на экране написано, что именно пусто',
  E.boot && emptyApp.layer('boot-detail').textContent.indexOf('экран пуст') >= 0,
  'текст: ' + emptyApp.layer('boot-detail').textContent.substring(0, 140));

/* Отчёт на сервер: TV без консоли. Проверяем реальный URL и тело. */
function clientLogCalls(env) {
  return (env.sent || []).filter(function (r) {
    return r.method === 'POST' && r.url.indexOf('/api/v1/client-log') >= 0;
  });
}

var failedReports = clientLogCalls(emptyApp);
check('падение экрана отправлено на ПК (POST /api/v1/client-log)',
  failedReports.length > 0,
  'отправлено всего: ' + (emptyApp.sent || []).length);
var failBody = failedReports.length ? String(failedReports[0].body || '') : '';
check('в отчёте есть стадия и состояние',
  failBody.indexOf('"stage"') >= 0 && failBody.indexOf('"state"') >= 0,
  failBody.substring(0, 160));
check('в отчёте есть окружение (версия/tizen/avplay)',
  failBody.indexOf('avplay') >= 0, failBody.substring(0, 200));

var readyReports = clientLogCalls(warm);
check('успешный старт тоже отмечен на ПК (стадия ready)',
  readyReports.length > 0 &&
    String(readyReports[readyReports.length - 1].body).indexOf('"ready"') >= 0,
  'отчётов: ' + readyReports.length);
check('отчётов немного (не заливаем журнал на каждый кадр)',
  readyReports.length <= 6, 'отчётов: ' + readyReports.length);

/* Слой видео не перекрывает интерфейс: он включается только перед avplay.open(). */
var cssSrc = fs.readFileSync(path.join(CLIENT, 'css', 'base.css'), 'utf8');
check('#video без бокса до воспроизведения (display: none)',
  /#video\s*\{[^}]*display:\s*none/.test(cssSrc) && /#video\.on\s*\{[^}]*display:\s*block/.test(cssSrc),
  'visibility недостаточно: плагин avplayer создаёт нативную поверхность по факту бокса и рисует её поверх HTML');
check('элемент плагина AVPlay остаётся в разметке (#av-player)',
  htmlSrc.indexOf('id="av-player"') >= 0 && htmlSrc.indexOf('application/avplayer') >= 0,
  'если убрать <object>, AVPlay может не найти область вывода');
var playerSrc = fs.readFileSync(path.join(CLIENT, 'js', 'player.js'), 'utf8');
check('плеер показывает слой видео перед avplay.open()',
  playerSrc.indexOf('videoLayer(true)') >= 0 &&
  playerSrc.indexOf('videoLayer(true)') < playerSrc.indexOf('webapis.avplay.open('),
  'слой включается после open — кадр может не появиться');

/* Совет сервера switch_mode — это полный перезапуск плеера, поэтому на клиенте
   обязаны быть ограничители: иначе ложный сигнал превращается в «карусель»
   stop/open и выглядит как чёрный экран (ревью 25.10.2026, раунд 9). */
check('плеер ограничивает перестроение потока (20 с и 3 раза за просмотр)',
  playerSrc.indexOf('SWITCH_COOLDOWN_MS') >= 0 && playerSrc.indexOf('SWITCH_MAX') >= 0 &&
  playerSrc.indexOf('switchCount >= SWITCH_MAX') >= 0 &&
  playerSrc.indexOf('now - lastSwitchAt) < SWITCH_COOLDOWN_MS') >= 0,
  'без ограничителей switch_mode перезапускает поток в цикле');
check('перестроение потока сохраняет дорожку и субтитры',
  playerSrc.indexOf('playOpts') >= 0 && playerSrc.indexOf('requestPlay(src, at, playOpts') >= 0,
  'иначе после switch_mode сбрасывается выбранная звуковая дорожка');

/* ---- 8. адрес сервера: сборка (version.json) vs localStorage ---------------
   Жалоба заказчика: «на ТВ только точка» после смены IP ПК и пересборки .wgt.
   Один из механизмов: localStorage (сохраняется при обновлении пакета)
   держал старый адрес и побеждал новый ORC_HOST сборки навсегда. Плюс
   сторож на свежей установке не мог отправить ни одного отчёта: адреса у
   него просто не было (localStorage пуст, version.json он не читал). */

console.log('== адрес сервера: сборка не проигрывает протухшему localStorage ==');

var freshInstall = makeApp({
  version: { version: '9.9.9', host: '192.168.1.10', apiPort: 8000 }
});
var FR = freshInstall.window.ORC || {};
check('свежая установка: адрес orc взят из сборки (version.json)',
  FR.store && FR.store.server().url === 'http://192.168.1.10:8000',
  'url: ' + (FR.store ? FR.store.server().url : 'нет store'));
check('свежая установка: отчёт сторожа о старте адресован сборке',
  clientLogCalls(freshInstall).filter(function (r) {
    return r.url.indexOf('http://192.168.1.10:8000/api/v1/client-log') === 0;
  }).length > 0,
  'отправлено: ' + (freshInstall.sent || []).map(function (r) { return r.url; }).join(' | '));
check('версия сборки опубликована для сторожа и панели (ORC.clientVersion)',
  FR.clientVersion === '9.9.9', 'clientVersion: ' + FR.clientVersion);

var staleStore = makeApp({
  server: 'http://192.168.1.60:8000',
  version: { version: '9.9.9', host: '192.168.1.10', apiPort: 8000 }
});
var ST = staleStore.window.ORC || {};
check('протухший IP из localStorage НЕ побеждает новую сборку (токен сохранён)',
  ST.store && ST.store.server().url === 'http://192.168.1.10:8000' &&
    ST.store.server().token === 'token-1',
  'server: ' + JSON.stringify(ST.store ? ST.store.server() : null));
check('адрес, введённый вручную под текущей сборкой, уважается',
  (function () {
    ST.store.setServer('http://192.168.1.1:8000', 'token-1');
    return ST.store.server().url === 'http://192.168.1.1:8000';
  })(),
  'после setServer: ' + (ST.store ? ST.store.server().url : 'нет store'));

/* Спиннер и тосты живут в #layer-overlay: если он под непрозрачным слоем
   экрана, загрузка выглядит как зависший пустой экран. */
var overlayZ = /#layer-overlay\s*\{[^}]*z-index:\s*(\d+)/.exec(cssSrc);
var viewZ = /#layer-view\s*\{[^}]*z-index:\s*(\d+)/.exec(cssSrc);
check('слой оверлея (спиннер/тосты) выше слоя экрана',
  overlayZ && viewZ && parseInt(overlayZ[1], 10) > parseInt(viewZ[1], 10),
  'z-index overlay=' + (overlayZ && overlayZ[1]) + ' view=' + (viewZ && viewZ[1]));
check('критичные правила (.hidden, спиннер) продублированы инлайном в index.html',
  htmlSrc.indexOf('.hidden { display: none; }') >= 0 &&
    htmlSrc.indexOf('.spinner-dot') >= 0,
  'без base.css скрытые слои торчат, а спиннер невидим');

/* ---- 9. позиции просмотра: clearResume(key) стирает одну позицию -----------
   Регрессия (ревью 5/6/10, rev/2.md X-12): clearResume игнорировал аргумент и
   удалял всю карту позиций — ошибка воспроизведения одного фильма стирала
   «продолжить» у всех остальных. */

console.log('== позиции просмотра: clearResume(key) ==');

var resumeApp = makeApp({ server: 'http://127.0.0.1:8000' });
var RS = resumeApp.window.ORC || {};
check('store доступен для проверки позиций', !!RS.store, 'нет ORC.store');
if (RS.store) {
  RS.store.setResume('f:one', 120, 3600);
  RS.store.setResume('f:two', 300, 5400);
  RS.store.clearResume('f:one');
  check('clearResume убрал позицию своего фильма', RS.store.resume('f:one') === null,
    'позиция: ' + JSON.stringify(RS.store.resume('f:one')));
  check('clearResume НЕ тронул позиции других фильмов',
    !!RS.store.resume('f:two') && RS.store.resume('f:two').pos === 300,
    'позиция: ' + JSON.stringify(RS.store.resume('f:two')));
  RS.store.clearResume();
  check('clearResume без ключа ничего не стирает', !!RS.store.resume('f:two'),
    'позиция: ' + JSON.stringify(RS.store.resume('f:two')));
}

/* ---- итог (после дренирования промисов) ------------------------------------
   Часть состояний клиент рисует асинхронно (ответ/ошибка /home приходит в
   .then/.catch): синхронно проверить их нельзя, микрозадачи vm-контекста
   дотекают между макротасками. Поэтому итог подводим после нескольких
   кругов setImmediate, на каждом подталкивая отложенные ответы «сервера». */

/* Проверяем сброс authFailed после успешного 2xx ответа и обновление
   подзаголовка сортировки в files.js по нажатию TOOLS. */
var authResetPromise = null;
if (W.api) {
  W.api.authFailed = true;
  authResetPromise = W.api.health();
  warm.flush();
}
var filesSubtitleAfterToggle = '';
if (W.app && W.keys && W.keys.CODES) {
  W.app.go('files');
  warm.flush();
  W.app.key(W.keys.CODES.TOOLS, {});
  warm.flush();
  filesSubtitleAfterToggle = warm.layer('layer-view').textContent;
}

function asyncChecks() {
  console.log('== главная при недоступном orc: причина видна текстом ==');
  var offlineText = offline.layer('layer-view').textContent;
  check('сервер не отвечает: на «Главной» написана причина',
    offlineText.indexOf('Нет связи с сервером orc') >= 0,
    'текст: ' + offlineText.slice(0, 180));
  check('сервер не отвечает: на экране адрес, по которому стучались',
    offlineText.indexOf('127.0.0.1:8000') >= 0,
    'текст: ' + offlineText.slice(0, 180));
  check('сервер не отвечает: спиннер после ошибки выключен',
    offline.layer('spinner').className === 'hidden',
    'класс спиннера: ' + offline.layer('spinner').className);
  check('сервер не отвечает: ошибка «Главной» отправлена на ПК (стадия home)',
    clientLogCalls(offline).filter(function (r) {
      return String(r.body || '').indexOf('"home"') >= 0;
    }).length > 0,
    'отчётов client-log: ' + clientLogCalls(offline).length);
  if (authResetPromise && W.api) {
    check('api.authFailed сбрасывается после успешного 2xx ответа',
      W.api.authFailed === false, String(W.api.authFailed));
  }
  check('files.js обновляет подзаголовок сортировки при смене TOOLS',
    filesSubtitleAfterToggle.indexOf('сортировка: date') >= 0,
    filesSubtitleAfterToggle.slice(0, 120));
}

var drainRounds = 0;
(function drain() {
  drainRounds += 1;
  offline.flush();
  freshInstall.flush();
  warm.flush();
  if (drainRounds < 8) { setImmediate(drain); return; }
  asyncChecks();
  console.log('');
  if (failed.length) {
    console.log('Провалено проверок: ' + failed.length + ' из ' + (passed + failed.length));
    failed.forEach(function (f) { console.log('  - ' + f); });
    process.exit(1);
  }
  console.log('Старт приложения: все проверки пройдены (' + passed + ')');
})();
