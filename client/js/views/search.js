/* views/search.js — поиск (docs/07 §5): поле ввода (виртуальная клавиатура) + вкладки
   Фильмы/Сериалы/Торренты/Файлы. Результаты: OK — открыть карточку/файл, INFO — детали. */
(function () {
  var ORC = window.ORC;

  var TABS = [
    { id: 'all', label: 'Всё' },
    { id: 'tmdb', label: 'Фильмы' },
    { id: 'tv', label: 'Сериалы' },
    { id: 'torrents', label: 'Торренты' },
    { id: 'files', label: 'Файлы' }
  ];

  ORC.app.register('search', function (params) {
    var query = (params && params.q) || '';
    var tabIndex = 0;
    var results = [];
    var list = null;
    var note = '';
    /* alive: отложенный ответ поиска не перерисовывает слой после ухода
       (ревью: гонка монтирования, харнесс tools/test-view-lifecycle.js). */
    var alive = false;
    var loadGen = 0;

    function tab() { return TABS[tabIndex]; }

    function render(layer) {
      ORC.ui.clear(layer);
      var screen = ORC.ui.el('div', 'screen');
      screen.appendChild(ORC.ui.el('div', 'screen-title', 'Поиск'));
      screen.appendChild(ORC.ui.el('div', 'screen-subtitle',
        'запрос: ' + (query || '—') + ' · вкладка: ' + tab().label +
        ' · OK — искать/открыть, ←→ вкладки, GREEN — изменить запрос' + (note ? ' · ' + note : '')));

      var box = ORC.ui.el('div', 'list');
      screen.appendChild(box);
      layer.appendChild(screen);

      list = ORC.ui.List(box, {
        id: 'search',
        window: 14,
        emptyText: query ? 'Ничего не найдено' : 'Введите запрос (кнопка GREEN)',
        render: function (item) { return renderItem(item); },
        onEnter: function (item) { open(item); },
        onKey: function (code, item) { return hotkeys(code, item); }
      });
      ORC.focus.push(list.group);
      list.setItems(results);
      ORC.focus.focusFirst();
    }

    function renderItem(item) {
      var node = ORC.ui.el('div', '');
      var meta = [];
      if (item.kind === 'file') {
        node.appendChild(ORC.ui.el('span', '', '🎬  ' + (item.name || '')));
        meta.push(item.path || '');
        if (item.size) { meta.push(ORC.ui.formatSize(item.size)); }
      } else if (item.kind === 'torrent') {
        node.appendChild(ORC.ui.el('span', '', '🧲  ' + (item.title || item.hash)));
        if (item.quality) { meta.push(item.quality); }
        if (item.seeds !== undefined && item.seeds !== null) { meta.push('сиды ' + item.seeds); }
        if (item.size) { meta.push(ORC.ui.formatSize(item.size)); }
      } else {
        node.appendChild(ORC.ui.el('span', '', '🎞  ' + (item.title || '')));
        if (item.year) { meta.push(String(item.year)); }
        if (item.rating) { meta.push('рейтинг ' + item.rating); }
      }
      node.appendChild(ORC.ui.el('div', 'item-meta', meta.join(' · ')));
      return node;
    }

    function open(item) {
      if (!item) { return; }
      if (item.kind === 'file' && item.id) {
        ORC.playback.start({ type: 'file', id: item.id }, { title: item.name });
        return;
      }
      if (item.kind === 'torrent') {
        if (!item.magnet) {
          ORC.ui.toast('У этой раздачи нет magnet-ссылки — добавьте её вручную в «Загрузках»', 'warn', 6000);
          return;
        }
        ORC.ui.confirm('Добавить раздачу', item.title || item.hash, function () {
          ORC.api.torrentAdd(item.magnet).then(function () {
            ORC.ui.toast('Раздача добавлена', 'info');
          }).catch(function (err) {
            ORC.ui.toast('Не удалось добавить: ' + ORC.err(err), 'error');
          });
        });
        return;
      }
      if (item.id) { ORC.app.go('card', { id: item.id }); return; }
      ORC.ui.toast('Нечего открывать', 'warn');
    }

    function hotkeys(code, item) {
      var C = ORC.keys.CODES;
      if (code === C.GREEN) { askQuery(); return true; }
      if (code === C.INFO && item) { showDetails(item); return true; }
      return false;
    }

    function askQuery() {
      ORC.vkbd.open({
        title: 'Поиск: фильм, сериал, раздача или файл',
        value: query,
        placeholder: 'dune',
        onSubmit: function (value) {
          query = String(value).replace(/^\s+|\s+$/g, '');
          if (!query) { return; }
          doSearch();
        }
      });
    }

    function doSearch() {
      var gen = ++loadGen;
      ORC.ui.spinner(true);
      return ORC.api.search(query, tab().id).then(function (res) {
        ORC.ui.spinner(false);
        if (!alive || gen !== loadGen) { return; }
        results = [];
        var i;
        var tmdb = (res && res.tmdb) || [];
        for (i = 0; i < tmdb.length; i += 1) {
          results.push({
            kind: 'media', id: tmdb[i].id, title: tmdb[i].title, year: tmdb[i].year, rating: tmdb[i].rating
          });
        }
        var torr = (res && res.torrents) || [];
        for (i = 0; i < torr.length; i += 1) {
          results.push({
            kind: 'torrent', hash: torr[i].hash, title: torr[i].title, magnet: torr[i].magnet,
            quality: torr[i].quality, seeds: torr[i].seeds, size: torr[i].size
          });
        }
        var files = (res && res.files) || [];
        for (i = 0; i < files.length; i += 1) {
          results.push({
            kind: 'file', id: files[i].id, name: files[i].name, path: files[i].path, size: files[i].size
          });
        }
        note = '';
        render(document.getElementById('layer-view'));
      }).catch(function (err) {
        ORC.ui.spinner(false);
        if (!alive || gen !== loadGen) { return; }
        results = [];
        note = 'поиск ещё не наполняется (Sprint 4): ' + ORC.err(err);
        render(document.getElementById('layer-view'));
      });
    }

    function showDetails(item) {
      var lines = [];
      var k;
      for (k in item) {
        if (item.hasOwnProperty(k) && item[k] !== undefined && item[k] !== null && item[k] !== '') {
          lines.push(k + ': ' + item[k]);
        }
      }
      ORC.ui.modal({ title: 'Детали', text: lines.join('\n'), actions: [{ label: 'Закрыть', primary: true }] });
    }

    return {
      title: 'Поиск',
      mount: function (layer) {
        alive = true;
        render(layer);
        if (query) { doSearch(); }
      },
      unmount: function () {
        alive = false;
        loadGen += 1;
        ORC.ui.spinner(false);
        ORC.focus.pop(list && list.group ? list.group.id : 'list-search');
      },
      refresh: function () { if (query) { return doSearch(); } return null; },
      onKey: function (code) {
        var C = ORC.keys.CODES;
        if (code === C.LEFT || code === C.RIGHT) {
          tabIndex = code === C.LEFT
            ? (tabIndex + TABS.length - 1) % TABS.length
            : (tabIndex + 1) % TABS.length;
          if (query) { doSearch(); } else { render(document.getElementById('layer-view')); }
          return true;
        }
        if (code === C.GREEN) { askQuery(); return true; }
        return false;
      }
    };
  });
}());
