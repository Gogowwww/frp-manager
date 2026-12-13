// ── Clients : les frpc connectés à un frps, et les ports qu'ils hébergent ──
// Une ligne par client : nom d'utilisateur frp, adresse, version, état, ports
// publics, trafic du jour et connexions actives. Rafraîchi toutes les dix
// secondes.

import { t, getLocale } from '../i18n.js';
import { api } from '../api.js';
import { instanceIds, displayName, can } from '../store.js';
import {
  h, icon, button, busy, select, selectPill, badge, emptyState, pageHeader, sectionHead, card, callout, toast, toastError,
} from '../ui.js';

const FRPS_KEY = 'frpm.clients.frps';
const POLL_MS = 10000;

const S = { iid: '', timer: null, els: {}, expanded: new Set() };

/** Nom lisible d'un client : son utilisateur frp, sinon son hôte, sinon son identifiant. */
function clientName(c) {
  return c.user || c.hostname || c.clientID || c.ip || '—';
}

/** Identifiant de connexion abrégé (il fait une vingtaine de caractères). */
const shortID = (id) => (id.length > 14 ? `${id.slice(0, 14)}…` : id);

function ago(seconds) {
  if (seconds < 60) return t('clients.ago.s', { n: Math.max(0, seconds) });
  if (seconds < 3600) return t('clients.ago.m', { n: Math.floor(seconds / 60) });
  if (seconds < 86400) return t('clients.ago.h', { n: Math.floor(seconds / 3600) });
  return t('clients.ago.d', { n: Math.floor(seconds / 86400) });
}

/** Octets → « 12,4 Mo » ; base 1000, comme les compteurs de frps.
 *  Bytes → "12.4 MB"; base 1000, like frps counters. */
function formatBytes(value) {
  const units = ['b', 'kb', 'mb', 'gb', 'tb'];
  let v = Number(value);
  if (!Number.isFinite(v) || v < 0) v = 0;
  let i = 0;
  while (v >= 1000 && i < units.length - 1) { v /= 1000; i += 1; }
  const digits = i === 0 ? 0 : v >= 100 ? 0 : v >= 10 ? 1 : 2;
  const number = new Intl.NumberFormat(getLocale(), { maximumFractionDigits: digits }).format(v);
  return `${number} ${t(`clients.units.${units[i]}`)}`;
}

/** Latence en millisecondes ; « < 1 ms » sous la milliseconde.
 *  Latency in milliseconds; "< 1 ms" below one millisecond. */
function formatMs(value) {
  const n = Number(value);
  if (!Number.isFinite(n) || n < 0) return '—';
  if (n < 1) return '< 1 ms';
  const digits = n < 10 ? 1 : 0;
  return `${new Intl.NumberFormat(getLocale(), { maximumFractionDigits: digits }).format(n)} ms`;
}

/** Taux en pourcentage, une décimale (« 0,0 % »).
 *  Rate as a percentage, one decimal ("0.0%"). */
function formatPercent(value) {
  return `${new Intl.NumberFormat(getLocale(), { minimumFractionDigits: 1, maximumFractionDigits: 1 }).format(value)} %`;
}

const connectionsText = (count) => t('clients.connections', { count: Number(count) || 0 });

/** Une ligne « ↓ 12,4 Mo » avec son libellé accessible.
 *  A "↓ 12.4 MB" line with its accessible label. */
function trafficLine(iconName, value, label, up = false) {
  return h('span', { class: `client-traffic-line${up ? ' is-up' : ''}`, title: label },
    icon(iconName), h('span', null, formatBytes(value)));
}

/** Stats du jour : trafic reçu/envoyé et connexions actives du client.
 *  Daily stats: traffic received/sent and active connections of the client. */
function trafficCell(c) {
  return h('td', { class: 'client-traffic-cell', 'data-label': t('clients.col.traffic') },
    h('div', { class: 'client-traffic' },
      trafficLine('download', c.todayIn, t('clients.received')),
      trafficLine('upload', c.todayOut, t('clients.sent'), true),
      h('span', { class: 'client-conns' }, connectionsText(c.connections))));
}

/** Couleur d'un tunnel, reprise dans la barre de répartition et devant son nom.
 *  A tunnel's colour, reused in the share bar and next to its name. */
const TUNNEL_COLORS = 6;
const tunnelColor = (index) => `var(--chart-${(index % TUNNEL_COLORS) + 1})`;

