/* js/ui.js — примитивы интерфейса: элементы, тосты, модальные окна, спиннер,
   форматирование значений, вертикальный список и горизонтальная карусель.
   Всё — DOM на лету, без фреймворков и без больших строк HTML (docs/07 §1, §10). */
(function () {
  var ORC = (window.ORC = window.ORC || {});

  var ACTIVE_TOASTS = [];

  /* Оценка одного постера для учёта кэша: сервер ресайзит под ТВ (docs/06 §3, catalog.posterQuality),
     в среднем это ~60 КБ на картинку. Точный размер WebView не сообщает. */
  var POSTER_BYTES = 60 * 1024;
  var posterWarned = false;

  function el(tag, className, textValue) {
    var node = document.createElement(tag);
    if (className) { node.className = className; }
    if (textValue !== undefined && textValue !== null) {
      node.appendChild(document.createTextNode(String(textValue)));
    }
    return node;
  }

  function clear(node) {
    while (node && node.firstChild) { node.removeChild(node.firstChild); }
  }

  function pad2(n) { return n < 10 ? '0' + n : '' + n; }

  function formatTime(sec) {
    var s = Math.max(0, Math.floor(sec || 0));
    var h = Math.floor(s / 3600);
    var m = Math.floor((s % 3600) / 60);
    var ss = s % 60;
    if (h > 0) { return h + ':' + pad2(m) + ':' + pad2(ss); }
    return pad2(m) + ':' + pad2(ss);
  }

  function formatSize(bytes) {
    var b = Number(bytes) || 0;
    if (b >= 1024 * 1024 * 1024) { return (b / (1024 * 1024 * 1024)).toFixed(2) + ' ГБ'; }
    if (b >= 1024 * 1024) { return (b / (1024 * 1024)).toFixed(1) + ' МБ'; }
    if (b >= 1024) { return Math.round(b / 1024) + ' КБ'; }
    return Math.round(b) + ' Б';
  }

  function formatSpeed(bytesPerSec) {
    var v = Number(bytesPerSec) || 0;
    if (v <= 0) { return '0 КБ/с'; }
    return formatSize(v) + '/с';
  }

  function formatPercent(part, total) {
    if (!total) { return '0 %'; }
    var p = Math.round((Number(part) / Number(total)) * 100);
    if (p > 100) { p = 100; }
    if (p < 0) { p = 0; }
    return p + ' %';
  }

  function plural(n, one, few, many) {
    var v = Math.abs(Number(n) || 0) % 100;
    var v10 = v % 10;
    if (v > 10 && v < 20) { return many; }
    if (v10 === 1) { return one; }
    if (v10 >= 2 && v10 <= 4) { return few; }
    return many;
  }

  function pickStatusClass(state) {
    if (state === 'ok') { return 'status-ok'; }
    if (state === 'degraded') { return 'status-degraded'; }
    return 'status-down';
  }

  var ui = {
    el: el,
    clear: clear,
    text: function (node, value) { clear(node); node.appendChild(document.createTextNode(String(value))); },
    formatTime: formatTime,
    formatSize: formatSize,
    formatSpeed: formatSpeed,
    formatPercent: formatPercent,
    plural: plural,
    statusClass: pickStatusClass,

    /* spinner(show) — индикатор загрузки по центру. */
    spinner: function (show) {
      var node = document.getElementById('spinner');
      if (!node) { return; }
      node.className = show ? '' : 'hidden';
    },

    /* toast(message, kind, ms) — всплывающее сообщение справа сверху.
       kind: 'info' | 'warn' | 'error'. */
    toast: function (message, kind, ms) {
      var area = document.getElementById('toast-area');
      if (!area) { return null; }
      var node = el('div', 'toast' + (kind && kind !== 'info' ? ' ' + kind : ''), message);
      area.appendChild(node);
      ACTIVE_TOASTS.push(node);
      if (ACTIVE_TOASTS.length > 3) {
        var oldest = ACTIVE_TOASTS.shift();
        if (oldest && oldest.parentNode) { oldest.parentNode.removeChild(oldest); }
      }
      var life = ms || (kind === 'error' ? 8000 : 4000);
      window.setTimeout(function () {
        var i = ACTIVE_TOASTS.indexOf(node);
        if (i >= 0) { ACTIVE_TOASTS.splice(i, 1); }
        if (node.parentNode) { node.parentNode.removeChild(node); }
      }, life);
      return node;
    },

    /* modal(opts) — модальное окно. opts: {title, text, actions:[{label, primary, onSelect}], onClose}
       Возвращает {close(), focus()}. Кнопки попадают в группу фокуса 'modal'. */
    modal: function (opts) {
      var layer = document.getElementById('layer-modal');
      if (!layer) { return { close: function () {} }; }
      clear(layer);
      layer.className = '';

      var box = el('div', 'modal-box');
      if (opts.title) { box.appendChild(el('div', 'modal-title', opts.title)); }
      if (opts.text) { box.appendChild(el('div', 'modal-text', opts.text)); }

      var actions = el('div', 'modal-actions');
      var nodes = [];
      var actionsList = opts.actions && opts.actions.length
        ? opts.actions
        : [{ label: 'OK', primary: true }];

      function close() {
        ORC.focus.pop('modal');
        clear(layer);
        layer.className = 'hidden';
        if (opts.onClose) { opts.onClose(); }
      }

      var i;
      for (i = 0; i < actionsList.length; i += 1) {
        var act = actionsList[i];
        var btn = el('div', 'pbtn' + (act.primary ? '' : ''), act.label);
        btn.setAttribute('tabindex', '0');
        btn.__action = act;
        actions.appendChild(btn);
        nodes.push(btn);
      }
      box.appendChild(actions);
      layer.appendChild(box);

      var group = {
        id: 'modal',
        nodes: nodes,
        onEnter: function (node) {
          if (!node) { return; }
          var act = node.__action;
          close();
          if (act && act.onSelect) { act.onSelect(); }
        },
        trap: true,
        onFocus: function () {}
      };
      ORC.focus.push(group);
      ORC.focus.focusFirst();
      return { close: close, focus: function () { ORC.focus.focusFirst(); } };
    },

    /* confirm(title, text, onYes) — подтверждение (выход, удаление раздачи, сброс). */
    confirm: function (title, text, onYes, onNo) {
      return ui.modal({
        title: title,
        text: text,
        actions: [
          { label: 'Отмена', onSelect: function () { if (onNo) { onNo(); } } },
          { label: 'Да', primary: true, onSelect: function () { if (onYes) { onYes(); } } }
        ]
      });
    },

    /* progressBar(percent, kind) — элемент полосы прогресса (0..100). */
    progressBar: function (percent, kind) {
      var bar = el('div', 'bar');
      var fill = el('div', 'bar-fill' + (kind ? ' ' + kind : ''));
      var p = Math.max(0, Math.min(100, Number(percent) || 0));
      fill.style.width = p + '%';
      bar.appendChild(fill);
      bar.__fill = fill;
      bar.setValue = function (value) {
        var v = Math.max(0, Math.min(100, Number(value) || 0));
        fill.style.width = v + '%';
      };
      bar.setKind = function (k) {
        fill.className = 'bar-fill' + (k ? ' ' + k : '');
      };
      return bar;
    },

    /* kvTable(rows) — таблица «ключ → значение» для диагностики. */
    kvTable: function (rows) {
      var table = el('div', 'kv-table');
      var i;
      for (i = 0; i < rows.length; i += 1) {
        var row = el('div', 'kv-row');
        row.appendChild(el('div', 'kv-key', rows[i][0]));
        var val = el('div', 'kv-val');
        if (rows[i][2]) { val.className = 'kv-val ' + rows[i][2]; }
        val.appendChild(document.createTextNode(rows[i][1]));
        row.appendChild(val);
        table.appendChild(row);
      }
      return table;
    },

    /* sectionTitle(text) */
    sectionTitle: function (textValue) { return el('div', 'screen-title', textValue); },

    /* poster(name, title, badge, progressPercent) — постер для карусели/сетки.
       name — имя файла в кэше orc (data/posters), art() добавляет адрес сервера.
       Учёт занятого кэша ведёт store (лимит 48 МБ, docs/07 §10): окна списков и каруселей
       выбрасывают узлы за пределами окна, а store помнит, сколько постеров ещё живо. */
    poster: function (name, title, badge, progressPercent) {
      var node = el('div', 'poster');
      var url = ORC.api.art(name);
      if (url) {
        node.style.backgroundImage = 'url(' + url + ')';
        var stat = ORC.store.notePoster(url, POSTER_BYTES);
        if (stat.dropped.length && !posterWarned) {
          posterWarned = true;
          if (window.console && console.warn) {
            console.warn('orc: кэш постеров достиг 48 МБ, выгружено записей: ' + stat.dropped.length);
          }
        }
      }
      if (badge) { node.appendChild(el('div', 'poster-badge', badge)); }
      if (progressPercent) {
        var pr = el('div', 'poster-progress');
        pr.style.width = Math.max(0, Math.min(100, progressPercent)) + '%';
        node.appendChild(pr);
      }
      node.appendChild(el('div', 'poster-caption', title || ''));
      return node;
    },

    /* ---- списки ---- */

    /* List(container, opts) — вертикальный список с окном рендера.
       opts: {id, window, render(item, index) -> element, onEnter(item, index), onKey(code, item, index)}
       Возвращает {setItems, setEmpty, group, items, focusIndex, refresh, index()}.
       В DOM живёт только окно (по умолчанию 24 строки) — RAM ТВ ~1.5 ГБ (docs/07 §10). */
    List: function (container, opts) {
      var list = {
        items: [],
        top: 0,
        nodes: [],
        nodeByIndex: {},
        group: null
      };
      var windowSize = opts.window || 24;
      var emptyNode = null;

      function renderEmpty() {
        clear(container);
        var box = el('div', 'list-item', opts.emptyText || 'Пусто');
        box.style.opacity = '0.6';
        container.appendChild(box);
        list.nodes = [];
        list.nodeByIndex = {};
        if (list.group) {
          /* группа хранит узлы у себя: экран может вызвать setItems() до push()
             (порядок вызовов в экранах бывает разный), и фокус всё равно найдёт
             первый элемент. */
          list.group.nodes = [];
          ORC.focus.setNodes('list-' + opts.id, []);
        }
        emptyNode = box;
      }

      function renderWindow(keepFocusIndex) {
        var i;
        clear(container);
        list.nodes = [];
        list.nodeByIndex = {};
        var end = Math.min(list.items.length, list.top + windowSize);
        for (i = list.top; i < end; i += 1) {
          var node = opts.render(list.items[i], i);
          node.className = 'list-item' + (node.className ? ' ' + node.className : '');
          node.__index = i;
          /* Сколько всего элементов: панель показывает «N из M» из зеркала ТВ. */
          node.__total = list.items.length;
          container.appendChild(node);
          list.nodes.push(node);
          list.nodeByIndex[i] = node;
        }
        if (list.group) {
          list.group.nodes = list.nodes;
          ORC.focus.setNodes('list-' + opts.id, list.nodes);
        }
        if (keepFocusIndex !== undefined && list.nodeByIndex[keepFocusIndex]) {
          ORC.focus.focusNode(list.nodeByIndex[keepFocusIndex]);
        }
      }

      function ensureVisible(index) {
        if (index < list.top) {
          list.top = index;
          renderWindow(index);
        } else if (index >= list.top + windowSize) {
          list.top = Math.max(0, index - windowSize + 1);
          renderWindow(index);
        }
      }

      list.group = {
        id: 'list-' + opts.id,
        nodes: [],
        onEnter: function (node) {
          if (!opts.onEnter || !node) { return; }
          var idx = node.__index;
          if (typeof idx !== 'number' || idx < 0 || idx >= list.items.length) { return; }
          opts.onEnter(list.items[idx], idx);
        },
        onKey: function (code, node, ev) {
          if (!opts.onKey || !node) { return false; }
          var idx = node.__index;
          if (typeof idx !== 'number' || idx < 0 || idx >= list.items.length) { return false; }
          return opts.onKey(code, list.items[idx], idx, ev) === true;
        },
        onMove: function (dir) {
          /* После смены строки подтягиваем окно к текущему фокусу. */
          var node = ORC.focus.current();
          if (!node) { return dir; }
          var idx = node.__index;
          if (typeof idx !== 'number' || idx < 0 || idx >= list.items.length) { return dir; }
          ensureVisible(idx);
          return dir;
        }
      };

      /* setItems(items) — заменить данные, сохранив позицию выбора.
         Раньше здесь стоял list.top = 0 и перерисовка без индекса: автообновление
         («Загрузки» раз в 3 с, «Сеть») каждый раз возвращало фокус на первую
         строку, и листать список было невозможно (ревью 10, п.4.1).
         opts.keepFocus === false — осознанный сброс (смена набора, фильтр). */
      list.setItems = function (items, opts) {
        var keepFocus = !(opts && opts.keepFocus === false);
        /* Позицию сохраняем только если фокус действительно в этом списке:
           иначе setItems() в фоне перетянул бы фокус из бокового меню. */
        if (keepFocus && list.group && ORC.focus.currentGroup() !== list.group) { keepFocus = false; }
        var prev = keepFocus ? list.index() : -1;
        list.items = items || [];
        if (!list.items.length) {
          list.top = 0;
          renderEmpty();
          return;
        }
        if (prev >= list.items.length) { prev = list.items.length - 1; }
        if (prev < 0) {
          list.top = 0;
          renderWindow();
          return;
        }
        if (prev < list.top || prev >= list.top + windowSize) {
          list.top = Math.max(0, Math.min(prev, list.items.length - windowSize));
        }
        renderWindow(prev);
      };

      list.setEmpty = function (message) {
        opts.emptyText = message;
        renderEmpty();
      };

      list.refresh = function () { renderWindow(); };

      list.focusIndex = function (index) {
        ensureVisible(index);
        if (list.nodeByIndex[index]) { ORC.focus.focusNode(list.nodeByIndex[index]); }
      };

      list.index = function () {
        var node = ORC.focus.current();
        if (!node || typeof node.__index !== 'number') { return -1; }
        return (node.__index >= 0 && node.__index < list.items.length) ? node.__index : -1;
      };

      return list;
    },

    /* Carousel(container, opts) — горизонтальная карусель постеров.
       opts: {id, visible, render(item, index) -> element, onEnter(item, index)} */
    Carousel: function (container, opts) {
      var car = { items: [], offset: 0, nodes: [], itemWidth: 220 };
      var visible = opts.visible || 6;

      var track = el('div', 'carousel-track');
      container.appendChild(track);

      function render() {
        var i;
        clear(track);
        car.nodes = [];
        var end = Math.min(car.items.length, car.offset + visible + 1);
        for (i = car.offset; i < end; i += 1) {
          var node = opts.render(car.items[i], i);
          node.__index = i;
          node.__total = car.items.length;
          if (i === 0) { car.itemWidth = node.offsetWidth || 220; }
          track.appendChild(node);
          car.nodes.push(node);
        }
        track.style.webkitTransform = 'translateX(' + (-car.offset * car.itemWidth) + 'px)';
        track.style.transform = 'translateX(' + (-car.offset * car.itemWidth) + 'px)';
        if (car.group) { ORC.focus.setNodes('car-' + opts.id, car.nodes); }
      }

      car.group = {
        id: 'car-' + opts.id,
        nodes: [],
        onEnter: function (node) {
          if (!opts.onEnter || !node) { return; }
          var idx = node.__index;
          if (typeof idx !== 'number' || idx < 0 || idx >= car.items.length) { return; }
          opts.onEnter(car.items[idx], idx);
        },
        onKey: function (code, node, ev) {
          if (!opts.onKey || !node) { return false; }
          var idx = node.__index;
          if (typeof idx !== 'number' || idx < 0 || idx >= car.items.length) { return false; }
          return opts.onKey(code, car.items[idx], idx, ev) === true;
        },
        onMove: function () {
          var node = ORC.focus.current();
          if (!node) { return; }
          var idx = node.__index;
          if (typeof idx !== 'number' || idx < 0 || idx >= car.items.length) { return; }
          if (idx < car.offset) { car.offset = idx; render(); }
          else if (idx > car.offset + visible) { car.offset = idx - visible; render(); }
        }
      };

      car.setItems = function (items) {
        car.items = items || [];
        car.offset = 0;
        render();
      };

      car.width = function () { return car.itemWidth; };
      car.reRender = render;
      return car;
    }
  };

  ORC.ui = ui;
}());
