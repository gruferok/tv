/* views/card.js — карточка фильма/сериала (docs/07 §5): постер, описание,
   кнопки «Продолжить» / «Смотреть», список источников и серий. */
(function () {
  var ORC = window.ORC;

  ORC.app.register('card', function (params) {
    var media = null;
    var sources = [];
    var rows = [];
    var list = null;
    /* alive: отложенный ответ каталога не перерисовывает слой после ухода
       (ревью: гонка монтирования, харнесс tools/test-view-lifecycle.js). */
    var alive = false;

    function sourceLabel(s) {
      var parts = [];
      if (s.type === 'file') {
        parts.push('файл');
        if (s.path) { parts.push(String(s.path).split('\\').pop().split('/').pop()); }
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

    function buildRows() {
      rows = [];
      if (!sources.length) {
        return;
      }
      var primary = sources[0];
      var resumeSec = (media && media.positionSec) || primary.positionSec || 0;
      var i;
      for (i = 0; i < sources.length; i += 1) {
        if (sources[i].positionSec && sources[i].positionSec > resumeSec) {
          resumeSec = sources[i].positionSec;
          primary = sources[i];
        }
      }
      if (resumeSec > 5) {
        rows.push({
          action: 'resume',
          source: primary,
          positionSec: resumeSec,
          label: '▶  Продолжить с ' + ORC.ui.formatTime(resumeSec),
          meta: sourceLabel(primary)
        });
        rows.push({
          action: 'watch',
          source: sources[0],
          positionSec: 0,
          label: '▶  Смотреть сначала',
          meta: sourceLabel(sources[0])
        });
      } else {
        rows.push({
          action: 'watch',
          source: sources[0],
          positionSec: 0,
          label: '▶  Смотреть',
          meta: sourceLabel(sources[0])
        });
      }

      if (media && media.seasons && media.seasons.length) {
        var si;
        var ei;
        for (si = 0; si < media.seasons.length; si += 1) {
          var season = media.seasons[si];
          var eps = season.episodes || [];
          for (ei = 0; ei < eps.length; ei += 1) {
            var ep = eps[ei];
            if (ep.sources && ep.sources.length) {
              rows.push({
                action: 'source',
                source: ep.sources[0],
                positionSec: ep.sources[0].positionSec || 0,
                label: '📺  Сезон ' + season.n + ' · Серия ' + ep.n + (ep.title ? ' (' + ep.title + ')' : ''),
                meta: sourceLabel(ep.sources[0])
              });
            }
          }
        }
      }

      for (i = 0; i < sources.length; i += 1) {
        rows.push({
          action: 'source',
          source: sources[i],
          positionSec: sources[i].positionSec || 0,
          label: (sources[i].type === 'file' ? '🗂  ' : '🧲  ') + sourceLabel(sources[i]),
          meta: sources[i].path || sources[i].title || ''
        });
      }
    }

    function render(layer) {
      ORC.ui.clear(layer);
      buildRows();
      var screen = ORC.ui.el('div', 'screen');
      var title = media && media.title
        ? (media.title + (media.year ? ' (' + media.year + ')' : ''))
        : 'Карточка';
      screen.appendChild(ORC.ui.el('div', 'screen-title', title));

      var sub = [];
      if (media && media.rating) { sub.push('рейтинг ' + media.rating); }
      if (media && media.runtimeSec) { sub.push(ORC.ui.formatTime(media.runtimeSec)); }
      if (media && media.kind) { sub.push(media.kind === 'tv' ? 'сериал' : 'фильм'); }
      sub.push('OK — запустить · GREEN — найти раздачу · TOOLS — дорожки');
      screen.appendChild(ORC.ui.el('div', 'screen-subtitle', sub.join(' · ')));

      var rowBox = ORC.ui.el('div', 'row');
      var cover = ORC.ui.el('div', 'cover');
      if (media && media.poster) {
        var artUrl = (ORC.api && ORC.api.art) ? ORC.api.art(media.poster) : media.poster;
        cover.style.backgroundImage = 'url(' + artUrl + ')';
      }
      rowBox.appendChild(cover);

      var right = ORC.ui.el('div', 'col');
      right.style.width = '1300px';
      right.style.marginLeft = '40px';
      right.appendChild(ORC.ui.el('div', 'screen-subtitle',
        (media && media.overview) || 'Описание не заполнено (локальная карточка без внешнего каталога).'));
      var box = ORC.ui.el('div', 'list');
      right.appendChild(box);
      rowBox.appendChild(right);
      screen.appendChild(rowBox);
      layer.appendChild(screen);

      list = ORC.ui.List(box, {
        id: 'card-sources',
        window: 10,
        emptyText: 'Источников пока нет: нажмите GREEN, чтобы найти раздачу или файл',
        render: function (r) {
          var node = ORC.ui.el('div', '');
          node.appendChild(ORC.ui.el('span', '', r.label));
          if (r.meta) {
            node.appendChild(ORC.ui.el('div', 'item-meta', r.meta));
          }
          return node;
        },
        onEnter: function (r) { playRow(r); },
        onKey: function (code, r) { return hotkeys(code, r); }
      });
      ORC.focus.push(list.group);
      list.setItems(rows);
      ORC.focus.focusFirst();
    }

    function playRow(r) {
      if (!r || !r.source) {
        if (media && media.title) {
          ORC.app.go('search', { q: media.title });
        }
        return;
      }
      var s = r.source;
      var pos = r.positionSec || 0;
      if (s.type === 'file' && s.id) {
        ORC.playback.start({ type: 'file', id: s.id }, { title: media ? media.title : '', startPositionSec: pos });
        return;
      }
      if (s.type === 'torrent' && s.hash) {
        ORC.playback.start({ type: 'torrent', hash: s.hash, fileId: s.fileId || 0 },
          { title: media ? media.title : s.title, startPositionSec: pos });
        return;
      }
      ORC.ui.toast('У источника нет идентификатора — обновите библиотеку', 'warn');
    }

    function hotkeys(code) {
      var C = ORC.keys.CODES;
      if (code === C.TOOLS || code === C.INFO) {
        if (!media) { return false; }
        var lines = [
          'Источников: ' + sources.length,
          'Дорожки: ' + ((media.audio && media.audio.length) || 0) + ' аудио, ' +
            ((media.subs && media.subs.length) || 0) + ' субтитров',
          'Сервер сам выбирает совместимые дорожки по профилю ТВ (docs/06 §5).'
        ];
        ORC.ui.modal({ title: 'Дорожки и источники', text: lines.join('\n'), actions: [{ label: 'Закрыть', primary: true }] });
        return true;
      }
      if (code === C.GREEN) {
        ORC.app.go('search', { q: (media && media.title) || '' });
        return true;
      }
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
        ORC.ui.toast('Карточка недоступна: ' + ORC.err(err), 'warn', 6000);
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
        ORC.focus.pop(list && list.group ? list.group.id : 'list-card-sources');
      },
      refresh: function () { return load(); },
      onKey: function (code) {
        var C = ORC.keys.CODES;
        if (code === C.GREEN) {
          ORC.app.go('search', { q: (media && media.title) || '' });
          return true;
        }
        if (code === C.PLAY && rows.length) {
          playRow(rows[0]);
          return true;
        }
        return false;
      }
    };
  });
}());
