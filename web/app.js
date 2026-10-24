/* Веб-морда orc: без фреймворков, ES5+ (морда живёт в обычном браузере ПК,
 * ограничения Tizen 3.0 к ней не относятся — но зависимостей всё равно нет). */
(function () {
  'use strict';

  var state = { token: '', ports: {} };

  function $(id) { return document.getElementById(id); }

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

  function api(path, options) { return one(path, options); }

  function setStatus(text, kind) {
    var el = $('status');
    el.textContent = text;
    el.className = 'status ' + (kind || '');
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

  function loadHealth() {
    // /health доступен без токена: по нему же удобно проверить, что orc жив.
    return fetch('/api/v1/health').then(function (r) { return r.json(); }).then(function (h) {
      var rows = [
        ['orc', h.orc], ['TorrServer', h.torrserver], ['ядро', h.core], ['DNS', h.dns],
        ['версия', h.version], ['канал ТВ', h.net && h.net.link_mbps ? h.net.link_mbps + ' Мбит/с' : '—'],
        ['uptime', Math.round(h.uptime_sec / 60) + ' мин']
      ];
      var html = '';
      rows.forEach(function (pair) {
        html += '<tr><th>' + pair[0] + '</th><td class="v-' + String(pair[1]).replace(/[^a-z]/g, '') + '">' + pair[1] + '</td></tr>';
      });
      $('health-table').querySelector('tbody').innerHTML = html;
      var worst = [h.orc, h.torrserver, h.core, h.dns];
      if (worst.indexOf('down') >= 0) setStatus('есть проблемы', 'bad');
      else if (worst.indexOf('degraded') >= 0 || worst.indexOf('unknown') >= 0) setStatus('работает частично', 'warn');
      else setStatus('работает', 'ok');
      $('version').textContent = h.version;
    }).catch(function () {
      setStatus('orc не отвечает', 'bad');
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
          if (pEl) pEl.innerHTML = '<strong style="color: #4ade80;">✓ Авторизация отключена (auth.disabled)</strong> — токен не требуется ни для веб-интерфейса, ни для ТВ.';
          $('token').style.display = 'none';
          $('save-token').style.display = 'none';
        }
      }
    }).catch(function () { /* токен ещё не введён */ });
  }

  function loadTorrents() {
    return api('/api/v1/torrents').then(function (data) {
      /* docs/08 §4: ответ — массив раздач (итоговые скорости считаем на месте). */
      var list = data && data.length !== undefined ? data : (data.torrents || []);
      var down = 0;
      var up = 0;
      var i;
      for (i = 0; i < list.length; i += 1) {
        down += list[i].downBps || 0;
        up += list[i].upBps || 0;
      }
      var rows = list.map(function (t) {
        return '<tr>' +
          '<td>' + escapeHtml(t.title || t.hash) + '</td>' +
          '<td>' + escapeHtml(t.state || '') + '</td>' +
          '<td>' + Math.round((t.progress || 0) * 100) + '%</td>' +
          '<td>' + mbps(t.downBps || 0) + '</td>' +
          '<td>' + mbps(t.upBps || 0) + '</td>' +
          '<td>' + (t.seeds || 0) + '</td>' +
          '<td><button data-hash="' + t.hash + '" class="del">удалить</button></td>' +
          '<td><button class="tv-send" data-send=\'' +
            JSON.stringify({ type: 'torrent', hash: t.hash, fileId: 0 }) + '\'>на ТВ</button></td>' +
          '</tr>';
      });
      $('torrents-table').querySelector('tbody').innerHTML = rows.join('') ||
        '<tr><td colspan="8" class="muted">раздач нет</td></tr>';
      var total = $('torrents-total');
      if (total) {
        total.textContent = 'активных: ' + list.length + ' · ↓ ' + mbps(down) + ' · ↑ ' + mbps(up);
      }
      var dels = $('torrents-table').querySelectorAll('button.del');
      for (var i = 0; i < dels.length; i++) {
        dels[i].onclick = function (ev) {
          var hash = ev.target.getAttribute('data-hash');
          api('/api/v1/torrents/' + hash + '?dropCache=true', { method: 'DELETE' })
            .then(loadTorrents, function (e) { alert('не удалось: ' + e.message); });
        };
      }
    }).catch(function (e) {
      if (e.code === 'AUTH_FAILED') setStatus('нужен токен', 'warn');
    });
  }

  function loadFiles(path) {
    var url = '/api/v1/files' + (path ? ('?path=' + encodeURIComponent(path)) : '');
    return api(url).then(function (data) {
      var items = (data.entries || []).map(function (e) {
        var label = (e.type === 'dir' ? '📁 ' : '🎬 ') + escapeHtml(e.name) +
          (e.size ? ' <span class="muted">(' + humanSize(e.size) + ')</span>' : '');
        /* «На ТВ» умеем только для файлов из каталога: /play резолвит источник по id
           библиотеки (f_xxxx). Остальное — честная подсказка, а не кнопка, которая упадёт. */
        var send = '';
        if (e.type !== 'dir' && e.id) {
          send = ' <button class="tv-send" data-send=\'' +
            JSON.stringify({ type: 'file', id: e.id }) + '\'>на ТВ</button>';
        } else if (e.type !== 'dir' && e.media) {
          send = ' <span class="muted" title="файл ещё не в каталоге — нажмите «Пересканировать»">не в каталоге</span>';
        }
        return '<li><a href="#" data-path="' + escapeHtml(e.path) + '">' + label + '</a>' + send + '</li>';
      });
      var el = $('files-list');
      el.innerHTML = items.join('') || '<li class="muted">пусто</li>';
      var links = el.querySelectorAll('a');
      for (var i = 0; i < links.length; i++) {
        links[i].onclick = function (ev) {
          ev.preventDefault();
          loadFiles(ev.target.closest('a').getAttribute('data-path'));
        };
      }
    }).catch(function (e) { alert('не удалось получить список: ' + e.message); });
  }

  function toast(text) {
    var el = $('toast');
    if (!el) { return; }
    el.textContent = text;
    el.className = 'toast';
    window.setTimeout(function () { el.className = 'toast hidden'; }, 2500);
  }

  function escapeHtml(s) {
    return String(s).replace(/[&<>"']/g, function (c) {
      return ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c];
    });
  }

  // --- обработчики ---

  $('save-token').onclick = function () {
    window.localStorage.setItem('orc.token', $('token').value.trim());
    state.token = $('token').value.trim();
    loadSchema();
    loadTorrents();
    loadFiles($('path').value.trim());
    toast('Токен сохранён');
  };

  $('add-magnet').onclick = function () {
    var magnet = $('magnet').value.trim();
    if (!magnet) return;
    api('/api/v1/torrents', { method: 'POST', body: { magnet: magnet, saveToDb: true } })
      .then(function () { $('magnet').value = ''; loadTorrents(); },
            function (e) { alert('не удалось добавить: ' + e.message); });
  };

  $('browse').onclick = function () { loadFiles($('path').value.trim()); };

  $('scan').onclick = function () {
    var roots = $('path').value.trim() ? [$('path').value.trim()] : [];
    api('/api/v1/library/scan', { method: 'POST', body: { roots: roots, mode: 'incremental' } })
      .then(function (res) { alert('задача запущена: ' + res.jobId); },
            function (e) { alert('не удалось запустить скан: ' + e.message); });
  };

  $('net-status').onclick = function () {
    api('/api/v1/net/status').then(function (s) {
      $('net-out').textContent = JSON.stringify(s, null, 2);
    }, function (e) {
      $('net-out').textContent = 'недоступно: ' + e.message + (e.code ? ' (' + e.code + ')' : '');
    });
  };

  /* Мост для web/tv.js (раздел «ТВ»): тот же транспорт и экранирование. */
  window.orc = { api: api, escapeHtml: escapeHtml, humanSize: humanSize, toast: toast };

  // --- старт ---
  $('token').value = token();
  loadHealth();
  setInterval(loadHealth, 15000);
  loadSchema().then(function () { return loadTorrents(); });
  loadFiles('');
})();
