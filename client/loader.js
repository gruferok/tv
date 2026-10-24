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
    'js/views/catalog.js',
    'js/views/search.js',
    'js/views/card.js',
    'js/views/settings.js',
    'js/net.js'
  ];

  var failed = [];

  function loadSequential(list, done) {
    var i = 0;
    function next() {
      if (i >= list.length) { done(); return; }
      var src = list[i];
      i += 1;
      var script = document.createElement('script');
      script.src = src;
      script.async = false;
      script.onload = next;
      script.onerror = function () {
        failed.push(src);
        next();
      };
      document.head.appendChild(script);
    }
    next();
  }

  ORC.loader = {
    MODULES: MODULES,
    failed: function () { return failed.slice(); },
    /* start() — загрузить модули и запустить приложение. */
    start: function () {
      loadSequential(MODULES, function () {
        if (failed.length && window.console && console.error) {
          console.error('orc loader: не загрузились модули: ' + failed.join(', '));
        }
        /* Старт приложения — ровно здесь: все модули и все экраны в памяти. */
        if (window.ORC && ORC.app && ORC.app.boot) {
          ORC.app.boot();
        } else if (window.console && console.error) {
          console.error('orc loader: js/app.js не загрузился — приложение не запущено');
        }
      });
    }
  };

  ORC.loader.start();
}());
