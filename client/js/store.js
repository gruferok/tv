/* js/store.js — локальное хранилище клиента: адрес и токен сервера, настройки
   пользователя, позиции возобновления и учёт кэша постеров (docs/07 §10-11).
   Только localStorage, без обращений к серверу: приложение обязано открываться
   и показывать понятный экран, даже когда orc недоступен. */
(function () {
  var ORC = (window.ORC = window.ORC || {});

  var KEYS = {
    SERVER: 'orc.server',
    SETTINGS: 'orc.settings',
    RESUME: 'orc.resume',
    CACHE_STATE: 'orc.posterCache',
    LAST_VIEW: 'orc.lastView'
  };

  /* Лимит кэша постеров — 48 МБ (docs/07 §10). Значение продублировано в docs/06 §3
     (catalog.cacheMb) — менять только вместе. */
  var POSTER_CACHE_LIMIT_BYTES = 48 * 1024 * 1024;

  var DEFAULT_SETTINGS = {
    quality: 'auto',          /* auto | up1080 | up4k */
    subsFontPx: 40,
    subsBg: true,
    subsDelaySec: 0,
    audioLang: 'ru',
    subsLang: 'ru',
    autoplayNext: true,
    scale: 1,
    /* Принимать команды из веб-панели (docs/12 §5, ADR-14). Выключено — панель
       показывает «ТВ не принимает команды» и не даёт ложной надежды. */
    acceptRemote: true
  };

  var memory = {}; /* резерв, если localStorage недоступен (приватный режим/ошибка квоты) */
  var memoryDirty = {}; /* запись из памяти приоритетнее устаревшего localStorage */
  var clientVersionCache = ''; /* версия из version.json (packaged в .wgt) */
  var clientHostCache = ''; /* хост orc из version.json */
  var clientApiPortCache = 0; /* порт API orc из version.json (0 — не записан сборкой) */
  var versionInfoTried = false; /* синхронное чтение version.json — один раз за запуск */

  /* applyVersionInfo(v) — принять содержимое version.json сборки.
     Версию публикуем в ORC.clientVersion: её читают сторож запуска
     (boot-guard.js: поле version в отчётах на ПК) и панель. До ревью
     25.10.2026 это поле не выставлял НИКТО, и в журнале на ПК версия
     клиента всегда была пустой — отличить старую сборку на ТВ было нечем. */
  function applyVersionInfo(v) {
    if (!v) { return; }
    if (v.version) {
      clientVersionCache = String(v.version);
      ORC.clientVersion = clientVersionCache;
    }
    if (v.host) { clientHostCache = String(v.host); }
    var port = parseInt(v.apiPort, 10);
    if (port > 0 && port < 65536) { clientApiPortCache = port; }
  }

  function loadVersionInfoSync() {
    if (versionInfoTried) { return; }
    versionInfoTried = true;
    if (!window.XMLHttpRequest) { return; }
    try {
      var xhr = new XMLHttpRequest();
      xhr.open('GET', 'version.json', false);
      xhr.send(null);
      if (xhr.status === 200 || xhr.status === 0) {
        /* PowerShell 5.1 с -Encoding UTF8 пишет BOM, а JSON.parse на BOM падает:
           без срезания версия и хост из сборки молча терялись (ревью 10, п.9.1). */
        applyVersionInfo(JSON.parse(String(xhr.responseText).replace(/^\uFEFF/, '')));
      }
    } catch (e) { }
  }

  /* buildServer() — адрес orc, зашитый сборкой (version.json из tools/tv.env).
     Порт берётся из сборки (apiPort), а не нагад: раньше здесь стоял
     зашитый :8000, и смена apiPort на ПК отрезала ТВ без объяснений. */
  function buildServer() {
    loadVersionInfoSync();
    if (!clientHostCache) { return { url: '', host: '' }; }
    return {
      host: clientHostCache,
      url: 'http://' + clientHostCache + ':' + (clientApiPortCache || 8000)
    };
  }

  /* hostOf(url) — хост из нормализованного адреса сервера (без схемы/порта). */
  function hostOf(url) {
    var v = String(url || '').replace(/^https?:\/\//, '');
    var slash = v.indexOf('/');
    if (slash >= 0) { v = v.substring(0, slash); }
    var colon = v.indexOf(':');
    if (colon >= 0) { v = v.substring(0, colon); }
    return v;
  }

  function readRaw(key) {
    if (memoryDirty[key]) { return memory[key] === undefined ? null : memory[key]; }
    try {
      var v = window.localStorage.getItem(key);
      return v === null ? (memory[key] === undefined ? null : memory[key]) : v;
    } catch (e) {
      return memory[key] === undefined ? null : memory[key];
    }
  }

  function writeRaw(key, value) {
    try {
      window.localStorage.setItem(key, value);
      delete memory[key];
      delete memoryDirty[key];
      return true;
    } catch (e) {
      memory[key] = value;
      memoryDirty[key] = true;
      return false;
    }
  }

  function readJSON(key, fallback) {
    var raw = readRaw(key);
    if (!raw) { return fallback; }
    try {
      var parsed = JSON.parse(raw);
      return parsed === null ? fallback : parsed;
    } catch (e) {
      return fallback;
    }
  }

  function writeJSON(key, value) {
    try {
      return writeRaw(key, JSON.stringify(value));
    } catch (e) {
      if (window.console && console.warn) { console.warn('store: не сохранилось ' + key); }
      return false;
    }
  }

  function merge(base, patch) {
    var out = {};
    var k;
    for (k in base) {
      if (base.hasOwnProperty(k)) { out[k] = base[k]; }
    }
    for (k in patch) {
      if (patch.hasOwnProperty(k) && patch[k] !== undefined) { out[k] = patch[k]; }
    }
    return out;
  }

  function normalizeServer(url) {
    var v = String(url || '').replace(/\s+/g, '');
    if (!v) { return ''; }
    if (v.indexOf('http://') !== 0 && v.indexOf('https://') !== 0) { v = 'http://' + v; }
    while (v.length > 8 && v.charAt(v.length - 1) === '/') { v = v.substring(0, v.length - 1); }
    return v;
  }

  ORC.store = {
    KEYS: KEYS,
    POSTER_CACHE_LIMIT_BYTES: POSTER_CACHE_LIMIT_BYTES,

    get: function (key, fallback) { return readJSON(key, fallback); },
    set: function (key, value) { return writeJSON(key, value); },
    del: function (key) {
      try {
        window.localStorage.removeItem(key);
        delete memory[key];
        delete memoryDirty[key];
        return true;
      } catch (e) {
        memory[key] = null;
        memoryDirty[key] = true;
        return false;
      }
    },

    /* ---- сервер ---- */

    /* server() — действующий адрес и токен orc.
       Приоритет адреса (лекарство от «пересобрал .wgt с новым IP — на ТВ
       ничего не изменилось», жалоба заказчика 25.10.2026):
         1. адрес, сохранённый вручную ПОД ТЕКУЩЕЙ сборкой (buildHost в записи
            совпадает с хостом сборки) — ручная настройка уважается;
         2. адрес сборки из version.json (ORC_HOST из tools/tv.env) — если
            сохранённый адрес остался от прошлой сборки или без штампа и ведёт
            на ДРУГОЙ хост: после смены IP ПК и пересборки старый localStorage
            (при обновлении .wgt он сохраняется) иначе навсегда уводил
            приложение на мёртвый адрес, и на ТВ оставался вечный спиннер;
         3. сохранённый адрес, если сборка хоста не знает (dev/старый пакет).
       Токен при этом всегда берётся сохранённый: смена адреса сборки его не трогает. */
    server: function () {
      var s = readJSON(KEYS.SERVER, null) || {};
      var saved = normalizeServer(s.url);
      var build = buildServer();
      var url = saved;
      if (build.url) {
        var manualForThisBuild = saved && s.buildHost && s.buildHost === build.host;
        var savedSameHost = saved && hostOf(saved) === build.host;
        if (!saved || (!manualForThisBuild && !savedSameHost)) {
          url = build.url;
        }
      }
      return { url: url, token: s.token || '' };
    },

    /* setServer(url, token) — сохранить адрес и токен. Явно переданная пустая
       строка означает «стереть» (раньше пустой ввод молча игнорировался, а тост
       рапортовал об успехе — ревью 10, п.1.3).
       Вместе с адресом пишется buildHost — хост текущей сборки: по нему
       server() отличает «адрес введён вручную под этой сборкой» от наследства
       прошлой сборки с другим IP (см. server()). */
    setServer: function (url, token) {
      var s = ORC.store.server();
      var nextUrl = typeof url === 'string' ? normalizeServer(url) : s.url;
      var nextToken = typeof token === 'string' ? token : s.token;
      var build = buildServer();
      return writeJSON(KEYS.SERVER, { url: nextUrl, token: nextToken, buildHost: build.host });
    },

    isConfigured: function () {
      var s = ORC.store.server();
      return !!s.url;
    },

    /* clientVersion() — версия приложения из version.json (её же показывает панель, T-28).
       Файл лежит рядом с index.html внутри .wgt, читаем один раз и кэшируем. */
    clientVersion: function () {
      if (!clientVersionCache) { loadVersionInfoSync(); }
      return clientVersionCache || '';
    },

    /* loadClientVersion() — best-effort чтение version.json (вызывается при старте). */
    loadClientVersion: function () {
      if ((clientVersionCache && clientHostCache) || !window.XMLHttpRequest) { return; }
      try {
        var xhr = new XMLHttpRequest();
        xhr.open('GET', 'version.json', true);
        xhr.onreadystatechange = function () {
          if (xhr.readyState !== 4) { return; }
          /* В .wgt файл отдаётся по file:// — status там 0, но тело есть. */
          if (xhr.status === 200 || xhr.status === 0) {
            try {
              /* BOM срезаем и здесь (синхронный путь это уже делал). */
              applyVersionInfo(JSON.parse(String(xhr.responseText).replace(/^\uFEFF/, '')));
            } catch (e) { /* версия не критична: панель покажет пусто */ }
          }
        };
        xhr.send(null);
      } catch (e) { /* нет доступа к файлу — не беда */ }
    },
    /* ---- настройки ---- */

    settings: function () {
      return merge(DEFAULT_SETTINGS, readJSON(KEYS.SETTINGS, {}));
    },

    saveSettings: function (patch) {
      var next = merge(ORC.store.settings(), patch || {});
      writeJSON(KEYS.SETTINGS, next);
      return next;
    },

    /* ---- возобновление просмотра ---- */

    resume: function (mediaId) {
      var all = readJSON(KEYS.RESUME, {});
      return all[mediaId] || null;
    },

    setResume: function (mediaId, positionSec, durationSec) {
      if (!mediaId) { return; }
      var all = readJSON(KEYS.RESUME, {});
      all[mediaId] = { pos: positionSec || 0, dur: durationSec || 0, at: nowSec() };
      /* Держим только 200 последних записей, чтобы не раздувать localStorage. */
      var ids = [];
      var k;
      for (k in all) {
        if (all.hasOwnProperty(k)) { ids.push(k); }
      }
      if (ids.length > 200) {
        ids.sort(function (a, b) { return (all[a].at || 0) - (all[b].at || 0); });
        var drop = ids.length - 200;
        var i;
        for (i = 0; i < drop; i += 1) { delete all[ids[i]]; }
      }
      return writeJSON(KEYS.RESUME, all);
    },

    clearResume: function (mediaId) {
      if (!mediaId) { return false; }
      var all = readJSON(KEYS.RESUME, {});
      if (all && Object.prototype.hasOwnProperty.call(all, mediaId)) {
        delete all[mediaId];
      }
      return writeJSON(KEYS.RESUME, all);
    },

    clearAllResume: function () { return ORC.store.del(KEYS.RESUME); },

    /* ---- кэш постеров ---- */

    cacheState: function () {
      var st = readJSON(KEYS.CACHE_STATE, null) || { bytes: 0, names: [], savedAt: 0 };
      if (!st.names) { st.names = []; }
      return st;
    },

    /* notePoster(name, bytes) — учёт занятого кэша; при переполнении сообщает,
       сколько записей надо выкинуть (вызывающий чистит реальные файлы/URL-кэш). */
    notePoster: function (name, bytes) {
      var st = ORC.store.cacheState();
      st.names.push({ n: name, b: bytes || 0, at: nowSec() });
      st.bytes += bytes || 0;
      var dropped = [];
      while (st.bytes > POSTER_CACHE_LIMIT_BYTES && st.names.length > 0) {
        var oldest = st.names.shift();
        st.bytes -= oldest.b;
        dropped.push(oldest.n);
      }
      st.savedAt = nowSec();
      writeJSON(KEYS.CACHE_STATE, st);
      return { bytes: st.bytes, dropped: dropped };
    },

    clearCacheState: function () { ORC.store.del(KEYS.CACHE_STATE); },

    /* ---- последний экран (возврат после перезапуска) ---- */

    lastView: function () { return readRaw(KEYS.LAST_VIEW) || ''; },
    setLastView: function (name) { writeRaw(KEYS.LAST_VIEW, String(name || '')); }
  };

  function nowSec() { return Math.floor(new Date().getTime() / 1000); }
}());
