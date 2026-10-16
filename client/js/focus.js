/* js/focus.js — фокус-менеджер (docs/07 §4).
   Одна активная группа; перемещение — по геометрии элементов (getBoundingClientRect),
   а не по DOM-порядку: карусели и списки рендерят окно, и порядок узлов в DOM
   не совпадает с визуальным. Группы складываются в стек: экран → модальное окно. */
(function () {
  var ORC = (window.ORC = window.ORC || {});

  var stack = [];
  var current = null;

  function groupTop() {
    return stack.length ? stack[stack.length - 1] : null;
  }

  function nodesOf(group) {
    if (!group || !group.nodes) { return []; }
    var out = [];
    var i;
    for (i = 0; i < group.nodes.length; i += 1) {
      var n = group.nodes[i];
      if (n && n.parentNode && n.offsetParent !== null) { out.push(n); }
    }
    return out;
  }

  function rect(node) {
    return node.getBoundingClientRect();
  }

  function distance(dir, from, to) {
    var dx = (to.left + to.width / 2) - (from.left + from.width / 2);
    var dy = (to.top + to.height / 2) - (from.top + from.height / 2);
    var primary;
    var secondary;
    if (dir === 'left' || dir === 'right') {
      primary = Math.abs(dx);
      secondary = Math.abs(dy);
      if ((dir === 'right' && dx <= 4) || (dir === 'left' && dx >= -4)) { return -1; }
    } else {
      primary = Math.abs(dy);
      secondary = Math.abs(dx);
      if ((dir === 'down' && dy <= 4) || (dir === 'up' && dy >= -4)) { return -1; }
    }
    /* 1 пиксель по «неправильной» оси штрафуется сильнее, чем по правильной:
       так стрелка «вниз» в карусели переходит на следующую строку, а не в соседа. */
    return primary + secondary * 2.5;
  }

  function paint(node, on) {
    if (!node) { return; }
    var cls = node.className || '';
    if (on) {
      if (cls.indexOf('focused') < 0) { node.className = cls ? cls + ' focused' : 'focused'; }
    } else {
      node.className = cls.replace(/\s*focused\b/, '');
    }
  }

  function clearFocus() {
    if (current) { paint(current, false); }
    current = null;
  }

  function findBest(group, dir) {
    var list = nodesOf(group);
    var best = null;
    var bestScore = -1;
    var i;
    for (i = 0; i < list.length; i += 1) {
      var node = list[i];
      if (node === current) { continue; }
      var score = distance(dir, rect(current), rect(node));
      if (score < 0) { continue; }
      if (best === null || score < bestScore) { best = node; bestScore = score; }
    }
    return best;
  }

  function firstNode(group) {
    var list = nodesOf(group);
    return list.length ? list[0] : null;
  }

  var focus = {
    /* push(group) — группа становится активной. group: {id, nodes, onEnter, onKey, onMove, onFocus, trap} */
    push: function (group) {
      if (stack.length) {
        var top = stack[stack.length - 1];
        if (top && top.id === group.id) { stack[stack.length - 1] = group; return group; }
      }
      stack.push(group);
      if (group.nodes && group.nodes.length) { focus.focusNode(group.nodes[0]); }
      return group;
    },

    /* pop(id) — снять группу; фокус возвращается в предыдущую. */
    pop: function (id) {
      var i;
      for (i = stack.length - 1; i >= 0; i -= 1) {
        if (!id || stack[i].id === id) {
          var removed = stack.splice(i, 1)[0];
          clearFocus();
          var top = groupTop();
          if (top && top.nodes && top.nodes.length) {
            /* возвращаем фокус туда, где он был (иначе — на первый элемент) */
            var back = removed && removed.returnNode && removed.returnNode.parentNode
              ? removed.returnNode
              : top.nodes[0];
            focus.focusNode(back);
          }
          return true;
        }
      }
      return false;
    },

    popTo: function (id) {
      while (stack.length > 1 && groupTop().id !== id) { stack.pop(); }
      clearFocus();
      var top = groupTop();
      if (top && top.nodes && top.nodes.length) { focus.focusNode(top.nodes[0]); }
    },

    /* setNodes(id, nodes) — список группы обновился (перерисовалось окно списка/карусели). */
    setNodes: function (id, nodes) {
      var i;
      for (i = 0; i < stack.length; i += 1) {
        if (stack[i].id === id) {
          stack[i].nodes = nodes || [];
          if (current && current.__index !== undefined && !current.parentNode) { clearFocus(); }
          var top = groupTop();
          if (top && top.id === id && !current) {
            var first = firstNode(stack[i]);
            if (first) { focus.focusNode(first); }
          }
          return;
        }
      }
    },

    current: function () { return current; },
    currentGroup: function () { return groupTop(); },

    focusNode: function (node) {
      if (!node) { return; }
      if (current === node) { return; }
      var group = groupTop();
      paint(current, false);
      current = node;
      paint(node, true);
      /* Узел может прийти из окна виртуального списка, которого нет в nodesOf(group):
         это нормально — группу обновит setNodes(), когда список перерисуется. */
      if (group && group.onFocus) { group.onFocus(node); }
    },

    /* focusFirst() — первый доступный элемент активной группы. */
    focusFirst: function () {
      var group = groupTop();
      var first = firstNode(group);
      if (first) { focus.focusNode(first); }
      return first;
    },

    /* move(dir) — сдвинуть фокус: 'left' | 'right' | 'up' | 'down'.
       Если группа умеет обрабатывать перемещение сама (виртуальный список),
       сначала спрашиваем её. */
    move: function (dir) {
      var group = groupTop();
      if (!group) { return false; }
      if (group.onMove) { group.onMove(dir); }   /* группа может подтянуть окно списка к фокусу */
      if (!current) { return focus.focusFirst() !== null; }
      var next = findBest(group, dir);
      if (!next) {
        if (group.trap) { return false; }
        if (group.onEdge) { return group.onEdge(dir) === true; }
        return false;
      }
      focus.focusNode(next);
      if (group.onMove) { group.onMove(dir); }
      return true;
    },

    /* activate() — нажатие OK. Сначала группа может перехватить (onKey/ENTER). */
    activate: function (ev) {
      var group = groupTop();
      if (!group || !current) { return false; }
      if (group.onKey && group.onKey(ORC.keys.CODES.ENTER, current, ev) === true) { return true; }
      if (group.onEnter) { group.onEnter(current); return true; }
      return false;
    },

    /* key(code, ev) — общая точка входа для экранов: стрелки/OK. */
    key: function (code, ev) {
      var C = ORC.keys.CODES;
      if (code === C.LEFT) { return focus.move('left'); }
      if (code === C.RIGHT) { return focus.move('right'); }
      if (code === C.UP) { return focus.move('up'); }
      if (code === C.DOWN) { return focus.move('down'); }
      if (code === C.ENTER) { return focus.activate(ev); }
      var group = groupTop();
      if (group && group.onKey && group.onKey(code, current, ev) === true) { return true; }
      return false;
    },

    paint: paint,
    clear: clearFocus,
    stackSize: function () { return stack.length; }
  };

  ORC.focus = focus;
}());
