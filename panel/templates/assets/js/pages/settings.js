// ── Réglages : tous les réglages du panel, regroupés par section ──────────
// Menu des sections à gauche (rangée défilante sur mobile), section ouverte à
// droite : #/settings?s=users. Chaque section ne s'affiche qu'aux comptes qui
// ont la permission correspondante (le serveur vérifie de toute façon).
// Une section = { id, icon, title(), description(), visible?(), actions?(),
// badge?(), mount(host, { params, actions }), unmount?(), canLeave?() } ;
// actions est le conteneur des boutons de l'en-tête, params ceux de l'adresse.

import { t, LOCALES, PREVIEW_LOCALES, getLocale, setLocale } from '../i18n.js';
import { api, apiOk } from '../api.js';
import { store, can } from '../store.js';
import { hrefFor, navigate, replaceParams } from '../router.js';
import {
  h, icon, button, busy, toast, toastResult, toastError, field, setFieldError, input, select, secretInput,
  segmented, callout, pageHeader, card, switchRow, badge, openDialog, confirmDialog, promptDialog, copyButton,
} from '../ui.js';
import { passkeysUnavailable, createPasskey } from '../passkey.js';
import { getThemePref, setThemePref } from '../theme.js';
import notifications from './notifications.js';
import updates from './updates.js';
import { users, sso } from './users.js';
import { importCertDialog, acmeCertDialog } from '../certs.js';

const PASSWORD_MIN = 12;

// ── Mon compte ─────────────────────────────────────────────────────────────

const account = {
  id: 'account',
  icon: 'user',
  title: () => t('settings.account.title'),
  description: () => t(store.me?.source === 'oidc' ? 'settings.account.oidcDesc' : 'settings.account.desc'),
  mount(host) {
    host.append(profileCard(), store.me?.owner ? ownerCard() : passwordCard());
    if (store.me?.source !== 'oidc') host.append(passkeysCard());
    host.append(loginLinksCard(), apiTokensCard(), sessionsCard());
  },
};

const DISPLAY_NAME_MAX = 64;

/** Identifiant, nom affiché, rôle et instances du compte connecté. */
function profileCard() {
  const me = store.me || {};
  const role = t(`users.roles.${me.role || 'viewer'}`);
  const cell = (label, value) => h('div', { class: 'version-cell' }, h('dt', null, label), h('dd', { title: value }, value));
  // Compte OpenID Connect : le nom vient du fournisseur d'identité et revient à
  // chaque connexion, il n'est donc pas modifiable ici.
  // OpenID Connect account: the name comes from the identity provider and is
  // restored on every sign-in, so it cannot be edited here.
  const oidc = me.source === 'oidc';
  const name = input({ value: me.display_name || '', maxlength: DISPLAY_NAME_MAX, autocomplete: 'nickname' });
  const saveBtn = button(t('common.save'), { variant: 'primary', type: 'submit', form: 'profile-form' });

  async function submit(e) {
    e.preventDefault();
    await busy(saveBtn, async () => {
      try {
        const d = await api('/api/me', { method: 'PUT', body: { display_name: name.value.trim() } });
        if (!d.ok) { toastResult(d); return; }
        toast(d.msg, 'success');
        store.set({ me: { ...store.me, ...d.user } });
        name.value = d.user.display_name || '';
      } catch (err) { toastError(err); }
    });
  }

  return card({
    title: t('settings.account.profile'), description: t('settings.account.profileDesc'),
    body: [
      h('dl', { class: 'versions profile-cells' },
        cell(t('settings.account.username'), oidc && me.display_name ? `${me.username} · ${me.display_name}` : me.username || '—'),
        cell(t('settings.account.role'), me.owner ? `${role} · ${t('users.owner')}` : role),
        cell(t('settings.account.instances'), me.instances === '*' || !me.instances ? t('users.allInstances') : me.instances.join(', '))),
      !oidc && h('form', { id: 'profile-form', class: 'form-stack', style: { marginTop: 'var(--space-4)' }, onSubmit: submit, novalidate: true },
        field({ label: t('settings.account.displayName'), hint: t('settings.account.displayNameHint'), control: name })),
    ],
    foot: oidc ? null : [saveBtn],
  });
}

/** Propriétaire : identifiant et mot de passe du panel (pas d'ancien mot de passe
 * demandé : c'est le compte de la configuration initiale). */
function ownerCard() {
  const status = () => (store.hasPassword
    ? callout({ type: 'success', compact: true, iconName: 'shield', text: t('settings.security.protected') })
    : callout({ type: 'danger', title: t('settings.security.unprotectedTitle'), text: t('settings.security.unprotectedText') }));
  let state = status();
  const username = input({ value: store.me?.username || 'admin', autocomplete: 'username' });
  const pass = secretInput({ autocomplete: 'new-password', placeholder: store.hasPassword ? t('settings.security.keepPassword') : '' });
  const confirm = secretInput({ autocomplete: 'new-password' });
  const saveBtn = button(t('settings.security.save'), { variant: 'primary', type: 'submit', form: 'security-form' });

  async function submit(e) {
    e.preventDefault();
    const p1 = pass.input.value;
    const p2 = confirm.input.value;
    setFieldError(confirm.input, p1 && p1 !== p2 ? t('settings.security.mismatch') : '');
    setFieldError(pass.input, p1 && p1.length < PASSWORD_MIN ? t('settings.security.tooShort') : '');
    if ((p1 && p1 !== p2) || (p1 && p1.length < PASSWORD_MIN)) return;
    if (!username.value.trim()) { setFieldError(username, t('validation.required')); return; }
    setFieldError(username, '');
    await busy(saveBtn, async () => {
      try {
        const d = await api('/api/manager/config', { method: 'POST', body: { username: username.value.trim(), new_password: p1 || undefined } });
        if (!d.ok) { toastResult(d); return; }
        toast(p1 ? t('settings.security.passwordSaved') : t('settings.security.saved'), 'success');
        pass.input.value = '';
        confirm.input.value = '';
        store.set({ me: { ...store.me, username: username.value.trim() }, ...(p1 ? { hasPassword: true } : {}) });
        const next = status();
        state.replaceWith(next);
        state = next;
      } catch (err) { toastError(err); }
    });
  }

  return card({
    title: t('settings.security.title'), description: t('settings.security.desc'),
    body: h('form', { id: 'security-form', class: 'form-stack', onSubmit: submit, novalidate: true },
      state,
      h('div', { class: 'form-grid' },
        h('div', { class: 'form-span-2' }, field({ label: t('settings.security.username'), control: username })),
        field({ label: t('settings.security.newPassword'), hint: t('settings.security.passwordHint'), control: pass }),
        field({ label: t('settings.security.confirm'), control: confirm }))),
    foot: [saveBtn],
  });
}

