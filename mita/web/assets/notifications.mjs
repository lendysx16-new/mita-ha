// <mita-notifications>: Telegram and SMTP outage alerts.
//
// Properties:
//   outbounds  names of saved outbounds for Telegram's "Connect via"
//   services   {api: {telegramSettings, saveTelegram(body), testTelegram, smtpSettings, saveSmtp(body), testSmtp},
//               toast(message, kind)}
// Methods:
//   load() -> Promise   fetch the saved settings once (the panel calls it when the tab opens)
// Stored secrets never come back from the server: a blank token or password keeps the saved one.
import {useState, useRef, useLayoutEffect, useImperativeHandle} from './vendor/hooks.mjs';
import {QueryClient, useQuery} from './vendor/query.mjs';
import {usePanelAction} from './admin-state.mjs';
import {createRef} from './vendor/preact.mjs';
import {PreactElement, html} from './ui.mjs';
import {Modal} from './modal.mjs';
import {Button, Form, Input} from './components.mjs';

const SMTP_FIELDS = ['host', 'port', 'security', 'username', 'sender', 'recipient'];

function chatCount(saved) {
  const count = (saved.chat_ids || (saved.chat_id ? [saved.chat_id] : [])).length;
  return count + (count === 1 ? ' chat' : ' chats');
}

function telegramForm(saved) {
  return {enabled: !!saved.enabled, token: '', chat_ids: (saved.chat_ids || (saved.chat_id ? [saved.chat_id] : [])).join('\n'),
    outbound: saved.outbound || ''};
}

function smtpForm(saved) {
  return {...Object.fromEntries(SMTP_FIELDS.map(key => [key, String(saved[key] ?? '')])),
    enabled: !!saved.enabled, password: ''};
}

/** One read-only card and a modal form per notification channel. */
function Channel({saved, toForm, kind, title, subtitle, summary, fields, canTest, testLabel,
                  saveLabel, onTest, testedMessage, onSave, savedMessage, toast}) {
  const {run, busy} = usePanelAction({toast});
  const [draft, setDraft] = useState(null);
  const modal = useRef(null);
  const editing = !!draft;
  useLayoutEffect(() => {
    if (editing) modal.current?.showModal();
  }, [editing]);

  const edit = (key, value) => setDraft(previous => ({...previous, [key]: value}));
  async function save(event) {
    event.preventDefault();
    if (!draft || !await run('save', () => onSave(draft))) return;
    toast(savedMessage, 'success');
    modal.current?.close();
  }

  async function test() {
    if (await run('test', onTest)) toast(testedMessage, 'success');
  }

  const modalId = kind + 'SettingsModal';
  return html`<section class="card">
    <div class="card-header"><div><h2>${title}</h2><p class="card-subtitle">${subtitle}</p></div>
      <${Button} variant="secondary" disabled=${!!busy} onClick=${() => setDraft(toForm(saved))}>Edit settings<//></div>
    <div class="card-body"><div class="settings-summary">
      <div><span class="field-help">Status</span><strong>${saved.enabled ? 'Enabled' : 'Disabled'}</strong></div>
      <div><span class="field-help">Delivery</span><strong>${summary}</strong></div>
    </div></div>
    <div class="card-actions"><${Button} variant="secondary" disabled=${!canTest || !!busy || editing}
      busy=${busy === 'test'} onClick=${() => test()}>${testLabel}<//></div>
  </section>
  <${Modal} modalRef=${modal} id=${modalId} className="settings-modal" labelledby=${modalId + 'Title'}
    onClose=${() => setDraft(null)}>
    ${editing && html`<${Form} className="modal-form" autocomplete="off" onSubmit=${e => save(e)}>
      <div class="modal-header"><div><h2 id=${modalId + 'Title'}>Edit ${title}</h2><p class="card-subtitle">${subtitle}</p></div>
        <${Button} variant="secondary" size="sm" onClick=${() => modal.current?.close()}>Close<//></div>
      <div class="modal-content"><div class="form-grid">${fields(draft, edit)}</div></div>
      <div class="modal-footer"><${Button} variant="secondary" onClick=${() => modal.current?.close()}>Cancel<//>
        <${Button} type="submit" disabled=${!!busy} busy=${busy === 'save'}>${saveLabel}<//></div>
    <//>`}
  <//>`;
}

