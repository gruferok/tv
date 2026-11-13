/* js/player.js — обёртка над webapis.avplay (docs/07 §7).
   Жизненный цикл: POST /play → open → setListener → prepareAsync(success,error) →
   seekTo(ms, ok, err) при необходимости → play; heartbeat каждые 10 с; seek под
   защитой seekSeq и oncurrentplaytime; смена режима — это stop() → новый /play →
   open() (AVPlay не меняет кодек/поток на лету). */
(function () {
  var ORC = (window.ORC = window.ORC || {});

  var HEARTBEAT_MS = 10000;
  var PROGRESS_EVERY_MS = 30000;
  var PREPARE_TIMEOUT_MS = 20000;
  /* Торрентный Range может ждать редкий кусок: не обрываем AVPlay раньше
     серверной сессии, но обычные локальные потоки оставляем с быстрым таймаутом. */
  var TORRENT_PREPARE_TIMEOUT_MS = 60000;
  var SEEK_RETRY_MS = 500;
  var SEEK_CALLBACK_TIMEOUT_MS = 1500;
  var SEEK_TRIES = 3;
  var RESUME_SEEK_MIN_SEC = 5;
  var EXPLICIT_SEEK_MIN_SEC = 0.5;
  var READY_RETRY_MS = 4000;      /* повтор /play при 424 SOURCE_NOT_READY */
  var READY_MAX_MS = 40000;
  /* Защита от «карусели режимов»: сервер может советовать switch_mode, но AVPlay
     не меняет поток на лету, поэтому каждое переключение — полный перезапуск
     плеера. Раньше совет принимался без ограничений, и при ложном сигнале
     (сервер считал неизвестный буфер голоданием) поток перезапускался каждые
     10 с — на экране это выглядит как чёрный экран. */
  var SWITCH_COOLDOWN_MS = 20000;
  var SWITCH_MAX = 3;
  var NO_VIDEO_CHECK_MS = 3000;   /* порог продвижения playtime для проверки дорожки VIDEO */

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
  var position = 0;           /* последняя известная логическая позиция фильма, сек */
  var baseOffset = 0;         /* серверное смещение начала потока (ffmpeg -ss), сек */
  var duration = 0;
  var buffered = 0;
  var dropped = 0;
  var buffering = false;
  var heartbeatTimer = null;
  var progressTimer = null;
  var lastTimeTick = 0;
  var seekWaiter = null;
  var seekTimer = null;
  var seekAbort = null;
  var seekSeq = 0;
  var seekReopening = false;
  var pausedBeforeSeek = null;
  var deferredResume = null;
  var prepareTimer = null;
  var avplayAvailable = null;
  var currentSource = null;
  var resolvedFileID = 0;
  var playOpts = null;        /* дорожка/субтитры исходного запроса — переживают switchMode */
  var switchCount = 0;
  var lastSwitchAt = 0;
  var autoEscalated = false;  /* не более 1 автоэскалации NO_VIDEO_TRACK за один start() */
  var videoChecked = false;
  var playtimeStartMs = null;
  var streamCompleted = false;/* защита #16: после onstreamcompleted close() не перезаписывает resume */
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

  /* nextSeekSeq() — новое поколение перемотки: сбрасывает старый seekWaiter и
     таймер ретрая и завершает вытесненное ожидание без влияния на новую перемотку. */
  function nextSeekSeq() {
    seekSeq += 1;
    if (seekTimer) {
      window.clearTimeout(seekTimer);
      seekTimer = null;
    }
    seekWaiter = null;
    if (seekAbort) {
      var abortFn = seekAbort;
      seekAbort = null;
      abortFn();
    }
    return seekSeq;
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

  function parseExtraInfo(raw) {
    if (!raw) { return null; }
    if (typeof raw === 'object') { return raw; }
    if (typeof raw === 'string') {
      try { return JSON.parse(raw); } catch (e) { return null; }
    }
    return null;
  }

  /* detectMissingVideoReason() — безопасный детектор «звук идёт, видео нет».
     На стабах без getTotalTrackInfo() и на пустых массивах возвращает ''. */
  function detectMissingVideoReason() {
    if (!avplay() || typeof webapis.avplay.getTotalTrackInfo !== 'function') { return ''; }
    var tracks;
    try {
      tracks = webapis.avplay.getTotalTrackInfo();
    } catch (e) {
      return '';
    }
    if (!tracks || !tracks.length) { return ''; }
    var hasAudio = false;
    var hasVideo = false;
    var i;
    for (i = 0; i < tracks.length; i += 1) {
      var t = tracks[i] && tracks[i].type ? String(tracks[i].type).toUpperCase() : '';
      if (t === 'AUDIO') { hasAudio = true; }
      if (t === 'VIDEO') { hasVideo = true; }
    }
    if (!hasAudio) { return ''; }
    if (!hasVideo) { return 'в getTotalTrackInfo есть AUDIO, но отсутствует VIDEO'; }
    if (typeof webapis.avplay.getCurrentStreamInfo === 'function') {
      var streams;
      try {
        streams = webapis.avplay.getCurrentStreamInfo();
      } catch (e2) {
        return '';
      }
      if (streams && streams.length) {
        for (i = 0; i < streams.length; i += 1) {
          var s = streams[i];
          var st = s && s.type ? String(s.type).toUpperCase() : '';
          if (st === 'VIDEO') {
            var extra = parseExtraInfo(s.extra_info);
            if (extra) {
              var wRaw = extra.Width !== undefined ? extra.Width : extra.width;
              var hRaw = extra.Height !== undefined ? extra.Height : extra.height;
              if (wRaw !== undefined && hRaw !== undefined && wRaw !== '' && hRaw !== '' &&
                  Number(wRaw) === 0 && Number(hRaw) === 0) {
                return 'дорожка VIDEO имеет нулевой кадр 0x0 в getCurrentStreamInfo';
              }
            }
          }
        }
      }
    }
    return '';
  }

  function checkAudioWithoutVideo(ms, gen) {
    if (autoEscalated || videoChecked) { return; }
    if (!plan || plan.mode === 'transcode') { return; }
    if (state !== 'playing' || buffering || seekWaiter) {
      playtimeStartMs = null;
      return;
    }
    var curMs = Number(ms) || 0;
    if (playtimeStartMs === null || curMs < playtimeStartMs) {
      playtimeStartMs = curMs;
      return;
    }
    if ((curMs - playtimeStartMs) < NO_VIDEO_CHECK_MS) { return; }
    videoChecked = true;
    var why = detectMissingVideoReason();
    if (!why || (gen !== undefined && !generationCurrent(gen))) { return; }
    autoEscalated = true;
    var diagDetails = {
      code: 'NO_VIDEO_AUTO_TRANSCODE',
      reason: why,
      session: session || '',
      mode: plan ? plan.mode : '',
      positionSec: position
    };
    reportError('NO_VIDEO_TRACK', why, diagDetails);
    try {
      if (ORC.boot && ORC.boot.report) {
        ORC.boot.report('player', 'NO_VIDEO_AUTO_TRANSCODE: ' + why, JSON.stringify(diagDetails));
      }
    } catch (e) { /* диагностика не должна мешать перестроению */ }
    switchMode('нет видео — включаю транскод', 'transcode', true).catch(function () {});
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
        position = baseOffset + ((ms || 0) / 1000);
        if (onFirstPlaytime) { onFirstPlaytime(); }
        if (seekWaiter) { seekWaiter(position); }
        checkAudioWithoutVideo(ms, gen);
        /* на экране обновляем прогресс не чаще 1 Гц — экономим CPU ТВ */
        if (nowMs() - lastTimeTick > 1000) {
          lastTimeTick = nowMs();
          emit('time', { position: position, duration: duration });
        }
      },
      onstreamcompleted: function () {
        if (stale()) { return; }
        streamCompleted = true;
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
    if (source.type === 'online') { return 'o:' + (source.url || source.browserId || ''); }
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
    if (opts && opts.forceMode) { req.forceMode = opts.forceMode; }
    var quality = (opts && opts.quality) ||
      (ORC.store && ORC.store.settings && ORC.store.settings() && ORC.store.settings().quality) || '';
    if (quality) { req.quality = quality; }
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
          switchMode(res.reason || 'сервер просит другой режим', res.mode);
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
    if (!key) { return; }
    if (streamCompleted) {
      ORC.store.clearResume(key);
      return;
    }
    if (position <= 0) { return; }
    if (duration > 0 && position > duration - 30) {
      ORC.store.clearResume(key);   /* почти досмотрели — «продолжить» не нужно */
      return;
    }
    ORC.store.setResume(key, position, duration);
  }

  /* ---- открытие/переоткрытие сессии ---- */

  function openStream(streamUrl, clientSeekSec, timeoutMs, gen, isExplicitSeek, existingSeekSeq) {
    if (gen === undefined) { gen = playGen; }
    var targetClientSeek = Math.max(0, Number(clientSeekSec) || 0);
    var seekThreshold = isExplicitSeek ? EXPLICIT_SEEK_MIN_SEC : RESUME_SEEK_MIN_SEC;
    deferredResume = null;
    videoChecked = false;
    playtimeStartMs = null;
    if (!avplay()) {
      setState('error', 'AVPlay недоступен (запустите приложение на телевизоре)');
      emit('error', { code: 'NO_AVPLAY', message: 'AVPlay недоступен', position: baseOffset + targetClientSeek });
      return Promise.reject(new ORC.api.ApiError(0, 'NO_AVPLAY', 'AVPlay недоступен'));
    }
    buffering = false;
    return new Promise(function (resolve, reject) {
      var finished = false;
      var prepared = false;
      var firstPlaytimeReported = false;
      var startedAt = nowMs();
      var timeout = timeoutMs || PREPARE_TIMEOUT_MS;
      var resumeGuardTimer = null;

      function clearResumeGuardTimer() {
        if (resumeGuardTimer) {
          window.clearTimeout(resumeGuardTimer);
          resumeGuardTimer = null;
        }
      }

      /* Запуск отменён (stop/новый старт/перестроение): не трогаем ни AVPlay,
         ни сервер — ими уже владеет следующее поколение. */
      function cancelled() {
        return !generationCurrent(gen);
      }
      function fail(message, code) {
        if (finished) { return; }
        clearResumeGuardTimer();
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
        prepared = true;
        if (prepareTimer) { window.clearTimeout(prepareTimer); prepareTimer = null; }
        playbackDiagnostic('player-prepared', 'AVPlay подготовил поток', {
          elapsedMs: nowMs() - startedAt, avplayState: currentAvplayState()
        });

        var playStarted = false;
        function startAvplay() {
          if (playStarted || finished) { return; }
          playStarted = true;
          if (cancelled()) {
            finished = true;
            reject(cancelledError());
            return;
          }
          try {
            webapis.avplay.play();
            setState('playing');
            playbackDiagnostic('player-play', 'Вызван AVPlay play()', {
              elapsedMs: nowMs() - startedAt, avplayState: currentAvplayState(),
              positionSec: position, baseOffsetSec: baseOffset
            });
          } catch (e) {
            fail('AVPlay play: ' + e.message, 'PLAYER_PLAY_FAILED');
            return;
          }
          finished = true;
          resolve(true);
        }

        if (targetClientSeek <= seekThreshold) {
          startAvplay();
          return;
        }

        var mySeekSeq = (typeof existingSeekSeq === 'number') ? existingSeekSeq : nextSeekSeq();
        var seekSettled = false;

        function reportResumeFallback(reason) {
          if (ORC.boot && ORC.boot.report) {
            ORC.boot.report('player', 'SEEK_RESUME_FALLBACK: ' + safeDiagnosticText(reason), JSON.stringify({
              code: 'SEEK_RESUME_FALLBACK',
              where: 'onPrepared',
              reason: safeDiagnosticText(reason),
              clientSeekSec: targetClientSeek,
              baseOffsetSec: baseOffset
            }));
          }
        }

        function onResumeFallback(reason) {
          if (seekSettled) { return; }
          seekSettled = true;
          clearResumeGuardTimer();
          if (cancelled()) {
            startAvplay();
            return;
          }
          if (mySeekSeq === seekSeq) {
            position = baseOffset;
            deferredResume = { sec: targetClientSeek, seq: mySeekSeq, gen: gen };
            reportResumeFallback(reason);
          }
          /* Нефатальный откат: если seekTo отказал или повис, обязательно запускаем
             воспроизведение с 0:00 вместо аварийного PLAYER_PLAY_FAILED. */
          startAvplay();
        }

        if (typeof webapis.avplay.seekTo !== 'function') {
          onResumeFallback('seekTo unavailable');
          return;
        }

        resumeGuardTimer = window.setTimeout(function () {
          onResumeFallback('timeout');
        }, SEEK_CALLBACK_TIMEOUT_MS);

        try {
          webapis.avplay.seekTo(
            Math.floor(targetClientSeek * 1000),
            function () {
              if (seekSettled) { return; }
              seekSettled = true;
              clearResumeGuardTimer();
              if (!cancelled() && mySeekSeq === seekSeq) {
                position = baseOffset + targetClientSeek;
              }
              startAvplay();
            },
            function (err) {
              var msg = err && err.message ? err.message : (err && err.name ? err.name : String(err || 'error'));
              onResumeFallback('errorCallback: ' + msg);
            }
          );
        } catch (seekErr) {
          onResumeFallback('throw: ' + (seekErr && seekErr.message ? seekErr.message : String(seekErr)));
        }
      }

      function onFirstPlaytime() {
        if (!prepared || firstPlaytimeReported) { return; }
        firstPlaytimeReported = true;
        playbackDiagnostic('player-first-playtime', 'AVPlay передал время воспроизведения', {
          elapsedMs: nowMs() - startedAt, avplayState: currentAvplayState()
        });
        /* Одна аккуратная попытка догнать сохранённую позицию, если seekTo в READY
           отказал или повис по таймауту. Ошибка здесь полностью игнорируется. */
        if (deferredResume && deferredResume.gen === gen && deferredResume.seq === seekSeq &&
            typeof webapis.avplay.seekTo === 'function') {
          var retrySec = deferredResume.sec;
          var retrySeq = deferredResume.seq;
          deferredResume = null;
          try {
            webapis.avplay.seekTo(
              Math.floor(retrySec * 1000),
              function () {
                if (generationCurrent(gen) && seekSeq === retrySeq) {
                  position = baseOffset + retrySec;
                }
              },
              function () {}
            );
          } catch (eRetry) { /* best effort */ }
        }
      }

      function onPrepareError(error) {
        if (finished) { return; }
        clearResumeGuardTimer();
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
        clearResumeGuardTimer();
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
    nextSeekSeq();
    seekReopening = false;
    pausedBeforeSeek = null;
    baseOffset = 0;
    streamCompleted = false;
    currentSource = source;
    resolvedFileID = source && source.fileId ? source.fileId : 0;
    /* Новый запрос пользователя — начинаем счётчик перестроек заново. */
    switchCount = 0;
    lastSwitchAt = 0;
    autoEscalated = false;
    playOpts = { audioTrack: opts.audioTrack, subsTrack: opts.subsTrack, forceMode: opts.forceMode };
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
      baseOffset = Number(res.baseOffsetSec) || 0;
      position = (typeof res.startPositionSec === 'number') ? res.startPositionSec : resumeFrom;
      var clientSeekSec = Math.max(0, position - baseOffset);
      if (ORC.subs && res.subs) { ORC.subs.attach(res.session, res.subs); }
      setState('preparing', res.mode === 'direct' ? 'Готовлю поток…' : 'Подготавливаю поток (' + res.mode + ')…');
      playbackDiagnostic('player-plan', 'Сервер вернул план воспроизведения', {
        mode: res.mode || '', reason: res.reason || '', durationSec: duration,
        baseOffsetSec: baseOffset, clientSeekSec: clientSeekSec,
        fileId: res.fileId || (source && source.fileId) || 0,
        audio: res.audio || [], stream: safeStreamUrl(res.stream)
      });
      /* Keepalive начинается во время подготовки: иначе AVPlay, который ждёт
         редкий Range-кусок, оставляет сессию без heartbeat и сервер удаляет её
         через 30 секунд ещё до нашего таймаута. */
      startHeartbeat();
      return openStream(res.stream, clientSeekSec, prepareTimeoutFor(source, res), gen, false).then(function () {
        if (!generationCurrent(gen)) { throw cancelledError(); }
        startProgress();
        return plan;
      });
    });
  }

  /* switchMode(reason, targetMode, bypassCooldown) — AVPlay не меняет кодек/поток на лету,
     поэтому жёсткая последовательность docs/07 §7 п.7: stop() → POST /play с той же
     позицией и forceMode → открытие нового потока (open в openStream) → play(). */
  function switchMode(reason, targetMode, bypassCooldown) {
    var at = position;
    var src = currentSource;
    if (!src) { return Promise.resolve(false); }
    var curMode = (plan && plan.mode) ? plan.mode : 'direct';
    var nextMode = targetMode || (curMode === 'direct' ? 'remux' : 'transcode');
    var gen = newGeneration();
    /* Ограничители: не чаще одного перестроения в 20 с и не больше трёх подряд.
       Дальше честно сообщаем, что поток сам не поднимается, — иначе бесконечная
       карусель stop/open на ТВ. */
    var now = nowMs();
    if (switchCount >= SWITCH_MAX) { return Promise.resolve(false); }
    if (!bypassCooldown && lastSwitchAt && (now - lastSwitchAt) < SWITCH_COOLDOWN_MS) { return Promise.resolve(false); }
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

    /* Дорожку, субтитры и повышенный forceMode сохраняем при перестроении. */
    var nextOpts = {
      audioTrack: playOpts ? playOpts.audioTrack : undefined,
      subsTrack: playOpts ? playOpts.subsTrack : undefined,
      forceMode: nextMode
    };
    playOpts = nextOpts;
    return requestPlay(src, at, playOpts).then(function (res) {
      if (!generationCurrent(gen)) {
        if (res && res.session) { ORC.api.stop(res.session, at).catch(function () {}); }
        throw cancelledError();
      }
      plan = res;
      session = res.session;
      resolvedFileID = res.fileId || (src && src.fileId) || 0;
      duration = res.durationSec || 0;
      baseOffset = Number(res.baseOffsetSec) || 0;
      position = (typeof res.startPositionSec === 'number') ? res.startPositionSec : at;
      var clientSeekSec = Math.max(0, position - baseOffset);
      playbackDiagnostic('player-plan', 'Сервер вернул план после перестроения', {
        mode: res.mode || '', reason: res.reason || '', durationSec: duration,
        baseOffsetSec: baseOffset, clientSeekSec: clientSeekSec,
        fileId: res.fileId || (src && src.fileId) || 0,
        stream: safeStreamUrl(res.stream)
      });
      startHeartbeat();
      return openStream(res.stream, clientSeekSec, prepareTimeoutFor(src, res), gen, true); /* новый поток на той же позиции */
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
    if (!avplay() || (!session && !seekReopening)) { return Promise.resolve(false); }
    streamCompleted = false;
    var target = Math.max(0, Math.min(targetSec, duration > 0 ? duration - 1 : targetSec));
    /* Пауза запоминается ДО setState('buffering'), и сохраняется при серии
       быстрых перемоток подряд, когда второй seek приходит уже при state='buffering'. */
    if (pausedBeforeSeek === null) {
      pausedBeforeSeek = (state === 'paused');
    }
    playtimeStartMs = null;
    var mySeekSeq = nextSeekSeq();

    /* Для не-direct потоков (скользящее окно ffmpeg HLS или GST) переоткрываем
       сессию на сервере с новой позицией под защитой playGen и seekSeq. */
    if (plan && plan.mode && plan.mode !== 'direct' && currentSource) {
      var src = currentSource;
      var reopenGen = newGeneration();
      seekReopening = true;
      stopHeartbeat();
      stopProgress();
      stopAvplay();
      var prev = session;
      session = null;
      if (prev) {
        ORC.api.stop(prev, position).catch(function () { /* best effort */ });
      }
      setState('buffering', 'Перематываю…');
      return requestPlay(src, target, playOpts || {}).then(function (newPlan) {
        if (!generationCurrent(reopenGen) || mySeekSeq !== seekSeq) {
          if (newPlan && newPlan.session) {
            ORC.api.stop(newPlan.session, target).catch(function () {});
          }
          return false;
        }
        if (!newPlan || !newPlan.stream) {
          throw new ORC.api.ApiError(500, 'BAD_PLAY_RESPONSE', 'Сервер не вернул поток');
        }
        plan = newPlan;
        session = newPlan.session;
        resolvedFileID = newPlan.fileId || (src && src.fileId) || 0;
        if (newPlan.durationSec) { duration = newPlan.durationSec; }
        baseOffset = Number(newPlan.baseOffsetSec) || 0;
        position = target;
        if (ORC.subs && newPlan.subs) { ORC.subs.attach(newPlan.session, newPlan.subs); }
        startHeartbeat();
        var streamSeek = Math.max(0, target - baseOffset);
        return openStream(newPlan.stream, streamSeek, prepareTimeoutFor(src, newPlan), reopenGen, true, mySeekSeq).then(function () {
          if (!generationCurrent(reopenGen) || mySeekSeq !== seekSeq) { return false; }
          seekReopening = false;
          var restorePause = pausedBeforeSeek === true;
          pausedBeforeSeek = null;
          setState(restorePause ? 'paused' : 'playing');
          if (restorePause) {
            try { webapis.avplay.pause(); } catch (e) { /* уже на паузе */ }
          }
          startProgress();
          emit('time', { position: position, duration: duration });
          return true;
        });
      }).catch(function (err) {
        if (!generationCurrent(reopenGen) || mySeekSeq !== seekSeq) { return false; }
        seekReopening = false;
        pausedBeforeSeek = null;
        if (err && err.code === 'PLAYER_CANCELLED') { return false; }
        if (state !== 'error') {
          setState('error', ORC.err(err));
        }
        return false;
      });
    }

    /* Поколение запоминается ДО любых ожиданий: если за время seek плеер
       закроют или перестроят (close/новый start), позднее завершение перемотки
       не должно воскрешать состояние мёртвой сессии (ревью C13, 2026-10-31). */
    var gen = playGen;
    var tries = 0;

    function attempt() {
      if (!generationCurrent(gen) || mySeekSeq !== seekSeq) {
        return Promise.resolve(false);
      }
      tries += 1;
      return new Promise(function (resolve) {
        var done = false;
        var attemptTimer = null;

        function clearAttemptTimer() {
          if (attemptTimer) {
            window.clearTimeout(attemptTimer);
            if (seekTimer === attemptTimer) { seekTimer = null; }
            attemptTimer = null;
          }
        }

        function finishAttempt(ok, newPos) {
          if (done) { return; }
          done = true;
          clearAttemptTimer();
          if (seekWaiter === waiter) { seekWaiter = null; }
          if (seekAbort === abortAttempt) { seekAbort = null; }
          if (!generationCurrent(gen) || mySeekSeq !== seekSeq) {
            resolve(false);
            return;
          }
          if (ok && typeof newPos === 'number') {
            position = newPos;
          }
          resolve(ok);
        }

        function abortAttempt() {
          finishAttempt(false);
        }

        function retryAfterDelay() {
          if (done) { return; }
          done = true;
          clearAttemptTimer();
          if (seekWaiter === waiter) { seekWaiter = null; }
          if (seekAbort === abortAttempt) { seekAbort = null; }
          if (tries < SEEK_TRIES && generationCurrent(gen) && mySeekSeq === seekSeq) {
            var retryAbort = function () { resolve(false); };
            seekAbort = retryAbort;
            var retryHandle = window.setTimeout(function () {
              if (seekTimer === retryHandle) { seekTimer = null; }
              if (seekAbort === retryAbort) { seekAbort = null; }
              if (!generationCurrent(gen) || mySeekSeq !== seekSeq) {
                resolve(false);
                return;
              }
              resolve(attempt());
            }, SEEK_RETRY_MS);
            seekTimer = retryHandle;
          } else {
            resolve(false);
          }
        }

        var waiter = function (pos) {
          if (done) { return; }
          if (Math.abs(pos - target) <= 2) {
            finishAttempt(true, pos);
          }
        };
        seekWaiter = waiter;
        seekAbort = abortAttempt;

        if (typeof webapis.avplay.seekTo !== 'function') {
          finishAttempt(false);
          return;
        }

        attemptTimer = window.setTimeout(function () {
          if (done) { return; }
          done = true;
          if (attemptTimer && seekTimer === attemptTimer) { seekTimer = null; }
          attemptTimer = null;
          if (seekWaiter === waiter) { seekWaiter = null; }
          if (seekAbort === abortAttempt) { seekAbort = null; }
          if (tries < SEEK_TRIES && generationCurrent(gen) && mySeekSeq === seekSeq) {
            resolve(attempt());
          } else {
            resolve(false);
          }
        }, SEEK_CALLBACK_TIMEOUT_MS);
        seekTimer = attemptTimer;

        try {
          webapis.avplay.seekTo(
            Math.floor(Math.max(0, target - baseOffset) * 1000),
            function () {
              finishAttempt(true, target);
            },
            function () {
              retryAfterDelay();
            }
          );
        } catch (e) {
          finishAttempt(false);
        }
      });
    }

    setState('buffering', 'Перематываю…');
    return attempt().then(function (ok) {
      if (!generationCurrent(gen) || mySeekSeq !== seekSeq) {
        /* Плеер закрыт, перестроен или вытеснен новой перемоткой: состояние не трогаем. */
        return false;
      }
      var restorePause = pausedBeforeSeek === true;
      pausedBeforeSeek = null;
      setState(restorePause ? 'paused' : 'playing');
      if (restorePause) {
        /* AVPlay после seekTo может сам перейти в PLAYING — возвращаем паузу. */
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
    nextSeekSeq();
    seekReopening = false;
    pausedBeforeSeek = null;
    deferredResume = null;
    stopHeartbeat();
    stopProgress();
    saveLocalPosition();
    var at = position;
    var prev = session;
    session = null;
    baseOffset = 0;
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
        pausedBeforeSeek = null;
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
        pausedBeforeSeek = null;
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
