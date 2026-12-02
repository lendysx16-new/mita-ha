// <mita-devices>: the device directory, using the same Preact/Tabler-style UI as Users.
// Properties: users, error, services {clock: {parseTime, displayTime, displayRelativeTime}}.
// Events: open-user, detail {username}.
// Method: focusSearch().
import {Component, createRef} from './vendor/preact.mjs';
import {FALLBACK_CLOCK, PreactElement, TimeToggle, html} from './ui.mjs';
import {avatarTone} from './users.mjs';
import {Button, Input} from './components.mjs';

const RECENT_MS = 2 * 60 * 1000;

export function sortedDevices(users, parseTime) {
  const rows = (users || []).flatMap(user => (user.devices || []).map(device => ({
    username: user.username, device,
  })));
  return rows.sort((a, b) => (parseTime(b.device.last_seen) ?? 0) - (parseTime(a.device.last_seen) ?? 0));
}

export function filterDevices(rows, query) {
  const needle = query.trim().toLowerCase();
  return needle ? rows.filter(({username, device}) =>
    [username, device.name, device.hwid, device.os, device.os_version, ...(device.mita_ips || []), device.hy2_last_ip]
      .some(value => String(value || '').toLowerCase().includes(needle))) : rows;
}

function DeviceIcon({os}) {
  const phone = /android|ios|iphone|ipad/i.test(os || '');
  return phone
    ? html`<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75"
        stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
        <rect x="7" y="2" width="10" height="20" rx="2"/><path d="M11 18h2"/>
      </svg>`
    : html`<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75"
        stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
        <rect x="3" y="4" width="18" height="13" rx="2"/><path d="M8 21h8m-4-4v4"/>
      </svg>`;
}

export function ClientIps({device}) {
  const mita = device.mita_ips || [];
  const hy2 = device.hy2_last_ip;
  return html`<div class="device-meta">
    ${mita.length ? mita.map(ip => html`<div key=${ip}>Mieru: <code title=${ip}>${ip}</code></div>`) : ''}
    ${hy2 && html`<div title="Address at the last successful authentication; not live">Hysteria2 (last auth): <code title=${hy2}>${hy2}</code></div>`}
    ${!mita.length && !hy2 && '—'}
  </div>`;
}

function DeviceRow({username, device, clock, now, onOpen}) {
  const name = device.name || 'Unnamed device';
  const meta = [device.os, device.os_version].filter(Boolean).join(' ');
  const last = clock.parseTime(device.last_seen);
  const recent = last !== null && now - last >= 0 && now - last < RECENT_MS;
  return html`<tr>
    <td data-label="Device">
      <button type="button" class="link-button device-cell" onClick=${() => onOpen(username)}>
        <span class=${'avatar avatar-tone-' + avatarTone(username)} aria-hidden="true"><${DeviceIcon} os=${device.os}/></span>
        <span class="user-cell-text"><span class="user-cell-name">${name}</span>
          ${meta && meta !== name && html`<span class="device-meta">${meta}</span>`}
        </span>
      </button>
    </td>
    <td data-label="Owner"><button type="button" class="link-button device-owner" onClick=${() => onOpen(username)}>${username}</button></td>
    <td data-label="HWID"><code title=${device.hwid || ''}>${device.hwid || '—'}</code></td>
    <td data-label="Client IP"><${ClientIps} device=${device}/></td>
    <td data-label="Last refresh"><span class="activity"><span class=${'activity-dot' + (recent ? ' active' : '')} aria-hidden="true"></span>
      <${TimeToggle} key=${username + ':' + device.id} value=${device.last_seen} clock=${clock}/>
    </span></td>
    <td class="row-actions"><${Button} variant="secondary" size="sm" onClick=${() => onOpen(username)}>View user →<//></td>
  </tr>`;
}

class DevicesView extends Component {
  state = {query: ''};
  searchInput = createRef();

  focusSearch() {
    this.searchInput.current?.focus();
  }

  render({users, error, services, onOpen}, {query}) {
    const all = sortedDevices(users, services.clock.parseTime);
    const visible = filterDevices(all, query);
    const count = all.length === 1 ? '1 device' : all.length + ' devices';
    const empty = error ? 'Unable to load devices: ' + error
      : !users ? 'Loading devices…'
      : !all.length ? 'No registered devices yet. Devices appear after a supported client refreshes its subscription.'
      : !visible.length ? 'No devices match your search.' : '';
    return html`<section class="card">
      <div class="card-header">
        <div><h2>Registered devices</h2>
          <p class="card-subtitle">${count} · most recent first. Open a user to edit limits or remove devices.</p></div>
        <div class="list-tools"><label class="search-box"><span class="sr-only">Search devices</span>
          <${Input} inputRef=${this.searchInput} type="search" placeholder="Name, owner, HWID…" aria-keyshortcuts="/"
            autocomplete="off" value=${query} onInput=${event => this.setState({query: event.currentTarget.value})}/>
        </label></div>
      </div>
      <div class="table-scroll"><table class="device-directory-table">
        <thead><tr><th>Device</th><th>Owner</th><th>HWID</th><th>Client IP</th><th>Last refresh</th><th><span class="sr-only">Actions</span></th></tr></thead>
        <tbody>${visible.map(({username, device}) => html`<${DeviceRow}
          key=${username + ':' + device.id} username=${username} device=${device} clock=${services.clock}
          now=${Date.now()} onOpen=${onOpen}/>`)}
        ${empty && html`<tr><td colspan="6" class="table-empty" role="status">${empty}</td></tr>`}</tbody>
      </table></div>
    </section>`;
  }
}

export class MitaDevices extends PreactElement {
  static properties = ['users', 'error', 'services'];
  static defaults = {users: null, error: '', services: {clock: FALLBACK_CLOCK}};
  #view = createRef();

  focusSearch() {
    this.#view.current?.focusSearch();
  }

  view(props) {
    return html`<${DevicesView} ref=${this.#view} ...${props}
      services=${{clock: FALLBACK_CLOCK, ...props.services}}
      onOpen=${username => this.emit('open-user', {username})}/>`;
  }
}

MitaDevices.define('mita-devices');
