/* views/home.js — главный экран: секции из GET /api/v1/home (docs/07 §5).
   Сервер сам отдаёт секции и status.hints — честные причины пустоты (нет
   TorrServer, не заданы папки, каталог пуст). Резервный путь из /continue,
   /torrents и /files остаётся на случай старой сборки orc (нет /home).
   Активная секция — своя группа фокуса; ↑/↓ переключают секции, ←/→ — внутри. */
(function () {
  var ORC = window.ORC;

  var GROUP = 'home-sec';

  function posterItem(item) {
    var posterUrl = (item.poster && ORC.api && ORC.api.art) ? ORC.api.art(item.poster) : (item.poster || '');
    var node = ORC.ui.poster(
      posterUrl,
      item.title || item.name || '',
      item.badge || '',
      item.progress ? Math.round(item.progress * 100) : 0
    );
    return node;
  }

  /* homeItem приводит карточку сервера к тому виду, который умеет open().
     Поддерживает как единый объект src.source (P-17), так и плоские поля. */
  function homeItem(src) {
    var sObj = src.source || null;
    var sType = (sObj && sObj.type) || src.kind || 'media';
    var hash = (sObj && sObj.hash) || src.hash || '';
    var fileId = (sObj && typeof sObj.fileId === 'number') ? sObj.fileId : src.fileId;
    var url = (sObj && sObj.url) || src.url || '';
    var browserId = (sObj && sObj.browserId) || src.browserId || '';
    var sourceId = src.sourceId || (sObj && sObj.id) || '';
    var item = {
      kind: sType,
      source: sObj,
      id: sourceId || src.id,
      sourceId: sourceId,
      mediaId: src.mediaItemId || '',
      hash: hash,
      fileId: fileId,
      url: url,
      browserId: browserId,
      playable: src.playable ? true : false,
      title: src.title || 'Без названия',
      poster: src.poster || '',
      progress: src.progress || 0,
      positionSec: src.positionSec || 0,
      badge: src.badge || (src.year ? String(src.year) : '')
    };
    if (!item.badge && item.positionSec) { item.badge = ORC.ui.formatTime(item.positionSec); }
    return item;
  }

  function buildSectionsFromHome(res) {
    var sections = [];
    var list = (res && res.sections) || [];
    var i;
    var j;
    for (i = 0; i < list.length; i += 1) {
      var src = list[i].items || [];
      if (!src.length) { continue; }
      var items = [];
      for (j = 0; j < src.length; j += 1) {
        items.push(homeItem(src[j]));
      }
      sections.push({ id: list[i].id, title: list[i].title, items: items });
    }
    return sections;
  }

  /* hintsText — «почему пусто» одной строкой. Тексты приходят с сервера
     (status.hints), поэтому в приложении нет второй копии причин: разошлись бы. */
  function hintsText(status) {
    var hints = (status && status.hints) || [];
    var out = [];
    var i;
    for (i = 0; i < hints.length && out.length < 3; i += 1) {
      if (hints[i]) { out.push(hints[i]); }
    }
    return out.join('; ');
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
    var status = null;
    var active = 0;
    var carousels = [];
    var loading = false;
    /* loadError — причина, по которой «Главная» не загрузилась. Раньше ошибка
       глоталась (.catch без аргумента) и человек оставался со спиннером/пустым
       экраном без единой строки: именно так выглядело «orc на ПК недоступен»
       (жалоба заказчика: точка и пустой экран, 25.10.2026). Теперь причина
       печатается в пустом состоянии вместе с адресом сервера и уезжает на ПК. */
    var loadError = null;
    var viewLayerRef = null;
    var errorReported = false;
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
          if (!node || !car || !car.items) { return; }
          var idx = node.__index;
          if (typeof idx !== 'number' || idx < 0 || idx >= car.items.length) { return; }
          open(car.items[idx]);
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
        /* Сервер ставит playable=true, если у карточки известен конкретный файл
           раздачи: тогда «Продолжить» сразу возобновляет просмотр. Иначе —
           экран «Загрузки» (выбор файла делает человек). */
        if (item.playable && item.hash) {
          ORC.playback.start(
            { type: 'torrent', hash: item.hash, fileId: item.fileId || 0 },
            { title: item.title, startPositionSec: item.positionSec || 0 }
          );
          return;
        }
        ORC.app.go('downloads', { hash: item.hash });
        return;
      }
      if (item.kind === 'online') {
        if (item.browserId || item.url) {
          var onlineSrc = { type: 'online' };
          if (item.browserId) { onlineSrc.browserId = item.browserId; }
          if (item.url) { onlineSrc.url = item.url; }
          ORC.playback.start(onlineSrc, { title: item.title, startPositionSec: item.positionSec || 0 });
          return;
        }
        ORC.app.go('online');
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
      screen.appendChild(ORC.ui.el('div', 'screen-title', 'Главная — Что посмотреть'));
      screen.appendChild(ORC.ui.el('div', 'screen-hint',
        '↑↓ секции · ←→ выбор · OK запустить · ЗЕЛЁНАЯ загрузки · ЖЁЛТАЯ файлы · СИНЯЯ онлайн · INFO обновить'));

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

      if (!sections.length && loadError) {
        /* Сервер не ответил — это не «пусто», а «нет связи»: пишем причину и
           адрес, по которому стучались, иначе с дивана не отличить выключенный
           ПК от неверного IP в сборке (жалоба «только точка без текста»). */
        var serverUrl = ORC.store && ORC.store.server ? ORC.store.server().url : '';
        var title = loadError.status === 401
          ? 'Сервер orc отвечает, но токен не принят'
          : 'Нет связи с сервером orc на ПК';
        screen.appendChild(ORC.ui.el('div', 'screen-subtitle', title));
        screen.appendChild(ORC.ui.el('div', 'screen-hint',
          'Адрес: ' + (serverUrl || 'не задан') + ' · ' + ORC.err(loadError)));
        screen.appendChild(ORC.ui.el('div', 'screen-hint',
          'Проверьте на ПК: служба orc запущена, брандмауэр пропускает порты 8000–8002 ' +
          'из локальной сети, а адрес ПК совпадает с Настройки → Сервер. OK или INFO — повторить.'));
      } else if (!sections.length) {
        /* Пустой экран без причины — это и был баг: человек видел «Главная» и
           ничего больше. Теперь пишем, что именно не настроено (status.hints). */
        var why = hintsText(status);
        screen.appendChild(ORC.ui.el('div', 'screen-subtitle',
          why || 'Пока пусто: нет раздач, файлов и истории. Откройте «Загрузки», чтобы добавить торрент.'));
        if (why) {
          screen.appendChild(ORC.ui.el('div', 'screen-hint',
            'Настройки → «Диагностика» в приложении и веб-морда на ПК (http://localhost:8000) покажут подробности.'));
        }
      }
      layer.appendChild(screen);
    }

    function load(layer) {
      viewLayerRef = layer || viewLayerRef;
      loading = true;
      ORC.ui.spinner(true);
      return ORC.api.home().then(function (res) {
        if (!alive) { return []; }
        loadError = null;
        errorReported = false;
        status = (res && res.status) || null;
        sections = buildSectionsFromHome(res);
        /* Пустые секции при живом сервере — не повод идти в резервный путь:
           причины уже описаны в status.hints и они точнее клиентских догадок. */
        return sections;
      }).catch(function (err) {
        if (!alive) { return []; }
        /* Резервный путь нужен ровно для старой сборки orc без /home
           (404/501). При сетевой ошибке, таймауте или 401 он даст ту же
           ошибку тремя запросами позже (+20 с спиннера) и спрячет причину —
           поэтому в этих случаях сразу показываем, что случилось. */
        if (err && (err.status === 404 || err.status === 501)) {
          loadError = null;
          return loadFallback();
        }
        loadError = err || new Error('сервер не ответил');
        if (!errorReported && ORC.boot && ORC.boot.report) {
          errorReported = true;
          var serverUrl = ORC.store && ORC.store.server ? ORC.store.server().url : '';
          ORC.boot.report('home', 'Главная не загрузилась: ' + ORC.err(loadError),
            'GET /api/v1/home @ ' + serverUrl);
        }
        sections = [];
        return [];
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
      status = { hints: ['сервер не отдал /api/v1/home — собрано из отдельных запросов'] };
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
        if (code === C.GREEN) { ORC.app.go('downloads'); return true; }
        if (code === C.YELLOW) { ORC.app.go('files'); return true; }
        if (code === C.BLUE) { ORC.app.go('online'); return true; }
        if (code === C.INFO || code === C.TOOLS) { this.refresh(); return true; }
        /* На экране ошибки связи фокусироваться не на чем: OK = повторить
           (это и обещает текст ошибки, иначе обещание — ложь). */
        if (code === C.ENTER && loadError && !sections.length && !loading) {
          if (viewLayerRef) { load(viewLayerRef); } else { this.refresh(); }
          return true;
        }
        return false;
      }
    };
  });
}());