/** Autre compte local : son propre mot de passe (l'actuel est redemandé). */
function passwordCard() {
  if (store.me?.source === 'oidc') {
    return callout({ type: 'neutral', iconName: 'key', text: t('settings.account.oidcNote') });
  }
  const current = secretInput({ autocomplete: 'current-password' });
  const pass = secretInput({ autocomplete: 'new-password' });
  const confirm = secretInput({ autocomplete: 'new-password' });
  const saveBtn = button(t('settings.account.change'), { variant: 'primary', type: 'submit', form: 'account-form' });

  async function submit(e) {
    e.preventDefault();
    const p1 = pass.input.value;
    setFieldError(pass.input, p1.length < PASSWORD_MIN ? t('settings.security.tooShort') : '');
    setFieldError(confirm.input, p1 !== confirm.input.value ? t('settings.security.mismatch') : '');
    if (p1.length < PASSWORD_MIN || p1 !== confirm.input.value) return;
    await busy(saveBtn, async () => {
      try {
        const d = await api('/api/me/password', { method: 'POST', body: { current_password: current.input.value, new_password: p1 } });
        toastResult(d);
        if (d.ok) [current, pass, confirm].forEach((x) => { x.input.value = ''; });
      } catch (err) { toastError(err); }
    });
  }

  return card({
    title: t('settings.account.password'),
    body: h('form', { id: 'account-form', class: 'form-stack', onSubmit: submit, novalidate: true },
      h('div', { class: 'form-grid' },
        h('div', { class: 'form-span-2' }, field({ label: t('settings.account.current'), control: current })),
        field({ label: t('settings.security.newPassword'), hint: t('settings.security.passwordHint'), control: pass }),
        field({ label: t('settings.security.confirm'), control: confirm }))),
    foot: [saveBtn],
  });
}

/** Passkeys du compte : connexion sans mot de passe, déverrouillée par
 * l'appareil (empreinte, visage, code PIN). Ajout : mot de passe redemandé. */
function passkeysCard() {
  const reason = passkeysUnavailable();
  const list = h('div', null, h('p', { class: 'muted' }, t('common.loading')));
  const addBtn = button(t('settings.passkeys.add'), { variant: 'primary', iconName: 'plus', onClick: add });
  addBtn.disabled = true;
  const when = (iso) => (iso ? new Date(iso).toLocaleString(getLocale()) : t('users.never'));
  let items = [];
  let max = 20;

  async function load() {
    try {
      const d = await apiOk('/api/me/passkeys');
      items = d.passkeys || [];
      max = d.max || max;
      render();
    } catch (e) {
      list.replaceChildren(callout({ type: 'danger', title: t('settings.loadError'), text: e.message }));
    }
  }

  function render() {
    addBtn.disabled = Boolean(reason) || items.length >= max;
    if (!items.length) {
      list.replaceChildren(h('p', { class: 'muted' }, t('settings.passkeys.empty')));
      return;
    }
    list.replaceChildren(h('ul', { class: 'rows' }, items.map((pk) => h('li', { class: 'row us-row' },
      h('div', { class: 'row-name' }, h('span', { title: pk.rp_id }, pk.name),
        pk.synced && badge(t('settings.passkeys.synced'), 'info')),
      h('div', { class: 'fw-detail' },
        h('span', null, h('small', null, t('settings.passkeys.created')), h('span', null, when(pk.created))),
        h('span', null, h('small', null, t('settings.passkeys.lastUsed')), h('span', null, when(pk.last_used)))),
      h('div', { class: 'row-actions' },
        button('', { variant: 'ghost', size: 'sm', iconName: 'edit', title: t('settings.passkeys.rename'), onClick: () => rename(pk) }),
        button('', { variant: 'ghost-danger', size: 'sm', iconName: 'trash', title: t('common.delete'), onClick: () => remove(pk) }))))));
  }

  async function add() {
    const added = await openDialog({
      title: t('settings.passkeys.addTitle'),
      description: t('settings.passkeys.addDesc'),
      size: 'sm',
      build: ({ close }) => {
        const pw = secretInput({ autocomplete: 'current-password' });
        const name = input({ maxLength: 64, placeholder: t('settings.passkeys.namePlaceholder') });
        const go = button(t('settings.passkeys.continue'), { variant: 'primary', type: 'submit', form: 'passkey-form' });
        async function submit(e) {
          e.preventDefault();
          setFieldError(pw.input, pw.input.value ? '' : t('validation.required'));
          if (!pw.input.value) return;
          await busy(go, async () => {
            try {
              const o = await api('/api/me/passkeys/options', { method: 'POST', body: { current_password: pw.input.value } });
              if (!o.ok) { setFieldError(pw.input, o.msg || t('errors.generic')); return; }
              let cred;
              try {
                cred = await createPasskey(o.publicKey);
              } catch (err) {
                const key = { InvalidStateError: 'already', NotAllowedError: 'cancelled', SecurityError: 'refused' }[err?.name] || 'failed';
                toast(t(`settings.passkeys.${key}`), 'error');
                return;
              }
              const d = await api('/api/me/passkeys', { method: 'POST', body: { name: name.value.trim(), credential: cred } });
              if (!d.ok) { toastResult(d); return; }
              toast(d.msg, 'success');
              close(true);
            } catch (err) { toastError(err); }
          });
        }
        return {
          body: [h('form', { id: 'passkey-form', class: 'form-stack', onSubmit: submit, novalidate: true },
            field({ label: t('settings.account.current'), control: pw }),
            field({ label: t('settings.passkeys.name'), hint: t('settings.passkeys.nameHint'), optional: true, control: name }))],
          foot: [button(t('common.cancel'), { onClick: () => close(false) }), go],
        };
      },
    }).result;
    if (added) load();
  }

  async function rename(pk) {
    const name = await promptDialog({ title: t('settings.passkeys.renameTitle'), label: t('settings.passkeys.name'), value: pk.name, maxLength: 64 });
    if (!name || name === pk.name) return;
    try {
      const d = await api(`/api/me/passkeys/${encodeURIComponent(pk.id)}`, { method: 'PUT', body: { name } });
      toastResult(d);
      if (d.ok) load();
    } catch (err) { toastError(err); }
  }

  async function remove(pk) {
    const ok = await confirmDialog({
      title: t('settings.passkeys.deleteTitle', { name: pk.name }), message: t('settings.passkeys.deleteText'),
      confirmLabel: t('common.delete'), danger: true,
    });
    if (!ok) return;
    try {
      const d = await api(`/api/me/passkeys/${encodeURIComponent(pk.id)}`, { method: 'DELETE' });
      toastResult(d);
      if (d.ok) load();
    } catch (err) { toastError(err); }
  }

  load();
  return card({
    title: t('settings.passkeys.title'), description: t('settings.passkeys.desc'), cls: 'settings-wide',
    body: [reason && callout({ type: 'neutral', compact: true, iconName: 'info', text: t(`settings.passkeys.unavailable.${reason}`) }), list],
    foot: [addBtn],
  });
}

