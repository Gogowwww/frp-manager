// ── Tableau de bord : état et pilotage des services frp ───────────────────

import { t } from '../i18n.js';
import { api, apiOk, post } from '../api.js';
import {
  store, can, instanceIds, displayName, technicalLabel, statusOf, isDocker, detect, refreshStatus, loadNicknames,
} from '../store.js';
import {
  h, icon, button, busy, toast, toastResult, toastError, confirmDialog, promptDialog, menuButton,
  switchControl, switchRow, openDialog, callout, emptyState, pageHeader, sectionHead, field, input, select, segmented, setFieldError,
} from '../ui.js';
import { navigate } from '../router.js';
import { renderLog } from './updates.js';

let unsubscribe = null;
let lastSignature = '';
// Configs sans service (mode systemd), relues quand la liste des instances change
// Configs without a service (systemd mode), read again when the instance list changes
let orphanKey = '';
let orphanSeq = 0;

// Même règle que le serveur (instanceSuffixRe) / Same rule as the server (instanceSuffixRe)
const SUFFIX_RE = /^[a-z0-9][a-z0-9_-]{0,31}$/;

/** Nom final de l'instance, comme newInstanceID côté serveur : « frps » ou
 *  « frps-vps » pour un frps ne répètent pas le préfixe ; '' si le nom est
 *  refusé, 'other' s'il désigne l'autre type (« frpc » pour un frps).
 *  Final instance name, like newInstanceID on the server: "frps" or "frps-vps"
 *  for an frps do not repeat the prefix; '' if the name is rejected, 'other' if
 *  it points at the other type ("frpc" for an frps). */
function instanceIdOf(type, suffix) {
  if (suffix === type) return type;
  const rest = suffix.startsWith(`${type}-`) ? suffix.slice(type.length + 1) : suffix;
  const other = type === 'frps' ? 'frpc' : 'frps';
  if (rest === other || rest.startsWith(`${other}-`)) return 'other';
  return SUFFIX_RE.test(rest) ? `${type}-${rest}` : '';
}

/** Suffixe d'instance tiré du nom du fichier importé : frpc-maison.toml →
 *  « maison », frpc.toml → « frpc », vps.toml → « vps ».
 *  Instance suffix taken from the imported file name: frpc-home.toml →
 *  "home", frpc.toml → "frpc", vps.toml → "vps". */
function importSuffix(fileName, type) {
  let stem = fileName.replace(/\.toml$/i, '').toLowerCase().replace(/[^a-z0-9_-]+/g, '-');
  if (stem === type) return type;
  const other = type === 'frps' ? 'frpc' : 'frps';
  stem = stem.replace(new RegExp(`^${type}-`), '').replace(new RegExp(`^${other}-`), '');
  return stem;
}

/** Type détecté dans le contenu, sinon dans le nom du fichier (frps-…, frpc-…),
 *  sinon ''. / Type detected in the content, otherwise in the file name
 *  (frps-…, frpc-…), otherwise ''. */
function importType(fileName, detected) {
  if (detected) return detected;
  const stem = fileName.toLowerCase();
  if (stem.startsWith('frps')) return 'frps';
  if (stem.startsWith('frpc')) return 'frpc';
  return '';
}

export default {
  id: 'dashboard',
  title: () => t('nav.dashboard'),
  perm: 'instances.view',

  mount(view) {
    const alerts = h('div', { class: 'form-stack' });
    const grid = h('div', { class: 'svc-grid' });
    const orphanSlot = h('div', { class: 'form-stack', hidden: true });
    const detectBtn = button(t('dashboard.redetect'), {
      iconName: 'refresh',
      onClick: () => busy(detectBtn, async () => {
        try {
          orphanKey = '';
          await detect();
          toast(t('dashboard.detected'), 'success', 2000);
        } catch (e) { toastError(e); }
      }),
    });
    const newBtn = can('instances.create')
      ? button(t('dashboard.newInstance'), { iconName: 'plus', onClick: () => newInstance() })
      : null;
    const importBtn = can('instances.create')
      ? button(t('dashboard.importInstance'), { iconName: 'upload', onClick: () => newInstance(true) })
      : null;

    // Un bouton par service frps/frpc absent (supprimé depuis le tableau de bord)
    const reinstallSlot = h('div', { style: { display: 'contents' } });
    view.append(h('div', { class: 'page' },
      pageHeader({ title: t('dashboard.title'), description: t('dashboard.description'), iconName: 'dashboard', actions: [reinstallSlot, importBtn, newBtn, detectBtn] }),
      alerts,
      orphanSlot,
      h('section', null,
        sectionHead({ title: t('dashboard.servicesTitle'), description: t('dashboard.servicesDesc') }),
        grid)));

    const render = () => {
      const signature = JSON.stringify([store.instances, store.nicknames, store.hasPassword, store.updates, store.inDocker, store.standalone, store.ready]);
      if (signature === lastSignature) return;
      lastSignature = signature;
      renderAlerts(alerts);
      renderGrid(grid);
      renderReinstall(reinstallSlot);
      loadOrphans(orphanSlot);
    };
    lastSignature = '';
    orphanKey = '';
    unsubscribe = store.subscribe(render);
    render();
  },

  unmount() {
    if (unsubscribe) unsubscribe();
    unsubscribe = null;
  },
};

