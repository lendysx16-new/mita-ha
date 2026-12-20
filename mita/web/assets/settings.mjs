// <mita-settings>: public connection (Mieru, Hysteria 2) and server settings (logging, PostgreSQL).
//
// Properties (set by admin.html after every state reload):
//   settings   settings from /api/state
//   hysteria   Hysteria 2 status from /api/state: {enabled, running, online, error}
//   services   {saveSettings(body) -> Promise (false if saved but reload failed),
//               readLogDb() -> Promise<{status}>, readBackup() -> Promise<{status}>,
//               displayTime(value) -> string, toast(message, kind)}
// Methods:
//   refreshStatuses() -> Promise   reload the PostgreSQL logging and backup status lines
// Edits are kept as drafts per form, so state reloads while polling never overwrite them.
import {useState, useRef, useLayoutEffect, useImperativeHandle} from './vendor/hooks.mjs';
import {QueryClient, useQuery, useMutation} from './vendor/query.mjs';
import {createRef} from './vendor/preact.mjs';
import {PreactElement, html} from './ui.mjs';
import {Modal} from './modal.mjs';
import {Button, Form, Input} from './components.mjs';

const LOG_LEVELS = ['FATAL', 'ERROR', 'WARN', 'INFO', 'DEBUG', 'TRACE'];

function connectionForm(s) {
  return {
    public_mieru_host: s.public_mieru_host || '',
    public_mieru_port: String(s.public_mieru_port || 8443),
    subscription_base_url: s.subscription_base_url || '',
    contact_email: s.contact_email || '',
    hysteria2_enabled: !!s.hysteria2_enabled,
    hysteria2_host: s.hysteria2_host || '',
    hysteria2_port: String(s.hysteria2_port || 443),
    hysteria2_sni: s.hysteria2_sni || '',
  };
}

function serverForm(s) {
  return {log_level: s.log_level || 'INFO', postgres_dsn: s.postgres_dsn || '', postgres_outbound: s.postgres_outbound || ''};
}

const plural = (count, one, many) => count + ' ' + (count === 1 ? one : many);

export function hysteriaStatus(status) {
  if (!status?.enabled) return null;
  return status.running
    ? {state: 'ok', text: 'Hysteria 2 is running · ' + plural(status.online || 0, 'client', 'clients') + ' online.'}
    : {state: 'error', text: 'Subscriptions include Hysteria 2, but it is not working: ' + (status.error || 'no answer') + '.'};
}

export function logDbStatus(s, displayTime) {
  if (!s.enabled) return {state: 'off', text: 'PostgreSQL logging disabled.'};
  if (s.connected) {
    return {state: 'ok', text: 'Connected · ' + (s.rows_written || 0) + ' rows written'
      + (s.last_write ? ' · last write ' + displayTime(s.last_write) : '')};
  }
  return {state: 'error', text: 'Disconnected' + (s.last_error ? ' · ' + s.last_error : '')};
}

export function backupStatus(s, displayTime) {
  if (!s.enabled) return {state: 'off', text: 'Backups disabled — PostgreSQL is not configured.'};
  if (s.connected) {
    return {state: 'ok', text: (s.backup_count || 0) + ' backups saved · last '
      + (s.last_backup ? displayTime(s.last_backup) : 'pending') + (s.last_reason ? ' (' + s.last_reason + ')' : '')};
  }
  return {state: 'warn', text: 'Backup pending' + (s.last_error ? ' · ' + s.last_error : '') + ' · retrying automatically'};
}

function StatusLine({status, className = ''}) {
  return status && html`<div class=${'status-line ' + className} role="status" data-state=${status.state}>${status.text}</div>`;
}

function useStatus(client, key, read, format, pending, failure) {
  const {data, error, refetch} = useQuery({
    queryKey: ['settings', key], queryFn: () => read(), enabled: false, retry: false,
  }, client);
  const status = error ? {state: 'error', text: failure + error.message}
    : data ? format(data.status || {}) : {state: '', text: pending};
  return [status, refetch];
}

