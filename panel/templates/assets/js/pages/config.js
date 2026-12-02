// ── Réglages › Configuration frps / frpc (hors tunnels) ───────────────────
// Formulaire décrit par un schéma : sections → champs. Chaque champ connaît sa
// clé TOML (lecture) et son nom dans l'objet de valeurs passé au générateur.

import { t, hasKey } from '../i18n.js';
import { apiOk, post } from '../api.js';
import { store, can, instanceIds, displayName, isDocker } from '../store.js';
import {
  h, icon, button, toast, toastError, confirmDialog, field, input, select, secretInput, switchRow,
  callout, emptyState, card, saveBar,
} from '../ui.js';
import { parseToml, generateServer, generateClient, mergeConnection, randomPort, unbracket } from '../toml.js';
import { navigate, replaceParams } from '../router.js';

const LOG_LEVELS = ['trace', 'debug', 'info', 'warn', 'error'];

// kind           : text | number | secret | select | switch
// toggle         : interrupteur de section (activé ⇔ la clé toggle.key existe)
// optionalToggle : champ précédé d'un interrupteur (la clé n'est écrite que s'il est activé)
// random         : bouton « Port aléatoire » à côté du champ
// addr           : adresse seule (sans port) ; les crochets d'une IPv6 sont retirés
//                  (frp les ajoute lui-même)
// addr           : address alone (no port); the brackets of an IPv6 are removed
//                  (frp adds them itself)
const SCHEMA = {
  frps: [
    {
      id: 'connection',
      fields: [
        { name: 'bindPort', key: 'bindPort', kind: 'number', def: '7000', random: true },
        { name: 'bindAddr', key: 'bindAddr', kind: 'text', addr: true, def: '0.0.0.0', placeholder: '0.0.0.0' },
        { name: 'proxyBindAddr', key: 'proxyBindAddr', kind: 'text', addr: true, def: '', optional: true, placeholder: '203.0.113.10' },
      ],
    },
    {
      id: 'auth',
      fields: [
        { name: 'authMethod', key: 'auth.method', kind: 'select', options: ['token', 'oidc'], def: 'token' },
        { name: 'authToken', key: 'auth.token', kind: 'secret', def: '' },
      ],
    },
    {
      id: 'dashboard',
      toggle: { name: 'webEnabled', key: 'webServer.port' },
      fields: [
        { name: 'webPort', key: 'webServer.port', kind: 'number', def: '7500' },
        { name: 'webAddr', key: 'webServer.addr', kind: 'text', addr: true, def: '0.0.0.0' },
        { name: 'webUser', key: 'webServer.user', kind: 'text', def: 'admin' },
        { name: 'webPassword', key: 'webServer.password', kind: 'secret', def: '' },
      ],
    },
    {
      id: 'tls', advanced: true,
      toggle: { name: 'tlsEnabled', key: 'transport.tls.certFile' },
      fields: [
        { name: 'tlsCert', key: 'transport.tls.certFile', kind: 'text', def: '', placeholder: '/etc/frp/server.crt' },
        { name: 'tlsKey', key: 'transport.tls.keyFile', kind: 'text', def: '', placeholder: '/etc/frp/server.key' },
        { name: 'tlsCa', key: 'transport.tls.trustedCaFile', kind: 'text', def: '', optional: true, placeholder: '/etc/frp/ca.crt' },
        { name: 'tlsForce', key: 'transport.tls.force', kind: 'switch', def: false },
      ],
    },
    {
      id: 'extraPorts', advanced: true,
      fields: [
        { name: 'kcpBindPort', key: 'kcpBindPort', kind: 'number', def: '7000', optionalToggle: 'kcpEnabled' },
        { name: 'quicBindPort', key: 'quicBindPort', kind: 'number', def: '7002', optionalToggle: 'quicEnabled' },
        { name: 'vhostHTTPPort', key: 'vhostHTTPPort', kind: 'number', def: '80', optionalToggle: 'vhostHttpEnabled' },
        { name: 'vhostHTTPSPort', key: 'vhostHTTPSPort', kind: 'number', def: '443', optionalToggle: 'vhostHttpsEnabled' },
      ],
    },
    {
      id: 'limits', advanced: true,
      fields: [
        { name: 'maxPortsPerClient', key: 'maxPortsPerClient', kind: 'number', def: '0' },
        { name: 'maxPoolCount', key: 'transport.maxPoolCount', kind: 'number', def: '5' },
        { name: 'heartbeatTimeout', key: 'transport.heartbeatTimeout', kind: 'number', def: '90' },
      ],
    },
    {
      id: 'logs', advanced: true,
      fields: [
        { name: 'logTo', key: 'log.to', kind: 'text', def: '/var/log/frp/frps.log' },
        { name: 'logLevel', key: 'log.level', kind: 'select', options: LOG_LEVELS, def: 'info' },
        { name: 'logMaxDays', key: 'log.maxDays', kind: 'number', def: '3' },
      ],
    },
  ],
  frpc: [
    {
      id: 'server',
      fields: [
        { name: 'serverAddr', key: 'serverAddr', kind: 'text', addr: true, def: '', placeholder: 'vps.example.com' },
        { name: 'serverPort', key: 'serverPort', kind: 'number', def: '7000' },
        { name: 'user', key: 'user', kind: 'text', def: '', optional: true, placeholder: 'alice' },
        { name: 'protocol', key: 'transport.protocol', kind: 'select', options: ['tcp', 'kcp', 'quic', 'websocket', 'wss'], def: 'tcp' },
      ],
    },
    {
      id: 'auth',
      fields: [
        { name: 'authMethod', key: 'auth.method', kind: 'select', options: ['token', 'oidc'], def: 'token' },
        { name: 'authToken', key: 'auth.token', kind: 'secret', def: '' },
      ],
    },
    {
      id: 'tls', advanced: true,
      toggle: { name: 'tlsEnabled', key: 'transport.tls.certFile' },
      fields: [
        { name: 'tlsCert', key: 'transport.tls.certFile', kind: 'text', def: '', placeholder: '/etc/frp/client.crt' },
        { name: 'tlsKey', key: 'transport.tls.keyFile', kind: 'text', def: '', placeholder: '/etc/frp/client.key' },
        { name: 'tlsCa', key: 'transport.tls.trustedCaFile', kind: 'text', def: '', optional: true, placeholder: '/etc/frp/ca.crt' },
        { name: 'tlsServerName', key: 'transport.tls.serverName', kind: 'text', def: '', optional: true, placeholder: 'vps.example.com' },
      ],
    },
    {
      id: 'localDashboard', advanced: true,
      toggle: { name: 'webEnabled', key: 'webServer.port' },
      fields: [
        { name: 'webPort', key: 'webServer.port', kind: 'number', def: '7400' },
        { name: 'webAddr', key: 'webServer.addr', kind: 'text', addr: true, def: '127.0.0.1' },
        { name: 'webUser', key: 'webServer.user', kind: 'text', def: 'admin' },
        { name: 'webPassword', key: 'webServer.password', kind: 'secret', def: '' },
      ],
    },
    {
      id: 'network', advanced: true,
      fields: [
        { name: 'poolCount', key: 'transport.poolCount', kind: 'number', def: '5' },
        { name: 'heartbeatInterval', key: 'transport.heartbeatInterval', kind: 'number', def: '30' },
        { name: 'dnsServer', key: 'dnsServer', kind: 'text', addr: true, def: '', optional: true, placeholder: '1.1.1.1' },
        { name: 'proxyURL', key: 'transport.proxyURL', kind: 'text', def: '', optional: true, placeholder: 'http://proxy:8080' },
      ],
    },
    {
      id: 'logs', advanced: true,
      fields: [
        { name: 'logTo', key: 'log.to', kind: 'text', def: '/var/log/frp/frpc.log' },
        { name: 'logLevel', key: 'log.level', kind: 'select', options: LOG_LEVELS, def: 'info' },
        { name: 'logMaxDays', key: 'log.maxDays', kind: 'number', def: '3' },
      ],
    },
  ],
};

