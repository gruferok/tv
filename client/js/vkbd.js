/* js/vkbd.js — виртуальная клавиатура (docs/07 §13).
   Нужна для поиска, magnet-ссылки, адреса и токена сервера: на ТВ нет
   аппаратной клавиатуры, а физический ввод с ПК доступен только в веб-морде orc. */
(function () {
  var ORC = (window.ORC = window.ORC || {});

  var LAYOUTS = {
    lat: [
      '1234567890',
      'qwertyuiop',
      'asdfghjkl-',
      'zxcvbnm._:/'
    ],
    cyr: [
      '1234567890',
      'йцукенгшщзхъ',
      'фывапролджэ',
      'ячсмитьбю-'
    ]
  };

  var state = {
    value: '',
    layout: 'lat',
    open: false,
    opts: null,
    group: null,
    inputNode: null,
    returnNode: null
  };

  function layerModal() { return document.getElementById('layer-modal'); }

  function render() {
    var layer = layerModal();
    if (!layer) { return; }
    ORC.ui.clear(layer);
    layer.className = '';

    var box = ORC.ui.el('div', 'vkbd');
    if (state.opts.title) { box.appendChild(ORC.ui.el('div', 'modal-title', state.opts.title)); }

    var input = ORC.ui.el('div', 'vkbd-input');
    input.appendChild(document.createTextNode(state.value || (state.opts.placeholder || '')));
    var caret = ORC.ui.el('span', 'vkbd-caret');
    input.appendChild(caret);
    box.appendChild(input);
    state.inputNode = input;

    var rows = LAYOUTS[state.layout];
    var nodes = [];
    var r;
    for (r = 0; r < rows.length; r += 1) {
      var row = ORC.ui.el('div', 'vkbd-row');
      var chars = rows[r].split('');
      var c;
      for (c = 0; c < chars.length; c += 1) {
        var key = ORC.ui.el('div', 'vkbd-key', chars[c]);
        key.__char = chars[c];
        row.appendChild(key);
        nodes.push(key);
      }
      box.appendChild(row);
    }

    /* Служебный ряд: раскладка, пробел, стереть, очистить, отмена, ок. */
    var service = [
      { label: state.layout === 'lat' ? 'АБВ' : 'ABC', kind: 'layout' },
      { label: 'Пробел', kind: 'space', wide: true },
      { label: '←', kind: 'back' },
      { label: 'Очистить', kind: 'clear', wide: true },
      { label: 'Отмена', kind: 'cancel', wide: true },
      { label: 'OK', kind: 'ok', wide: true }
    ];
    var srow = ORC.ui.el('div', 'vkbd-row');
    var i;
    for (i = 0; i < service.length; i += 1) {
      var sbtn = ORC.ui.el('div', 'vkbd-key' + (service[i].wide ? ' wide' : ''), service[i].label);
      sbtn.__service = service[i].kind;
      srow.appendChild(sbtn);
      nodes.push(sbtn);
    }
    box.appendChild(srow);

    layer.appendChild(box);

    state.group = {
      id: 'vkbd',
      nodes: nodes,
      returnNode: state.returnNode,
      trap: true,
      onEnter: function (node) { applyKey(node.__char, node.__service); },
      onKey: function (code) {
        if (code === ORC.keys.CODES.RETURN) { close(true); return true; }
        return false;
      }
    };
    ORC.focus.push(state.group);
    ORC.focus.focusFirst();
  }

  function applyKey(char, service) {
    if (char) {
      state.value += char;
    } else if (service === 'layout') {
      state.layout = state.layout === 'lat' ? 'cyr' : 'lat';
      /* Перерисовка ломает фокус — render() заново собирает сетку и ставит фокус на ту же клавишу. */
      render();
      return;
    } else if (service === 'space') {
      state.value += ' ';
    } else if (service === 'back') {
      state.value = state.value.substring(0, state.value.length - 1);
    } else if (service === 'clear') {
      state.value = '';
    } else if (service === 'cancel') {
      close(false);
      return;
    } else if (service === 'ok') {
      close(true);
      return;
    }
    if (state.inputNode) {
      ORC.ui.clear(state.inputNode);
      state.inputNode.appendChild(document.createTextNode(state.value));
      state.inputNode.appendChild(ORC.ui.el('span', 'vkbd-caret'));
    }
  }

  function close(submit) {
    var opts = state.opts;
    state.open = false;
    ORC.focus.pop('vkbd');
    state.returnNode = null;
    var layer = layerModal();
    if (layer) {
      ORC.ui.clear(layer);
      layer.className = 'hidden';
    }
    if (opts && opts.onClose) { opts.onClose(); }
    if (submit && opts && opts.onSubmit) { opts.onSubmit(state.value); }
  }

  ORC.vkbd = {
    /* open({title, value, placeholder, onSubmit, onClose}) */
    open: function (opts) {
      if (state.open) { return; }
      state.opts = opts || {};
      state.value = opts && opts.value !== undefined ? String(opts.value) : '';
      state.layout = /[А-Яа-я]/.test(state.value) ? 'cyr' : 'lat';
      state.returnNode = ORC.focus.current();
      state.open = true;
      render();
    },

    close: function () { if (state.open) { close(false); } },
    isOpen: function () { return state.open; },
    value: function () { return state.value; },

    /* insert(text) — вставить текст в открытую клавиатуру (команда text из панели,
       docs/08 §12: на ТВ нет аппаратной клавиатуры, печатать с пульта долго). */
    insert: function (text) {
      if (!state.open || !text) { return false; }
      applyKey(String(text).slice(0, 256), null);
      return true;
    },

    /* backspace(n) — стереть n символов (команда text из панели). */
    backspace: function (n) {
      if (!state.open) { return false; }
      var i;
      for (i = 0; i < (Number(n) || 1); i += 1) { applyKey(null, 'back'); }
      return true;
    }
  };
}());
