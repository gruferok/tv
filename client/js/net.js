/* js/net.js — экран «Сеть и диагностика» (docs/07 §5, §12).
   Что показывает: состояние сервисов (health), сетевой контур (net/status),
   «какой у меня внешний IP» (net/whoami), проверку конкретного сервиса (net/check),
   тумблер проброса трафика ТВ через ПК (net/forwarding) и хвост логов orc.
   Часть ручек появится в Sprint 6 — 501 обрабатываем как «ещё не реализовано». */
(function () {
  var ORC = window.ORC;

  var GROUP = 'net-list';

  function statusWord(state) {
    if (state === 'ok') { return 'работает'; }
    if (state === 'degraded') { return 'с проблемами'; }
    if (state === 'down') { return 'недоступно'; }
    return state || 'неизвестно';
  }

  ORC.app.register('net', function () {
    var health = null;
    var netStatus = null;
    var whoami = null;
    var forwardingOn = null;
    var list = null;
    var pendingNote = '';

    function rows() {
      var r = [];
      var h = health || {};
      r.push({
        id: 'health',
        title: 'Сервисы orc',
        meta: h.orc ? ('orc ' + statusWord(h.orc) +
          ' · торрент-мотор ' + statusWord(h.torrserver) +
          ' · ядро ' + statusWord(h.core) +
          ' · dns ' + statusWord(h.dns) +
          (h.version ? ' · версия ' + h.version : '')) : 'нет данных — нажмите OK',
        action: function () { refresh(true); }
      });
      if (h.net) {
        r.push({
          id: 'link',
          title: 'Канал и шлюз',
          meta: 'канал ' + (h.net.link_mbps || '?') + ' Мбит/с · проброс ' +
            (h.net.forwarding || '?') + ' · интерфейс ' + (h.net.lan_if || '?'),
          action: function () { refresh(true); }
        });
      }
      var ns = netStatus || null;
      r.push({
        id: 'net-status',
        title: 'Сетевой контур (VPN/direct)',
        meta: ns ? summaryOfNetStatus(ns) : 'нет данных (Sprint 6)',
        action: function () { loadNetStatus(true); }
      });
      r.push({
        id: 'whoami',
        title: 'Мой внешний IP',
        meta: whoami || 'нажмите OK, чтобы узнать',
        action: function () { askWhoami(); }
      });
      r.push({
        id: 'check',
        title: 'Проверить сервис',
        meta: 'введите домен (например youtube.com) — узнаете, идёт ли он через VPN',
        action: function () { askCheck(); }
      });
      r.push({
        id: 'forwarding',
        title: 'Проброс трафика ТВ через ПК',
        meta: forwardingOn === null ? 'состояние неизвестно' : (forwardingOn ? 'включён' : 'выключен'),
        action: function () { toggleForwarding(); }
      });
      r.push({
        id: 'logs',
        title: 'Последние строки лога orc',
        meta: 'GET /api/v1/logs?tail=40',
        action: function () { showLogs(); }
      });
      r.push({
        id: 'tv-settings',
        title: 'Настройки ТВ (напоминание)',
        // DNS советуем на ПК, только когда сервер реально отвечает на :53
        // (health.dns == 'ok'): иначе подсказка ведёт ТВ в никуда (rev/3.md №12,
        // rev/consensus.md F21). Шлюз — всегда ПК: это и есть механизм «VPN по умолчанию».
        meta: (health && health.dns === 'ok')
          ? 'в телевизоре шлюз и DNS должны указывать на ПК (' + (ORC.store.server().url || 'адрес сервера') + ')'
          : 'шлюз — ПК (' + (ORC.store.server().url || 'адрес сервера') + '), DNS можно оставить на роутере',
        action: function () {
          var dnsLines = (health && health.dns === 'ok')
            ? ['3. DNS: тот же адрес ПК (orc отвечает на :53). Не указывайте роутер ВТОРЫМ DNS:',
               '   Смарт-TV уходят к второму серверу и обходят VPN.']
            : ['3. DNS: можно оставить на роутере — запросы пойдут через шлюз на ПК.',
               '   Адрес ПК в DNS указывайте, только когда на нём запущен DNS-сервис (dns: ok в health).'];
          ORC.ui.modal({
            title: 'Что должно быть в настройках телевизора',
            text: [
              '1. Сеть → Состояние сети → Параметры IP: вручную.',
              '2. Шлюз (Gateway): адрес ПК, на котором запущен orc.'
            ].concat(dnsLines).concat([
              '4. После смены настроек — «Проверить связь» на этом экране.',
              'Если что-то не работает: верните «Автоматически» и сообщите в диагностику.'
            ]).join('\n'),
            actions: [{ label: 'Понятно', primary: true }]
          });
        }
      });

      if (pendingNote) {
        r.push({
          id: 'note',
          title: 'Сообщение диагностики',
          meta: pendingNote,
          action: function () { ORC.ui.toast(pendingNote, 'warn', 6000); }
        });
      }
      return r;
    }

    function summaryOfNetStatus(ns) {
      var parts = [];
      if (ns.mode) { parts.push('режим ' + ns.mode); }
      if (ns.rules) { parts.push('правил ' + ns.rules); }
      if (ns.vpnOutbounds) { parts.push('выходов VPN ' + ns.vpnOutbounds); }
      if (ns.core) { parts.push('ядро ' + statusWord(ns.core)); }
      if (ns.lastReload) { parts.push('правила обновлены ' + ns.lastReload); }
      return parts.length ? parts.join(' · ') : 'данные получены';
    }

    function render(layer) {
      ORC.ui.clear(layer);
      var screen = ORC.ui.el('div', 'screen');
      screen.appendChild(ORC.ui.el('div', 'screen-title', 'Сеть и диагностика'));
      screen.appendChild(ORC.ui.el('div', 'screen-subtitle',
        'сервер: ' + (ORC.store.server().url || 'не задан') + ' · OK — обновить/выбрать, TOOLS — прогнать проверки'));
      var box = ORC.ui.el('div', 'list');
      screen.appendChild(box);
      layer.appendChild(screen);

      list = ORC.ui.List(box, {
        id: 'net',
        window: 12,
        render: function (row) {
          var node = ORC.ui.el('div', '');
          node.appendChild(ORC.ui.el('span', '', row.title));
          node.appendChild(ORC.ui.el('div', 'item-meta', row.meta));
          return node;
        },
        onEnter: function (row) { row.action(); }
      });
      ORC.focus.push(list.group);
      list.setItems(rows());
      ORC.focus.focusFirst();
    }

    function rerender() {
      if (list) { list.setItems(rows()); }
    }

    function refresh(showToast) {
      ORC.ui.spinner(true);
      return ORC.api.health().then(function (h) {
        ORC.ui.spinner(false);
        health = h || {};
        if (h && h.net && h.net.forwarding) { forwardingOn = h.net.forwarding === 'on' || h.net.forwarding === 'enabled'; }
        rerender();
        if (showToast) {
          ORC.ui.toast('orc ' + statusWord(health.orc) + ' · торрент-мотор ' + statusWord(health.torrserver) +
            ' · ядро ' + statusWord(health.core), health.orc === 'ok' ? 'info' : 'warn');
        }
        return health;
      }).catch(function (err) {
        ORC.ui.spinner(false);
        health = null;
        rerender();
        if (showToast) { ORC.ui.toast('Связи нет: ' + ORC.err(err), 'error'); }
        return null;
      });
    }

    function loadNetStatus(showToast) {
      return ORC.api.netStatus().then(function (ns) {
        netStatus = ns;
        rerender();
      }).catch(function (err) {
        if (showToast) {
          ORC.ui.toast('Сетевой контур ещё не реализован (Sprint 6): ' + ORC.err(err), 'warn', 6000);
        }
        netStatus = null;
        rerender();
      });
    }

    function askWhoami() {
      ORC.ui.spinner(true);
      ORC.api.netWhoami().then(function (res) {
        ORC.ui.spinner(false);
        whoami = (res && (res.ip || res.externalIp)) || 'неизвестно';
        if (res && res.via) { whoami = whoami + ' (через ' + res.via + ')'; }
        rerender();
        ORC.ui.toast('Внешний IP: ' + whoami, 'info');
      }).catch(function (err) {
        ORC.ui.spinner(false);
        ORC.ui.toast('Не удалось узнать IP: ' + ORC.err(err), 'warn', 6000);
      });
    }

    function askCheck() {
      ORC.vkbd.open({
        title: 'Проверить сервис: домен или адрес',
        value: '',
        placeholder: 'youtube.com',
        onSubmit: function (value) {
          var target = String(value).replace(/\s+/g, '');
          if (!target) { return; }
          ORC.ui.spinner(true);
          ORC.api.netCheck(target).then(function (res) {
            ORC.ui.spinner(false);
            var verdict = (res && (res.result || res.verdict)) || 'неизвестно';
            var extra = res && res.route ? ' (маршрут: ' + res.route + ')' : '';
            pendingNote = target + ' → ' + verdict + extra;
            rerender();
            ORC.ui.toast(pendingNote, 'info', 8000);
          }).catch(function (err) {
            ORC.ui.spinner(false);
            ORC.ui.toast('Проверка не выполнена: ' + ORC.err(err), 'warn', 6000);
          });
        }
      });
    }

    function toggleForwarding() {
      var next = !forwardingOn;
      ORC.ui.spinner(true);
      ORC.api.netForwarding(next).then(function () {
        ORC.ui.spinner(false);
        forwardingOn = next;
        rerender();
        ORC.ui.toast('Проброс трафика ' + (next ? 'включён' : 'выключен'), 'info');
      }).catch(function (err) {
        ORC.ui.spinner(false);
        ORC.ui.toast('Проброс не изменён: ' + ORC.err(err), 'warn', 6000);
      });
    }

    function showLogs() {
      ORC.ui.spinner(true);
      ORC.api.logs(40).then(function (res) {
        ORC.ui.spinner(false);
        var entries = (res && res.entries) || [];
        var lines = [];
        var i;
        for (i = 0; i < entries.length; i += 1) {
          lines.push((entries[i].time || '') + ' [' + (entries[i].level || '') + '] ' + (entries[i].msg || ''));
        }
        ORC.ui.modal({
          title: 'Лог orc (последние ' + entries.length + ' строк)',
          text: lines.length ? lines.join('\n') : 'Лог пуст',
          actions: [{ label: 'Закрыть', primary: true }]
        });
      }).catch(function (err) {
        ORC.ui.spinner(false);
        ORC.ui.toast('Лог недоступен: ' + ORC.err(err), 'warn');
      });
    }

    return {
      title: 'Сеть и диагностика',
      mount: function (layer) {
        render(layer);
        refresh(false);
        loadNetStatus(false);
      },
      unmount: function () { ORC.focus.pop(list && list.group ? list.group.id : GROUP); },
      refresh: function () { return refresh(false); },
      onKey: function (code) {
        var C = ORC.keys.CODES;
        if (code === C.TOOLS) {
          refresh(true);
          loadNetStatus(true);
          return true;
        }
        if (code === C.GREEN) { askWhoami(); return true; }
        if (code === C.RED) { showLogs(); return true; }
        return false;
      }
    };
  });
}());
