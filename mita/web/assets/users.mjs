// <mita-users>: the Users directory and its shared-modal account creation form.
// It renders Preact into its own light DOM so the page's design tokens and dark mode apply.
//
// Properties (set by admin.html after every state reload):
//   users               array of users from /api/state, or null while loading
//   error               load error text, shown instead of the table
//   defaultAllowPrivate initial value of "Allow private / LAN IPs" in the add form
//   services            {clock: {parseTime, displayTime, displayRelativeTime},
//                        createUser(body) -> Promise<{user, generated_password}>,
//                        copyText(text) -> Promise, toast(message, kind)}
// Events:
//   open-user           detail: {username}; bubbles
// Methods:
//   focusSearch()
import {usePanelAction} from './admin-state.mjs';
import {useState, useRef, useLayoutEffect} from './vendor/hooks.mjs';
import {createRef} from './vendor/preact.mjs';
import {FALLBACK_CLOCK, PreactElement, html} from './ui.mjs';
import {Modal} from './modal.mjs';
import {Button, Form, Input} from './components.mjs';

const DAY_MS = 24 * 60 * 60 * 1000;
const AVATAR_TONES = 6;

export function accessBadges(user) {
  return [
    user.default_password && ['Default password', 'warning'],
    user.allow_private_ip ? ['LAN', 'info'] : ['Public only', 'subtle'],
    user.legacy_enabled ? ['Legacy', 'subtle'] : ['HWID only', 'subtle'],
  ].filter(Boolean);
}

/** The newest device refresh, as {time (ms), value (original string)}, or null. */
export function lastRefresh(user, parseTime) {
  let best = null;
  for (const device of user.devices || []) {
    const time = parseTime(device.last_seen);
    if (time !== null && (best === null || time > best.time)) best = {time, value: device.last_seen};
  }
  return best;
}

export function filterUsers(users, query) {
  const needle = query.trim().toLowerCase();
  return needle ? users.filter(user => user.username.toLowerCase().includes(needle)) : users;
}

export function avatarTone(name) {
  let sum = 0;
  for (const char of String(name)) sum = (sum + char.codePointAt(0)) % 9973;
  return sum % AVATAR_TONES;
}

function deviceSummary(user) {
  const count = (user.devices || []).length;
  const limit = user.device_limit ? ' of ' + user.device_limit : '';
  return count + limit + (count === 1 && !limit ? ' device' : ' devices');
}

function UserRow({user, clock, now, onOpen}) {
  const last = lastRefresh(user, clock.parseTime);
  const recent = last && now - last.time < DAY_MS;
  return html`<tr onClick=${() => onOpen(user.username)}>
    <td data-label="User">
      <button type="button" class="link-button user-cell">
        <span class=${'avatar avatar-tone-' + avatarTone(user.username)} aria-hidden="true">${String(user.username).slice(0, 1).toUpperCase()}</span>
        <span class="user-cell-text"><span class="user-cell-name">${user.username}</span>
          <span class="user-cell-sub">${deviceSummary(user)}</span></span>
      </button>
    </td>
    <td data-label="Access"><div class="cell-chips">
      ${accessBadges(user).map(([text, tone]) => html`<span key=${text} class=${'badge badge-' + tone}>${text}</span>`)}
    </div></td>
    <td data-label="Devices" class="num">${(user.devices || []).length}${user.device_limit ? ' / ' + user.device_limit : ''}</td>
    <td data-label="Last refresh">${last
      ? html`<span class="activity" title=${clock.displayTime(last.value)}>
          <span class=${'activity-dot' + (recent ? ' active' : '')} aria-hidden="true"></span>${clock.displayRelativeTime(last.value)}</span>`
      : html`<span class="activity muted"><span class="activity-dot" aria-hidden="true"></span>Never</span>`}</td>
    <td class="row-chevron" aria-hidden="true">›</td>
  </tr>`;
}