// addrs : noms des champs d'adresse ; bracketed : valeurs lues avec des crochets
// (fichier écrit par une ancienne version), à corriger en enregistrant
// addrs: names of the address fields; bracketed: values read with brackets
// (file written by an older version), to be fixed by saving
// multiline : valeurs lues avec des sauts de ligne (chaîne multi-lignes du
// fichier) ; un champ d'une ligne les retire, la valeur d'origine est gardée
// tant que le champ n'est pas modifié
// multiline: values read with line breaks (multi-line string of the file); a
// one-line field removes them, the original value is kept as long as the field
// is not changed
// loaded : valeurs des champs telles que lues dans le fichier ; seules les clés des
// champs modifiés depuis sont réécrites (voir touchedKeys)
// loaded: field values as read from the file; only the keys of the fields
// changed since then are written back (see touchedKeys)
const S = { iid: '', type: '', controls: {}, addrs: new Set(), bracketed: {}, multiline: {}, loaded: {}, snapshot: '', els: {} };

function values() {
  const v = {};
  for (const [name, ctrl] of Object.entries(S.controls)) {
    const orig = S.multiline[name];
    v[name] = ctrl.type === 'checkbox' ? ctrl.checked
      : orig !== undefined && ctrl.value === orig.replace(/[\r\n]/g, '') ? orig
        : S.addrs.has(name) ? unbracket(ctrl.value.trim()) : ctrl.value.trim();
  }
  return v;
}
// Lecture seule (pas de config.write) : jamais de modification à enregistrer
const isDirty = () => can('config.write') && S.snapshot !== '' && JSON.stringify(values()) !== S.snapshot;
function updateSaveBar() { if (S.els.savebar) S.els.savebar.hidden = !isDirty(); }
function beforeUnload(e) { if (isDirty()) { e.preventDefault(); e.returnValue = ''; } }

