// <mita-outbounds>: Tabler-style outbound list and modal editor, powered by Preact.
// API operations remain on admin.html; this view owns only draft/editor state.
import {Component, createRef} from './vendor/preact.mjs';
import {FALLBACK_CLOCK, PreactElement, html} from './ui.mjs';
import {Modal} from './modal.mjs';
import {Button, Form, Input} from './components.mjs';
import {avatarTone} from './users.mjs';

const PROTOCOL_LABELS = {vless: 'VLESS', vmess: 'VMess', trojan: 'Trojan', shadowsocks: 'Shadowsocks',
  hysteria2: 'Hysteria2', hysteria: 'Hysteria', tuic: 'TUIC', socks: 'SOCKS', http: 'HTTP',
  mieru: 'Mieru', awg: 'AmneziaWG', 'masque-client': 'MASQUE', trusttunnel: 'TrustTunnel'};
const plural = (n, one, many) => n + ' ' + (n === 1 ? one : many);

export function protocolLabel(outbound) {
  const label = PROTOCOL_LABELS[outbound.type] || outbound.type;
  return outbound.tls?.reality?.enabled ? label + ' REALITY' : label;
}

export function outboundEndpoint(outbound) {
  const peer = outbound.type === 'awg' ? outbound.peers?.[0] : null;
  const host = peer ? peer.address : outbound.server;
  const port = peer ? peer.port : outbound.server_port || outbound.server_ports?.join(', ');
  return host ? host + (port ? ':' + port : '') : '—';
}

export function outboundUsage(name, rules = [], users = []) {
  const policies = rules.filter(rule => rule.action === 'PROXY' && (rule.proxyNames || []).includes(name)).length;
  const accounts = users.filter(user => user.proxy_outbound === name).length;
  return {policies, accounts};
}

function usageLabel({policies, accounts}) {
  return [policies && plural(policies, 'policy', 'policies'),
    accounts && plural(accounts, 'account', 'accounts')].filter(Boolean).join(' · ') || '—';
}

export function healthLabel(health) {
  if (!health) return 'Not checked yet';
  return health.ok ? 'OK · ' + health.latency_ms + ' ms' : health.error || 'Failed';
}

function sameSource(a, b) {
  return !!(a && b && a.url === b.url && a.headers === b.headers);
}

class OutboundsView extends Component {
  state = {editor: null, busy: false, testingName: '', testingServer: false};
  modal = createRef();
  nameInput = createRef();
  configInput = createRef();
  generation = 0;
  loadSequence = 0;

  patch(patch) {
    this.setState(state => state.editor ? {editor: {...state.editor, ...patch}} : null);
  }

  open(name = '') {
    const saved = this.props.outbounds.find(item => item.name === name);
    const editor = {editing: saved?.name || '', name: saved?.name || '',
      config: saved ? JSON.stringify(saved.outbound, null, 2) : '', url: '', headers: '',
      savedSource: null, loadedSource: null, selected: null, servers: [], groups: [], group: '',
      serverIndex: '', status: saved?.subscription ? 'Load servers from the saved subscription, or enter a new URL.' : '',
      testStatus: '', refreshVisible: !!saved?.subscription, refresh: saved?.subscription?.refresh !== false,
      subscriptionOpen: !!saved?.subscription, loading: false, suggestedName: ''};
    const version = ++this.generation;
    this.setState({editor}, () => {
      this.modal.current?.showModal();
      (saved ? this.configInput : this.nameInput).current?.focus();
    });
    if (saved?.subscription) {
      this.props.services.savedSource(saved.name).then(source => {
        if (version !== this.generation) return;
        this.patch({savedSource: source, url: source.url, headers: source.headers});
      }).catch(error => {
        if (version === this.generation) this.patch({status: error.message});
      });
    }
  }

  closed() { ++this.generation; this.setState({editor: null, busy: false, testingServer: false}); }