const SVG_NS = 'http://www.w3.org/2000/svg';
const SPARK_W = 160;
const SPARK_H = 40;
const SPARK_LEN = 30; // cinq minutes, un point toutes les dix secondes / five minutes, one point every ten seconds
const MAX_GAP = 60; // onglet en veille : l'écart ne donne plus de débit / sleeping tab: the gap no longer gives a rate

/** Clé stable d'un client et d'un de ses tunnels, d'un rendu à l'autre.
 *  Stable key for a client and one of its tunnels, across renders. */
const clientKey = (c) => [S.iid, c.clientID, c.user, c.ip, c.hostname].filter(Boolean).join('\u0000');
const tunnelKey = (c, p) => [clientKey(c), p.name, p.type].join('\u0000');

/** L'API frps ne donne que des cumuls du jour. La page les relit toutes les
 *  dix secondes : l'écart entre deux relevés est le débit réel du tunnel. Les
 *  séries vivent hors du DOM pour survivre au rafraîchissement.
 *  The frps API only exposes daily totals. The page reads them again every ten
 *  seconds: the difference between two readings is the tunnel's real rate.
 *  Series live outside the DOM so they survive the refresh. */
const sparks = new Map();
let sparkSeq = 0;

/** Débit depuis le relevé précédent ; un compteur remis à zéro vaut zéro.
 *  Rate since the previous reading; a counter back to zero is worth zero. */
const counterDelta = (cur, prev) => (cur >= prev ? cur - prev : 0);

/** Met à jour la série de chaque tunnel depuis le dernier relevé de l'API.
 *  Updates each tunnel's series from the latest API reading. */
function readTraffic(frps) {
  if (!frps || !frps.reachable) return;
  const now = Date.now();
  const seen = new Set();
  for (const c of frps.clients || []) {
    for (const p of c.ports || []) {
      const key = tunnelKey(c, p);
      seen.add(key);
      const rx = Number(p.todayIn) || 0;
      const tx = Number(p.todayOut) || 0;
      const state = sparks.get(key);
      if (!state) {
        sparks.set(key, { points: [], prevIn: rx, prevOut: tx, prevAt: now, down: 0, up: 0 });
        continue;
      }
      const elapsed = (now - state.prevAt) / 1000;
      // Compteurs remis à zéro (minuit, reconnexion) ou onglet en veille :
      // la série repart de zéro plutôt que d'inventer un débit.
      // Counters back to zero (midnight, reconnect) or a sleeping tab: the
      // series starts over instead of inventing a rate.
      if (rx < state.prevIn || tx < state.prevOut || elapsed <= 0 || elapsed > MAX_GAP) {
        state.points = [];
        state.down = 0;
        state.up = 0;
      } else if (elapsed >= 1) {
        // Deux relevés trop rapprochés (clic sur Actualiser) ne donnent pas
        // un débit fiable : les compteurs avancent, la courbe ne bouge pas.
        // Two readings too close together (Refresh click) do not give a
        // reliable rate: the counters move on, the curve does not.
        // Sans connexion active, le trafic du jour peut encore bouger (fin de
        // connexion) : la courbe reste à zéro, elle n'affirme aucune activité.
        // With no active connection, today's traffic may still move (connection
        // ending): the curve stays at zero, it claims no activity.
        const active = (Number(p.connections) || 0) > 0;
        const down = counterDelta(rx, state.prevIn) / elapsed;
        const up = counterDelta(tx, state.prevOut) / elapsed;
        state.points.push({ down: active ? down : 0, up: active ? up : 0 });
        if (state.points.length > SPARK_LEN) state.points.shift();
        state.down = active ? down : 0;
        state.up = active ? up : 0;
      }
      state.prevIn = rx;
      state.prevOut = tx;
      state.prevAt = now;
    }
  }
  // Un tunnel disparu (client déconnecté) n'a plus de série.
  // A disappeared tunnel (client offline) has no series left.
  for (const key of [...sparks.keys()]) if (!seen.has(key)) sparks.delete(key);
}

function svgEl(tag, attrs = {}) {
  const el = document.createElementNS(SVG_NS, tag);
  for (const [key, value] of Object.entries(attrs)) el.setAttribute(key, value);
  return el;
}

/** Chemin lissé (cubiques par les milieux) et point final, dans le viewBox.
 *  Smoothed path (midpoint cubics) and last point, in the viewBox. */
