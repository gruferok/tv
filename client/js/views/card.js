/* views/card.js — карточка фильма/сериала (docs/07 §5): постер, описание, источники.
   Источник — файл на ПК или файл внутри раздачи; OK запускает просмотр,
   TOOLS показывает дорожки (аудио/субтитры), если сервер их уже проанализировал. */
(function () {
  var ORC = window.ORC;

  ORC.app.register('card', function (params) {
    var media = null;
    var sources = [];
    var list = null;
    /* alive: отложенный ответ каталога не перерисовывает слой после ухода
       (ревью: гонка монтирования, харнесс tools/test-view-lifecycle.js). */
    var alive = false;

    function sourceLabel(s) {
      var parts = [];
      if (s.type === 'file') {
        parts.push('файл');
        if (s.path) { parts.push(String(s.path).split(/[\\\/]/).pop()); }
      } else {
        parts.push('раздача');
        if (s.title) { parts.push(s.title); }
      }
      if (s.vcodec) { parts.push(s.vcodec.toUpperCase()); }
      if (s.acodec) { parts.push(s.acodec.toUpperCase()); }
      if (s.hdr && s.hdr !== 'none') { parts.push(s.hdr.toUpperCase()); }
      if (s.bitrateMbps) { parts.push(s.bitrateMbps + ' Мбит/с'); }
      if (s.seeds !== undefined && s.seeds !== null) { parts.push('сиды ' + s.seeds); }
      if (s.size) { parts.push(ORC.ui.formatSize(s.size)); }
      return parts.join(' · ');
    }

    function render(layer) {
      ORC.ui.clear(layer);
      var screen = ORC.ui.el('div', 'screen');
      var title = media && media.title
        ? (media.title + (media.year ? ' (' + media.year + ')' : ''))
        : 'Карточка';
      screen.appendChild(ORC.ui.el('div', 'screen-title', title));

      var sub = [];
      if (media && media.rating) { sub.push('рейтинг ' + media.rating); }
      if (media && media.runtimeSec) { sub.push(ORC.ui.formatTime(media.runtimeSec)); }
      if (media && media.kind) { sub.push(media.kind); }
      screen.appendChild(ORC.ui.el('div', 'screen-subtitle', sub.join(' · ')));

      var rowBox = ORC.ui.el('div', 'row');
      var cover = ORC.ui.el('div', 'cover');
      if (media && media.poster) { cover.style.backgroundImage = 'url(' + ORC.api.art(media.poster) + ')'; }
      rowBox.appendChild(cover);

      var right = ORC.ui.el('div', 'col');
      right.style.width = '1300px';
      right.style.marginLeft = '40px';
      right.appendChild(ORC.ui.el('div', 'screen-subtitle', (media && media.overview) || 'Описание появится после Sprint 4 (каталог TMDB).'));
      var box = ORC.ui.el('div', 'list');
      right.appendChild(box);
      rowBox.appendChild(right);
      screen.appendChild(rowBox);
      layer.appendChild(screen);

      list = ORC.ui.List(box, {
        id: 'card-sources',
        window: 10,
        emptyText: 'Источников пока нет: файл не найден на диске и раздача не добавлена',
        render: function (s) {
          var node = ORC.ui.el('div', '');
          node.appendChild(ORC.ui.el('span', '', (s.type === 'file' ? '🗂  ' : '🧲  ') + sourceLabel(s)));
          node.appendChild(ORC.ui.el('div', 'item-meta', s.path || s.title || ''));
          return node;
        },
        onEnter: function (s) { play(s); },
        onKey: function (code, s) { return hotkeys(code, s); }
      });
      ORC.focus.push(list.group);
      list.setItems(sources);
      ORC.focus.focusFirst();
    }

    function play(s) {
      if (!s) { return; }
      if (s.type === 'file' && s.id) {
        ORC.playback.start({ type: 'file', id: s.id }, { title: media ? media.title : '' });
        return;
      }
      if (s.type === 'torrent' && s.hash) {
        ORC.playback.start({ type: 'torrent', hash: s.hash, fileId: s.fileId || 0 },
          { title: media ? media.title : s.title });
        return;
      }
      ORC.ui.toast('У источника нет идентификатора — обновите библиотеку', 'warn');
    }

    function hotkeys(code, s) {
      if (code === ORC.keys.CODES.TOOLS) {
        if (!media) { return false; }
        var lines = [
          'Источников: ' + sources.length,
          'Дорожки: ' + ((media.audio && media.audio.length) || 0) + ' аудио, ' +
            ((media.subs && media.subs.length) || 0) + ' субтитров',
          'Сервер сам выбирает дорожки по профилю ТВ (docs/06 §5); ручной выбор — Sprint 5.'
        ];
        ORC.ui.modal({ title: 'Дорожки', text: lines.join('\n'), actions: [{ label: 'Закрыть', primary: true }] });
        return true;
      }
      if (code === ORC.keys.CODES.GREEN && s) { ORC.app.go('search', { q: media ? media.title : '' }); return true; }
      return false;
    }

    function load() {
      ORC.ui.spinner(true);
      return ORC.api.catalogItem(params.id).then(function (res) {
        ORC.ui.spinner(false);
        if (!alive) { return; }
        media = res || null;
        sources = (res && res.sources) || [];
        render(document.getElementById('layer-view'));
      }).catch(function (err) {
        ORC.ui.spinner(false);
        if (!alive) { return; }
        media = null;
        sources = [];
        render(document.getElementById('layer-view'));
        ORC.ui.toast('Карточка недоступна (Sprint 4): ' + ORC.err(err), 'warn', 6000);
      });
    }

    return {
      title: 'Карточка',
      mount: function (layer) {
        alive = true;
        render(layer);
        if (params && params.id) { load(); }
      },
      unmount: function () {
        alive = false;
        ORC.ui.spinner(false);
        ORC.focus.pop(list && list.group ? list.group.id : 'list-card-sources');
      },
      refresh: function () { return load(); },
      onKey: function (code, ev) { return false; }
    };
  });
}());
