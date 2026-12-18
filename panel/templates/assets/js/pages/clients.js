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

const S = { iid: '', timer: null, els: {}, expanded: new Set(), sortKey: '', sortDir: '' };

// Colonnes du tableau, dans l'ordre d'affichage, et sens du premier clic.
// Table columns, in display order, and direction of the first click.
const COLUMNS = ['client', 'address', 'quality', 'version', 'ports', 'traffic', 'last'];
const SORT_DEFAULT_DIR = {
  client: 'asc', address: 'asc', quality: 'asc', version: 'desc',
  ports: 'desc', traffic: 'desc', last: 'desc',
};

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

/** Ordre des ports : protocole, puis numéro de port — domaine ou nom à défaut.
 *  Port order: protocol, then port number — domain or name when there is none. */
function comparePorts(a, b) {
  const ta = String(a.type || '');
  const tb = String(b.type || '');
  if (ta !== tb) return ta < tb ? -1 : 1;
  const ka = a.where || a.name || '';
  const kb = b.where || b.name || '';
  if (/^\d+$/.test(ka) && /^\d+$/.test(kb)) return Number(ka) - Number(kb);
  const cmp = ka.localeCompare(kb, undefined, { numeric: true });
  if (cmp) return cmp;
  return a.name < b.name ? -1 : a.name > b.name ? 1 : 0;
}

/** Ports hébergés : « 2022 · tcp », ou le domaine pour http et https.
 *  Un port par ligne, trié par protocole puis par numéro.
 *  Hosted ports: "2022 · tcp", or the domain for http and https.
 *  One port per line, sorted by protocol then port number. */
function portsCell(c) {
  const ports = c.ports || [];
  if (!ports.length) return h('span', { class: 'muted' }, t('clients.noPorts'));
  return h('div', { class: 'client-ports' },
    [...ports].sort(comparePorts).map((p) => h('span', {
      class: `badge ${p.status === 'online' ? 'badge-info' : ''}`.trim(),
      title: p.where ? `${p.name} · ${p.type}` : `${p.name} · ${t('clients.privatePort')}`,
    },
      h('span', { class: 'mono' }, p.where || p.name),
      h('span', { class: 'muted' }, ` ${p.type}`))));
}

/** Valeur de tri d'un client pour une colonne ; null si elle manque.
 *  A client's sort value for a column; null when it is missing. */
function sortValue(c, key) {
  switch (key) {
    case 'client': return clientName(c);
    case 'address': return c.ip || null;
    case 'quality': {
      const rtt = c.quality ? Number(c.quality.rtt_ms) : NaN;
      return Number.isFinite(rtt) ? rtt : null;
    }
    case 'version': return c.version || null;
    case 'ports': return (c.ports || []).length;
    case 'traffic': return (Number(c.todayIn) || 0) + (Number(c.todayOut) || 0);
    case 'last': return c.lastConnected > 0 ? c.lastConnected : null;
    default: return null;
  }
}

/** Adresses comparées en nombres pour IPv4, en texte sinon (IPv6, noms).
 *  Addresses compared as numbers for IPv4, as text otherwise (IPv6, names). */
function compareAddress(a, b) {
  const octets = (s) => s.split('.').map(Number);
  const xa = octets(a);
  const xb = octets(b);
  const ipv4 = (xs) => xs.length === 4 && xs.every((n) => Number.isInteger(n) && n >= 0 && n <= 255);
  if (ipv4(xa) && ipv4(xb)) {
    for (let i = 0; i < 4; i += 1) {
      if (xa[i] !== xb[i]) return xa[i] - xb[i];
    }
    return 0;
  }
  return a.localeCompare(b, undefined, { numeric: true });
}

/** Versions frpc comparées nombre par nombre (« 0.72.1 » après « 0.9.0 »).
 *  frpc versions compared number by number ("0.72.1" after "0.9.0"). */
function compareVersion(a, b) {
  const parts = (v) => String(v).replace(/^v/i, '').split(/[^0-9A-Za-z]+/).filter(Boolean);
  const xa = parts(a);
  const xb = parts(b);
  const count = Math.max(xa.length, xb.length);
  for (let i = 0; i < count; i += 1) {
    const x = xa[i] ?? '0';
    const y = xb[i] ?? '0';
    if (/^\d/.test(x) && /^\d/.test(y)) {
      if (Number(x) !== Number(y)) return Number(x) - Number(y);
    } else if (x !== y) {
      return x < y ? -1 : 1;
    }
  }
  return 0;
}

/** Clients triés selon la colonne choisie ; l'ordre de l'API sert de départ
 *  et les valeurs absentes restent en fin de liste.
 *  Clients sorted by the chosen column; the API order is the starting point
 *  and missing values stay at the end of the list. */
