/* views/search.js — поиск (docs/07 §5): виртуальная клавиатура + вкладки
   Всё / Фильмы / Сериалы / Торренты / Файлы, пагинация CH+/CH− и запуск в один клик. */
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
    var page = 1;
    var results = [];
    var list = null;
    var note = '';
    /* alive: отложенный ответ поиска не перерисовывает слой после ухода
       (ревью: гонка монтирования, харнесс tools/test-view-lifecycle.js). */
    var alive = false;

    function tab() { return TABS[tabIndex]; }

    function render(layer) {
      ORC.ui.clear(layer);
      var screen = ORC.ui.el('div', 'screen');
      screen.appendChild(ORC.ui.el('div', 'screen-title', 'Поиск'));
      screen.appendChild(ORC.ui.el('div', 'screen-subtitle',
        'запрос: ' + (query || '—') + ' · вкладка: ' + tab().label + ' · стр. ' + page +
        ' · OK — искать/открыть, ←→ вкладки, GREEN — запрос, CH+/CH− стр.' + (note ? ' · ' + note : '')));

      var box = ORC.ui.el('div', 'list');
      screen.appendChild(box);
      layer.appendChild(screen);

      list = ORC.ui.List(box, {
        id: 'search',
        window: 14,
        emptyText: query ? 'Ничего не найдено' : 'Нажмите OK или GREEN для ввода запроса',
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
        if (item.inLibrary) { meta.push('уже в раздачах'); }
        if (item.quality) { meta.push(item.quality); }
        if (item.seeds !== undefined && item.seeds !== null) { meta.push('сиды ' + item.seeds); }
        if (item.size) { meta.push(ORC.ui.formatSize(item.size)); }
      } else {
        node.appendChild(ORC.ui.el('span', '', '🎞  ' + (item.title || '')));
        if (item.inLibrary) { meta.push('в библиотеке'); }
        if (item.year) { meta.push(String(item.year)); }
        if (item.rating) { meta.push('рейтинг ' + item.rating); }
      }
      node.appendChild(ORC.ui.el('div', 'item-meta', meta.join(' · ')));
      return node;
    }

    function open(item) {
      if (!item) {
        askQuery();
        return;
      }
      if (item.kind === 'file' && item.id) {
        ORC.playback.start({ type: 'file', id: item.id }, { title: item.name });
        return;
      }
      if (item.kind === 'torrent') {
        if (item.inLibrary && item.hash) {
          ORC.playback.start({ type: 'torrent', hash: item.hash, fileId: 0 }, { title: item.title || item.hash });
          return;
        }
        if (!item.magnet) {
          ORC.ui.toast('У этой раздачи нет magnet-ссылки — добавьте её вручную в «Загрузках»', 'warn', 6000);
          return;
        }
        ORC.ui.confirm('Добавить раздачу', item.title || item.hash, function () {
          ORC.api.torrentAdd(item.magnet).then(function (added) {
            ORC.ui.toast('Раздача добавлена', 'info');
            if (added && added.hash) {
              ORC.app.go('downloads', { hash: added.hash });
            }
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
        placeholder: 'дюна',
        onSubmit: function (value) {
          query = String(value).replace(/^\s+|\s+$/g, '');
          if (!query) { return; }
          page = 1;
          doSearch();
        }
      });
    }

    function doSearch() {
      ORC.ui.spinner(true);
      return ORC.api.search(query, tab().id, page).then(function (res) {
        ORC.ui.spinner(false);
        if (!alive) { return; }
        results = [];
        var i;
        var tmdb = (res && res.tmdb) || [];
        for (i = 0; i < tmdb.length; i += 1) {
          results.push({
            kind: 'media', id: tmdb[i].id, title: tmdb[i].title,
            year: tmdb[i].year, rating: tmdb[i].rating, inLibrary: tmdb[i].inLibrary
          });
        }
        var torr = (res && res.torrents) || [];
        for (i = 0; i < torr.length; i += 1) {
          results.push({
            kind: 'torrent', hash: torr[i].hash, title: torr[i].title, magnet: torr[i].magnet,
            quality: torr[i].quality, seeds: torr[i].seeds, size: torr[i].size, inLibrary: torr[i].inLibrary
          });
        }
        var files = (res && res.files) || [];
        for (i = 0; i < files.length; i += 1) {
          results.push({
            kind: 'file', id: files[i].id, name: files[i].name, path: files[i].path, size: files[i].size
          });
        }
        note = (res && res.warning) ? res.warning : '';
        render(document.getElementById('layer-view'));
      }).catch(function (err) {
        ORC.ui.spinner(false);
        if (!alive) { return; }
        results = [];
        note = 'ошибка поиска: ' + ORC.err(err);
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

    function switchTab(delta) {
      tabIndex = (tabIndex + delta + TABS.length) % TABS.length;
      page = 1;
      if (query) {
        doSearch();
      } else {
        render(document.getElementById('layer-view'));
      }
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
        ORC.focus.pop(list && list.group ? list.group.id : 'list-search');
      },
      refresh: function () { if (query) { return doSearch(); } return null; },
      onKey: function (code) {
        var C = ORC.keys.CODES;
        if (code === C.LEFT) { switchTab(-1); return true; }
        if (code === C.RIGHT) { switchTab(1); return true; }
        if (code === C.GREEN) { askQuery(); return true; }
        if (code === C.ENTER && !results.length) { askQuery(); return true; }
        if (code === C.CH_UP && query && page > 1) { page -= 1; doSearch(); return true; }
        if (code === C.CH_DOWN && query) { page += 1; doSearch(); return true; }
        return false;
      }
    };
  });
}());