/** Nom lisible d'un navigateur d'après son User-Agent : « Chrome · Windows ». */
function deviceName(ua) {
  const browser = [['Edg/', 'Edge'], ['OPR/', 'Opera'], ['Firefox/', 'Firefox'], ['Chrome/', 'Chrome'], ['Safari/', 'Safari']]
    .find(([k]) => ua.includes(k));
  const system = [['Windows', 'Windows'], ['Android', 'Android'], ['iPhone', 'iOS'], ['iPad', 'iPadOS'],
    ['Mac OS X', 'macOS'], ['Linux', 'Linux']].find(([k]) => ua.includes(k));
  if (!browser && !system) return t('settings.account.unknownDevice');
  return [browser?.[1], system?.[1]].filter(Boolean).join(' · ');
}

/** Sessions ouvertes du compte : appareils connectés, révocation de l'un d'eux. */
function sessionsCard() {
  const list = h('div', null, h('p', { class: 'muted' }, t('common.loading')));
  const closeBtn = button(t('settings.account.closeOthers'), { iconName: 'logout', onClick: closeOthers });
  const when = (ts) => (ts ? new Date(ts * 1000).toLocaleString(getLocale()) : t('users.never'));
  let items = [];

  async function load() {
    try {
      const d = await apiOk('/api/me/sessions');
      items = d.sessions || [];
      render();
    } catch (e) {
      list.replaceChildren(callout({ type: 'danger', title: t('settings.loadError'), text: e.message }));
    }
  }

  function render() {
    closeBtn.disabled = items.length < 2;
    if (!items.length) {
      list.replaceChildren(h('p', { class: 'muted' }, t('settings.account.sessionsEmpty')));
      return;
    }
    list.replaceChildren(h('ul', { class: 'rows' }, items.map((s) => {
      const device = deviceName(s.ua || '');
      return h('li', { class: 'row us-row' },
        h('div', { class: 'row-name' }, h('span', { title: s.ua || '' }, device),
          s.current && badge(t('settings.account.thisDevice'), 'success')),
        h('div', { class: 'fw-detail' },
          h('span', null, h('small', null, t('settings.account.address')), h('span', { title: s.ip || '' }, s.ip || '—')),
          h('span', null, h('small', null, t('settings.account.lastSeen')), h('span', null, when(s.last_seen)))),
        h('div', { class: 'row-actions' },
          !s.current && button('', { variant: 'ghost-danger', size: 'sm', iconName: 'logout',
            title: t('settings.account.revoke'), onClick: () => revoke(s, device) })));
    })));
  }

  async function revoke(s, device) {
    const ok = await confirmDialog({
      title: t('settings.account.revokeTitle'), message: t('settings.account.revokeText', { device }),
      confirmLabel: t('settings.account.revoke'), danger: true,
    });
    if (!ok) return;
    try {
      const d = await api(`/api/me/sessions/${encodeURIComponent(s.id)}`, { method: 'DELETE' });
      toastResult(d);
      if (d.ok) load();
    } catch (err) { toastError(err); }
  }

  async function closeOthers() {
    const ok = await confirmDialog({
      title: t('settings.account.closeOthersTitle'), message: t('settings.account.closeOthersText'),
      confirmLabel: t('settings.account.closeOthers'), danger: true,
    });
    if (!ok) return;
    try {
      const d = await api('/api/me/sessions', { method: 'DELETE' });
      toastResult(d);
      if (d.ok) load();
    } catch (err) { toastError(err); }
  }

  load();
  return card({
    title: t('settings.account.sessions'), description: t('settings.account.sessionsDesc'), cls: 'settings-wide',
    body: list, foot: [closeBtn],
  });
}

/** Dialogue d'un secret affiché une seule fois (lien ou jeton), avec copie. */
function showSecret(title, description, value, hint) {
  openDialog({
    title, description, size: 'sm',
    build: ({ close }) => {
      const secret = input({ value, readonly: true, mono: true });
      secret.addEventListener('focus', () => secret.select());
      return {
        body: [field({ label: title, control: secret }), hint && h('p', { class: 'field-hint mono' }, hint)],
        foot: [copyButton(value), button(t('common.close'), { variant: 'primary', onClick: () => close() })],
      };
    },
  });
}

/** Liens de connexion : une adresse qui ouvre ce compte après confirmation,
 * à révoquer dès qu'elle ne sert plus. */
