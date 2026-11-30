// <mita-user-detail>: one user's subscription link, credentials, access settings and devices.
//
// Properties (set by admin.html after every state reload):
//   user                   the user from /api/state, or null
//   canDelete              false when this is the last user
//   outboundEnabled        show "Outbound for PROXY"
//   proxyOutbounds         outbounds live in the running Mita
//   pendingProxyOutbounds  outbounds saved but waiting for a Mita restart
//   services               {clock, api: {updateUser, resetPassword, rotateToken, deleteUser, removeDevice},
//                           refresh() -> Promise (reload panel state), confirm(title, text, action) -> Promise<bool>,
//                           copyText(text) -> Promise, toast(message, kind)}
// Settings edits are kept inside a shared modal so polling never overwrites them.
import {Component, createRef} from './vendor/preact.mjs';
import {FALLBACK_CLOCK, PreactElement, TimeToggle, html} from './ui.mjs';
import {accessBadges, avatarTone} from './users.mjs';
import {Modal} from './modal.mjs';
import {Button, Form, Input} from './components.mjs';

function settingsOf(user) {
  return {
    device_limit: String(user.device_limit ?? 0),
    legacy_enabled: !!user.legacy_enabled,
    allow_private_ip: !!user.allow_private_ip,
    proxy_outbound: user.proxy_outbound || '',
  };
}

/** Live outbounds plus the account's current choice, so saving other settings never clears it. */
export function outboundChoices(user, proxyOutbounds) {
  const names = [...proxyOutbounds];
  if (user.proxy_outbound && !names.includes(user.proxy_outbound)) names.push(user.proxy_outbound);
  return names;
}

function DeviceIdentity({device}) {
  const name = device.name || 'Unnamed device';
  const meta = [device.os, device.os_version].filter(Boolean).join(' ');
  return html`<strong>${name}</strong>${meta && meta !== name && html`<div class="device-meta">${meta}</div>`}`;
}

class UserDetailView extends Component {
  state = {busy: '', password: '', draft: null, editing: false};
  settingsModal = createRef();

  componentDidUpdate(previous) {
    if (previous.user?.username !== this.props.user?.username) {
      this.settingsModal.current?.close();
      this.setState({busy: '', password: '', draft: null, editing: false});
    }
  }

  openSettings() {
    if (!this.props.user) return;
    this.setState({draft: settingsOf(this.props.user), editing: true}, () => this.settingsModal.current?.showModal());
  }

  /** Run one action: mark its button busy, report errors, then reload the panel state. */
  async act(key, task, success) {
    const {services} = this.props;
    if (this.state.busy) return null;
    this.setState({busy: key});
    let result;
    try {
      result = await task();
    } catch (error) {
      services.toast(error.message || String(error), 'error');
      return null;
    } finally {
      this.setState({busy: ''});
    }
    try {
      await services.refresh();
    } catch (error) {
      services.toast('Saved, but reloading failed: ' + error.message, 'error');
      return result ?? true;
    }
    if (success) services.toast(success);
    return result ?? true;
  }

  async confirmed(title, text, action) {
    return this.props.services.confirm(title, text, action);
  }

  async resetPassword() {
    const {user, services} = this.props;
    const name = user.username;
    if (!await this.confirmed('Reset password for ' + name + '?',
      'A new legacy password is generated; clients using the old one stop working.', 'Reset')) return;
    const result = await this.act('password', () => services.api.resetPassword(name));
    if (result?.generated_password && this.props.user?.username === name) {
      this.setState({password: result.generated_password});
      services.toast('Password reset. Save the new password.');
    }
  }

  async rotate() {
    const {user, services} = this.props;
    if (!await this.confirmed('Rotate subscription link for ' + user.username + '?',
      'The old link will stop working immediately.', 'Rotate')) return;
    await this.act('rotate', () => services.api.rotateToken(user.username), 'Token rotated');
  }

  async remove() {
    const {user, services} = this.props;
    if (!await this.confirmed('Delete ' + user.username + '?',
      'The user, its devices and subscription link are removed permanently.', 'Delete')) return;
    await this.act('delete', () => services.api.deleteUser(user.username), 'User deleted');
  }

  async removeDevice(device) {
    const {user, services} = this.props;
    if (!await this.confirmed('Remove this device?', 'Its current device credential will stop working.', 'Remove')) return;
    await this.act('device:' + device.id, () => services.api.removeDevice(user.username, device.id), 'Device removed');
  }