// ── Formulaire partagé ─────────────────────────────────────────────────────
// Monté par Réglages → Configuration (frpc) et par la page Serveur (frps).
// `only` limite les instances proposées et le schéma affiché.
// Shared form: mounted by Settings → Configuration (frpc) and by the Server
// page (frps). `only` limits the instances offered and the schema shown.

/**
 * Monte le formulaire de configuration d'une instance.
 * Mounts the configuration form of one instance.
 *
 * @param {HTMLElement} host
 * @param {{params?: object, actions?: HTMLElement, only?: 'frps'|'frpc'|null,
 *          emptyText?: string, onInstanceChange?: (iid: string) => void}} opts
 */
export async function mountConfig(host, { params = {}, actions, only = null, emptyText, onInstanceChange } = {}) {
  const ids = instanceIds((i) => !only || i.type === only);
  S.iid = ids.includes(params.iid) ? params.iid : ids.find((id) => !isDocker(store.instances[id])) || ids[0] || '';
  S.snapshot = '';
  S.controls = {};
  window.addEventListener('beforeunload', beforeUnload);

  if (ids.length > 1) {
    const sel = select(ids.map((id) => ({ value: id, label: displayName(id) })), S.iid, {
      class: 'select select-inline', 'aria-label': t('common.instance'),
    });
    sel.addEventListener('change', async () => {
      if (isDirty() && !(await confirmLeave())) { sel.value = S.iid; return; }
      S.iid = sel.value;
      // La page Serveur (conservée hors navigation) utilisait #/server?iid=…,
      // Réglages garde la sienne.
      // The Server page (kept out of navigation) used #/server?iid=…, Settings
      // keeps its own address.
      replaceParams(only === 'frps' ? { iid: S.iid } : { s: 'config', iid: S.iid });
      onInstanceChange?.(S.iid);
      load();
    });
    actions?.append(sel);
  }

  S.els.body = h('div', { class: 'form-stack', style: { gap: '20px' } });
  S.els.body.addEventListener('input', updateSaveBar);
  S.els.body.addEventListener('change', updateSaveBar);
  S.els.savebar = saveBar({
    onDiscard: () => { S.snapshot = ''; load(true); },
    onSave: save,
  });
  if (!can('config.write')) {
    host.append(callout({ type: 'neutral', compact: true, iconName: 'eye', title: t('common.readOnly'), text: t('config.readOnly') }));
  }
  host.append(S.els.body, S.els.savebar);

  if (!S.iid) {
    S.els.body.append(h('div', { class: 'card' }, emptyState({
      iconName: 'config', title: t('config.emptyTitle'), text: emptyText || t('config.emptyText'),
      actions: [button(t('nav.dashboard'), { onClick: () => navigate('dashboard') })],
    })));
    return;
  }
  await load();
}