function loginLinksCard() {
  const local = store.me?.source !== 'oidc';
  const list = h('div', null, h('p', { class: 'muted' }, t('common.loading')));
  const addBtn = button(t('settings.account.loginLinksAdd'), { variant: 'primary', iconName: 'plus', onClick: add });
  addBtn.disabled = true;
  let items = [];
  let max = 20;
  const when = (ts) => (ts ? new Date(ts * 1000).toLocaleString(getLocale()) : t('users.never'));

  async function load() {
    try {
      const d = await apiOk('/api/me/login-links');
      items = d.links || [];
      max = d.max || max;
      render();
    } catch (e) {
      list.replaceChildren(callout({ type: 'danger', title: t('settings.loadError'), text: e.message }));
    }
  }

  function render() {
    addBtn.disabled = !local || items.length >= max;
    if (!items.length) {
      list.replaceChildren(h('p', { class: 'muted' }, t('settings.account.loginLinksEmpty')));
      return;
    }
    list.replaceChildren(h('ul', { class: 'rows' }, items.map((l) => h('li', { class: 'row us-row' },
      h('div', { class: 'row-name' }, h('span', { class: 'mono', title: l.prefix }, l.name || l.prefix)),
      h('div', { class: 'fw-detail' },
        h('span', null, h('small', null, t('settings.account.loginLinksExpires')),
          h('span', null, l.expires ? when(l.expires) : badge(t('settings.account.loginLinksNeverBadge'), 'warn'))),
        h('span', null, h('small', null, t('settings.account.lastSeen')), h('span', null, when(l.last_used)))),
      h('div', { class: 'row-actions' },
        button('', { variant: 'ghost', size: 'sm', iconName: 'edit', title: t('common.edit'),
          onClick: () => edit(l) }),
        button('', { variant: 'ghost-danger', size: 'sm', iconName: 'trash', title: t('settings.account.revoke'),
          onClick: () => revoke(l) }))))));
  }

  /** Champs d'expiration : nombre de jours, ou lien permanent. */
  function expiryFields(initialDays, never) {
    const days = input({ value: initialDays, inputmode: 'numeric', mono: true });
    const permanent = switchRow({ label: t('settings.account.loginLinksNever'), checked: never });
    const warn = callout({ type: 'warn', compact: true, text: t('settings.account.loginLinksNeverWarn') });
    const daysField = field({ label: t('settings.account.loginLinksDays'), hint: t('settings.account.loginLinksDaysHint'), control: days });
    const sync = () => {
      days.disabled = permanent.input.checked;
      warn.hidden = !permanent.input.checked;
      if (days.disabled) setFieldError(days, '');
    };
    permanent.input.addEventListener('change', sync);
    sync();
    const value = () => (permanent.input.checked ? 0 : Number(days.value));
    const isPermanent = () => permanent.input.checked;
    return {
      days, node: h('div', null, daysField, permanent, warn), value, isPermanent,
      valid: () => isPermanent()
        || (days.value.trim() !== '' && Number.isInteger(value()) && value() >= 1 && value() <= 365),
    };
  }

  /** Un lien permanent vaut un mot de passe : confirmation explicite. */
  async function confirmPermanent() {
    return confirmDialog({
      title: t('settings.account.loginLinksNeverConfirmTitle'),
      message: t('settings.account.loginLinksNeverConfirmText'),
      confirmLabel: t('settings.account.loginLinksNever'), danger: true,
    });
  }

  async function edit(l) {
    const remaining = l.expires ? Math.max(1, Math.ceil((l.expires - Date.now() / 1000) / 86400)) : 30;
    const res = await openDialog({
      title: t('settings.account.loginLinksEditTitle'),
      description: t('settings.account.loginLinksEditDesc'),
      size: 'sm',
      build: ({ close }) => {
        const exp = expiryFields(remaining, !l.expires);
        const pw = secretInput({ autocomplete: 'current-password' });
        const go = button(t('common.save'), { variant: 'primary', type: 'submit', form: 'login-link-edit-form' });
        async function submit(e) {
          e.preventDefault();
          const daysOk = exp.valid();
          setFieldError(exp.days, daysOk ? '' : t('settings.account.loginLinksDaysMin'));
          setFieldError(pw.input, local && !pw.input.value ? t('validation.required') : '');
          if (!daysOk || (local && !pw.input.value)) return;
          if (exp.isPermanent() && !(await confirmPermanent())) return;
          await busy(go, async () => {
            try {
              const r = await api(`/api/me/login-links/${encodeURIComponent(l.id)}`, {
                method: 'PATCH',
                body: { days: exp.value(), never_expires: exp.isPermanent() || undefined, current_password: pw.input.value || undefined },
              });
              if (!r.ok) { toastResult(r); return; }
              close(r);
            } catch (err) { toastError(err); }
          });
        }
        return {
          body: [h('form', { id: 'login-link-edit-form', class: 'form-stack', onSubmit: submit, novalidate: true },
            exp.node,
            field({ label: t('settings.account.current'), control: pw }))],
          foot: [button(t('common.cancel'), { onClick: () => close(undefined) }), go],
        };
      },
    }).result;
    if (res?.ok) load();
  }

  async function add() {
    const created = await openDialog({
      title: t('settings.account.loginLinksCreateTitle'),
      description: t('settings.account.loginLinksCreateDesc'),
      size: 'sm',
      build: ({ close }) => {
        const name = input({ maxLength: 64, placeholder: t('settings.account.loginLinksNamePlaceholder') });
        const exp = expiryFields(30, false);
        const pw = secretInput({ autocomplete: 'current-password' });
        const go = button(t('settings.account.loginLinksAdd'), { variant: 'primary', type: 'submit', form: 'login-link-form' });
        async function submit(e) {
          e.preventDefault();
          const daysOk = exp.valid();
          setFieldError(exp.days, daysOk ? '' : t('settings.account.loginLinksDaysMin'));
          setFieldError(pw.input, local && !pw.input.value ? t('validation.required') : '');
          if (!daysOk || (local && !pw.input.value)) return;
          if (exp.isPermanent() && !(await confirmPermanent())) return;
          await busy(go, async () => {
            try {
              const r = await api('/api/me/login-links', {
                method: 'POST',
                body: { name: name.value.trim(), days: exp.value(), never_expires: exp.isPermanent() || undefined, current_password: pw.input.value || undefined },
              });
              if (!r.ok) { toastResult(r); return; }
              close(r);
            } catch (err) { toastError(err); }
          });
        }
        return {
          body: [h('form', { id: 'login-link-form', class: 'form-stack', onSubmit: submit, novalidate: true },
            field({ label: t('settings.account.loginLinksName'), hint: t('settings.account.loginLinksNameHint'), optional: true, control: name }),
            exp.node,
            field({ label: t('settings.account.current'), control: pw }))],
          foot: [button(t('common.cancel'), { onClick: () => close(undefined) }), go],
        };
      },
    }).result;
    if (created?.ok) {
      showSecret(t('settings.account.loginLinksCreated'), t('settings.account.loginLinksCreatedDesc'), created.url);
      load();
    }
  }

  async function revoke(l) {
    const ok = await confirmDialog({
      title: t('settings.account.loginLinksRevokeTitle'),
      message: t('settings.account.loginLinksRevokeText', { name: l.name || l.prefix }),
      confirmLabel: t('settings.account.revoke'), danger: true,
    });
    if (!ok) return;
    try {
      const d = await api(`/api/me/login-links/${encodeURIComponent(l.id)}`, { method: 'DELETE' });
      toastResult(d);
      if (d.ok) load();
    } catch (err) { toastError(err); }
  }

  load();
  return card({
    title: t('settings.account.loginLinks'), description: t('settings.account.loginLinksDesc'), cls: 'settings-wide',
    body: [local ? null : callout({ type: 'neutral', compact: true, iconName: 'info', text: t('settings.account.loginLinksOidc') }), list],
    foot: local ? [addBtn] : null,
  });
}

/** Jetons d'API : en-tête Authorization: Bearer, pour les scripts et les
 * intégrations ; jamais de cookie ni de page de connexion. */
