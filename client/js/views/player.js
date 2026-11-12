/* views/player.js — экран плеера: AVPlay на весь экран + оверлей управления (docs/07 §5, §7).
   Видео рисует объект #av-player, поэтому слой экрана делаем прозрачным, а все
   элементы управления живут в #layer-overlay (там же спиннер буферизации и субтитры). */
(function () {
  var ORC = window.ORC;

  var SEEK_STEPS = [-30, -10, 10, 30];

  function playerUi() { return document.getElementById('player-ui'); }

  /* ORC.playback.start(source, opts) — единая точка запуска просмотра для всех экранов:
     экраны не знают про AVPlay, они лишь передают источник и параметры. */
  ORC.playback = {
    start: function (source, opts) {
      opts = opts || {};
      ORC.app.go('player', {
        source: source,
        title: opts.title || '',
        startPositionSec: (typeof opts.startPositionSec === 'number') ? opts.startPositionSec : undefined,
        audioTrack: opts.audioTrack,
        subsTrack: opts.subsTrack
      });
    }
  };

  ORC.app.register('player', function (params) {
    var viewLayer = null;
    var panel = null;
    var bar = null;
    var timeRow = null;
    var titleRow = null;
    var buttons = [];
    var offs = [];
    var statsBox = null;
    var hideTimer = null;
    /* alive: отложенный старт/отказ плеера не трогает слой после ухода
       (ревью: гонка монтирования, харнесс tools/test-view-lifecycle.js). */
    var alive = false;

    function button(label, action) {
      var node = ORC.ui.el('div', 'pbtn', label);
      node.__action = action;
      return node;
    }

    function buildPanel(title) {
      var host = playerUi();
      if (!host) { return; }
      ORC.ui.clear(host);
      host.className = '';
      panel = ORC.ui.el('div', 'player-panel');
      titleRow = ORC.ui.el('div', 'title', title || '');
      panel.appendChild(titleRow);
      timeRow = ORC.ui.el('div', 'time-row', '00:00 / --:-- · загрузка…');
      panel.appendChild(timeRow);
      bar = ORC.ui.progressBar(0);
      panel.appendChild(bar);

      var row = ORC.ui.el('div', 'player-buttons');
      buttons = [];
      var i;
      var steps = [-30, -10, 10, 30];
      for (i = 0; i < steps.length; i += 1) {
        (function (step) {
          var node = button(step > 0 ? '+' + step : String(step), function () { ORC.player.seekBy(step); });
          buttons.push({ node: node });
        }(steps[i]));
      }
      var pauseBtn = button('Пауза', function () {
        ORC.player.togglePause();
        pauseBtn.firstChild.nodeValue = ORC.player.state() === 'paused' ? 'Продолжить' : 'Пауза';
      });
      buttons.push({ node: pauseBtn });
      var subsBtn = button('Субтитры', function () { cycleSubs(); });
      buttons.push({ node: subsBtn });
      var modeBtn = button('Режим', function () {
        var cur = (ORC.player.plan() && ORC.player.plan().mode) || 'direct';
        if (cur === 'transcode') {
          ORC.ui.toast('Уже включён максимальный режим (транскод)', 'info');
          return;
        }
        ORC.player.switchMode('запрос с пульта').catch(function () {});
      });
      buttons.push({ node: modeBtn });
      var stopBtn = button('Стоп', function () { ORC.app.back(); });
      buttons.push({ node: stopBtn });

      for (i = 0; i < buttons.length; i += 1) { row.appendChild(buttons[i].node); }
      panel.appendChild(row);

      statsBox = ORC.ui.el('div', 'time-row', '');
      panel.appendChild(statsBox);
      host.appendChild(panel);

      ORC.focus.push({
        id: 'player-controls',
        nodes: (function () {
          var nodes = [];
          var k;
          for (k = 0; k < buttons.length; k += 1) { nodes.push(buttons[k].node); }
          return nodes;
        }()),
        onEnter: function (node) { if (node && node.__action) { node.__action(); } },
        onKey: function (code) {
          if (code === ORC.keys.CODES.RETURN) { ORC.app.back(); return true; }
          return false;
        }
      });
      ORC.focus.focusFirst();
    }

    function cycleSubs() {
      var tracks = ORC.subs.tracks || [];
      if (!tracks.length) {
        ORC.ui.toast('В этом потоке нет дорожек субтитров', 'warn');
        return;
      }
      var settings = ORC.store.settings();
      var idx = 0;
      var i;
      for (i = 0; i < tracks.length; i += 1) {
        if (tracks[i].lang === settings.subsLang) { idx = i + 1; }
      }
      if (idx >= tracks.length) {
        ORC.store.saveSettings({ subsLang: 'off' });
        ORC.subs.clear();
        ORC.ui.toast('Субтитры выключены', 'info');
        return;
      }
      ORC.store.saveSettings({ subsLang: tracks[idx].lang });
      ORC.subs.select(tracks[idx]);
      ORC.ui.toast('Субтитры: ' + tracks[idx].lang, 'info');
    }

    function updateTime() {
      if (!timeRow) { return; }
      var pos = ORC.player.position();
      var dur = ORC.player.duration();
      timeRow.textContent = ORC.ui.formatTime(pos) + ' / ' + (dur > 0 ? ORC.ui.formatTime(dur) : '--:--') +
        ' · ' + ORC.player.state() + (ORC.player.isBuffering() ? ' · буферизация' : '');
      if (bar) { bar.setValue(dur > 0 ? (pos / dur) * 100 : 0); }
      if (statsBox) { updateStats(); }
    }

    function updateStats() {
      var plan = ORC.player.plan() || {};
      statsBox.textContent = 'режим ' + (plan.mode || '?') +
        ' · сессия ' + (ORC.player.session() || '—') +
        ' · буфер ' + ORC.ui.formatTime(ORC.player.buffered()) +
        ' · дропы кадров ' + ORC.player.droppedFrames() +
        ' · INFO — подробнее';
    }

    function showStats() {
      var plan = ORC.player.plan() || {};
      var lines = [
        'Режим: ' + (plan.mode || '?') + (plan.reason ? ' (' + plan.reason + ')' : ''),
        'Сессия: ' + (ORC.player.session() || '—'),
        'Позиция: ' + ORC.ui.formatTime(ORC.player.position()) + ' из ' + ORC.ui.formatTime(ORC.player.duration()),
        'Скорость/буфер: ' + ORC.ui.formatTime(ORC.player.buffered()),
        'Состояние AVPlay: ' + ORC.player.state(),
        'Поток: ' + (plan.stream || '—'),
        'Аудио дорожек: ' + ((plan.audio && plan.audio.length) || 0) + ', субтитров: ' + ((plan.subs && plan.subs.length) || 0),
        'Дропы кадров: ' + ORC.player.droppedFrames()
      ];
      ORC.ui.modal({
        title: 'Статистика воспроизведения (INFO)',
        text: lines.join('\n'),
        actions: [{ label: 'Закрыть', primary: true }]
      });
    }

    function autoHide(show) {
      if (!panel) { return; }
      panel.className = show ? 'player-panel' : 'player-panel hidden';
      if (hideTimer) { window.clearTimeout(hideTimer); }
      if (show) {
        hideTimer = window.setTimeout(function () { autoHide(false); }, 7000);
      }
    }

    function bindPlayerEvents() {
      offs.push(ORC.player.on('time', function () { updateTime(); }));
      offs.push(ORC.player.on('buffer', function (info) {
        ORC.ui.spinner(true);
        if (info.percent >= 100) { ORC.ui.spinner(false); }
        updateTime();
      }));
      offs.push(ORC.player.on('state', function (info) {
        if (info.state === 'playing' || info.state === 'paused') { ORC.ui.spinner(false); }
        if (info.state === 'error') { ORC.ui.spinner(false); }
        updateTime();
      }));
      offs.push(ORC.player.on('error', function (info) {
        ORC.ui.spinner(false);
        ORC.ui.modal({
          title: 'Ошибка воспроизведения',
          text: info.message,
          actions: [
            { label: 'Выйти', onSelect: function () { ORC.app.back(); } },
            {
              label: 'Перестроить поток',
              primary: true,
              onSelect: function () {
                ORC.player.switchMode('ошибка плеера').catch(function () { ORC.app.back(); });
              }
            }
          ]
        });
      }));
      offs.push(ORC.player.on('ended', function () {
        ORC.ui.toast('Поток закончился', 'info');
        ORC.ui.confirm('Просмотр завершён', 'Вернуться к списку?', function () { ORC.app.back(); });
      }));
    }

    return {
      title: 'Плеер',
      mount: function (layer, opts) {
        alive = true;
        viewLayer = layer;
        layer.className = 'screen transparent';
        ORC.ui.clear(layer);
        var source = (params && params.source) || null;
        if (!source) {
          ORC.ui.toast('Не указан источник воспроизведения', 'error');
          ORC.app.back();
          return;
        }
        buildPanel((opts && opts.title) || (params && params.title) || '');
        bindPlayerEvents();
        ORC.subs.start(function () { return ORC.player.position(); });

        ORC.player.start(source, {
          title: (params && params.title) || '',
          startPositionSec: (params && typeof params.startPositionSec === 'number') ? params.startPositionSec : undefined,
          audioTrack: params && params.audioTrack,
          subsTrack: params && params.subsTrack
        }).then(function () {
          ORC.ui.spinner(false);
          if (!alive) { return; }
          autoHide(true);
        }).catch(function (err) {
          ORC.ui.spinner(false);
          if (!alive || ORC.player.state() === 'error') { return; }
          ORC.ui.modal({
            title: 'Не удалось начать просмотр',
            text: ORC.err(err),
            actions: [
              { label: 'Назад', onSelect: function () { ORC.app.back(); } },
              {
                label: 'Повторить',
                primary: true,
                onSelect: function () {
                  ORC.app.replace('player', params);
                }
              }
            ]
          });
        });
      },
      unmount: function () {
        alive = false;
        var i;
        for (i = 0; i < offs.length; i += 1) { offs[i](); }
        offs = [];
        if (hideTimer) { window.clearTimeout(hideTimer); }
        ORC.subs.stop();
        ORC.subs.clear();
        ORC.player.stop();
        ORC.focus.pop('player-controls');
        var host = playerUi();
        if (host) { ORC.ui.clear(host); host.className = 'hidden'; }
        ORC.ui.spinner(false);
        /* Слой экрана — общий для всех экранов: возвращаем исходное состояние
           (без классов), а не 'screen' — иначе паддинги .screen наследуются
           следующим экраном. mount() ставит 'screen transparent' только на
           время воспроизведения (прозрачность над видео, docs/07 §4). */
        if (viewLayer) { viewLayer.className = ''; }
      },
      refresh: function () { updateTime(); },
      onKey: function (code) {
        var C = ORC.keys.CODES;
        if (code === C.INFO || code === C.TOOLS) { showStats(); return true; }
        if (code === C.PLAY) { ORC.player.resume(); return true; }
        if (code === C.PAUSE) { ORC.player.pause(); return true; }
        if (code === C.STOP) { ORC.app.back(); return true; }
        if (code === C.REWIND) { ORC.player.seekBy(-10); return true; }
        if (code === C.FF) { ORC.player.seekBy(10); return true; }
        if (code === C.UP || code === C.DOWN) { autoHide(true); return true; }
        if (code === C.LEFT) { ORC.player.seekBy(-10); autoHide(true); return true; }
        if (code === C.RIGHT) { ORC.player.seekBy(10); autoHide(true); return true; }
        if (code === C.ENTER) { autoHide(true); return true; }
        return false;
      }
    };
  });
}());
