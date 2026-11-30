// <mita-notifications>: Telegram and SMTP outage alerts.
//
// Properties:
//   outbounds  names of saved outbounds for Telegram's "Connect via"
//   services   {api: {telegramSettings, saveTelegram(body), testTelegram, smtpSettings, saveSmtp(body), testSmtp},
//               toast(message, kind)}
// Methods:
//   load() -> Promise   fetch the saved settings once (the panel calls it when the tab opens)
// Stored secrets never come back from the server: a blank token or password keeps the saved one.
import {Component, createRef} from './vendor/preact.mjs';
import {PreactElement, html} from './ui.mjs';

const SMTP_FIELDS = ['host', 'port', 'security', 'username', 'sender', 'recipient'];

function telegramForm(saved) {
  return {enabled: !!saved.enabled, token: '', chat_ids: (saved.chat_ids || (saved.chat_id ? [saved.chat_id] : [])).join('\n'),
    outbound: saved.outbound || ''};
}

function smtpForm(saved) {
  return {...Object.fromEntries(SMTP_FIELDS.map(key => [key, String(saved[key] ?? '')])),
    enabled: !!saved.enabled, password: ''};
}

/** One card: a form with a draft over the saved values, Save and Send test. */
class Channel extends Component {
  state = {draft: null, busy: ''};

  async run(key, task, success) {
    if (this.state.busy) return false;
    this.setState({busy: key});
    try {
      await task();
      this.props.toast(success, 'success');
      return true;
    } catch (error) {
      this.props.toast(error.message || String(error), 'error');
      return false;
    } finally {
      this.setState({busy: ''});
    }
  }

  async save(event) {
    event.preventDefault();
    const values = this.state.draft || this.props.toForm(this.props.saved);
    if (await this.run('save', () => this.props.onSave(values), this.props.savedMessage)) this.setState({draft: null});
  }

  render({saved, toForm, title, subtitle, fields, canTest, testLabel, saveLabel, onTest, testedMessage}, {draft, busy}) {
    const values = draft || toForm(saved);
    const edit = (key, value) => this.setState(state => ({draft: {...(state.draft || toForm(this.props.saved)), [key]: value}}));
    return html`<form class="card" autocomplete="off" onSubmit=${e => this.save(e)}>
      <div class="card-header"><div><h2>${title}</h2><p class="card-subtitle">${subtitle}</p></div></div>
      <div class="card-body"><div class="form-grid">${fields(values, edit)}</div></div>
      <div class="card-actions">
        <button class="btn btn-secondary" type="button" disabled=${!canTest || !!busy || !!draft}
          title=${draft ? 'Save your changes first' : ''} aria-busy=${String(busy === 'test')}
          onClick=${() => this.run('test', onTest, testedMessage)}>${testLabel}</button>
        <button class="btn" type="submit" disabled=${!!busy} aria-busy=${String(busy === 'save')}>${saveLabel}</button>
      </div>
    </form>`;
  }
}

function telegramFields(outbounds, saved) {
  return (values, edit) => {
    const choices = ['', ...outbounds];
    if (values.outbound && !choices.includes(values.outbound)) choices.push(values.outbound);
    return html`
      <label class="span-2"><span><input name="enabled" type="checkbox" checked=${values.enabled}
        onChange=${e => edit('enabled', e.currentTarget.checked)} /> Enable outage alerts</span></label>
      <label>Bot token<input name="token" type="password" autocomplete="new-password" spellcheck="false" value=${values.token}
          onInput=${e => edit('token', e.currentTarget.value)} />
        <span class="field-help">${saved.has_bot_token ? 'Token saved. Leave this field blank to keep it.'
          : 'Create a bot with @BotFather to get its token.'}</span></label>
      <label>Chat IDs<textarea name="chat_ids" rows="3" placeholder="-1001234567890\n@channel" spellcheck="false"
          value=${values.chat_ids} onInput=${e => edit('chat_ids', e.currentTarget.value)}></textarea>
        <span class="field-help">One chat ID per line. Start the bot in each private chat or grant it posting permission.</span></label>
      <label class="span-2">Connect via<select name="outbound" value=${values.outbound} onChange=${e => edit('outbound', e.currentTarget.value)}>
          ${choices.map(name => html`<option key=${name} value=${name}>${name || 'Direct'}</option>`)}
        </select>
        <span class="field-help">Choose an outbound that can reach Telegram. If it is down, delivery waits for it to recover.</span></label>`;
  };
}