function apiTokensCard() {
  const local = store.me?.source !== 'oidc';
  const list = h('div', null, h('p', { class: 'muted' }, t('common.loading')));
  const addBtn = button(t('settings.account.apiTokensAdd'), { variant: 'primary', iconName: 'plus', onClick: add });
  addBtn.disabled = true;
  let items = [];
  let max = 20;
  const when = (ts) => (ts ? new Date(ts * 1000).toLocaleString(getLocale()) : t('users.never'));

  async function load() {
    try {
      const d = await apiOk('/api/me/api-tokens');
      items = d.tokens || [];
      max = d.max || max;
      render();
    } catch (e) {
      list.replaceChildren(callout({ type: 'danger', title: t('settings.loadError'), text: e.message }));
    }
  }

  function render() {
    addBtn.disabled = items.length >= max;
    if (!items.length) {
      list.replaceChildren(h('p', { class: 'muted' }, t('settings.account.apiTokensEmpty')));
      return;
    }
    list.replaceChildren(h('ul', { class: 'rows' }, items.map((tk) => h('li', { class: 'row us-row' },
      h('div', { class: 'row-name' }, h('span', { class: 'mono', title: tk.prefix }, tk.name || tk.prefix)),
      h('div', { class: 'fw-detail' },
        h('span', null, h('small', null, t('settings.account.apiTokensName')), h('span', { class: 'mono' }, tk.prefix)),
        h('span', null, h('small', null, t('settings.account.lastSeen')), h('span', null, when(tk.last_used)))),
      h('div', { class: 'row-actions' },
        button('', { variant: 'ghost-danger', size: 'sm', iconName: 'trash', title: t('settings.account.revoke'),
          onClick: () => revoke(tk) }))))));
  }

  async function add() {
    const created = await openDialog({
      title: t('settings.account.apiTokensCreateTitle'),
      description: t('settings.account.apiTokensCreateDesc'),
      size: 'sm',
      build: ({ close }) => {
        const name = input({ maxLength: 64, placeholder: t('settings.account.apiTokensNamePlaceholder') });
        const pw = secretInput({ autocomplete: 'current-password' });
        const go = button(t('settings.account.apiTokensAdd'), { variant: 'primary', type: 'submit', form: 'api-token-form' });
        async function submit(e) {
          e.preventDefault();
          setFieldError(pw.input, local && !pw.input.value ? t('validation.required') : '');
          if (local && !pw.input.value) return;
          await busy(go, async () => {
            try {
              const r = await api('/api/me/api-tokens', {
                method: 'POST',
                body: { name: name.value.trim(), current_password: pw.input.value || undefined },
              });
              if (!r.ok) { toastResult(r); return; }
              close(r);
            } catch (err) { toastError(err); }
          });
        }
        return {
          body: [h('form', { id: 'api-token-form', class: 'form-stack', onSubmit: submit, novalidate: true },
            field({ label: t('settings.account.apiTokensName'), hint: t('settings.account.apiTokensNameHint'), optional: true, control: name }),
            local ? field({ label: t('settings.account.current'), control: pw }) : null)],
          foot: [button(t('common.cancel'), { onClick: () => close(undefined) }), go],
        };
      },
    }).result;
    if (created?.ok) {
      showSecret(t('settings.account.apiTokensCreated'), t('settings.account.apiTokensCreatedDesc'), created.token,
        t('settings.account.apiTokensUsage'));
      load();
    }
  }

  async function revoke(tk) {
    const ok = await confirmDialog({
      title: t('settings.account.apiTokensRevokeTitle'),
      message: t('settings.account.apiTokensRevokeText', { name: tk.name || tk.prefix }),
      confirmLabel: t('settings.account.revoke'), danger: true,
    });
    if (!ok) return;
    try {
      const d = await api(`/api/me/api-tokens/${encodeURIComponent(tk.id)}`, { method: 'DELETE' });
      toastResult(d);
      if (d.ok) load();
    } catch (err) { toastError(err); }
  }

  load();
  return card({
    title: t('settings.account.apiTokens'), description: t('settings.account.apiTokensDesc'), cls: 'settings-wide',
    body: list, foot: [addBtn],
  });
}

// ── Apparence ──────────────────────────────────────────────────────────────

// Thème et langue : deux cartes pleine largeur, avec un aperçu du thème et
// une liste de langues lisible d'un coup d'œil (pas un menu déroulant).
// Theme and language: two full-width cards, with a theme preview and a
// language list readable at a glance (not a dropdown).
const THEMES = [
  { value: 'auto', label: 'themeAuto', desc: 'themeAutoDesc', iconName: 'monitor' },
  { value: 'light', label: 'themeLight', desc: 'themeLightDesc', iconName: 'sun' },
  { value: 'dark', label: 'themeDark', desc: 'themeDarkDesc', iconName: 'moon' },
];

/** Miniature de l'interface pour un thème : barre latérale, en-tête et carte. */
function themePreview(value) {
  return h('div', { class: `theme-shot is-${value}`, 'aria-hidden': 'true' },
    h('div', { class: 'theme-shot-side' }, h('span'), h('span'), h('span'), h('span')),
    h('div', { class: 'theme-shot-main' },
      h('div', { class: 'theme-shot-bar' }),
      h('div', { class: 'theme-shot-card' }),
      h('div', { class: 'theme-shot-row' }, h('span'), h('span'))));
}

const appearance = {
  id: 'appearance',
  icon: 'palette',
  title: () => t('settings.prefs.title'),
  description: () => t('settings.prefs.desc'),
  mount(host) {
    const themeButtons = [];
    const themeGrid = h('div', { class: 'theme-grid' }, THEMES.map((opt) => {
      const btn = h('button', {
        type: 'button', class: 'theme-option', 'aria-pressed': String(getThemePref() === opt.value),
        onClick: () => { setThemePref(opt.value); syncTheme(); },
      },
      themePreview(opt.value),
      h('span', { class: 'theme-option-head' },
        icon(opt.iconName), h('span', null, t(`settings.prefs.${opt.label}`)),
        h('span', { class: 'theme-option-check' }, icon('check-circle'))),
      h('span', { class: 'theme-option-desc' }, t(`settings.prefs.${opt.desc}`)));
      themeButtons.push([opt.value, btn]);
      return btn;
    }));
    function syncTheme() { themeButtons.forEach(([value, btn]) => btn.setAttribute('aria-pressed', String(getThemePref() === value))); }

    const codes = Object.keys(LOCALES);
    const languageDisabled = codes.length < 2;
    const langGrid = h('div', { class: 'lang-grid' }, codes.map((code) => h('button', {
      type: 'button', class: 'lang-option', 'aria-pressed': String(getLocale() === code),
      disabled: languageDisabled, onClick: () => setLocale(code),
    },
    h('span', { class: 'lang-code mono' }, code.toUpperCase()),
    h('span', { class: 'lang-name' }, LOCALES[code]),
    PREVIEW_LOCALES.has(code) ? badge(t('settings.prefs.preview'), 'info') : null,
    h('span', { class: 'lang-check' }, icon('check-circle')))));
    const langHint = languageDisabled ? t('settings.prefs.languageSoon')
      : PREVIEW_LOCALES.has(getLocale()) ? t('settings.prefs.languagePreview') : null;

    host.append(
      card({
        title: t('settings.prefs.themeTitle'), description: t('settings.prefs.themeDesc'),
        body: themeGrid,
      }),
      card({
        title: t('settings.prefs.languageTitle'), description: t('settings.prefs.languageDesc'), cls: 'card-center',
        body: h('div', { class: 'form-stack' }, langGrid, langHint && h('p', { class: 'field-hint' }, langHint)),
      }));
  },
};

