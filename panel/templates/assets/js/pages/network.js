// Page Réseau retirée de la navigation en attendant une refonte : ce module
// reste prêt. L'ancienne adresse #/network redirige vers le tableau de bord.
// Network page removed from navigation pending a rework: this module is kept
// ready. The old #/network address redirects to the dashboard.
//
// ── Page Réseau : débits en direct et données échangées ──────────────────
// Le serveur lit /proc/net/dev et pousse un relevé toutes les deux secondes ;
// la page ne fait que l'afficher. Les valeurs sont des octets (base 1000).
// Network page: live rates and transferred data. The server reads
// /proc/net/dev and pushes a reading every two seconds; the page only displays
// it. Values are bytes (base 1000).

import { t, getLocale } from '../i18n.js';
import { can } from '../store.js';
import { navigate } from '../router.js';
import { h, icon, pageHeader, callout, button } from '../ui.js';

const SVG_NS = 'http://www.w3.org/2000/svg';
const CHART_W = 600;
const CHART_H = 160;
const WATCHDOG_MS = 10000;
const OFFLINE_AFTER = 4;

let cleanup = null;

export default {
  id: 'network',
  title: () => t('network.title'),
  perm: 'instances.view',

  mount(view) {
    cleanup = mountPage(view);
  },

  unmount() {
    if (cleanup) cleanup();
    cleanup = null;
  },
};

function svgEl(tag, attrs = {}) {
  const el = document.createElementNS(SVG_NS, tag);
  for (const [key, value] of Object.entries(attrs)) el.setAttribute(key, value);
  return el;
}

/** Octets → « 12,4 Mo » ; base 1000, comme les débits réseau.
 *  Bytes → "12.4 MB"; base 1000, like network rates. */
function formatBytes(value) {
  const units = ['b', 'kb', 'mb', 'gb', 'tb'];
  let v = Number(value);
  if (!Number.isFinite(v) || v < 0) v = 0;
  let i = 0;
  while (v >= 1000 && i < units.length - 1) { v /= 1000; i += 1; }
  const digits = i === 0 ? 0 : v >= 100 ? 0 : v >= 10 ? 1 : 2;
  const number = new Intl.NumberFormat(getLocale(), { maximumFractionDigits: digits }).format(v);
  return `${number} ${t(`network.units.${units[i]}`)}`;
}

const formatRate = (value) => `${formatBytes(value)}/s`;

function statCard({ label, iconName, up }) {
  const value = h('div', { class: 'net-stat-value' }, formatRate(0));
  const sub = h('div', { class: 'net-stat-sub' });
  const card = h('section', { class: `card net-stat${up ? ' is-up' : ''}` },
    h('div', { class: 'net-stat-head' }, icon(iconName), t(label)),
    value, sub);
  return { card, value, sub };
}

const dateFormats = new Map();

/** Date ISO du serveur → « mer. 2 déc. » dans la langue de l'interface.
 *  Server ISO date → "Wed, Dec 2" in the interface language. */
function dayLabel(date) {
  let format = dateFormats.get(getLocale());
  if (!format) {
    format = new Intl.DateTimeFormat(getLocale(), {
      weekday: 'short', day: 'numeric', month: 'short', timeZone: 'UTC',
    });
    dateFormats.set(getLocale(), format);
  }
  const parsed = new Date(`${date}T12:00:00Z`);
  return Number.isNaN(parsed.getTime()) ? date : format.format(parsed);
}

/** Sept derniers jours : une ligne par jour, deux barres proportionnelles.
 *  Last seven days: one row per day, two proportional bars. */
function renderDays(host, days) {
  const entries = Array.isArray(days) ? days : [];
  if (!entries.length) {
    host.replaceChildren(h('p', { class: 'field-hint' }, t('network.noHistory')));
    return;
  }
  let max = 1;
  for (const d of entries) max = Math.max(max, Number(d.rx) || 0, Number(d.tx) || 0);
  const today = entries[entries.length - 1].date;
  const track = (value, cls) => h('div', { class: `net-history-track ${cls}` },
    h('span', { style: { width: `${Math.min(100, (value / max) * 100)}%` } }));
  host.replaceChildren(...entries.map((d) => {
    const isToday = d.date === today;
    const rx = Number(d.rx) || 0;
    const tx = Number(d.tx) || 0;
    return h('div', { class: `net-day${isToday ? ' is-today' : ''}` },
      h('div', { class: 'net-day-name' }, isToday ? t('network.today') : dayLabel(d.date)),
      h('div', { class: 'net-day-bars' }, track(rx, 'is-down'), track(tx, 'is-up')),
      h('div', { class: 'net-day-values' },
        h('span', null, h('span', { class: 'swatch net-swatch-down' }), formatBytes(rx)),
        h('span', null, h('span', { class: 'swatch net-swatch-up' }), formatBytes(tx))));
  }));
}