/** Quitte le formulaire : retire l'avertissement de fermeture. */
// Leaves the form: removes the close warning.
export function unmountConfig() {
  window.removeEventListener('beforeunload', beforeUnload);
  S.els = {};
}

/** Modifications non enregistrées : confirmation avant de quitter. */
// Unsaved changes: confirmation before leaving.
export function configCanLeave() { return isDirty() ? confirmLeave() : true; }

export default {
  id: 'config',
  icon: 'config',
  title: () => t('config.title'),
  description: () => t('config.description'),
  visible: () => can('config.read'),

  // actions : en-tête de la section (choix de l'instance)
  mount(host, opts = {}) { return mountConfig(host, { ...opts, only: 'frpc' }); },

  unmount() { unmountConfig(); },

  canLeave() { return configCanLeave(); },
};

function confirmLeave() {
  return confirmDialog({ title: t('common.leaveTitle'), message: t('common.leaveText'), confirmLabel: t('common.leave'), danger: true });
}

// discarded : après « Annuler », la référence est la valeur corrigée affichée,
// la barre ne revient pas sans modification de l'utilisateur
// discarded: after "Discard", the reference is the fixed value shown, the bar
// does not come back without a change by the user
async function load(discarded = false) {
  const inst = store.instances[S.iid];
  S.type = inst.type === 'frps' ? 'frps' : 'frpc';
  S.controls = {};
  S.addrs = new Set();
  S.bracketed = {};
  S.multiline = {};
  S.els.savebar.hidden = true;

  if (isDocker(inst)) {
    S.snapshot = '';
    S.els.body.replaceChildren(callout({
      type: 'warn', compact: true, iconName: 'box', title: t('config.dockerTitle'), text: t('config.dockerText'),
      actions: inst.type === 'frpc' ? [button(t('nav.tunnels'), { size: 'sm', onClick: () => navigate('ports', { iid: S.iid }) })] : [],
    }));
    return;
  }

  S.els.body.replaceChildren(h('div', { class: 'skeleton', style: { height: '240px' } }));
  let data;
  try {
    data = await apiOk(`/api/config/${encodeURIComponent(S.iid)}`);
  } catch (e) {
    S.els.body.replaceChildren(callout({ type: 'danger', title: t('config.loadError'), text: e.message }));
    return;
  }
  const cfg = parseToml(data.content || '').values;

  const top = [];
  if (!data.exists) top.push(callout({ type: 'info', text: t('config.missingFile', { path: inst.config_path || inst.config || '' }) }));
  if (S.type === 'frpc') {
    top.push(callout({
      type: 'neutral', iconName: 'tunnels', text: t('config.tunnelsElsewhere'),
      actions: [button(t('nav.tunnels'), { size: 'sm', onClick: () => navigate('ports', { iid: S.iid }) })],
    }));
  }

  const sections = SCHEMA[S.type];
  const basic = sections.filter((s) => !s.advanced).map((s) => sectionCard(s, cfg));
  const advanced = sections.filter((s) => s.advanced).map((s) => sectionBlock(s, cfg));

  // Sections principales deux par deux (la dernière seule en pleine largeur si impaire)
  const rows = [];
  for (let i = 0; i < basic.length; i += 2) {
    rows.push(basic[i + 1] ? h('div', { class: 'grid-2 card-pair' }, basic[i], basic[i + 1]) : basic[i]);
  }

  const advancedSection = h('section', null,
    h('div', { class: 'section-head' },
      h('div', null,
        h('h2', { class: 'section-title' }, t('config.advanced')),
        h('p', { class: 'section-desc' }, t('config.advancedDesc')))),
    h('div', { class: 'card' }, advanced));

  S.els.body.replaceChildren(...top, ...rows, advancedSection);
  // Référence = le fichier tel qu'il est : une adresse entre crochets, déjà
  // corrigée dans le champ, fait apparaître la barre d'enregistrement
  // Reference = the file as it is: a bracketed address, already fixed in the
  // field, makes the save bar appear
  S.loaded = values();
  S.snapshot = JSON.stringify({ ...S.loaded, ...(discarded ? {} : S.bracketed) });
  updateSaveBar();
}