function renderAlerts(host) {
  const items = [];
  if (!store.hasPassword && store.me?.owner) {
    items.push(callout({
      type: 'danger', title: t('dashboard.noPasswordTitle'), text: t('dashboard.noPasswordText'),
      actions: [button(t('dashboard.setPassword'), { variant: 'primary', size: 'sm', onClick: () => navigate('settings') })],
    }));
  }
  if (store.inDocker && !store.standalone) {
    items.push(callout({ type: 'warn', compact: true, iconName: 'box', title: t('dashboard.dockerTitle'), text: t('dashboard.dockerText') }));
  }
  host.replaceChildren(...items);
  host.hidden = !items.length;
}

function renderGrid(grid) {
  if (!store.ready) {
    grid.replaceChildren(...[1, 2].map(() => h('div', { class: 'skeleton', style: { height: '220px' } })));
    return;
  }
  const ids = instanceIds();
  if (!ids.length) {
    grid.replaceChildren(h('div', { class: 'card', style: { gridColumn: '1 / -1' } }, emptyState({
      iconName: 'server',
      title: t('dashboard.emptyTitle'),
      text: t(store.standalone ? 'dashboard.emptyTextStandalone' : store.inDocker ? 'dashboard.emptyTextDocker' : 'dashboard.emptyText'),
      actions: store.inDocker || !can('updates.install') ? [] : [button(t('dashboard.installFrp'), { variant: 'primary', iconName: 'download', onClick: () => navigate('settings', { s: 'updates' }) })],
    })));
    return;
  }
  grid.replaceChildren(...ids.map(serviceCard));
}

function renderReinstall(host) {
  // Mode autonome : recréer une instance revient à recréer sa config
  // Standalone mode: creating an instance again means creating its config again
  const standalone = store.standalone;
  const missing = store.ready && (!store.inDocker || standalone) && can('updates.install')
    ? ['frps', 'frpc'].filter((type) => !instanceIds().some((iid) => {
      const inst = store.instances[iid];
      return inst.type === type && !isDocker(inst);
    }))
    : [];
  host.replaceChildren(...missing.map((type) => button(t('dashboard.reinstall', { type }), {
    iconName: 'plus', title: t(standalone ? 'dashboard.reinstallHintStandalone' : 'dashboard.reinstallHint', { type }), onClick: () => reinstall(type),
  })));
}

