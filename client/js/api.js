/* js/api.js — HTTP-клиент к orc (docs/08 — контракт). Только XMLHttpRequest:
   fetch в Chromium M47 есть, но мы держим ES5-путь и явные таймауты из docs/07 §9:
   JSON — 10 с, /play — 30 с, плейлисты — 15 с. */
(function () {
  var ORC = (window.ORC = window.ORC || {});

  var TIMEOUTS = { json: 10000, play: 30000, playlist: 15000, upload: 120000 };

  var reqCounter = 0;
  var inflight = [];

  function nextReqId() {
    reqCounter += 1;
    return 'tv-' + new Date().getTime() + '-' + reqCounter;
  }

  function ApiError(status, code, message) {
    this.name = 'OrcApiError';
    this.status = status || 0;
    this.code = code || 'NETWORK';
    this.message = message || 'Сервер недоступен';
  }
  ApiError.prototype = new Error();
  ApiError.prototype.constructor = ApiError;

  function baseUrl() {
    return ORC.store.server().url;
  }

  function token() {
    return ORC.store.server().token;
  }

  function parseBody(xhr) {
    var text = xhr.responseText || '';
    if (!text) { return null; }
    try {
      return JSON.parse(text);
    } catch (e) {
      return { _raw: text };
    }
  }

  function isNetworkFailure(status) {
    return status === 0;
  }

  /* Публичные маршруты идут мимо проверки Bearer-токена в authMW (docs/08 §1.1):
     их 2xx-ответ НЕ доказывает валидность токена и не должен сбрасывать authFailed. */
  function isPublicAuthFreePath(path) {
    var clean = String(path || '').split('?')[0];
    return clean === '/api/v1/health' || clean === '/api/v1/client-log';
  }

  function doRequest(opts, attempt) {
    return new Promise(function (resolve, reject) {
      /* settled: onreadystatechange(4, status 0) и onerror у одного сбоя сети
         срабатывают ОБА — без стража повторный запрос запускался дважды и две
         цепочки гонялись за одним промисом (лишние запросы + утечка inflight). */
      var settled = false;
      function ok(value) { if (!settled) { settled = true; resolve(value); } }
      function bad(err) { if (!settled) { settled = true; reject(err); } }
      var url = baseUrl() + opts.path;
      if (!baseUrl()) {
        bad(new ApiError(0, 'NOT_CONFIGURED', 'Адрес сервера не задан (Настройки → Сервер)'));
        return;
      }

      var xhr = new XMLHttpRequest();
      var reqId = nextReqId();
      try {
        xhr.open(opts.method, url, true);
      } catch (e) {
        bad(new ApiError(0, 'BAD_URL', 'Неверный адрес сервера: ' + baseUrl()));
        return;
      }
      xhr.timeout = opts.timeout || TIMEOUTS.json;
      xhr.setRequestHeader('Accept', 'application/json');
      xhr.setRequestHeader('X-Req-Id', reqId);
      if (token()) { xhr.setRequestHeader('Authorization', 'Bearer ' + token()); }
      var payload = null;
      if (opts.body !== undefined && opts.body !== null) {
        payload = typeof opts.body === 'string' ? opts.body : JSON.stringify(opts.body);
        xhr.setRequestHeader('Content-Type', 'application/json; charset=utf-8');
      }

      function finish() {
        var i = inflight.indexOf(xhr);
        if (i >= 0) { inflight.splice(i, 1); }
      }

      xhr.onreadystatechange = function () {
        if (xhr.readyState !== 4 || settled) { return; }
        finish();
        if (xhr.status === 0) {
          if (attempt < (opts.retries || 0) && opts.method === 'GET') {
            settled = true; /* повтор запускаем один раз, результат — сюда же */
            doRequest(opts, attempt + 1).then(resolve, reject);
            return;
          }
          bad(new ApiError(0, 'NETWORK', 'Нет связи с orc (' + baseUrl() + ')'));
          return;
        }
        if (xhr.status >= 200 && xhr.status < 300) {
          if (!isPublicAuthFreePath(opts.path)) {
            ORC.api.authFailed = false;
          }
          if (xhr.status === 204) { ok(null); return; }
          ok(parseBody(xhr));
          return;
        }
        var body = parseBody(xhr) || {};
        /* orc отдаёт {error:{code,message,details}} (docs/08 §1.2). Раньше здесь
           читались body.error как строка и body.message — то есть кодом становился
           объект, а текстом «Ошибка 503». На ТВ это выглядело как непонятный сбой
           вместо «TorrServer не запущен на ПК». Понимаем оба формата. */
        var eb = (body.error && typeof body.error === 'object') ? body.error : null;
        var code = (eb && eb.code) || body.error || body.code || ('HTTP_' + xhr.status);
        var msg = (eb && eb.message) || body.message || body.error_description || ('Ошибка ' + xhr.status);
        var details = (eb && eb.details) || body.details || null;
        if (details && details.hint) { msg = msg + '. ' + details.hint; }
        if (xhr.status === 401) {
          ORC.api.authFailed = true;
          msg = 'Токен не принят (Проверьте токен в Настройках → Сервер)';
        }
        bad(new ApiError(xhr.status, code, msg + ' [' + reqId + ']'));
      };

      xhr.ontimeout = function () {
        if (settled) { return; }
        finish();
        bad(new ApiError(0, 'TIMEOUT', 'Превышен таймаут ' + xhr.timeout + ' мс [' + reqId + ']'));
      };
      xhr.onerror = function () {
        if (settled) { return; }
        finish();
        if (attempt < (opts.retries || 0) && opts.method === 'GET') {
          settled = true; /* повтор запускаем один раз, результат — сюда же */
          doRequest(opts, attempt + 1).then(resolve, reject);
          return;
        }
        bad(new ApiError(0, 'NETWORK', 'Сетевая ошибка при обращении к orc [' + reqId + ']'));
      };

      inflight.push(xhr);
      xhr.send(payload);
    });
  }

  function request(opts) {
    var full = {
      method: opts.method || 'GET',
      path: opts.path,
      body: opts.body,
      timeout: opts.timeout || TIMEOUTS.json,
      retries: opts.retries === undefined ? 1 : opts.retries
    };
    return doRequest(full, 0);
  }

  function enc(v) { return encodeURIComponent(v === undefined || v === null ? '' : String(v)); }

  /* text(url) — сырой текст по абсолютному URL (субтитры и плейлисты живут
     на своих портах: :8001 HLS, :8002 файлы — docs/08 §8-9). */
  function fetchText(url, opts) {
    return new Promise(function (resolve, reject) {
      if (!url) { reject(new ApiError(0, 'BAD_URL', 'Пустой адрес ')); return; }
      var xhr = new XMLHttpRequest();
      var reqId = nextReqId();
      function finish() {
        var i = inflight.indexOf(xhr);
        if (i >= 0) { inflight.splice(i, 1); }
      }
      try {
        xhr.open('GET', url, true);
      } catch (e) {
        reject(new ApiError(0, 'BAD_URL', 'Неверный адрес: ' + url));
        return;
      }
      xhr.timeout = (opts && opts.timeout) || TIMEOUTS.playlist;
      xhr.setRequestHeader('X-Req-Id', reqId);
      if (token()) { xhr.setRequestHeader('Authorization', 'Bearer ' + token()); }
      xhr.onreadystatechange = function () {
        if (xhr.readyState !== 4) { return; }
        finish();
        if (xhr.status >= 200 && xhr.status < 300) { resolve(xhr.responseText || ''); return; }
        if (xhr.status === 0) {
          reject(new ApiError(0, 'NETWORK', 'Нет связи (' + url + ')'));
          return;
        }
        reject(new ApiError(xhr.status, 'HTTP_' + xhr.status, 'Ошибка ' + xhr.status + ' при загрузке ' + url));
      };
      xhr.ontimeout = function () {
        finish();
        reject(new ApiError(0, 'TIMEOUT', 'Превышен таймаут загрузки ' + url));
      };
      xhr.onerror = function () {
        finish();
        reject(new ApiError(0, 'NETWORK', 'Сетевая ошибка при загрузке ' + url));
      };
      inflight.push(xhr);
      xhr.send(null);
    });
  }

  var api = {
    TIMEOUTS: TIMEOUTS,
    ApiError: ApiError,
    authFailed: false,

    baseUrl: baseUrl,
    token: token,
    request: request,
    text: fetchText,
    get: function (path, opts) { return request(merge({ method: 'GET', path: path }, opts)); },
    post: function (path, body, opts) { return request(merge({ method: 'POST', path: path, body: body }, opts)); },
    put: function (path, body, opts) { return request(merge({ method: 'PUT', path: path, body: body }, opts)); },
    del: function (path, opts) { return request(merge({ method: 'DELETE', path: path }, opts)); },

    /* abortAll() — при выходе/смене сервера гасим незавершённые запросы. */
    abortAll: function () {
      var i;
      for (i = 0; i < inflight.length; i += 1) {
        try { inflight[i].abort(); } catch (e) { /* уже завершён */ }
      }
      inflight = [];
    },

    /* ---- служебное ---- */

    health: function () { return api.get('/api/v1/health', { retries: 0, timeout: 5000 }); },
    tvProfile: function () { return api.get('/api/v1/tv-profile'); },
    config: function () { return api.get('/api/v1/config'); },
    configPut: function (patch) { return api.put('/api/v1/config', patch, { retries: 0 }); },
    logs: function (tail) { return api.get('/api/v1/logs?tail=' + (tail || 200)); },
    tokenRotate: function () { return api.post('/api/v1/auth/token/rotate', null, { retries: 0 }); },

    /* ---- каталог и библиотека ---- */

    home: function () { return api.get('/api/v1/home'); },
    catalog: function (kind, page, genre) {
      var u = '/api/v1/catalog/' + enc(kind) + '?page=' + (page || 1);
      if (genre) { u += '&genre=' + enc(genre); }
      return api.get(u);
    },
    /* catalogItem(id) — детали карточки с источниками (docs/08 §3). */
    catalogItem: function (id) { return api.get('/api/v1/catalog/' + enc(id)); },
    search: function (q, scope, page) {
      return api.get('/api/v1/search?q=' + enc(q) + '&scope=' + enc(scope || 'all') + '&page=' + (page || 1));
    },
    files: function (path, sort) {
      return api.get('/api/v1/files?path=' + enc(path || '') + (sort ? '&sort=' + enc(sort) : ''));
    },
    /* scan(roots, mode) — POST /api/v1/library/scan {roots, mode} (docs/08 §3). */
    scan: function (roots, mode) {
      return api.post('/api/v1/library/scan',
        { roots: roots || [], mode: mode || 'incremental' }, { retries: 0 });
    },
    job: function (id) { return api.get('/api/v1/jobs/' + enc(id)); },
    continueWatching: function () { return api.get('/api/v1/continue'); },
    history: function (limit) { return api.get('/api/v1/history?limit=' + (limit || 50)); },
    favorites: function () { return api.get('/api/v1/favorites'); },
    setFavorite: function (mediaId, on) {
      return api.post('/api/v1/favorites', { mediaId: mediaId, on: !!on }, { retries: 0 });
    },

    /* ---- торренты ---- */

    torrents: function () { return api.get('/api/v1/torrents'); },
    /* Тело — ровно поля AddTorrentRequest (internal/api/dto.go): сервер разбирает
       JSON с DisallowUnknownFields, и лишнее поле savePath давало 400 на ТВ
       (ревью 2026-10-29, находка 10/II.3.2). Контракт сверяет check-orc-api.py. */
    torrentAdd: function (magnet, saveToDB) {
      return api.post('/api/v1/torrents', { magnet: magnet, saveToDb: saveToDB !== false }, { retries: 0 });
    },
    torrentGet: function (hash) { return api.get('/api/v1/torrents/' + enc(hash)); },
    torrentPreload: function (hash, fileId, seconds) {
      return api.post('/api/v1/torrents/' + enc(hash) + '/preload',
        { fileId: fileId, seconds: seconds || 60 }, { retries: 0 });
    },
    torrentDelete: function (hash, dropCache) {
      return api.del('/api/v1/torrents/' + enc(hash) + '?dropCache=' + (dropCache ? 'true' : 'false'), { retries: 0 });
    },

    /* ---- воспроизведение ---- */

    play: function (req) { return api.post('/api/v1/play', req, { timeout: TIMEOUTS.play, retries: 0 }); },
    progress: function (items) { return api.post('/api/v1/progress', { items: items }, { retries: 0, timeout: 6000 }); },
    heartbeat: function (session, body) {
      return api.post('/api/v1/play/' + enc(session) + '/heartbeat', body || {}, { retries: 0, timeout: 5000 });
    },
    stop: function (session, positionSec) {
      return api.post('/api/v1/play/' + enc(session) + '/stop',
        { positionSec: positionSec || 0 }, { retries: 0, timeout: 5000 });
    },
    playError: function (session, body) {
      return api.post('/api/v1/play/' + enc(session) + '/error', body || {}, { retries: 0, timeout: 5000 });
    },

    /* art(name) — абсолютный URL постера (кэшируется WebView).
       background-image не умеет отправить Authorization, поэтому токен идёт в
       query — иначе при включённой авторизации постеры отдавали 401 и на ТВ
       оставались пустые места (ревью 10). */
    art: function (name) {
      var v = String(name || '');
      if (!v) { return ''; }
      var url;
      if (v.indexOf('http') === 0) { url = v; }            /* уже абсолютный адрес */
      else if (v.charAt(0) === '/') { url = baseUrl() + v; }  /* путь с сервера: /api/v1/art/… */
      else { url = baseUrl() + '/api/v1/art/' + enc(v); }
      /* Токен дописываем ТОЛЬКО к своему серверу: абсолютный внешний URL
         (постер из чужого каталога) получил бы наш токен в query — это утечка.
         Сравниваем по границе хоста: «http://h:8000» — префикс «http://h:80000»,
         простого indexOf() мало (тест „не путает свой сервер с похожим префиксом“). */
      var base = baseUrl() || '';
      while (base.length > 1 && base.charAt(base.length - 1) === '/') {
        base = base.slice(0, base.length - 1);
      }
      if (!token() || !base || url.indexOf('token=') >= 0) { return url; }
      if (url.indexOf(base) !== 0) { return url; }
      var afterBase = url.charAt(base.length);
      if (afterBase !== '' && afterBase !== '/' && afterBase !== '?') { return url; }
      return url + (url.indexOf('?') >= 0 ? '&' : '?') + 'token=' + encodeURIComponent(token());
    },

    /* ---- сеть (Sprint 6, контракт уже есть) ---- */

    netStatus: function () { return api.get('/api/v1/net/status'); },
    netRules: function () { return api.get('/api/v1/net/rules'); },
    netRulesPut: function (rules) { return api.put('/api/v1/net/rules', rules, { retries: 0 }); },
    netRulesPresets: function () { return api.get('/api/v1/net/rules/presets'); },
    netCheck: function (domain) { return api.post('/api/v1/net/check', { target: domain }, { retries: 0 }); },
    netWhoami: function () { return api.get('/api/v1/net/whoami'); },
    netConnections: function () { return api.get('/api/v1/net/connections'); },
    netForwarding: function (enabled) {
      return api.post('/api/v1/net/forwarding', { enabled: !!enabled }, { retries: 0 });
    },

    /* ---- фоновый браузер и онлайн-источники (Sprint 9, docs/08 §13) ---- */

    browserOpen: function (url) {
      return api.post('/api/v1/browser/open', { url: url }, { retries: 0 });
    },
    browserGet: function (id) { return api.get('/api/v1/browser/' + enc(id)); },
    browserClose: function (id) { return api.del('/api/v1/browser/' + enc(id), { retries: 0 }); },
    browserWindow: function (id, mode) {
      return api.post('/api/v1/browser/' + enc(id) + '/window', { mode: mode }, { retries: 0 });
    },
    browserReloadExtensions: function (id) {
      return api.post('/api/v1/browser/' + enc(id || 'all') + '/reload-extensions', null, { retries: 0 });
    }
  };

  function merge(base, patch) {
    var out = {};
    var k;
    for (k in base) {
      if (base.hasOwnProperty(k)) { out[k] = base[k]; }
    }
    if (patch) {
      for (k in patch) {
        if (patch.hasOwnProperty(k)) { out[k] = patch[k]; }
      }
    }
    return out;
  }

  /* Смена адреса или токена сервера делает прежний отказ 401 неактуальным (C18),
     даже если запрос с новым токеном ещё не ушёл или в пути. */
  var authFailedFlag = false;
  var authFailedCreds = '';

  function currentCreds() {
    try {
      var s = (ORC.store && ORC.store.server) ? ORC.store.server() : null;
      if (!s) { return ''; }
      return String(s.url || '') + '|' + String(s.token || '');
    } catch (e) {
      return '';
    }
  }

  Object.defineProperty(api, 'authFailed', {
    enumerable: true,
    configurable: true,
    get: function () {
      if (authFailedFlag && authFailedCreds && currentCreds() !== authFailedCreds) {
        authFailedFlag = false;
        authFailedCreds = '';
      }
      return authFailedFlag;
    },
    set: function (v) {
      authFailedFlag = !!v;
      authFailedCreds = authFailedFlag ? currentCreds() : '';
    }
  });

  ORC.api = api;
  /* Сокращение для экранов: ORC.err(e) — человеческий текст ошибки. */
  ORC.err = function (e) {
    if (!e) { return 'Неизвестная ошибка'; }
    if (e.name === 'OrcApiError') { return e.message; }
    return e.message || String(e);
  };
}());
