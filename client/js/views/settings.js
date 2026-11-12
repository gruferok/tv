/* views/settings.js — настройки клиента (docs/07 §5, §11).
   Здесь то, без чего приложение не работает на ТВ: адрес и токен сервера, проверка
   связи, профиль качества, субтитры, обновление бандла, сброс кэша, «О приложении».
   Правило из docs/07: сброс настроек — только с подтверждением. */
(function () {
  var ORC = window.ORC;

  var QUALITIES = [
    { id: 'auto', label: 'Авто (решает сервер)' },
    { id: 'up1080', label: 'До 1080p' },
    { id: 'up4k', label: 'До 4K' },
    { id: 'save', label: 'Экономия (20 Мбит)' }
  ];
  var SUBS_SIZES = [32, 40, 52];
  var SUBS_LANGS = ['ru', 'eng', 'off'];

  /* delaySec() — задержка субтитров числом: панель (set_setting) может прислать
     значение строкой, и .toFixed() на строке уронил бы экран «Настройки». */
  function delaySec() {
    var v = Number(ORC.store.settings().subsDelaySec);
    return isNaN(v) ? 0 : v;
  }

  function qualityLabel(id) {
    var i;
    for (i = 0; i < QUALITIES.length; i += 1) {
      if (QUALITIES[i].id === id) { return QUALITIES[i].label; }
    }
    return QUALITIES[0].label;
  }

  function nextIn(list, value) {
    var i;
    for (i = 0; i < list.length; i += 1) {
      if (list[i] === value) { return list[(i + 1) % list.length]; }
    }
    return list[0];
  }

  ORC.app.register('settings', function () {
    var rows = [];
    var list = null;
    var profile = null;
    /* alive: отложенный ответ профиля ТВ не перерисовывает слой после ухода
       (ревью: гонка монтирования, харнесс tools/test-view-lifecycle.js). */
    var alive = false;

    function serverValue() {
      var s = ORC.store.server();
      return (s.url || 'не задан') + (s.token ? ' · токен задан' : ' · токен не задан');
    }

    function buildRows() {
      var st = ORC.store.settings();
      rows = [
        {
          id: 'server-url',
          title: 'Сервер: адрес',
          meta: ORC.store.server().url || 'http://192.168.1.10:8000',
          action: function () { editServer(); }
        },
        {
          id: 'server-token',
          title: 'Сервер: токен',
          meta: ORC.store.server().token ? 'задан (нажмите, чтобы изменить)' : 'не задан',
          action: function () { editToken(); }
        },
        {
          id: 'rotate-token',
          title: 'Сервер: сменить токен',
          meta: 'POST /api/v1/auth/token/rotate',
          action: function () { rotateToken(); }
        },
        {
          id: 'check',
          title: 'Проверить связь с сервером',
          meta: 'GET /api/v1/health',
          action: function () { checkHealth(); }
        },
        {
          id: 'quality',
          title: 'Качество',
          meta: qualityLabel(st.quality),
          action: function () {
            var ids = [];
            var i;
            for (i = 0; i < QUALITIES.length; i += 1) { ids.push(QUALITIES[i].id); }
            var next = nextIn(ids, st.quality);
            ORC.store.saveSettings({ quality: next });
            ORC.ui.toast('Качество: ' + qualityLabel(next), 'info');
            render(document.getElementById('layer-view'));
          }
        },
        {
          id: 'subs-size',
          title: 'Субтитры: размер',
          meta: st.subsFontPx + ' px',
          action: function () {
            var next = nextIn(SUBS_SIZES, st.subsFontPx);
            ORC.store.saveSettings({ subsFontPx: next });
            ORC.subs.applyStyle();
            render(document.getElementById('layer-view'));
          }
        },
        {
          id: 'subs-bg',
          title: 'Субтитры: фон',
          meta: st.subsBg ? 'плашка' : 'без фона',
          action: function () {
            ORC.store.saveSettings({ subsBg: !st.subsBg });
            ORC.subs.applyStyle();
            render(document.getElementById('layer-view'));
          }
        },
        {
          id: 'subs-delay',
          title: 'Субтитры: задержка',
          meta: (st.subsDelaySec > 0 ? '+' : '') + delaySec().toFixed(1) + ' с',
          action: function () {
            var next = st.subsDelaySec + 0.5;
            if (next > 5) { next = -5; }
            ORC.subs.setDelay(next);
            render(document.getElementById('layer-view'));
          }
        },
        {
          id: 'remote',
          title: 'Команды с ПК',
          meta: st.acceptRemote ? 'принимаются (панель управляет)' : 'выключены (только пульт)',
          action: function () {
            var next = !st.acceptRemote;
            ORC.store.saveSettings({ acceptRemote: next });
            if (next) { ORC.tvlink.start(); } else { ORC.tvlink.stop(); }
            ORC.ui.toast(next ? 'Панель может управлять ТВ' : 'Управление только с пульта', 'info');
            render(document.getElementById('layer-view'));
          }
        },
        {
          id: 'subs-lang',
          title: 'Субтитры: язык',
          meta: st.subsLang === 'off' ? 'выключены' : st.subsLang,
          action: function () {
            var next = nextIn(SUBS_LANGS, st.subsLang);
            ORC.store.saveSettings({ subsLang: next });
            if (next === 'off') { ORC.subs.clear(); }
            render(document.getElementById('layer-view'));
          }
        },
        {
          id: 'update',
          title: 'Обновить приложение',
          meta: 'перезагрузить бандл с сервера (ADR-9)',
          action: function () {
            ORC.ui.confirm('Обновление', 'Перезагрузить приложение и подтянуть свежий бандл с orc?', function () {
              window.location.reload();
            });
          }
        },
        {
          id: 'cache',
          title: 'Сбросить кэш постеров',
          meta: (ORC.store.cacheState().bytes / (1024 * 1024)).toFixed(1) + ' МБ из 48 МБ',
          action: function () {
            ORC.ui.confirm('Кэш', 'Очистить учёт кэша постеров? Файлы кэша orc останутся на ПК.', function () {
              ORC.store.clearCacheState();
              ORC.ui.toast('Кэш постеров сброшен', 'info');
              render(document.getElementById('layer-view'));
            });
          }
        },
        {
          id: 'reset',
          title: 'Сбросить настройки приложения',
          meta: 'адрес, токен, субтитры, качество',
          action: function () {
            ORC.ui.confirm('Сброс настроек', 'Удалить адрес сервера, токен и все настройки на ТВ?', function () {
              ORC.store.del(ORC.store.KEYS.SERVER);
              ORC.store.del(ORC.store.KEYS.SETTINGS);
              ORC.store.del(ORC.store.KEYS.RESUME);
              ORC.theme.applyFromSettings(ORC.store.settings());
              ORC.ui.toast('Настройки сброшены — укажите адрес и токен заново', 'warn', 6000);
              render(document.getElementById('layer-view'));
            });
          }
        },
        {
          id: 'about',
          title: 'О приложении',
          meta: about(),
          action: function () { showAbout(); }
        }
      ];
      return rows;
    }

    function about() {
      var p = profile || {};
      var bitrate = p.video && p.video.maxBitrateMbps ? p.video.maxBitrateMbps : 0;
      return 'Tizen 3.0/UE49MU6100' + (p.model ? ' · ' + p.model : '') +
        (bitrate ? ' · лимит ' + bitrate + ' Мбит' : '');
    }

    function render(layer) {
      ORC.ui.clear(layer);
      var screen = ORC.ui.el('div', 'screen');
      screen.appendChild(ORC.ui.el('div', 'screen-title', 'Настройки'));
      var sub = ORC.ui.el('div', 'screen-subtitle',
        'сервер: ' + serverValue() + ' · OK — изменить, TOOLS — проверить связь');
      screen.appendChild(sub);
      var box = ORC.ui.el('div', 'list');
      screen.appendChild(box);
      layer.appendChild(screen);

      list = ORC.ui.List(box, {
        id: 'settings',
        window: 14,
        render: function (row) {
          var node = ORC.ui.el('div', '');
          node.appendChild(ORC.ui.el('span', '', row.title));
          node.appendChild(ORC.ui.el('div', 'item-meta', row.meta));
          return node;
        },
        onEnter: function (row) { row.action(); }
      });
      /* push до setItems: группа становится активной, а наполнение приходит
         в неё же (иначе экран открывается без фокуса и пульт «не работает»). */
      ORC.focus.push(list.group);
      list.setItems(buildRows());
      ORC.focus.focusFirst();
    }

    function editServer() {
      ORC.vkbd.open({
        title: 'Адрес сервера orc (например 192.168.1.10:8000)',
        value: ORC.store.server().url,
        placeholder: '192.168.1.10:8000',
        onSubmit: function (value) {
          ORC.store.setServer(value, ORC.store.server().token);
          /* Пустой ввод — это «стереть адрес», а не «оставить как было». */
          ORC.ui.toast(ORC.store.server().url
            ? 'Адрес сохранён: ' + ORC.store.server().url
            : 'Адрес сервера очищен — укажите его заново', ORC.store.server().url ? 'info' : 'warn');
          render(document.getElementById('layer-view'));
        }
      });
    }

    function editToken() {
      ORC.vkbd.open({
        title: 'Токен из orc.config.json (поле auth.token)',
        value: ORC.store.server().token,
        onSubmit: function (value) {
          ORC.store.setServer(ORC.store.server().url, String(value).replace(/\s+/g, ''));
          ORC.ui.toast('Токен сохранён', 'info');
          checkHealth();
          render(document.getElementById('layer-view'));
        }
      });
    }

    function rotateToken() {
      ORC.ui.confirm(
        'Смена токена',
        'Выпустить новый токен на сервере? В веб-панели на ПК потребуется обновить токен из orc.config.json.',
        function () {
          ORC.ui.spinner(true);
          ORC.api.tokenRotate().then(function (res) {
            ORC.ui.spinner(false);
            var next = res && res.token ? String(res.token).replace(/\s+/g, '') : '';
            if (next) {
              ORC.store.setServer(ORC.store.server().url, next);
            }
            ORC.ui.toast('Новый токен выпущен и сохранён на ТВ', 'info', 8000);
            if (alive) { render(document.getElementById('layer-view')); }
          }).catch(function (err) {
            ORC.ui.spinner(false);
            ORC.ui.toast('Не удалось сменить токен: ' + ORC.err(err), 'error', 8000);
          });
        }
      );
    }

    function checkHealth() {
      ORC.ui.spinner(true);
      return ORC.api.health().then(function (h) {
        /* /health токена НЕ требует: «связь есть» по нему одному — полуправда
           (после переустановки .wgt с чистым localStorage токена на ТВ нет, и
           все остальные запросы получают 401 при «живом» health). Поэтому
           вторым шагом дёргаем ручку с токеном и честно разделяем исходы. */
        return ORC.api.tvProfile().then(function () {
          return { health: h, tokenOk: true };
        }).catch(function (err) {
          if (err && err.status === 401) { return { health: h, tokenOk: false }; }
          return { health: h, tokenOk: true };
        });
      }).then(function (res) {
        ORC.ui.spinner(false);
        var h = res.health || {};
        if (!res.tokenOk) {
          ORC.ui.toast('Сервер отвечает (' + (ORC.store.server().url || '') +
            '), но токен не принят — укажите токен из orc.config.json (auth.token) выше', 'error', 10000);
          return h;
        }
        var parts = [];
        parts.push('orc: ' + (h.orc || '?'));
        parts.push('торрент: ' + (h.torrserver || '?'));
        parts.push('ядро: ' + (h.core || '?'));
        parts.push('dns: ' + (h.dns || '?'));
        if (h.net && h.net.link_mbps) { parts.push('канал ' + h.net.link_mbps + ' Мбит'); }
        if (h.version) { parts.push('версия ' + h.version); }
        ORC.ui.toast('Связь есть · токен принят · ' + parts.join(' · '), 'info', 8000);
        return h;
      }).catch(function (err) {
        ORC.ui.spinner(false);
        ORC.ui.toast('Связи нет (' + (ORC.store.server().url || 'адрес не задан') + '): ' +
          ORC.err(err) + ' · проверьте службу orc и брандмауэр на ПК (порты 8000–8002)', 'error', 10000);
      });
    }

    function loadProfile() {
      return ORC.api.tvProfile().then(function (p) {
        profile = p || null;
        return p;
      }).catch(function () { return null; });
    }

    function showAbout() {
      var s = ORC.store.server();
      var text = [
        'Сервер: ' + (s.url || 'не задан'),
        'Токен: ' + (s.token ? 'задан' : 'не задан'),
        'Профиль ТВ: ' + (profile ? (profile.model || '?') + ' · Tizen ' + (profile.tizen || '?') +
          ' · канал ' + (profile.maxLinkMbps || '?') + ' Мбит/с' : 'не получен'),
        'Видео: ' + (profile && profile.video
          ? 'HEVC ' + (profile.video.hevc ? 'да' : 'нет') +
            ', лимит ' + profile.video.maxBitrateMbps + ' Мбит/с, HDR10 ' + (profile.video.hdr10 || '?')
          : '—'),
        'Контейнеры: ' + (profile && profile.containers ? profile.containers.join(', ') : '—'),
        'Звук DTS: ' + (profile && profile.audio ? profile.audio.dts : '?') + ' (тест T-7)',
        'Субтитры: ' + ORC.store.settings().subsFontPx + ' px, ' +
          (ORC.store.settings().subsBg ? 'с плашкой' : 'без фона') + ', задержка ' +
          delaySec().toFixed(1) + ' с',
        'Кэш постеров: ' + (ORC.store.cacheState().bytes / (1024 * 1024)).toFixed(1) + ' МБ из 48 МБ',
        'Загруженный бандл: index.html + js/* (обновляется кнопкой «Обновить приложение»)'
      ].join('\n');
      ORC.ui.modal({
        title: 'О приложении orc TV',
        text: text,
        actions: [{ label: 'Закрыть', primary: true }]
      });
    }

    return {
      title: 'Настройки',
      mount: function (layer) {
        alive = true;
        render(layer);
        loadProfile().then(function () {
          if (alive) { render(layer); }
        });
      },
      unmount: function () {
        alive = false;
        ORC.focus.pop(list && list.group ? list.group.id : 'list-settings');
      },
      refresh: function () { render(document.getElementById('layer-view')); },
      onKey: function (code) {
        if (code === ORC.keys.CODES.TOOLS) { checkHealth(); return true; }
        if (code === ORC.keys.CODES.GREEN) { showAbout(); return true; }
        return false;
      }
    };
  });
}());