function smtpFields(saved) {
  return (values, edit) => {
    const text = (name, label, attrs = {}) => html`<label>${label}<input name=${name} spellcheck="false" ...${attrs}
      value=${values[name]} onInput=${e => edit(name, e.currentTarget.value)} /></label>`;
    return html`
      <label class="span-2"><span><input name="enabled" type="checkbox" checked=${values.enabled}
        onChange=${e => edit('enabled', e.currentTarget.checked)} /> Enable email alerts</span></label>
      ${text('host', 'SMTP host', {placeholder: 'smtp.example.com'})}
      ${text('port', 'SMTP port', {type: 'number', min: 1, max: 65535, required: true})}
      <label class="span-2">Connection security<select name="security" value=${values.security}
          onChange=${e => edit('security', e.currentTarget.value)}>
        <option value="starttls">STARTTLS (usually port 587)</option>
        <option value="tls">TLS (usually port 465)</option>
      </select></label>
      ${text('username', 'Username')}
      <label>Password<input name="password" type="password" autocomplete="new-password" value=${values.password}
          onInput=${e => edit('password', e.currentTarget.value)} />
        <span class="field-help">${saved.has_password
          ? 'Password saved. Leave it blank to keep it, or clear the username to remove SMTP login.'
          : 'Leave username and password blank if your mail server does not require login.'}</span></label>
      ${text('sender', 'Sender email', {type: 'email', placeholder: 'mita@example.com'})}
      ${text('recipient', 'Recipient email', {type: 'email', placeholder: 'admin@example.com'})}`;
  };
}

class NotificationsView extends Component {
  state = {telegram: null, smtp: null, loading: false, error: ''};

  async load() {
    if (this.state.loading || (this.state.telegram && this.state.smtp)) return;
    const {api} = this.props.services;
    this.setState({loading: true, error: ''});
    try {
      const [telegram, smtp] = await Promise.all([api.telegramSettings(), api.smtpSettings()]);
      this.setState({telegram, smtp});
    } catch (error) {
      this.setState({error: error.message || String(error)});
    } finally {
      this.setState({loading: false});
    }
  }

  async saveTelegram(values) {
    const body = {enabled: values.enabled,
      chat_ids: [...new Set(values.chat_ids.split(/[\n,]+/).map(id => id.trim()).filter(Boolean))], outbound: values.outbound};
    if (values.token.trim()) body.bot_token = values.token.trim();
    this.setState({telegram: await this.props.services.api.saveTelegram(body)});
  }

  async saveSmtp(values) {
    const body = Object.fromEntries(SMTP_FIELDS.map(key => [key, values[key].trim()]));
    body.port = Number(body.port);
    body.enabled = values.enabled;
    if (values.password) body.password = values.password;
    this.setState({smtp: await this.props.services.api.saveSmtp(body)});
  }

  render({outbounds, services}, {telegram, smtp, loading, error}) {
    if (!telegram || !smtp) {
      return html`<div class="status-line" role="status" data-state=${error ? 'error' : ''}>
        ${error ? 'Unable to load notification settings: ' + error : loading ? 'Loading notification settings…' : 'Open this tab to load the settings.'}
        ${error && html` <button type="button" class="btn btn-secondary btn-sm" onClick=${() => this.load()}>Retry</button>`}
      </div>`;
    }
    const {api} = services;
    return html`
      <${Channel} saved=${telegram} toForm=${telegramForm} toast=${services.toast}
        title="Telegram" subtitle="Get alerts when an outbound goes down or recovers."
        fields=${telegramFields(outbounds, telegram)} onSave=${values => this.saveTelegram(values)}
        canTest=${telegram.has_bot_token && !!(telegram.chat_ids?.length || telegram.chat_id)} onTest=${api.testTelegram}
        testLabel="Send test to saved chats" saveLabel="Save Telegram settings"
        savedMessage="Telegram settings saved" testedMessage="Test message sent to Telegram" />
      <${Channel} saved=${smtp} toForm=${smtpForm} toast=${services.toast}
        title="Email (SMTP)" subtitle="Get alerts when an outbound goes down or recovers."
        fields=${smtpFields(smtp)} onSave=${values => this.saveSmtp(values)}
        canTest=${!!(smtp.host && smtp.sender && smtp.recipient)} onTest=${api.testSmtp}
        testLabel="Send test email" saveLabel="Save SMTP settings"
        savedMessage="SMTP settings saved" testedMessage="Test email sent" />`;
  }
}

const DEFAULT_SERVICES = {api: {}, toast: () => {}};

export class MitaNotifications extends PreactElement {
  static properties = ['outbounds', 'services'];
  static defaults = {outbounds: [], services: DEFAULT_SERVICES};
  #view = createRef();

  load() {
    return this.#view.current ? this.#view.current.load() : Promise.resolve();
  }

  view(props) {
    return html`<${NotificationsView} ref=${this.#view} ...${props} services=${{...DEFAULT_SERVICES, ...props.services}} />`;
  }
}

MitaNotifications.define('mita-notifications');