  async save(event) {
    event.preventDefault();
    const {user, services, outboundEnabled} = this.props;
    const values = this.state.draft || settingsOf(user);
    const ok = await this.act('save', () => services.api.updateUser(user.username, {
      device_limit: Number(values.device_limit || 0),
      legacy_enabled: values.legacy_enabled,
      allow_private_ip: values.allow_private_ip,
      ...(outboundEnabled ? {proxy_outbound: values.proxy_outbound} : {}),
    }), 'User settings saved');
    if (ok) this.settingsModal.current?.close();
  }

  copyLink() {
    const {user, services} = this.props;
    return services.copyText(user.subscription_url)
      .then(() => services.toast('Subscription link copied'), e => services.toast(e.message, 'error'));
  }

  copyPassword() {
    const {services} = this.props;
    return services.copyText(this.state.password)
      .then(() => services.toast('Password copied'), e => services.toast('Unable to copy password: ' + e.message, 'error'));
  }

  render({user, canDelete, outboundEnabled, proxyOutbounds, pendingProxyOutbounds, services}, {busy, password, draft, editing}) {
    if (!user) return null;
    const values = draft || settingsOf(user);
    const edit = (key, value) => this.setState(state => ({draft: {...(state.draft || settingsOf(this.props.user)), [key]: value}}));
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
            title=${canDelete ? '' : 'At least one user must remain'} onClick=${() => this.remove()}>Delete user<//>
        </div>
        ${user.default_password && html`<div class="notice-warning" role="alert">
          <span><strong>Default password.</strong> This user still uses the public placeholder password from an old install. ${
            user.legacy_enabled ? 'Anyone can connect with it.'
              : 'It is inactive while legacy access is off, but becomes usable if legacy access is enabled again.'}</span>
          <${Button} size="sm" disabled=${!!busy} onClick=${() => this.resetPassword()}>Reset password<//>
        </div>`}
        <div class="card-body">
          <div class="detail-label">Subscription link</div>
          <div class="detail-link-row">
            <code class="detail-subscription">${user.subscription_url}</code>
            <${Button} variant="secondary" onClick=${() => this.copyLink()}>Copy link<//>
            <a class="btn btn-secondary" href=${user.subscription_url} target="_blank" rel="noopener noreferrer">Open</a>
          </div>
          <p class="field-help">The link contains a private access token. Share it only with this user.</p>
        </div>
        <div class="card-actions"><span class="field-help">Rotating invalidates the current link immediately.</span>
          <${Button} variant="secondary" disabled=${!!busy} busy=${busy === 'password'}
            onClick=${() => this.resetPassword()}>Reset password<//>
          <${Button} variant="secondary" disabled=${!!busy} busy=${busy === 'rotate'}
            onClick=${() => this.rotate()}>Rotate token<//>
        </div>
        ${password && html`<div class="generated-credential" role="status">
          <div><strong>New legacy password</strong><p class="field-help">Shown only once. Clients using the old password must be updated.</p></div>
          <label>Password<${Input} name="newPassword" readOnly spellcheck="false" value=${password} /></label>
          <div class="actions">
            <${Button} variant="secondary" onClick=${() => this.copyPassword()}>Copy password<//>
            <${Button} variant="secondary" onClick=${() => this.setState({password: ''})}>Dismiss<//>
          </div>
        </div>`}
      </section>
      <section class="card">
        <div class="card-header"><div><h2>Devices and access</h2><p class="card-subtitle">HWID credentials and legacy access for this user.</p></div>
          <${Button} variant="secondary" disabled=${!!busy} onClick=${() => this.openSettings()}>Edit access<//></div>
        <div class="card-body"><div class="access-summary">
          <div><span class="field-help">Device limit</span><strong>${user.device_limit || 'Unlimited'}</strong></div>
          <div><span class="field-help">Legacy credential</span><strong>${user.legacy_enabled ? 'Enabled' : 'Disabled'}</strong></div>
          <div><span class="field-help">Private / LAN IPs</span><strong>${user.allow_private_ip ? 'Allowed' : 'Blocked'}</strong></div>
          ${outboundEnabled && html`<div><span class="field-help">Outbound for PROXY</span><strong>${user.proxy_outbound || 'Routing rule default'}</strong></div>`}
        </div><span class="badge badge-subtle">${count}</span></div>
        <p class="field-help device-settings-note">With legacy disabled, clients without X-HWID cannot fetch the subscription. Supported clients can still register a new HWID on their first refresh.</p>
        ${devices.length ? html`<div class="table-scroll"><table class="device-list">
            <thead><tr><th>Device</th><th>HWID</th><th>Last subscription refresh</th><th><span class="sr-only">Actions</span></th></tr></thead>
            <tbody>${devices.map(device => html`<tr key=${device.id}>
              <td data-label="Device"><${DeviceIdentity} device=${device} /></td>
              <td data-label="HWID"><code title=${device.hwid}>${device.hwid}</code></td>
              <td data-label="Last refresh"><${TimeToggle} value=${device.last_seen} clock=${services.clock} /></td>
              <td class="row-actions"><${Button} variant="danger" size="sm" disabled=${lockLast || !!busy}
                busy=${busy === 'device:' + device.id}
                title=${lockLast ? 'Enable legacy access before removing the last device' : 'Remove device'}
                onClick=${() => this.removeDevice(device)}>Remove<//></td>
            </tr>`)}</tbody></table></div>`
          : html`<p class="muted device-empty">No HWID devices registered yet. Refresh the subscription from a supported client to register one.</p>`}
      </section>
      <${Modal} ref=${this.settingsModal} id="userSettingsModal" className="settings-modal"
        labelledby="userSettingsModalTitle" onClose=${() => this.setState({editing: false, draft: null})}>
        ${editing && html`<${Form} className="modal-form" onSubmit=${e => this.save(e)}>
          <div class="modal-header"><div><h2 id="userSettingsModalTitle">Edit access · ${user.username}</h2>
            <p class="card-subtitle">Change device and routing access.</p></div>
            <${Button} variant="secondary" size="sm" onClick=${() => this.settingsModal.current?.close()}>Close<//></div>
          <div class="modal-content"><div class="form-grid">
            <label>Device limit<${Input} name="device_limit" type="number" min="0" max="100" required value=${values.device_limit}
              onInput=${e => edit('device_limit', e.currentTarget.value)} /><span class="field-help">0 = unlimited</span></label>
            <div class="check-stack">
              <label class="check"><${Input} name="legacy_enabled" type="checkbox" checked=${values.legacy_enabled}
                onChange=${e => edit('legacy_enabled', e.currentTarget.checked)} />Legacy credential enabled</label>
              <label class="check"><${Input} name="allow_private_ip" type="checkbox" checked=${values.allow_private_ip}
                onChange=${e => edit('allow_private_ip', e.currentTarget.checked)} />Allow private / LAN IPs</label>
            </div>
            ${outboundEnabled && html`<label class="span-2">Outbound for PROXY<${Input} as="select" name="proxy_outbound" value=${values.proxy_outbound}
                onChange=${e => edit('proxy_outbound', e.currentTarget.value)}>
              <option value="">Routing rule default</option>
              ${outboundChoices(user, proxyOutbounds).map(name => html`<option key=${name} value=${name}>${name}</option>`)}
            <//><span class="field-help">Applies to this account and all its devices when a server rule selects PROXY.</span>
            ${pendingProxyOutbounds.length > 0 && html`<span class="field-help pending-outbounds">Restart Mita before assigning: ${pendingProxyOutbounds.join(', ')}</span>`}
            </label>`}
          </div></div>
          <div class="modal-footer"><${Button} variant="secondary" onClick=${() => this.settingsModal.current?.close()}>Cancel<//>
            <${Button} type="submit" busy=${busy === 'save'} disabled=${!!busy}>Save changes<//></div>
        <//>`}
      <//>`;
  }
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
  static properties = ['user', 'canDelete', 'outboundEnabled', 'proxyOutbounds', 'pendingProxyOutbounds', 'services'];
  static defaults = {user: null, canDelete: false, outboundEnabled: false, proxyOutbounds: [],
    pendingProxyOutbounds: [], services: DEFAULT_SERVICES};

  view(props) {
    return html`<${UserDetailView} ...${props} services=${{...DEFAULT_SERVICES, ...props.services}} />`;
  }
}

MitaUserDetail.define('mita-user-detail');
