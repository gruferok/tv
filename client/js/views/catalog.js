/* views/catalog.js — каталог TMDB (docs/07 §5): сетка постеров 4 в ряд, «Ещё» — следующая страница.
   Серверная часть каталога появляется в Sprint 4, поэтому экран умеет показывать
   честное «ещё не реализовано» вместо пустого экрана. */
(function () {
  var ORC = window.ORC;

  var KINDS = [
    { id: 'movie', label: 'Фильмы' },
    { id: 'tv', label: 'Сериалы' }
  ];
  var PER_ROW = 4;

  ORC.app.register('catalog', function (params) {
    var kindIndex = 0;
    var page = 1;
    var items = [];
    var nodes = [];
    var group = null;
    var container = null;
    var note = '';
    /* alive: отложенный ответ каталога не перерисовывает слой после ухода
       (ревью: гонка монтирования, харнесс tools/test-view-lifecycle.js). */
    var alive = false;
    var loadGen = 0;

    function kind() { return KINDS[kindIndex]; }

    function render(layer) {
      ORC.ui.clear(layer);
      var screen = ORC.ui.el('div', 'screen');
      screen.appendChild(ORC.ui.el('div', 'screen-title', 'Каталог · ' + kind().label));
      screen.appendChild(ORC.ui.el('div', 'screen-subtitle',
        'страница ' + page + ' · ←→ листание, A — сменить раздел, TOOLS/list — обновить' + (note ? ' · ' + note : '')));

      var box = ORC.ui.el('div', 'catalog-box');
      screen.appendChild(box);
      layer.appendChild(screen);
      container = box;
      paint();
    }

    function paint(focusIdx) {
      if (!container) { return; }
      ORC.ui.clear(container);
      nodes = [];
      if (!items.length) {
        container.appendChild(ORC.ui.el('div', 'screen-subtitle', note || 'Здесь пока пусто'));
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
          var card = ORC.ui.poster(item.poster || '', item.title || '', item.rating ? String(item.rating) : '');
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
          if (node.__more) { load(page + 1); return; }
          ORC.app.go('card', { id: node.__item.id });
        }
      };
      ORC.focus.push(group);
      if (focusIdx && focusIdx > 0 && focusIdx < nodes.length) {
        ORC.focus.focusNode(nodes[focusIdx]);
      } else {
        ORC.focus.focusFirst();
      }
    }

    function load(nextPage) {
      page = nextPage || 1;
      var prevCount = page > 1 ? items.length : 0;
      var gen = ++loadGen;
      ORC.ui.spinner(true);
      return ORC.api.catalog(kind().id, page).then(function (res) {
        ORC.ui.spinner(false);
        if (!alive || gen !== loadGen) { return; }
        var list = res && res.length !== undefined ? res : (res && res.items) || [];
        items = page > 1 ? items.concat(list) : list;
        note = '';
        paint(prevCount);
      }).catch(function (err) {
        ORC.ui.spinner(false);
        if (!alive || gen !== loadGen) { return; }
        items = [];
        note = 'каталог ещё не наполняется (Sprint 4): ' + ORC.err(err);
        paint();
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
        loadGen += 1;
        ORC.ui.spinner(false);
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
        if (code === C.CH_UP) { if (page > 1) { load(page - 1); } return true; }
        if (code === C.CH_DOWN) { load(page + 1); return true; }
        /* Подсказка на экране обещает «TOOLS — обновить»: держим слово. */
        if (code === C.INFO || code === C.TOOLS) { this.refresh(); return true; }
        return false;
      }
    };
  });
}());
