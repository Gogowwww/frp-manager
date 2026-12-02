// ── Page Serveur : état et configuration de frps ─────────────────────────
// La configuration de frps vivait dans Réglages → Configuration, à côté de
// celle de frpc. Elle a sa page : c'est le serveur public, on y revient pour
// son port, son jeton, son tableau de bord et ses clients.
// Server page: frps status and configuration. frps configuration used to live
// in Settings → Configuration next to frpc's. It has its own page: it is the
// public server, opened for its port, token, dashboard and clients.
// Retirée de la navigation en attendant une refonte : ce module reste prêt.
// Removed from navigation pending a rework: this module is kept ready.

import { t } from '../i18n.js';
import { store, can, instanceIds, displayName, technicalLabel, statusOf } from '../store.js';
import { h, icon, button, callout, emptyState, pageHeader } from '../ui.js';
import { navigate, replaceParams } from '../router.js';
import { mountConfig, configCanLeave, unmountConfig } from './config.js';

const S = { iid: '', els: {} };
const frpsIds = () => instanceIds((i) => i.type === 'frps');

function statusBadge(inst) {
  const status = statusOf(inst);
  if (status === 'running') return h('span', { class: 'badge badge-success' }, h('span', { class: 'dot dot-pulse' }), t('status.running'));
  if (status === 'stopped') return h('span', { class: 'badge badge-danger' }, h('span', { class: 'dot' }), t('status.stopped'));
  return h('span', { class: 'badge' }, h('span', { class: 'dot' }), t('status.missing'));
}

// Aperçu : ce qu'on veut savoir avant de toucher au port ou au jeton
// Overview: what one wants to know before touching the port or the token
function overview() {
  const inst = store.instances[S.iid] || {};
  const running = statusOf(inst) === 'running';
  const actions = [
    running && can('ports.view') && button(t('server.clients'), { size: 'sm', iconName: 'laptop', onClick: () => navigate('clients', { iid: S.iid }) }),
    running && can('firewall.view') && button(t('server.firewall'), { size: 'sm', iconName: 'shield', onClick: () => navigate('firewall', { iid: S.iid }) }),
    can('logs.view') && button(t('server.logs'), { size: 'sm', iconName: 'logs', onClick: () => navigate('logs', { iid: S.iid }) }),
  ].filter(Boolean);
  return h('section', { class: 'card' },
    h('div', { class: 'svc-head' },
      h('div', { class: 'svc-icon' }, icon('server')),
      h('div', { style: { minWidth: '0' } },
        h('h2', { class: 'card-title' }, displayName(S.iid)),
        h('div', { class: 'svc-meta' }, statusBadge(inst)),
        h('p', { class: 'svc-sub', title: technicalLabel(S.iid) }, technicalLabel(S.iid)))),
    h('div', { class: 'card-body' },
      h('dl', { class: 'kv' },
        h('dt', null, t('server.configFile')),
        h('dd', { class: 'mono', title: inst.config_path || inst.config || '' }, inst.config_path || inst.config || '—')),
      actions.length ? h('div', { class: 'page-actions', style: { marginTop: '16px' } }, actions) : null));
}

export default {
  id: 'server',
  title: () => t('server.title'),
  perm: 'config.read',

  async mount(view, params = {}) {
    const ids = frpsIds();
    S.iid = ids.includes(params.iid) ? params.iid : ids[0] || '';
    if (params.iid && params.iid !== S.iid) replaceParams({ iid: S.iid });

    const page = h('div', { class: 'page' });
    const headerActions = h('div', { class: 'page-actions' });
    page.append(pageHeader({ title: t('server.title'), description: t('server.description'), iconName: 'server', actions: [headerActions] }));

    if (!S.iid) {
      page.append(h('div', { class: 'card' }, emptyState({
        iconName: 'server', title: t('server.emptyTitle'), text: t('server.emptyText'),
        actions: [button(t('nav.dashboard'), { onClick: () => navigate('dashboard') })],
      })));
      view.append(page);
      return;
    }

    const form = h('div');
    S.els.overview = overview();
    page.append(S.els.overview,
      h('section', { style: { marginTop: '24px' } },
        h('div', { class: 'section-head' },
          h('div', null,
            h('h2', { class: 'section-title' }, t('server.configTitle')),
            h('p', { class: 'section-desc' }, t('server.configDesc')))),
        h('div', { class: 'form-stack', style: { gap: '16px' } },
          callout({ type: 'info', iconName: 'info', compact: true, text: t('server.restartNote') }),
          form)));
    view.append(page);

    await mountConfig(form, {
      params: { iid: S.iid }, actions: headerActions, only: 'frps',
      onInstanceChange: (iid) => {
        S.iid = iid;
        const el = overview();
        S.els.overview.replaceWith(el);
        S.els.overview = el;
      },
    });
  },

  canLeave() { return configCanLeave(); },

  unmount() { unmountConfig(); S.els = {}; },
};
