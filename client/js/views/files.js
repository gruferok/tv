/* views/files.js — «полка»: файлы на ПК (docs/07 §5, экран «Файлы»).
   GET /api/v1/files?path=…&sort=… — сервер отдаёт только разрешённые корни
   (config.files.roots), выход за них → 400 BAD_REQUEST (docs/08 §3). */
(function () {
  var ORC = window.ORC;

  var GROUP = 'files-list';
  var SORTS = ['name', 'date', 'size'];

  function pathStackOf(startPath) {
    return [{ path: startPath || '', name: startPath ? startPath : 'Папки и диски' }];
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
    var scanTimer = null;
    var scanGen = 0;
    var subtitleEl = null;

    function currentPath() {
      return stack[stack.length - 1].path;
    }

    function subtitleText() {
      return 'сортировка: ' + SORTS[sortIndex] + ' · ' + (mediaOnly ? 'только видео' : 'все файлы') +
        ' · TOOLS — сортировка, RED — все/видео, GREEN — пересканировать';
    }

    function buildScreen(layer) {
      ORC.ui.clear(layer);
      var screen = ORC.ui.el('div', 'screen');
      var title = ORC.ui.el('div', 'screen-title', 'Файлы: ' + stack[stack.length - 1].name);
      screen.appendChild(title);

      subtitleEl = ORC.ui.el('div', 'screen-subtitle', subtitleText());
      screen.appendChild(subtitleEl);

      var box = ORC.ui.el('div', 'list');
      screen.appendChild(box);
      layer.appendChild(screen);

      list = ORC.ui.List(box, {
        id: 'files',
        window: 16,
        emptyText: 'Папка пуста (нажмите RED для показа всех файлов)',
        render: function (item) {
          var node = ORC.ui.el('div', '');
          var icon = item.type === 'dir' ? '📁  ' : (item.media ? '🎬  ' : '📄  ');
          node.appendChild(ORC.ui.el('span', '', icon + item.name));
          var walk = item.path || (item.isParent ? 'Папки и диски' : item.name);
          var meta = item.isParent
            ? 'родительская папка · ' + walk
            : (item.size ? ORC.ui.formatSize(item.size) : (item.type === 'dir' ? 'папка' : 'файл')) + ' · ' + walk;
          node.appendChild(ORC.ui.el('div', 'item-meta', meta));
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
        if (item.isParent) {
          if (stack.length > 1) {
            stack.pop();
          } else {
            stack = pathStackOf(item.path || '');
          }
          buildScreen(document.getElementById('layer-view'));
          return;
        }
        stack.push({ path: item.path || item.name, name: item.name });
        buildScreen(document.getElementById('layer-view'));
        return;
      }
      var src = { type: 'file', path: item.path || '' };
      if (item.id) { src.id = item.id; }
      if (!src.id && !src.path) {
        ORC.ui.toast('Не удалось определить путь к файлу', 'warn');
        return;
      }
      ORC.playback.start(src, { title: item.name });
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
      if (subtitleEl) { subtitleEl.textContent = subtitleText(); }
      ORC.ui.spinner(true);
      return ORC.api.files(currentPath(), SORTS[sortIndex]).then(function (res) {
        ORC.ui.spinner(false);
        if (!alive || gen !== loadGen) { return; }
        entries = (res && res.entries ? res.entries : []).slice();
        if (res && res.roots && !res.roots.length && !entries.length) {
          ORC.ui.toast('Папки не найдены: веб-панель на ПК → «Файлы» → «Сохранить папки»', 'warn', 8000);
        }
        if (mediaOnly) {
          var filtered = [];
          var i;
          for (i = 0; i < entries.length; i += 1) {
            if (entries[i].type === 'dir' || entries[i].media) { filtered.push(entries[i]); }
          }
          entries = filtered;
        }
        entries = sortEntries(entries);
        if (currentPath()) {
          entries.unshift({
            type: 'dir',
            isParent: true,
            name: '.. (вверх)',
            path: (res && typeof res.parent === 'string') ? res.parent : '',
            media: false
          });
        }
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

    function clearScanTimer() {
      if (scanTimer) { window.clearTimeout(scanTimer); scanTimer = null; }
    }

    function pollScanJob(jobId, attempt, gen) {
      if (!alive || !jobId || attempt > 40 || !ORC.api.job || gen !== scanGen) { return; }
      clearScanTimer();
      scanTimer = window.setTimeout(function () {
        scanTimer = null;
        if (!alive || gen !== scanGen) { return; }
        ORC.api.job(jobId).then(function (job) {
          if (!alive || !job || gen !== scanGen) { return; }
          if (job.state === 'done') {
            var count = job.result && job.result.files !== undefined ? job.result.files : '';
            ORC.ui.toast('Скан завершён' + (count !== '' ? ': файлов — ' + count : ''), 'info');
            load();
            return;
          }
          if (job.state === 'failed') {
            ORC.ui.toast('Скан завершился с ошибкой: ' + (job.error || 'ошибка'), 'warn');
            return;
          }
          if (job.state === 'running' || job.state === 'queued') {
            pollScanJob(jobId, attempt + 1, gen);
          }
        }).catch(function () {});
      }, 600);
    }

    function refreshRoots() {
      var root = currentPath();
      return ORC.api.scan(root ? [root] : [], 'incremental').then(function (res) {
        if (!alive) { return; }
        ORC.ui.toast('Пересканирую папку (задача поставлена)', 'info');
        if (res && res.jobId) {
          clearScanTimer();
          scanGen += 1;
          pollScanJob(res.jobId, 0, scanGen);
        }
      }).catch(function (err) {
        if (!alive) { return; }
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
        scanGen += 1;
        clearScanTimer();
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