// ── Accès au panel ─────────────────────────────────────────────────────────

const access = {
  id: 'access',
  icon: 'server',
  title: () => t('settings.network.title'),
  description: () => t('settings.network.desc'),
  visible: () => can('settings.manage'),
  async mount(host) {
    let cfg;
    try {
      cfg = (await apiOk('/api/manager/config')).config || {};
    } catch (e) {
      host.append(callout({ type: 'danger', title: t('settings.loadError'), text: e.message }));
      return;
    }
    // Proxy inverse non déclaré : toutes les connexions partagent son adresse,
    // donc le verrouillage après 5 échecs s'applique à tout le monde.
    // Undeclared reverse proxy: every connection shares its address, so the
    // lockout after 5 failures applies to everyone.
    if (cfg.forwarded_for_ignored === true) {
      host.append(callout({
        type: 'warn',
        title: t('settings.network.proxyTitle'),
        text: t('settings.network.proxyText', { path: cfg.config_path || '/etc/frp-manager/frp-manager.json' }),
      }));
    }
    host.append(listenCard(cfg), downloadsCard(cfg), statsCard(cfg));
  },
};

function listenCard(cfg) {
  // FRP_MANAGER_HOST (docker-compose.yml) fixe l'adresse réelle : le champ
  // l'affiche et reste désactivé, sinon il n'aurait aucun effet.
  // FRP_MANAGER_HOST (docker-compose.yml) sets the real address: the field
  // shows it and stays disabled, otherwise it would have no effect.
  const envHost = cfg.bind_host_env === true;
  const host = input({ value: cfg.bind_host || '0.0.0.0', mono: true });
  host.disabled = envHost;
  const port = input({ value: cfg.bind_port || 8765, inputmode: 'numeric', mono: true });
  const timeout = input({ value: Math.round((cfg.session_timeout || 3600) / 60), inputmode: 'numeric', mono: true });
  const saveBtn = button(t('common.save'), { variant: 'primary', type: 'submit', form: 'network-form' });

  async function submit(e) {
    e.preventDefault();
    const p = Number(port.value);
    const minutes = Number(timeout.value);
    setFieldError(port, Number.isInteger(p) && p >= 1 && p <= 65535 ? '' : t('validation.port'));
    setFieldError(timeout, Number.isFinite(minutes) && minutes >= 5 ? '' : t('settings.network.timeoutMin'));
    if (!(Number.isInteger(p) && p >= 1 && p <= 65535) || !(minutes >= 5)) return;
    await busy(saveBtn, async () => {
      try {
        const d = await api('/api/manager/config', {
          method: 'POST',
          body: { bind_host: host.value.trim(), bind_port: p, session_timeout: Math.round(minutes * 60) },
        });
        if (d.ok) toast(t('settings.network.saved'), 'success');
        else toastResult(d);
      } catch (err) { toastError(err); }
    });
  }

  return card({
    title: t('settings.network.listenTitle'), description: t('settings.network.listenDesc'), cls: 'settings-wide',
    body: h('form', { id: 'network-form', class: 'form-stack', onSubmit: submit, novalidate: true },
      h('div', { class: 'form-grid' },
        field({ label: t('settings.network.host'),
          hint: envHost ? t('settings.network.hostEnvHint', { host: cfg.bind_host }) : t('settings.network.hostHint'),
          control: host }),
        field({ label: t('settings.network.port'), control: port }),
        field({ label: t('settings.network.timeout'), hint: t('settings.network.timeoutHint'), control: timeout })),
      callout({ type: 'neutral', compact: true, text: t('settings.network.restartNote') })),
    foot: [saveBtn],
  });
}

// Certificats des sites : paires certificat/clé utilisées par les tunnels HTTPS
// de frpc (plugin https2http / https2https). frps ne termine pas le TLS des
// sites : le certificat vit donc sur la machine du tunnel. La carte est
// affichée dans la section Proxy inverse HTTPS, qui choisit l'un d'eux.
// Site certificates: certificate/key pairs used by frpc HTTPS tunnels
// (https2http / https2https plugin). frps does not terminate site TLS: the
// certificate therefore lives on the tunnel machine. The card is shown in the
// HTTPS reverse proxy section, which picks one of them.
function siteCertsCard({ onChange } = {}) {
  const list = h('div', { class: 'form-stack' }, h('p', { class: 'muted' }, t('common.loading')));
  const note = h('div', { class: 'form-stack' });
  const refreshBtn = button('', { variant: 'ghost', size: 'sm', iconName: 'refresh', title: t('settings.network.siteCertRefresh'), onClick: () => load() });
  const importBtn = button(t('settings.network.siteCertAdd'), { variant: 'primary', iconName: 'upload', onClick: importCert });
  const acmeBtn = button(t('settings.network.siteCertAcme'), { variant: 'secondary', iconName: 'shield', onClick: acme });
  let certs = [];
  let acmeState = {};

  const when = (iso) => (iso ? new Date(iso).toLocaleDateString(getLocale(), { year: 'numeric', month: 'short', day: 'numeric' }) : '—');

  async function load() {
    try {
      const d = await apiOk('/api/manager/certs');
      certs = d.certs || [];
      acmeState = d.acme || {};
      render();
      onChange?.(certs);
    } catch (e) {
      list.replaceChildren(callout({ type: 'danger', title: t('settings.loadError'), text: e.message }));
    }
  }

  function render() {
    const rows = certs.map((c) => {
      const soon = !c.expired && c.expires_in_days <= 30;
      return h('div', { class: 'form-stack', style: { padding: '10px 0', borderTop: '1px solid rgba(128,128,128,.25)' } },
        h('div', { class: 'row-actions cert-row-head' },
          h('strong', { class: 'mono' }, (c.domains || []).join(', ') || c.id),
          c.expired ? badge(t('settings.network.siteCertExpired'), 'danger')
            : soon ? badge(t('settings.network.siteCertExpires', { days: c.expires_in_days }), 'warn')
              : badge(t('settings.network.siteCertValid', { days: c.expires_in_days }), 'success'),
          c.managed ? badge(t('settings.network.siteCertManaged'), 'info') : null,
          button('', {
            variant: 'ghost-danger', size: 'sm', iconName: 'trash', title: t('common.delete'),
            onClick: () => remove(c),
          })),
        h('p', { class: 'field-hint' },
          `${t('settings.network.siteCertIssuer')} : ${c.issuer || '—'} — ${t('settings.network.siteCertValidity')} : ${when(c.not_before)} → ${when(c.not_after)}`),
        h('p', { class: 'field-hint mono' }, c.crt_path || ''));
    });
    list.replaceChildren(...(rows.length ? rows : [h('p', { class: 'muted' }, t('settings.network.siteCertEmpty'))]));
    note.replaceChildren(...(acmeState.configured ? [h('p', { class: 'field-hint' }, t('settings.network.acmeRenewNote'))] : []));
  }

  async function remove(c) {
    const ok = await confirmDialog({
      title: t('settings.network.siteCertDeleteTitle'),
      message: t('settings.network.siteCertDeleteText'),
      confirmLabel: t('common.delete'),
    });
    if (!ok) return;
    try {
      const d = await api(`/api/manager/certs/${encodeURIComponent(c.id)}`, { method: 'DELETE' });
      if (!d.ok) { toastResult(d); return; }
      toast(t('settings.network.siteCertDeleted'), 'success');
      load();
    } catch (err) { toastError(err); }
  }

  // Dialogues partagés avec l'éditeur de tunnel HTTPS (voir certs.js).
  // Dialogs shared with the HTTPS tunnel editor (see certs.js).
  function importCert() { importCertDialog({ onSaved: () => load() }); }
  function acme() { acmeCertDialog({ state: acmeState, onSaved: () => load() }); }

  load();
  return card({
    title: t('settings.network.siteCertTitle'),
    description: t('settings.network.siteCertDesc'),
    headActions: refreshBtn,
    body: h('div', { class: 'form-stack' }, list, note),
    foot: [importBtn, acmeBtn],
  });
}

