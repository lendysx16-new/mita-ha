import {useState, useRef, useLayoutEffect} from './vendor/hooks.mjs';
import {FALLBACK_CLOCK, PreactElement, TimeToggle, html} from './ui.mjs';
import {usePanelAction} from './admin-state.mjs';
import {accessBadges, avatarTone} from './users.mjs';
import {Modal} from './modal.mjs';
import {ClientIps} from './devices.mjs';
import {Button, Form, Input} from './components.mjs';

function settingsOf(user) {
  return {
    device_limit: String(user.device_limit ?? 0),
    legacy_enabled: !!user.legacy_enabled,
    allow_private_ip: !!user.allow_private_ip,
  };
}

function DeviceIdentity({device}) {
  const name = device.name || 'Unnamed device';
  const meta = [device.os, device.os_version].filter(Boolean).join(' ');
  return html`<strong>${name}</strong>${meta && meta !== name && html`<div class="device-meta">${meta}</div>`}`;
}

function UserDetailView({user, canDelete, services}) {
  const {busy, run} = usePanelAction(services);
  const [password, setPassword] = useState('');
  const [draft, setDraft] = useState(null);
  const settingsModal = useRef(null);
  const editing = !!draft;
  useLayoutEffect(() => {
    if (editing) settingsModal.current?.showModal();
  }, [editing]);

  function openSettings() {
    setDraft(settingsOf(user));
  }

  function act(key, task, success) {
    return run(key, async () => {
      const result = await task();
      try {
        await services.refresh();
      } catch (error) {
        services.toast('Saved, but reloading failed: ' + error.message, 'error');
        return {result, refreshed: false};
      }
      if (success) services.toast(success);
      return {result, refreshed: true};
    });
  }

  async function resetPassword() {
    const name = user.username;
    if (!await services.confirm('Reset password for ' + name + '?',
      'A new legacy password is generated; clients using the old one stop working.', 'Reset')) return;
    const saved = await act('password', () => services.api.resetPassword(name));
    if (saved?.result?.generated_password) {
      setPassword(saved.result.generated_password);
      if (saved.refreshed) services.toast('Password reset. Save the new password.');
    }
  }

  async function rotate() {
    if (!await services.confirm('Rotate subscription link for ' + user.username + '?',
      'The old link will stop working immediately.', 'Rotate')) return;
    await act('rotate', () => services.api.rotateToken(user.username), 'Token rotated');
  }

  async function remove() {
    if (!await services.confirm('Delete ' + user.username + '?',
      'The user, its devices and subscription link are removed permanently.', 'Delete')) return;
    await act('delete', () => services.api.deleteUser(user.username), 'User deleted');
  }

  async function removeDevice(device) {
    if (!await services.confirm('Remove this device?', 'Its current device credential will stop working.', 'Remove')) return;
    await act('device:' + device.id, () => services.api.removeDevice(user.username, device.id), 'Device removed');
  }

  async function save(event) {
    event.preventDefault();
    const values = draft || settingsOf(user);
    const ok = await act('save', () => services.api.updateUser(user.username, {
      device_limit: Number(values.device_limit || 0),
      legacy_enabled: values.legacy_enabled,
      allow_private_ip: values.allow_private_ip,
    }), 'User settings saved');
    if (ok) settingsModal.current?.close();
  }

  function copyLink() {
    return services.copyText(user.subscription_url)
      .then(() => services.toast('Subscription link copied'), e => services.toast(e.message, 'error'));
  }

  function copyPassword() {
    return services.copyText(password)
      .then(() => services.toast('Password copied'), e => services.toast('Unable to copy password: ' + e.message, 'error'));
  }

  const values = draft || settingsOf(user);
  const edit = (key, value) => setDraft(previous => ({...previous, [key]: value}));
  const devices = user.devices || [];
  const lockLast = !user.legacy_enabled && devices.length === 1;
  const access = accessBadges(user).filter(([, tone]) => tone !== 'warning').map(([text]) => text).join(' · ');
  const count = devices.length + (user.device_limit ? ' / ' + user.device_limit : '') + ' devices';
  return html`<section class="card">
      <div class="card-header">
        <div class="detail-title">
          <span class=${'avatar detail-avatar avatar-tone-' + avatarTone(user.username)} aria-hidden="true">${String(user.username).slice(0, 1).toUpperCase()}</span>
          <div><h2>${user.username}</h2><p class="card-subtitle">${access}</p></div>
        </div>
        <${Button} variant="danger" disabled=${!canDelete || !!busy} busy=${busy === 'delete'}
          title=${canDelete ? '' : 'At least one user must remain'} onClick=${() => remove()}>Delete user<//>
      </div>
      ${user.default_password && html`<div class="notice-warning" role="alert">
        <span><strong>Default password.</strong> This user still uses the public placeholder password from an old install. ${
          user.legacy_enabled ? 'Anyone can connect with it.'
            : 'It is inactive while legacy access is off, but becomes usable if legacy access is enabled again.'}</span>
        <${Button} size="sm" disabled=${!!busy} onClick=${() => resetPassword()}>Reset password<//>
      </div>`}
      <div class="card-body">
        <div class="detail-label">Subscription link</div>
        <div class="detail-link-row">
          <code class="detail-subscription">${user.subscription_url}</code>
          <${Button} variant="secondary" onClick=${() => copyLink()}>Copy link<//>
          <a class="btn btn-secondary" href=${user.subscription_url} target="_blank" rel="noopener noreferrer">Open</a>
        </div>
        <p class="field-help">The link contains a private access token. Share it only with this user.</p>
      </div>
      <div class="card-actions"><span class="field-help">Rotating invalidates the current link immediately.</span>
        <${Button} variant="secondary" disabled=${!!busy} busy=${busy === 'password'}
          onClick=${() => resetPassword()}>Reset password<//>
        <${Button} variant="secondary" disabled=${!!busy} busy=${busy === 'rotate'}
          onClick=${() => rotate()}>Rotate token<//>
      </div>
      ${password && html`<div class="generated-credential" role="status">
        <div><strong>New legacy password</strong><p class="field-help">Shown only once. Clients using the old password must be updated.</p></div>
        <label>Password<${Input} name="newPassword" readOnly spellcheck="false" value=${password} /></label>
        <div class="actions">
          <${Button} variant="secondary" onClick=${() => copyPassword()}>Copy password<//>
          <${Button} variant="secondary" onClick=${() => setPassword('')}>Dismiss<//>
        </div>
      </div>`}
    </section>
    <section class="card">
      <div class="card-header"><div><h2>Devices and access</h2><p class="card-subtitle">HWID credentials and legacy access for this user.</p></div>
        <${Button} variant="secondary" disabled=${!!busy} onClick=${() => openSettings()}>Edit access<//></div>
      <div class="card-body"><div class="access-summary">
        <div><span class="field-help">Device limit</span><strong>${user.device_limit || 'Unlimited'}</strong></div>
        <div><span class="field-help">Legacy credential</span><strong>${user.legacy_enabled ? 'Enabled' : 'Disabled'}</strong></div>
        <div><span class="field-help">Private / LAN IPs</span><strong>${user.allow_private_ip ? 'Allowed' : 'Blocked'}</strong></div>
      </div><span class="badge badge-subtle">${count}</span></div>
      <p class="field-help device-settings-note">With legacy disabled, clients without X-HWID cannot fetch the subscription. Supported clients can still register a new HWID on their first refresh.</p>
      ${devices.length ? html`<div class="table-scroll"><table class="device-list">
          <thead><tr><th>Device</th><th>HWID</th><th>Client IP</th><th>Last subscription refresh</th><th><span class="sr-only">Actions</span></th></tr></thead>
          <tbody>${devices.map(device => html`<tr key=${device.id}>
            <td data-label="Device"><${DeviceIdentity} device=${device} /></td>
            <td data-label="HWID"><code title=${device.hwid}>${device.hwid}</code></td>
            <td data-label="Client IP"><${ClientIps} device=${device}/></td>
            <td data-label="Last refresh"><${TimeToggle} value=${device.last_seen} clock=${services.clock} /></td>
            <td class="row-actions"><${Button} variant="danger" size="sm" disabled=${lockLast || !!busy}
              busy=${busy === 'device:' + device.id}
              title=${lockLast ? 'Enable legacy access before removing the last device' : 'Remove device'}
              onClick=${() => removeDevice(device)}>Remove<//></td>
          </tr>`)}</tbody></table></div>`
        : html`<p class="muted device-empty">No HWID devices registered yet. Refresh the subscription from a supported client to register one.</p>`}
    </section>
    <${Modal} modalRef=${settingsModal} id="userSettingsModal" className="settings-modal"
      labelledby="userSettingsModalTitle" onClose=${() => setDraft(null)}>
      ${editing && html`<${Form} className="modal-form" onSubmit=${e => save(e)}>
        <div class="modal-header"><div><h2 id="userSettingsModalTitle">Edit access · ${user.username}</h2>
          <p class="card-subtitle">Change device and network access.</p></div>
          <${Button} variant="secondary" size="sm" onClick=${() => settingsModal.current?.close()}>Close<//></div>
        <div class="modal-content"><div class="form-grid">
          <label>Device limit<${Input} name="device_limit" type="number" min="0" max="100" required value=${values.device_limit}
            onInput=${e => edit('device_limit', e.currentTarget.value)} /><span class="field-help">0 = unlimited</span></label>
          <div class="check-stack">
            <label class="check"><${Input} name="legacy_enabled" type="checkbox" checked=${values.legacy_enabled}
              onChange=${e => edit('legacy_enabled', e.currentTarget.checked)} />Legacy credential enabled</label>
            <label class="check"><${Input} name="allow_private_ip" type="checkbox" checked=${values.allow_private_ip}
              onChange=${e => edit('allow_private_ip', e.currentTarget.checked)} />Allow private / LAN IPs</label>
          </div>
        </div></div>
        <div class="modal-footer"><${Button} variant="secondary" onClick=${() => settingsModal.current?.close()}>Cancel<//>
          <${Button} type="submit" busy=${busy === 'save'} disabled=${!!busy}>Save changes<//></div>
      <//>`}
    <//>`;
}

const DEFAULT_SERVICES = {
  clock: FALLBACK_CLOCK,
  api: {},
  refresh: async () => {},
  confirm: async () => false,
  copyText: () => Promise.reject(new Error('Clipboard is unavailable.')),
  toast: () => {},
};

export class MitaUserDetail extends PreactElement {
  static properties = ['user', 'canDelete', 'services'];
  static defaults = {user: null, canDelete: false, services: DEFAULT_SERVICES};

  view(props) {
    // A new account gets fresh refs, drafts and one-time credentials.
    if (!props.user) return null;
    return html`<${UserDetailView} key=${props.user.username} ...${props} services=${{...DEFAULT_SERVICES, ...props.services}} />`;
  }
}

MitaUserDetail.define('mita-user-detail');