function sortedClients(clients) {
  if (!S.sortKey || !S.sortDir) return clients;
  const collator = new Intl.Collator(getLocale(), { numeric: true, sensitivity: 'base' });
  const direction = S.sortDir === 'asc' ? 1 : -1;
  return [...clients].sort((a, b) => {
    const va = sortValue(a, S.sortKey);
    const vb = sortValue(b, S.sortKey);
    if (va == null || vb == null) {
      if (va == null && vb == null) return 0;
      return va == null ? 1 : -1;
    }
    let cmp;
    if (S.sortKey === 'address') cmp = compareAddress(va, vb);
    else if (S.sortKey === 'version') cmp = compareVersion(va, vb);
    else if (typeof va === 'number' && typeof vb === 'number') cmp = va - vb;
    else cmp = collator.compare(String(va), String(vb));
    return cmp * direction;
  });
}

/** Clic sur un en-tête : sens naturel de la colonne, puis l'inverse, puis
 *  retour à l'ordre par défaut. L'ordre de l'API reste le point de départ.
 *  Header click: the column's natural direction, then the reverse, then back
 *  to the default order. The API order stays the starting point. */
function sortBy(key) {
  if (S.sortKey !== key) {
    S.sortKey = key;
    S.sortDir = SORT_DEFAULT_DIR[key];
  } else if (S.sortDir === SORT_DEFAULT_DIR[key]) {
    S.sortDir = S.sortDir === 'asc' ? 'desc' : 'asc';
  } else {
    S.sortKey = '';
    S.sortDir = '';
  }
  render();
}

/** Sur mobile l'en-tête du tableau est masqué : la même sélection de tri
 *  reste accessible au-dessus du tableau.
 *  On mobile the table head is hidden: the same sort choice stays reachable
 *  above the table. */
function sortBar() {
  const colSel = select([
    { value: '', label: t('clients.sortDefault') },
    ...COLUMNS.map((key) => ({ value: key, label: t(`clients.col.${key}`) })),
  ], S.sortKey, { class: 'select select-inline', id: 'client-sort-col', 'aria-label': t('clients.sortLabel') });
  colSel.addEventListener('change', () => {
    S.sortKey = colSel.value;
    S.sortDir = S.sortKey ? SORT_DEFAULT_DIR[S.sortKey] : '';
    render();
  });
  const asc = S.sortDir === 'asc';
  const dirBtn = S.sortKey
    ? button(asc ? t('clients.sortAscending') : t('clients.sortDescending'), {
      id: 'client-sort-dir', iconName: 'chevron-down',
      onClick: () => { S.sortDir = asc ? 'desc' : 'asc'; render(); },
    })
    : null;
  if (dirBtn && asc) dirBtn.querySelector('.icon').style.transform = 'rotate(180deg)';
  return h('div', { class: 'client-sort-bar' }, selectPill(t('clients.sortLabel'), colSel), dirBtn);
}

function table(frps) {
  const all = frps.clients || [];
  if (!all.length) {
    return h('div', { class: 'card' }, emptyState({
      iconName: 'laptop', title: t('clients.emptyTitle'), text: t('clients.emptyText'),
    }));
  }
  const now = Date.now() / 1000;
  const online = all.filter((c) => c.online).length;
  const clients = sortedClients(all);
  const head = COLUMNS.map((key) => {
    const label = t(`clients.col.${key}`);
    const active = S.sortKey === key ? S.sortDir : '';
    const cls = ['client-sort-head'];
    if (key === 'traffic' || key === 'last') cls.push(`client-${key}-head`);
    return h('th', {
      class: cls.join(' '), scope: 'col',
      'aria-sort': active === 'asc' ? 'ascending' : active === 'desc' ? 'descending' : 'none',
    }, h('button', {
      type: 'button',
      class: `client-sort-btn${active ? ` is-active is-${active}` : ''}`,
      title: t('clients.sortBy', { column: label }),
      dataset: { sortKey: key },
      onClick: () => sortBy(key),
    }, label, active ? icon('chevron-down') : null));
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
    sectionHead({ title: t('clients.list'), description: t('clients.countLine', { online, total: all.length }) }),
    h('div', { class: 'card' },
      sortBar(),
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
    S.sortKey = '';
    S.sortDir = '';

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

/** Élément du corps qui avait le focus, pour le retrouver après un rendu
 *  (rafraîchissement ou tri) : identifiant, ou clé de colonne pour un en-tête.
 *  Element in the body that had focus, to find it again after a render
 *  (refresh or sort): id, or column key for a header. */
function focusedControl() {
  const el = document.activeElement;
  if (!el || !S.els.body || !S.els.body.contains(el)) return null;
  if (el.id) return `#${el.id}`;
  const key = el.dataset && el.dataset.sortKey;
  return key ? `[data-sort-key="${key}"]` : null;
}

function render() {
  if (!S.els.body) return;
  const focus = focusedControl();
  S.els.body.replaceChildren(body(S.frps));
  if (focus) S.els.body.querySelector(focus)?.focus();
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