function drawChart(parts, history) {
  if (!Array.isArray(history) || history.length < 2) {
    parts.downLine.setAttribute('d', '');
    parts.upLine.setAttribute('d', '');
    parts.downArea.setAttribute('d', '');
    return;
  }
  let max = 1;
  for (const p of history) max = Math.max(max, Number(p.down) || 0, Number(p.up) || 0);
  const x = (i) => (i / (history.length - 1)) * CHART_W;
  const y = (v) => CHART_H - 6 - (Math.max(0, Number(v) || 0) / max) * (CHART_H - 12);
  const path = (key) => history
    .map((p, i) => `${i ? 'L' : 'M'}${x(i).toFixed(1)} ${y(p[key]).toFixed(1)}`)
    .join(' ');
  const down = path('down');
  parts.downLine.setAttribute('d', down);
  parts.upLine.setAttribute('d', path('up'));
  parts.downArea.setAttribute('d', `${down} L${CHART_W} ${CHART_H} L0 ${CHART_H} Z`);
}

function mountPage(view) {
  let ws = null;
  let stopped = false;
  let retries = 0;
  let retryTimer = null;
  let lastMessage = 0;
  let state = '';

  const liveBadge = h('span', { class: 'badge net-live', hidden: true });

  // Alerte de seuil : visible pour tous les lecteurs, réglage réservé à ceux
  // qui gèrent les webhooks.
  // Threshold alert: visible to every reader, setting reserved to those who
  // manage webhooks.
  const usageAlertText = h('span');
  const usageAlertHost = h('div', null, callout({
    type: 'warn', title: t('network.alertTitle'), text: usageAlertText,
    actions: can('webhooks.view')
      ? [button(t('network.alertConfigure'), { size: 'sm', onClick: () => navigate('settings', { s: 'notifications' }) })]
      : [],
  }));
  usageAlertHost.hidden = true;

  const down = statCard({ label: 'network.down', iconName: 'download' });
  const up = statCard({ label: 'network.up', iconName: 'upload', up: true });
  const rx = statCard({ label: 'network.todayDown', iconName: 'arrow-down' });
  const tx = statCard({ label: 'network.todayUp', iconName: 'upload', up: true });
  const summary = h('div', { class: 'net-summary' }, down.card, up.card, rx.card, tx.card);

  const downArea = svgEl('path', { class: 'net-chart-area' });
  const downLine = svgEl('path', { class: 'net-chart-line net-chart-down' });
  const upLine = svgEl('path', { class: 'net-chart-line net-chart-up' });
  const chart = svgEl('svg', {
    viewBox: `0 0 ${CHART_W} ${CHART_H}`, class: 'net-chart', preserveAspectRatio: 'none',
    role: 'img', 'aria-label': t('network.chartTitle'),
  });
  for (const at of [40, 80, 120]) {
    chart.append(svgEl('line', { x1: 0, y1: at, x2: CHART_W, y2: at, class: 'net-chart-grid' }));
  }
  chart.append(downArea, downLine, upLine);

  const legend = h('div', { class: 'net-legend' },
    h('span', null, h('span', { class: 'swatch net-swatch-down' }), t('network.down')),
    h('span', null, h('span', { class: 'swatch net-swatch-up' }), t('network.up')));

  const chartCard = h('section', { class: 'card' },
    h('div', { class: 'card-head' },
      h('div', null,
        h('h2', { class: 'card-title' }, t('network.chartTitle')),
        h('p', { class: 'card-desc' }, t('network.chartDesc'))),
      legend),
    h('div', { class: 'card-body' }, chart));

  const daysList = h('div', { class: 'net-history' });
  const daysLegend = h('div', { class: 'net-legend' },
    h('span', null, h('span', { class: 'swatch net-swatch-down' }), t('network.received')),
    h('span', null, h('span', { class: 'swatch net-swatch-up' }), t('network.sent')));
  const daysCard = h('section', { class: 'card' },
    h('div', { class: 'card-head' },
      h('div', null,
        h('h2', { class: 'card-title' }, t('network.daysTitle')),
        h('p', { class: 'card-desc' }, t('network.daysDesc'))),
      daysLegend),
    h('div', { class: 'card-body' }, daysList));

  const tbody = h('tbody');
  const tableCard = h('section', { class: 'card' },
    h('div', { class: 'card-head' },
      h('div', null,
        h('h2', { class: 'card-title' }, t('network.interfaces')),
        h('p', { class: 'card-desc' }, t('network.interfacesDesc')))),
    h('div', { class: 'fw-table-wrap' },
      h('table', { class: 'fw-table net-table' },
        h('thead', null,
          h('tr', null,
            h('th', null, t('network.iface')),
            h('th', { class: 'num' }, t('network.down')),
            h('th', { class: 'num' }, t('network.up')),
            h('th', { class: 'num' }, t('network.received')),
            h('th', { class: 'num' }, t('network.sent')))),
        tbody)));

  const content = h('div', { class: 'form-stack', style: { gap: '24px' } }, summary, chartCard, daysCard, tableCard);
  const alertHost = h('div', { class: 'form-stack' });
  view.append(h('div', { class: 'page' },
    pageHeader({ title: t('network.title'), description: t('network.description'), iconName: 'network', actions: [liveBadge] }),
    usageAlertHost,
    alertHost,
    content));

  const showAlert = (node) => {
    alertHost.replaceChildren(...(node ? [node] : []));
    alertHost.hidden = !node;
  };

  function tryAgain() {
    retries = 0;
    showAlert(null);
    setState('connecting');
    connect();
  }

  function offlineCallout() {
    return callout({
      type: 'warn', title: t('network.offline'), text: t('network.connectionLost'),
      actions: [button(t('network.retry'), { size: 'sm', onClick: tryAgain })],
    });
  }

  // state : « connecting », « live », « offline » ou « unsupported ».
  // state: "connecting", "live", "offline" or "unsupported".
  function setState(next) {
    if (state === next) return;
    state = next;
    liveBadge.hidden = next === 'unsupported';
    liveBadge.className = `badge net-live ${next === 'live' ? 'badge-success' : next === 'offline' ? 'badge-danger' : 'badge-warn'}`;
    liveBadge.replaceChildren(
      h('span', { class: `dot${next === 'live' ? ' dot-pulse' : ''}` }),
      t(next === 'live' ? 'network.live' : next === 'offline' ? 'network.offline' : 'network.reconnecting'));
    content.hidden = next === 'unsupported';
    if (next === 'unsupported') {
      usageAlertHost.hidden = true;
      showAlert(callout({ type: 'warn', title: t('network.emptyTitle'), text: t('network.emptyText') }));
    } else if (next === 'offline') {
      showAlert(offlineCallout());
    } else {
      showAlert(null);
    }
  }

  const render = (d) => {
    if (!d) return;
    if (d.supported === false) {
      setState('unsupported');
      return;
    }
    setState('live');
    down.value.textContent = formatRate(d.down);
    up.value.textContent = formatRate(d.up);
    down.sub.textContent = `${t('network.todayDown')} · ${formatBytes(d.rx_today)}`;
    up.sub.textContent = `${t('network.todayUp')} · ${formatBytes(d.tx_today)}`;
    rx.value.textContent = formatBytes(d.rx_today);
    tx.value.textContent = formatBytes(d.tx_today);
    rx.sub.textContent = t('network.session', { value: formatBytes(d.rx_session) });
    tx.sub.textContent = t('network.session', { value: formatBytes(d.tx_session) });
    const threshold = Number(d.threshold) || 0;
    const totalToday = (Number(d.rx_today) || 0) + (Number(d.tx_today) || 0);
    const exceeded = threshold > 0 && totalToday >= threshold;
    usageAlertHost.hidden = !exceeded;
    if (exceeded) {
      usageAlertText.textContent = t('network.alertText', {
        total: formatBytes(totalToday), threshold: formatBytes(threshold),
      });
    }
    drawChart({ downArea, downLine, upLine }, d.history || []);
    renderDays(daysList, d.days || []);
    const interfaces = Array.isArray(d.interfaces) ? d.interfaces : [];
    tbody.replaceChildren(...(interfaces.length
      ? interfaces.map((i) => h('tr', null,
        h('td', { class: 'mono' }, i.name),
        h('td', { class: 'num' }, formatRate(i.down)),
        h('td', { class: 'num' }, formatRate(i.up)),
        h('td', { class: 'num' }, formatBytes(i.rx)),
        h('td', { class: 'num' }, formatBytes(i.tx))))
      : [h('tr', null, h('td', { colspan: 5, class: 'net-empty' }, t('network.noInterfaces')))]));
    chart.setAttribute('aria-label', t('network.chartAria', { down: formatRate(d.down), up: formatRate(d.up) }));
  };

  function connect() {
    if (stopped) return;
    clearTimeout(retryTimer);
    const scheme = location.protocol === 'https:' ? 'wss' : 'ws';
    try {
      ws = new WebSocket(`${scheme}://${location.host}/ws/netstats`);
    } catch {
      retryTimer = setTimeout(connect, 2000);
      return;
    }
    ws.onopen = () => {
      retries = 0;
      lastMessage = Date.now();
      setState('live');
    };
    ws.onmessage = (event) => {
      lastMessage = Date.now();
      let data;
      try { data = JSON.parse(event.data); } catch { return; }
      render(data);
    };
    ws.onclose = () => {
      ws = null;
      if (stopped) return;
      retries += 1;
      if (retries >= OFFLINE_AFTER) setState('offline');
      else setState('connecting');
      retryTimer = setTimeout(connect, Math.min(15000, 1000 * 2 ** Math.min(retries - 1, 4)));
    };
  }

  // Aucun message depuis dix secondes (proxy qui coupe une connexion morte) :
  // on ferme, la reconnexion est prise en charge par onclose.
  // No message for ten seconds (proxy dropping a dead connection): close, the
  // reconnection is handled by onclose.
  const watchdog = setInterval(() => {
    if (!stopped && ws && lastMessage && Date.now() - lastMessage > WATCHDOG_MS) ws.close();
  }, 5000);

  setState('connecting');
  connect();

  return () => {
    stopped = true;
    clearTimeout(retryTimer);
    clearInterval(watchdog);
    if (ws) {
      ws.onclose = null;
      ws.close();
      ws = null;
    }
  };
}