function downloadsCard(cfg) {
  // Sommes épinglées : sans github.com, un miroir tiers ne sert l'archive que
  // si elle correspond à l'une de ces lignes, copiées depuis la release.
  // Pinned sums: without github.com, a third-party mirror only serves the
  // archive when it matches one of these lines, copied from the release.
  const sums = h('textarea', {
    class: 'input input-mono fw-textarea', rows: 4, spellcheck: 'false',
    placeholder: 'sha256  frp_0.72.0_linux_amd64.tar.gz',
  });
  sums.value = cfg.frp_checksums || '';
  const saveSums = button(t('common.save'), {
    variant: 'primary',
    onClick: () => busy(saveSums, async () => {
      try {
        const d = await api('/api/manager/config', { method: 'POST', body: { frp_checksums: sums.value } });
        if (d.ok) toast(t('settings.network.frpSumsSaved'), 'success');
        else toastResult(d);
      } catch (err) { toastError(err); }
    }),
  });
  return card({
    title: t('settings.network.downloadsTitle'), cls: 'card-center',
    body: h('div', { class: 'form-stack' },
      switchRow({
        label: t('settings.network.mirrors'),
        description: t('settings.network.mirrorsDesc'),
        checked: cfg.download_mirrors !== false,
        onChange: async (checked) => {
          try {
            const d = await api('/api/manager/config', { method: 'POST', body: { download_mirrors: checked } });
            if (d.ok) toast(t('settings.network.mirrorsSaved'), 'success');
            else toastResult(d);
          } catch (err) { toastError(err); }
        },
      }),
      field({
        label: t('settings.network.frpSums'),
        hint: t('settings.network.frpSumsDesc'),
        control: sums,
      })),
    foot: [saveSums],
  });
}

// Statistiques anonymes : désactivées par défaut, contenu exact affiché
// Anonymous statistics: off by default, exact content shown
function statsCard(cfg) {
  return card({
    title: t('settings.network.statsTitle'),
    body: h('div', { class: 'form-stack' },
      switchRow({
        label: t('settings.network.stats'),
        description: t('settings.network.statsDesc'),
        checked: cfg.anonymous_stats === true,
        onChange: async (checked) => {
          try {
            const d = await api('/api/manager/config', { method: 'POST', body: { anonymous_stats: checked } });
            if (d.ok) toast(t(checked ? 'settings.network.statsOn' : 'settings.network.statsOff'), 'success');
            else toastResult(d);
          } catch (err) { toastError(err); }
        },
      }),
      h('div', { class: 'field' },
        h('span', { class: 'field-label' }, t('settings.network.statsPayload')),
        h('div', { class: 'code-block' }, h('code', null, JSON.stringify(cfg.anonymous_stats_payload || {}))))),
  });
}

// ── Proxy inverse HTTPS ────────────────────────────────────────────────────

// Ports HTTPS servis en reverse proxy avec certificats : le certificat et le
// mode choisis ici sont repris par défaut par chaque tunnel HTTPS (frpc
// présente le certificat lui-même, frps ne fait que router par SNI).
// HTTPS ports served as a reverse proxy with certificates: the certificate and
// mode chosen here are reused by default by every HTTPS tunnel (frpc presents
// the certificate itself, frps only routes by SNI).
const httpsProxy = {
  id: 'proxy',
  icon: 'shield',
  title: () => t('settings.httpsProxy.title'),
  description: () => t('settings.httpsProxy.desc'),
  visible: () => can('settings.manage'),
  async mount(host) {
    let cfg;
    try {
      cfg = (await apiOk('/api/manager/config')).config || {};
    } catch (e) {
      host.append(callout({ type: 'danger', title: t('settings.loadError'), text: e.message }));
      return;
    }
    // Le certificat se choisit parmi ceux listés juste en dessous : chaque
    // rechargement de la liste rafraîchit le sélecteur sans perdre un choix en
    // cours. HSTS et proxys de confiance du panel sont dans « Accès au panel ».
    // The certificate is picked among the ones listed just below: each reload
    // of the list refreshes the picker without losing an in-progress choice.
    // The panel's HSTS and trusted proxies are in "Panel access".
    const proxy = httpsProxyCard(cfg);
    host.append(proxy.el, siteCertsCard({ onChange: proxy.setCerts }));
  },
};