function telegramFields(outbounds, saved) {
  return (values, edit) => {
    const choices = ['', ...outbounds];
    if (values.outbound && !choices.includes(values.outbound)) choices.push(values.outbound);
    return html`
      <label class="span-2"><span><${Input} name="enabled" type="checkbox" checked=${values.enabled}
        onChange=${e => edit('enabled', e.currentTarget.checked)} /> Enable outage alerts</span></label>
      <label>Bot token<${Input} name="token" type="password" autocomplete="new-password" spellcheck="false" value=${values.token}
          onInput=${e => edit('token', e.currentTarget.value)} />
        <span class="field-help">${saved.has_bot_token ? 'Token saved. Leave this field blank to keep it.'
          : 'Create a bot with @BotFather to get its token.'}</span></label>
      <label>Chat IDs<${Input} as="textarea" name="chat_ids" rows="3" placeholder="-1001234567890\n@channel" spellcheck="false"
          value=${values.chat_ids} onInput=${e => edit('chat_ids', e.currentTarget.value)} />
        <span class="field-help">One chat ID per line. Start the bot in each private chat or grant it posting permission.</span></label>
      <label class="span-2">Connect via<${Input} as="select" name="outbound" value=${values.outbound} onChange=${e => edit('outbound', e.currentTarget.value)}>
          ${choices.map(name => html`<option key=${name} value=${name}>${name || 'Direct'}</option>`)}
        <//>
        <span class="field-help">Choose an outbound that can reach Telegram. If it is down, delivery waits for it to recover.</span></label>`;
  };
}

function smtpFields(saved) {
  return (values, edit) => {
    const text = (name, label, attrs = {}) => html`<label>${label}<${Input} name=${name} spellcheck="false" ...${attrs}
      value=${values[name]} onInput=${e => edit(name, e.currentTarget.value)} /></label>`;
    return html`
      <label class="span-2"><span><${Input} name="enabled" type="checkbox" checked=${values.enabled}
        onChange=${e => edit('enabled', e.currentTarget.checked)} /> Enable email alerts</span></label>
      ${text('host', 'SMTP host', {placeholder: 'smtp.example.com'})}
      ${text('port', 'SMTP port', {type: 'number', min: 1, max: 65535, required: true})}
      <label class="span-2">Connection security<${Input} as="select" name="security" value=${values.security}
          onChange=${e => edit('security', e.currentTarget.value)}>
        <option value="starttls">STARTTLS (usually port 587)</option>
        <option value="tls">TLS (usually port 465)</option>
      <//></label>
      ${text('username', 'Username')}
      <label>Password<${Input} name="password" type="password" autocomplete="new-password" value=${values.password}
          onInput=${e => edit('password', e.currentTarget.value)} />
        <span class="field-help">${saved.has_password
          ? 'Password saved. Leave it blank to keep it, or clear the username to remove SMTP login.'
          : 'Leave username and password blank if your mail server does not require login.'}</span></label>
      ${text('sender', 'Sender email', {type: 'email', placeholder: 'mita@example.com'})}
      ${text('recipient', 'Recipient email', {type: 'email', placeholder: 'admin@example.com'})}`;
  };
}