function sparkPath(points, closed) {
  const pad = 3;
  const step = (SPARK_W - pad * 2) / (points.length - 1);
  const coords = points.map((value, index) => [
    pad + index * step,
    pad + (1 - value) * (SPARK_H - pad * 2),
  ]);
  let d = `M${coords[0][0].toFixed(2)},${coords[0][1].toFixed(2)}`;
  for (let i = 1; i < coords.length; i += 1) {
    const [x0, y0] = coords[i - 1];
    const [x1, y1] = coords[i];
    const mid = ((x0 + x1) / 2).toFixed(2);
    d += ` C${mid},${y0.toFixed(2)} ${mid},${y1.toFixed(2)} ${x1.toFixed(2)},${y1.toFixed(2)}`;
  }
  if (closed) d += ` L${(SPARK_W - pad).toFixed(2)},${SPARK_H} L${pad},${SPARK_H} Z`;
  return { d, last: coords[coords.length - 1] };
}

const formatRate = (value) => `${formatBytes(value)}/s`;

/** Courbe du débit mesuré d'un tunnel : aire translucide et trait à sa couleur.
 *  Measured throughput curve for one tunnel: translucent area and stroke in
 *  its colour. */
function sparkline(points, scale, color) {
  const values = points.map((p) => Math.min(1, (p.down + p.up) / Math.max(1, scale)));
  const gradId = `client-spark-grad-${sparkSeq++}`;
  const svg = svgEl('svg', {
    class: 'client-tunnel-spark', viewBox: `0 0 ${SPARK_W} ${SPARK_H}`,
    preserveAspectRatio: 'none', 'aria-hidden': 'true',
  });
  const defs = svgEl('defs');
  const gradient = svgEl('linearGradient', { id: gradId, x1: '0', y1: '0', x2: '0', y2: '1' });
  const top = svgEl('stop', { offset: '0', 'stop-opacity': '.3' });
  top.style.stopColor = color;
  const bottom = svgEl('stop', { offset: '1', 'stop-opacity': '0' });
  bottom.style.stopColor = color;
  gradient.append(top, bottom);
  defs.append(gradient);
  const line = sparkPath(values, false);
  const area = svgEl('path', { class: 'client-spark-area', fill: `url(#${gradId})`, d: sparkPath(values, true).d });
  const stroke = svgEl('path', { class: 'client-spark-line', d: line.d });
  stroke.style.stroke = color;
  const dot = svgEl('circle', {
    class: 'client-spark-dot', r: '2.6',
    cx: line.last[0].toFixed(2), cy: line.last[1].toFixed(2),
  });
  dot.style.fill = color;
  svg.append(defs, area, stroke, dot);
  return svg;
}

/** Détail du trafic de chaque tunnel du client, du plus gros au plus petit.
 *  Traffic details for each of the client's tunnels, biggest first. */