  async loadServers() {
    const e = this.state.editor;
    if (!e || e.loading) return;
    const source = {url: e.url.trim(), headers: e.headers};
    const saved = e.editing && (!source.url && !source.headers || sameSource(source, e.savedSource));
    if (!source.url && !saved) { this.props.services.toast('Enter a subscription URL.', 'error'); return; }
    const version = this.generation;
    const request = ++this.loadSequence;
    const current = () => version === this.generation && request === this.loadSequence;
    this.patch({loading: true, servers: [], groups: [], group: '', serverIndex: '', status: 'Loading servers…'});
    try {
      const result = await (saved ? this.props.services.savedSubscription(e.editing)
        : this.props.services.subscription(source.url, source.headers));
      if (!current()) return;
      this.patch({servers: result.servers, groups: result.groups || [], group: '',
        serverIndex: result.active_index == null ? '' : String(result.active_index),
        loadedSource: saved ? {stored: true} : source,
        selected: saved && result.active_index != null
          ? {stored: true, server_name: result.servers[result.active_index]?.name} : null,
        status: plural(result.servers.length, 'server', 'servers') + ' loaded'
          + (result.skipped ? ' · ' + result.skipped + ' unsupported entries skipped' : '')
          + (saved && result.active_index == null ? ' · Active server unavailable in this list' : '')});
    } catch (error) {
      if (current()) this.patch({status: error.message});
    } finally {
      if (current()) this.patch({loading: false});
    }
  }

  chooseServer(value) {
    const e = this.state.editor;
    const server = value === '' ? null : e?.servers[Number(value)];
    if (!server) { this.patch({serverIndex: value, testStatus: ''}); return; }
    let name = e.name;
    let suggestedName = e.suggestedName;
    if (!e.editing && (!name.trim() || name === suggestedName)) {
      suggestedName = Array.from(server.name.trim()).slice(0, 64).join('').trim();
      if (!suggestedName) {
        const used = new Set(this.props.outbounds.map(item => item.name));
        let number = Number(value) + 1;
        while (used.has('server-' + number)) number++;
        suggestedName = 'server-' + number;
      }
      name = suggestedName;
    }
    this.patch({serverIndex: value, selected: {...e.loadedSource, selector: server.selector, server_name: server.name},
      config: JSON.stringify(server.config, null, 2), name, suggestedName,
      refreshVisible: true, refresh: e.refreshVisible ? e.refresh : true, testStatus: ''});
  }

  async testSelectedServer() {
    const e = this.state.editor;
    const server = e && e.serverIndex !== '' ? e.servers[Number(e.serverIndex)] : null;
    if (!server || this.state.testingServer) return;
    const version = this.generation;
    const stillSelected = () => version === this.generation &&
      this.state.editor?.servers[Number(this.state.editor.serverIndex)] === server;
    this.setState({testingServer: true});
    this.patch({testStatus: 'Testing…'});
    try {
      const {health} = await this.props.services.testCandidate(server.config);
      if (stillSelected()) this.patch({testStatus: health.ok
        ? server.name + ' works (' + health.latency_ms + ' ms).'
        : server.name + ' check failed: ' + (health.error || 'unknown error')});
    } catch (error) {
      if (stillSelected()) this.patch({testStatus: error.message});
    } finally {
      if (version === this.generation) this.setState({testingServer: false});
    }
  }

  async save(event) {
    event.preventDefault();
    const e = this.state.editor;
    if (!e || this.state.busy) return;
    const source = e.selected?.stored || !e.selected ? e.savedSource : e.selected;
    const fields = {url: e.url.trim(), headers: e.headers};
    if ((fields.url || fields.headers) && !sameSource(fields, source)
      || (!fields.url && !fields.headers && e.selected && !e.selected.stored)) {
      this.props.services.toast('Load servers and choose a server to save these subscription settings.', 'error');
      return;
    }
    const body = {config: e.config};
    if (e.refreshVisible) {
      const binding = e.selected || (e.editing ? {stored: true} : null);
      if (binding) body.subscription = {...binding, refresh: e.refresh};
    }
    this.setState({busy: true});
    try {
      const result = await this.props.services.saveOutbound(e.editing, e.name.trim(), body);
      this.modal.current?.close();
      const name = result.outbound?.name || e.editing;
      const saved = e.editing ? 'Outbound updated; awgm-box restarted.'
        : 'Outbound added; policies can use it now.'
          + (result.restart_required ? ' Restart Mita to choose it for accounts.' : '');
      const health = result.health;
      const message = health ? health.ok ? name + ' works (' + health.latency_ms + ' ms).'
        : name + ' check failed: ' + (health.error || 'unknown error') + '.' : '';
      this.props.services.toast(saved + ' ' + message, health && !health.ok ? 'error' : 'info');
    } catch (error) {
      this.props.services.toast(error.message || String(error), 'error');
    } finally {
      this.setState({busy: false});
    }
  }