function serviceCard(iid) {
  const inst = store.instances[iid];
  const docker = isDocker(inst);
  const status = statusOf(inst);
  const running = status === 'running';

  const statusBadge = {
    running: h('span', { class: 'badge badge-success' }, h('span', { class: 'dot dot-pulse' }), t('status.running')),
    stopped: h('span', { class: 'badge badge-danger' }, h('span', { class: 'dot' }), t('status.stopped')),
    missing: h('span', { class: 'badge' }, h('span', { class: 'dot' }), t('status.missing')),
  }[status];

  const iconName = docker ? 'box' : inst.type === 'frps' ? 'server' : 'laptop';

  // ── Détails ──
  const details = [];
  // Adresse du serveur frps auquel un client frpc se connecte
  // frps server address an frpc client connects to
  if (inst.type === 'frpc' && inst.server) {
    details.push(['dashboard.fields.server', inst.server, inst.server]);
  }
  if (docker) {
    details.push(['dashboard.fields.image', (inst.image || '—').split('/').pop(), inst.image]);
    details.push(['dashboard.fields.container', inst.container_name || iid]);
    if (inst.network_mode) details.push(['dashboard.fields.network', inst.network_mode]);
  } else {
    const cfg = inst.config_path || '';
    details.push(['dashboard.fields.config', cfg ? cfg.replace('/etc/frp/', '') : t('dashboard.noConfig'), cfg, !inst.config_exists]);
    details.push(['dashboard.fields.service', inst.service]);
  }
  const kv = h('dl', { class: 'kv' }, details.flatMap(([label, value, title, bad]) => [
    h('dt', null, t(label)),
    h('dd', { class: 'mono', title: title || value, style: bad ? { color: 'var(--danger-text)' } : null }, value || '—'),
  ]));

  const body = [kv];
  if (status === 'missing') {
    body.unshift(callout({ type: 'warn', text: t('dashboard.binaryMissing', { type: inst.type }) }));
  }
  // frpc en marche mais tunnels absents côté frps : un processus vivant ne dit
  // pas que le tunnel fonctionne
  // frpc running but tunnels missing on the frps side: a live process does not
  // mean the tunnel works
  if (running && inst.tunnel?.state === 'down') {
    body.unshift(callout({
      type: 'danger', title: t('dashboard.tunnelDownTitle'),
      text: inst.tunnel.detail || t('dashboard.tunnelDownText'),
    }));
  }

  // Démarrage automatique (systemd uniquement)
  if (!docker && status !== 'missing' && can('instances.control')) {
    const sw = switchControl({
      checked: !!inst.status.enabled,
      label: t('dashboard.autostart'),
      onChange: async (on) => {
        sw.input.disabled = true;
        try {
          const d = await post(`/api/service/${encodeURIComponent(iid)}/${on ? 'enable' : 'disable'}`);
          toastResult(d, t(on ? 'dashboard.autostartOn' : 'dashboard.autostartOff'));
          if (!d.ok) sw.input.checked = !on;
          await refreshStatus();
        } catch (e) { sw.input.checked = !on; toastError(e); }
        sw.input.disabled = false;
      },
    });
    body.push(h('div', { class: 'switch-row' },
      h('div', { class: 'switch-text' },
        h('div', { class: 'switch-label' }, t('dashboard.autostart')),
        h('div', { class: 'switch-desc' }, t(inst.source === 'standalone' ? 'dashboard.autostartHintStandalone' : 'dashboard.autostartHint'))),
      sw));
  }

  // ── Actions ──
  const actions = [];
  if (status !== 'missing' && can('instances.control')) {
    const primary = running
      ? button(t('actions.stop'), { iconName: 'stop', onClick: () => stopService(iid, primary) })
      : button(t('actions.start'), { variant: 'primary', iconName: 'play', onClick: () => serviceAction(iid, 'start', primary) });
    const restart = button(t('actions.restart'), { iconName: 'refresh', onClick: () => serviceAction(iid, 'restart', restart) });
    actions.push(primary, restart);
  }
  actions.push(h('span', { class: 'spacer' }));
  if (inst.type === 'frpc' && can('config.read')) {
    actions.push(button(t('nav.tunnels'), { variant: 'ghost', size: 'sm', iconName: 'tunnels', onClick: () => navigate('ports', { iid }) }));
  } else if (inst.type === 'frps' && can('firewall.view')) {
    actions.push(button(t('nav.firewall'), { variant: 'ghost', size: 'sm', iconName: 'shield', onClick: () => navigate('firewall', { iid }) }));
  }

  // Menu limité à ce que le compte connecté a le droit de faire
  const menuItems = [];
  if (can('instances.control')) menuItems.push({ label: t('dashboard.rename'), icon: 'edit', onSelect: () => rename(iid) });
  if (can('logs.view')) menuItems.push({ label: t('dashboard.viewLogs'), icon: 'logs', onSelect: () => navigate('logs', { iid }) });
  if (!docker) {
    // Chaque instance a sa page de configuration, frps comme frpc.
    // Each instance has its own configuration page, frps and frpc alike.
    if (can('config.read')) menuItems.push({ label: t('dashboard.editConfig'), icon: 'config', onSelect: () => navigate('instance', { iid }) });
    if (can('config.read')) menuItems.push({ label: t('dashboard.exportConfig'), icon: 'download', onSelect: () => exportConfig(iid) });
    // Recharger applique la config en vigueur : à chaud pour frpc, par un
    // redémarrage automatique pour frps
    // Reload applies the current config: live for frpc, through an automatic
    // restart for frps
    if (running && can('instances.control')) {
      menuItems.push('sep', { label: t('dashboard.reload'), icon: 'refresh', onSelect: () => serviceAction(iid, 'reload') });
    }
  }
  if (can('instances.delete')) {
    menuItems.push('sep', { label: t('common.delete'), icon: 'trash', danger: true, onSelect: () => deleteInstance(iid) });
  }
  if (menuItems[0] === 'sep') menuItems.shift();

  return h('article', { class: `card svc${running ? ' is-running' : ''}`, 'aria-label': displayName(iid) },
    h('div', { class: 'svc-head' },
      h('div', { class: 'svc-icon' }, icon(iconName, 'icon-lg')),
      h('div', { class: 'svc-title' },
        h('h2', { class: 'svc-name', title: displayName(iid) }, displayName(iid)),
        h('div', { class: 'svc-meta' }, statusBadge, h('p', { class: 'svc-sub', title: technicalLabel(iid) }, technicalLabel(iid)))),
      menuItems.length ? menuButton(menuItems) : null),
    h('div', { class: 'svc-body' }, body),
    h('div', { class: 'svc-actions' }, actions));
}