function tunnelDetails(c) {
  const ports = c.ports || [];
  if (!ports.length) return null;
  const traffic = (p) => (p.todayIn || 0) + (p.todayOut || 0);
  // La couleur suit l'ordre de l'API : elle ne change pas quand le tri bouge.
  // The colour follows the API order: it does not move when the sort does.
  const entries = ports.map((port, index) => ({
    port, color: tunnelColor(index), state: sparks.get(tunnelKey(c, port)),
  }));
  entries.sort((a, b) => {
    if (traffic(a.port) !== traffic(b.port)) return traffic(b.port) - traffic(a.port);
    if (a.port.name !== b.port.name) return a.port.name < b.port.name ? -1 : 1;
    return a.port.type < b.port.type ? -1 : 1;
  });
  const total = entries.reduce((sum, { port }) => sum + traffic(port), 0);
  // Une seule échelle pour tous les tunnels : les hauteurs se comparent.
  // One scale for every tunnel: the heights can be compared.
  let scale = 1;
  for (const { state } of entries) {
    if (!state) continue;
    for (const point of state.points) scale = Math.max(scale, point.down + point.up);
  }
  const live = entries.some(({ port }) => (Number(port.connections) || 0) > 0);
  return h('div', { class: 'client-tunnels' },
    h('div', { class: 'client-tunnels-head' },
      h('div', { class: 'client-tunnels-title' }, icon('network'), t('clients.tunnelTraffic')),
      h('div', { class: 'client-tunnels-meta' },
        live
          ? h('span', { class: 'client-live', title: t('clients.tunnelLiveHint') },
            h('span', { class: 'client-live-dot dot-pulse' }), t('clients.tunnelLive'))
          : null,
        h('span', { class: 'client-tunnels-total' }, t('clients.tunnelTotal', { total: formatBytes(total) })))),
    h('div', { class: 'client-tunnel-list' },
      entries.map(({ port: p, color, state }) => {
        const active = (Number(p.connections) || 0) > 0;
        let middle = null;
        if (!active) {
          middle = h('span', { class: 'client-tunnel-idle' }, t('clients.tunnelIdle'));
        } else if (!state || state.points.length < 2) {
          middle = h('span', { class: 'client-tunnel-idle' }, t('clients.tunnelMeasuring'));
        } else {
          middle = h('div', { class: 'client-tunnel-chart' },
            sparkline(state.points, scale, color),
            h('span', { class: 'client-tunnel-rate' },
              h('span', null, `↓ ${formatRate(state.down)}`),
              h('span', null, `↑ ${formatRate(state.up)}`)));
        }
        return h('div', { class: 'client-tunnel' },
          h('div', { class: 'client-tunnel-name' },
            h('span', { class: 'client-tunnel-dot', style: { background: color }, 'aria-hidden': 'true' }),
            h('span', { class: 'mono' }, p.name),
            badge(p.type),
            p.where ? h('span', { class: 'muted mono' }, p.where) : null),
          middle,
          h('div', { class: 'client-tunnel-stats' },
            trafficLine('download', p.todayIn, t('clients.received')),
            trafficLine('upload', p.todayOut, t('clients.sent'), true),
            h('span', { class: 'client-conns' }, connectionsText(p.connections))));
      })));
}

/** Bouton qui ouvre le détail des tunnels sous la ligne du client.
 *  Button that opens the tunnel details under the client row. */
function detailToggle(key, detail, expanded) {
  const btn = h('button', {
    type: 'button', class: `client-detail-toggle${expanded ? ' is-open' : ''}`,
    'aria-expanded': expanded ? 'true' : 'false', 'aria-controls': detail.id,
    onClick: () => {
      const open = !S.expanded.has(key);
      if (open) S.expanded.add(key); else S.expanded.delete(key);
      detail.hidden = !open;
      btn.classList.toggle('is-open', open);
      btn.setAttribute('aria-expanded', String(open));
    },
  }, icon('chevron-down'), t('clients.tunnelDetail'));
  return btn;
}

function stateBadge(c) {
  return c.online
    ? h('span', { class: 'client-state' }, h('span', { class: 'dot' }), badge(t('clients.online'), 'success'))
    : badge(t('clients.offline'));
}

/** Latence et part de segments TCP retransmis, lues sur la connexion de
 *  contrôle ; « — » quand le noyau ne la donne pas (QUIC, ss absent).
 *  Latency and share of retransmitted TCP segments, read from the control
 *  connection; "—" when the kernel does not expose it (QUIC, missing ss). */
function qualityCell(c) {
  const q = c.quality;
  const label = t('clients.col.quality');
  if (!q) return h('td', { class: 'client-quality-cell muted', 'data-label': label, title: t('clients.qualityMissing') }, '—');
  const loss = Number(q.loss_pct);
  const known = Number.isFinite(loss);
  const tone = !known ? '' : loss < 1 ? 'is-good' : loss < 5 ? 'is-warn' : 'is-bad';
  const title = t('clients.qualityTitle', {
    rtt: formatMs(q.rtt_ms), jitter: formatMs(q.jitter_ms),
    retrans: q.retrans, segments: q.segments,
  });
  return h('td', { class: 'client-quality-cell', 'data-label': label, title },
    h('div', { class: 'client-quality' },
      h('span', { class: 'client-rtt' }, formatMs(q.rtt_ms)),
      h('span', { class: 'client-jitter' }, `± ${formatMs(q.jitter_ms)}`),
      known
        ? h('span', { class: `client-loss ${tone}` }, t('clients.loss', { value: formatPercent(loss) }))
        : h('span', { class: 'client-loss muted' }, t('clients.lossUnknown'))));
}

/** Explication de la mesure, ou raison de son absence, sous le tableau.
 *  Explanation of the measurement, or why it is missing, under the table. */