  async test(name) {
    if (this.state.testingName) return;
    this.setState({testingName: name});
    try {
      const {health} = await this.props.services.test(name);
      this.props.services.toast(health.ok ? name + ' works (' + health.latency_ms + ' ms).'
        : name + ' check failed: ' + (health.error || 'unknown error'), health.ok ? 'info' : 'error');
    } catch (error) {
      this.props.services.toast(error.message, 'error');
    } finally {
      this.setState({testingName: ''});
    }
  }

  async remove(name) {
    if (!await this.props.services.confirm('Delete outbound ' + name + '?',
      'Routing policies and accounts can no longer use it.', 'Delete')) return;
    try {
      await this.props.services.remove(name);
      this.props.services.toast('Outbound deleted.');
    } catch (error) {
      this.props.services.toast(error.message, 'error');
    }
  }

  render({outbounds, health, rules, users, available, services}, {editor: e, busy, testingName, testingServer}) {
    const groups = e && [...new Set(e.servers.flatMap(server => server.groups))];
    const servers = e && e.servers.map((server, index) => ({server, index}))
      .filter(({server}) => !e.group || server.groups.includes(Number(e.group)));
    const edit = (key, value) => this.patch({[key]: value});
    return html`<section class="card">
      <div class="card-header">
        <div><h2>Outbounds</h2><p class="card-subtitle">Provider servers running through awgm-box. Assign them in Routing.</p></div>
        <${Button} disabled=${!available} onClick=${() => this.open()}>+ Add outbound<//>
      </div>
      <div class="table-scroll"><table class="routing-table outbound-table">
        <thead><tr><th>Name</th><th>Protocol</th><th>Server</th><th>Status</th><th>Used by</th><th><span class="sr-only">Actions</span></th></tr></thead>
        <tbody>${outbounds.length ? outbounds.map(({name, outbound, subscription}) => {
          const usage = outboundUsage(name, rules, users);
          const status = health[name];
          const used = usage.policies || usage.accounts;
          return html`<tr key=${name}>
            <td data-label="Name"><button type="button" class="link-button outbound-cell" onClick=${() => this.open(name)}>
              <span class=${'avatar avatar-tone-' + avatarTone(name)} aria-hidden="true">${String(name).slice(0, 1).toUpperCase()}</span>
              <span class="user-cell-text"><span class="user-cell-name">${name}</span><span class="device-meta">${subscription?.server_name && subscription.server_name !== name
                ? subscription.server_name + ' · ' : ''}${protocolLabel(outbound)}</span></span>
            </button></td>
            <td data-label="Protocol">${protocolLabel(outbound)}</td>
            <td data-label="Server"><code>${outboundEndpoint(outbound)}</code></td>
            <td data-label="Status"><span class="health" data-state=${!status ? '' : status.ok ? 'ok' : 'error'}
                title=${status ? 'Checked ' + services.clock.displayRelativeTime(status.checked_at) : ''}>${healthLabel(status)}</span>
              ${subscription && html`<div class="field-help">Subscription auto-refresh${subscription.error
                ? ' · ' + subscription.error : subscription.checked_at
                ? ' · ' + services.clock.displayTime(subscription.checked_at) : ''}</div>`}
            </td>
            <td data-label="Used by">${usageLabel(usage)}</td>
            <td class="row-actions">
              <${Button} variant="secondary" size="sm" disabled=${!available || !!testingName}
                onClick=${() => this.test(name)}>${testingName === name ? 'Testing…' : 'Test'}<//>
              <${Button} variant="secondary" size="sm" onClick=${() => this.open(name)}>Edit<//>
              <${Button} variant="danger" size="sm" disabled=${!!used}
                title=${used ? 'Move its policies and accounts to another outbound first' : 'Delete outbound'}
                onClick=${() => this.remove(name)}>Delete<//>
            </td>
          </tr>`;
        }) : html`<tr><td colspan="6" class="table-empty">No outbounds yet. Add a server from your provider.</td></tr>`}</tbody>
      </table></div>
      <${Modal} ref=${this.modal} id="outboundModal" className="outbound-modal"
        labelledby="outboundModalTitle" onClose=${() => this.closed()}>
        ${e && html`<${Form} className="outbound-modal-form" autocomplete="off" onSubmit=${event => this.save(event)}>
          <div class="modal-header"><div><h2 id="outboundModalTitle">${e.editing ? 'Edit outbound' : 'Add outbound'}</h2>
            <p class="card-subtitle">${e.editing || 'Import from a subscription or paste a server config.'}</p></div>
            <${Button} variant="secondary" size="sm" onClick=${() => this.modal.current?.close()}>Close<//>
          </div>
          <div class="modal-content">
            <details open=${e.subscriptionOpen} onToggle=${event => {
              if (event.currentTarget.open !== e.subscriptionOpen) edit('subscriptionOpen', event.currentTarget.open);
            }}>
              <summary>Import from subscription URL</summary>
              <div class="form-grid">
                <label class="span-2">HTTPS subscription URL<${Input} type="password" name="url" maxLength="4096"
                  autocomplete="off" value=${e.url} onInput=${event => edit('url', event.currentTarget.value)} /></label>
                <label class="span-2">Request headers (optional)<${Input} as="textarea" name="headers" rows="3" maxLength="4096"
                  spellcheck="false" value=${e.headers} onInput=${event => edit('headers', event.currentTarget.value)} /></label>
                <div class="span-2"><${Button} variant="secondary" busy=${e.loading}
                  onClick=${() => this.loadServers()}>${e.loading ? 'Loading…' : 'Load servers'}<//></div>
                ${groups.length > 0 && html`<label>Group<${Input} as="select" value=${e.group} onChange=${event => edit('group', event.currentTarget.value)}>
                  <option value="">All servers</option>${groups.map(index => html`<option value=${index}>${e.groups[index]}</option>`)}
                <//></label>`}
                ${e.loadedSource && html`<label>Server<${Input} as="select" name="server" value=${e.serverIndex}
                  onChange=${event => this.chooseServer(event.currentTarget.value)}>
                  <option value="">Choose a server</option>
                  ${servers.map(({server, index}) => html`<option value=${index}>${server.name} · ${protocolLabel(server.config)} · ${outboundEndpoint(server.config)}</option>`)}
                <//></label>`}
                ${e.loadedSource && html`<div class="span-2"><${Button} variant="secondary" size="sm"
                  disabled=${e.serverIndex === '' || testingServer} onClick=${() => this.testSelectedServer()}>Test selected server<//>
                  <span class="field-help" role="status"> ${e.testStatus}</span></div>`}
                <p class="field-help span-2" role="status">${e.status}</p>
              </div>
            </details>
            <div class="form-grid">
              <label>Name<${Input} inputRef=${this.nameInput} name="name" maxLength="128" readOnly=${!!e.editing}
                value=${e.name} onInput=${event => edit('name', event.currentTarget.value)}/>
                <span class="field-help">Up to 64 characters. Used in Routing and alerts. Cannot be renamed later.</span></label>
              <label class="span-2">Share link or sing-box JSON<${Input} as="textarea" inputRef=${this.configInput} name="config"
                rows="6" required spellcheck="false" value=${e.config}
                onInput=${event => edit('config', event.currentTarget.value)} /></label>
            </div>
            ${e.refreshVisible && html`<label class="check"><${Input} type="checkbox" name="refresh" checked=${e.refresh}
              onChange=${event => edit('refresh', event.currentTarget.checked)}/>Refresh the selected server daily</label>`}
          </div>
          <div class="modal-footer"><${Button} variant="secondary" onClick=${() => this.modal.current?.close()}>Cancel<//>
            <${Button} type="submit" busy=${busy}>Save outbound<//></div>
        <//>`}
      <//>
    </section>`;
  }
}

export class MitaOutbounds extends PreactElement {
  static properties = ['outbounds', 'health', 'rules', 'users', 'available', 'services'];
  static defaults = {outbounds: [], health: {}, rules: [], users: [], available: false,
    services: {clock: FALLBACK_CLOCK, toast: () => {}}};
  #view = createRef();

  open(name) { this.#view.current?.open(name); }

  view(props) {
    return html`<${OutboundsView} ref=${this.#view} ...${props}
      services=${{clock: FALLBACK_CLOCK, toast: () => {}, ...props.services}}/>`;
  }
}

MitaOutbounds.define('mita-outbounds');
