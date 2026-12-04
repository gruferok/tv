/* Headless-проверка веб-морды (web/app.js) — node, без браузера.
 *
 * Зачем: морда — главная поверхность управления с ПК (docs/12 §5), а её ошибки
 * не видны ни в Go-коде, ни в клиенте ТВ. Харнесс поднимает минимальный DOM,
 * подменяет fetch и window.orc и прогоняет поведение, которое легко сломать
 * правками: тосты (варианты и таймер), занятость кнопок, статусы-пилюли,
 * фильтр раздач, терминальную строку и ленту данных, экранирование.
 *
 * Запуск: node client/tools/test-web-app.js
 */
'use strict';

var fs = require('fs');
var path = require('path');
var vm = require('vm');

var APP = path.join(__dirname, '..', '..', 'web', 'app.js');

/* ---- минимальный DOM ---- */

function El(id) {
  this.id = id;
  this.children = [];
  this.attrs = {};
  this.className = '';
  this.checked = false;
  this.value = '';
  this.disabled = false;
  this.textContent = '';
  this.innerHTML = '';
  this.style = {};
  this.tagName = 'DIV';
  this.onclick = null;
}
El.prototype.getAttribute = function (n) {
  return this.attrs[n] === undefined ? null : this.attrs[n];
};
El.prototype.setAttribute = function (n, v) { this.attrs[n] = String(v); };
El.prototype.removeAttribute = function (n) { delete this.attrs[n]; };
El.prototype.addEventListener = function () {};
El.prototype.querySelectorAll = function () { return []; };
El.prototype.querySelector = function () { return new El('sub'); };

var IDS = ['token', 'save-token', 'status', 'sys-state', 'sys-ver', 'sys-uptime',
  'sys-latency', 'sys-clock', 'stat-link', 'stat-uptime', 'stat-torrents', 'stat-down',
  'stat-screen', 'ticker-track', 'version', 'ports', 'health-table', 'health-age',
  'torrents-table', 'torrents-total', 'torrent-filter', 'magnet', 'add-magnet', 'path',
  'browse', 'browse-up', 'pin-root', 'scan', 'files-list', 'roots', 'roots-status',
  'roots-save', 'roots-check', 'net-status', 'net-out', 'toast', 'auth-panel',
  'clientlog-table', 'clientlog-age', 'clientlog-hint', 'clientlog-refresh'];

var FILES = {
  path: 'D:/m',
  parent: 'D:\\',
  roots: ['D:/m'],
  restrictToRoots: false,
  entries: [
    { name: 'Фильм.mkv', type: 'file', path: 'D:/m/Фильм.mkv', size: 74231234567, id: 'f_1', media: true },
    { name: 'БезСкана.mp4', type: 'file', path: 'D:/m/БезСкана.mp4', size: 2048, media: true },
    { name: 'notes.txt', type: 'file', path: 'D:/m/notes.txt', size: 120, media: false },
    { name: 'Папка', type: 'dir', path: 'D:/m/Папка' }
  ]
};

var TORRENTS = [
  { hash: 'aaa111', title: 'Дюна 2', state: 'downloading', progress: 0.5,
    downBps: 1000000, upBps: 200000, seeds: 4, peers: 12 },
  { hash: 'bbb222', title: 'Лунный рыцарь', state: 'seeding', progress: 1,
    downBps: 0, upBps: 3000000, seeds: 9, peers: 3 }
];

/* Журнал клиента ТВ: так его отдаёт GET /api/v1/client-log (internal/api/h_clientlog.go).
   Проверяем, что панель показывает причину с телевизора — это единственное место,
   где её вообще видно (у ТВ нет консоли). */
var CLIENT_LOG = {
  lastAt: '2026-10-25T05:10:00Z',
  entries: [
    { time: '2026-10-25T05:09:58Z', stage: 'fail', message: 'пустой экран: экран не отрисован',
      detail: 'шаги: модуль 1/20 → boot', client: '192.168.1.60', state: 'failed',
      version: '0.4.2', env: 'tizen: есть; UA: Tizen 3.0' },
    { time: '2026-10-25T05:09:55Z', stage: 'boot', message: 'клиент запускается',
      client: '192.168.1.60', state: 'loading' }
  ]
};