function SettingsView({settings, hysteria, services, refreshRef}) {
  const [client] = useState(() => new QueryClient());
  const [logDb, refreshLog] = useStatus(client, 'log', services.readLogDb,
    value => logDbStatus(value, services.displayTime), 'Checking database logging…', 'Unable to read PostgreSQL status: ');
  const [backup, refreshBackup] = useStatus(client, 'backup', services.readBackup,
    value => backupStatus(value, services.displayTime), 'Checking PostgreSQL backups…', 'Unable to read backup status: ');
  const refreshStatuses = () => Promise.all([refreshLog({cancelRefetch: false}), refreshBackup({cancelRefetch: false})]);
  useImperativeHandle(refreshRef, () => refreshStatuses, [refreshLog, refreshBackup]);

  const [editing, setEditing] = useState('');
  const [draft, setDraft] = useState(null);
  const [showDsn, setShowDsn] = useState(false);
  const connectionModal = useRef(null);
  const serverModal = useRef(null);
  const modal = form => form === 'connection' ? connectionModal : serverModal;
  useLayoutEffect(() => {
    if (editing) modal(editing).current?.showModal();
  }, [editing]);

  function open(form) {
    setDraft((form === 'connection' ? connectionForm : serverForm)(settings));
    setEditing(form);
    setShowDsn(false);
  }

  function closed() {
    setDraft(null);
    setEditing('');
    setShowDsn(false);
  }

  function edit(key, value) {
    setDraft(previous => ({...previous, [key]: value}));
  }

  // Block same-tick double submits before the mutation observer renders.
  const submitting = useRef(false);
  const {mutateAsync, isPending, reset} = useMutation({
    mutationFn: body => services.saveSettings(body), retry: false, gcTime: 0,
  }, client);
  const busy = isPending ? editing : '';
  async function save(event, form) {
    event.preventDefault();
    if (submitting.current || !draft) return;
    const values = draft;
    const body = form === 'connection' ? {
      public_mieru_host: values.public_mieru_host.trim(),
      public_mieru_port: Number(values.public_mieru_port),
      subscription_base_url: values.subscription_base_url.trim(),
      contact_email: values.contact_email.trim(),
      hysteria2_enabled: values.hysteria2_enabled,
      hysteria2_host: values.hysteria2_host.trim(),
      hysteria2_port: Number(values.hysteria2_port),
      hysteria2_sni: values.hysteria2_sni.trim(),
    } : {log_level: values.log_level, postgres_dsn: values.postgres_dsn.trim(), postgres_outbound: values.postgres_outbound};
    submitting.current = true;
    try {
      const refreshed = await mutateAsync(body);
      if (refreshed !== false) services.toast(form === 'connection' ? 'Connection settings saved' : 'Server settings saved');
      modal(form).current?.close();
      if (form === 'server') {
        await client.cancelQueries({queryKey: ['settings']});
        void refreshStatuses();
      }
    } catch (error) {
      services.toast(error.message || String(error), 'error');
    } finally {
      reset();
      submitting.current = false;
    }
  }

  const c = editing === 'connection' ? draft : connectionForm(settings);
  const s = editing === 'server' ? draft : serverForm(settings);
  const input = (values, name, attrs = {}) => html`<${Input} name=${name} spellcheck="false" ...${attrs}
    value=${values[name]} onInput=${e => edit(name, e.currentTarget.value)} />`;
  const dbChoices = ['', ...(settings.outbounds || []).map(o => o.name)];
  if (s.postgres_outbound && !dbChoices.includes(s.postgres_outbound)) dbChoices.push(s.postgres_outbound);
  return html`
    <section class="card">
      <div class="card-header"><div><h2>Public connection</h2><p class="card-subtitle">Host and subscription URL shared with clients.</p></div>
        <${Button} variant="secondary" disabled=${!!busy} onClick=${() => open('connection')}>Edit connection<//></div>
      <div class="card-body"><div class="settings-summary">
        <div><span class="field-help">Hostname</span><strong>${settings.public_mieru_host || '—'}</strong></div>
        <div><span class="field-help">TCP port</span><strong>${settings.public_mieru_port || 8443}</strong></div>
        <div><span class="field-help">Subscription base URL</span><strong>${settings.subscription_base_url || '—'}</strong></div>
        <div><span class="field-help">Hysteria 2</span><strong>${settings.hysteria2_enabled ? 'Enabled' : 'Disabled'}</strong></div>
      </div><${StatusLine} status=${hysteriaStatus(hysteria)} /></div>
    </section>
    <section class="card">
      <div class="card-header"><div><h2>Server settings</h2><p class="card-subtitle">Log verbosity, PostgreSQL log forwarding and backups.</p></div>
        <${Button} variant="secondary" disabled=${!!busy} onClick=${() => open('server')}>Edit server<//></div>
      <div class="card-body"><div class="settings-summary">
        <div><span class="field-help">Log level</span><strong>${settings.log_level || 'INFO'}</strong></div>
        <div><span class="field-help">PostgreSQL</span><strong>${settings.postgres_dsn ? 'Configured' : 'Disabled'}</strong></div>
        <div><span class="field-help">Connect via</span><strong>${settings.postgres_outbound || 'Direct'}</strong></div>
      </div>
        <${StatusLine} status=${logDb} className="muted" />
        <p class="field-help">When PostgreSQL is configured, Mita saves up to 30 compressed backups. Backups contain user passwords and tokens; protect database access.</p>
        <${StatusLine} status=${backup} className="muted" />
      </div>
    </section>
    <${Modal} modalRef=${connectionModal} id="connectionModal" className="settings-modal"
      labelledby="connectionModalTitle" onClose=${closed}>
      ${editing === 'connection' && html`<${Form} className="modal-form" onSubmit=${e => save(e, 'connection')}>
        <div class="modal-header"><div><h2 id="connectionModalTitle">Edit public connection</h2>
          <p class="card-subtitle">Host and subscription URL shared with clients.</p></div>
          <${Button} variant="secondary" size="sm" onClick=${() => connectionModal.current?.close()}>Close<//></div>
        <div class="modal-content"><div class="form-grid">
          <label>Hostname${input(c, 'public_mieru_host', {required: true, placeholder: 'vpn.example.com',
            pattern: '[^\\s\\/]+', title: 'Hostname without scheme, path or spaces'})}</label>
          <label>TCP port${input(c, 'public_mieru_port', {type: 'number', required: true, min: 1, max: 65535, inputmode: 'numeric'})}</label>
          <label class="span-2">Subscription base URL${input(c, 'subscription_base_url', {type: 'url', placeholder: 'https://vpn.example.com'})}</label>
          <label class="span-2">Contact email (optional)${input(c, 'contact_email', {type: 'email', maxLength: 254,
            placeholder: 'support@example.com', autocomplete: 'email'})}
            <span class="field-help">Shown on the public subscription page only when set. Leave blank to hide it.</span></label>
          <label class="check span-2"><${Input} name="hysteria2_enabled" type="checkbox" checked=${c.hysteria2_enabled}
            onChange=${e => edit('hysteria2_enabled', e.currentTarget.checked)} /> Add Hysteria 2 to subscriptions</label>
          <label>Hysteria 2 hostname${input(c, 'hysteria2_host', {placeholder: 'vpn.example.com'})}
            <span class="field-help">Leave blank to reuse the Mieru hostname.</span></label>
          <label>Hysteria 2 UDP port${input(c, 'hysteria2_port', {type: 'number', required: true, min: 1, max: 65535, inputmode: 'numeric'})}</label>
          <label class="span-2">Hysteria 2 TLS SNI (optional)${input(c, 'hysteria2_sni', {placeholder: 'vpn.example.com'})}
            <span class="field-help">Must match the TLS certificate. Certificate files and the Hysteria 2 Compose profile are configured on the server.</span></label>
        </div></div>
        <div class="modal-footer"><${Button} variant="secondary" onClick=${() => connectionModal.current?.close()}>Cancel<//>
          <${Button} type="submit" busy=${busy === 'connection'} disabled=${!!busy}>Save connection<//></div>
      <//>`}
    <//>
    <${Modal} modalRef=${serverModal} id="serverSettingsModal" className="settings-modal"
      labelledby="serverSettingsModalTitle" onClose=${closed}>
      ${editing === 'server' && html`<${Form} className="modal-form" onSubmit=${e => save(e, 'server')}>
        <div class="modal-header"><div><h2 id="serverSettingsModalTitle">Edit server settings</h2>
          <p class="card-subtitle">Log verbosity and PostgreSQL backups.</p></div>
          <${Button} variant="secondary" size="sm" onClick=${() => serverModal.current?.close()}>Close<//></div>
        <div class="modal-content"><div class="form-grid">
          <label>Log level<${Input} as="select" name="log_level" value=${s.log_level}
              onChange=${e => edit('log_level', e.currentTarget.value)}>
            ${LOG_LEVELS.map(level => html`<option key=${level} value=${level}>${level}</option>`)}<//></label>
          <label class="span-2">PostgreSQL connection${input(s, 'postgres_dsn', {type: showDsn ? 'text' : 'password',
            autocomplete: 'off', maxLength: 4096, placeholder: 'postgresql://user:password@host:5432/database'})}
            <span class="field-help">Leave empty to disable database logging. Logs are buffered in /data/mita.log until configured.</span></label>
          <label>Connect via<${Input} as="select" name="postgres_outbound" value=${s.postgres_outbound}
              onChange=${e => edit('postgres_outbound', e.currentTarget.value)}>
            ${dbChoices.map(name => html`<option key=${name} value=${name}>${name || 'Direct'}</option>`)}<//>
            <span class="field-help">Send backups and logs through a saved outbound. TLS to the database still checks its hostname.</span></label>
        </div><div class="actions"><${Button} variant="secondary" aria-pressed=${String(showDsn)}
          onClick=${() => setShowDsn(!showDsn)}>${showDsn ? 'Hide connection' : 'Show connection'}<//></div>
        </div>
        <div class="modal-footer"><${Button} variant="secondary" onClick=${() => serverModal.current?.close()}>Cancel<//>
          <${Button} type="submit" busy=${busy === 'server'} disabled=${!!busy}>Save server settings<//></div>
      <//>`}
    <//>`;
}

const DEFAULT_SERVICES = {
  saveSettings: () => Promise.reject(new Error('The panel is still loading.')),
  readLogDb: async () => ({status: {}}),
  readBackup: async () => ({status: {}}),
  displayTime: String,
  toast: () => {},
};

export class MitaSettings extends PreactElement {
  static properties = ['settings', 'hysteria', 'services'];
  static defaults = {settings: {}, hysteria: {enabled: false}, services: DEFAULT_SERVICES};
  #view = createRef();

  refreshStatuses() {
    return this.#view.current ? this.#view.current() : Promise.resolve();
  }

  view(props) {
    return html`<${SettingsView} refreshRef=${this.#view} ...${props} services=${{...DEFAULT_SERVICES, ...props.services}} />`;
  }
}

MitaSettings.define('mita-settings');