function sectionTitle(section) {
  return t(`config.sections.${S.type}.${section.id}.title`);
}
function sectionDesc(section) {
  return t(`config.sections.${S.type}.${section.id}.desc`);
}

function buildFields(section, cfg) {
  const fieldEls = [];
  let toggleInput = null;
  if (section.toggle) {
    const row = switchRow({ label: t(`config.toggles.${section.toggle.name}`), checked: !!cfg[section.toggle.key] });
    toggleInput = row.input;
    S.controls[section.toggle.name] = toggleInput;
    fieldEls.push(row);
  }
  const grid = h('div', { class: 'form-grid' });
  for (const f of section.fields) {
    const raw = cfg[f.key];
    const label = t(`config.fields.${f.name}.label`);
    const hintKey = `config.fields.${f.name}.hint`;
    const hint = hasKey(hintKey) ? t(hintKey) : null;

    if (f.kind === 'switch') {
      const row = switchRow({ label, description: hint, checked: raw === 'true' });
      S.controls[f.name] = row.input;
      grid.append(h('div', { class: 'field', style: { justifyContent: 'flex-end' } }, row));
      continue;
    }
    let ctrl;
    let el;
    if (f.kind !== 'select' && /[\r\n]/.test(raw || '')) S.multiline[f.name] = raw;
    if (f.kind === 'select') {
      ctrl = select(f.options, raw || f.def);
      el = ctrl;
    } else if (f.kind === 'secret') {
      el = secretInput({ value: raw || f.def, placeholder: f.placeholder || '' });
      ctrl = el.input;
    } else {
      let value = raw || f.def;
      if (f.addr) {
        S.addrs.add(f.name);
        // Seulement si la clé sera écrite (section activée), sinon la barre
        // apparaîtrait pour un champ caché
        // Only if the key will be written (section enabled), otherwise the bar
        // would appear for a hidden field
        if (raw && unbracket(raw) !== raw && (!section.toggle || cfg[section.toggle.key])) S.bracketed[f.name] = raw;
        value = unbracket(value);
      }
      ctrl = input({ value, placeholder: f.placeholder || '', mono: true, inputmode: f.kind === 'number' ? 'numeric' : null });
      el = f.random && can('config.write') ? h('div', { class: 'input-group' }, ctrl, button(t('config.randomPort'), {
        iconName: 'refresh', title: t('config.randomPortHint'),
        onClick: () => { ctrl.value = randomPort(); ctrl.dispatchEvent(new Event('input', { bubbles: true })); },
      })) : ctrl;
    }
    S.controls[f.name] = ctrl;

    if (f.optionalToggle) {
      // Port optionnel : l'interrupteur ajoute/retire la clé du fichier
      const enabled = !!raw;
      const sw = switchRow({ label, description: hint, checked: enabled });
      S.controls[f.optionalToggle] = sw.input;
      ctrl.disabled = !enabled;
      ctrl.setAttribute('aria-label', label);
      sw.input.addEventListener('change', () => { ctrl.disabled = !sw.input.checked; });
      grid.append(h('div', { class: 'field' }, sw, h('div', { class: 'field-inline' }, el, h('span', { class: 'field-key' }, f.key))));
      continue;
    }
    grid.append(field({ label, hint, tomlKey: f.key, control: el, optional: f.optional }));
  }
  fieldEls.push(grid);

  if (toggleInput) {
    const apply = () => {
      grid.hidden = !toggleInput.checked;
    };
    toggleInput.addEventListener('change', apply);
    apply();
  }
  return fieldEls;
}