function qualityHint(frps) {
  if (frps.quality === false) {
    return h('p', { class: 'client-quality-hint' }, icon('info'), t('clients.qualityUnavailable'));
  }
  return h('p', { class: 'client-quality-hint' }, icon('info'), t('clients.qualityHint'));
}

/** Ports hébergés : « 2022 · tcp », ou le domaine pour http et https. */
function portsCell(c) {
  const ports = c.ports || [];
  if (!ports.length) return h('span', { class: 'muted' }, t('clients.noPorts'));
  return h('div', { class: 'client-ports' },
    ports.map((p) => h('span', {
      class: `badge ${p.status === 'online' ? 'badge-info' : ''}`.trim(),
      title: p.where ? `${p.name} · ${p.type}` : `${p.name} · ${t('clients.privatePort')}`,
    },
      h('span', { class: 'mono' }, p.where || p.name),
      h('span', { class: 'muted' }, ` ${p.type}`))));
}

function table(frps) {
  const clients = frps.clients || [];
  if (!clients.length) {
    return h('div', { class: 'card' }, emptyState({
      iconName: 'laptop', title: t('clients.emptyTitle'), text: t('clients.emptyText'),
    }));
  }
  const now = Date.now() / 1000;
  const online = clients.filter((c) => c.online).length;
  const head = ['client', 'address', 'quality', 'version', 'ports', 'traffic', 'last'].map((key) => {
    const cls = key === 'traffic' || key === 'last' ? `client-${key}-head` : null;
    return h('th', cls ? { class: cls } : null, t(`clients.col.${key}`));
  });

  const row = (c, index) => {
    const name = clientName(c);
    const last = c.lastConnected
      ? h('td', {
        class: 'client-last-cell muted', 'data-label': t('clients.col.last'),
        title: new Date(c.lastConnected * 1000).toLocaleString(),
      }, ago(Math.round(now - c.lastConnected)))
      : h('td', { class: 'client-last-cell muted', 'data-label': t('clients.col.last') }, '—');
    const key = clientKey(c);
    const expanded = S.expanded.has(key);
    const details = tunnelDetails(c);
    const detailId = `client-detail-${index}`;
    const detail = details
      ? h('tr', { class: 'client-detail-row', id: detailId, hidden: !expanded },
        h('td', { colspan: '7' }, details))
      : null;
    const main = h('tr', { class: 'client-row' },
      h('td', { class: 'client-cell' },
        h('div', { class: 'client-name' }, name),
        // L'identifiant et l'hôte en second : sauf s'ils ont servi de nom
        // Identifier and host underneath: unless they were used as the name
        h('div', { class: 'client-id' },
          c.clientID && c.clientID !== name ? h('span', { class: 'mono', title: c.clientID }, shortID(c.clientID)) : '',
          c.hostname && c.hostname !== name ? h('span', { class: 'muted' }, ` · ${c.hostname}`) : '')),
      h('td', { class: 'client-address-cell', 'data-label': t('clients.col.address') },
        h('span', { class: 'mono' }, c.ip || '—'),
        h('div', null, stateBadge(c))),
      qualityCell(c),
      h('td', { class: 'client-version-cell', 'data-label': t('clients.col.version') },
        c.version ? h('span', { class: 'mono' }, `v${c.version}`) : h('span', { class: 'muted' }, '—'),
        c.protocol ? h('div', null, badge(t('clients.protocol', { protocol: c.protocol }))) : ''),
      h('td', { class: 'client-ports-cell', 'data-label': t('clients.col.ports') },
        h('div', { class: 'client-ports-wrap' }, portsCell(c),
          detail ? detailToggle(key, detail, expanded) : null)),
      trafficCell(c),
      last);
    return detail ? [main, detail] : main;
  };

  return h('section', null,
    sectionHead({ title: t('clients.list'), description: t('clients.countLine', { online, total: clients.length }) }),
    h('div', { class: 'card' },
      h('div', { class: 'fw-table-wrap client-table-wrap' },
        h('table', { class: 'fw-table client-table' },
          h('thead', null, h('tr', null, head)),
          h('tbody', null, clients.map((c, i) => row(c, i))))),
      qualityHint(frps)));
}