/** Télécharge le fichier de configuration de l'instance tel qu'il est sur le
 *  disque. / Downloads an instance's configuration file as it is on disk. */
async function exportConfig(iid) {
  try {
    const d = await apiOk(`/api/config/${encodeURIComponent(iid)}`);
    if (!d.exists) { toast(t('dashboard.exportMissing'), 'error'); return; }
    const name = `${iid}.toml`;
    const url = URL.createObjectURL(new Blob([d.content || ''], { type: 'application/toml' }));
    const link = h('a', { href: url, download: name });
    document.body.append(link);
    link.click();
    link.remove();
    // Laissez le navigateur démarrer le téléchargement avant de libérer le blob
    // Let the browser start the download before freeing the blob
    setTimeout(() => URL.revokeObjectURL(url), 1000);
    toast(t('dashboard.exported', { name }), 'success');
  } catch (e) { toastError(e); }
}

async function serviceAction(iid, action, btn) {
  await busy(btn, async () => {
    try {
      const d = await post(`/api/service/${encodeURIComponent(iid)}/${action}`);
      toastResult(d, t(`actions.done.${action}`, { name: displayName(iid) }));
    } catch (e) { toastError(e); }
    setTimeout(() => refreshStatus().catch(() => {}), 700);
  });
}

async function stopService(iid, btn) {
  const inst = store.instances[iid];
  const ok = await confirmDialog({
    title: t('dashboard.stopTitle', { name: displayName(iid) }),
    message: t(inst.type === 'frpc' ? 'dashboard.stopTextClient' : 'dashboard.stopTextServer'),
    confirmLabel: t('actions.stop'),
    danger: true,
  });
  if (ok) await serviceAction(iid, 'stop', btn);
}

async function deleteInstance(iid) {
  const inst = store.instances[iid];
  const docker = isDocker(inst);
  const name = displayName(iid);

  // Container : l'image et la config montée ne sont connues que de Docker
  let image = null;
  let configPath = docker ? null : (inst.config_exists ? inst.config_path : null);
  if (docker) {
    try {
      const info = await api(`/api/instance/${encodeURIComponent(iid)}/delete-info`);
      if (!info.ok) { toastResult(info); return; }
      ({ image, config_path: configPath } = info);
    } catch (e) { toastError(e); return; }
  }

  const result = await openDialog({
    title: t('dashboard.deleteTitle', { name }),
    size: 'sm',
    build: ({ close }) => {
      const body = [h('p', { style: { color: 'var(--text-2)' } },
        docker ? t('dashboard.deleteTextDocker', { container: inst.container_name || iid })
          : t(inst.source === 'standalone' ? 'dashboard.deleteTextStandalone' : 'dashboard.deleteTextService', { service: inst.service }))];
      let imageRow = null;
      if (image) {
        imageRow = switchRow({
          label: t('dashboard.deleteImage'),
          description: t('dashboard.deleteImageHint', { image }),
          checked: true,
        });
        body.push(imageRow);
      }
      let cfgRow = null;
      if (configPath) {
        cfgRow = switchRow({
          label: t('dashboard.deleteConfig'),
          description: t('dashboard.deleteConfigHint', { path: configPath }),
        });
        body.push(cfgRow);
      }
      body.push(callout({ type: 'danger', compact: true, text: t('dashboard.deleteWarning') }));
      return {
        body: [h('div', { class: 'form-stack' }, body)],
        foot: [
          button(t('common.cancel'), { onClick: () => close(undefined), autofocus: true }),
          button(t('common.delete'), {
            variant: 'danger', iconName: 'trash',
            onClick: () => close({
              delete_image: !!(imageRow && imageRow.input.checked),
              delete_config: !!(cfgRow && cfgRow.input.checked),
            }),
          }),
        ],
      };
    },
  }).result;
  if (!result) return;
  try {
    const d = await api(`/api/instance/${encodeURIComponent(iid)}`, { method: 'DELETE', body: result });
    toastResult(d, t('dashboard.deleted', { name }));
    if (d.ok) {
      // Retirer la carte tout de suite, sans attendre la nouvelle détection
      const { [iid]: _gone, ...rest } = store.instances;
      store.set({ instances: rest });
      await loadNicknames();
    }
  } catch (e) { toastError(e); }
  await detect().catch(() => {});
}

