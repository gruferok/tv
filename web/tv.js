/* web/tv.js — раздел «ТВ» веб-панели: зеркало приложения, пульт, «сейчас играет»,
   уровень ТВ (WS-remote) и «отправить на ТВ» из списков файлов/раздач.
   Контракт — docs/08 §12, план — docs/12 §5. Транспорт общий с мордой (window.orc.api):
   отдельный транспортный слой не заводим, состояние опрашиваем раз в секунду. */
(function () {
  'use strict';

  var orc = window.orc || {};
  var api = orc.api;
  /* Фолбэк обязан экранировать, а не пропускать как есть: если app.js не
     загрузился, все innerHTML-подстановки иначе идут в DOM сырыми (ревью 10, п.6.2). */
  var esc = orc.escapeHtml || function (s) {
    return String(s).replace(/[&<>"']/g, function (c) {
      return ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c];
    });
  };

  var state = {
    follow: true,      /* опрашивать зеркало раз в секунду */
    auth: false,       /* последний опрос отказал по токену — отдельная подсказка */
    timer: null,
    mirror: null,      /* последнее состояние, присланное приложением */
    ageMs: 0,
    repeat: null,      /* таймер авто-повтора удерживаемой клавиши */
    seeking: false,    /* пользователь тащит ползунок перемотки */
    subsSig: '',       /* подпись набора дорожек субтитров — не перерисовываем зря */
    audioSig: '',      /* подпись набора дорожек звука */
    onlineTab: null    /* текущая вкладка фонового Chrome ({browserId, windowMode, extraction}) */
  };

  /* Клавиши уровня приложения — имена как в client/js/keys.js (§5.2). */
  var PAD = [['up', '▲', 'Вверх'], ['left', '◀', 'Влево'], ['enter', 'OK', 'Выбор'],
              ['right', '▶', 'Вправо'], ['down', '▼', 'Вниз']];
  /* Группы клавиш: подпись помогает найти нужную, а не читать 27 кнопок рядом. */
  var KEY_GROUPS = [
    ['Воспроизведение', ['play', 'pause', 'stop', 'rew', 'ff']],
    ['Навигация', ['return', 'exit', 'menu', 'info', 'tools', 'home', 'chup', 'chdown']],
    ['Цветные', ['red', 'green', 'yellow', 'blue']],
    ['Цифры', ['0', '1', '2', '3', '4', '5', '6', '7', '8', '9']]
  ];

  function $(id) { return document.getElementById(id); }

  /* txt(id, v) — записать текст, если элемент на месте (см. web/app.js). */
  function txt(id, v) {
    var el = $(id);
    if (el) { el.textContent = v; }
  }

  /* on(id, ev, fn) — привязать обработчик, если элемент на месте. Скрипт один:
     без защиты отсутствующий id роняет весь IIFE, а с ним и мост window.orc,
     из-за чего раздел «ТВ» умирает вместе с мордой. */
  function on(id, ev, fn) {
    var el = $(id);
    if (el) { el['on' + ev] = fn; return; }
    if (window.console && console.warn) {
      console.warn('[tv] в разметке нет #' + id + ' — обработчик не навешан');
    }
  }

  function humanTime(sec) {
    if (!isFinite(sec) || sec < 0) { return '—'; }
    var s = Math.floor(sec % 60);
    var m = Math.floor((sec / 60) % 60);
    var h = Math.floor(sec / 3600);
    var mm = (m < 10 ? '0' : '') + m;
    var ss = (s < 10 ? '0' : '') + s;
    return (h > 0 ? h + ':' : '') + mm + ':' + ss;
  }

  function fail(e) {
    var out = $('tv-log');
    var msg = (e && e.message ? e.message : 'ошибка') + (e && e.code ? ' (' + e.code + ')' : '');
    if (out) { out.textContent = msg; }
    if (window.console && console.warn) { console.warn('[tv] ' + msg); }
  }

  /* ---- команды ---- */

  function holdMs() { return $('tv-hold') && $('tv-hold').checked ? 700 : 0; }

  /* key(name) — клавиша уровня приложения: то же нажатие, что и с пульта. */
  function key(name) { return keyTracked(name).then(null, fail); }

  /* keyTracked(name) — то же нажатие, но отказ не глотается. Нужно там, где
     по исходу решают, показывать ли подтверждение: `.then(null, fail)` выше
     превращает отказ в успех, и тост врал бы, что команда дошла до ТВ. */
  function keyTracked(name) {
    var body = { key: name };
    var hold = holdMs();
    if (hold) { body.holdMs = hold; }
    return api('/api/v1/tv/commands', { method: 'POST', body: body, retries: 0 });
  }

  /* action(name, args) — смысловое действие (§5.2): play/seek/track/… */
  function action(name, args) { return actionTracked(name, args).then(null, fail); }

  /* actionTracked(name, args) — см. keyTracked: честный исход для вызывающего. */
  function actionTracked(name, args) {
    return api('/api/v1/tv/commands', {
      method: 'POST', body: { action: name, args: args || {} }, retries: 0
    });
  }

  /* playSource(source) — «отправить на ТВ»: {type:'file',id} | {type:'torrent',hash,fileId} | {type:'online',url,browserId}. */
  function playSource(source) {
    if (!source) { return; }
    if (source.type === 'file' && !source.id) {
      fail(new Error('Файл не в каталоге: нажмите «Пересканировать» и повторите'));
      return;
    }
    if (source.type === 'online' && !source.url && !source.browserId) {
      fail(new Error('Укажите адрес страницы или откройте вкладку в фоне'));
      return;
    }
    var start = $('tv-from-start') && $('tv-from-start').checked ? 0 : null;
    var args = { source: source };
    if (start === 0) { args.startSec = 0; }
    return actionTracked('play', args).then(function () {
      if (orc.toast) { orc.toast('Отправлено на ТВ'); }
    }, fail);
  }

  function renderOnlineStatus(tab) {
    var box = $('tv-online-status');
    if (!box) { return; }
    if (!tab || !tab.browserId) {
      box.textContent = 'вкладка не открыта';
      return;
    }
    var ext = tab.extraction || {};
    var parts = ['вкладка ' + tab.browserId];
    if (ext.state === 'ready') {
      parts.push('поток готов' + (ext.quality ? ' (' + ext.quality + ')' : ''));
    } else if (ext.state === 'drm') {
      parts.push('защищено DRM — используйте приложение ТВ');
    } else {
      parts.push('поиск потока…');
    }
    if (tab.windowMode === 'visible') {
      parts.push('окно на ПК видимо');
    }
    if (tab.extensions && tab.extensions.length) {
      parts.push('расширений MV3: ' + tab.extensions.length);
    }
    box.textContent = parts.join(' · ');
  }

  function pollOnlineTab() {
    if (!state.onlineTab || !state.onlineTab.browserId) { return; }
    api('/api/v1/browser/' + encodeURIComponent(state.onlineTab.browserId), { timeout: 6000, retries: 0 })
      .then(function (snap) {
        if (snap && snap.browserId) {
          state.onlineTab = snap;
          renderOnlineStatus(snap);
        }
      }, function (e) {
        if (e && e.code === 'NOT_FOUND') {
          state.onlineTab = null;
          renderOnlineStatus(null);
        }
      });
  }

  /* remote(key) — ключ уровня ТВ (звук, питание, входы) через WS-remote. */
  function remote(key, hold) {
    return api('/api/v1/tv/remote/key', {
      method: 'POST', body: { key: key, hold: !!hold }, retries: 0
    }).then(null, fail);
  }

  /* ---- зеркало ---- */

  function poll() {
    pollOnlineTab();
    return api('/api/v1/tv/state', { timeout: 8000, retries: 0 }).then(function (data) {
      state.auth = false;
      state.mirror = data || null;
      state.ageMs = Number(data && data.ageMs) || 0;
      render();
    }, function (e) {
      state.mirror = null;
      /* Нет или неверен токен — это не «ТВ молчит»: подсказываем, что именно. */
      state.auth = !!(e && e.code === 'AUTH_FAILED');
      render();
      if (!state.auth) { fail(e); }
    });
  }

  function play() {
    var m = state.mirror;
    return (m && m.state && m.state.play) || {};
  }

  function render() {
    var m = state.mirror;
    var line = $('tv-state-line');
    var has = !!(m && m.has && m.state);
    var accepting = !!(has && m.state.accepting);
    var st = m && m.state ? m.state : {};
    var p = st.play || {};

    /* Терминальная строка и статистика: чем ТВ занят прямо сейчас. */
    var tvLabel = !has ? 'молчит' : (m.stale ? 'устарел' : (accepting ? 'на связи' : 'не принимает'));
    var sysTv = $('sys-tv');
    if (sysTv) {
      sysTv.textContent = tvLabel;
      sysTv.className = 'v ' + (!has ? 'down' : (m.stale || !accepting ? 'warn' : 'live'));
    }
    txt('stat-screen', has ? String(st.app && st.app.screen ? st.app.screen : '—') : '—');

    if (state.auth) {
      line.innerHTML = '<span class="tv-bad">Нужен токен</span> — введите токен orc в поле сверху ' +
        'и нажмите «Сохранить»: без него панель не может ни опрашивать ТВ, ни слать команды';
    } else if (!has) {
      line.innerHTML = '<span class="tv-bad">ТВ молчит</span> — приложение не присылало состояние' +
        (m && m.has === false ? '' : ' (сервер перезапускался?)');
    } else if (m.stale) {
      line.innerHTML = '<span class="tv-warn">ТВ не отвечает ' + Math.round(state.ageMs / 1000) +
        ' с</span> — последнее состояние устарело';
    } else if (!accepting) {
      line.innerHTML = '<span class="tv-warn">ТВ не принимает команды</span> — включено на ТВ: ' +
        'Настройки → Команды с ПК';
    } else {
      line.innerHTML = '<span class="tv-ok">ТВ на связи</span> · экран <b>' +
        esc(st.ui && st.ui.screen ? st.ui.screen : st.app && st.app.screen) + '</b>';
    }

    /* Зеркало: экран, фокус, список, что играет, сеть. */
    var rows = [
      ['Экран', has ? (st.app && st.app.screen ? String(st.app.screen) : '—') : '—'],
      ['Фокус', has && st.ui && st.ui.focusLabel ? String(st.ui.focusLabel) : '—'],
      ['В списке', has && st.ui && st.ui.listTotal ?
        (Number(st.ui.listIndex) + 1) + ' из ' + Number(st.ui.listTotal) : '—'],
      ['Меню', has && st.ui && st.ui.menu ? String(st.ui.menu) : '—'],
      ['Приложение', has && st.app && st.app.version ? 'orc TV ' + String(st.app.version) : '—'],
      ['Обновлено', has && st.updatedAt ? String(st.updatedAt) : '—']
    ];
    var html = '';
    for (var i = 0; i < rows.length; i += 1) {
      html += '<tr><th>' + rows[i][0] + '</th><td>' + esc(rows[i][1]) + '</td></tr>';
    }
    var t = $('tv-mirror');
    if (t) { t.innerHTML = html; }

    /* «Сейчас играет». */
    var now = $('tv-now');
    var seek = $('tv-seek');
    var active = !!p.active;
    var posEl = $('tv-pos');
    var durEl = $('tv-dur');
    if (active) {
      var pos = Number(p.positionSec) || 0;
      var dur = Number(p.durationSec) || 0;
      now.innerHTML =
        '<div class="tv-now-title">' + esc(p.title || '—') + '</div>' +
        '<div class="tv-now-meta">' +
          '<span class="pill">' + esc(p.state || '—') + '</span> ' +
          esc(p.kind || '') + ' · режим ' + esc(p.mode || '—') + ' · аудио ' +
          esc(p.audio || '—') + ' · субтитры ' + esc(p.subs || '—') +
          ' · буфер ' + Math.round(Number(p.bufferedSec) || 0) + ' с' +
        '</div>';
      if (posEl) { posEl.textContent = humanTime(pos); }
      if (durEl) { durEl.textContent = humanTime(dur); }
      if (seek) {
        if (!state.seeking) {
          seek.max = String(dur > 0 ? Math.floor(dur) : 0);
          seek.value = String(Math.floor(pos));
        }
        seek.disabled = false;
      }
    } else {
      now.innerHTML = '<span class="muted">Ничего не играет. «Отправить на ТВ» — кнопка в ' +
        'списках файлов и раздач ниже.</span>';
      if (posEl) { posEl.textContent = '0:00'; }
      if (durEl) { durEl.textContent = '0:00'; }
      if (seek) { seek.value = '0'; seek.disabled = true; }
    }
    var pp = $('tv-pp');
    if (pp) { pp.textContent = (p.state === 'paused' ? '▶ дальше' : '⏸ пауза'); }

    /* Лента данных морды: что играет. Саму ленту рисует app.js — отдаём ей факт. */
    window.orc.tvNow = active ? { title: String(p.title || '—'), label: String(p.state || '') } : null;

    /* Дорожки субтитров — из зеркала (приложение знает список).
       Перерисовываем только при смене набора: перестройка <select> раз в секунду
       закрывала бы открытый список. */
    var sel = $('tv-subs');
    if (sel) {
      var tracks = p.subsTracks || [];
      var sig = (active ? '1' : '0') + ':' + (p.subs || '') + ':' + tracks.map(function (t) {
        return t.lang + '|' + (t.title || '');
      }).join(',');
      if (sig !== state.subsSig) {
        state.subsSig = sig;
        var opts = '<option value="-1">без субтитров</option>';
        for (var j = 0; j < tracks.length; j += 1) {
          opts += '<option value="' + j + '"' +
            (p.subs && tracks[j].lang === p.subs ? ' selected' : '') + '>' +
            esc((tracks[j].title || tracks[j].lang || ('дорожка ' + j))) + '</option>';
        }
        sel.innerHTML = opts;
        /* Субтитры выключены — оставляем «без субтитров» выбранным. */
        if (!p.subs) { sel.value = '-1'; }
      }
      sel.disabled = !active;
    }
    /* Дорожки звука — тот же приём: список языков из зеркала, а не индекс вслепую. */
    var ab = $('tv-audio');
    var applyBtn = $('tv-audio-apply');
    if (ab) {
      var at = p.audioTracks || [];
      var asig = (active ? '1' : '0') + ':' + at.map(function (t) {
        return t.idx + '|' + (t.lang || '') + '|' + (t.chosen ? '1' : '0');
      }).join(',');
      if (asig !== state.audioSig) {
        state.audioSig = asig;
        var aopts = '';
        for (var k = 0; k < at.length; k += 1) {
          aopts += '<option value="' + at[k].idx + '"' + (at[k].chosen ? ' selected' : '') + '>' +
            esc(at[k].lang || ('дорожка ' + at[k].idx)) +
            (at[k].codec ? ' · ' + esc(at[k].codec) : '') + '</option>';
        }
        ab.innerHTML = aopts || '<option value="0">дорожка 0</option>';
      }
      ab.disabled = !active || at.length === 0;
    }
    if (applyBtn) { applyBtn.disabled = !active; }
  }

  /* ---- авто-повтор удержания: «листать» длинным нажатием, как на пульте ---- */

  function bindRepeat(node, fn) {
    if (!node) { return; }
    node.onmousedown = function () {
      if (state.repeat) { window.clearInterval(state.repeat); }
      state.repeat = window.setInterval(function () { fn(); }, 300);
    };
    var stop = function () {
      if (state.repeat) { window.clearInterval(state.repeat); state.repeat = null; }
    };
    node.onmouseup = stop;
    node.onmouseleave = stop;
    node.ontouchcancel = stop;
    node.ontouchend = stop;
  }

  function buildPad() {
    var box = $('tv-pad');
    if (!box) { return; }
    var html = '';
    var i;
    for (i = 0; i < PAD.length; i += 1) {
      var round = PAD[i][0] === 'enter' ? ' round' : '';
      html += '<button class="tv-key tv-pad-' + PAD[i][0] + round + '" data-key="' +
        PAD[i][0] + '" title="' + PAD[i][2] + '" aria-label="' + PAD[i][2] + '">' +
        PAD[i][1] + '</button>';
    }
    box.innerHTML = html;
    var nodes = box.querySelectorAll('button');
    for (i = 0; i < nodes.length; i += 1) {
      (function (btn) {
        var name = btn.getAttribute('data-key');
        btn.onclick = function () { key(name); };
        bindRepeat(btn, function () { key(name); });
      }(nodes[i]));
    }

    var keys = $('tv-keys');
    if (keys) {
      var h2 = '';
      for (var g = 0; g < KEY_GROUPS.length; g += 1) {
        h2 += '<div class="tv-keys-group">' + esc(KEY_GROUPS[g][0]) + '</div>';
        var group = KEY_GROUPS[g][1];
        for (i = 0; i < group.length; i += 1) {
          h2 += '<button class="tv-key" data-key="' + group[i] + '">' +
            esc(group[i]) + '</button>';
        }
      }
      keys.innerHTML = h2;
      var kn = keys.querySelectorAll('button');
      for (i = 0; i < kn.length; i += 1) {
        (function (btn) {
          var name = btn.getAttribute('data-key');
          btn.onclick = function () { key(name); };
          bindRepeat(btn, function () { key(name); });
        }(kn[i]));
      }
    }
  }

  /* ---- «отправить на ТВ» из списков файлов и раздач ---- */

  function bindSendButtons() {
    var nodes = document.querySelectorAll('[data-send]');
    for (var i = 0; i < nodes.length; i += 1) {
      (function (btn) {
        if (btn.__tvBound) { return; }
        btn.__tvBound = true;
        btn.onclick = function (ev) {
          ev.preventDefault();
          var raw = btn.getAttribute('data-send');
          try {
            playSource(JSON.parse(raw));
          } catch (e) {
            fail(e);
          }
        };
      }(nodes[i]));
    }
  }

  function bindUi() {
    on('tv-refresh', 'click', poll);

    on('tv-follow', 'change', function () {
      state.follow = !!$('tv-follow').checked;
      if (state.timer) { window.clearInterval(state.timer); state.timer = null; }
      if (state.follow) {
        state.timer = window.setInterval(poll, 1000);
      }
    });

    /* Текст: на ТВ нет аппаратной клавиатуры, печатаем из панели (§5.5). */
    on('tv-text-send', 'click', function () {
      var v = $('tv-text').value;
      if (!v) { return; }
      api('/api/v1/tv/commands', { method: 'POST', body: { text: v }, retries: 0 })
        .then(function () { $('tv-text').value = ''; }, fail);
    });
    on('tv-text-bs', 'click', function () {
      api('/api/v1/tv/commands', { method: 'POST', body: { text: '\b' }, retries: 0 })
        .then(null, fail);
    });

    /* Сейчас играет. */
    on('tv-pp', 'click', function () {
      action(play().state === 'paused' ? 'resume' : 'pause');
    });
    on('tv-stop', 'click', function () { action('stop'); });
    on('tv-back10', 'click', function () { action('seek', { toSec: Math.max(0, (Number(play().positionSec) || 0) - 10) }); });
    on('tv-fwd10', 'click', function () { action('seek', { toSec: (Number(play().positionSec) || 0) + 10 }); });
    on('tv-back30', 'click', function () { action('seek', { toSec: Math.max(0, (Number(play().positionSec) || 0) - 30) }); });
    on('tv-fwd30', 'click', function () { action('seek', { toSec: (Number(play().positionSec) || 0) + 30 }); });
    on('tv-prev', 'click', function () { action('prev'); });
    on('tv-next', 'click', function () { action('next'); });
    var seek = $('tv-seek');
    if (seek) {
      seek.oninput = function () { state.seeking = true; };
      seek.onchange = function () {
        state.seeking = false;
        action('seek', { toSec: Number(seek.value) || 0 });
      };
    }
    on('tv-subs', 'change', function () {
      action('track', { kind: 'subs', idx: Number($('tv-subs').value) });
    });
    on('tv-audio-apply', 'click', function () {
      action('track', { kind: 'audio', idx: Number($('tv-audio').value) || 0 });
    });

    /* Уровень ТВ: питание, запуск, браузер, звук. */
    on('tv-power-on', 'click', function () {
      api('/api/v1/tv/power', { method: 'POST', body: { state: 'on' }, retries: 0 })
        .then(function () { if (orc.toast) { orc.toast('Сигнал пробуждения отправлен'); } }, fail);
    });
    on('tv-power-off', 'click', function () {
      api('/api/v1/tv/power', { method: 'POST', body: { state: 'off' }, retries: 0 })
        .then(null, fail);
    });
    on('tv-app-launch', 'click', function () {
      var appId = $('tv-app-id').value.trim();
      if (!appId) { fail(new Error('Укажите appId приложения ТВ')); return; }
      api('/api/v1/tv/remote/app', {
        method: 'POST', body: { appId: appId }, retries: 0
      }).then(null, fail);
    });
    on('tv-browser-open', 'click', function () {
      var url = $('tv-url').value.trim();
      if (!url) { fail(new Error('Укажите адрес страницы')); return; }
      api('/api/v1/tv/remote/browser', {
        method: 'POST', body: { url: url }, retries: 0
      }).then(null, fail);
    });
    on('tv-volup', 'click', function () { remote('KEY_VOLUP'); });
    on('tv-voldown', 'click', function () { remote('KEY_VOLDOWN'); });
    on('tv-mute', 'click', function () { remote('KEY_MUTE'); });
    on('tv-info', 'click', function () {
      api('/api/v1/tv/info', { timeout: 12000, retries: 0 }).then(function (info) {
        $('tv-log').textContent = JSON.stringify(info, null, 2);
      }, fail);
    });

    /* Фоновый браузер на ПК (ADR-12): извлечение HLS/DASH-потока без захвата экрана. */
    on('tv-online-open', 'click', function () {
      var url = $('tv-online-url') ? $('tv-online-url').value.trim() : '';
      if (!url) { fail(new Error('Укажите адрес онлайн-страницы')); return; }
      api('/api/v1/browser/open', { method: 'POST', body: { url: url }, retries: 0 })
        .then(function (snap) {
          state.onlineTab = snap || null;
          renderOnlineStatus(state.onlineTab);
          if (orc.toast) { orc.toast('Вкладка открыта в фоне: ищу поток'); }
        }, fail);
    });
    on('tv-online-play', 'click', function () {
      var url = $('tv-online-url') ? $('tv-online-url').value.trim() : '';
      var src = { type: 'online' };
      if (state.onlineTab && state.onlineTab.browserId) {
        src.browserId = state.onlineTab.browserId;
      }
      if (url) { src.url = url; }
      playSource(src);
    });
    on('tv-online-win', 'click', function () {
      if (!state.onlineTab || !state.onlineTab.browserId) {
        fail(new Error('Сначала откройте вкладку в фоне'));
        return;
      }
      var nextMode = state.onlineTab.windowMode === 'visible' ? 'hide' : 'show';
      api('/api/v1/browser/' + encodeURIComponent(state.onlineTab.browserId) + '/window', {
        method: 'POST', body: { mode: nextMode }, retries: 0
      }).then(function () {
        state.onlineTab.windowMode = nextMode === 'show' ? 'visible' : 'hidden';
        renderOnlineStatus(state.onlineTab);
        if (orc.toast) {
          orc.toast(nextMode === 'show' ? 'Окно показано на ПК для входа' : 'Окно уведено за пределы экранов');
        }
      }, fail);
    });
    on('tv-online-reload', 'click', function () {
      var id = (state.onlineTab && state.onlineTab.browserId) ? state.onlineTab.browserId : 'all';
      api('/api/v1/browser/' + encodeURIComponent(id) + '/reload-extensions', {
        method: 'POST', retries: 0
      }).then(function (rep) {
        var loaded = (rep && rep.loaded && rep.loaded.length) ? rep.loaded.length : 0;
        if (orc.toast) { orc.toast('Расширения MV3 перечитаны (' + loaded + ')'); }
      }, fail);
    });
    on('tv-online-close', 'click', function () {
      if (!state.onlineTab || !state.onlineTab.browserId) { return; }
      var id = state.onlineTab.browserId;
      api('/api/v1/browser/' + encodeURIComponent(id), { method: 'DELETE', retries: 0 })
        .then(function () {
          state.onlineTab = null;
          renderOnlineStatus(null);
          if (orc.toast) { orc.toast('Вкладка закрыта'); }
        }, fail);
    });
  }

  /* ---- клавиатура как пульт ----
     Управлять ТВ можно не только мышью: когда курсор не в поле ввода, стрелки и
     Enter работают как крестовина, Backspace — «назад», Esc — «выход»,
     пробел — пауза, +/− — звук, PageUp/PageDown — каналы. Страница при этом не
     прокручивается: preventDefault на всех этих клавишах. */
  var KEYMAP = {
    ArrowUp: 'up', ArrowDown: 'down', ArrowLeft: 'left', ArrowRight: 'right',
    Enter: 'enter', Backspace: 'return', Escape: 'exit'
  };
  var KEY_LABEL = {
    up: 'Вверх', down: 'Вниз', left: 'Влево', right: 'Вправо',
    enter: 'Выбор', 'return': 'Назад', exit: 'Выход'
  };
  /* Эти клавиши браузер сам трактует как «нажать то, что в фокусе». Если фокус
     на кнопке или ссылке — отдаём клавишу браузеру: иначе один Enter сделал бы
     два дела (и кнопку панели, и «OK» на ТВ). Стрелки такой ловушки не имеют,
     поэтому после клика по кнопке ими по-прежнему можно вести ТВ. */
  var ACTIVATORS = { Enter: 1, ' ': 1 };

  function focusIsControl(ev) {
    var tag = (ev.target && ev.target.tagName || '').toLowerCase();
    if (tag === 'button' || tag === 'a' || tag === 'summary') { return true; }
    return !!(ev.target && ev.target.isContentEditable);
  }

  function bindKeyboard() {
    document.onkeydown = function (ev) {
      var tag = (ev.target && ev.target.tagName || '').toLowerCase();
      if (tag === 'input' || tag === 'select' || tag === 'textarea') { return; }
      if (ev.ctrlKey || ev.altKey || ev.metaKey) { return; }
      if (ACTIVATORS[ev.key] && focusIsControl(ev)) { return; }
      var name = KEYMAP[ev.key];
      if (name) {
        ev.preventDefault();
        /* Подтверждаем только после ответа сервера: тост «Вверх» при молчащем
           ТВ врал бы, что команда дошла. */
        keyTracked(name).then(function () {
          if (orc.toast) { orc.toast(KEY_LABEL[name] || name); }
        }, fail);
        return;
      }
      if (ev.key === ' ') {
        ev.preventDefault();
        action(play().state === 'paused' ? 'resume' : 'pause');
        return;
      }
      if (ev.key === 'PageUp') { ev.preventDefault(); key('chup'); return; }
      if (ev.key === 'PageDown') { ev.preventDefault(); key('chdown'); return; }
      if (ev.key === '+' || ev.key === '=') { ev.preventDefault(); remote('KEY_VOLUP'); return; }
      if (ev.key === '-' || ev.key === '_') { ev.preventDefault(); remote('KEY_VOLDOWN'); return; }
      if (ev.key === 'm' || ev.key === 'M') { ev.preventDefault(); remote('KEY_MUTE'); }
    };
  }

  /* ---- старт ---- */

  /* Без моста от морды (window.orc.api) раздел неработоспособен: команды
     отправлять нечем. Говорим об этом прямым текстом вместо того, чтобы молча
     умереть на первом же опросе — иначе пользователь видит «смотрю…» вечно. */
  if (typeof api !== 'function') {
    var dead = $('tv-state-line');
    if (dead) {
      dead.innerHTML = '<span class="tv-bad">Морда не загрузилась</span> — ' +
        'перезагрузите страницу (F5): без неё панель не может ни опрашивать ТВ, ' +
        'ни слать команды';
    }
    if (window.console && console.error) {
      console.error('[tv] нет моста window.orc.api — морда не загрузилась');
    }
    return;
  }

  buildPad();
  bindUi();
  bindKeyboard();
  poll();
  state.timer = window.setInterval(poll, 1000);
  /* Списки файлов и раздач перерисовывает морда — цепляем «на ТВ» после каждой отрисовки. */
  window.setInterval(bindSendButtons, 1500);
  bindSendButtons();

  /* Мост для морды: кнопки «отправить на ТВ» в списках. */
  orc.sendToTv = playSource;
}());
