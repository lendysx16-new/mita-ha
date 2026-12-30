// <mita-outbounds>: Outbound cards and modal editor, powered by Preact.
// API operations remain on admin.html; this view owns only draft/editor state.
import {usePanelAction} from './admin-state.mjs';
import {useState, useRef, useLayoutEffect, useImperativeHandle} from './vendor/hooks.mjs';
import {createRef} from './vendor/preact.mjs';
import {FALLBACK_CLOCK, PreactElement, html} from './ui.mjs';
import {Modal} from './modal.mjs';
import {Button, Form, Input} from './components.mjs';
import {Tool} from './routing.mjs';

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

export function outboundUsage(name, rules = []) {
  const policies = rules.filter(rule => rule.action === 'PROXY' && (rule.proxyNames || []).includes(name)).length;
  return {policies};
}

function usageLabel({policies}) {
  return (policies && plural(policies, 'policy', 'policies')) || '—';
}

export function healthLabel(health) {
  if (!health) return 'Not checked yet';
  return health.ok ? 'OK · ' + health.latency_ms + ' ms' : health.error || 'Failed';
}

function sameSource(a, b) {
  return !!(a && b && a.url === b.url && a.headers === b.headers);
}

function OutboundsView({outbounds, health, rules, available, services, openRef}) {
  const {run, busy: pending} = usePanelAction(services);
  const busy = !!pending;
  const [e, setEditor] = useState(null);
  const [testingServer, setTestingServer] = useState(false);
  const [testingName, setTestingName] = useState('');
  const modal = useRef(null);
  const nameInput = useRef(null);
  const configInput = useRef(null);
  const generation = useRef(0);
  const sequence = useRef(0);
  const loadingRef = useRef(false);
  const editorRef = useRef(null);
  editorRef.current = e;
  const editing = e?.editing;
  useImperativeHandle(openRef, () => open);
  useLayoutEffect(() => {
    if (editing === undefined) return;
    modal.current?.showModal();
    (editing ? configInput : nameInput).current?.focus();
  }, [editing]);

  function patch(changes) {
    setEditor(previous => previous && {...previous, ...changes});
  }

  function edit(key, value) {
    if (key !== 'url' && key !== 'headers') return patch({[key]: value});
    sequence.current++;
    loadingRef.current = false;
    const previous = editorRef.current;
    const changingURL = key === 'url' && previous.savedSource && !previous.headersEdited;
    // Do not forward saved credentials to another subscription endpoint.
    patch({[key]: value, headersEdited: previous.headersEdited || key === 'headers',
      ...(changingURL ? {headers: value.trim() === previous.savedSource.url ? previous.savedSource.headers : ''} : {}),
      loading: false, servers: [], groups: [],
      group: '', serverIndex: '', loadedSource: null, status: '', testStatus: ''});
  }

  function readSource(name, version) {
    patch({readingSource: true, sourceError: '', status: 'Loading saved subscription…'});
    services.savedSource(name).then(source => {
      if (version !== generation.current) return;
      setEditor(previous => {
        if (!previous) return null;
        return {...previous, savedSource: source, url: source.url, headers: source.headers || '', readingSource: false,
          status: 'Load servers from the saved subscription, or edit the source.'};
      });
    }).catch(error => {
      if (version === generation.current) patch({readingSource: false, sourceError: error.message, status: ''});
    });
  }

  function restoreSource() {
    const {savedSource: source, selected, editing} = editorRef.current;
    const saved = outbounds.find(item => item.name === editing);
    sequence.current++;
    loadingRef.current = false;
    patch({url: source.url, headers: source.headers, headersEdited: false,
      ...(selected && !selected.stored && saved && {config: JSON.stringify(saved.outbound, null, 2)}),
      loading: false, loadedSource: null, selected: null, servers: [],
      group: '', groups: [], serverIndex: '', testStatus: '', status: 'Saved source restored.'});
  }

  function open(name = '') {
    const saved = outbounds.find(item => item.name === name);
    const editor = {editing: saved?.name || '', name: saved?.name || '',
      config: saved ? JSON.stringify(saved.outbound, null, 2) : '', url: '', headers: '',
      savedSource: null, loadedSource: null, selected: null, servers: [], groups: [], group: '',
      serverIndex: '', status: saved?.subscription ? 'Load servers from the saved subscription, or enter a new URL.' : '',
      testStatus: '', refreshVisible: !!saved?.subscription, refresh: saved?.subscription?.refresh !== false,
      subscriptionOpen: !!saved?.subscription, loading: false, suggestedName: ''};
    const version = ++generation.current;
    loadingRef.current = false;
    setTestingServer(false);
    setEditor(editor);
    if (saved?.subscription) readSource(saved.name, version);
  }

  function closed() {
    generation.current++;
    setEditor(null);
    setTestingServer(false);
  }

  async function loadServers() {
    const e = editorRef.current;
    if (!e || e.readingSource || e.loading || loadingRef.current) return;
    const source = {url: e.url.trim(), headers: e.headers};
    const saved = e.editing && (!source.url && !source.headers || sameSource(source, e.savedSource));
    if (!source.url && !saved) { services.toast('Enter a subscription URL.', 'error'); return; }
    const version = generation.current;
    const request = ++sequence.current;
    loadingRef.current = true;
    const isCurrent = () => version === generation.current && request === sequence.current;
    patch({loading: true, servers: [], groups: [], group: '', serverIndex: '', status: 'Loading servers…'});
    try {
      const result = await (saved ? services.savedSubscription(e.editing)
        : services.subscription(source.url, source.headers));
      if (!isCurrent()) return;
      patch({servers: result.servers, groups: result.groups || [], group: '',
        serverIndex: result.active_index == null ? '' : String(result.active_index),
        loadedSource: saved ? {stored: true} : source,
        selected: saved && result.active_index != null
          ? {stored: true, server_name: result.servers[result.active_index]?.name} : null,
        status: plural(result.servers.length, 'server', 'servers') + ' loaded'
          + (result.skipped ? ' · ' + result.skipped + ' unsupported entries skipped' : '')
          + (saved && result.active_index == null ? ' · Active server unavailable in this list' : '')});
    } catch (error) {
      if (isCurrent()) patch({status: error.message});
    } finally {
      if (isCurrent()) { loadingRef.current = false; patch({loading: false}); }
    }
  }

  function chooseServer(value) {
    const e = editorRef.current;
    const server = value === '' ? null : e?.servers[Number(value)];
    if (!server) { patch({serverIndex: value, testStatus: ''}); return; }
    let name = e.name;
    let suggestedName = e.suggestedName;
    if (!e.editing && (!name.trim() || name === suggestedName)) {
      suggestedName = Array.from(server.name.trim()).slice(0, 64).join('').trim();
      if (!suggestedName) {
        const used = new Set(outbounds.map(item => item.name));
        let number = Number(value) + 1;
        while (used.has('server-' + number)) number++;
        suggestedName = 'server-' + number;
      }
      name = suggestedName;
    }
    patch({serverIndex: value, selected: {...e.loadedSource, selector: server.selector, server_name: server.name},
      config: JSON.stringify(server.config, null, 2), name, suggestedName,
      refreshVisible: true, refresh: e.refreshVisible ? e.refresh : true, testStatus: ''});
  }

  async function testSelectedServer() {
    const e = editorRef.current;
    const server = e && e.serverIndex !== '' ? e.servers[Number(e.serverIndex)] : null;
    if (!server || testingServer) return;
    const version = generation.current;
    const stillSelected = () => version === generation.current &&
      editorRef.current?.serverIndex === e.serverIndex && editorRef.current?.servers === e.servers;
    setTestingServer(true);
    patch({testStatus: 'Testing…'});
    try {
      const {health} = await services.testCandidate(server.config);
      if (stillSelected()) patch({testStatus: health.ok
        ? server.name + ' works (' + health.latency_ms + ' ms).'
        : server.name + ' check failed: ' + (health.error || 'unknown error')});
    } catch (error) {
      if (stillSelected()) patch({testStatus: error.message});
    } finally {
      if (version === generation.current) setTestingServer(false);
    }
  }

  async function save(event) {
    event.preventDefault();
    const e = editorRef.current;
    if (!e || busy || e.readingSource || e.loading) return;
    const source = e.selected?.stored || !e.selected ? e.savedSource : e.selected;
    const fields = {url: e.url.trim(), headers: e.headers};
    if ((fields.url || fields.headers) && !sameSource(fields, source)
      || (!fields.url && !fields.headers && e.selected && !e.selected.stored)) {
      services.toast('Load servers and choose a server to save these subscription settings.', 'error');
      return;
    }
    const body = {config: e.config};
    if (e.refreshVisible) {
      const binding = e.selected || (e.editing ? {stored: true} : null);
      if (binding) body.subscription = {...binding, refresh: e.refresh};
    }
    const version = generation.current;
    const result = await run('save', () => services.saveOutbound(e.editing, e.name.trim(), body));
    if (!result || version !== generation.current) return;
    modal.current?.close();
    if (result.refreshed === false) return;
    const name = result.outbound?.name || e.editing;
    const saved = e.editing ? 'Outbound updated; awgm-box restarted.'
      : 'Outbound added; policies can use it now.'
        + (result.restart_required ? ' Restart Mihomo to choose it for accounts.' : '');
    const health = result.health;
    const message = health ? health.ok ? name + ' works (' + health.latency_ms + ' ms).'
      : name + ' check failed: ' + (health.error || 'unknown error') + '.' : '';
    services.toast(saved + ' ' + message, health && !health.ok ? 'error' : 'info');
  }

  async function test(name) {
    if (testingName) return;
    setTestingName(name);
    try {
      const {health} = await services.test(name);
      services.toast(health.ok ? name + ' works (' + health.latency_ms + ' ms).'
        : name + ' check failed: ' + (health.error || 'unknown error'), health.ok ? 'info' : 'error');
    } catch (error) {
      services.toast(error.message, 'error');
    } finally {
      setTestingName('');
    }
  }

  async function remove(name) {
    if (busy || !await services.confirm('Delete outbound ' + name + '?',
      'Routing policies and accounts can no longer use it.', 'Delete')) return;
    if (await run('remove', () => services.remove(name))) services.toast('Outbound deleted.');
  }

  const locked = !!e && (e.readingSource || !!e.sourceError);
  const groups = e && [...new Set(e.servers.flatMap(server => server.groups))];
  const servers = e && e.servers.map((server, index) => ({server, index}))
    .filter(({server}) => !e.group || server.groups.includes(Number(e.group)));

  return html`<section class="ob-board">
    <div class="ob-top">
      <div><h2>Outbounds</h2><p class="card-subtitle">Choose any server in one or more routing policies.</p></div>
      <button type="button" class="btn ob-add" disabled=${!available} onClick=${() => open()}>+ Add outbound</button>
    </div>
    ${outbounds.length ? outbounds.map(({name, outbound, subscription}) => {
      const usage = outboundUsage(name, rules);
      const status = health[name];
      return html`<article key=${name} class="ob-card">
        <div class="ob-head">
          <button type="button" class="ob-summary" onClick=${() => open(name)}>
            <span class="ob-dot" data-state=${!status ? '' : status.ok ? 'ok' : 'error'}></span>
            <strong>${name}</strong>
            <span class="badge badge-subtle ob-badge">${subscription?.server_name && subscription.server_name !== name
              ? subscription.server_name + ' · ' : ''}${protocolLabel(outbound)}</span>
            <code>${outboundEndpoint(outbound)}</code>
          </button>
          <span class="ob-health" title=${status?.checked_at ? 'Checked ' + services.clock.displayRelativeTime(status.checked_at) : ''}>
            ${testingName === name ? 'Testing…' : healthLabel(status)}</span>
          <div class="ob-tools">
            <${Tool} icon="test" label="Test" disabled=${!available || !!testingName} onClick=${() => test(name)}/>
            <${Tool} icon="edit" label="Edit" onClick=${() => open(name)}/>
            <${Tool} icon="delete" label="Delete" disabled=${busy || !!usage.policies}
              title=${usage.policies ? 'Move its policies to another outbound first' : 'Delete outbound'} onClick=${() => remove(name)}/>
          </div>
        </div>
        ${usage.policies > 0 && html`<div class="ob-links">${usageLabel(usage)}
          ${rules.map((rule, index) => rule.action === 'PROXY' && rule.proxyNames?.includes(name) &&
            html`<button type="button" class="btn btn-secondary btn-sm" key=${index} onClick=${() => services.showPolicy(index)}>${rule.name || 'Policy ' + (index + 1)} ↗</button>`)}
        </div>`}
        ${subscription && html`<div class="ob-note">Subscription auto-refresh${subscription.refresh === false ? ' off' : ' on'}
          ${subscription.error ? ' · ' + subscription.error : subscription.checked_at ? ' · ' + services.clock.displayTime(subscription.checked_at) : ''}</div>`}
      </article>`;
    }) : html`<div class="ob-card">No outbounds yet. Add a server from your provider.</div>`}
    <${Modal} modalRef=${modal} id="outboundModal" className="outbound-modal"
      labelledby="outboundModalTitle" onClose=${() => closed()}>
      ${e && html`<${Form} className="outbound-modal-form" autocomplete="off" onSubmit=${event => save(event)}>
        <div class="modal-header"><div><h2 id="outboundModalTitle">${e.editing ? 'Edit outbound' : 'Add outbound'}</h2>
          <p class="card-subtitle">${e.editing || 'Import from a subscription or paste a server config.'}</p></div>
          <${Button} variant="secondary" size="sm" onClick=${() => modal.current?.close()}>Close<//>
        </div>
        <div class="modal-content">
          <details open=${e.subscriptionOpen} onToggle=${event => {
            if (event.currentTarget.open !== e.subscriptionOpen) edit('subscriptionOpen', event.currentTarget.open);
          }}>
            <summary>Import from subscription URL</summary>
            <div class="form-grid">
              <label class="span-2">HTTPS subscription URL<${Input} type="text" inputmode="url" name="url" spellcheck="false" autocapitalize="none" autocorrect="off" maxLength="4096"
                autocomplete="off" readOnly=${locked} value=${e.url}
                onInput=${event => {
                  if (locked) { event.currentTarget.value = e.url; return; }
                  edit('url', event.currentTarget.value);
                }} /></label>
              <label class="span-2">Request headers (optional)<${Input} as="textarea" name="headers" rows="3" maxLength="4096"
                spellcheck="false" autocomplete="off" readOnly=${locked} value=${e.headers}
                onInput=${event => {
                  if (locked) { event.currentTarget.value = e.headers; return; }
                  edit('headers', event.currentTarget.value);
                }} /></label>
              ${e.sourceError && html`<div class="span-2" role="alert">Cannot display saved URL and headers: ${e.sourceError}
                <${Button} variant="secondary" onClick=${() => readSource(e.editing, generation.current)}>Retry<//></div>`}
              <div class="span-2 actions">
                ${e.savedSource && !sameSource(e, e.savedSource) && html`<${Button} variant="secondary"
                  onClick=${restoreSource}>Restore saved source<//>`}
                <${Button} variant="secondary" disabled=${e.readingSource} busy=${e.loading}
                onClick=${() => loadServers()}>${e.loading ? 'Loading…' : 'Load servers'}<//></div>
              ${groups.length > 0 && html`<label>Group<${Input} as="select" value=${e.group} onChange=${event => edit('group', event.currentTarget.value)}>
                <option value="">All servers</option>${groups.map(index => html`<option value=${index}>${e.groups[index]}</option>`)}
              <//></label>`}
              ${e.loadedSource && html`<label>Server<${Input} as="select" name="server" value=${e.serverIndex}
                onChange=${event => chooseServer(event.currentTarget.value)}>
                <option value="">Choose a server</option>
                ${servers.map(({server, index}) => html`<option value=${index}>${server.name} · ${protocolLabel(server.config)} · ${outboundEndpoint(server.config)}</option>`)}
              <//></label>`}
              ${e.loadedSource && html`<div class="span-2"><${Button} variant="secondary" size="sm"
                disabled=${e.serverIndex === '' || testingServer} onClick=${() => testSelectedServer()}>Test selected server<//>
                <span class="field-help" role="status"> ${e.testStatus}</span></div>`}
              <p class="field-help span-2" role="status">${e.status}</p>
            </div>
          </details>
          <div class="form-grid">
            <label>Name<${Input} inputRef=${nameInput} name="name" maxLength="128" readOnly=${!!e.editing}
              value=${e.name} onInput=${event => edit('name', event.currentTarget.value)}/>
              <span class="field-help">Up to 64 characters. Used in Routing and alerts. Cannot be renamed later.</span></label>
            <label class="span-2">Share link, sing-box JSON or AmneziaWG .conf<${Input} as="textarea" inputRef=${configInput} name="config"
              rows="6" required spellcheck="false" value=${e.config}
              onInput=${event => edit('config', event.currentTarget.value)} />
              <span class="field-help">AmneziaWG configs up to 3.1 are accepted as exported, including HeaderProtectionKey, RandomTrailers and DisableCookies.</span></label>
          </div>
          ${e.refreshVisible && html`<label class="check"><${Input} type="checkbox" name="refresh" checked=${e.refresh}
            onChange=${event => edit('refresh', event.currentTarget.checked)}/>Refresh the selected server daily</label>`}
        </div>
        <div class="modal-footer"><${Button} variant="secondary" onClick=${() => modal.current?.close()}>Cancel<//>
          <${Button} type="submit" disabled=${e.readingSource} busy=${busy}>Save outbound<//></div>
      <//>`}
    <//>
  </section>`;
}

export class MitaOutbounds extends PreactElement {
  static properties = ['outbounds', 'health', 'rules', 'available', 'services'];
  static defaults = {outbounds: [], health: {}, rules: [], available: false,
    services: {clock: FALLBACK_CLOCK, toast: () => {}}};
  #view = createRef();

  open(name) { this.#view.current?.(name); }

  view(props) {
    return html`<${OutboundsView} openRef=${this.#view} ...${props}
      services=${{clock: FALLBACK_CLOCK, toast: () => {}, ...props.services}}/>`;
  }
}

MitaOutbounds.define('mita-outbounds');