/** Recrée le service frps ou frpc supprimé (programme retéléchargé s'il manque). */
async function reinstall(type) {
  const ok = await confirmDialog({
    title: t('dashboard.reinstallTitle', { type }),
    message: t(store.standalone ? 'dashboard.reinstallTextStandalone' : 'dashboard.reinstallText', { type }),
    confirmLabel: t('dashboard.reinstall', { type }),
  });
  if (!ok) return;
  try {
    const d = await post(`/api/instance/reinstall/${type}`);
    if (!d.ok) { toastResult(d); return; }
  } catch (e) { toastError(e); return; }

  const term = h('pre', { class: 'term', 'data-empty': t('updates.logEmpty'), 'aria-live': 'polite' });
  openDialog({
    title: t('dashboard.reinstallingTitle', { type }),
    build: ({ close }) => ({ body: [term], foot: [button(t('common.close'), { onClick: () => close(undefined) })] }),
  });
  // Le suivi continue si la fenêtre est fermée : la fin est annoncée par un toast
  const tick = async () => {
    try {
      const r = await api('/api/update/log');
      renderLog(term, r.lines || []);
      if (!r.running) {
        toast(t(r.success ? 'dashboard.reinstalled' : 'updates.installFailed', { type }), r.success ? 'success' : 'error');
        await detect().catch(() => {});
        return;
      }
    } catch { /* on réessaie */ }
    setTimeout(tick, 1100);
  };
  tick();
}

/** Nouvelle instance frps ou frpc : nom (suffixe), configuration par défaut ou
 *  copiée d'une instance du même type. Créée arrêtée.
 *  New frps or frpc instance: name (suffix), default configuration or copied
 *  from an instance of the same type. Created stopped. */