function body(frps) {
  if (!frps) {
    return h('div', { class: 'card' }, emptyState({
      iconName: 'laptop', title: t('clients.noFrpsTitle'), text: t('clients.noFrpsText'),
    }));
  }
  if (!frps.reachable) {
    // Tableau de bord absent : on propose de l'ajouter, plutôt que de laisser
    // l'utilisateur chercher où écrire le bloc dans la config.
    // Missing dashboard: offer to add it, instead of leaving the user to find
    // where the block goes in the config.
    const enable = frps.needs_dashboard && can('config.write') ? dashboardButton() : null;
    return card({
      title: displayName(frps.iid),
      body: callout({
        type: 'warn', title: t('clients.unavailableTitle'), text: frps.error || t('errors.generic'),
        actions: enable ? [enable] : null,
      }),
    });
  }
  return table(frps);
}

export default {
  id: 'clients',
  title: () => t('nav.clients'),
  perm: 'ports.view',

  async mount(view, params) {
    const ids = instanceIds((i) => i.type === 'frps');
    let stored = '';
    try { stored = localStorage.getItem(FRPS_KEY) || ''; } catch { /* ignoré */ }
    S.iid = ids.includes(params.iid) ? params.iid : (ids.includes(stored) ? stored : ids[0] || '');
    S.expanded.clear();

    if (!ids.length) {
      view.append(h('div', { class: 'page' },
        pageHeader({ title: t('clients.title'), description: t('clients.description'), iconName: 'laptop' }),
        h('div', { class: 'card' }, emptyState({ iconName: 'laptop', title: t('clients.noFrpsTitle'), text: t('clients.noFrpsText') }))));
      return;
    }

    const instSel = select(ids.map((id) => ({ value: id, label: displayName(id) })), S.iid, {
      class: 'select select-inline', 'aria-label': t('common.instance'),
    });
    instSel.addEventListener('change', () => {
      S.iid = instSel.value;
      S.expanded.clear();
      try { localStorage.setItem(FRPS_KEY, S.iid); } catch { /* ignoré */ }
      render();
      load();
    });

    const refresh = button(t('common.refresh'), { iconName: 'refresh', onClick: () => busy(refresh, load) });
    S.els = { body: h('div', { class: 'client-body' }, h('p', { class: 'muted' }, t('common.loading'))) };

    view.append(h('div', { class: 'page' },
      pageHeader({
        title: t('clients.title'), description: t('clients.description'), iconName: 'laptop',
        actions: [ids.length > 1 ? selectPill(t('common.instance'), instSel) : null, refresh].filter(Boolean),
      }),
      S.els.body));

    await load();
    S.timer = setInterval(load, POLL_MS);
  },

  unmount() {
    clearInterval(S.timer);
    S.timer = null;
    sparks.clear();
    S.expanded.clear();
    S.els = {};
  },
};

/** Bouton d'activation : il porte lui-même la référence passée à busy(), le
 *  gestionnaire de clic ne recevant que l'événement. */
function dashboardButton() {
  const btn = button(t('clients.enable'), { variant: 'primary', iconName: 'shield' });
  btn.addEventListener('click', () => enableDashboard(btn));
  return btn;
}

/** Ajoute le bloc [webServer] local à la config du frps et l'applique : frps ne
 *  relit pas sa configuration à chaud, le panel le redémarre automatiquement. */
async function enableDashboard(btn) {
  let d = null;
  await busy(btn, async () => {
    try {
      d = await api(`/api/clients/dashboard/${encodeURIComponent(S.iid)}`, { method: 'POST' });
      if (!d.ok) toast(d.msg || t('errors.generic'), 'error');
      else if (!d.changed) toast(t('clients.enableAlready'), 'info');
      else toast(t('clients.enabled', { host: d.addr || '127.0.0.1', port: d.port || 0 }));
    } catch (e) {
      d = null;
      toastError(e);
    }
  });
  if (!d || !d.ok || !d.changed) return;
  if (d.note) toast(d.note, 'info');
  if (d.restarted) setTimeout(load, 4000);
  else load();
}

function render() {
  if (!S.els.body) return;
  S.els.body.replaceChildren(body(S.frps));
}

let loadSeq = 0;

async function load() {
  if (!S.iid) return;
  const seq = ++loadSeq;
  try {
    const d = await api('/api/clients');
    if (seq !== loadSeq || !S.els.body) return;
    S.frps = (d.frps || []).find((f) => f.iid === S.iid) || null;
    readTraffic(S.frps);
    render();
  } catch (e) {
    if (seq === loadSeq) toastError(e);
  }
}
