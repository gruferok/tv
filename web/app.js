/* Веб-морда orc: без фреймворков, без сборки, ES5-стиль (морда живёт в обычном
 * браузере ПК, ограничения Tizen 3.0 к ней не относятся — но зависимостей нет).
 * Оформление — web/style.css, правила сверяет tools/check-ui.py (docs/14 P-34). */
(function () {
  'use strict';

  var state = { token: '', ports: {}, torrents: [], torrentError: '' };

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
    toast(what + ': ' + (err && err.message ? err.message : 'неизвестная ошибка') + code, 'err');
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
    // /health доступен без токена: по нему же удобно проверить, что orc жив.
    var t0 = Date.now();
    return fetch('/api/v1/health').then(function (r) { return r.json(); }).then(function (h) {
      var rows = [
        ['Служба orc', pill(h.orc)],
        ['TorrServer', pill(h.torrserver)],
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
      var tbody = $('health-table').querySelector('tbody');
      if (tbody) { tbody.innerHTML = html; }
      var age = $('health-age');
      if (age) { age.textContent = 'обновлено ' + new Date().toLocaleTimeString('ru-RU'); }
      var worst = [h.orc, h.torrserver, h.core, h.dns];
      if (worst.indexOf('down') >= 0) setStatus('есть проблемы', 'bad');
      else if (worst.indexOf('degraded') >= 0 || worst.indexOf('unknown') >= 0) setStatus('работает частично', 'warn');
      else setStatus('работает', 'ok');

      /* Терминальная строка: те же данные, но одной строкой и всегда на виду. */
      var bad = worst.indexOf('down') >= 0;
      var warn = worst.indexOf('degraded') >= 0 || worst.indexOf('unknown') >= 0;
      setSys(bad ? 'offline' : (warn ? 'degraded' : 'online'),
             bad ? 'bad' : (warn ? 'warn' : 'ok'));
      /* Задержка канала панель → orc: измеряем круг запроса /health. Поле
         терминальной строки обязано быть живым (docs/14 P-37), иначе оно
         навсегда остаётся прочерком и строке верить нельзя. */
      txt('sys-latency', (Date.now() - t0) + ' ms');
      var up = fmtUptime(h.uptime_sec);
      txt('sys-ver', h.version || '—');
      txt('sys-uptime', up);
      txt('stat-uptime', up);
      txt('stat-link', (h.net && h.net.link_mbps ? h.net.link_mbps : '—') + ' Mbps');
      $('version').textContent = h.version || '';
    }).catch(function () {
      setStatus('orc не отвечает', 'bad');
      setSys('offline', 'bad');
      txt('sys-latency', '—');
    });
  }

  function loadSchema() {
    return api('/api/v1/meta/schema').then(function (s) {
      state.ports = s.ports || {};
      var p = state.ports;
      $('ports').textContent = 'API ' + p.api + ' · HLS ' + p.hls + ' · файлы ' + p.files + ' · DNS ' + p.dns;
      if (s.authDisabled) {
        var ap = $('auth-panel');
        if (ap) {
          var pEl = ap.querySelector('p');
          if (pEl) pEl.innerHTML = '<strong style="color: var(--ok);">✓ Авторизация отключена (auth.disabled)</strong> — токен не требуется ни для веб-интерфейса, ни для ТВ.';
          $('token').style.display = 'none';
          $('save-token').style.display = 'none';
          if ($('rotate-token')) { $('rotate-token').style.display = 'none'; }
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
        '<td>' + title + '<span class="cell-sub mono">' + escapeHtml(hash.slice(0, 16)) + '…</span></td>' +
        '<td>' + (t.inDb
          ? '<span class="pill warn" title="TorrServer держит раздачу в базе, но не в памяти: скорости и сиды у неё нулевые, пока мотор её не поднимет">в базе</span>'
          : escapeHtml(t.state || '')) + '</td>' +
        '<td class="num">' + Math.round((t.progress || 0) * 100) + '%</td>' +
        '<td class="num">' + mbps(t.downBps || 0) + '</td>' +
        '<td class="num">' + mbps(t.upBps || 0) + '</td>' +
        '<td class="num">' + (t.seeds || 0) + '</td>' +
        '<td class="num">' + (t.peers || 0) + '</td>' +
        '<td><button data-hash="' + hash + '" class="btn btn-sm wizard-pick">файлы</button> ' +
        '<button data-hash="' + hash + '" class="btn btn-sm btn-danger">удалить</button></td>' +
        '<td><button class="btn btn-sm tv-send" data-send=\'' + sendPayload + '\'>на ТВ</button></td>' +
        '</tr>';
    });
    var tbody = $('torrents-table').querySelector('tbody');
    if (tbody) {
      tbody.innerHTML = rows.join('') ||
        '<tr><td colspan="9" class="muted">' + (state.torrents.length ? 'ничего не найдено по фильтру' :
          (state.torrentError ? 'ошибка загрузки раздач: ' + escapeHtml(state.torrentError) : 'раздач нет')) + '</td></tr>';
    }
    var total = $('torrents-total');
    if (total) {
      var down = 0, up = 0, i;
      for (i = 0; i < state.torrents.length; i += 1) {
        down += state.torrents[i].downBps || 0;
        up += state.torrents[i].upBps || 0;
      }
      total.textContent = 'раздач: ' + state.torrents.length + ' · ↓ ' + mbps(down) + ' · ↑ ' + mbps(up) +
        (state.torrentError ? ' · ошибка обновления: ' + state.torrentError : '');
      txt('stat-torrents', String(state.torrents.length));
      txt('stat-down', mbps(down));
      buildTicker();
    }
    var picks = $('torrents-table').querySelectorAll('button.wizard-pick');
    for (var k = 0; k < picks.length; k++) {
      picks[k].onclick = function (ev) {
        var h = ev.target.getAttribute('data-hash');
        if (h) { openWizard(h, ''); }
      };
    }
    var dels = $('torrents-table').querySelectorAll('button.btn-danger');
    for (var j = 0; j < dels.length; j++) {
      dels[j].onclick = function (ev) {
        var hash = ev.target.getAttribute('data-hash');
        if (!hash) { return; }
        busy(ev.target, api('/api/v1/torrents/' + hash + '?dropCache=true', { method: 'DELETE' }))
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
    return api('/api/v1/client-log').then(renderClientLog).catch(function (e) {
      var tbody = $('clientlog-table') && $('clientlog-table').querySelector('tbody');
      if (tbody) {
        tbody.innerHTML = '<tr><td colspan="4" class="muted">журнал недоступен: ' +
          escapeHtml(e && e.message ? e.message : String(e)) + '</td></tr>';
      }
      txt('clientlog-age', 'нет связи');
    });
  }

  function loadTorrents(quiet) {
    return api('/api/v1/torrents').then(function (data) {
      /* docs/08 §4: ответ — массив раздач (итоговые скорости считаем на месте). */
      state.torrents = data && data.length !== undefined ? data : (data.torrents || []);
      state.torrentError = '';
      renderTorrents();
    }).catch(function (e) {
      state.torrentError = (e && e.message ? e.message : 'неизвестная ошибка') +
        (e && e.code ? ' (' + e.code + ')' : '');
      /* Ошибка должна остаться видимой и после короткого тоста: при quiet-поллинге
         каждые 3 с показываем её в секции раздач и не затираем последний снимок. */
      renderTorrents();
      if (e && e.code === 'AUTH_FAILED') { setStatus('нужен токен', 'warn'); }
      if (!quiet) { fail('не удалось получить раздачи', e); }
    });
  }

  function loadFiles(path) {
    var url = '/api/v1/files' + (path ? ('?path=' + encodeURIComponent(path)) : '');
    return api(url).then(function (data) {
      var items = (data.entries || []).map(function (e) {
        var icon = e.type === 'dir' ? '📁' : '🎬';
        var label = icon + ' ' + escapeHtml(e.name) +
          (e.size ? ' <span class="muted">(' + humanSize(e.size) + ')</span>' : '');
        /* «На ТВ» умеем только для файлов из каталога: /play резолвит источник по id
           библиотеки (f_xxxx). Остальное — честная подсказка, а не кнопка, которая упадёт. */
        var send = '';
        if (e.type !== 'dir' && e.id) {
          send = ' <button class="btn btn-sm tv-send" data-send=\'' +
            JSON.stringify({ type: 'file', id: e.id }) + '\'>на ТВ</button>';
        } else if (e.type !== 'dir' && e.media) {
          send = ' <span class="muted" title="файл ещё не в каталоге — нажмите «Пересканировать»">не в каталоге</span>';
        }
        return '<li><a href="#" data-path="' + escapeHtml(e.path) + '">' + label + '</a>' + send + '</li>';
      });
      var el = $('files-list');
      el.innerHTML = items.join('') ||
        '<li class="empty"><span class="big">🗀</span>пусто — укажите путь или разрешённые корни в конфиге</li>';
      var links = el.querySelectorAll('a');
      for (var i = 0; i < links.length; i++) {
        links[i].onclick = function (ev) {
          ev.preventDefault();
          var a = ev.target.closest ? ev.target.closest('a') : ev.target;
          if (a) { loadFiles(a.getAttribute('data-path')); }
        };
      }
    }).catch(function (e) { fail('не удалось получить список', e); });
  }

  function escapeHtml(s) {
    return String(s).replace(/[&<>"']/g, function (c) {
      return ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c];
    });
  }

  // --- обработчики ---

  on('clientlog-refresh', 'click', function () { loadClientLog(); });

  on('save-token', 'click', function () {
    window.localStorage.setItem('orc.token', $('token').value.trim());
    state.token = $('token').value.trim();
    loadSchema();
    loadTorrents();
    loadRoots();
    loadFiles($('path').value.trim());
    toast('Токен сохранён', 'ok');
  });

  on('rotate-token', 'click', function () {
    if (window.confirm && !window.confirm('Выпустить новый токен на сервере? Старый токен на ТВ перестанет действовать.')) {
      return;
    }
    var btn = $('rotate-token');
    busy(btn, api('/api/v1/auth/token/rotate', { method: 'POST', retries: 0 }))
      .then(function (res) {
        var next = res && res.token ? String(res.token).trim() : '';
        if (next) {
          if ($('token')) { $('token').value = next; }
          window.localStorage.setItem('orc.token', next);
          state.token = next;
        }
        toast('Новый токен сохранён в браузере (обновите его на ТВ)', 'ok');
      })
      .catch(function (err) { toast('Не удалось сменить токен: ' + (err && err.message || err), 'err'); });
  });

  /* ---- мастер раздачи (P-18): magnet → выбор файла → предзагрузка → смотреть здесь / на ТВ ---- */

  var wizard = {
    hash: '',
    title: '',
    files: [],
    fileId: 0,
    timer: null,
    session: '',
    preloading: false
  };

  function stopWizardTimer() {
    if (wizard.timer) {
      clearInterval(wizard.timer);
      wizard.timer = null;
    }
  }

  function stopWizardLocalSession() {
    var sess = wizard.session;
    wizard.session = '';
    var vp = $('wizard-player');
    if (vp) {
      if (typeof vp.pause === 'function') { vp.pause(); }
      vp.src = '';
    }
    var wrap = $('wizard-player-wrap');
    if (wrap) { wrap.className = 'wizard-player-wrap hidden'; }
    if (sess) {
      api('/api/v1/play/' + encodeURIComponent(sess) + '/stop', { method: 'POST', retries: 0 })
        .catch(function () {});
    }
  }

  function closeWizard() {
    stopWizardTimer();
    stopWizardLocalSession();
    wizard.hash = '';
    wizard.title = '';
    wizard.files = [];
    wizard.fileId = 0;
    wizard.preloading = false;
    var box = $('torrent-wizard');
    if (box) { box.className = 'wizard-box hidden'; }
  }

  function selectedWizardFileId() {
    var sel = $('wizard-file');
    if (!sel || sel.value === '' || sel.value === undefined) {
      return wizard.fileId || 0;
    }
    var n = parseInt(sel.value, 10);
    return isFinite(n) && n >= 0 ? n : 0;
  }

  function largestFileHint(files) {
    var best = null;
    var i;
    for (i = 0; i < files.length; i += 1) {
      var sz = files[i].size || files[i].length || 0;
      if (!best || sz > (best.size || best.length || 0)) {
        best = files[i];
      }
    }
    return best ? (' · ' + humanSize(best.size || best.length || 0)) : '';
  }

  function renderWizardFiles(files) {
    wizard.files = files || [];
    var sel = $('wizard-file');
    var ul = $('wizard-files');
    var current = String(wizard.fileId || 0);
    var opts = ['<option value="0"' + (current === '0' ? ' selected' : '') +
      '>Авто: самый большой файл (fileId: 0' + escapeHtml(largestFileHint(wizard.files)) + ')</option>'];
    var rows = [];
    var i;
    for (i = 0; i < wizard.files.length; i += 1) {
      var f = wizard.files[i];
      var fid = Number(f.id) || (i + 1);
      var fname = String(f.path || ('файл #' + fid));
      var fsize = humanSize(f.size || f.length || 0);
      var isSel = String(fid) === current;
      opts.push('<option value="' + fid + '"' + (isSel ? ' selected' : '') + '>#' + fid + ' · ' +
        escapeHtml(fname) + ' (' + escapeHtml(fsize) + ')</option>');
      rows.push('<li><a href="#" data-fileid="' + fid + '">#' + fid + ' · ' + escapeHtml(fname) +
        ' <span class="muted">(' + escapeHtml(fsize) + ')</span></a></li>');
    }
    if (sel) {
      sel.innerHTML = opts.join('');
      sel.value = current;
    }
    if (ul) {
      ul.innerHTML = rows.length ? rows.join('')
        : '<li class="muted">метаданные раздачи собираются — ожидайте списка файлов…</li>';
      var links = ul.querySelectorAll('a');
      for (i = 0; i < links.length; i += 1) {
        links[i].onclick = function (ev) {
          ev.preventDefault();
          var v = parseInt(ev.currentTarget ? ev.currentTarget.getAttribute('data-fileid') : ev.target.getAttribute('data-fileid'), 10);
          if (isFinite(v) && v >= 0) {
            wizard.fileId = v;
            if ($('wizard-file')) { $('wizard-file').value = String(v); }
          }
        };
      }
    }
  }

  function refreshWizard() {
    if (!wizard.hash) { return Promise.resolve(null); }
    return api('/api/v1/torrents/' + encodeURIComponent(wizard.hash)).then(function (info) {
      if (!wizard.hash) { return null; }
      wizard.title = info.title || wizard.title || wizard.hash;
      txt('wizard-title', 'Мастер раздачи: ' + wizard.title);
      renderWizardFiles(info.files || []);
      var pct = Math.round((info.progress || 0) * 100);
      var statusEl = $('wizard-status');
      if (statusEl) {
        var ready = (info.files && info.files.length > 0);
        statusEl.className = 'pill ' + (ready ? 'ok' : 'warn');
        statusEl.textContent = (wizard.preloading ? 'предзагрузка ' : '') +
          pct + '% · ↓ ' + mbps(info.downBps || 0) + ' · сидов ' + (info.seeds || 0);
      }
      return info;
    }).catch(function (e) {
      var statusEl = $('wizard-status');
      if (statusEl) {
        statusEl.className = 'pill bad';
        statusEl.textContent = e && e.message ? e.message : 'ошибка опроса';
      }
      return null;
    });
  }

  function openWizard(hash, title) {
    if (!hash) { return Promise.resolve(null); }
    stopWizardTimer();
    stopWizardLocalSession();
    wizard.hash = String(hash).toLowerCase();
    wizard.title = title || wizard.hash;
    wizard.fileId = 0;
    wizard.preloading = false;
    var box = $('torrent-wizard');
    if (box) { box.className = 'wizard-box'; }
    txt('wizard-title', 'Мастер раздачи: ' + wizard.title);
    var statusEl = $('wizard-status');
    if (statusEl) {
      statusEl.className = 'pill warn';
      statusEl.textContent = 'запрос метаданных…';
    }
    renderWizardFiles([]);
    wizard.timer = setInterval(refreshWizard, 1500);
    return refreshWizard();
  }

  function addOrOpenWizard(btn) {
    var rawVal = ($('magnet') && $('magnet').value || '').trim();
    if (!rawVal) {
      if (state.torrents.length) {
        return openWizard(state.torrents[0].hash, state.torrents[0].title);
      }
      toast('Вставьте magnet-ссылку или выберите раздачу в таблице', 'err');
      return Promise.resolve(null);
    }
    if (rawVal.indexOf('magnet:') === 0) {
      return busy(btn, api('/api/v1/torrents', { method: 'POST', body: { magnet: rawVal, saveToDb: true }, retries: 0 }))
        .then(function (res) {
          $('magnet').value = '';
          toast('Раздача добавлена', 'ok');
          loadTorrents(true);
          if (res && res.hash) {
            return openWizard(res.hash, res.title || '');
          }
          return null;
        }, function (e) { fail('не удалось добавить', e); });
    }
    if (/^[0-9a-fA-F]{16,64}$/.test(rawVal)) {
      $('magnet').value = '';
      return openWizard(rawVal, '');
    }
    toast('Ожидается magnet-ссылка (magnet:?xt=urn:btih:…) или хеш раздачи', 'err');
    return Promise.resolve(null);
  }

  on('add-magnet', 'click', function () {
    var magnet = $('magnet').value.trim();
    if (!magnet) { toast('Вставьте magnet-ссылку', 'err'); return; }
    var btn = $('add-magnet');
    busy(btn, api('/api/v1/torrents', { method: 'POST', body: { magnet: magnet, saveToDb: true }, retries: 0 }))
      .then(function (res) {
        $('magnet').value = '';
        toast('Раздача добавлена', 'ok');
        if (res && res.hash) { openWizard(res.hash, res.title || ''); }
        return loadTorrents();
      }, function (e) { fail('не удалось добавить', e); });
  });

  on('wizard-open', 'click', function () {
    addOrOpenWizard($('wizard-open'));
  });

  on('wizard-file', 'change', function () {
    wizard.fileId = selectedWizardFileId();
  });

  on('wizard-preload', 'click', function () {
    if (!wizard.hash) { return; }
    var fid = selectedWizardFileId();
    wizard.fileId = fid;
    wizard.preloading = true;
    busy($('wizard-preload'), api('/api/v1/torrents/' + encodeURIComponent(wizard.hash) + '/preload', {
      method: 'POST',
      body: { fileId: fid, seconds: 60 },
      retries: 0
    })).then(function () {
      toast('Предзагрузка запущена (fileId: ' + fid + ')', 'ok');
      return refreshWizard();
    }, function (e) {
      wizard.preloading = false;
      fail('предзагрузка не запустилась', e);
    });
  });

  on('wizard-watch-pc', 'click', function () {
    if (!wizard.hash) { return; }
    var fid = selectedWizardFileId();
    wizard.fileId = fid;
    stopWizardLocalSession();
    busy($('wizard-watch-pc'), api('/api/v1/play', {
      method: 'POST',
      body: { source: { type: 'torrent', hash: wizard.hash, fileId: fid } },
      retries: 0
    })).then(function (res) {
      wizard.session = res && res.session ? res.session : '';
      var vp = $('wizard-player');
      var wrap = $('wizard-player-wrap');
      if (wrap) { wrap.className = 'wizard-player-wrap'; }
      if (vp && res && res.streamUrl) {
        vp.src = res.streamUrl;
        if (typeof vp.play === 'function') {
          var pr = vp.play();
          if (pr && typeof pr['catch'] === 'function') { pr['catch'](function () {}); }
        }
      }
      toast('Поток открыт в браузере ПК', 'ok');
    }, function (e) { fail('не удалось запустить просмотр на ПК', e); });
  });

  on('wizard-send-tv', 'click', function () {
    if (!wizard.hash) { return; }
    var fid = selectedWizardFileId();
    wizard.fileId = fid;
    var src = { type: 'torrent', hash: wizard.hash, fileId: fid };
    busy($('wizard-send-tv'), api('/api/v1/tv/commands', {
      method: 'POST',
      body: { action: 'play', args: { source: src } },
      retries: 0
    })).then(function () {
      toast('Отправлено на ТВ (fileId: ' + fid + ')', 'ok');
    }, function (e) { fail('не удалось отправить на ТВ', e); });
  });

  on('wizard-cancel', 'click', function () {
    closeWizard();
    toast('Мастер раздачи закрыт', 'ok');
  });

  on('browse', 'click', function () { loadFiles($('path').value.trim()); });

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
    var el = $('roots');
    if (el) { el.value = roots.join('\n'); }
    var box = $('roots-status');
    if (box) {
      box.innerHTML = '<li class="muted">разрешённых папок: ' + roots.length +
        (roots.length ? '' : ' — задайте путь и нажмите «Сохранить папки»') + '</li>';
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
      if (e && e.code === 'AUTH_FAILED') { return null; }
      fail('не удалось прочитать конфиг', e);
      return null;
    });
  }

  on('roots-save', 'click', function () {
    var roots = rootsFromText($('roots') ? $('roots').value : '');
    if (!roots.length) {
      toast('Укажите хотя бы одну папку с фильмами (например D:\\Movies)', 'warn');
      return;
    }
    var btn = $('roots-save');
    /* Шлём только files.roots: остальные части блока files orc сохраняет прежними
       (PUT /api/v1/config — частичное обновление). */
    busy(btn, api('/api/v1/config', { method: 'PUT', body: { files: { roots: roots } } }))
      .then(function (cfg) {
        renderRoots(cfg);
        toast('Папки сохранены — нажмите «Пересканировать»', 'ok');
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

  on('scan', 'click', function () {
    /* Пусто — значит сканируем сохранённые files.roots (их и правит блок выше).
       Несохранённые строки из поля папок сюда не попадают: orc отклонит путь вне
       разрешённых корней, и это выглядело бы как «скан сломался». */
    var roots = $('path').value.trim() ? [$('path').value.trim()] : [];
    var btn = $('scan');
    busy(btn, api('/api/v1/library/scan', { method: 'POST', body: { roots: roots, mode: 'incremental' } }))
      .then(function (res) { toast('Задача запущена: ' + (res && res.jobId ? res.jobId : '—'), 'ok'); },
            function (e) { fail('не удалось запустить скан', e); });
  });

  var filterEl = $('torrent-filter');
  if (filterEl) { filterEl.oninput = renderTorrents; }

  function renderNetDeliveryHint(s) {
    var hintEl = $('net-delivery-hint');
    if (!hintEl) { return; }
    var d = s && s.delivery ? s.delivery : null;
    if (d && d.mode === 'pc-proxy') {
      var addr = d.proxyAddr ? d.proxyAddr : '<IP-ПК>:2080';
      var reach = d.reachable === true ? ' (порт отвечает)' : (d.reachable === false ? ' (порт не отвечает)' : '');
      hintEl.textContent = d.hint
        ? d.hint + reach
        : ('Режим pc-proxy: пропишите HTTP-прокси ' + addr + reach + ' в настройках сети ТВ (см. docs/13 §6).');
      hintEl.className = 'hint';
    } else {
      hintEl.textContent = '';
      hintEl.className = 'hint hidden';
    }
  }

  function loadNetHint() {
    return api('/api/v1/net/status').then(function (s) {
      renderNetDeliveryHint(s);
      return s;
    }, function () {
      return null;
    });
  }

  on('net-status', 'click', function () {
    var btn = $('net-status');
    busy(btn, api('/api/v1/net/status')).then(function (s) {
      renderNetDeliveryHint(s);
      $('net-out').textContent = JSON.stringify(s, null, 2);
    }, function (e) {
      $('net-out').textContent = 'недоступно: ' + e.message + (e.code ? ' (' + e.code + ')' : '');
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
    for (i = 0; i < sections.length; i += 1) {
      if (sections[i].el.getBoundingClientRect().top - 100 <= 0) { current = sections[i]; }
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
    loadSchema().then(function () { return loadTorrents(); });
    /* Живые цифры раздач: без периодического перезапроса панель навсегда
       показывала снимок первого ответа (нули поднятия из БД), а тикер лишь
       перерисовывал те же числа. Период как у ТВ — 3 с. */
    setInterval(function () { loadTorrents(true); }, 3000);
    loadRoots();
    loadFiles('');
    loadNetHint();
    loadClientLog();
    setInterval(loadClientLog, 15000);
  } catch (e) {
    if (window.console && console.error) {
      console.error('[морда] не запустилась: ' + (e && e.message ? e.message : e));
    }
    toast('морда не запустилась: ' + (e && e.message ? e.message : e), 'err');
  }
})();
