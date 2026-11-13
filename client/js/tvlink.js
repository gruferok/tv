/* js/tvlink.js — канал «веб-панель ↔ приложение» (docs/12 §5, ADR-14).
 *
 * Зачем: управление должно работать и с пульта, и из панели на ПК — одинаково.
 * Поэтому здесь нет «второго пульта» с собственной логикой: панель присылает те же
 * команды, что шлёт физический пульт, а приложение выполняет их тем же обработчиком
 * (ORC.app.key → обработчик клавиш из js/keys.js). Расходиться в поведении нечему.
 *
 * Две половины канала:
 *   1. команды: GET /api/v1/tv/commands?since=<seq> — long-poll до 30 с,
 *      команда приходит сразу после появления (бюджет «клик → реакция» ≤ 300 мс);
 *   2. состояние: POST /api/v1/tv/state — троттлинг 1 Гц, чтобы панель видела зеркало.
 *
 * Надёжность: long-poll лучше WebSocket в WebView Samsung (docs/07 §9). Обрыв —
 * не ошибка: переподключаемся с нарастающей паузой (1 → 20 с) и продолжаем с последнего seq.
 * Если пользователь выключил «принимать команды с ПК» (Настройки) — опрос не идёт вовсе,
 * а в состоянии accepting=false, чтобы панель не обещала лишнего.
 */
