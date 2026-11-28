// <mita-users>: the Users tab (directory, search and the add-user form) as a custom element.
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
import {Component, createRef, h, render} from './vendor/preact.mjs';
import htm from './vendor/htm.mjs';

const html = htm.bind(h);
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

class AddUserForm extends Component {
  usernameInput = createRef();

  constructor(props) {
    super(props);
    this.state = this.blank();
  }

  blank() {
    // A new formKey recreates the inputs, so a cleared required field does not stay :user-invalid.
    return {username: '', password: '', allowPrivate: !!this.props.defaultAllowPrivate, legacy: true,
      busy: false, generated: '', created: '', formKey: (this.state?.formKey || 0) + 1};
  }

  componentDidMount() {
    this.usernameInput.current?.focus();
    this.base?.scrollIntoView?.({behavior: 'smooth', block: 'start'});
  }

  async submit(event) {
    event.preventDefault();
    if (this.state.busy) return;
    const {services, onClose, onOpen} = this.props;
    const {username, password, allowPrivate, legacy} = this.state;
    this.setState({busy: true});
    let result;
    try {
      result = await services.createUser({
        username: username.trim(), password, allow_private_ip: allowPrivate, legacy_enabled: legacy,
      });
    } catch (error) {
      services.toast(error.message || String(error), 'error');
      this.setState({busy: false});
      return;
    }
    const created = result.user && result.user.username || '';
    if (result.generated_password) {
      this.setState({...this.blank(), generated: result.generated_password, created});
      services.toast('User added. Save the generated password.');
    } else {
      services.toast('User added');
      onClose();
      if (created) onOpen(created);
    }
  }

  copy() {
    const {services} = this.props;
    return services.copyText(this.state.generated)
      .then(() => services.toast('Password copied'), e => services.toast('Unable to copy password: ' + e.message, 'error'));
  }

  render({onClose, onOpen}, {username, password, allowPrivate, legacy, busy, generated, created, formKey}) {
    const field = key => event => this.setState({[key]: event.currentTarget.value});
    const check = key => event => this.setState({[key]: event.currentTarget.checked});
    return html`<form key=${formKey} class="card add-user-card" autocomplete="off" onSubmit=${e => this.submit(e)}>
      <div class="card-header">
        <div><h2>Add user</h2><p class="card-subtitle">Create credentials for a new client.</p></div>
        <button type="button" class="btn btn-secondary" onClick=${onClose}>Cancel</button>
      </div>
      <div class="card-body"><div class="form-grid">
        <label>Username<input ref=${this.usernameInput} name="username" required maxLength="64" pattern="[A-Za-z0-9_.\\-]+"
          title="Letters, digits, _ . or -" placeholder="e.g. mobile-user" value=${username} onInput=${field('username')} /></label>
        <label>Password<input name="password" type="password" autocomplete="new-password"
          placeholder="Generated automatically if empty" value=${password} onInput=${field('password')} /></label>
        <div class="span-2 check-stack">
          <label class="check"><input name="allowPrivate" type="checkbox" checked=${allowPrivate} onChange=${check('allowPrivate')} />Allow private / LAN IPs</label>
          <label class="check"><input name="legacy" type="checkbox" checked=${legacy} onChange=${check('legacy')} />Enable legacy credential</label>
        </div>
      </div></div>
      <div class="card-actions"><button class="btn" type="submit" disabled=${busy} aria-busy=${String(busy)}>Add user</button></div>
      ${generated && html`<div class="generated-credential" role="status">
        <div><strong>Save the generated password</strong><p class="field-help">This password is only shown once. Copy it before dismissing.</p></div>
        <label>Generated password<input name="generated" type="text" readOnly spellcheck="false" value=${generated} /></label>
        <div class="actions">
          <button type="button" class="btn btn-secondary" onClick=${() => this.copy()}>Copy password</button>
          <button type="button" class="btn btn-secondary" onClick=${() => { onClose(); if (created) onOpen(created); }}>Open user →</button>
          <button type="button" class="btn btn-secondary" onClick=${() => this.setState({generated: '', created: ''})}>Dismiss</button>
        </div>
      </div>`}
    </form>`;
  }
}

class UsersView extends Component {
  state = {query: '', adding: false};
  searchInput = createRef();

  focusSearch() {
    this.searchInput.current?.focus();
  }

  render({users, error, defaultAllowPrivate, services, onOpen}, {query, adding}) {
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
              <input ref=${this.searchInput} type="search" placeholder="Filter by username…" aria-keyshortcuts="/"
                autocomplete="off" value=${query} onInput=${e => this.setState({query: e.currentTarget.value})} /></label>
            <button class="btn" type="button" aria-expanded=${String(adding)}
              onClick=${() => this.setState({adding: !adding})}>+ Add user</button>
          </div>
        </div>
        <div class="table-scroll"><table class="user-table">
          <thead><tr><th>User</th><th>Access</th><th>Devices</th><th>Last refresh</th><th><span class="sr-only">Open</span></th></tr></thead>
          <tbody>${list.map(user => html`<${UserRow} key=${user.username} user=${user} clock=${services.clock} now=${now} onOpen=${onOpen} />`)}</tbody>
        </table></div>
        ${empty && html`<p class="table-empty users-empty" role="status">${empty}</p>`}
      </section>
      ${adding && html`<${AddUserForm} defaultAllowPrivate=${defaultAllowPrivate} services=${services}
        onClose=${() => this.setState({adding: false})} onOpen=${onOpen} />`}`;
  }
}

const PROPERTIES = ['users', 'error', 'defaultAllowPrivate', 'services'];
const DEFAULT_SERVICES = {
  clock: {parseTime: () => null, displayTime: String, displayRelativeTime: String},
  createUser: () => Promise.reject(new Error('The panel is still loading.')),
  copyText: () => Promise.reject(new Error('Clipboard is unavailable.')),
  toast: () => {},
};

export class MitaUsers extends HTMLElement {
  #props = {users: null, error: '', defaultAllowPrivate: false, services: DEFAULT_SERVICES};
  #view = createRef();

  constructor() {
    super();
    for (const name of PROPERTIES) {
      // A value assigned before the element was upgraded is an own property that hides the setter.
      if (Object.prototype.hasOwnProperty.call(this, name)) {
        const value = this[name];
        delete this[name];
        this.#props[name] = value;
      }
    }
  }

  connectedCallback() {
    this.#render();
  }

  disconnectedCallback() {
    render(null, this);
  }

  get users() { return this.#props.users; }
  set users(value) { this.#set('users', value); }
  get error() { return this.#props.error; }
  set error(value) { this.#set('error', value); }
  get defaultAllowPrivate() { return this.#props.defaultAllowPrivate; }
  set defaultAllowPrivate(value) { this.#set('defaultAllowPrivate', value); }
  get services() { return this.#props.services; }
  set services(value) { this.#set('services', value); }

  focusSearch() {
    this.#view.current?.focusSearch();
  }

  #set(name, value) {
    this.#props[name] = value;
    this.#render();
  }

  #render() {
    if (!this.isConnected) return;
    const props = this.#props;
    render(html`<${UsersView} ref=${this.#view} ...${props}
      services=${{...DEFAULT_SERVICES, ...props.services}}
      onOpen=${username => this.dispatchEvent(new CustomEvent('open-user', {bubbles: true, detail: {username}}))} />`, this);
  }
}

if (!customElements.get('mita-users')) customElements.define('mita-users', MitaUsers);