function AddUserForm({defaultAllowPrivate, services, onClose, onOpen, usernameInput}) {
  const blank = () => ({username: '', password: '', allowPrivate: !!defaultAllowPrivate, legacy: true});
  const [draft, setDraft] = useState(blank);
  const [credential, setCredential] = useState(null);
  const [formKey, setFormKey] = useState(0);
  const {username, password, allowPrivate, legacy} = draft;
  const {generated, created} = credential || {};
  const {busy, run} = usePanelAction(services);

  async function submit(event) {
    event.preventDefault();
    const result = await run('create', () => services.createUser({
      username: username.trim(), password, allow_private_ip: allowPrivate, legacy_enabled: legacy,
    }));
    if (!result) return;
    const name = result.user?.username;
    if (result.generated_password) {
      setDraft(blank());
      setFormKey(key => key + 1);
      setCredential({generated: result.generated_password, created: result.refreshed === false ? null : name});
      if (result.refreshed !== false) services.toast('User added. Save the generated password.');
    } else {
      if (result.refreshed !== false) services.toast('User added');
      onClose();
      if (name && result.refreshed !== false) onOpen(name);
    }
  }

  function copy() {
    return services.copyText(generated)
      .then(() => services.toast('Password copied'), e => services.toast('Unable to copy password: ' + e.message, 'error'));
  }

  const field = key => event => {
    const target = event.currentTarget;
    const value = key === 'legacy' || key === 'allowPrivate' ? target.checked : target.value;
    setDraft(previous => ({...previous, [key]: value}));
  };
  return html`<${Form} key=${formKey} className="user-modal-form" autocomplete="off" onSubmit=${e => submit(e)}>
    <div class="modal-header">
      <div><h2 id="addUserModalTitle">Add user</h2><p class="card-subtitle">Create credentials for a new client.</p></div>
      <${Button} variant="secondary" size="sm" onClick=${onClose}>Close<//>
    </div>
    <div class="modal-content"><div class="form-grid">
      <label>Username<${Input} inputRef=${usernameInput} name="username" required maxLength="64" pattern="[A-Za-z0-9_.\\-]+"
        title="Letters, digits, _ . or -" placeholder="e.g. mobile-user" value=${username} onInput=${field('username')} /></label>
      <label>Password<${Input} name="password" type="password" autocomplete="new-password"
        placeholder="Generated automatically if empty" value=${password} onInput=${field('password')} /></label>
      <div class="span-2 check-stack">
        <label class="check"><${Input} name="allowPrivate" type="checkbox" checked=${allowPrivate} onChange=${field('allowPrivate')} />Allow private / LAN IPs</label>
        <label class="check"><${Input} name="legacy" type="checkbox" checked=${legacy} onChange=${field('legacy')} />Enable legacy credential</label>
      </div>
    </div></div>
    <div class="modal-footer"><${Button} variant="secondary" onClick=${onClose}>Cancel<//>
      <${Button} type="submit" busy=${!!busy}>Add user<//></div>
    ${generated && html`<div class="generated-credential" role="status">
      <div><strong>Save the generated password</strong><p class="field-help">This password is only shown once. Copy it before dismissing.</p></div>
      <label>Generated password<${Input} name="generated" readOnly spellcheck="false" value=${generated} /></label>
      <div class="actions">
        <${Button} variant="secondary" onClick=${() => copy()}>Copy password<//>
        <${Button} variant="secondary" disabled=${!created} onClick=${() => { onClose(); onOpen(created); }}>Open user →<//>
        <${Button} variant="secondary" onClick=${() => setCredential(null)}>Dismiss<//>
      </div>
    </div>`}
  <//>`;
}

function UsersView({users, error, defaultAllowPrivate, services, onOpen, searchInput}) {
  const [query, setQuery] = useState('');
  const [adding, setAdding] = useState(false);
  const addModal = useRef(null);
  const usernameInput = useRef(null);
  useLayoutEffect(() => {
    if (adding) {
      addModal.current?.showModal();
      usernameInput.current?.focus();
    }
  }, [adding]);

  const list = users ? filterUsers(users, query) : [];
  const now = Date.now();
  let empty = '';
  if (error) empty = 'Unable to load users: ' + error;
  else if (!users) empty = 'Loading users…';
  else if (!users.length) empty = 'No users yet. Add one to get started.';
  else if (!list.length) empty = 'No users match “' + query.trim() + '”.';
  return html`
    <section class="card">
      <div class="card-header">
        <div><h2>Accounts</h2><p class="card-subtitle">Select a user to manage subscriptions, devices and access.</p></div>
        <div class="list-tools">
          <label class="search-box"><span class="sr-only">Search users</span>
            <${Input} inputRef=${searchInput} type="search" placeholder="Filter by username…" aria-keyshortcuts="/"
              autocomplete="off" value=${query} onInput=${e => setQuery(e.currentTarget.value)} /></label>
          <${Button} aria-haspopup="dialog" aria-expanded=${String(adding)}
            onClick=${() => setAdding(true)}>+ Add user<//>
        </div>
      </div>
      <div class="table-scroll"><table class="user-table">
        <thead><tr><th>User</th><th>Access</th><th>Devices</th><th>Last refresh</th><th><span class="sr-only">Open</span></th></tr></thead>
        <tbody>${list.map(user => html`<${UserRow} key=${user.username} user=${user} clock=${services.clock} now=${now} onOpen=${onOpen} />`)}</tbody>
      </table></div>
      ${empty && html`<p class="table-empty users-empty" role="status">${empty}</p>`}
    </section>
    <${Modal} modalRef=${addModal} id="addUserModal" className="user-modal" labelledby="addUserModalTitle"
      onClose=${() => setAdding(false)}>
      ${adding && html`<${AddUserForm} usernameInput=${usernameInput} defaultAllowPrivate=${defaultAllowPrivate}
        services=${services} onClose=${() => addModal.current?.close()} onOpen=${onOpen} />`}
    <//>`;
}

const DEFAULT_SERVICES = {
  clock: FALLBACK_CLOCK,
  createUser: () => Promise.reject(new Error('The panel is still loading.')),
  copyText: () => Promise.reject(new Error('Clipboard is unavailable.')),
  toast: () => {},
};

export class MitaUsers extends PreactElement {
  static properties = ['users', 'error', 'defaultAllowPrivate', 'services'];
  static defaults = {users: null, error: '', defaultAllowPrivate: false, services: DEFAULT_SERVICES};
  #searchInput = createRef();

  focusSearch() {
    this.#searchInput.current?.focus();
  }

  view(props) {
    return html`<${UsersView} searchInput=${this.#searchInput} ...${props}
      services=${{...DEFAULT_SERVICES, ...props.services}}
      onOpen=${username => this.emit('open-user', {username})} />`;
  }
}

MitaUsers.define('mita-users');
