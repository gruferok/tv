/* views/downloads.js — раздачи: прогресс, скорости, сиды/пиры, выбор файла (docs/07 §5).
   Данные — GET /api/v1/torrents (массив раздач, docs/08 §4), детали файлов —
   GET /api/v1/torrents/{hash}. Список обновляется раз в 3 с, пока экран открыт. */
(function () {
  var ORC = window.ORC;

  var REFRESH_MS = 3000;

  function playTorrentFile(hash, f, title) {
    var fileId = f.id !== undefined ? f.id : f.fileId;
    ORC.api.torrentPreload(hash, fileId, 60).catch(function () { /* preload не критичен */ });
    ORC.playback.start(
      { type: 'torrent', hash: hash, fileId: fileId },
      { title: title || f.path || f.name || '' }
    );
  }

  function isVideoName(name) {
    var lower = String(name || '').toLowerCase();
    var exts = ['.mkv', '.mp4', '.avi', '.ts', '.m4v', '.mov'];
    var i;
    for (i = 0; i < exts.length; i += 1) {
      if (lower.length > exts[i].length && lower.indexOf(exts[i], lower.length - exts[i].length) >= 0) {
        return true;
      }
    }
    return false;
  }

  ORC.app.register('downloads', function (params) {
    var view = null;
    var screenRef = null;
    var torrents = [];
    var list = null;
    var timer = null;
    var lastTotal = { down: 0, up: 0 };
    /* alive: отложенный ответ /torrents не трогает список и фокус после ухода
       (ревью: гонка монтирования, харнесс tools/test-view-lifecycle.js). */
    var alive = false;
    /* Раздача, с которой пришли (home → «Новые раздачи»). На момент первого
       render список ещё пуст, поэтому фокус ставим после первой загрузки. */
    var pendingHash = (params && params.hash) || '';

    function sum() {
      var down = 0;
      var up = 0;
      var i;
      for (i = 0; i < torrents.length; i += 1) {
        down += torrents[i].downBps || 0;
        up += torrents[i].upBps || 0;
      }
      lastTotal = { down: down, up: up };
    }

    function render(layer) {
      ORC.ui.clear(layer);
      var screen = ORC.ui.el('div', 'screen');
      screenRef = screen;
      screen.appendChild(ORC.ui.el('div', 'screen-title', 'Загрузки'));
      var sub = ORC.ui.el('div', 'screen-subtitle', '');
      sub.__live = true;
      screen.appendChild(sub);
      screen.__sub = sub;

      var box = ORC.ui.el('div', 'list');
      screen.appendChild(box);
      layer.appendChild(screen);

      list = ORC.ui.List(box, {
        id: 'downloads',
        window: 14,
        emptyText: 'Активных раздач нет. Добавьте magnet через веб-морду orc или поиск.',
        render: function (t) {
          var node = ORC.ui.el('div', '');
          node.appendChild(ORC.ui.el('span', '', t.title || t.hash));
          /* inDb — раздача есть в БД TorrServer, но мотор её не загрузил (stat 5).
             Скорости и сиды у неё нулевые не потому, что раздача мёртвая, а потому,
             что она не поднята: сервер поднимает такие сам при выдаче списка, но если
             не вышло — пишем причину словами, а не нули (issue 1, 2026-10-25). */
          var stats = '↓ ' + ORC.ui.formatSpeed(t.downBps) + ' · ↑ ' + ORC.ui.formatSpeed(t.upBps) +
            ' · сиды ' + (t.seeds || 0) + ' / пиры ' + (t.peers || 0);
          if (t.inDb) {
            stats = 'в базе TorrServer, не запущена в моторе — нажмите OK, чтобы поднять';
          }
          var meta = ORC.ui.el('div', 'item-meta',
            (t.state || '') + ' · ' + Math.round((t.progress || 0) * 100) + ' % · ' + stats +
            (t.files && t.files.length ? ' · файлов ' + t.files.length : ''));
          node.appendChild(meta);
          var bar = ORC.ui.progressBar(Math.round((t.progress || 0) * 100),
            (t.progress || 0) >= 0.999 ? '' : ((t.state === 'error' || t.state === 'metadata') ? 'warn' : ''));
          node.appendChild(bar);
          return node;
        },
        onEnter: function (t) { open(t); },
        onKey: function (code, t) { return hotkeys(code, t); }
      });
      ORC.focus.push(list.group);
    }

    function updateSub() {
      if (!screenRef || !screenRef.__sub) { return; }
      screenRef.__sub.textContent = 'раздач: ' + torrents.length +
        ' · ↓ ' + ORC.ui.formatSpeed(lastTotal.down) + ' · ↑ ' + ORC.ui.formatSpeed(lastTotal.up);
    }

    function load() {
      return ORC.api.torrents().then(function (res) {
        if (!alive) { return; }
        torrents = res && res.length !== undefined ? res : ((res && res.torrents) || []);
        sum();
        updateSub();
        if (list) { list.setItems(torrents); }
        /* Раздача, с которой пришли: фокус на неё, а не на первую строку. */
        if (pendingHash) {
          var i;
          for (i = 0; i < torrents.length; i += 1) {
            if (torrents[i].hash === pendingHash) { list.focusIndex(i); }
          }
          pendingHash = '';
        }
      }).catch(function (err) {
        if (!alive) { return; }
        ORC.ui.spinner(false);
        if (list) { list.setItems([]); list.setEmpty('Торрент-мотор недоступен: ' + ORC.err(err)); }
      });
    }

    function startTimer() {
      stopTimer();
      timer = window.setInterval(function () { load(); }, REFRESH_MS);
    }

    function stopTimer() {
      if (timer) { window.clearInterval(timer); timer = null; }
    }

    /* open(t) — детали раздачи: выбрать файл для просмотра.
       Для раздачи «только в базе» сначала просим мотор её поднять: иначе файлы
       не запросятся, а человек увидит нули и решит, что раздача мертва. */
    function open(t) {
      if (!t) { return; }
      if (t.inDb) {
        ORC.ui.spinner(true);
        ORC.api.torrentPreload(t.hash, 0, 30).then(function () {
          ORC.ui.spinner(false);
          if (alive) { load(); }
        }).catch(function (err) {
          ORC.ui.spinner(false);
          if (!alive) { return; }
          ORC.ui.toast('Не удалось запустить раздачу в моторе: ' + ORC.err(err), 'error');
        });
        return;
      }
      ORC.ui.spinner(true);
      ORC.api.torrentGet(t.hash).then(function (details) {
        ORC.ui.spinner(false);
        if (!alive) { return; }
        var files = (details && details.files) || t.files || [];
        chooseFile(t, files);
      }).catch(function (err) {
        ORC.ui.spinner(false);
        if (!alive) { return; }
        ORC.ui.toast('Не удалось получить файлы раздачи: ' + ORC.err(err), 'error');
      });
    }

    function chooseFile(t, files) {
      var video = [];
      var i;
      for (i = 0; i < files.length; i += 1) {
        var name = files[i].path || files[i].name || '';
        if (isVideoName(name)) { video.push(files[i]); }
      }
      if (!video.length) {
        ORC.ui.toast('В раздаче нет видеофайлов (или метаданные ещё не получены)', 'warn');
        return;
      }
      if (video.length === 1) {
        playFile(t, video[0]);
        return;
      }
      /* Несколько видеофайлов (сезон сериала) — отдельный экран выбора:
         Back вернёт к списку раздач, а не выкинет из экрана. */
      ORC.app.go('torrent-files', { hash: t.hash, title: t.title || t.hash, files: video });
    }

    function playFile(t, f) { playTorrentFile(t.hash, f, t.title); }

    function hotkeys(code, t) {
      var C = ORC.keys.CODES;
      if (code === C.TOOLS && t) {
        /* Одного «удалить из списка» у TorrServer нет: action=drop только
           выгружает раздачу из памяти, и сохранённая в базе тут же возвращается
           в список. Сервер удаляет честно (action=rem: мотор + база + кэш),
           поэтому и кнопок две, а не три с ложным выбором. */
        ORC.ui.modal({
          title: t.title || t.hash,
          text: 'Удалить раздачу из TorrServer? Она пропадёт из списка и из базы мотора, кэш файлов на ПК будет очищен.',
          actions: [
            { label: 'Отмена' },
            { label: 'Удалить', primary: true, onSelect: function () { remove(t, true); } }
          ]
        });
        return true;
      }
      if (code === C.INFO) { load(); return true; }
      return false;
    }

    function remove(t, withCache) {
      ORC.ui.spinner(true);
      ORC.api.torrentDelete(t.hash, withCache).then(function () {
        ORC.ui.spinner(false);
        if (!alive) { return; }
        ORC.ui.toast('Раздача удалена' + (withCache ? ' вместе с кэшем' : ''), 'info');
        load();
      }).catch(function (err) {
        ORC.ui.spinner(false);
        if (!alive) { return; }
        ORC.ui.toast('Не удалось удалить: ' + ORC.err(err), 'error');
      });
    }

    view = {
      title: 'Загрузки',
      mount: function (layer) {
        alive = true;
        render(layer);
        ORC.ui.spinner(true);
        load().then(function () { ORC.ui.spinner(false); });
        startTimer();
      },
      unmount: function () {
        alive = false;
        stopTimer();
        ORC.ui.spinner(false);
        ORC.focus.pop(list && list.group ? list.group.id : 'list-downloads');
      },
      refresh: load,
      onKey: function (code) {
        var C = ORC.keys.CODES;
        if (code === C.TOOLS || code === C.INFO) { return hotkeys(code, currentTorrent()); }
        return false;
      }
    };

    function currentTorrent() {
      var node = ORC.focus.current();
      if (!node || node.__index === undefined) { return null; }
      return torrents[node.__index] || null;
    }

    return view;
  });

  /* Второй экран модуля: файлы одной раздачи (docs/07 §5, «Карточка/Загрузки»). */
  ORC.app.register('torrent-files', function (params) {
    var files = (params && params.files) || [];
    var hash = (params && params.hash) || '';
    var list = null;

    return {
      title: 'Файлы раздачи',
      mount: function (layer) {
        ORC.ui.clear(layer);
        var screen = ORC.ui.el('div', 'screen');
        screen.appendChild(ORC.ui.el('div', 'screen-title', (params && params.title) || hash));
        screen.appendChild(ORC.ui.el('div', 'screen-subtitle',
          'выберите файл для просмотра · BACK — к списку раздач'));
        var box = ORC.ui.el('div', 'list');
        screen.appendChild(box);
        layer.appendChild(screen);

        list = ORC.ui.List(box, {
          id: 'torrent-files',
          window: 14,
          emptyText: 'Видеофайлов в раздаче нет',
          render: function (f) {
            var node = ORC.ui.el('div', '');
            node.appendChild(ORC.ui.el('span', '', f.path || f.name || ('файл ' + f.id)));
            node.appendChild(ORC.ui.el('div', 'item-meta', f.size ? ORC.ui.formatSize(f.size) : 'размер неизвестен'));
            return node;
          },
          onEnter: function (f) { playTorrentFile(hash, f, f.path || f.name); }
        });
        ORC.focus.push(list.group);
        list.setItems(files);
        ORC.focus.focusFirst();
      },
      unmount: function () { ORC.focus.pop(list && list.group ? list.group.id : 'list-torrent-files'); },
      refresh: function () {},
      onKey: function () { return false; }
    };
  });
}());
