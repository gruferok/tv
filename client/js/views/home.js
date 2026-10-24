/* views/home.js — главный экран: секции из GET /api/v1/home (docs/07 §5).
   Пока серверные секции каталога не готовы (Sprint 4), экран собирается из того,
   что уже есть: «Продолжить» (/continue), «Раздачи» (/torrents), «Файлы» (/files).
   Активная секция — своя группа фокуса; ↑/↓ переключают секции, ←/→ — внутри. */
(function () {
  var ORC = window.ORC;

  var GROUP = 'home-sec';

  function posterItem(item) {
    var node = ORC.ui.poster(
      item.poster || '',
      item.title || item.name || '',
      item.badge || '',
      item.progress ? Math.round(item.progress * 100) : 0
    );
    return node;
  }

  function buildSectionsFromHome(res) {
    var sections = [];
    var list = (res && res.sections) || [];
    var i;
    var j;
    for (i = 0; i < list.length; i += 1) {
      var items = [];
      var src = list[i].items || [];
      for (j = 0; j < src.length; j += 1) {
        items.push({
          kind: 'media',
          id: src[j].id,
          title: src[j].title,
          poster: src[j].poster,
          badge: src[j].year ? String(src[j].year) : '',
          progress: src[j].progress || 0
        });
      }
      sections.push({ id: list[i].id, title: list[i].title, items: items });
    }
    return sections;
  }

  function buildFallbackSections(results) {
    var sections = [];
    var cont = results.continueWatching || [];
    var items = [];
    var i;
    for (i = 0; i < cont.length; i += 1) {
      items.push({
        kind: cont[i].sourceId && String(cont[i].sourceId).indexOf('f_') === 0 ? 'file' : 'media',
        id: cont[i].sourceId || cont[i].mediaItemId,
        mediaId: cont[i].mediaItemId,
        title: cont[i].title || 'Без названия',
        poster: cont[i].poster || '',
        progress: cont[i].progress || 0,
        positionSec: cont[i].positionSec || 0,
        badge: cont[i].positionSec ? ORC.ui.formatTime(cont[i].positionSec) : ''
      });
    }
    if (items.length) { sections.push({ id: 'continue', title: 'Продолжить', items: items }); }

    var torr = results.torrents || [];
    items = [];
    for (i = 0; i < torr.length; i += 1) {
      items.push({
        kind: 'torrent',
        hash: torr[i].hash,
        title: torr[i].title || torr[i].hash,
        poster: '',
        progress: torr[i].progress || 0,
        badge: Math.round((torr[i].progress || 0) * 100) + ' %'
      });
    }
    if (items.length) { sections.push({ id: 'torrents_new', title: 'Новые раздачи', items: items }); }

    var files = (results.files && results.files.entries) || [];
    items = [];
    for (i = 0; i < files.length && items.length < 20; i += 1) {
      if (files[i].type !== 'file' || !files[i].media) { continue; }
      items.push({
        kind: 'file',
        id: files[i].id,
        title: files[i].name,
        poster: '',
        badge: files[i].size ? ORC.ui.formatSize(files[i].size) : ''
      });
    }
    if (items.length) { sections.push({ id: 'files_recent', title: 'Файлы на ПК', items: items }); }

    return sections;
  }

  ORC.app.register('home', function () {
    var sections = [];
    var active = 0;
    var carousels = [];
    var loading = false;
    /* alive: экран на вершине стека. Отложенный ответ API, пришедший после
       ухода с экрана, не имеет права перерисовать слой — иначе поверх нового
       экрана возникает старый (ревью: гонка монтирования, харнесс
       tools/test-view-lifecycle.js). */
    var alive = false;

    function pushSection(index) {
      if (sections.length) {
        if (index < 0) { index = 0; }
        if (index > sections.length - 1) { index = sections.length - 1; }
        active = index;
      }
      var car = sections.length ? carousels[active] : null;
      /* Группа фокуса нужна всегда — даже когда секций нет: иначе стрелки и OK
         на пустой «Главной» некуда направить, а пульт выглядит неработающим. */
      ORC.focus.pop(GROUP);
      ORC.focus.push({
        id: GROUP,
        nodes: car ? car.nodes : [],
        onEnter: function (node) {
          if (!car) { return; }
          open(car.items[node.__index]);
        }
      });
      ORC.focus.focusFirst();
    }

    function open(item) {
      if (!item) { return; }
      if (item.kind === 'file') {
        ORC.playback.start({ type: 'file', id: item.id }, { title: item.title, startPositionSec: item.positionSec || 0 });
        return;
      }
      if (item.kind === 'torrent') {
        ORC.app.go('downloads', { hash: item.hash });
        return;
      }
      if (item.kind === 'media' && item.mediaId) {
        ORC.app.go('card', { id: item.mediaId });
        return;
      }
      ORC.ui.toast('Для этого элемента источник появится после Sprint 4 (каталог TMDB)', 'warn');
    }

    function render(layer) {
      ORC.ui.clear(layer);
      var screen = ORC.ui.el('div', 'screen');
      screen.appendChild(ORC.ui.el('div', 'screen-title', 'Главная'));

      carousels = [];
      var i;
      for (i = 0; i < sections.length; i += 1) {
        var head = ORC.ui.el('div', 'screen-subtitle', sections[i].title);
        screen.appendChild(head);
        var box = ORC.ui.el('div', 'carousel');
        screen.appendChild(box);
        var car = ORC.ui.Carousel(box, {
          id: 'home-' + sections[i].id,
          visible: 6,
          render: function (item) { return posterItem(item); },
          onEnter: function (item) { open(item); }
        });
        car.setItems(sections[i].items);
        carousels.push(car);
      }

      if (!sections.length) {
        screen.appendChild(ORC.ui.el('div', 'screen-subtitle',
          'Пока пусто: нет раздач, файлов и истории. Откройте «Загрузки», чтобы добавить торрент.'));
      }
      layer.appendChild(screen);
    }

    function load(layer) {
      loading = true;
      ORC.ui.spinner(true);
      return ORC.api.home().then(function (res) {
        if (!alive) { return []; }
        sections = buildSectionsFromHome(res);
        if (!sections.length) { return loadFallback(); }
        return sections;
      }).catch(function () {
        /* Каталог (Sprint 4) ещё не готов — собираем главную из доступных ручек. */
        if (!alive) { return []; }
        return loadFallback();
      }).then(function (list) {
        loading = false;
        ORC.ui.spinner(false);
        if (!alive) { return; }
        sections = list || [];
        render(layer);
        pushSection(0);
      });
    }

    function loadFallback() {
      var jobs = [
        ORC.api.continueWatching().catch(function () { return { items: [] }; }),
        ORC.api.torrents().catch(function () { return []; }),
        ORC.api.files('').catch(function () { return { entries: [] }; })
      ];
      return Promise.all(jobs).then(function (res) {
        return buildFallbackSections({
          continueWatching: (res[0] && res[0].items) || [],
          torrents: res[1] || [],
          files: res[2] || {}
        });
      });
    }

    return {
      title: 'Главная',
      mount: function (layer) {
        alive = true;
        render(layer);
        load(layer);
      },
      unmount: function () {
        alive = false;
        ORC.focus.pop(GROUP);
      },
      refresh: function () {
        load(document.getElementById('layer-view'));
      },
      onKey: function (code) {
        var C = ORC.keys.CODES;
        if (code === C.UP) { pushSection(active - 1); return true; }
        if (code === C.DOWN) { pushSection(active + 1); return true; }
        if (code === C.INFO || code === C.TOOLS) { this.refresh(); return true; }
        return false;
      }
    };
  });
}());
