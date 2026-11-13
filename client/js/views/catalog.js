/* views/catalog.js — каталог (docs/07 §5): категории Фильмы/Сериалы, фильтр жанра,
   сетка постеров 4 в ряд, «Ещё» и CH+/CH- для пагинации. */
(function () {
  var ORC = window.ORC;

  var KINDS = [
    { id: 'movie', label: 'Фильмы' },
    { id: 'tv', label: 'Сериалы' }
  ];
  var GENRES = [
    { id: '', label: 'все жанры' },
    { id: 'фантастика', label: 'фантастика' },
    { id: 'боевик', label: 'боевик' },
    { id: 'драма', label: 'драма' },
    { id: 'комедия', label: 'комедия' },
    { id: 'триллер', label: 'триллер' }
  ];
  var PER_ROW = 4;

  ORC.app.register('catalog', function (params) {
    var kindIndex = (params && params.kind === 'tv') ? 1 : 0;
    var genreIndex = 0;
    var page = 1;
    var items = [];
    var nodes = [];
    var group = null;
    var container = null;
    var note = '';
    /* alive: отложенный ответ каталога не перерисовывает слой после ухода
       (ревью: гонка монтирования, харнесс tools/test-view-lifecycle.js). */
    var alive = false;

    function kind() { return KINDS[kindIndex]; }
    function genre() { return GENRES[genreIndex]; }

    function posterUrl(p) {
      if (!p) { return ''; }
      return (ORC.api && ORC.api.art) ? ORC.api.art(p) : p;
    }

    function render(layer) {
      ORC.ui.clear(layer);
      var screen = ORC.ui.el('div', 'screen');
      screen.appendChild(ORC.ui.el('div', 'screen-title', 'Каталог · ' + kind().label + ' · ' + genre().label));
      screen.appendChild(ORC.ui.el('div', 'screen-subtitle',
        'стр. ' + page + ' · КРАСНАЯ раздел · ЖЁЛТАЯ жанр · ЗЕЛЁНАЯ поиск · CH+/CH− листание · INFO обновить' +
        (note ? ' · ' + note : '')));

      var box = ORC.ui.el('div', 'catalog-box');
      screen.appendChild(box);
      layer.appendChild(screen);
      container = box;
      paint();
    }

    function paint() {
      if (!container) { return; }
      ORC.ui.clear(container);
      nodes = [];
      if (!items.length) {
        container.appendChild(ORC.ui.el('div', 'screen-subtitle',
          note || 'В этом разделе пока пусто: просканируйте папки с фильмами или укажите catalog.tmdbKey'));
        group = { id: 'catalog-grid', nodes: nodes, onEnter: function () {} };
        ORC.focus.push(group);
        return;
      }
      var i;
      for (i = 0; i < items.length; i += PER_ROW) {
        var row = ORC.ui.el('div', 'row');
        var j;
        for (j = i; j < i + PER_ROW && j < items.length; j += 1) {
          var item = items[j];
          var badge = item.rating ? String(item.rating) : (item.year ? String(item.year) : '');
          var card = ORC.ui.poster(posterUrl(item.poster), item.title || '', badge);
          card.__item = item;
          row.appendChild(card);
          nodes.push(card);
        }
        container.appendChild(row);
      }
      var more = ORC.ui.el('div', 'pbtn', 'Ещё');
      more.__more = true;
      container.appendChild(more);
      nodes.push(more);

      group = {
        id: 'catalog-grid',
        nodes: nodes,
        onEnter: function (node) {
          if (!node) { return; }
          if (node.__more) { load(page + 1); return; }
          if (node.__item) { ORC.app.go('card', { id: node.__item.id }); }
        }
      };
      ORC.focus.push(group);
      ORC.focus.focusFirst();
    }

    function load(nextPage) {
      page = nextPage || 1;
      ORC.ui.spinner(true);
      return ORC.api.catalog(kind().id, page, genre().id).then(function (res) {
        ORC.ui.spinner(false);
        if (!alive) { return; }
        var list = res && res.length !== undefined ? res : (res && res.items) || [];
        items = page > 1 ? items.concat(list) : list;
        note = (res && res.warning) ? res.warning : '';
        render(document.getElementById('layer-view'));
      }).catch(function (err) {
        ORC.ui.spinner(false);
        if (!alive) { return; }
        items = [];
        note = 'не удалось загрузить каталог: ' + ORC.err(err);
        render(document.getElementById('layer-view'));
      });
    }

    return {
      title: 'Каталог',
      mount: function (layer) {
        alive = true;
        render(layer);
        load(1);
      },
      unmount: function () {
        alive = false;
        ORC.focus.pop('catalog-grid');
      },
      refresh: function () { return load(page); },
      onKey: function (code) {
        var C = ORC.keys.CODES;
        if (code === C.RED) {
          kindIndex = (kindIndex + 1) % KINDS.length;
          items = [];
          render(document.getElementById('layer-view'));
          load(1);
          return true;
        }
        if (code === C.YELLOW) {
          genreIndex = (genreIndex + 1) % GENRES.length;
          items = [];
          render(document.getElementById('layer-view'));
          load(1);
          return true;
        }
        if (code === C.GREEN) {
          ORC.app.go('search');
          return true;
        }
        if (code === C.CH_UP) { if (page > 1) { items = []; load(page - 1); } return true; }
        if (code === C.CH_DOWN) { load(page + 1); return true; }
        if (code === C.INFO || code === C.TOOLS) { this.refresh(); return true; }
        return false;
      }
    };
  });
}());