// Keep independent results so a failed provider never blocks the other editor.
function useChannelSettings(client, title, read, fields) {
  const queryKey = ['notifications', title];
  const publicFields = result => Object.fromEntries(fields.filter(key => key in result).map(key => [key, result[key]]));
  const {data, error, isFetching, refetch} = useQuery({
    queryKey, queryFn: async () => publicFields(await read()), enabled: false, retry: false,
  }, client);
  const load = () => client.getQueryData(queryKey) ? undefined : refetch({cancelRefetch: false});
  const update = result => client.setQueryData(queryKey, publicFields(result));
  const status = !data && html`<div class="status-line" role="status" data-state=${error ? 'error' : ''}>
    ${title} · ${error ? 'Unable to load notification settings: ' + error.message
      : isFetching ? 'Loading notification settings…' : 'Open this tab to load the settings.'}
    ${error && html` <${Button} variant="secondary" size="sm" onClick=${load}>Retry<//>`}
  </div>`;
  return {data, load, update, status};
}

function NotificationsView({outbounds, services, loadRef}) {
  const {api} = services;
  const [client] = useState(() => new QueryClient());
  const telegramQuery = useChannelSettings(client, 'Telegram', api.telegramSettings,
    ['enabled', 'chat_ids', 'chat_id', 'outbound', 'has_bot_token']);
  const smtpQuery = useChannelSettings(client, 'SMTP', api.smtpSettings,
    [...SMTP_FIELDS, 'enabled', 'has_password']);
  useImperativeHandle(loadRef, () => () => Promise.all([telegramQuery.load(), smtpQuery.load()]));
  const telegram = telegramQuery.data;
  const smtp = smtpQuery.data;

  async function saveTelegram(values) {
    const body = {enabled: values.enabled,
      chat_ids: [...new Set(values.chat_ids.split(/[\n,]+/).map(id => id.trim()).filter(Boolean))], outbound: values.outbound};
    if (values.token.trim()) body.bot_token = values.token.trim();
    telegramQuery.update(await api.saveTelegram(body));
  }

  async function saveSmtp(values) {
    const body = Object.fromEntries(SMTP_FIELDS.map(key => [key, values[key].trim()]));
    body.port = Number(body.port);
    body.enabled = values.enabled;
    if (values.password) body.password = values.password;
    smtpQuery.update(await api.saveSmtp(body));
  }

  return html`
    ${telegram ? html`<${Channel} key="telegram" kind="telegram" saved=${telegram} toForm=${telegramForm} toast=${services.toast}
      title="Telegram" subtitle="Get alerts when an outbound goes down or recovers."
      summary=${chatCount(telegram) + ' · via ' + (telegram.outbound || 'Direct')}
      fields=${telegramFields(outbounds, telegram)} onSave=${saveTelegram}
      canTest=${telegram.has_bot_token && !!(telegram.chat_ids?.length || telegram.chat_id)} onTest=${api.testTelegram}
      testLabel="Send test to saved chats" saveLabel="Save Telegram settings"
      savedMessage="Telegram settings saved" testedMessage="Test message sent to Telegram" />` : telegramQuery.status}
    ${smtp ? html`<${Channel} key="smtp" kind="smtp" saved=${smtp} toForm=${smtpForm} toast=${services.toast}
      title="Email (SMTP)" subtitle="Get alerts when an outbound goes down or recovers."
      summary=${smtp.recipient || smtp.host || 'Not configured'}
      fields=${smtpFields(smtp)} onSave=${saveSmtp}
      canTest=${!!(smtp.host && smtp.sender && smtp.recipient)} onTest=${api.testSmtp}
      testLabel="Send test email" saveLabel="Save SMTP settings"
      savedMessage="SMTP settings saved" testedMessage="Test email sent" />` : smtpQuery.status}`;
}

const DEFAULT_SERVICES = {api: {}, toast: () => {}};

export class MitaNotifications extends PreactElement {
  static properties = ['outbounds', 'services'];
  static defaults = {outbounds: [], services: DEFAULT_SERVICES};
  #view = createRef();

  load() {
    return this.#view.current ? this.#view.current() : Promise.resolve();
  }

  view(props) {
    return html`<${NotificationsView} loadRef=${this.#view} ...${props} services=${{...DEFAULT_SERVICES, ...props.services}} />`;
  }
}

MitaNotifications.define('mita-notifications');