/* Раздача «только в базе»: stat 5, нули по скоростям. Панель обязана написать
   «в базе», а не показывать 0 сидов как приговор раздаче. */
var INDB_TORRENTS = [
  { hash: 'ccc333', title: 'Сериал', state: 'Torrent in db', progress: 0,
    downBps: 0, upBps: 0, seeds: 0, peers: 0, stat: 5, inDb: true }
];

/* Раздача с HTML в названии: лента и таблица собираются через innerHTML,
   название обязано пройти экранирование. */
var EVIL_TORRENTS = [
  { hash: 'x', title: '<img src=x onerror="alert(1)">', state: 'downloading',
    progress: 0.1, downBps: 0, upBps: 0, seeds: 0 }
];

/* Значения статусов — как отдаёт internal/api/h_service.go:
   ok | degraded | down | unknown | disabled. */
var HEALTH = {
  orc: 'ok', torrserver: 'ok', core: 'ok', dns: 'ok',
  version: '1.4.0', net: { link_mbps: 100 }, uptime_sec: 600
};

/* jsonOk(body) — ответ fetch с телом; обработчики сценариев собирают из него
   свои варианты, поэтому helper живёт на уровне модуля, а не внутри makeEnv. */
function jsonOk(body) {
  return Promise.resolve({
    ok: true, json: function () { return Promise.resolve(body); }
  });
}


