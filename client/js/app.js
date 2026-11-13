/* js/app.js — старт приложения, роутер, боковое меню, глобальные ошибки (docs/07 §4).
   Экраны регистрируются фабрикой: {title, mount(ctx), unmount(), onKey(code, ev), refresh()}.
   Стек экранов даёт кнопку Back: наверх по стеку, из корня — выход с подтверждением. */
(function () {
  var ORC = (window.ORC = window.ORC || {});

  var views = {};
  var stack = [];
  var booted = false;

  function viewLayer() { return document.getElementById('layer-view'); }
  function menuLayer() { return document.getElementById('layer-menu'); }

  function current() {
    return stack.length ? stack[stack.length - 1] : null;
  }

  /* fatal(err) — последний рубеж: если старт приложения сломался, на экране должно
     быть сообщение, а не чёрный кадр. Ошибка видна и на ТВ, и в панели (тост). */
  function fatal(err) {
    var message = err && err.message ? err.message : String(err);
    if (window.console && console.error) { console.error('orc boot: ' + message); }
    /* Сторож запуска покажет причину на экране запуска: у ТВ нет консоли,
       а чёрный кадр — это всегда «непонятно, что случилось» (docs/07 §2.1). */
    if (ORC.boot && ORC.boot.fail) {
      ORC.boot.fail(err, 'boot');
      return;
    }
    var layer = viewLayer();
    if (layer) {
      ORC.ui.clear(layer);
      var screen = ORC.ui.el('div', 'screen');
      screen.appendChild(ORC.ui.el('div', 'screen-title', 'orc TV не запустился'));
      screen.appendChild(ORC.ui.el('div', 'screen-subtitle',
        'Приложение загрузилось не полностью. Нажмите RETURN, чтобы попробовать снова.'));
      screen.appendChild(ORC.ui.el('div', 'list-item', message));
      layer.appendChild(screen);
    }
    if (ORC.keys && ORC.keys.once) {
      ORC.keys.once(function () { window.location.reload(); return true; });
    }
  }

  /* onKey(code, ev) — единственный обработчик клавиш приложения: и пульт (keys.js),
     и команды из панели (tvlink.js → ORC.app.key) проходят ровно этот путь. */
  function onKey(code, ev) {
    var top = current();

    if (code === ORC.keys.CODES.MENU) {
      ORC.app.toggleMenu();
      return true;
    }
    if (ORC.vkbd.isOpen()) {
      /* Клавиатура — модальная: стрелки и OK обрабатывает её группа фокуса. */
      return ORC.focus.key(code, ev);
    }
    if (code === ORC.keys.CODES.RETURN) {
      if (menuLayer() && menuLayer().className.indexOf('hidden') < 0) { ORC.app.toggleMenu(false); return true; }
      return ORC.app.back();
    }
    if (code === ORC.keys.CODES.EXIT) { ORC.app.exit(); return true; }
    if (code === ORC.keys.CODES.INFO && top && top.instance && top.instance.onKey) {
      if (top.instance.onKey(code, ev) === true) { return true; }
    }
    if (ORC.focus.key(code, ev)) { return true; }
    if (top && top.instance && top.instance.onKey) { return top.instance.onKey(code, ev) === true; }
    return false;
  }

  /* boot() — старт приложения. Идемпотентен: его зовут и loader.js (когда все
     модули загружены), и DOMContentLoaded, и он же может прийти от обоих. */
  function boot() {
    if (booted) { return; }
    booted = true;

    /* Глобальные ошибки — до любого кода интерфейса, иначе падение на старте
       остаётся без сообщения (чёрный экран вместо объяснения). */
    /* Ранний перехватчик уже поставил js/boot-guard.js и до первого экрана
       показывает ошибку на экране запуска. После старта ошибки идут в UI-тост. */
    window.onerror = function (message, source, line) {
      if (ORC.boot && !ORC.boot.ready()) {
        ORC.boot.fail({ message: message, source: source, line: line }, 'window');
        return false;
      }
      if (ORC.app && ORC.app.onUiError) {
        ORC.app.onUiError({ message: message, source: source, line: line }, 'window');
      }
      return false;
    };

    try {
      ORC.theme.applyFromSettings(ORC.store.settings());
      ORC.keys.init();
      ORC.keys.on(onKey);

      if (!ORC.store.isConfigured()) {
        ORC.ui.toast('Укажите адрес сервера orc (Настройки → Сервер)', 'warn', 8000);
        ORC.app.go('settings');
        if (ORC.boot && ORC.boot.done) { ORC.boot.done(); }
        return;
      }
      ORC.store.loadClientVersion();
      var last = ORC.store.lastView();
      ORC.app.go(views[last] && last !== 'player' ? last : 'home');
      /* Канал «панель ↔ приложение» (docs/12 §5): команды с ПК + зеркало состояния. */
      ORC.tvlink.start();
      /* Первый экран нарисован — экран запуска убираем (если он есть). */
      if (ORC.boot && ORC.boot.done) {
        ORC.boot.done();
      } else {
        /* Сторож не загрузился (битый пакет): статическая заглушка осталась бы
           поверх работающего приложения навсегда. Прячем её сами — но только
           когда в слое экрана действительно есть что читать. */
        var layer = viewLayer();
        if (layer && ((layer.children && layer.children.length) ||
            (layer.childNodes && layer.childNodes.length) ||
            (layer.textContent && String(layer.textContent).length > 0))) {
          var bootScreen = document.getElementById('boot-screen');
          if (bootScreen && bootScreen.style) { bootScreen.style.display = 'none'; }
        }
      }
    } catch (e) {
      fatal(e);
    }
  }

  function menuGroup() {
    var items = [
      { id: 'home', label: 'Главная · Что посмотреть' },
      { id: 'files', label: 'Файлы' },
      { id: 'downloads', label: 'Загрузки' },
      { id: 'online', label: 'Онлайн' },
      { id: 'catalog', label: 'Каталог' },
      { id: 'search', label: 'Поиск' },
      { id: 'settings', label: 'Настройки' },
      { id: 'net', label: 'Сеть и диагностика' },
      { id: 'exit', label: 'Выход' }
    ];
    return items;
  }

  /* canMount(name) — можно ли открыть экран: он зарегистрирован и есть слой.
     Проверка ДО размонтирования: иначе несуществующий экран уводил бы текущий
     в пустоту. */
  function canMount(name) {
    if (!views[name]) {
      ORC.ui.toast('Экран «' + name + '» ещё не реализован', 'warn');
      return false;
    }
    return !!viewLayer();
  }

  /* unmountTop() — размонтировать текущий экран (у него могут быть таймеры). */
  function unmountTop() {
    var top = current();
    if (top && top.instance && top.instance.unmount) {
      try { top.instance.unmount(); } catch (e) { ORC.app.onUiError(e, 'unmount ' + top.name); }
    }
    return top;
  }

  /* mountView(name, params) — очистить слой и смонтировать новый экран. */
  function mountView(name, params) {
    var factory = views[name];
    if (!factory) { return false; }
    var layer = viewLayer();
    if (!layer) { return false; }
    ORC.ui.clear(layer);
    ORC.focus.clear();
    var instance = factory(params || {});
    stack.push({ name: name, params: params || {}, instance: instance });
    ORC.store.setLastView(name === 'player' ? 'home' : name);
    try {
      instance.mount(layer, params || {});
    } catch (e) {
      ORC.app.onUiError(e, 'mount ' + name);
    }
    ORC.focus.focusFirst();
    return true;
  }

  ORC.app = {
    /* register(name, factory) — фабрика получает params и возвращает объект экрана. */
    register: function (name, factory) {
      views[name] = factory;
    },

    views: function () { return views; },

    go: function (name, params) {
      if (!canMount(name)) { return false; }
      unmountTop();
      return mountView(name, params);
    },

    /* replace(name, params) — заменить текущий экран (без роста стека).
     * Текущий экран размонтируется (иначе его подписки и таймеры остаются жить),
     * а экрок под ним не трогаем: на него ещё можно вернуться кнопкой «назад».
     * Раньше порядок был обратный — размонтировался экран ПОД текущим, а сам
     * текущий оставался жить (ревью 6/10, rev/2.md X-13). */
    replace: function (name, params) {
      if (!canMount(name)) { return false; }
      unmountTop();
      if (stack.length) { stack.pop(); }
      return mountView(name, params);
    },

    back: function () {
      if (stack.length <= 1) { return ORC.app.exit(); }
      var top = current();
      if (top && top.instance && top.instance.unmount) {
        try { top.instance.unmount(); } catch (e) { ORC.app.onUiError(e, 'unmount ' + top.name); }
      }
      stack.pop();
      var layer = viewLayer();
      ORC.ui.clear(layer);
      ORC.focus.clear();
      var prev = current();
      if (prev && prev.instance) {
        try {
          prev.instance.mount(layer, prev.params);
        } catch (e) {
          ORC.app.onUiError(e, 'remount ' + prev.name);
        }
      }
      ORC.focus.focusFirst();
      return true;
    },

    /* toggleMenu(show) — боковое меню. Открытое меню — своя группа фокуса. */
    toggleMenu: function (show) {
      var layer = menuLayer();
      if (!layer) { return; }
      var wantShow = show === undefined ? layer.className.indexOf('hidden') >= 0 : show;
      if (!wantShow) {
        ORC.ui.clear(layer);
        layer.className = 'hidden';
        ORC.focus.pop('menu');
        return;
      }
      ORC.ui.clear(layer);
      layer.className = '';
      var head = ORC.ui.el('div', 'menu-head', 'orc TV');
      layer.appendChild(head);

      var items = menuGroup();
      var nodes = [];
      var i;
      for (i = 0; i < items.length; i += 1) {
        var node = ORC.ui.el('div', 'menu-item', items[i].label);
        node.__target = items[i].id;
        layer.appendChild(node);
        nodes.push(node);
      }

      var group = {
        id: 'menu',
        nodes: nodes,
        onEnter: function (node) {
          if (!node) { return; }
          var target = node.__target;
          ORC.app.toggleMenu(false);
          if (target === 'exit') { ORC.app.exit(); return; }
          if (current() && current().name === target) { return; }
          ORC.app.go(target);
        }
      };
      ORC.focus.push(group);
      ORC.focus.focusFirst();
    },

    /* exit() — выход из приложения: при активной сессии сначала пауза и подтверждение. */
    exit: function () {
      var session = ORC.player.session();
      var doExit = function () {
        try {
          if (window.tizen && tizen.application) {
            tizen.application.getCurrentApplication().exit();
          } else {
            ORC.ui.toast('Выход доступен только на телевизоре', 'warn');
          }
        } catch (e) {
          ORC.ui.toast('Не удалось выйти: ' + e.message, 'error');
        }
      };
      if (session) {
        ORC.player.pause();
        ORC.ui.confirm('Выход из приложения', 'Просмотр будет остановлен, позиция сохранится.', doExit);
        return true;
      }
      ORC.ui.confirm('Выход из приложения', 'Закрыть orc TV?', doExit);
      return true;
    },

    /* onUiError(err, where) — ошибки интерфейса: тост + отправка на сервер, если есть сессия. */
    onUiError: function (err, where) {
      var message = err && err.message ? err.message : String(err);
      var line = err && err.line ? (' строка ' + err.line) : '';
      if (window.console && console.warn) { console.warn('UI error [' + where + ']: ' + message + line); }
      ORC.ui.toast('Ошибка интерфейса (' + where + '): ' + message, 'error');
      /* Ошибка экрана уходит и в журнал orc (POST /api/v1/client-log): тост
         исчезает через несколько секунд, а разбираться с «пустым экраном» надо
         с ПК, где нет ни консоли ТВ, ни самого ТВ (docs/08 §8.2). */
      if (ORC.boot && ORC.boot.report) {
        ORC.boot.report('view', message, (where || '') + line +
          (err && err.source ? ' ' + err.source : ''));
      }
      var session = ORC.player.session();
      if (session) {
        ORC.api.playError(session, {
          code: 'UI_ERROR',
          message: message,
          details: { where: where, line: err && err.line ? err.line : 0, source: err && err.source ? err.source : '' }
        }).catch(function () { /* отчёт не должен порождать новые ошибки */ });
      }
    },

    currentView: function () { return current() ? current().name : ''; },
    stackSize: function () { return stack.length; },

    /* key(code, ev) — выполнить клавишу тем же путём, что и пульт.
       Нужен js/tvlink.js: команды из панели не имеют права вести себя иначе. */
    key: function (code, ev) { return onKey(code, ev || {}); },

    /* menuOpen() — открыто ли боковое меню (уходит в зеркало состояния). */
    menuOpen: function () {
      var layer = menuLayer();
      return !!layer && layer.className.indexOf('hidden') < 0;
    },

    boot: boot
  };

  /* Точка старта — loader.js: только он знает, что все модули (и все экраны,
     которые регистрируются через ORC.app.register) уже загружены. Здесь —
     подстраховка для случая, когда модуль подключён без загрузчика.
     Самостоятельный старт по DOMContentLoaded опасен: загрузчик грузит файлы
     динамически и к моменту события экраны ещё не зарегистрированы — именно
     это давало чёрный экран без сообщений в логе. */
  if (!(window.ORC && window.ORC.loader)) {
    if (document.readyState === 'loading') {
      document.addEventListener('DOMContentLoaded', boot, false);
    } else {
      boot();
    }
  }
}());