async function newInstance(importFirst = false) {
  const standalone = store.standalone;
  let type = 'frpc';
  // Valeur du choix « Importer un fichier .toml » dans la liste des configurations
  // Value of the "Import a .toml file" choice in the configuration list
  const IMPORT = '__import__';
  const result = await openDialog({
    title: t('dashboard.new.title'),
    description: t('dashboard.new.description'),
    build: ({ close }) => {
      const nameInput = input({
        mono: true, maxLength: 32, autocomplete: 'off', spellcheck: false, autofocus: true,
        placeholder: t('dashboard.new.namePlaceholder'),
      });
      const preview = h('p', { class: 'field-hint', 'aria-live': 'polite' });
      const copySelect = select([], '');
      const copyHint = h('p', { class: 'field-hint' });
      const errorBox = h('div', { hidden: true });
      // Import d'un ou plusieurs fichiers complets : leur contenu part tel quel
      // au serveur, avec un aperçu par fichier
      // Import of one or more complete files: their content is sent to the
      // server as is, with a preview for each file
      let importItems = [];
      let importSeq = 0;
      let importSuggested = '';
      const file = h('input', { type: 'file', accept: '.toml,text/plain', multiple: true, hidden: true });
      const fileBtn = button(t('dashboard.new.importChoose'), { size: 'sm', iconName: 'upload', onClick: () => file.click() });
      const fileChosen = h('p', { class: 'field-hint' }, t('dashboard.new.importNoFile'));
      const importList = h('div', { class: 'form-stack' });
      const bulkHint = h('p', { class: 'field-hint', hidden: true }, t('dashboard.new.importBulkHint'));
      const importBox = h('div', { class: 'form-stack', hidden: true },
        h('div', { class: 'row-actions' }, fileBtn, file), fileChosen, importList, bulkHint);
      // Créée, l'instance s'ouvre sur sa configuration : c'est là qu'on renseigne
      // le serveur et le jeton avant de la démarrer.
      // Created, the instance opens on its configuration: that is where the
      // server and token are filled in before starting it.
      const configure = switchRow({
        label: t('dashboard.new.configure'),
        description: t('dashboard.new.configureHint'),
        checked: true,
      });
      // Fichier déposé à la main : son nom suit le type choisi (frpc-nom.toml ou frps-nom.toml)
      // File dropped by hand: its name follows the chosen type (frpc-name.toml or frps-name.toml)
      const manualBox = h('div');
      const suffix = () => nameInput.value.trim().toLowerCase();
      const refresh = () => {
        // Aperçu des fichiers créés, seulement pour un nom valide (ou l'exemple)
        // Preview of the files created, only for a valid name (or the example)
        // Nom final affiché : en minuscules, préfixe du type pas répété
        // Final name shown: lowercase, type prefix not repeated
        const final = instanceIdOf(type, suffix() || t('dashboard.new.namePlaceholder'));
        const id = final === 'other' ? '' : final;
        preview.hidden = !id;
        preview.textContent = t(standalone ? 'dashboard.new.previewStandalone' : 'dashboard.new.preview',
          { id, path: `/etc/frp/${id}.toml`, service: `${id}.service` });
        // Copie possible depuis une instance du même type dont la config est lisible ici
        // Copy possible from an instance of the same type whose config is readable here
        const sources = instanceIds((i) => i.type === type && !isDocker(i) && i.config_exists);
        const previous = copySelect.value;
        copySelect.replaceChildren(
          h('option', { value: '' }, t('dashboard.new.copyNone')),
          ...sources.map((iid) => h('option', { value: iid }, t('dashboard.new.copyFrom', { name: displayName(iid) }))),
          h('option', { value: IMPORT }, t('dashboard.new.importOption')));
        copySelect.value = previous === IMPORT || sources.includes(previous) ? previous : '';
        const importing = copySelect.value === IMPORT;
        importBox.hidden = !importing;
        copyHint.textContent = t(importing ? 'dashboard.new.importHint'
          : copySelect.value ? `dashboard.new.copyHint.${type}` : `dashboard.new.defaultHint.${type}`);
        // Le fichier importé est déjà complet : le rappel sur les fichiers déposés à la main n'a pas sa place
        // The imported file is already complete: the reminder about hand-dropped files does not belong here
        manualBox.hidden = importing;
        manualBox.replaceChildren(callout({ type: 'neutral', compact: true, text: t(standalone ? 'dashboard.new.manualStandalone' : 'dashboard.new.manual', { type }) }));
        // Un seul fichier : nom, type et « configurer » s'appliquent ; plusieurs
        // fichiers : chacun prend son nom et son type du fichier
        // One file: name, type and "configure" apply; several files: each takes
        // its name and type from the file
        nameField.hidden = importing && importItems.length > 1;
        typeField.hidden = importing && importItems.length > 1;
        configure.hidden = importing && importItems.length > 1;
        bulkHint.hidden = !(importing && importItems.length > 1);
      };
      const typeControl = segmented(['frpc', 'frps'].map((v) => ({
        value: v, label: t(`instance.type.${v}`), icon: v === 'frps' ? 'server' : 'laptop',
      })), type, (v) => { type = v; refresh(); }, { label: t('dashboard.new.type') });
      const typeField = h('div', { class: 'field' }, h('span', { class: 'field-label' }, t('dashboard.new.type')), typeControl);
      const nameField = h('div', null,
        field({ label: t('dashboard.new.name'), hint: t('dashboard.new.nameHint'), control: nameInput }), preview);

      // Carte d'un fichier : type, serveur, tunnels détectés et conflits
      // One file's card: type, server, detected tunnels and conflicts
      const importCard = (item) => {
        const s = item.summary;
        if (item.error) return callout({ type: 'danger', compact: true, title: item.file.name, text: item.error });
        const lines = [];
        if (s?.server) lines.push(h('div', { class: 'mono' }, t('dashboard.new.importServer', { server: s.server })));
        if (s?.type === 'frpc') {
          if (s.tunnels?.length) {
            lines.push(h('div', null,
              h('strong', null, t('dashboard.new.importPorts')),
              h('ul', { class: 'admin-steps' }, s.tunnels.map((x) => h('li', null, x)))));
          } else {
            lines.push(h('p', { class: 'field-hint' }, t('dashboard.new.importNoTunnels')));
          }
          if (s.visitors > 0) lines.push(h('p', { class: 'field-hint' }, t('dashboard.new.importVisitors', { count: s.visitors })));
        }
        if (item.conflicts.length) {
          lines.push(h('div', { style: { marginTop: '6px' } },
            h('strong', null, t('dashboard.new.importConflictTitle')),
            h('ul', { class: 'admin-steps' }, item.conflicts.map((x) => h('li', null, x)))));
        }
        return callout({
          type: item.conflicts.length ? 'warn' : 'neutral',
          compact: true,
          iconName: s?.type === 'frps' ? 'server' : 'laptop',
          title: `${item.file.name}${s?.type ? ` · ${s.type}` : ''}`,
          text: !s ? t('dashboard.new.importLoading') : lines.length ? h('div', null, lines) : t('dashboard.new.importNoTunnels'),
        });
      };
      const renderImports = () => {
        importList.replaceChildren(...importItems.map(importCard));
        fileChosen.hidden = importItems.length > 0;
        fileChosen.textContent = t('dashboard.new.importNoFile');
        refresh();
      };
      nameInput.addEventListener('input', () => { setFieldError(nameInput, ''); refresh(); });
      copySelect.addEventListener('change', refresh);
      file.addEventListener('change', async () => {
        const files = Array.from(file.files || []);
        file.value = '';
        importItems = files.map((f) => ({ file: f, text: '', summary: null, conflicts: [], error: '' }));
        errorBox.hidden = true;
        renderImports();
        const seq = ++importSeq;
        await Promise.all(importItems.map(async (item) => {
          try { item.text = await item.file.text(); } catch { item.text = ''; }
          if (!item.text.trim()) { item.error = t('dashboard.new.importReadError'); return; }
          try {
            const d = await post('/api/instance/import-check', { content: item.text });
            if (d.ok && d.valid === false) { item.error = t('dashboard.new.importInvalidToml'); return; }
            if (d.ok) { item.summary = d; item.conflicts = d.conflicts || []; }
          } catch { /* la création validera le fichier / creation validates the file */ }
        }));
        if (seq !== importSeq) return;
        if (importItems.length === 1) {
          const item = importItems[0];
          const detected = importType(item.file.name, item.summary?.type);
          if (detected && detected !== type) {
            typeControl.querySelector(`[data-value="${detected}"]`)?.click();
          }
          const fileType = detected || type;
          const wanted = importSuffix(item.file.name, fileType);
          if (wanted && (!nameInput.value.trim() || nameInput.value === importSuggested) &&
            instanceIdOf(fileType, wanted) !== '' && instanceIdOf(fileType, wanted) !== 'other') {
            nameInput.value = wanted;
            importSuggested = wanted;
            setFieldError(nameInput, '');
          }
        }
        renderImports();
      });
      refresh();
      if (importFirst) {
        copySelect.value = IMPORT;
        refresh();
      }

      const createBtn = button(t('dashboard.new.create'), { variant: 'primary', type: 'submit', form: 'new-instance-form', iconName: 'plus' });
      const submit = (e) => {
        e.preventDefault();
        errorBox.hidden = true;
        const importing = copySelect.value === IMPORT;
        if (importing && !importItems.length) {
          errorBox.replaceChildren(callout({ type: 'danger', compact: true, text: t('dashboard.new.importNoFile') }));
          errorBox.hidden = false;
          return;
        }
        if (importing && importItems.length > 1) {
          // Plusieurs services : chacun garde son nom et son type de fichier
          // Several services: each keeps its name and type from its file
          if (importItems.some((it) => it.error)) {
            errorBox.replaceChildren(callout({ type: 'danger', compact: true, text: t('dashboard.new.importReadError') }));
            errorBox.hidden = false;
            return;
          }
          const seen = new Set();
          let invalid = false;
          for (const item of importItems) {
            item.type = importType(item.file.name, item.summary?.type) || 'frpc';
            item.suffix = importSuffix(item.file.name, item.type);
            const id = instanceIdOf(item.type, item.suffix);
            if (!id || id === 'other') {
              item.error = t('dashboard.new.importInvalidName');
              invalid = true;
            } else if (seen.has(id)) {
              item.error = t('dashboard.new.importDuplicate', { id });
              invalid = true;
            } else {
              seen.add(id);
            }
          }
          if (invalid) {
            renderImports();
            errorBox.replaceChildren(callout({ type: 'danger', compact: true, text: t('dashboard.new.importFixFiles') }));
            errorBox.hidden = false;
            return;
          }
          busy(createBtn, async () => {
            const results = [];
            for (const item of importItems) {
              try {
                const d = await post('/api/instance/create', { type: item.type, name: item.suffix, content: item.text });
                results.push({ file: item.file.name, ...d });
              } catch (err) {
                results.push({ file: item.file.name, ok: false, msg: err.message });
              }
            }
            close({ bulk: true, results });
          });
          return;
        }
        const final = instanceIdOf(type, suffix());
        if (!final || final === 'other') {
          setFieldError(nameInput, t(final ? 'dashboard.new.nameOtherType' : 'dashboard.new.nameInvalid', { other: type === 'frps' ? 'frpc' : 'frps' }));
          nameInput.focus();
          return;
        }
        const item = importItems[0];
        if (importing && (!item || !item.text)) {
          errorBox.replaceChildren(callout({ type: 'danger', compact: true, text: t('dashboard.new.importNoFile') }));
          errorBox.hidden = false;
          return;
        }
        busy(createBtn, async () => {
          try {
            const body = { type, name: suffix(), copy_from: importing ? '' : copySelect.value };
            if (importing) body.content = item.text;
            const d = await post('/api/instance/create', body);
            if (d.ok) { close({ ...d, configure: configure.input.checked }); return; }
            errorBox.replaceChildren(callout({ type: 'danger', compact: true, text: d.msg || t('errors.generic') }));
            errorBox.hidden = false;
          } catch (err) { toastError(err); }
        });
      };
      return {
        body: [h('form', { id: 'new-instance-form', class: 'form-stack', onSubmit: submit, novalidate: true },
          typeField,
          nameField,
          h('div', null, field({ label: t('dashboard.new.copy'), control: copySelect }), copyHint),
          importBox,
          configure,
          manualBox,
          errorBox)],
        foot: [button(t('common.cancel'), { onClick: () => close(undefined) }), createBtn],
      };
    },
  }).result;
  if (!result) return;
  if (result.bulk) {
    const ok = result.results.filter((r) => r.ok);
    const failed = result.results.filter((r) => !r.ok);
    if (failed.length) {
      openDialog({
        title: t('dashboard.new.importResultTitle'),
        build: ({ close: closeResult }) => ({
          body: [h('div', { class: 'form-stack' }, result.results.map((r) => callout({
            type: r.ok ? 'success' : 'danger',
            compact: true,
            title: r.file,
            text: r.msg || t('errors.generic'),
          })))],
          foot: [button(t('common.close'), { onClick: () => closeResult(undefined), autofocus: true })],
        }),
      });
    } else {
      toast(t('dashboard.new.importedMany', { count: ok.length }), 'success', 6000);
    }
    orphanKey = '';
    await detect().catch(() => {});
    return;
  }
  toast(result.msg || t('dashboard.new.created', { id: result.id }), 'success', 6000);
  orphanKey = '';
  await detect().catch(() => {});
  if (result.configure) navigate('instance', { iid: result.id });
}