function makeEnv(handlers) {
  handlers = handlers || {};
  var byId = {};
  IDS.forEach(function (id) { byId[id] = new El(id); });
  /* Таблицы морды отрисовываются в tbody — отдаём свой элемент на каждый. */
  byId['health-table'].querySelector = function () { return byId['health-tbody']; };
  byId['torrents-table'].querySelector = function () { return byId['torrents-tbody']; };
  byId['health-tbody'] = new El('health-tbody');
  byId['torrents-tbody'] = new El('torrents-tbody');
  byId['torrents-table'].querySelectorAll = function () { return []; };
  byId['clientlog-table'].querySelector = function () { return byId['clientlog-tbody']; };
  byId['clientlog-tbody'] = new El('clientlog-tbody');

  var calls = [];
  var fetchMock = function (p, opts) {
    calls.push({ path: p, body: opts && opts.body, method: opts && opts.method });
    if (handlers.health && p.indexOf('/api/v1/health') === 0) { return handlers.health(); }
    if (p.indexOf('/api/v1/library/scan') === 0) {
      if (handlers.error) {
        return Promise.resolve({
          ok: false, status: 500,
          json: function () {
            return Promise.resolve({
              error: {
                code: 'INTERNAL',
                message: 'сломалось',
                details: { reason: 'EPERM: доступ запрещён' }
              }
            });
          }
        });
      }
      if (handlers.slow) {
        /* Запрос в полёте — чтобы проверить защиту от двойного клика. */
        return new Promise(function (resolve) {
          setTimeout(function () { resolve(jsonOk({ jobId: 'j' })); }, 60);
        });
      }
      return jsonOk({ jobId: 'job_1' });
    }
    if (p.indexOf('/api/v1/health') === 0) { return jsonOk(HEALTH); }
    if (p.indexOf('/api/v1/meta/schema') === 0) {
      return jsonOk({ ports: { api: 8000, hls: 8001, files: 8002, dns: 53 },
                  authDisabled: false });
    }
    if (handlers.authFailed && (p.indexOf('/api/v1/torrents') === 0 ||
        p.indexOf('/api/v1/files') === 0 || p.indexOf('/api/v1/config') === 0)) {
      return Promise.resolve({
        ok: false, status: 401,
        json: function () {
          return Promise.resolve({ error: { code: 'AUTH_FAILED', message: 'нужен токен' } });
        }
      });
    }
    if (p.indexOf('/api/v1/torrents') === 0) {
      if (handlers.torrentsError) {
        return Promise.resolve({
          ok: false, status: 503,
          json: function () {
            return Promise.resolve({ error: { code: 'UPSTREAM_DOWN', message: 'TorrServer не отвечает' } });
          }
        });
      }
      if (handlers.evil) { return jsonOk(EVIL_TORRENTS); }
      if (handlers.noTorrents) { return jsonOk([]); }
      if (handlers.inDb) { return jsonOk(INDB_TORRENTS); }
      return jsonOk(TORRENTS);
    }
    if (p.indexOf('/api/v1/client-log') === 0) {
      if (handlers.clientLogError) { return Promise.reject(new Error('журнал недоступен')); }
      if (handlers.clientLogEmpty) { return jsonOk({ entries: [] }); }
      return jsonOk(CLIENT_LOG);
    }
    if (p.indexOf('/api/v1/files') === 0) {
      if (handlers.filesIsFile200 && p.indexOf('path=') >= 0) {
        return jsonOk({
          path: 'D:/m/Прямой.mkv',
          isFile: true,
          parent: 'D:/m',
          roots: ['D:/m'],
          restrictToRoots: false,
          entries: [{
            type: 'file',
            name: 'Прямой.mkv',
            path: 'D:/m/Прямой.mkv',
            size: 4096,
            media: true
          }]
        });
      }
      if (handlers.filesIsFile && p.indexOf('path=') >= 0) {
        return Promise.resolve({
          ok: false, status: 400,
          json: function () {
            return Promise.resolve({
              error: {
                code: 'BAD_REQUEST',
                message: 'указанный путь является файлом, а не папкой',
                details: {
                  isFile: true,
                  path: 'D:/m/Прямой.mkv',
                  name: 'Прямой.mkv',
                  size: 4096,
                  media: true,
                  parent: 'D:/m'
                }
              }
            });
          }
        });
      }
      return jsonOk(FILES);
    }
    return jsonOk({});
  };

  var navLinks = [
    { getAttribute: function () { return '#health-panel'; } },
    { getAttribute: function () { return '#torrent-panel'; } },
    { getAttribute: function () { return '#tv-panel'; } }
  ];
  var sections = {
    'health-panel': { getBoundingClientRect: function () { return { top: -10 }; } },
    'torrent-panel': { getBoundingClientRect: function () { return { top: 5000 }; } },
    'tv-panel': { getBoundingClientRect: function () { return { top: 9000 }; } }
  };
  var document = {
    getElementById: function (id) { return byId[id] || null; },
    querySelectorAll: function (sel) { return sel === 'nav.sections a' ? navLinks : []; },
    createElement: function (t) { return new El('new-' + t); },
    addEventListener: function () {}
  };

  var timers = [];
  var window = {
    setInterval: function (fn) { timers.push(fn); return timers.length; },
    clearInterval: function () {},
    setTimeout: function (fn, ms) { timers.push({ fn: fn, ms: ms }); return timers.length; },
    clearTimeout: function (id) { if (timers[id - 1]) { timers[id - 1].cleared = true; } },
    addEventListener: function () {},
    localStorage: { getItem: function () { return ''; }, setItem: function () {} },
    orc: null,
    fetch: fetchMock
  };

  /* app.js зовёт setInterval/fetch как глобальные — отдаём их из контекста. */
  var ctx = vm.createContext({
    window: window, document: document, fetch: fetchMock, console: console,
    setInterval: function (fn) { return window.setInterval(fn); },
    clearInterval: function (id) { return window.clearInterval(id); },
    setTimeout: function (fn, ms) { return window.setTimeout(fn, ms); },
    clearTimeout: function (id) { return window.clearTimeout(id); },
    Promise: Promise, JSON: JSON, Number: Number, String: String, Math: Math,
    isFinite: isFinite, parseInt: parseInt, Object: Object, Array: Array,
    Error: Error, Date: Date, encodeURIComponent: encodeURIComponent
  });
  ctx.window.document = document;
  ctx.window.orc = { toast: function () {} };
  vm.runInContext(fs.readFileSync(APP, 'utf8'), ctx, { filename: 'app.js' });
  return { byId: byId, document: document, window: window, calls: calls, timers: timers };
}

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

var tick = function () { return new Promise(function (r) { setTimeout(r, 30); }); };

