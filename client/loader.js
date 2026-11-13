/* loader.js — «тонкий загрузчик» клиента (docs/07 §3, ADR-9).
   Задача Sprint 1: единая точка загрузки модулей — порядок файлов задаётся здесь,
   а не в index.html, чтобы позже подменять бандл целиком.
   Загрузка свежего бандла с orc (ADR-9) включается в Sprint 5 вместе с
   отдельным эндпоинтом раздачи бандла — до этого клиент работает из .wgt. */
(function () {
  window.ORC = window.ORC || {};

  /* Порядок важен и проверяется харнессом client/tools/test-boot.js:
       1) theme/keys/store/api/ui/focus/subs/player/vkbd — база интерфейса;
       2) app.js — роутер: без него ORC.app.register() в экранах падает
          (именно это давало чёрный экран: экраны грузились раньше роутера,
          реестр оставался пустым, монтировать было нечего);
       3) views/* — экраны регистрируются уже в готовом ORC.app. */
  var MODULES = [
    'js/theme.js',
    'js/keys.js',
    'js/store.js',
    'js/api.js',
    'js/ui.js',
    'js/focus.js',
    'js/subs.js',
    'js/player.js',
    'js/vkbd.js',
    'js/tvlink.js',
    'js/app.js',
    'js/views/player.js',
    'js/views/home.js',
    'js/views/files.js',
    'js/views/downloads.js',
    'js/views/online.js',
    'js/views/catalog.js',
    'js/views/search.js',
    'js/views/card.js',
    'js/views/settings.js',
    'js/net.js'
  ];

  var failed = [];
  var loaded = [];

  /* Сторож (js/boot-guard.js) может отсутствовать — например, модуль подключён
     в тестовом стенде без index.html. Тогда все сообщения уходят в console. */
  function guard() { return (window.ORC && window.ORC.boot) || null; }

  function report(text) {
    var g = guard();
    if (g) { g.status(text); }
  }

  function reportFail(message, where) {
    var g = guard();
    if (g) { g.fail(message, where); }
    if (window.console && console.error) { console.error('orc loader: ' + message); }
  }

  function loadSequential(list, done) {
    var i = 0;
    function next() {
      if (i >= list.length) { done(); return; }
      var src = list[i];
      i += 1;
      /* Прогресс виден на экране запуска: если старт замер, по последней строке
         сразу понятно, на каком модуле (это ответ на «чёрный экран без логов»). */
      report('модуль ' + i + '/' + list.length + ': ' + src);
      var script = document.createElement('script');
      script.src = src;
      script.async = false;
      script.onload = function () {
        loaded.push(src);
        next();
      };
      script.onerror = function () {
        failed.push(src);
        next();
      };
      /* head берём с запасного пути: в старых WebView Tizen document.head бывает
         не объявлен, и тогда падение выглядело как «загрузчик не стартовал». */
      var head = document.head || document.getElementsByTagName('head')[0] || document.documentElement;
      if (!head) {
        reportFail('WebView не дал корневой элемент документа — загрузить модули невозможно', 'loader');
        return;
      }
      head.appendChild(script);
    }
    next();
  }

  ORC.loader = {
    MODULES: MODULES,
    failed: function () { return failed.slice(); },
    loaded: function () { return loaded.slice(); },
    /* start() — загрузить модули и запустить приложение. */
    start: function () {
      loadSequential(MODULES, function () {
        if (failed.length) {
          /* Без модуля приложение запускать нельзя: оно упадёт позже и молча.
             Лучше остановиться и показать, какого файла нет в пакете. */
          reportFail('не загрузились модули: ' + failed.join(', ') +
            ' — файлов нет в пакете .wgt (проверьте состав пакета: client/js/…) ' +
            'или WebView не смог их прочитать', 'loader');
          return;
        }
        /* Старт приложения — ровно здесь: все модули и все экраны в памяти. */
        if (!window.ORC || !ORC.app || !ORC.app.boot) {
          reportFail('js/app.js не загрузился — приложение не запущено', 'loader');
          return;
        }
        try {
          ORC.app.boot();
        } catch (e) {
          reportFail(e, 'boot');
        }
      });
    }
  };

  ORC.loader.start();
}());