/** Configs déposées à la main sans service systemd (frpc-ancelade.toml à côté
 *  de frpc.toml) : signalées, avec un bouton pour créer leur service.
 *  Configs dropped by hand without a systemd service (frpc-ancelade.toml next
 *  to frpc.toml): reported, with a button to create their service. */
async function loadOrphans(host) {
  if (!store.ready || store.standalone || !can('instances.create')) {
    host.replaceChildren();
    host.hidden = true;
    return;
  }
  const key = JSON.stringify(Object.keys(store.instances).sort());
  if (key === orphanKey) return;
  orphanKey = key;
  const seq = ++orphanSeq;
  let list = [];
  try {
    const d = await api('/api/instance/orphans');
    if (d.ok) list = d.orphans || [];
  } catch { return; }
  if (seq !== orphanSeq) return;
  host.replaceChildren(...list.map((o) => callout({
    type: 'warn', iconName: 'config',
    title: t('dashboard.orphan.title', { path: o.config_path }),
    text: t('dashboard.orphan.text', { service: `${o.id}.service` }),
    actions: [button(t('dashboard.orphan.adopt'), { size: 'sm', variant: 'primary', iconName: 'plus', onClick: () => adopt(o) })],
  })));
  host.hidden = !list.length;
}

async function adopt(o) {
  const service = `${o.id}.service`;
  const result = await openDialog({
    title: t('dashboard.orphan.adoptTitle', { service }),
    build: ({ close }) => {
      const body = [h('p', { style: { color: 'var(--text-2)' } },
        t('dashboard.orphan.adoptText', { service, path: o.config_path, type: o.type }))];
      let fixRow = null;
      if (o.conflicts?.length) {
        body.push(callout({
          type: 'warn', title: t('dashboard.orphan.conflicts'),
          text: h('ul', { class: 'admin-steps' }, o.conflicts.map((c) => h('li', null, c))),
        }));
        if (o.fixable) {
          fixRow = switchRow({ label: t('dashboard.orphan.fix'), description: t('dashboard.orphan.fixHint') });
          body.push(fixRow);
        }
      }
      return {
        body: [h('div', { class: 'form-stack' }, body)],
        foot: [
          button(t('common.cancel'), { onClick: () => close(undefined) }),
          button(t('dashboard.orphan.adopt'), {
            variant: 'primary', iconName: 'plus', autofocus: true,
            onClick: () => close({ fix: !!(fixRow && fixRow.input.checked) }),
          }),
        ],
      };
    },
  }).result;
  if (!result) return;
  try {
    const d = await post('/api/instance/adopt', { config_path: o.config_path, fix: result.fix });
    toastResult(d, t('dashboard.orphan.adopted', { service }));
    if (d.ok) {
      orphanKey = '';
      await detect().catch(() => {});
    }
  } catch (e) { toastError(e); }
}

async function rename(iid) {
  const value = await promptDialog({
    title: t('dashboard.renameTitle'),
    label: t('dashboard.renameLabel'),
    hint: t('dashboard.renameHint', { id: iid }),
    value: store.nicknames[iid] || '',
    placeholder: t('dashboard.renamePlaceholder'),
    maxLength: 64,
  });
  if (value === undefined) return;
  try {
    const d = await api(`/api/nickname/${encodeURIComponent(iid)}`, { method: 'POST', body: { nickname: value } });
    toastResult(d, t('dashboard.renamed'));
    if (d.ok) {
      await loadNicknames();
      store.set({});
    }
  } catch (e) { toastError(e); }
}