function sectionCard(section, cfg) {
  return card({ title: sectionTitle(section), description: sectionDesc(section), body: h('div', { class: 'form-stack' }, buildFields(section, cfg)) });
}

function sectionBlock(section, cfg) {
  return h('details', { class: 'disclosure' },
    h('summary', null, icon('chevron-down'), sectionTitle(section), h('span', { class: 'summary-hint' }, sectionDesc(section))),
    h('div', { class: 'disclosure-body' }, h('div', { class: 'form-stack' }, buildFields(section, cfg))));
}

async function save() {
  const v = values();
  try {
    // En-tête du fichier dans la langue de l'interface
    // File header in the interface language
    const by = t('config.generatedBy');
    const generated = S.type === 'frps' ? generateServer(v, S.iid, by) : generateClient(v, S.iid, by);
    const content = await mergeIntoFile(generated, touchedKeys(v));
    const d = await post(`/api/config/${encodeURIComponent(S.iid)}`, { content });
    if (!d.ok) { toast(d.msg || t('errors.generic'), 'error'); return; }
    // Les champs montrent ce qui est écrit (« [::1] » tapé devient « ::1 »)
    // The fields show what is written ("[::1]" typed becomes "::1")
    for (const name of S.addrs) S.controls[name].value = v[name];
    // Champ multi-lignes modifié : écrit sur une ligne, la valeur d'origine n'est
    // plus dans le fichier (la retaper l'écrit telle quelle, sans saut de ligne)
    // Changed multi-line field: written on one line, the original value is no
    // longer in the file (typing it again writes it as is, with no line break)
    for (const name of Object.keys(S.multiline)) if (v[name] !== S.multiline[name]) delete S.multiline[name];
    S.bracketed = {};
    S.loaded = values();
    S.snapshot = JSON.stringify(S.loaded);
    updateSaveBar();
    toast(d.note || (d.applied ? t('common.applied') : t('config.saved')), d.note ? 'info' : 'success');
  } catch (e) { toastError(e); }
}

/** Clés TOML des champs modifiés depuis la lecture : valeur changée, interrupteur
 *  de leur section ou de leur champ basculé, adresse entre crochets à corriger.
 *  TOML keys of the fields changed since reading: value changed, switch of their
 *  section or field flipped, bracketed address to fix. */
function touchedKeys(v) {
  const changed = (name) => name !== undefined && String(v[name]) !== String(S.loaded[name]);
  const keys = [];
  for (const section of SCHEMA[S.type]) {
    for (const f of section.fields) {
      if (changed(f.name) || changed(section.toggle?.name) || changed(f.optionalToggle) || f.name in S.bracketed) keys.push(f.key);
    }
  }
  return keys;
}

/** Fichier actuel relu au moment d'enregistrer : seules les clés modifiées y
 *  changent, le reste (tunnels, clés inconnues, commentaires) reste tel quel.
 *  Sans fichier, la config générée entière.
 *  Current file read again when saving: only the changed keys change in it, the
 *  rest (tunnels, unknown keys, comments) stays as is. Without a file, the whole
 *  generated config. */
async function mergeIntoFile(generated, touched) {
  let d;
  try {
    d = await apiOk(`/api/config/${encodeURIComponent(S.iid)}`);
  } catch {
    throw new Error(t('config.readBackError'));
  }
  const text = d.content || '';
  if (!d.exists || !text.trim()) return generated;
  try {
    return mergeConnection(text, generated, touched);
  } catch (e) {
    // Clé qui ne peut pas être rangée dans le fichier (auth = "…" au lieu d'une
    // table) : rien n'est enregistré, l'utilisateur sait laquelle
    // Key that cannot be stored in the file (auth = "…" instead of a table):
    // nothing is saved, the user knows which one
    if (!e.inlineKeys) throw e;
    throw new Error(t('config.inlineRefused', { keys: e.inlineKeys.join(', ') }));
  }
}
