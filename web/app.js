/* Веб-морда orc: без фреймворков, без сборки, ES5-стиль (морда живёт в обычном
 * браузере ПК, ограничения Tizen 3.0 к ней не относятся — но зависимостей нет).
 * Оформление — web/style.css, правила сверяет tools/check-ui.py (docs/14 P-34). */
(function () {
  'use strict';

  var state = {
    token: '',
    ports: {},
    roots: [],
    currentPath: '',
    parentPath: null,
    restrictToRoots: false,
    torrserverDown: false,
    torrentPollTick: 0,
    torrents: [],
    torrentError: '',
    torrentErrorCode: '',
    inFlight: { health: false, torrents: false, clientLog: false }
  };

  function $(id) { return document.getElementById(id); }

  /* txt(id, v) — записать текст, если элемент на месте. Поля статус-строки могли
     не дожить до текущей сборки морды: отсутствующий элемент не должен ронять
     скрипт целиком (вместе с ним умирает мост для раздела «ТВ»). */
  function txt(id, v) {
    var el = $(id);
    if (el) { el.textContent = v; }
  }

  function token() {
    if (state.token) return state.token;
    state.token = window.localStorage.getItem('orc.token') || '';
    return state.token;
  }

  var TIMEOUTS = { default: 15000, poll: 32000 };

  /* one(path, options, attempt) — один запрос с таймаутом и повторами.
     Повторяем только GET: POST (команда, плеер, раздачи) не должен удваиваться
     из-за секундного обрыва — та же политика, что в client/js/api.js (docs/07 §9). */
  function one(path, options, attempt) {
    options = options || {};
    options.headers = options.headers || {};
    options.headers['Authorization'] = 'Bearer ' + token();
    if (options.body && typeof options.body !== 'string') {
      options.headers['Content-Type'] = 'application/json';
      options.body = JSON.stringify(options.body);
    }
    var timeout = options.timeout || TIMEOUTS.default;
    delete options.timeout;
    var retries = options.retries === undefined ? 1 : options.retries;
    delete options.retries;
    attempt = attempt || 0;
    if (!window.AbortController) { return raw(path, options); }
    var ac = new AbortController();
    options.signal = ac.signal;
    var t = window.setTimeout(function () { ac.abort(); }, timeout);
    return raw(path, options)['catch'](function (err) {
      var isGet = !options.method || options.method === 'GET';
      if (!isGet || attempt >= retries) { throw err; }
      return new Promise(function (resolve) { window.setTimeout(resolve, 400); })
        .then(function () { return one(path, options, attempt + 1); });
    })['finally'](function () { window.clearTimeout(t); });
  }

  function raw(path, options) {
    return fetch(path, options).then(function (res) {
      if (res.status === 204) return null;
      return res.json().catch(function () { return null; }).then(function (body) {
        if (!res.ok) {
          var msg = body && body.error ? body.error.message : ('HTTP ' + res.status);
          var err = new Error(msg);
          err.code = body && body.error ? body.error.code : 'HTTP_' + res.status;
          err.details = body && body.error ? body.error.details : null;
          throw err;
        }
        return body;
      });
    });
  }

  /* on(id, ev, fn) — то же, что в web/tv.js: отсутствующий элемент не должен
     уносить морду молча, иначе вместе с ней умирает мост для раздела «ТВ». */
  function on(id, ev, fn) {
    var el = $(id);
    if (el) { el['on' + ev] = fn; return; }
    if (window.console && console.warn) {
      console.warn('[морда] в разметке нет #' + id + ' — обработчик не навешан');
    }
  }

  function api(path, options) { return one(path, options); }

  /* busy(btn, promise) — пока запрос в полёте, кнопка показывает спиннер и не
     даёт нажать второй раз (раньше повторный клик слал вторую команду). */
  function busy(btn, promise) {
    if (!btn) { return promise; }
    btn.setAttribute('aria-busy', 'true');
    btn.disabled = true;
    var done = function () {
      btn.removeAttribute('aria-busy');
      btn.disabled = false;
    };
    return promise['finally'](done);
  }

  /* ---- терминальная статус-строка и лента данных ---- */

  function clock() {
    var d = new Date();
    var p = function (n) { return (n < 10 ? '0' : '') + n; };
    txt('sys-clock', p(d.getHours()) + ':' + p(d.getMinutes()) + ':' + p(d.getSeconds()));
  }

  /* clockText(iso) — время записи журнала клиента: только время суток,
     нечитаемый ISO показываем как есть (обрезанным), а не «Invalid Date». */
  function clockText(iso) {
    if (!iso) { return '—'; }
    var d = new Date(iso);
    if (d.getTime() !== d.getTime()) { return String(iso).slice(0, 19); }
    var p = function (n) { return (n < 10 ? '0' : '') + n; };
    return p(d.getHours()) + ':' + p(d.getMinutes()) + ':' + p(d.getSeconds());
  }

  function fmtUptime(sec) {
    var m = Math.round((sec || 0) / 60);
    if (m < 60) { return m + ' min'; }
    return Math.floor(m / 60) + 'h ' + (m % 60) + 'm';
  }

  /* ticker(items) — лента данных. Набор дублируется: сдвиг на -50% тогда
     бесшовный, стык не виден. Пустое состояние лентой не двигаем — короткая
     строка, уезжающая и возвращающаяся каждые 42 с, выглядит как поломка. */
  function ticker(items) {
    var el = $('ticker-track');
    if (!el) { return; }
    if (!items.length) {
      el.className = 'ticker-track static';
      el.textContent = 'нет активных раздач';
      return;
    }
    el.className = 'ticker-track';
    var one = items.join('<span class="dim"> · </span>');
    el.innerHTML = one + '<span class="dim"> · </span>' + one;
  }

  /* buildTicker — что происходит прямо сейчас: раздачи и что играет на ТВ.
     Источник для ТВ — раздел «ТВ» (web/tv.js пишет в window.orc.tvNow). */
  function buildTicker() {
    var items = [];
    var i;
    for (i = 0; i < state.torrents.length; i += 1) {
      var t = state.torrents[i];
      var pct = Math.round((t.progress || 0) * 100);
      items.push('<span class="down">▼</span> ' +
        escapeHtml(String(t.title || t.hash).slice(0, 30)) +
        ' <span class="dim">' + pct + '%</span> ' + mbps(t.downBps || 0) +
        ' <span class="up">▲</span> ' + mbps(t.upBps || 0));
    }
    var tv = window.orc && window.orc.tvNow;
    if (tv && tv.title) {
      items.push('<span class="up">▶</span> ' + escapeHtml(tv.title) +
        ' <span class="dim">' + escapeHtml(tv.label || '') + '</span>');
    }
    ticker(items);
  }

  /* Цвета статусной строки: live/warn/down. Те же смыслы, что были
     (ok/warn/bad), но в терминальной палитре — пилюля в шапке заменена
     статус-строкой, поэтому классы другие. */
  function setStatus(text, kind) {
    var el = $('status');
    if (!el) { return; }
    el.textContent = text;
    el.className = 'v ' + (kind === 'bad' ? 'down' : (kind === 'warn' ? 'warn' : 'live'));
  }

  /* setSys(text, kind) — состояние всей системы в терминальной строке. Отдельное
     поле рядом со status: строка остаётся главным экраном, и «служба молчит»
     должно быть видно в ней сразу, а не только в маленькой пилюле. */
  function setSys(text, kind) {
    var el = $('sys-state');
    if (!el) { return; }
    el.textContent = text;
    el.className = 'v ' + (kind === 'bad' ? 'down' : (kind === 'warn' ? 'warn' : 'live'));
  }

  /* Таймер держим в переменной: иначе второй тост, пришедший раньше срока,
     гасился бы таймером первого — сообщение пропадало бы через миг. */
  var toastTimer = null;

  function toast(text, kind) {
    var el = $('toast');
    if (!el) { return; }
    if (toastTimer) { window.clearTimeout(toastTimer); toastTimer = null; }
    el.textContent = text;
    el.className = 'toast' + (kind ? ' ' + kind : '');
    toastTimer = window.setTimeout(function () {
      el.className = 'toast hidden';
      toastTimer = null;
    }, kind === 'err' ? 6000 : 2500);
  }

  function fail(what, err) {
    var code = err && err.code ? ' (' + err.code + ')' : '';
    var reason = err && err.details && err.details.reason ? ' — ' + err.details.reason : '';
    if (window.console && console.error) {
      console.error('[orc] ' + what + ':', err && err.code, err && err.message, err && err.details);
    }
    toast(what + ': ' + (err && err.message ? err.message : 'неизвестная ошибка') + reason + code, 'err');
  }

  function mbps(bytesPerSec) {
    return (bytesPerSec / 1048576).toFixed(2) + ' МБ/с';
  }

  function humanSize(bytes) {
    if (!bytes) return '—';
    var units = ['Б', 'КБ', 'МБ', 'ГБ', 'ТБ'], i = 0, v = bytes;
    while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
    return v.toFixed(v < 10 && i > 0 ? 1 : 0) + ' ' + units[i];
  }

  /* Словарь статусов — из internal/api/h_service.go: ok | degraded | down |
     unknown | disabled. unknown — «не знаем» (жёлтый), disabled — «выключено
     намеренно» (нейтральный серый): это разные вещи, и путать их нельзя. */
  function pill(value) {
    var v = String(value);
    var kind = v === 'ok' ? 'ok' : (v === 'down' ? 'bad'
      : (v === 'degraded' || v === 'unknown' ? 'warn' : ''));
    return '<span class="pill ' + kind + '">' + escapeHtml(v) + '</span>';
  }

  var SERVICE_LABELS = {
    orc: 'служба orc', torrserver: 'TorrServer', core: 'ядро', dns: 'DNS'
  };

  function loadHealth() {
    if (state.inFlight.health) { return Promise.resolve(); }
    state.inFlight.health = true;
    // /health доступен без токена: по нему же удобно проверить, что orc жив.
    var t0 = Date.now();
    var ac = window.AbortController ? new AbortController() : null;
    var timer = ac ? window.setTimeout(function () { ac.abort(); }, 8000) : null;
    var opts = ac ? { signal: ac.signal } : {};
    return fetch('/api/v1/health', opts).then(function (r) {
      return r.json().catch(function () { return null; }).then(function (body) {
        if (!body || typeof body !== 'object' || !body.orc) {
          throw new Error('HTTP ' + r.status);
        }
        return body;
      });
    }).then(function (h) {
      if (!h || typeof h !== 'object') { throw new Error('Некорректный ответ /health'); }
      var torrDown = h.torrserver === 'down';
      var criticalDown = h.orc !== 'ok' || h.core === 'down' || h.dns === 'down';
      var warn = !criticalDown && (
        torrDown ||
        h.torrserver === 'degraded' || h.torrserver === 'unknown' ||
        h.core === 'degraded' || h.core === 'unknown' ||
        h.dns === 'degraded' || h.dns === 'unknown'
      );
      state.torrserverDown = torrDown;
      var rows = [
        ['Служба orc', pill(h.orc)],
        ['TorrServer', pill(h.torrserver) + (torrDown ? ' <span class="muted">(не запущен — локальные файлы работают)</span>' : '')],
        ['Ядро', pill(h.core)],
        ['DNS', pill(h.dns)],
        ['Версия', '<span class="mono">' + escapeHtml(h.version || '—') + '</span>'],
        ['Канал ТВ', h.net && h.net.link_mbps ? h.net.link_mbps + ' Мбит/с' : '—'],
        ['Время работы', Math.round((h.uptime_sec || 0) / 60) + ' мин']
      ];
      var html = '';
      rows.forEach(function (pair) {
        html += '<tr><th>' + pair[0] + '</th><td>' + pair[1] + '</td></tr>';
      });
      var ht = $('health-table');
      var tbody = ht && ht.querySelector('tbody');
      if (tbody) { tbody.innerHTML = html; }
      var age = $('health-age');
      if (age) { age.textContent = 'обновлено ' + new Date().toLocaleTimeString('ru-RU'); }
      if (criticalDown) setStatus('есть проблемы', 'bad');
      else if (torrDown) setStatus('файлы работают (без торрентов)', 'warn');
      else if (warn) setStatus('работает частично', 'warn');
      else setStatus('работает', 'ok');

      /* Терминальная строка: те же данные, но одной строкой и всегда на виду. */
      setSys(criticalDown ? 'offline' : (warn ? 'degraded' : 'online'),
             criticalDown ? 'bad' : (warn ? 'warn' : 'ok'));
      /* Задержка канала панель → orc: измеряем круг запроса /health. Поле
         терминальной строки обязано быть живым (docs/14 P-37), иначе оно
         навсегда остаётся прочерком и строке верить нельзя. */
      txt('sys-latency', (Date.now() - t0) + ' ms');
      var up = fmtUptime(h.uptime_sec);
      txt('sys-ver', h.version || '—');
      txt('sys-uptime', up);
      txt('stat-uptime', up);
      txt('stat-link', (h.net && h.net.link_mbps ? h.net.link_mbps : '—') + ' Mbps');
      txt('version', h.version || '');
    }).catch(function () {
      setStatus('orc не отвечает', 'bad');
      setSys('offline', 'bad');
      txt('sys-latency', '—');
    })['finally'](function () {
      if (timer) { window.clearTimeout(timer); }
      state.inFlight.health = false;
    });
  }

  function revealAuthPrompt() {
    var ap = $('auth-panel');
    if (!ap) { return; }
    var pEl = ap.querySelector('p');
    var tokEl = $('token');
    var saveEl = $('save-token');
    if (pEl) {
      pEl.innerHTML = '<span class="tv-warn">Нужен токен доступа</span> — введите токен из конфигурации (поле <code>auth.token</code>) и нажмите «Сохранить в браузере».';
    }
    if (tokEl) { tokEl.style.display = ''; }
    if (saveEl) { saveEl.style.display = ''; }
  }

  function loadSchema() {
    return api('/api/v1/meta/schema').then(function (s) {
      if (!s) { return; }
      state.ports = s.ports || {};
      var p = state.ports;
      txt('ports', 'API ' + (p.api || '—') + ' · HLS ' + (p.hls || '—') + ' · файлы ' + (p.files || '—') + ' · DNS ' + (p.dns || '—'));
      var ap = $('auth-panel');
      if (ap) {
        var pEl = ap.querySelector('p');
        var tokEl = $('token');
        var saveEl = $('save-token');
        if (s.authDisabled) {
          if (pEl) pEl.innerHTML = '<strong class="tv-ok">✓ Авторизация отключена (auth.disabled)</strong> — токен не требуется ни для веб-интерфейса, ни для ТВ.';
          if (tokEl) tokEl.style.display = 'none';
          if (saveEl) saveEl.style.display = 'none';
        } else {
          if (pEl) pEl.innerHTML = 'Токен из <code>config\\orc.config.json</code> (поле <code>auth.token</code>) — тот же, что вводится на телевизоре. Хранится только в этом браузере.';
          if (tokEl) tokEl.style.display = '';
          if (saveEl) saveEl.style.display = '';
        }
      }
    }).catch(function () { /* токен ещё не введён */ });
  }

  function renderTorrents() {
    var filter = ($('torrent-filter') && $('torrent-filter').value || '').toLowerCase();
    var list = state.torrents.filter(function (t) {
      if (!filter) return true;
      return String(t.title || t.hash || '').toLowerCase().indexOf(filter) >= 0;
    });
    var rows = list.map(function (t) {
      var title = escapeHtml(t.title || t.hash);
      /* hash приходит из ответа TorrServer: в атрибут подставляем только
         экранированным — иначе кавычка в значении закрывает атрибут и даёт
         произвольный HTML в админ-панели (ревью 10, п.6.1). */
      var hashRaw = String(t.hash || '');
      var hash = escapeHtml(hashRaw);
      var sendPayload = escapeHtml(JSON.stringify({ type: 'torrent', hash: hashRaw, fileId: 0 }));
      return '<tr>' +
        '<td>' + title + '<span class="cell-sub mono">' + escapeHtml(hashRaw.slice(0, 16)) + '…</span></td>' +
        '<td>' + (t.inDb
          ? '<span class="pill warn" title="TorrServer держит раздачу в базе, но не в памяти: скорости и сиды у неё нулевые, пока мотор её не поднимет">в базе</span>'
          : escapeHtml(t.state || '')) + '</td>' +
        '<td class="num">' + Math.round((t.progress || 0) * 100) + '%</td>' +
        '<td class="num">' + mbps(t.downBps || 0) + '</td>' +
        '<td class="num">' + mbps(t.upBps || 0) + '</td>' +
        '<td class="num">' + (t.seeds || 0) + '</td>' +
        '<td class="num">' + (t.peers || 0) + '</td>' +
        '<td><button data-hash="' + hash + '" class="btn btn-sm btn-danger">удалить</button></td>' +
        '<td><button class="btn btn-sm tv-send" data-send=\'' + sendPayload + '\'>на ТВ</button></td>' +
        '</tr>';
    });
    var tt = $('torrents-table');
    var tbody = tt && tt.querySelector('tbody');
    var torrOfflineMsg = state.torrentErrorCode === 'UPSTREAM_DOWN' || state.torrserverDown;
    if (tbody) {
      tbody.innerHTML = rows.join('') ||
        '<tr><td colspan="9" class="muted">' + (state.torrents.length ? 'ничего не найдено по фильтру' :
          (torrOfflineMsg
            ? 'TorrServer не запущен — торренты отключены (локальные файлы работают)'
            : (state.torrentError ? 'ошибка загрузки раздач: ' + escapeHtml(state.torrentError) : 'раздач нет'))) + '</td></tr>';
    }
    var total = $('torrents-total');
    if (total) {
      var down = 0, up = 0, i;
      for (i = 0; i < state.torrents.length; i += 1) {
        down += state.torrents[i].downBps || 0;
        up += state.torrents[i].upBps || 0;
      }
      total.textContent = 'раздач: ' + state.torrents.length + ' · ↓ ' + mbps(down) + ' · ↑ ' + mbps(up) +
        (torrOfflineMsg ? ' · TorrServer не запущен' :
          (state.torrentError ? ' · ошибка обновления: ' + state.torrentError : ''));
      txt('stat-torrents', String(state.torrents.length));
      txt('stat-down', mbps(down));
      buildTicker();
    }
    var dels = tt ? tt.querySelectorAll('button.btn-danger') : [];
    for (var j = 0; j < dels.length; j++) {
      dels[j].onclick = function (ev) {
        var hash = ev.target.getAttribute('data-hash');
        if (!hash) { return; }
        busy(ev.target, api('/api/v1/torrents/' + encodeURIComponent(hash) + '?dropCache=true', { method: 'DELETE' }))
          .then(loadTorrents, function (e) { fail('не удалось удалить', e); });
      };
    }
  }

  /* ---- журнал клиента ТВ (GET /api/v1/client-log) ----
     Панель — единственное место, где видно, что происходит на телевизоре: у ТВ
     нет консоли, а клиент присылает стадию запуска и причину падения. Если
     список пуст, значит клиент не смог даже отправить сообщение (нет адреса
     сервера или сети) — это тоже диагноз, поэтому пишем это словами. */
  function renderClientLog(res) {
    var tbody = $('clientlog-table') && $('clientlog-table').querySelector('tbody');
    if (!tbody) { return; }
    var entries = (res && res.entries) || [];
    if (!entries.length) {
      tbody.innerHTML = '<tr><td colspan="4" class="muted">сообщений нет: клиент ТВ ' +
        'ещё не отправлял журнал (не запускался, не настроен адрес orc или нет сети)</td></tr>';
      txt('clientlog-age', 'пусто');
      return;
    }
    var rows = [];
    var i;
    for (i = entries.length - 1; i >= 0 && rows.length < 20; i -= 1) {
      var e = entries[i] || {};
      var meta = [];
      if (e.version) { meta.push('v' + e.version); }
      if (e.state) { meta.push(e.state); }
      rows.push('<tr>' +
        '<td class="mono">' + escapeHtml(clockText(e.time)) + '</td>' +
        '<td>' + escapeHtml(e.stage || '') +
        (meta.length ? '<span class="cell-sub" title="' + escapeHtml(e.env || '') + '">' + escapeHtml(meta.join(' · ')) + '</span>' : '') +
        '</td>' +
        '<td>' + escapeHtml(e.message || '') +
        (e.detail ? '<span class="cell-sub mono" title="' + escapeHtml(String(e.detail)) + '">' + escapeHtml(String(e.detail).slice(0, 1200)) + '</span>' : '') +
        '</td>' +
        '<td class="mono">' + escapeHtml(e.client || '') + '</td>' +
        '</tr>');
    }
    tbody.innerHTML = rows.join('');
    txt('clientlog-age', res && res.lastAt ? ('последнее: ' + clockText(res.lastAt)) : 'обновлено');
  }

  function loadClientLog() {
    if (state.inFlight.clientLog) { return Promise.resolve(); }
    state.inFlight.clientLog = true;
    return api('/api/v1/client-log').then(renderClientLog).catch(function (e) {
      var tbody = $('clientlog-table') && $('clientlog-table').querySelector('tbody');
      if (tbody) {
        tbody.innerHTML = '<tr><td colspan="4" class="muted">журнал недоступен: ' +
          escapeHtml(e && e.message ? e.message : String(e)) + '</td></tr>';
      }
      txt('clientlog-age', 'нет связи');
    })['finally'](function () {
      state.inFlight.clientLog = false;
    });
  }

  function loadTorrents(quiet) {
    if (quiet && state.inFlight.torrents) { return Promise.resolve(); }
    state.inFlight.torrents = true;
    return api('/api/v1/torrents').then(function (data) {
      /* docs/08 §4: ответ — массив раздач (итоговые скорости считаем на месте). */
      state.torrents = data && data.length !== undefined ? data : ((data && data.torrents) || []);
      state.torrentError = '';
      state.torrentErrorCode = '';
      renderTorrents();
    }).catch(function (e) {
      state.torrentErrorCode = e && e.code ? String(e.code) : '';
      state.torrentError = (e && e.message ? e.message : 'неизвестная ошибка') +
        (e && e.code ? ' (' + e.code + ')' : '');
      /* Ошибка должна остаться видимой и после короткого тоста: при quiet-поллинге
         каждые 3 с показываем её в секции раздач и не затираем последний снимок. */
      renderTorrents();
      if (e && e.code === 'AUTH_FAILED') {
        setStatus('нужен токен', 'warn');
        revealAuthPrompt();
      }
      if (!quiet) { fail('не удалось получить раздачи', e); }
    })['finally'](function () {
      state.inFlight.torrents = false;
    });
  }

  function normPath(p) {
    var s = String(p || '').replace(/^\s+|\s+$/g, '');
    if ((s.charAt(0) === '"' && s.charAt(s.length - 1) === '"') ||
        (s.charAt(0) === "'" && s.charAt(s.length - 1) === "'")) {
      s = s.slice(1, -1).replace(/^\s+|\s+$/g, '');
    }
    if (!s) { return ''; }
    if (/^[a-zA-Z]:[\\/]*$/.test(s)) { return s.slice(0, 2) + '\\'; }
    if (s === '/') { return '/'; }
    return s.replace(/[\\/]+$/, '');
  }

  function parentDir(curPath) {
    var clean = normPath(curPath);
    if (!clean || clean === '/' || /^[a-zA-Z]:\\$/.test(clean)) { return ''; }
    var idx = Math.max(clean.lastIndexOf('/'), clean.lastIndexOf('\\'));
    if (idx < 0) { return ''; }
    if (idx === 0 && clean.charAt(0) === '/') { return '/'; }
    if (/^[a-zA-Z]:\\/.test(clean) && idx === 2) { return clean.slice(0, 3); }
    return clean.slice(0, idx);
  }

  function fileDownloadUrl(filePath) {
    var url = '/api/v1/files/download?path=' + encodeURIComponent(filePath || '');
    var t = token();
    if (t) { url += '&token=' + encodeURIComponent(t); }
    return url;
  }

  function renderFileEntries(entries, curPath, parent) {
    var nav = [];
    if (curPath) {
      nav.push('<li><a href="#" class="dir-link" data-path="">↩ к папкам и дискам</a></li>');
      if (parent !== null && parent !== undefined && normPath(parent) !== normPath(curPath)) {
        nav.push('<li><a href="#" class="dir-link" data-path="' + escapeHtml(parent) + '">📁 .. (вверх)</a></li>');
      }
    }
    var items = entries.map(function (e) {
      if (e.type === 'dir') {
        return '<li><a href="#" class="dir-link" data-path="' + escapeHtml(e.path) + '">📁 ' +
          escapeHtml(e.name) + '</a></li>';
      }
      var dlUrl = fileDownloadUrl(e.path || e.name);
      var icon = (e.media || e.id) ? '🎬 ' : '📄 ';
      var label = icon + escapeHtml(e.name) +
        (e.size ? ' <span class="muted">(' + humanSize(e.size) + ')</span>' : '');
      var dlBtn = ' <a class="btn btn-sm" href="' + escapeHtml(dlUrl) + '" download="' +
        escapeHtml(e.name) + '">скачать</a>';
      var send = '';
      if (e.media || e.id) {
        var srcPayload = e.id
          ? { type: 'file', id: e.id, path: e.path }
          : { type: 'file', path: e.path };
        send = ' <button class="btn btn-sm tv-send" data-send=\'' +
          escapeHtml(JSON.stringify(srcPayload)) + '\'>на ТВ</button>';
      }
      return '<li><a class="file-dl-link" href="' + escapeHtml(dlUrl) + '" download="' +
        escapeHtml(e.name) + '">' + label + '</a>' + dlBtn + send + '</li>';
    });
    var el = $('files-list');
    if (!el) { return; }
    var allItems = nav.concat(items);
    el.innerHTML = allItems.join('') ||
      '<li class="empty"><span class="big">🗀</span>папка пуста</li>';
    var links = el.querySelectorAll('a.dir-link');
    for (var i = 0; i < links.length; i++) {
      links[i].onclick = function (ev) {
        ev.preventDefault();
        var a = ev.target.closest ? ev.target.closest('a') : ev.target;
        var nextPath = a ? a.getAttribute('data-path') : null;
        if (nextPath !== null) { loadFiles(nextPath); }
      };
    }
  }

  function loadFiles(path) {
    var cleanPath = typeof path === 'string' ? normPath(path) : path;
    if ($('path') && typeof cleanPath === 'string') { $('path').value = cleanPath; }
    var url = '/api/v1/files' + (cleanPath ? ('?path=' + encodeURIComponent(cleanPath)) : '');
    return api(url).then(function (data) {
      var entries = (data && data.entries) || [];
      var curPath = (data && typeof data.path === 'string') ? data.path : (typeof cleanPath === 'string' ? cleanPath : '');
      if (data && Array.isArray(data.roots)) { state.roots = data.roots.slice(); }
      if (data && typeof data.restrictToRoots === 'boolean') { state.restrictToRoots = data.restrictToRoots; }
      var parent = (data && data.parent !== undefined) ? data.parent : parentDir(curPath);
      if (data && data.isFile) {
        state.currentPath = (parent !== null && parent !== undefined) ? parent : '';
        state.parentPath = parentDir(state.currentPath);
      } else {
        state.currentPath = curPath;
        state.parentPath = parent;
      }
      renderFileEntries(entries, curPath, parent);
    }).catch(function (e) {
      if (e && e.details && e.details.isFile && e.details.path) {
        var d = e.details;
        var fileParent = (d.parent !== undefined && d.parent !== null) ? d.parent : parentDir(d.path);
        state.currentPath = fileParent || '';
        state.parentPath = parentDir(state.currentPath);
        renderFileEntries([{
          type: 'file',
          name: d.name || d.path,
          path: d.path,
          size: d.size || 0,
          media: d.media !== false
        }], d.path, fileParent);
        return;
      }
      if (e && e.code === 'AUTH_FAILED') {
        revealAuthPrompt();
        var fl = $('files-list');
        if (fl) {
          fl.innerHTML = '<li class="empty">Нужен токен доступа — введите его в поле сверху</li>';
        }
        return;
      }
      fail('не удалось получить список', e);
    });
  }

  function escapeHtml(s) {
    return String(s).replace(/[&<>"']/g, function (c) {
      return ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c];
    });
  }

  // --- обработчики ---

  on('clientlog-refresh', 'click', function () { loadClientLog(); });

  on('save-token', 'click', function () {
    var tokEl = $('token');
    var nextToken = tokEl ? tokEl.value.trim() : '';
    window.localStorage.setItem('orc.token', nextToken);
    state.token = nextToken;
    loadSchema();
    loadTorrents();
    loadRoots();
    loadClientLog();
    if (window.orc && window.orc.refreshTv) { window.orc.refreshTv(); }
    var pathEl = $('path');
    loadFiles(pathEl ? pathEl.value.trim() : '');
    toast('Токен сохранён', 'ok');
  });

  on('add-magnet', 'click', function () {
    var magEl = $('magnet');
    var magnet = magEl ? magEl.value.trim() : '';
    if (!magnet) { toast('Вставьте magnet-ссылку', 'err'); return; }
    var btn = $('add-magnet');
    busy(btn, api('/api/v1/torrents', { method: 'POST', body: { magnet: magnet, saveToDb: true } }))
      .then(function () {
        if (magEl) { magEl.value = ''; }
        toast('Раздача добавлена', 'ok');
        return loadTorrents();
      }, function (e) { fail('не удалось добавить', e); });
  });

  on('browse', 'click', function () {
    var pathEl = $('path');
    loadFiles(pathEl ? pathEl.value.trim() : '');
  });

  on('browse-up', 'click', function () {
    var cur = state.currentPath || ($('path') ? $('path').value.trim() : '');
    if (!cur) { loadFiles(''); return; }
    var up = state.parentPath !== null && state.parentPath !== undefined
      ? state.parentPath
      : parentDir(cur);
    loadFiles(up);
  });

  on('pin-root', 'click', function () {
    var target = state.currentPath || ($('path') ? $('path').value.trim() : '');
    if (!target) {
      toast('Сначала откройте папку, которую хотите закрепить', 'warn');
      return;
    }
    var list = state.roots ? state.roots.slice() : [];
    var normTarget = normPath(target);
    var exists = list.some(function (r) { return normPath(r) === normTarget; });
    if (!exists) { list.push(target); }
    var btn = $('pin-root');
    busy(btn, api('/api/v1/config', { method: 'PUT', body: { files: { roots: list } } }))
      .then(function (cfg) {
        renderRoots(cfg);
        toast('Папка закреплена', 'ok');
      }, function (e) { fail('не удалось закрепить папку', e); });
  });

  /* ---- папки с фильмами (files.roots) ----
     Раньше корни задавались только руками в config\orc.config.json. Без них скан
     находил 0 файлов, у файлов не было id, /play их не находил, а «Главная» на ТВ
     оставалась пустой. Здесь — правка того же списка из морды. */

  /* rootsFromText — одна строка = одна папка; пустые строки и дубли отбрасываем. */
  function rootsFromText(value) {
    var parts = String(value || '').split(/\r?\n/);
    var out = [];
    var i;
    var t;
    for (i = 0; i < parts.length; i += 1) {
      t = parts[i].replace(/^\s+|\s+$/g, '');
      if (t && out.indexOf(t) < 0) { out.push(t); }
    }
    return out;
  }

  function renderRoots(cfg) {
    var roots = (cfg && cfg.files && cfg.files.roots) || [];
    if (cfg && cfg.files && typeof cfg.files.restrictToRoots === 'boolean') {
      state.restrictToRoots = cfg.files.restrictToRoots;
    }
    state.roots = roots.slice();
    var el = $('roots');
    if (el) { el.value = roots.join('\n'); }
    var box = $('roots-status');
    if (box) {
      box.innerHTML = '<li class="muted">закреплённых папок: ' + roots.length +
        (roots.length ? '' : ' (можно открывать любую папку в поле выше)') + '</li>';
    }
    return roots;
  }

  /* rootsLines — статус «почему пусто» с сервера (GET /api/v1/home → status).
     Причины считает orc: в морде и на ТВ не должно быть двух разных списков. */
  function rootsLines(status) {
    var st = status || {};
    var lines = ['папок: ' + ((st.fileRoots || []).length) +
      ' · файлов в каталоге: ' + (st.sources || 0) +
      ' · torrserver: ' + (st.torrserver || 'неизвестно')];
    var hints = st.hints || [];
    var i;
    for (i = 0; i < hints.length; i += 1) { lines.push(hints[i]); }
    return lines;
  }

  function showRootsStatus(lines) {
    var box = $('roots-status');
    if (!box) { return; }
    var out = [];
    var i;
    for (i = 0; i < lines.length; i += 1) { out.push('<li>' + escapeHtml(lines[i]) + '</li>'); }
    box.innerHTML = out.join('');
  }

  function loadRoots() {
    return api('/api/v1/config').then(function (cfg) {
      renderRoots(cfg);
      return cfg;
    }, function (e) {
      /* 401 — токен ещё не введён (или введён неверный): это не ошибка морды,
         а обычное состояние первого запуска. Тост здесь только мешал бы. */
      if (e && e.code === 'AUTH_FAILED') {
        revealAuthPrompt();
        return null;
      }
      fail('не удалось прочитать конфиг', e);
      return null;
    });
  }

  on('roots-save', 'click', function () {
    var roots = rootsFromText($('roots') ? $('roots').value : '');
    if (!roots.length && state.restrictToRoots) {
      toast('Укажите хотя бы одну папку с фильмами (например D:\\Movies)', 'warn');
      return;
    }
    var btn = $('roots-save');
    /* Шлём только files.roots: остальные части блока files orc сохраняет прежними
       (PUT /api/v1/config — частичное обновление). */
    busy(btn, api('/api/v1/config', { method: 'PUT', body: { files: { roots: roots } } }))
      .then(function (cfg) {
        renderRoots(cfg);
        loadFiles('');
        toast(roots.length ? 'Папки сохранены' : 'Список закреплённых папок очищен', 'ok');
      }, function (e) { fail('не удалось сохранить папки', e); });
  });

  on('roots-check', 'click', function () {
    var btn = $('roots-check');
    busy(btn, api('/api/v1/home')).then(function (res) {
      showRootsStatus(rootsLines(res && res.status));
    }, function (e) {
      showRootsStatus(['orc не ответил: ' + (e && e.message ? e.message : 'ошибка')]);
    });
  });

  var scanPollGen = 0;
  var scanPollTimer = null;

  function pollScanJob(jobId, attempt, gen) {
    if (!jobId || attempt > 40 || gen !== scanPollGen) { return; }
    api('/api/v1/jobs/' + encodeURIComponent(jobId)).then(function (job) {
      if (gen !== scanPollGen) { return; }
      if (!job || (job.state !== 'running' && job.state !== 'queued')) {
        if (job && job.state === 'done') {
          var n = job.result && typeof job.result.files === 'number' ? job.result.files : null;
          toast('Скан завершён' + (n !== null ? ': файлов ' + n : ''), 'ok');
          var pathEl = $('path');
          loadFiles(pathEl ? pathEl.value.trim() : '');
          loadRoots();
        } else if (job && job.state === 'failed') {
          toast('Скан завершился с ошибкой: ' + (job.error || 'ошибка'), 'err');
        }
        return;
      }
      scanPollTimer = window.setTimeout(function () { pollScanJob(jobId, attempt + 1, gen); }, 350);
    }, function () { /* игнорируем временный сбой опроса задачи */ });
  }

  on('scan', 'click', function () {
    /* Пусто — значит сканируем сохранённые files.roots (их и правит блок выше).
       Несохранённые строки из поля папок сюда не попадают: orc отклонит путь вне
       разрешённых корней, и это выглядело бы как «скан сломался». */
    var pathEl = $('path');
    var roots = pathEl && pathEl.value.trim() ? [pathEl.value.trim()] : [];
    var btn = $('scan');
    busy(btn, api('/api/v1/library/scan', { method: 'POST', body: { roots: roots, mode: 'incremental' } }))
      .then(function (res) {
        var jobId = res && res.jobId ? res.jobId : '';
        toast('Задача запущена: ' + (jobId || '—'), 'ok');
        if (jobId) {
          if (scanPollTimer) { window.clearTimeout(scanPollTimer); scanPollTimer = null; }
          scanPollGen += 1;
          pollScanJob(jobId, 0, scanPollGen);
        }
      }, function (e) { fail('не удалось запустить скан', e); });
  });

  function bindEnter(inputId, btnId) {
    on(inputId, 'keydown', function (ev) {
      if (!ev || (ev.key !== 'Enter' && ev.keyCode !== 13)) { return; }
      if (ev.preventDefault) { ev.preventDefault(); }
      var b = $(btnId);
      if (b && !b.disabled && typeof b.click === 'function') { b.click(); }
      else if (b && !b.disabled && typeof b.onclick === 'function') { b.onclick(); }
    });
  }
  bindEnter('magnet', 'add-magnet');
  bindEnter('path', 'browse');
  bindEnter('token', 'save-token');

  var filterEl = $('torrent-filter');
  if (filterEl) { filterEl.oninput = renderTorrents; }

  on('net-status', 'click', function () {
    var btn = $('net-status');
    busy(btn, api('/api/v1/net/status')).then(function (s) {
      txt('net-out', JSON.stringify(s, null, 2));
    }, function (e) {
      txt('net-out', 'недоступно: ' + e.message + (e.code ? ' (' + e.code + ')' : ''));
    });
  });

  /* Мост для web/tv.js (раздел «ТВ»): тот же транспорт и экранирование. */
  window.orc = { api: api, escapeHtml: escapeHtml, humanSize: humanSize, toast: toast, busy: busy };

  /* ---- подсветка текущего раздела ----
     Навигация — якорями, но «где я сейчас» без подсказки не видно: рамка фокуса
     пропадает после клика, а пять секций не помещаются в экран. Помечаем ссылку
     раздела, который сейчас ближе всего к верху экрана. */
  function highlightSection() {
    var links = document.querySelectorAll('nav.sections a');
    var sections = [];
    var i;
    for (i = 0; i < links.length; i += 1) {
      var el = document.getElementById(links[i].getAttribute('href').slice(1));
      if (el) { sections.push({ el: el, link: links[i] }); }
    }
    if (!sections.length) { return; }
    var current = sections[0];
    var docEl = document.documentElement || document.body;
    var atBottom = typeof window.innerHeight === 'number' && typeof window.scrollY === 'number' &&
      docEl && docEl.scrollHeight > window.innerHeight &&
      (window.innerHeight + window.scrollY >= docEl.scrollHeight - 4);
    if (atBottom) {
      current = sections[sections.length - 1];
    } else {
      for (i = 0; i < sections.length; i += 1) {
        if (sections[i].el.getBoundingClientRect().top - 100 <= 0) { current = sections[i]; }
      }
    }
    for (i = 0; i < sections.length; i += 1) {
      if (sections[i].link === current.link) {
        sections[i].link.setAttribute('aria-current', 'page');
        sections[i].link.className = 'current';
      } else {
        sections[i].link.removeAttribute('aria-current');
        sections[i].link.className = '';
      }
    }
  }

  window.addEventListener('scroll', highlightSection, { passive: true });

  // --- старт ---
  /* Всё, что touching DOM, под защитой: если морда не смогла подняться, пользователь
     должен увидеть причину, а не пустую страницу. */
  try {
    var tokenField = $('token');
    if (tokenField) { tokenField.value = token(); }
    highlightSection();
    clock();
    setInterval(clock, 1000);
    loadHealth();
    buildTicker();
    setInterval(buildTicker, 5000);
    setInterval(loadHealth, 15000);
    loadSchema().then(function () { return loadTorrents(!token()); });
    /* Живые цифры раздач: без периодического перезапроса панель навсегда
       показывала снимок первого ответа (нули поднятия из БД), а тикер лишь
       перерисовывал те же числа. Период как у ТВ — 3 с. */
    setInterval(function () {
      if (document.hidden === true) { return; }
      state.torrentPollTick = (state.torrentPollTick + 1) % 5;
      if ((state.torrserverDown || state.torrentErrorCode === 'UPSTREAM_DOWN') && state.torrentPollTick !== 0) {
        return;
      }
      loadTorrents(true);
    }, 3000);
    loadRoots();
    loadFiles('');
    loadClientLog();
    setInterval(function () {
      if (document.hidden === true) { return; }
      loadClientLog();
    }, 15000);
    if (document.addEventListener) {
      document.addEventListener('visibilitychange', function () {
        if (document.hidden === false) {
          loadHealth();
          loadTorrents(true);
          loadClientLog();
        }
      });
    }
  } catch (e) {
    if (window.console && console.error) {
      console.error('[морда] не запустилась: ' + (e && e.message ? e.message : e));
    }
    toast('морда не запустилась: ' + (e && e.message ? e.message : e), 'err');
  }
})();