function httpsProxyCard(cfg) {
  // Chaque réglage s'enregistre seul : le bandeau des tunnels lit ensuite la
  // réponse de /api/manager/certs (« proxy »).
  // Each setting saves on its own: the tunnel banner then reads the "proxy"
  // field of /api/manager/certs.
  const save = async (body) => {
    try {
      const d = await api('/api/manager/config', { method: 'POST', body });
      if (!d.ok) { toastResult(d); return false; }
      Object.assign(cfg, body);
      toast(t('settings.httpsProxy.saved'), 'success');
      return true;
    } catch (err) { toastError(err); return false; }
  };

  const enabled = switchRow({
    label: t('settings.httpsProxy.enable'),
    description: t('settings.httpsProxy.enableDesc'),
    checked: cfg.https_proxy_cert === true,
    onChange: (checked) => save({ https_proxy_cert: checked }),
  });

  // Le sélecteur est rempli par setCerts(), avec les certificats des sites
  // affichés en dessous : un import ou une suppression le met à jour.
  // The picker is filled by setCerts(), with the site certificates shown
  // below: an import or a deletion updates it.
  const cert = select([], '');
  const certHint = h('p', { class: 'field-hint' });
  const certField = field({ label: t('settings.httpsProxy.cert'), control: cert });
  // L'indication reste au-dessus de l'emplacement du message d'erreur.
  // The hint stays above the error message slot.
  certField.insertBefore(certHint, certField.querySelector('.field-error'));

  function setCerts(items) {
    const list = items || [];
    const keep = cert.value;
    cert.replaceChildren(
      h('option', { value: '' }, t('settings.httpsProxy.noCert')),
      ...list.map((c) => h('option', { value: c.id }, (c.domains || []).join(', ') || c.id)));
    const wanted = keep || cfg.https_proxy_cert_id || '';
    cert.value = list.some((c) => c.id === wanted) ? wanted : '';
    certHint.textContent = list.length ? t('settings.httpsProxy.certHint') : t('settings.httpsProxy.certMissing');
  }

  const mode = segmented([
    { value: 'https2http', label: t('tunnels.fields.certModeHttp') },
    { value: 'https2https', label: t('tunnels.fields.certModeHttps') },
  ], cfg.https_proxy_cert_mode === 'https2https' ? 'https2https' : 'https2http', () => {},
  { label: t('settings.httpsProxy.mode') });
  // Carte à moitié de largeur : deux options de même taille, texte sur deux
  // lignes si besoin, plutôt qu'un contrôle coupé.
  // Half-width card: two equally sized options, text wrapping if needed,
  // instead of a broken-looking control.
  mode.classList.add('segmented-wide');
  const saveBtn = button(t('common.save'), { variant: 'primary', type: 'submit', form: 'https-proxy-form' });

  async function submit(e) {
    e.preventDefault();
    await busy(saveBtn, () => save({ https_proxy_cert_id: cert.value, https_proxy_cert_mode: mode.value }));
  }

  const el = card({
    title: t('settings.httpsProxy.cardTitle'), description: t('settings.httpsProxy.cardDesc'),
    body: h('div', { class: 'form-stack' },
      enabled,
      h('form', { id: 'https-proxy-form', class: 'form-stack', onSubmit: submit, novalidate: true },
        certField,
        field({ label: t('settings.httpsProxy.mode'), hint: t('settings.httpsProxy.modeHint'), control: mode })),
      callout({ type: 'neutral', compact: true, text: t('settings.httpsProxy.note') })),
    foot: [saveBtn],
  });
  return { el, setCerts };
}

// ── Page ───────────────────────────────────────────────────────────────────

// Réglages = ce qui appartient au compte et au panel. La configuration d'une
// instance frp a sa page (#/instance?iid=…) et le proxy inverse HTTPS concerne
// les tunnels, pas le panel.
// Settings = what belongs to the account and the panel. An frp instance
// configuration has its own page (#/instance?iid=…) and the HTTPS reverse proxy
// concerns tunnels, not the panel.
const GROUPS = [
  ['personal', [account, appearance]],
  ['panel', [access, users, sso]],
  ['tunnels', [httpsProxy]],
  ['system', [notifications, updates]],
];

let active = null;
let unsubscribe = null;

export default {
  id: 'settings',
  title: () => t('nav.settings'),

  async mount(view, params = {}) {
    // Ancienne adresse #/settings?s=config : la configuration d'une instance a
    // désormais sa page.
    // Former #/settings?s=config address: instance configuration now has its
    // own page.
    if (params.s === 'config') { navigate('instance', params.iid ? { iid: params.iid } : {}); return; }
    const groups = GROUPS
      .map(([id, list]) => [id, list.filter((s) => !s.visible || s.visible())])
      .filter(([, list]) => list.length);
    const sections = groups.flatMap(([, list]) => list);
    const section = sections.find((s) => s.id === params.s) || sections[0];
    // Section absente ou interdite à ce compte : l'adresse suit la section ouverte
    if (params.s && params.s !== section.id) replaceParams({ s: section.id });

    // Menu vertical des sections à gauche ; pastille sur Mises à jour quand
    // une version sort.
    // Vertical section menu on the left; a dot on Updates when a version is
    // out.
    const dots = new Map();
    // Téléphone : une liste déroulante native, plus compacte que la rangée
    // défilante et qui montre toutes les sections d'un coup.
    // Phone: a native select, more compact than the scrolling row and showing
    // every section at once.
    const mobileNav = h('select', {
      class: 'select settings-select', 'aria-label': t('settings.sections'),
      onChange: (e) => navigate('settings', { s: e.target.value }),
    }, sections.map((s) => h('option', { value: s.id, selected: s === section },
      s.badge?.() ? `${s.title()} — ${t('nav.updateAvailable')}` : s.title())));
    const nav = h('nav', { class: 'settings-nav', 'aria-label': t('settings.sections') },
      sections.map((s) => {
        const dot = s.badge ? h('span', { class: 'nav-badge', title: t('nav.updateAvailable'), hidden: !s.badge() }) : null;
        if (dot) dots.set(s, dot);
        return h('a', {
          class: 'settings-nav-item', href: hrefFor('settings', { s: s.id }),
          'aria-current': s === section ? 'page' : null,
        }, icon(s.icon), h('span', { class: 'settings-nav-label' }, s.title()), dot);
      }));
    unsubscribe = store.subscribe(() => dots.forEach((dot, s) => { dot.hidden = !s.badge(); }));

    const actions = h('div', { class: 'page-actions' }, section.actions ? section.actions() : []);
    const body = h('div', { class: 'settings-body' });
    // Un titre de section visible donne son contexte au bouton d'action
    // (« Ajouter un compte » ne se retrouve plus seul au-dessus du vide).
    // A visible section heading gives the action button its context ("Add an
    // account" no longer sits alone above an empty area).
    const pane = h('section', { class: 'settings-pane', 'aria-labelledby': 'settings-pane-title' },
      h('div', { class: 'settings-pane-head' },
        h('div', { class: 'settings-pane-head-main' },
          h('h2', { class: 'settings-pane-title', id: 'settings-pane-title' }, section.title()),
          h('p', { class: 'settings-pane-desc' }, section.description())),
        actions.childElementCount ? actions : null),
      body);

    view.append(h('div', { class: 'page' },
      pageHeader({ title: t('settings.title'), description: t('settings.description'), iconName: 'settings' }),
      h('div', { class: 'settings-layout' }, mobileNav, nav, pane)));
    // Sur mobile, la section ouverte reste visible dans la rangée défilante.
    // On mobile, the open section stays visible in the scrolling row.
    nav.querySelector('[aria-current]')?.scrollIntoView({ block: 'nearest', inline: 'center' });

    active = section;
    await section.mount(body, { params, actions });
  },

  // Modifications non enregistrées dans la section ouverte (Configuration)
  canLeave() { return active?.canLeave ? active.canLeave() : true; },

  unmount() {
    active?.unmount?.();
    active = null;
    unsubscribe?.();
    unsubscribe = null;
  },
};
