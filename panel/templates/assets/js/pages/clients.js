// ── Clients : les frpc connectés à un frps, et les ports qu'ils hébergent ──
// Une ligne par client : nom d'utilisateur frp, adresse, version, état, ports
// publics, trafic du jour et connexions actives. Rafraîchi toutes les dix
// secondes.

import { t, getLocale } from '../i18n.js';
import { api } from '../api.js';
import { instanceIds, displayName, can } from '../store.js';
import {
  h, icon, button, busy, select, badge, emptyState, pageHeader, card, callout, toast, toastError,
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

/** Détail du trafic de chaque tunnel du client.
 *  Traffic details for each of the client's tunnels. */
function tunnelDetails(c) {
  const ports = c.ports || [];
  if (!ports.length) return null;
  return h('div', { class: 'client-tunnels' },
    h('div', { class: 'client-tunnels-title' }, t('clients.tunnelTraffic')),
    ports.map((p) => h('div', { class: 'client-tunnel' },
      h('div', { class: 'client-tunnel-name' },
        h('span', { class: 'mono' }, p.name),
        badge(p.type),
        p.where ? h('span', { class: 'muted mono' }, p.where) : null),
      h('div', { class: 'client-tunnel-stats' },
        trafficLine('download', p.todayIn, t('clients.received')),
        trafficLine('upload', p.todayOut, t('clients.sent'), true),
        h('span', { class: 'client-conns' }, connectionsText(p.connections))))));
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
  const head = ['client', 'address', 'version', 'ports', 'traffic', 'last'].map((key) => h('th', null, t(`clients.col.${key}`)));

  const row = (c, index) => {
    const name = clientName(c);
    const last = c.lastConnected
      ? h('td', {
        class: 'client-last-cell muted', 'data-label': t('clients.col.last'),
        title: new Date(c.lastConnected * 1000).toLocaleString(),
      }, ago(Math.round(now - c.lastConnected)))
      : h('td', { class: 'client-last-cell muted', 'data-label': t('clients.col.last') }, '—');
    const key = [S.iid, c.clientID, c.user, c.ip, c.hostname].filter(Boolean).join('\u0000');
    const expanded = S.expanded.has(key);
    const details = tunnelDetails(c);
    const detailId = `client-detail-${index}`;
    const detail = details
      ? h('tr', { class: 'client-detail-row', id: detailId, hidden: !expanded },
        h('td', { colspan: '6' }, details))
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

  return h('section', { class: 'card' },
    h('div', { class: 'card-head' },
      h('div', null,
        h('h2', { class: 'card-title' }, t('clients.list')),
        h('p', { class: 'card-desc' }, t('clients.countLine', { online, total: clients.length })))),
    h('div', { class: 'fw-table-wrap client-table-wrap' },
      h('table', { class: 'fw-table client-table' },
        h('thead', null, h('tr', null, head)),
        h('tbody', null, clients.map((c, i) => row(c, i))))));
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
        pageHeader({ title: t('clients.title'), description: t('clients.description') }),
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
        title: t('clients.title'), description: t('clients.description'),
        actions: [ids.length > 1 ? instSel : null, refresh].filter(Boolean),
      }),
      S.els.body));

    await load();
    S.timer = setInterval(load, POLL_MS);
  },

  unmount() {
    clearInterval(S.timer);
    S.timer = null;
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
    render();
  } catch (e) {
    if (seq === loadSeq) toastError(e);
  }
}