(function () {
  var ORC = (window.ORC = window.ORC || {});

  /* Должен быть БОЛЬШЕ tvlink.longPollSec на сервере (диапазон 5..60, по
     умолчанию 30): иначе клиент рвёт каждое соединение по своему таймауту,
     пока сервер ещё держит long-poll. 65 с = максимум 60 + запас. */
  var POLL_TIMEOUT_MS = 65000;   /* чуть больше серверного tvlink.longPollSec = 30 с */
  var STATE_PERIOD_MS = 1000;    /* троттлинг состояния: 1 Гц (docs/08 §12) */
  var BACKOFF_MS = [1000, 2000, 5000, 10000, 20000];
  var INSTANT_POLL_THRESHOLD_MS = 200;
  var EMPTY_POLL_PAUSE_MS = 250; /* C21: защита от пустого spin-loop без удержания long-poll */
  var MAX_TEXT = 512;
  var MAX_QUEUE = 20;            /* сколько источников держим в очереди «следующая серия» */

  var timer = null;
  var stateTimer = null;
  var running = false;
  var since = 0;
  /* epoch — метка запуска orc из ответа long-poll. seq живёт в памяти сервера
     и после перезапуска начинается заново, поэтому при смене epoch курсор
     сбрасывается: иначе новые команды не доходили, пока счётчик не перегонит
     старый since (ревью 2026-10-29, C12). */
  var epoch = '';
  /* runGen — поколение канала: start()/stop() увеличивают его, и ответ,
     пришедший после остановки, уже не применяется. */
  var runGen = 0;
  var fails = 0;
  var queue = [];                /* источники для next/prev (очередь серий/файлов) */
  var lastPostOk = false;
  var lastRttMs = 0;

  /* Имена клавиш панели → имена в ORC.keys.CODES (источник — client/js/keys.js). */
  var KEY_NAMES = {
    left: 'LEFT', right: 'RIGHT', up: 'UP', down: 'DOWN',
    enter: 'ENTER', return: 'RETURN', menu: 'MENU', exit: 'EXIT', home: 'HOME',
    play: 'PLAY', pause: 'PAUSE', stop: 'STOP', rew: 'REWIND', ff: 'FF',
    red: 'RED', green: 'GREEN', yellow: 'YELLOW', blue: 'BLUE',
    tools: 'TOOLS', info: 'INFO', chup: 'CH_UP', chdown: 'CH_DOWN'
  };

  function codeFor(name) {
    if (name >= '0' && name <= '9') {
      return (ORC.keys.CODES.DIGIT_0 || 48) + (Number(name) || 0);
    }
    var codeName = KEY_NAMES[name];
    return codeName ? (ORC.keys.CODES[codeName] || 0) : 0;
  }

  function accepting() {
    var s = ORC.store.settings();
    return !!s.acceptRemote;
  }

  /* applyKey — клавиша уровня приложения. Синтетическое событие проходит тот же путь,
     что и настоящая кнопка пульта, поэтому «вторая поверхность» не может расходиться. */
  function applyKey(cmd) {
    var code = codeFor(cmd.key);
    if (!code) { return false; }
    var ev = {
      synthetic: true,
      keyCode: code,
      longPress: !!(cmd.holdMs && cmd.holdMs > 0),
      preventDefault: function () {},
      stopPropagation: function () {}
    };
    ORC.app.key(code, ev);
    return true;
  }

  function sourceFromArgs(args) {
    if (!args || !args.source) { return null; }
    return args.source;
  }

  /* applyPlay — начать воспроизведение источника из панели.
     args.source — {type:'file'|'torrent'|'online', …}; args.queue — необязательная
     очередь источников для next/prev (серии сезона, файлы раздачи). */
  function applyPlay(args) {
    var source = sourceFromArgs(args);
    var hasQueue = args.queue && Object.prototype.toString.call(args.queue) === '[object Array]' && args.queue.length;
    if (!source && !hasQueue) {
      ORC.ui.toast('Панель просит играть, но не указала источник', 'warn');
      return false;
    }
    if (hasQueue) {
      /* Очередь серий/файлов: если источник не назван — начинаем с первого. */
      queue = args.queue.slice(0, MAX_QUEUE);
      if (!source) { source = queue[0]; }
    } else {
      queue = [source];
    }
    var startSec = Number(args.startSec) || 0;
    ORC.player.start(source, { startPositionSec: startSec }).catch(function (err) {
      ORC.ui.toast(ORC.err(err) || 'Не удалось начать воспроизведение', 'error');
    });
    return true;
  }

  function moveQueue(step) {
    if (!queue.length) {
      ORC.ui.toast('Очередь пуста: откройте источник в приложении', 'warn');
      return false;
    }
    /* Текущий источник — из плеера: player.session() это идентификатор сессии
       (строка), а не источник, поэтому сравнивать с ним было бессмысленно.
       Для многофайловых раздач (сезонов) сопоставляем и hash, и fileId (#20). */
    var current = ORC.player.source && ORC.player.source();
    var plan = (ORC.player.plan && ORC.player.plan()) || {};
    var curFileId = Number((current && current.fileId) || plan.fileId || 0);
    var idx = 0;
    var exactMatched = false;
    var i;
    for (i = 0; i < queue.length; i += 1) {
      var s = queue[i];
      if (s.type === 'torrent') {
        if (current && s.hash === current.hash) {
          var sFileId = Number(s.fileId) || 0;
          if (sFileId === curFileId) {
            idx = i;
            exactMatched = true;
            break;
          }
          if (!exactMatched && curFileId === 0) {
            idx = i;
          }
        }
      } else if (s.type === 'online') {
        if (current && ((s.url && s.url === current.url) || (s.browserId && s.browserId === current.browserId))) {
          idx = i;
          break;
        }
      } else if (s.id && s.id === (current && current.id)) {
        idx = i;
        break;
      }
    }
    var next = queue[(idx + step + queue.length) % queue.length];
    ORC.player.start(next, {}).catch(function (err) {
      ORC.ui.toast(ORC.err(err) || 'Не удалось переключить', 'error');
    });
    return true;
  }

  function applyTrack(args) {
    var kind = args.kind === 'subs' ? 'subs' : 'audio';
    var idx = Number(args.idx);
    if (isNaN(idx)) {
      ORC.ui.toast('Не указана дорожка (idx)', 'warn');
      return false;
    }
    if (kind === 'subs') {
      /* idx < 0 — «выключить субтитры»: в списке панели это пункт «без субтитров». */
      if (idx < 0) { ORC.subs.clear(); return true; }
      var tracks = ORC.subs.tracks || [];
      var track = tracks[idx];
      if (!track) {
        ORC.ui.toast('Субтитров с номером ' + idx + ' нет', 'warn');
        return false;
      }
      ORC.subs.select(track);
      return true;
    }
    /* Аудиодорожка выбирается на сервере при создании сессии: перезапуск с тем же местом.
       Источник берём у пледера (player.source): в ответе /play источника нет —
       plan содержит только поток, режим и дорожки. */
    var pos = ORC.player.position() || 0;
    var src = (ORC.player.source && ORC.player.source()) || {};
    if (!src.type && !src.id && !src.hash && !src.url && !src.browserId) {
      ORC.ui.toast('Нечем перезапустить поток: откройте источник заново', 'warn');
      return false;
    }
    var source = {
      type: src.type || 'file',
      id: src.id,
      hash: src.hash,
      fileId: src.fileId,
      url: src.url,
      browserId: src.browserId
    };
    ORC.player.start(source, { startPositionSec: pos, audioTrack: idx }).catch(function (err) {
      ORC.ui.toast(ORC.err(err) || 'Не удалось сменить дорожку', 'error');
    });
    return true;
  }

  /* applyAction — смысловые действия уровня контента (docs/08 §12). */
  function applyAction(cmd) {
    var args = cmd.args || {};
    switch (cmd.action) {
      case 'play': return applyPlay(args);
      case 'pause': ORC.player.pause(); return true;
      case 'resume': ORC.player.resume(); return true;
      case 'stop': ORC.player.stop(); return true;
      case 'seek': ORC.player.seek(Number(args.toSec) || 0); return true;
      case 'next': return moveQueue(1);
      case 'prev': return moveQueue(-1);
      case 'open':
        if (!args.screen) { ORC.ui.toast('Не указан экран (screen)', 'warn'); return false; }
        return ORC.app.go(args.screen, args.params || {});
      case 'back': return ORC.app.back();
      case 'enter': return applyKey({ key: 'enter' });
      case 'volume': ORC.ui.toast('Громкость ТВ меняется на пульте или в панели (уровень ТВ)', 'info'); return true;
      case 'mute': ORC.ui.toast('Отключение звука ТВ — на пульте или в панели (уровень ТВ)', 'info'); return true;
      case 'track': return applyTrack(args);
      case 'toast': ORC.ui.toast(String(args.text || '').slice(0, 200), args.level || 'info'); return true;
      case 'reload':
        if (ORC.app.currentView()) { ORC.app.replace(ORC.app.currentView()); }
        return true;
      case 'report_state': sendState(true); return true;
      case 'set_setting':
        if (!args.patch) { ORC.ui.toast('Не указана настройка (patch)', 'warn'); return false; }
        ORC.store.saveSettings(args.patch);
        ORC.theme.applyFromSettings(ORC.store.settings());
        ORC.ui.toast('Настройка применена', 'ok');
        return true;
      default:
        ORC.ui.toast('Неизвестное действие: ' + cmd.action, 'warn');
        return false;
    }
  }

  /* apply — одна команда из очереди. Ошибка одной команды не должна ронять канал. */
  function apply(cmd) {
    try {
      if (cmd.text) {
        /* Служебный текст: '\b' — стереть символ (кнопка «←» в панели). */
        if (cmd.text === '\b') {
          if (ORC.vkbd && ORC.vkbd.isOpen()) { ORC.vkbd.backspace(1); }
          else { ORC.ui.toast('Клавиатура закрыта — нечего стирать', 'info'); }
          return;
        }
        if (ORC.vkbd && ORC.vkbd.isOpen()) { ORC.vkbd.insert(cmd.text.slice(0, MAX_TEXT)); }
        else { ORC.ui.toast('Клавиатура закрыта — текст проигнорирован', 'info'); }
        return;
      }
      if (cmd.key) { applyKey(cmd); return; }
      if (cmd.action) { applyAction(cmd); return; }
    } catch (e) {
      if (ORC.app && ORC.app.onUiError) { ORC.app.onUiError(e, 'tvlink ' + (cmd.action || cmd.key || 'text')); }
    }
  }

  function poll() {
    if (!running || !accepting()) { return; }
    var gen = runGen;
    var startedAt = new Date().getTime();
    ORC.api.get('/api/v1/tv/commands?since=' + since, { timeout: POLL_TIMEOUT_MS, retries: 0 })
      .then(function (res) {
        /* Канал выключили (пользователь снял «принимать команды», смена сервера,
           выход) или перезапустили, пока висел long-poll: ответ уже не наш —
           команду применять нельзя (ревью 2026-10-29, C12). */
        if (gen !== runGen || !running || !accepting()) { return; }
        fails = 0;
        if (res && res.epoch) {
          if (epoch && res.epoch !== epoch) {
            /* orc перезапустился: его seq снова с 1, старый курсор недействителен. */
            since = 0;
            if (window.console && console.info) { console.info('tvlink: сервер перезапустился — курсор команд сброшен'); }
          }
          epoch = res.epoch;
        }
        var list = (res && res.commands) || [];
        var i;
        for (i = 0; i < list.length; i += 1) {
          var seq = Number(list[i].seq) || 0;
          /* Дедупликация: команда с seq не больше курсора уже выполнена.
             Раньше такие команды применялись повторно (двойное нажатие,
             повторное «play» после переполнения курсора). */
          if (seq <= since) { continue; }
          since = seq;
          apply(list[i]);
        }
        if (res && res.seq > since) { since = res.seq; }
        var elapsed = new Date().getTime() - startedAt;
        schedule(list.length === 0 && elapsed < INSTANT_POLL_THRESHOLD_MS ? EMPTY_POLL_PAUSE_MS : 0);
      }, function (err) {
        if (gen !== runGen) { return; }
        fails += 1;
        var wait = BACKOFF_MS[Math.min(fails - 1, BACKOFF_MS.length - 1)] || 1000;
        /* Нет связи — это не авария: ТВ могла перезагрузиться, orc — перезапуститься. */
        if (fails === 1 && window.console && console.info) {
          console.info('tvlink: пауза опроса команд — ' + (err && err.message));
        }
        schedule(wait);
      });
  }

  function schedule(delay) {
    if (!running) { return; }
    if (timer) { window.clearTimeout(timer); timer = null; }
    timer = window.setTimeout(poll, delay || 0);
  }

  /* collectState — что прямо происходит на ТВ (зеркало для панели, docs/12 §5.3). */
  /* sessionId — id сессии в любом виде: плеер отдаёт строку, старые ответы
     сервера — объект {id}. Раньше здесь было (session.id || session.session),
     и для строки в зеркало всегда уходило пустое значение (ревью 10, п.1.2). */
  function sessionId(session) {
    if (!session) { return ''; }
    if (typeof session === 'string') { return session; }
    return String(session.id || session.session || '');
  }

  function collectState() {
    var session = ORC.player.session() || null;
    var plan = ORC.player.plan() || {};
    var focusNode = ORC.focus.current() || {};
    var play = null;
    var playerState = ORC.player.state();
    if (session || playerState !== 'idle') {
      play = {
        active: !!session,
        session: sessionId(session),
        kind: plan.type || (session && session.type) || '',
        title: (plan.title || session && session.title) || '',
        positionSec: Math.round((ORC.player.position() || 0) * 10) / 10,
        durationSec: Math.round((ORC.player.duration() || 0) * 10) / 10,
        state: playerState,
        mode: plan.mode || '',
        audio: String(ORC.store.settings().audioLang || ''),
        subs: (ORC.subs.selected && ORC.subs.selected()) ? String(ORC.subs.selected().lang || '') : '',
        subsTracks: (ORC.subs.tracks || []).map(function (t, idx) {
          return { idx: idx, lang: t.lang || '', title: t.title || t.lang || '' };
        }),
        audioTracks: (plan.audio || []).map(function (t) {
          return {
            idx: Number(t.idx), lang: t.lang || '', codec: t.codec || '',
            channels: Number(t.channels) || 0, chosen: !!t.chosen
          };
        }),
        bufferedSec: Math.round(ORC.player.buffered() || 0)
      };
    }
    return {
      app: {
        version: ORC.store.clientVersion() || '',
        screen: ORC.app.currentView() || '',
        screenParams: {}
      },
      ui: {
        focusLabel: String(focusNode.__label || focusNode.textContent || ''),
        listIndex: Number(focusNode.__index) || 0,
        listTotal: Number(focusNode.__total) || 0,
        menu: ORC.app.menuOpen && ORC.app.menuOpen() ? 'open' : 'hidden'
      },
      play: play,
      net: { rttMs: lastRttMs, orcReachable: lastPostOk },
      accepting: accepting()
    };
  }

  function sendState(force) {
    if (!running) { return; }
    if (!accepting() && !force) { return; }
    var body = collectState();
    body.updatedAt = new Date().toISOString();
    var started = new Date().getTime();
    ORC.api.post('/api/v1/tv/state', body, { retries: 0, timeout: 6000 })
      .then(function () {
        lastPostOk = true;
        lastRttMs = new Date().getTime() - started;
      }, function () {
        lastPostOk = false;
      });
  }

  function startStateTimer() {
    if (stateTimer) { return; }
    stateTimer = window.setInterval(function () { sendState(false); }, STATE_PERIOD_MS);
  }

  function stopStateTimer() {
    if (stateTimer) { window.clearInterval(stateTimer); stateTimer = null; }
  }

  ORC.tvlink = {
    /* start() — начать приём команд и публикацию состояния (вызывается из app.js). */
    start: function () {
      if (running) { return; }
      runGen += 1;
      running = true;
      fails = 0;
      startStateTimer();
      sendState(true);
      schedule(0);
    },

    /* stop() — остановить канал (смена сервера, выход). */
    stop: function () {
      running = false;
      runGen += 1;   /* ответ, который уже летит, станет устаревшим */
      if (timer) { window.clearTimeout(timer); timer = null; }
      stopStateTimer();
    },

    /* sendState(force) — опубликовать зеркало прямо сейчас. */
    sendState: function (force) { sendState(!!force); },

    /* setQueue(list) — очередь источников для next/prev (серии сезона). */
    setQueue: function (list) {
      queue = (list || []).slice(0, MAX_QUEUE);
    },

    /* apply(cmd) — применить команду вручную (используется отладкой и тестами). */
    apply: apply,

    stats: function () {
      return {
        running: running,
        since: since,
        epoch: epoch,
        fails: fails,
        accepting: accepting(),
        queue: queue.length,
        lastPostOk: lastPostOk,
        lastRttMs: lastRttMs
      };
    }
  };
}());
