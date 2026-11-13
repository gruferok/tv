/* views/online.js — экран «Онлайн» на ТВ (docs/12 §6.5, Sprint 9, ADR-12).
   Фоновый Chrome на ПК открывает веб-страницу и извлекает адрес потока
   (HLS/DASH) без захвата экрана; ТВ получает чистый поток через /api/v1/play. */
(function () {
  var ORC = window.ORC;

  var REFRESH_MS = 3000;

  function stateLabel(st) {
    if (st === 'ready') { return 'поток готов'; }
    if (st === 'drm') { return 'защищено DRM'; }
    if (st === 'failed') { return 'не найден'; }
    return 'ищу поток…';
  }

  function statePillClass(st) {
    if (st === 'ready') { return 'pill status-ok'; }
    if (st === 'drm' || st === 'failed') { return 'pill status-down'; }
    return 'pill status-degraded';
  }

  ORC.app.register('online', function () {
    var tabs = [];
    var list = null;
    var timer = null;
    var subtitleNode = null;
    /* alive: отложенные ответы API не трогают DOM и фокус после размонтирования
       (см. client/tools/test-view-lifecycle.js). */
    var alive = false;

    function updateSubtitle(note) {
      if (!subtitleNode) { return; }
      var base = 'OK — смотреть · GREEN — открыть адрес · RED — закрыть · YELLOW — окно входа · BLUE — расширения';
      ORC.ui.text(subtitleNode, note ? (base + ' · ' + note) : base);
    }

    function renderItem(item) {
      var node = ORC.ui.el('div', '');
      var ext = item.extraction || {};
      var pill = ORC.ui.el('span', statePillClass(ext.state), stateLabel(ext.state));
      node.appendChild(pill);
      node.appendChild(ORC.ui.el('span', '', item.title || item.url || item.browserId));

      var meta = [];
      if (ext.quality) { meta.push('качество: ' + ext.quality); }
      if (ext.best && ext.best.kind) { meta.push('тип: ' + ext.best.kind); }
      if (item.windowMode === 'visible') { meta.push('окно на ПК: видимо'); }
      if (item.url && item.title && item.title !== item.url) { meta.push(item.url); }
      if (ext.state === 'drm') {
        meta.push('сервис защищён DRM — используйте родное приложение ТВ');
      }
      if (meta.length) {
        node.appendChild(ORC.ui.el('div', 'item-meta', meta.join(' · ')));
      }
      return node;
    }

    function playTab(item) {
      if (!item) { return; }
      var ext = item.extraction || {};
      if (ext.state === 'drm') {
        ORC.ui.toast('Сервис защищён DRM, используйте приложение ТВ', 'error');
        return;
      }
      var src = { type: 'online' };
      if (item.browserId) { src.browserId = item.browserId; }
      if (item.url) { src.url = item.url; }
      ORC.playback.start(src, { title: item.title || item.url || 'Онлайн-поток' });
    }

    function askOpenUrl() {
      ORC.vkbd.open({
        title: 'Открыть веб-страницу в фоновом браузере ПК',
        value: 'https://',
        placeholder: 'https://example.com/watch',
        onSubmit: function (val) {
          var clean = String(val || '').replace(/^\s+|\s+$/g, '');
          if (!clean || clean === 'https://') { return; }
          ORC.ui.spinner(true);
          ORC.api.browserOpen(clean).then(function (opened) {
            ORC.ui.spinner(false);
            if (!alive) { return; }
            ORC.ui.toast('Вкладка открыта: ищу поток (' + (opened && opened.browserId ? opened.browserId : '') + ')', 'ok');
            load(false);
          }).catch(function (err) {
            ORC.ui.spinner(false);
            if (!alive) { return; }
            ORC.ui.toast(ORC.err(err), 'error');
          });
        }
      });
    }

    function closeTab(item) {
      if (!item || !item.browserId) { return; }
      ORC.api.browserClose(item.browserId).then(function () {
        if (!alive) { return; }
        ORC.ui.toast('Вкладка закрыта', 'info');
        load(false);
      }).catch(function (err) {
        if (!alive) { return; }
        ORC.ui.toast(ORC.err(err), 'error');
      });
    }

    function toggleWindow(item) {
      if (!item || !item.browserId) { return; }
      var nextMode = item.windowMode === 'visible' ? 'hide' : 'show';
      ORC.api.browserWindow(item.browserId, nextMode).then(function () {
        if (!alive) { return; }
        ORC.ui.toast(nextMode === 'show'
          ? 'Окно браузера показано на ПК для входа/капчи'
          : 'Окно браузера уведено за пределы экранов ПК', 'info');
        load(false);
      }).catch(function (err) {
        if (!alive) { return; }
        ORC.ui.toast(ORC.err(err), 'error');
      });
    }

    function reloadExts(item) {
      var id = (item && item.browserId) ? item.browserId : 'all';
      ORC.api.browserReloadExtensions(id).then(function (rep) {
        if (!alive) { return; }
        var count = (rep && rep.loaded && rep.loaded.length) ? rep.loaded.length : 0;
        ORC.ui.toast('Расширения MV3 перечитаны: активно ' + count, 'ok');
        load(false);
      }).catch(function (err) {
        if (!alive) { return; }
        ORC.ui.toast(ORC.err(err), 'error');
      });
    }

    function inspectTab(item) {
      if (!item || !item.browserId) { return; }
      ORC.api.browserGet(item.browserId).then(function (snap) {
        if (!alive || !snap) { return; }
        var ext = snap.extraction || {};
        var lines = [
          'Вкладка: ' + (snap.browserId || item.browserId),
          'Страница: ' + (snap.url || ''),
          'Состояние: ' + stateLabel(ext.state),
          'Качество: ' + (ext.quality || 'auto'),
          'Рецепт: ' + (ext.recipe || 'generic-html5'),
          'Расширений MV3: ' + ((snap.extensions && snap.extensions.length) || 0)
        ];
        ORC.ui.modal({ title: snap.title || 'Онлайн-вкладка', text: lines.join('\n'), actions: [{ label: 'Закрыть', primary: true }] });
      }).catch(function (err) {
        if (!alive) { return; }
        ORC.ui.toast(ORC.err(err), 'error');
      });
    }

    function hotkeys(code, item) {
      var C = ORC.keys.CODES;
      if (code === C.GREEN) { askOpenUrl(); return true; }
      if (code === C.RED && item) { closeTab(item); return true; }
      if (code === C.YELLOW && item) { toggleWindow(item); return true; }
      if (code === C.BLUE) { reloadExts(item); return true; }
      if (code === C.INFO && item) { inspectTab(item); return true; }
      return false;
    }

    function render(layer) {
      ORC.ui.clear(layer);
      var screen = ORC.ui.el('div', 'screen');
      screen.appendChild(ORC.ui.el('div', 'screen-title', 'Онлайн'));
      subtitleNode = ORC.ui.el('div', 'screen-subtitle', '');
      screen.appendChild(subtitleNode);
      updateSubtitle('');

      var box = ORC.ui.el('div', 'list');
      screen.appendChild(box);
      screen.appendChild(ORC.ui.el('div', 'screen-hint',
        'Совет: удобнее вставить ссылку в веб-панели orc на ПК (раздел «ТВ → Онлайн-источник») и нажать «Отправить на ТВ».'));
      layer.appendChild(screen);

      list = ORC.ui.List(box, {
        id: 'online',
        window: 10,
        emptyText: 'Открытых онлайн-вкладок нет. Нажмите GREEN для ввода адреса или откройте ссылку из веб-панели на ПК.',
        render: function (t) { return renderItem(t); },
        onEnter: function (t) { playTab(t); },
        onKey: function (code, t) { return hotkeys(code, t); }
      });
      ORC.focus.push(list.group);
      list.setItems(tabs);
      ORC.focus.focusFirst();
    }

    function load(showSpin) {
      if (showSpin) { ORC.ui.spinner(true); }
      return ORC.api.browserGet('list').then(function (res) {
        if (showSpin) { ORC.ui.spinner(false); }
        if (!alive) { return; }
        tabs = (res && res.items) || [];
        updateSubtitle('вкладок: ' + tabs.length);
        if (list) { list.setItems(tabs); }
      }).catch(function (err) {
        if (showSpin) { ORC.ui.spinner(false); }
        if (!alive) { return; }
        updateSubtitle(ORC.err(err));
      });
    }

    function stopTimer() {
      if (timer) { window.clearInterval(timer); timer = null; }
    }

    return {
      title: 'Онлайн',
      mount: function (layer) {
        alive = true;
        render(layer);
        load(true);
        stopTimer();
        timer = window.setInterval(function () {
          if (alive) { load(false); }
        }, REFRESH_MS);
      },
      unmount: function () {
        alive = false;
        stopTimer();
        ORC.focus.pop('list-online');
      },
      refresh: function () {
        load(true);
      },
      onKey: function (code) {
        var C = ORC.keys.CODES;
        if (code === C.GREEN) { askOpenUrl(); return true; }
        if (code === C.BLUE) { reloadExts(null); return true; }
        if (code === C.TOOLS) { load(true); return true; }
        return false;
      }
    };
  });
}());
