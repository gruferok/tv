/* views/files.js — «полка»: файлы на ПК (docs/07 §5, экран «Файлы»).
   GET /api/v1/files?path=…&sort=… — сервер отдаёт только разрешённые корни
   (config.files.roots), выход за них → 400 BAD_REQUEST (docs/08 §3). */
(function () {
  var ORC = window.ORC;

  var GROUP = 'files-list';
  var SORTS = ['name', 'date', 'size'];

  function pathStackOf(startPath) {
    return [{ path: startPath || '', name: startPath ? startPath : 'Разрешённые папки' }];
  }

  ORC.app.register('files', function (params) {
    var view = null;
    var list = null;
    var stack = pathStackOf(params && params.path);
    var sortIndex = 0;
    var entries = [];
    var mediaOnly = true;
    /* alive: отложенный ответ /files не трогает список и фокус после ухода
       (ревью: гонка монтирования, харнесс tools/test-view-lifecycle.js). */
    var alive = false;
    var loadGen = 0;

    function currentPath() {
      return stack[stack.length - 1].path;
    }

    function buildScreen(layer) {
      ORC.ui.clear(layer);
      var screen = ORC.ui.el('div', 'screen');
      var title = ORC.ui.el('div', 'screen-title', 'Файлы: ' + stack[stack.length - 1].name);
      screen.appendChild(title);

      var meta = ORC.ui.el('div', 'screen-subtitle',
        'сортировка: ' + SORTS[sortIndex] + ' · ' + (mediaOnly ? 'только видео' : 'все файлы') +
        ' · TOOLS — сортировка, RED — все/видео, GREEN — пересканировать');
      screen.appendChild(meta);

      var box = ORC.ui.el('div', 'list');
      screen.appendChild(box);
      layer.appendChild(screen);

      list = ORC.ui.List(box, {
        id: 'files',
        window: 16,
        emptyText: 'Пусто (или папка вне разрешённых корней)',
        render: function (item) {
          var node = ORC.ui.el('div', '');
          node.appendChild(ORC.ui.el('span', '', (item.type === 'dir' ? '📁  ' : '🎬  ') + item.name));
          var walk = item.path || item.name;
          node.appendChild(ORC.ui.el('div', 'item-meta',
            (item.size ? ORC.ui.formatSize(item.size) : 'папка') + ' · ' + walk));
          return node;
        },
        onEnter: function (item) { open(item); },
        onKey: function (code) { return hotkeys(code); }
      });
      ORC.focus.push(list.group);
      load();
    }

    function open(item) {
      if (!item) { return; }
      if (item.type === 'dir') {
        stack.push({ path: item.path || item.name, name: item.name });
        buildScreen(document.getElementById('layer-view'));
        return;
      }
      if (!item.id) {
        /* id появляется после скана: скан заносит файл в каталог (media_source).
           Раньше здесь был тупик — человек не знал, что нужно нажать GREEN. */
        ORC.ui.toast('Файл ещё не в каталоге — нажмите GREEN (пересканировать)', 'warn');
        return;
      }
      ORC.playback.start({ type: 'file', id: item.id }, { title: item.name });
    }

    function hotkeys(code) {
      var C = ORC.keys.CODES;
      if (code === C.TOOLS) {
        sortIndex = (sortIndex + 1) % SORTS.length;
        load();
        return true;
      }
      if (code === C.RED) { mediaOnly = !mediaOnly; load(); return true; }
      if (code === C.GREEN) { refreshRoots(); return true; }
      return false;
    }

    function load() {
      var gen = ++loadGen;
      ORC.ui.spinner(true);
      return ORC.api.files(currentPath(), SORTS[sortIndex]).then(function (res) {
        ORC.ui.spinner(false);
        if (!alive || gen !== loadGen) { return; }
        /* Нет разрешённых папок — это не «пусто», а «не настроено». Без этой
           подсказки экран «Файлы» выглядел сломанным (пусто и ни слова). */
        if (res && res.roots && !res.roots.length) {
          ORC.ui.toast('Папки с фильмами не заданы: веб-морда на ПК → «Файлы» → «Сохранить папки»', 'warn', 8000);
        }
        entries = (res && res.entries ? res.entries : []).slice();
        if (mediaOnly) {
          var filtered = [];
          var i;
          for (i = 0; i < entries.length; i += 1) {
            if (entries[i].type === 'dir' || entries[i].media) { filtered.push(entries[i]); }
          }
          entries = filtered;
        }
        entries = sortEntries(entries);
        list.setItems(entries);
        if (entries.length) { list.focusIndex(0); }
      }).catch(function (err) {
        ORC.ui.spinner(false);
        if (!alive || gen !== loadGen) { return; }
        ORC.ui.toast('Не удалось прочитать папку: ' + ORC.err(err), 'error');
        if (list) { list.setItems([]); }
      });
    }

    function sortEntries(items) {
      var by = SORTS[sortIndex];
      var copy = items.slice();
      copy.sort(function (a, b) {
        if (a.type !== b.type) { return a.type === 'dir' ? -1 : 1; }
        if (by === 'size') { return (b.size || 0) - (a.size || 0); }
        if (by === 'date') { return String(b.mtime || '').localeCompare(String(a.mtime || '')); }
        return String(a.name || '').localeCompare(String(b.name || ''));
      });
      return copy;
    }

    function refreshRoots() {
      var root = currentPath();
      return ORC.api.scan(root ? [root] : [], 'incremental').then(function () {
        ORC.ui.toast('Пересканирую папку (задача поставлена)', 'info');
      }).catch(function (err) {
        ORC.ui.toast('Скан не запустился: ' + ORC.err(err), 'warn');
      });
    }

    view = {
      title: 'Файлы',
      mount: function (layer) {
        alive = true;
        buildScreen(layer);
      },
      unmount: function () {
        alive = false;
        loadGen += 1;
        ORC.ui.spinner(false);
        ORC.focus.pop(list && list.group ? list.group.id : GROUP);
      },
      refresh: load,
      onKey: function (code, ev) {
        var C = ORC.keys.CODES;
        if (code === C.RETURN && stack.length > 1) {
          stack.pop();
          buildScreen(document.getElementById('layer-view'));
          return true;
        }
        if (hotkeys(code)) { return true; }
        return false;
      }
    };
    return view;
  });
}());
