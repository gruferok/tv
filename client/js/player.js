/* js/player.js — обёртка над webapis.avplay (docs/07 §7).
   Жизненный цикл: POST /play → open → setListener → prepareAsync(success,error) →
   setCurrentTime(start) → play; heartbeat каждые 10 с; seek только с ожиданием
   oncurrentplaytime; смена режима — это stop() → новый /play → open() (AVPlay
   не меняет кодек/поток на лету). */
(function () {
  var ORC = (window.ORC = window.ORC || {});

  var HEARTBEAT_MS = 10000;
  var PROGRESS_EVERY_MS = 30000;
  var PREPARE_TIMEOUT_MS = 20000;
  /* Торрентный Range может ждать редкий кусок: не обрываем AVPlay раньше
     серверной сессии, но обычные локальные потоки оставляем с быстрым таймаутом. */
  var TORRENT_PREPARE_TIMEOUT_MS = 60000;
  var SEEK_RETRY_MS = 500;
  var SEEK_TRIES = 3;
  var READY_RETRY_MS = 4000;      /* повтор /play при 424 SOURCE_NOT_READY */
  var READY_MAX_MS = 40000;
  /* Защита от «карусели режимов»: сервер может советовать switch_mode, но AVPlay
     не меняет поток на лету, поэтому каждое переключение — полный перезапуск
     плеера. Раньше совет принимался без ограничений, и при ложном сигнале
     (сервер считал неизвестный буфер голоданием) поток перезапускался каждые
     10 с — на экране это выглядит как чёрный экран. */
  var SWITCH_COOLDOWN_MS = 20000;
  var SWITCH_MAX = 3;

  /* Коды ошибок AVPlay → человеческий текст (docs/07 §7, таблица ошибок). */
  var AVPLAY_ERRORS = {
    PLAYER_ERROR_INVALID_PARAMETER: 'Некорректный запрос к плееру (сообщите в диагностику)',
    PLAYER_ERROR_NOT_SUPPORTED_FILE: 'Формат не поддерживается телевизором — попробуем другой режим',
    PLAYER_ERROR_INVALID_OPERATION: 'Плеер занят другой операцией — повторите',
    PLAYER_ERROR_RESOURCE_LIMIT: 'Не хватает ресурсов ТВ — уменьшите качество',
    PLAYER_ERROR_PERMISSION_DENIED: 'Доступ к потоку запрещён',
    PLAYER_ERROR_CONNECTION_FAILED: 'Не удалось подключиться к потоку (сеть)',
    PLAYER_ERROR_CONNECT_TIMEOUT: 'Таймаут подключения к потоку (сеть)',
    PLAYER_ERROR_NOT_SUPPORTED_FORMAT: 'Формат потока не поддержан — нужен другой режим',
    PLAYER_ERROR_NOT_AVAILABLE: 'Поток недоступен',
    PLAYER_ERROR_INVALID_STATE: 'Плеер в неподходящем состоянии (перезапускаю сессию)'
  };

  var listeners = { state: [], time: [], error: [], ended: [], buffer: [] };
  var state = 'idle';
  var session = null;
  var plan = null;            /* ответ /play целиком */
  var position = 0;           /* последняя известная позиция, сек */
  var duration = 0;
  var buffered = 0;
  var dropped = 0;
  var buffering = false;
  var heartbeatTimer = null;
  var progressTimer = null;
  var lastTimeTick = 0;
  var seekWaiter = null;
  /* Счётчик перемоток: у каждой свой номер, и поздние таймеры/события старой
     перемотки не вправе трогать плеер, пока их вытеснила более новая (C13,
     ревью Arena-7169 2026-11-03). */
  var seekSeq = 0;
  var prepareTimer = null;
  var avplayAvailable = null;
  var currentSource = null;
  var resolvedFileID = 0;
  var playOpts = null;        /* дорожка/субтитры исходного запроса — переживают switchMode */
  var switchCount = 0;
  var lastSwitchAt = 0;
  /* playGen — поколение запуска. Каждый новый старт/останов/перестроение
     увеличивает его; все асинхронные продолжения (ответ /play, prepareAsync,
     таймеры, события AVPlay) сверяют своё поколение с текущим и молча
     завершаются, если оно устарело. Без этого поздний success-callback после
     stop() вызывал play() и «воскрешал» уже закрытый плеер, а ответ /play,
     пришедший после смены источника, перезаписывал session/plan чужой сессией
     (ревью 2026-10-29, C13). */
  var playGen = 0;

  function newGeneration() {
    playGen += 1;
    return playGen;
  }

  function generationCurrent(gen) {
    return gen === playGen;
  }

  /* cancelledError — отличимая ошибка «запуск отменён», её не показываем. */
  function cancelledError() {
    var err = new Error('запуск отменён');
    err.code = 'PLAYER_CANCELLED';
    return err;
  }

  /* ensurePlayerObject() — плагин AVPlay живёт в <object type="application/avplayer">.
     В обычной сборке он уже есть в index.html. Вариант сборки без этого элемента
     (build-client.ps1 -NoAvObject) нужен для проверки на прошивках, где плагин
     создаёт нативную поверхность поверх HTML: тогда элемент создаём лениво —
     ровно перед avplay.open(), чтобы поверхности не было до первого кадра. */
  function ensurePlayerObject() {
    if (!document.getElementById) { return null; }
    var existing = document.getElementById('av-player');
    if (existing) { return existing; }
    var layer = document.getElementById('video');
    if (!layer || !document.createElement) { return null; }
    var obj = document.createElement('object');
    obj.id = 'av-player';
    obj.setAttribute('type', 'application/avplayer');
    layer.appendChild(obj);
    return obj;
  }

  /* videoLayer(on) — показывать слой #video только когда есть поток.
     На старте он скрыт (base.css), иначе поверхность плагина AVPlay на части
     прошивок Tizen 3.0 перекрывает HTML и приложение выглядит чёрным. */
  function videoLayer(on) {
    var layer = document.getElementById('video');
    if (!layer) { return; }
    layer.className = on ? 'on' : '';
  }

  /* avplay() — есть ли AVPlay вообще (на ПК в браузере его нет: экран плеера
     сообщит об этом вместо чёрного кадра). */
  function avplay() {
    if (avplayAvailable === null) {
      avplayAvailable = !!(window.webapis && window.webapis.avplay);
    }
    return avplayAvailable ? window.webapis.avplay : null;
  }

  function emit(kind, payload) {
    var list = listeners[kind] || [];
    var i;
    for (i = 0; i < list.length; i += 1) {
      try {
        list[i](payload);
      } catch (e) {
        if (window.console && console.warn) { console.warn('player listener: ' + e.message); }
      }
    }
  }

  function setState(next, note) {
    if (state === next) { return; }
    state = next;
    emit('state', { state: state, note: note || '' });
  }

  function nowMs() { return new Date().getTime(); }

  function humanError(code, extra) {
    var text = AVPLAY_ERRORS[code] || ('Ошибка плеера: ' + (code || 'неизвестно'));
    if (extra) { text = text + ' (' + extra + ')'; }
    return text;
  }

  function reportError(code, message, details) {
    if (!session) { return; }
    var body = { code: code, message: message, details: details || {} };
    try {
      var pending = ORC.api.playError(session, body);
      if (pending && pending.catch) { pending.catch(function () { /* best effort */ }); }
    } catch (e) { /* отчёт об ошибке не должен сам ломать плеер */ }
  }

  /* Диагностика уезжает на ПК через тот же канал, что и boot-guard.
     URL очищается от query: AVPlay получает токен в query-параметре. */
  function safeStreamUrl(url) {
    return String(url || '').split('#')[0].split('?')[0]
      .replace(/^([a-z][a-z0-9+.-]*:\/\/)[^\/@]+@/i, '$1').substring(0, 300);
  }

  function safeDiagnosticText(value) {
    return String(value || '').substring(0, 500)
      .replace(/[a-z][a-z0-9+.-]*:\/\/[^\s"'<>]+/gi, function (url) { return safeStreamUrl(url); })
      .replace(/([?&](?:token|auth|password|key|secret)=)[^&#\s]*/gi, '$1***');
  }

  function playbackDiagnostic(stage, message, extra) {
    var details = {
      session: session || '',
      sourceType: currentSource && currentSource.type ? currentSource.type : '',
      sourceHash: currentSource && currentSource.hash ? currentSource.hash : '',
      sourceId: currentSource && currentSource.id ? currentSource.id : '',
      fileId: resolvedFileID || (currentSource && currentSource.fileId) || 0,
      mode: plan && plan.mode ? plan.mode : '',
      reason: plan && plan.reason ? plan.reason : '',
      stream: plan && plan.stream ? safeStreamUrl(plan.stream) : '',
      positionSec: position,
      playerState: state
    };
    var key;
    if (extra) {
      for (key in extra) {
        if (Object.prototype.hasOwnProperty.call(extra, key)) { details[key] = extra[key]; }
      }
    }
    try {
      if (ORC.boot && ORC.boot.report) {
        ORC.boot.report(stage, message, JSON.stringify(details));
      }
    } catch (e) { /* диагностика не должна мешать воспроизведению */ }
  }

  function prepareTimeoutFor(source, response) {
    if (source && source.type === 'torrent' && response && response.mode === 'direct') {
      return TORRENT_PREPARE_TIMEOUT_MS;
    }
    return PREPARE_TIMEOUT_MS;
  }

  function currentAvplayState() {
    try {
      return webapis.avplay.getState ? String(webapis.avplay.getState()) : 'unknown';
    } catch (e) {
      return 'unavailable';
    }
  }

  /* ---- AVPlay-события ---- */

  function makeListener(onFailed, isPrepared, onFirstPlaytime, preparationContext, gen) {
    /* Слушатель живёт дольше своего запуска: AVPlay может прислать ошибку или
       завершение уже после stop()/нового старта. Такие события относятся к
       прошлому поколению и не должны гасить чужую сессию (ревью 2026-10-29, C13). */
    function stale() {
      return gen !== undefined && !generationCurrent(gen);
    }

    function detailsWithContext(extra) {
      var details = preparationContext ? preparationContext() : {};
      var key;
      if (extra) {
        for (key in extra) {
          if (Object.prototype.hasOwnProperty.call(extra, key)) { details[key] = extra[key]; }
        }
      }
      return details;
    }

    return {
      onbufferingstart: function () {
        if (stale()) { return; }
        var began = !buffering;
        buffering = true;
        if (began) {
          playbackDiagnostic('player-buffer', 'AVPlay начал буферизацию', detailsWithContext({
            avplayState: currentAvplayState(), positionSec: position
          }));
        }
        setState('buffering');
        emit('buffer', { percent: 0 });
      },
      onbufferingprogress: function (percent) {
        if (stale()) { return; }
        emit('buffer', { percent: percent || 0 });
      },
      onbufferingcomplete: function () {
        if (stale()) { return; }
        playbackDiagnostic('player-buffer', 'AVPlay завершил буферизацию', detailsWithContext({
          avplayState: currentAvplayState(), positionSec: position
        }));
        buffering = false;
        /* Tizen может сообщить buffer complete до prepareAsync success. Пока
           success-callback не пришёл, READY ещё не означает, что play запущен. */
        if (state === 'buffering' && isPrepared && isPrepared()) { setState('playing'); }
        emit('buffer', { percent: isPrepared && isPrepared() ? 100 : 0 });
      },
      oncurrentplaytime: function (ms) {
        if (stale()) { return; }
        position = (ms || 0) / 1000;
        if (onFirstPlaytime) { onFirstPlaytime(); }
        if (seekWaiter) { seekWaiter(position); }
        /* на экране обновляем прогресс не чаще 1 Гц — экономим CPU ТВ */
        if (nowMs() - lastTimeTick > 1000) {
          lastTimeTick = nowMs();
          emit('time', { position: position, duration: duration });
        }
      },
      onstreamcompleted: function () {
        if (stale()) { return; }
        ORC.store.clearResume(resumeKey(currentSource));
        setState('ended');
        emit('ended', { position: position, duration: duration });
        stopHeartbeat();
        stopProgress();
      },
      onerror: function (err) {
        if (stale()) { return; }
        if (!session && state === 'error') { return; }
        var code = safeDiagnosticText(err && err.name ? err.name : 'PLAYER_ERROR_UNKNOWN');
        var avplayMessage = safeDiagnosticText(err && err.message ? err.message : '');
        var message = humanError(code, avplayMessage);
        var failedSession = session;
        var details = detailsWithContext({
          mode: plan ? plan.mode : '',
          reason: plan ? plan.reason : '',
          stream: plan && plan.stream ? safeStreamUrl(plan.stream) : '',
          positionSec: position,
          avplayState: currentAvplayState(),
          avplayMessage: avplayMessage
        });
        playbackDiagnostic('player-error', 'AVPlay: ' + message, details);
        /* Отчёты отправляем ДО обнуления session. Затем обязательно гасим поток:
           иначе AVPlay продолжал играть (часто только звуком) за экраном ошибки. */
        reportError(code, message, details);
        stopHeartbeat();
        stopProgress();
        stopAvplay();
        session = null;
        if (failedSession) {
          ORC.api.stop(failedSession, position).catch(function () { /* best effort */ });
        }
        if (ORC.subs) { ORC.subs.clear(); }
        setState('error', message);
        emit('error', { code: code, message: message, position: position });
        if (onFailed) { onFailed(new Error(message)); }
      },
      onevent: function (type, data) {
        if (window.console && console.log) { console.log('avplay event ' + type + ': ' + data); }
      }
    };
  }

  /* resumeKey(source) — ключ локальной позиции: «продолжить» должно работать
     даже если сервер перезапустится или ТВ потеряет связь (docs/07 §7 п.8). */
  function resumeKey(source) {
    if (!source) { return ''; }
    if (source.type === 'torrent') { return 't:' + (source.hash || '') + ':' + (source.fileId || 0); }
    return 'f:' + (source.id || '');
  }

  /* ---- сеть: /play, heartbeat, прогресс ---- */

  function requestPlay(source, startPositionSec, opts) {
    var req = {
      source: source,
      startPositionSec: startPositionSec || 0
    };
    if (opts && opts.audioTrack !== undefined) { req.audioTrack = opts.audioTrack; }
    if (opts && opts.subsTrack) { req.subsTrack = opts.subsTrack; }
    /* Профиль качества («До 1080p», «Экономия») сервер учитывает сам — в /play
       передаётся только источник и стартовая позиция, как в docs/08 §5. */
    return ORC.api.play(req);
  }

  function playWithReadyRetry(source, startPositionSec, opts, waitedMs, gen) {
    if (gen !== undefined && !generationCurrent(gen)) {
      return Promise.reject(cancelledError());
    }
    return requestPlay(source, startPositionSec, opts).catch(function (err) {
      if (gen !== undefined && !generationCurrent(gen)) { throw cancelledError(); }
      var isReady = err && (err.code === 'SOURCE_NOT_READY' || err.code === 'TORRENT_NO_PIECES');
      if (isReady && waitedMs < READY_MAX_MS) {
        setState('preparing', 'Ждём первых секунд потока…');
        return new Promise(function (resolve, reject) {
          window.setTimeout(function () {
            if (gen !== undefined && !generationCurrent(gen)) { reject(cancelledError()); return; }
            resolve(playWithReadyRetry(source, startPositionSec, opts, waitedMs + READY_RETRY_MS, gen));
          }, READY_RETRY_MS);
        });
      }
      throw err;
    });
  }

  function startHeartbeat() {
    stopHeartbeat();
    heartbeatTimer = window.setInterval(function () {
      if (!session) { return; }
      ORC.api.heartbeat(session, {
        positionSec: position,
        bufferedSec: buffered,
        droppedFrames: dropped,
        state: state
      }).then(function (res) {
        if (!res || res.action === 'none') { return; }
        if (res.action === 'switch_mode') {
          switchMode(res.reason || 'сервер просит другой режим');
        } else if (res.action === 'stop') {
          ORC.ui.toast('Сервер остановил сессию: ' + (res.reason || 'причина не указана'), 'warn');
          close('server');
        }
      }).catch(function (err) {
        /* Нет связи — это не повод ронять просмотр, но пользователю сообщаем один раз. */
        if (ORC.api.authFailed) {
          ORC.ui.toast(ORC.err(err), 'error');
        }
      });
    }, HEARTBEAT_MS);
  }

  function stopHeartbeat() {
    if (heartbeatTimer) { window.clearInterval(heartbeatTimer); heartbeatTimer = null; }
  }

  function startProgress() {
    stopProgress();
    progressTimer = window.setInterval(function () {
      if (!session || position <= 0) { return; }
      saveLocalPosition();
      ORC.api.progress([{
        session: session,
        positionSec: position,
        durationSec: duration,
        state: state
      }]).catch(function () { /* прогресс дошлётся следующим батчем */ });
    }, PROGRESS_EVERY_MS);
  }

  function stopProgress() {
    if (progressTimer) { window.clearInterval(progressTimer); progressTimer = null; }
  }

  /* saveLocalPosition() — позиция на самом ТВ: работает и без сервера. */
  function saveLocalPosition() {
    var key = resumeKey(currentSource);
    if (!key || position <= 0) { return; }
    if (duration > 0 && position > duration - 30) {
      ORC.store.clearResume(key);   /* почти досмотрели — «продолжить» не нужно */
      return;
    }
    ORC.store.setResume(key, position, duration);
  }

  /* ---- открытие/переоткрытие сессии ---- */

  function openStream(streamUrl, startPositionSec, timeoutMs, gen) {
    if (gen === undefined) { gen = playGen; }
    if (!avplay()) {
      setState('error', 'AVPlay недоступен (запустите приложение на телевизоре)');
      emit('error', { code: 'NO_AVPLAY', message: 'AVPlay недоступен', position: startPositionSec || 0 });
      return Promise.reject(new ORC.api.ApiError(0, 'NO_AVPLAY', 'AVPlay недоступен'));
    }
    buffering = false;
    return new Promise(function (resolve, reject) {
      var finished = false;
      var prepared = false;
      var firstPlaytimeReported = false;
      var startedAt = nowMs();
      var timeout = timeoutMs || PREPARE_TIMEOUT_MS;
      /* Запуск отменён (stop/новый старт/перестроение): не трогаем ни AVPlay,
         ни сервер — ими уже владеет следующее поколение. */
      function cancelled() {
        return !generationCurrent(gen);
      }
      function fail(message, code) {
        if (finished) { return; }
        if (cancelled()) {
          finished = true;
          if (prepareTimer) { window.clearTimeout(prepareTimer); prepareTimer = null; }
          reject(cancelledError());
          return;
        }
        message = safeDiagnosticText(message);
        code = safeDiagnosticText(code || 'PLAYER_PREPARE_FAILED');
        finished = true;
        if (prepareTimer) { window.clearTimeout(prepareTimer); prepareTimer = null; }
        /* Не оставляем подготовительную сессию без heartbeat до серверного reap.
           Подробности пишутся и в client-log, и в обычный orc-журнал. */
        var stateAtFail = currentAvplayState();
        var details = {
          errorCode: code || 'PLAYER_PREPARE_FAILED',
          elapsedMs: nowMs() - startedAt,
          timeoutMs: timeout,
          prepareCallbackReceived: prepared,
          buffering: buffering,
          avplayState: stateAtFail,
          stream: safeStreamUrl(streamUrl)
        };
        playbackDiagnostic('player-prepare-failed', message, details);
        reportError(details.errorCode, message, details);
        stopHeartbeat();
        stopProgress();
        var failedSession = session;
        session = null;
        if (failedSession) {
          ORC.api.stop(failedSession, position).catch(function () { /* best effort */ });
        }
        setState('error', message);
        emit('error', { code: details.errorCode, message: message, position: position });
        /* AVPlay может остаться в OPENING на Tizen 3.0: освобождаем его,
           чтобы следующая попытка смогла открыть поток. */
        stopAvplay();
        if (window.console && console.warn) {
          console.warn('player: подготовка не удалась (' + message + '), состояние AVPlay было ' + (stateAtFail || 'неизвестно'));
        }
        reject(new Error(message));
      }

      function onPrepared() {
        if (finished) { return; }
        if (cancelled()) {
          finished = true;
          if (prepareTimer) { window.clearTimeout(prepareTimer); prepareTimer = null; }
          reject(cancelledError());
          return;
        }
        playbackDiagnostic('player-prepared', 'AVPlay подготовил поток', {
          elapsedMs: nowMs() - startedAt, avplayState: currentAvplayState()
        });
        try {
          prepared = true;
          if (startPositionSec > 0) {
            webapis.avplay.setCurrentTime(Math.floor(startPositionSec * 1000));
          }
          webapis.avplay.play();
          setState('playing');
          playbackDiagnostic('player-play', 'Вызван AVPlay play()', {
            elapsedMs: nowMs() - startedAt, avplayState: currentAvplayState()
          });
        } catch (e) {
          fail('AVPlay play: ' + e.message, 'PLAYER_PLAY_FAILED');
          return;
        }
        finished = true;
        if (prepareTimer) { window.clearTimeout(prepareTimer); prepareTimer = null; }
        resolve(true);
      }

      function onFirstPlaytime() {
        if (!prepared || firstPlaytimeReported) { return; }
        firstPlaytimeReported = true;
        playbackDiagnostic('player-first-playtime', 'AVPlay передал время воспроизведения', {
          elapsedMs: nowMs() - startedAt, avplayState: currentAvplayState()
        });
      }

      function onPrepareError(error) {
        if (finished) { return; }
        if (cancelled()) {
          finished = true;
          if (prepareTimer) { window.clearTimeout(prepareTimer); prepareTimer = null; }
          reject(cancelledError());
          return;
        }
        var code = error && error.name ? error.name : 'AVPLAY_PREPARE_FAILED';
        var message = error && error.message ? error.message : (typeof error === 'string' ? error : 'подготовка отклонена');
        fail('AVPlay prepareAsync: ' + safeDiagnosticText(message), code);
      }

      function onAvplayFailed(error) {
        if (finished) { return; }
        finished = true;
        if (cancelled()) {
          if (prepareTimer) { window.clearTimeout(prepareTimer); prepareTimer = null; }
          reject(cancelledError());
          return;
        }
        if (prepareTimer) { window.clearTimeout(prepareTimer); prepareTimer = null; }
        reject(error);
      }

      prepareTimer = window.setTimeout(function () {
        fail('AVPlay не подготовил поток за ' + (timeout / 1000) + ' с', 'AVPLAY_PREPARE_TIMEOUT');
      }, timeout);

      if (cancelled()) {
        if (prepareTimer) { window.clearTimeout(prepareTimer); prepareTimer = null; }
        reject(cancelledError());
        return;
      }

      try {
        /* Слой показываем ДО open(): к моменту success-callback разметка уже в layout.
           Если элемент плагина не попал в разметку (вариант -NoAvObject) —
           создаём его здесь, чтобы AVPlay нашёл область вывода. */
        ensurePlayerObject();
        videoLayer(true);
        playbackDiagnostic('player-open', 'AVPlay начал открывать поток', {
          stream: safeStreamUrl(streamUrl), timeoutMs: timeout,
          avplayState: currentAvplayState()
        });
        webapis.avplay.open(streamUrl);
        if (webapis.avplay.setDisplayRect) { webapis.avplay.setDisplayRect(0, 0, 1920, 1080); }
        webapis.avplay.setListener(makeListener(onAvplayFailed, function () { return prepared; }, onFirstPlaytime, function () {
          return {
            elapsedMs: nowMs() - startedAt,
            timeoutMs: timeout,
            prepareCallbackReceived: prepared,
            buffering: buffering
          };
        }, gen));
        /* В Tizen prepareAsync принимает success/error callbacks. onprepared —
           не событие setListener; ожидание его оставляло плеер в READY до timeout. */
        webapis.avplay.prepareAsync(onPrepared, onPrepareError);
      } catch (e) {
        fail('AVPlay: ' + e.message);
      }
    });
  }

  /* ---- публичный интерфейс ---- */

  function stopAvplay() {
    if (!avplay()) { videoLayer(false); return; }
    try {
      if (!webapis.avplay.getState || webapis.avplay.getState() !== 'IDLE') {
        webapis.avplay.stop();
      }
    } catch (e) { /* уже остановлен */ }
    try {
      if (webapis.avplay.close) { webapis.avplay.close(); }
    } catch (e) { /* нечего закрывать */ }
    videoLayer(false);
  }

  function startSession(source, opts) {
    opts = opts || {};
    var gen = newGeneration();
    currentSource = source;
    resolvedFileID = source && source.fileId ? source.fileId : 0;
    /* Новый запрос пользователя — начинаем счётчик перестроек заново. */
    switchCount = 0;
    lastSwitchAt = 0;
    playOpts = { audioTrack: opts.audioTrack, subsTrack: opts.subsTrack };
    /* Стартовая позиция: явный 0 — это «с начала», а отсутствие поля — «продолжи
       с сохранённого». Раньше 0 и «не задано» не различались, и кнопка «С начала»
       начинала со старой позиции (ревью 6 §9, rev/2.md X-21). */
    var hasStart = (typeof opts.startPositionSec === 'number');
    var resumeFrom = hasStart ? opts.startPositionSec : 0;
    if (!hasStart) {
      var local = ORC.store.resume(resumeKey(source));
      if (local && local.pos > 5) {
        resumeFrom = local.pos;
        ORC.ui.toast('Продолжаю с ' + ORC.ui.formatTime(local.pos), 'info', 3000);
      }
    }
    setState('preparing', 'Отправляю запрос на сервер…');
    return playWithReadyRetry(source, resumeFrom, opts, 0, gen).then(function (res) {
      if (!generationCurrent(gen)) {
        /* Пока ждали /play, пользователь остановил просмотр или начал другой
           источник. Сессия, которую сервер уже создал, больше никому не нужна:
           закрываем её сразу, иначе она живёт до reap (30 с), греет ffmpeg и
           держит каталог кэша (ревью 2026-10-29, C12/C13). */
        if (res && res.session) {
          ORC.api.stop(res.session, res.startPositionSec || 0).catch(function () {});
        }
        throw cancelledError();
      }
      if (!res || !res.stream) {
        throw new ORC.api.ApiError(500, 'BAD_PLAY_RESPONSE', 'Сервер не вернул поток');
      }
      plan = res;
      session = res.session;
      resolvedFileID = res.fileId || (source && source.fileId) || 0;
      duration = res.durationSec || 0;
      position = (typeof res.startPositionSec === 'number') ? res.startPositionSec : resumeFrom;
      if (ORC.subs && res.subs) { ORC.subs.attach(res.session, res.subs); }
      setState('preparing', res.mode === 'direct' ? 'Готовлю поток…' : 'Подготавливаю поток (' + res.mode + ')…');
      playbackDiagnostic('player-plan', 'Сервер вернул план воспроизведения', {
        mode: res.mode || '', reason: res.reason || '', durationSec: duration,
        fileId: res.fileId || (source && source.fileId) || 0,
        audio: res.audio || [], stream: safeStreamUrl(res.stream)
      });
      /* Keepalive начинается во время подготовки: иначе AVPlay, который ждёт
         редкий Range-кусок, оставляет сессию без heartbeat и сервер удаляет её
         через 30 секунд ещё до нашего таймаута. */
      startHeartbeat();
      return openStream(res.stream, position, prepareTimeoutFor(source, res), gen).then(function () {
        if (!generationCurrent(gen)) { throw cancelledError(); }
        startProgress();
        return plan;
      });
    });
  }

  /* switchMode(reason) — AVPlay не меняет кодек/поток на лету, поэтому жёсткая
     последовательность docs/07 §7 п.7: stop() → POST /play с той же позицией →
     открытие нового потока (open в openStream) → play(). */
  function switchMode(reason) {
    var at = position;
    var src = currentSource;
    if (!src) { return Promise.resolve(false); }
    var gen = newGeneration();
    /* Ограничители: не чаще одного перестроения в 20 с и не больше трёх подряд.
       Дальше честно сообщаем, что поток сам не поднимается, — иначе бесконечная
       карусель stop/open на ТВ. */
    var now = nowMs();
    if (switchCount >= SWITCH_MAX) { return Promise.resolve(false); }
    if (lastSwitchAt && (now - lastSwitchAt) < SWITCH_COOLDOWN_MS) { return Promise.resolve(false); }
    switchCount += 1;
    lastSwitchAt = now;
    ORC.ui.toast('Перестраиваю поток: ' + reason, 'warn');
    stopHeartbeat();
    stopProgress();
    stopAvplay();                             /* avplay.stop() — закрываем старый поток */
    var prev = session;
    session = null;
    if (prev) { ORC.api.stop(prev, at).catch(function () { /* сессия всё равно закрыта */ }); }
    setState('preparing', 'Перестраиваю поток…');

    /* Дорожку и субтитры сохраняем: раньше перестроение сбрасывало выбор
       пользователя на первую дорожку. */
    return requestPlay(src, at, playOpts || {}).then(function (res) {
      if (!generationCurrent(gen)) {
        if (res && res.session) { ORC.api.stop(res.session, at).catch(function () {}); }
        throw cancelledError();
      }
      plan = res;
      session = res.session;
      resolvedFileID = res.fileId || (src && src.fileId) || 0;
      duration = res.durationSec || 0;
      position = res.startPositionSec || at;
      playbackDiagnostic('player-plan', 'Сервер вернул план после перестроения', {
        mode: res.mode || '', reason: res.reason || '', durationSec: duration,
        fileId: res.fileId || (src && src.fileId) || 0,
        stream: safeStreamUrl(res.stream)
      });
      startHeartbeat();
      return openStream(res.stream, position, prepareTimeoutFor(src, res), gen); /* новый поток на той же позиции */
    }).then(function () {
      if (!generationCurrent(gen)) { throw cancelledError(); }
      startProgress();
      return true;
    }).catch(function (err) {
      if (err && err.code === 'PLAYER_CANCELLED') { throw err; }
      if (state !== 'error') {
        setState('error', ORC.err(err));
        ORC.ui.toast('Не удалось перестроить поток: ' + ORC.err(err), 'error');
      }
      throw err;
    });
  }

  function seekTo(targetSec) {
    if (!avplay() || !session) { return Promise.resolve(false); }
    /* Поколение запоминается ДО любых ожиданий: если за время seek плеер
       закроют или перестроят (close/новый start), позднее завершение перемотки
       не должно воскрешать состояние мёртвой сессии (ревью C13, 2026-10-31). */
    var gen = playGen;
    /* Номер этой перемотки: всё, что сработает позже, сверяется с seekSeq —
       актуальной остаётся только самая свежая перемотка. */
    var mySeq = (seekSeq += 1);
    var target = Math.max(0, Math.min(targetSec, duration > 0 ? duration - 1 : targetSec));
    var tries = 0;
    /* Пауза запоминается ДО setState('buffering'): иначе в финальном .then
       state уже 'buffering', условие «было паузе» не срабатывало, и seek на
       паузе запускал воспроизведение (ревью 2026-10-29, C13). */
    var wasPaused = state === 'paused';

    function attempt() {
      tries += 1;
      return new Promise(function (resolve) {
        var done = false;
        /* Ожидание запоминается локально: глобальный seekWaiter мог уже
           перейти к НОВОЙ перемотке, и старое продолжение не вправе его
           обнулять — иначе первое событие времени новой перемотки теряется,
           и она тратит лишний повтор (C13, 2026-10-31). */
        var waiter = function (pos) {
          if (done) { return; }
          if (Math.abs(pos - target) <= 2) {
            done = true;
            if (seekWaiter === waiter) { seekWaiter = null; }
            position = pos;
            resolve(true);
          }
        };
        /* Вытесненная (или мёртвая) перемотка не трогает плеер и не затирает
           ожидание более новой: её повтор не должен дёргать setCurrentTime
           и откатывать свежую позицию (C13, ревью Arena-7169 2026-11-03). */
        if (mySeq !== seekSeq || !generationCurrent(gen)) {
          resolve(false);
          return;
        }
        seekWaiter = waiter;
        try {
          webapis.avplay.setCurrentTime(Math.floor(target * 1000));
        } catch (e) {
          if (seekWaiter === waiter) { seekWaiter = null; }
          resolve(false);
          return;
        }
        window.setTimeout(function () {
          if (done) { return; }
          done = true;
          if (seekWaiter === waiter) { seekWaiter = null; }
          if (tries < SEEK_TRIES && generationCurrent(gen) && mySeq === seekSeq) {
            resolve(attempt());
          } else {
            resolve(false);
          }
        }, SEEK_RETRY_MS);
      });
    }

    setState('buffering', 'Перематываю…');
    return attempt().then(function (ok) {
      if (!generationCurrent(gen)) {
        /* Плеер закрыт/перестроен, пока шла перемотка: состояние не трогаем —
           иначе экран «playing» с session=null (ревью C13, 2026-10-31). */
        return false;
      }
      if (mySeq !== seekSeq) {
        /* Нас вытеснила более новая перемотка: состояние и пауза — её,
           старое завершение не должно ни переключать state, ни дёргать pause
           (C13, ревью Arena-7169 2026-11-03). */
        return false;
      }
      setState(wasPaused ? 'paused' : 'playing');
      if (wasPaused) {
        /* AVPlay после setCurrentTime может сам перейти в PLAYING — возвращаем паузу. */
        try { webapis.avplay.pause(); } catch (e) { /* уже на паузе */ }
      }
      if (ok) { emit('time', { position: position, duration: duration }); }
      return ok;
    });
  }

  function close(reason) {
    /* Останавливаем поколение ДО любых действий: всё, что сейчас летит
       (ответ /play, prepareAsync, таймеры), станет устаревшим и не сможет
       заново открыть поток после выхода из плеера (ревью 2026-10-29, C13). */
    newGeneration();
    /* Ожидающий seek принадлежит закрытой сессии: снимаем его здесь, иначе
       поздний oncurrentplaytime/таймер может вернуть state в playing/paused. */
    seekWaiter = null;
    stopHeartbeat();
    stopProgress();
    saveLocalPosition();
    var at = position;
    var prev = session;
    session = null;
    stopAvplay();
    setState('idle', reason || '');
    /* stop отправляем и на нулевой позиции: иначе сессия и ffmpeg живут до
       серверного Reap (30 с), а панель показывает «сейчас играет» (ревью 10, п.5.3). */
    if (prev) {
      ORC.api.stop(prev, at > 0 ? at : 0).catch(function () { /* оффлайн-остановка не критична */ });
    }
    if (ORC.subs) { ORC.subs.clear(); }
    return Promise.resolve(true);
  }

  ORC.player = {
    HEARTBEAT_MS: HEARTBEAT_MS,
    AVPLAY_ERRORS: AVPLAY_ERRORS,

    /* ensureOutputElement() — создать элемент плагина AVPlay, если его нет в
       разметке (вариант сборки -NoAvObject). Возвращает true, если элемент есть.
       Вызывается и перед avplay.open(); наружу — для диагностики и харнесса. */
    ensureOutputElement: function () { return !!ensurePlayerObject(); },

    /* start(source, opts) — основной вход: {type:'file'|'torrent', id|hash+fileId}. */
    start: function (source, opts) {
      if (!avplay()) {
        ORC.ui.toast('Плеер доступен только на телевизоре (нет webapis.avplay)', 'error');
        return Promise.reject(new Error('AVPlay недоступен'));
      }
      /* Прежняя сессия закрывается ПЕРЕД новым /play: прямой stopAvplay()
         оставлял серверную сессию, ffmpeg и запись истории открытыми, а панель
         показывала «играет» старый источник (ревью 2026-10-29, C12).
         close() сохраняет локальную позицию, отправляет /stop и только потом
         начинается новый запуск. */
      close('switch');
      return startSession(source, opts || {});
    },

    pause: function () {
      if (!avplay()) { return false; }
      try {
        webapis.avplay.pause();
        setState('paused');
        return true;
      } catch (e) {
        return false;
      }
    },

    resume: function () {
      if (!avplay()) { return false; }
      try {
        webapis.avplay.play();
        setState('playing');
        return true;
      } catch (e) {
        return false;
      }
    },

    togglePause: function () {
      return state === 'paused' ? ORC.player.resume() : ORC.player.pause();
    },

    seek: seekTo,

    /* seekBy(deltaSec) — кнопки -15/-10/+10/+30. */
    seekBy: function (deltaSec) {
      return seekTo(position + deltaSec);
    },

    switchMode: switchMode,
    close: close,

    /* stop() — пользователь вышел из плеера. */
    stop: function () { return close('user'); },

    state: function () { return state; },
    session: function () { return session; },
    plan: function () { return plan; },
    /* source() — источник текущей сессии ({type,id,hash,fileId}): он нужен, чтобы
       перезапустить тот же поток (смена дорожки, next/prev из панели). */
    source: function () { return currentSource; },
    position: function () { return position; },
    duration: function () { return duration; },
    buffered: function () { return buffered; },
    setBuffered: function (v) { buffered = Number(v) || 0; },
    setDroppedFrames: function (v) { dropped = Number(v) || 0; },
    droppedFrames: function () { return dropped; },
    isBuffering: function () { return buffering; },
    humanError: humanError,

    /* on(kind, fn) — kind: state|time|error|ended|buffer. Возвращает функцию отписки. */
    on: function (kind, fn) {
      if (!listeners[kind]) { listeners[kind] = []; }
      listeners[kind].push(fn);
      return function off() {
        var i = listeners[kind].indexOf(fn);
        if (i >= 0) { listeners[kind].splice(i, 1); }
      };
    }
  };
}());