Promise.resolve()
  /* --- старт: морда поднимается и рисует состояние --- */
  .then(function () {
    var env = makeEnv();
    return tick().then(function () {
      check('здоровье нарисовано пилюлями',
            env.byId['health-tbody'].innerHTML.indexOf('pill ok') >= 0,
            env.byId['health-tbody'].innerHTML.slice(0, 80));
      check('статус в шапке — «работает»',
            env.byId['status'].textContent === 'работает',
            env.byId['status'].textContent);
      check('и зелёный класс строки (live, не ok — палитра сменена)',
            env.byId['status'].className === 'v live',
            env.byId['status'].className);
      check('время последнего опроса показано',
            env.byId['health-age'].textContent.indexOf('обновлено') === 0,
            env.byId['health-age'].textContent);
      check('порты выведены',
            env.byId['ports'].textContent.indexOf('API 8000') >= 0,
            env.byId['ports'].textContent);
      check('мост для раздела «ТВ» отдан',
            typeof env.window.orc.toast === 'function'
            && typeof env.window.orc.api === 'function');
      var fl = env.byId['files-list'].innerHTML;
      check('в списке файлов есть переход «.. (вверх)» и папки с dir-link',
            fl.indexOf('.. (вверх)') >= 0 && fl.indexOf('class="dir-link" data-path="D:/m/Папка"') >= 0,
            fl.slice(0, 200));
      check('файлы рендерятся как file-dl-link со ссылкой скачивания, а не dir-link',
            fl.indexOf('class="file-dl-link" href="/api/v1/files/download?path=D%3A%2Fm%2F%D0%A4%D0%B8%D0%BB%D1%8C%D0%BC.mkv"') >= 0
            && fl.indexOf('dir-link" data-path="D:/m/Фильм.mkv"') < 0,
            fl.slice(0, 260));
      check('несканированный медиафайл получает кнопку «на ТВ» по path, а notes.txt — нет',
            fl.indexOf('БезСкана.mp4') >= 0
            && fl.indexOf('&quot;path&quot;:&quot;D:/m/БезСкана.mp4&quot;') >= 0
            && fl.indexOf('&quot;path&quot;:&quot;D:/m/notes.txt&quot;') < 0,
            fl);
    });
  })

  /* --- терминальная строка и статистика (ред. rev.11) --- */
  .then(function () {
    var env = makeEnv();
    return tick().then(function () {
      check('sys-state — online зелёным',
            env.byId['sys-state'].textContent === 'online'
            && env.byId['sys-state'].className === 'v live',
            env.byId['sys-state'].textContent + ' / ' + env.byId['sys-state'].className);
      check('версия orc в строке',
            env.byId['sys-ver'].textContent === '1.4.0',
            env.byId['sys-ver'].textContent);
      check('uptime посчитан (600 с → 10 min)',
            env.byId['sys-uptime'].textContent === '10 min',
            env.byId['sys-uptime'].textContent);
      check('часы идут (HH:MM:SS)',
            /^\d\d:\d\d:\d\d$/.test(env.byId['sys-clock'].textContent),
            env.byId['sys-clock'].textContent);
      check('задержка канала измерена, а не прочерк',
            /^\d+ ms$/.test(env.byId['sys-latency'].textContent),
            env.byId['sys-latency'].textContent);
      check('статистика: канал ТВ',
            env.byId['stat-link'].textContent === '100 Mbps',
            env.byId['stat-link'].textContent);
      check('статистика: uptime',
            env.byId['stat-uptime'].textContent === '10 min',
            env.byId['stat-uptime'].textContent);
      check('статистика: число раздач',
            env.byId['stat-torrents'].textContent === '2',
            env.byId['stat-torrents'].textContent);
      check('статистика: суммарная скорость',
            env.byId['stat-down'].textContent.indexOf('МБ/с') >= 0,
            env.byId['stat-down'].textContent);
    });
  })

  /* --- живые цифры раздач: панель обязана ПЕРЕЗАПРАШИВАТЬ список --- */
  .then(function () {
    var env = makeEnv();
    return tick().then(function () {
      var listCalls = function () {
        return env.calls.filter(function (c) {
          return c.path.indexOf('/api/v1/torrents') === 0 && !c.method;
        }).length;
      };
      var before = listCalls();
      /* «Прошло время»: запускаем все интервальные таймеры морды. Среди них
         обязан быть перезапрос раздач — без него панель навсегда показывала
         первый снимок с нулями (полевой разбор 25.10.2026). */
      env.timers.filter(function (x) { return typeof x === 'function'; })
        .forEach(function (fn) { fn(); });
      return tick().then(function () {
        check('раздачи перезапрашиваются по таймеру, а не один раз при старте',
              listCalls() > before,
              'запросов списка до/после тика: ' + before + '/' + listCalls());
      });
    });
  })

  /* --- лента данных: дублирование, экранирование, пустое состояние --- */
  .then(function () {
    var env = makeEnv();
    return tick().then(function () {
      var html = env.byId['ticker-track'].innerHTML;
      check('лента дублирует набор — сдвиг -50% даёт бесшовный цикл',
            html.split('Дюна 2').length - 1 === 2,
            html.slice(0, 120));
      check('в ленте есть скорости и направление',
            html.indexOf('МБ/с') >= 0 && html.indexOf('▲') >= 0 && html.indexOf('▼') >= 0);
    });
  })
  .then(function () {
    var env = makeEnv({ noTorrents: true });
    return tick().then(function () {
      check('нет раздач — лента честно пуста и не двигается',
            env.byId['ticker-track'].textContent === 'нет активных раздач'
            && env.byId['ticker-track'].className.indexOf('static') >= 0,
            env.byId['ticker-track'].className);
    });
  })
  .then(function () {
    var env = makeEnv({ torrentsError: true });
    return tick().then(function () {
      check('ошибка TorrServer (UPSTREAM_DOWN) честно объясняет, что локальные файлы работают',
            env.byId['torrents-tbody'].innerHTML.indexOf('TorrServer не запущен — торренты отключены') >= 0,
            env.byId['torrents-tbody'].innerHTML);
      check('в строке состояния раздач отмечен выключенный TorrServer',
            env.byId['torrents-total'].textContent.indexOf('TorrServer не запущен') >= 0,
            env.byId['torrents-total'].textContent);
    });
  })
  .then(function () {
    var env = makeEnv({ evil: true });
    return tick().then(function () {
      var html = env.byId['ticker-track'].innerHTML;
      check('название раздачи в ленте экранировано',
            html.indexOf('<img') < 0 && html.indexOf('&lt;img') >= 0,
            html.slice(0, 120));
      var rows = env.byId['torrents-tbody'].innerHTML;
      check('название раздачи в таблице экранировано',
            rows.indexOf('<img') < 0 && rows.indexOf('&lt;img') >= 0);
    });
  })

  /* --- необязательный TorrServer не запущен (HTTP 503 от /health) --- */
  .then(function () {
    var env = makeEnv({
      health: function () {
        return Promise.resolve({
          ok: false,
          status: 503,
          json: function () {
            return Promise.resolve({
              orc: 'ok', torrserver: 'down', core: 'disabled',
              dns: 'disabled', version: '1.4.0'
            });
          }
        });
      }
    });
    return tick().then(function () {
      check('при выключенном TorrServer статус — «файлы работают (без торрентов)»',
            env.byId['status'].textContent === 'файлы работают (без торрентов)',
            env.byId['status'].textContent);
      check('и жёлтый класс строки (warn, без паники)',
            env.byId['status'].className === 'v warn',
            env.byId['status'].className);
      check('sys-state — degraded',
            env.byId['sys-state'].textContent === 'degraded'
            && env.byId['sys-state'].className === 'v warn',
            env.byId['sys-state'].textContent);
      check('рядом с TorrServer пояснено про локальные файлы',
            env.byId['health-tbody'].innerHTML.indexOf('не запущен — локальные файлы работают') >= 0);
    });
  })

  /* --- критический сбой службы --- */
  .then(function () {
    var env = makeEnv({
      health: function () {
        return jsonOk({ orc: 'ok', torrserver: 'down', core: 'down',
                        dns: 'disabled', version: '1.4.0', extra: 'unknown' });
      }
    });
    return tick().then(function () {
      check('упавшая критическая служба — статус «есть проблемы»',
            env.byId['status'].textContent === 'есть проблемы',
            env.byId['status'].textContent);
      check('и красный класс строки (down)',
            env.byId['status'].className === 'v down',
            env.byId['status'].className);
      check('sys-state тоже offline — строка главный экран',
            env.byId['sys-state'].textContent === 'offline'
            && env.byId['sys-state'].className === 'v down',
            env.byId['sys-state'].textContent);
      check('down — пилюля bad',
            env.byId['health-tbody'].innerHTML.indexOf('pill bad') >= 0);
      check('disabled — нейтральная, а не предупреждение',
            env.byId['health-tbody'].innerHTML.indexOf('pill ">disabled') >= 0,
            env.byId['health-tbody'].innerHTML.slice(0, 160));
    });
  })

  /* --- orc не отвечает вовсе --- */
  .then(function () {
    var env = makeEnv({
      health: function () { return Promise.reject(new Error('fetch failed')); }
    });
    return tick().then(function () {
      check('молчит orc — статус bad',
            env.byId['status'].textContent === 'orc не отвечает',
            env.byId['status'].textContent);
      check('молчит orc — sys-state offline, а не залипший online',
            env.byId['sys-state'].textContent === 'offline'
            && env.byId['sys-state'].className === 'v down',
            env.byId['sys-state'].textContent);
      check('молчит orc — задержка прочерком, а не прошлым значением',
            env.byId['sys-latency'].textContent === '—',
            env.byId['sys-latency'].textContent);
    });
  })

  /* --- раздачи: таблица --- */
  .then(function () {
    var env = makeEnv();
    return tick().then(function () {
      check('таблица раздач отрисована',
            env.byId['torrents-tbody'].innerHTML.indexOf('Дюна 2') >= 0,
            env.byId['torrents-tbody'].innerHTML.slice(0, 80));
      check('хеш обрезан и показан моноширинным',
            env.byId['torrents-tbody'].innerHTML.indexOf('cell-sub mono') >= 0);
      check('скорости пересчитаны в МБ/с',
            env.byId['torrents-tbody'].innerHTML.indexOf('0.95 МБ/с') >= 0,
            env.byId['torrents-tbody'].innerHTML.slice(0, 200));
      check('число пиров отображается отдельно от сидов',
            env.byId['torrents-tbody'].innerHTML.indexOf('<td class="num">12</td>') >= 0,
            env.byId['torrents-tbody'].innerHTML.slice(0, 300));
      check('заголовок таблицы обозначает столбец пиров',
            fs.readFileSync(path.join(__dirname, '..', '..', 'web', 'index.html'), 'utf8')
              .indexOf('<th class="num">Пиры</th>') >= 0);
      check('итог по раздачам посчитан',
            env.byId['torrents-total'].textContent.indexOf('раздач: 2') >= 0,
            env.byId['torrents-total'].textContent);
      check('у раздачи есть кнопка «на ТВ»',
            env.byId['torrents-tbody'].innerHTML.indexOf('tv-send') >= 0);
    });
  })

  /* --- журнал клиента ТВ (POST/GET /api/v1/client-log) --- */
  .then(function () {
    var env = makeEnv();
    return tick().then(function () {
      var html = env.byId['clientlog-tbody'].innerHTML;
      check('журнал ТВ-клиента отрисован в панели',
            html.indexOf('пустой экран') >= 0,
            html.slice(0, 160));
      check('в журнале видна стадия запуска',
            html.indexOf('boot') >= 0, html.slice(0, 160));
      check('в журнале виден адрес клиента (ТВ)',
            html.indexOf('192.168.1.60') >= 0, html.slice(0, 160));
      check('в журнале видна версия клиента',
            html.indexOf('v0.4.2') >= 0, html.slice(0, 160));
      check('время последнего сообщения показано',
            env.byId['clientlog-age'].textContent.indexOf('последнее') === 0,
            env.byId['clientlog-age'].textContent);
    });
  })
  .then(function () {
    var env = makeEnv({ clientLogEmpty: true });
    return tick().then(function () {
      check('пустой журнал объясняет, что клиент молчит',
            env.byId['clientlog-tbody'].innerHTML.indexOf('ещё не отправлял') >= 0,
            env.byId['clientlog-tbody'].innerHTML.slice(0, 120));
    });
  })
  .then(function () {
    var env = makeEnv({ clientLogError: true });
    return tick().then(function () {
      check('недоступный журнал — строка с причиной, а не пустая таблица',
            env.byId['clientlog-tbody'].innerHTML.indexOf('журнал недоступен') >= 0,
            env.byId['clientlog-tbody'].innerHTML.slice(0, 120));
    });
  })

  /* --- раздача «только в базе» TorrServer (stat 5) --- */
  .then(function () {
    var env = makeEnv({ inDb: true });
    return tick().then(function () {
      var html = env.byId['torrents-tbody'].innerHTML;
      check('раздача только в БД помечена «в базе», а не нулями',
            html.indexOf('в базе') >= 0, html.slice(0, 200));
      check('и объяснение в подсказке, что мотор её не поднял',
            html.indexOf('не в памяти') >= 0, html.slice(0, 240));
    });
  })

  /* --- фильтр раздач --- */
  .then(function () {
    var env = makeEnv();
    return tick().then(function () {
      env.byId['torrent-filter'].value = 'лунный';
      env.byId['torrent-filter'].oninput();
      check('фильтр оставляет только совпадение',
            env.byId['torrents-tbody'].innerHTML.indexOf('Лунный рыцарь') >= 0
            && env.byId['torrents-tbody'].innerHTML.indexOf('Дюна 2') < 0,
            env.byId['torrents-tbody'].innerHTML.slice(0, 120));
      env.byId['torrent-filter'].value = 'нет такого';
      env.byId['torrent-filter'].oninput();
      check('пустое совпадение — честная строка, а не пустая таблица',
            env.byId['torrents-tbody'].innerHTML.indexOf('ничего не найдено') >= 0);
      env.byId['torrent-filter'].value = '';
      env.byId['torrent-filter'].oninput();
      check('снятый фильтр возвращает весь список',
            env.byId['torrents-tbody'].innerHTML.indexOf('Дюна 2') >= 0);
    });
  })

  /* --- тосты: варианты, таймер, занятость --- */
  .then(function () {
    var env = makeEnv({ error: true });
    /* Тост морды — элемент #toast (мост orc.toast существует для раздела «ТВ»). */
    var t = env.byId['toast'];
    return tick().then(function () {
      env.byId['scan'].onclick();
      return tick().then(function () {
        check('ошибка показывает тост err, а не alert',
              t.className.indexOf('err') >= 0, t.className);
        check('в тосте ошибки есть текст причины',
              t.textContent.indexOf('сломалось') >= 0
              && t.textContent.indexOf('EPERM: доступ запрещён') >= 0, t.textContent);
        check('и код ошибки',
              t.textContent.indexOf('INTERNAL') >= 0, t.textContent);
        check('на тост поставлен таймер',
              env.timers.filter(function (x) { return x.ms; }).length >= 1);
        check('кнопка разблокирована после ответа',
              env.byId['scan'].disabled === false,
              'disabled=' + env.byId['scan'].disabled);
        check('и aria-busy снят',
              env.byId['scan'].getAttribute('aria-busy') === null,
              String(env.byId['scan'].getAttribute('aria-busy')));

        /* Второй отказ подряд: таймер первого тоста должен быть снят, иначе
           второй исчезнет раньше своего срока. */
        var before = env.timers.filter(function (x) { return x.cleared; }).length;
        env.byId['scan'].onclick();
        return tick().then(function () {
          check('новый тост снимает таймер предыдущего',
                env.timers.filter(function (x) { return x.cleared; }).length > before,
                'снято: ' + env.timers.filter(function (x) { return x.cleared; }).length);
        });
      });
    });
  })

  /* --- защита от двойного клика --- */
  .then(function () {
    /* Считаем обращения в моке: морда зовёт fetch из контекста, поэтому
       подменять window.fetch после загрузки бесполезно. */
    var env = makeEnv({ slow: true });
    var scans = function () {
      return env.calls.filter(function (c) {
        return c.path.indexOf('/api/v1/library/scan') === 0;
      });
    };
    env.byId['scan'].onclick();
    /* Браузер не отправляет клик по заблокированной кнопке — моделируем это:
       второй клик возможен, только если busy() не успел её заблокировать. */
    var blocked = env.byId['scan'].disabled === true;
    if (!blocked) { env.byId['scan'].onclick(); }
    return new Promise(function (r) { setTimeout(r, 150); }).then(function () {
      check('на время запроса кнопка заблокирована', blocked,
            'disabled=' + env.byId['scan'].disabled);
      check('повторный клик не удваивает запрос', scans().length === 1,
            'запросов: ' + scans().length);
      check('кнопка снова доступна после ответа',
            env.byId['scan'].disabled === false);
      check('и aria-busy снят после ответа',
            env.byId['scan'].getAttribute('aria-busy') === null);
    });
  })

  /* --- холодный старт без токена и сохранение токена --- */
  .then(function () {
    var env = makeEnv({ authFailed: true });
    return tick().then(function () {
      check('холодный старт без токена не спамит красным тостом',
            env.byId['toast'].className.indexOf('err') < 0,
            env.byId['toast'].className);
      check('в списке файлов показана вежливая подсказка про токен',
            env.byId['files-list'].innerHTML.indexOf('Нужен токен доступа') >= 0,
            env.byId['files-list'].innerHTML);
      var refreshedTv = 0;
      env.window.orc.refreshTv = function () { refreshedTv += 1; };
      var logBefore = env.calls.filter(function (c) {
        return c.path.indexOf('/api/v1/client-log') === 0;
      }).length;
      env.byId['token'].value = 'secret-1';
      env.byId['save-token'].onclick();
      return tick().then(function () {
        var logAfter = env.calls.filter(function (c) {
          return c.path.indexOf('/api/v1/client-log') === 0;
        }).length;
        check('сохранение токена обновляет зеркало ТВ', refreshedTv === 1, String(refreshedTv));
        check('сохранение токена обновляет журнал ТВ-клиента', logAfter > logBefore,
              logBefore + ' → ' + logAfter);
      });
    });
  })

  /* --- ввод пути прямо до файла в #path (200 isFile + legacy 400 fallback) --- */
  .then(function () {
    var env = makeEnv({ filesIsFile200: true });
    return tick().then(function () {
      env.byId['toast'].className = 'toast hidden';
      env.byId['path'].value = '"D:/m/Прямой.mkv"';
      env.byId['browse'].onclick();
      return tick().then(function () {
        var fl = env.byId['files-list'].innerHTML;
        check('кавычки вокруг пути убираются при открытии',
              env.byId['path'].value === 'D:/m/Прямой.mkv',
              env.byId['path'].value);
        check('прямой путь к файлу (200 isFile) не показывает красный тост ошибки',
              env.byId['toast'].className.indexOf('err') < 0,
              env.byId['toast'].className);
        check('прямой путь к файлу (200 isFile) показывает кнопки скачать и на ТВ',
              fl.indexOf('file-dl-link') >= 0
              && fl.indexOf('Прямой.mkv') >= 0
              && fl.indexOf('tv-send') >= 0,
              fl);
      });
    });
  })
  .then(function () {
    var env = makeEnv({ filesIsFile: true });
    return tick().then(function () {
      env.byId['toast'].className = 'toast hidden';
      env.byId['path'].value = '"D:/m/Прямой.mkv"';
      env.byId['browse'].onclick();
      return tick().then(function () {
        var fl = env.byId['files-list'].innerHTML;
        check('legacy fallback: прямой путь к файлу без ошибки показывает кнопки скачать и на ТВ',
              env.byId['toast'].className.indexOf('err') < 0
              && fl.indexOf('file-dl-link') >= 0
              && fl.indexOf('Прямой.mkv') >= 0
              && fl.indexOf('tv-send') >= 0,
              fl);
      });
    });
  })

  /* --- итог --- */
  .then(function () {
    console.log(bad === 0 ? '\nМорда: все проверки пройдены (' + ok + ')'
                          : '\nЕСТЬ ПАДЕНИЯ (' + bad + ')');
    process.exit(bad === 0 ? 0 : 1);
  })
  /* Сценарий не должен умирать молча: упавший на полпути прогон без итога —
     это «зелёный» харнесс, который ничего не проверил. */
  ['catch'](function (e) {
    console.log('\nХАРНЕС УПАЛ: ' + (e && e.stack ? e.stack : e));
    process.exit(2);
  });
