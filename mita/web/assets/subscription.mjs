// Public subscription setup page. No admin credentials or APIs are used here.
import {useState, useRef} from './vendor/hooks.mjs';
import {h, render} from './vendor/preact.mjs';
import htm from './vendor/htm.mjs';

const html = htm.bind(h);
export const PLATFORMS = ['ios', 'android', 'windows', 'macos', 'linux'];
const PLATFORM_LABELS = {ios: 'iPhone / iPad', android: 'Android', windows: 'Windows', macos: 'macOS', linux: 'Linux'};
const RECOMMENDED = {windows: 'verge', macos: 'clashproxy'};
const DEFAULT_CLIENT = 'clashmi';
const LINUX_INSTALLER_URL = 'https://raw.githubusercontent.com/lendysx16-new/mita-ha/main/mita/install-linux.sh';

export function detectPlatform(data, browser = {}) {
  const ua = String(browser.userAgent || '').toLowerCase();
  const platform = String(browser.platform || '').toLowerCase();
  if (/iphone|ipad|ipod|fxios\/|crios\/|edgios\/|opios\//.test(ua)) return 'ios';
  if ((ua.includes('macintosh') || platform.startsWith('mac')) && Number(browser.maxTouchPoints || 0) > 1) return 'ios';
  if (ua.includes('android')) return 'android';
  return PLATFORMS.includes(data.platform) ? data.platform : '';
}

export const eligibleClients = data => (data.clients || []).filter(client => !data.hwid_required || client.hwid);
export const downloadsFor = (client, os) => client ? client.downloads.filter(item => item.os === os) : [];
export const supports = (client, os) => downloadsFor(client, os).length > 0;
export function preferredClient(clients, os) {
  const byId = id => clients.find(client => client.id === id);
  const recommended = byId(RECOMMENDED[os]);
  if (recommended && supports(recommended, os)) return recommended.id;
  if (byId(DEFAULT_CLIENT) && (supports(byId(DEFAULT_CLIENT), os) || !os)) return DEFAULT_CLIENT;
  return clients.find(client => supports(client, os))?.id || '';
}
export function rawSubscriptionUrl(url) {
  const parsed = new URL(url);
  parsed.searchParams.set('raw', '1');
  return parsed.toString();
}
export function importUrl(data, client) {
  if (!client?.scheme) return null;
  const params = new URLSearchParams({url: rawSubscriptionUrl(data.url), name: (data.protocols?.[0] || 'Mieru') + ' ' + data.username});
  if (client.xhwid_param) params.set('xhwid', 'true');
  return client.scheme + '://install-config?' + params.toString();
}
export function downloadUrl(data, client, item) {
  if (item.url) return item.url;
  const url = new URL(data.url);
  url.search = '';
  url.hash = '';
  url.pathname = url.pathname.replace(/\/$/, '') + '/download/' +
    encodeURIComponent(client.id) + '/' + encodeURIComponent(item.target);
  return url.toString();
}
export const terminalCommand = client =>
  'curl -fsSLo ./mita-install-linux.sh ' + LINUX_INSTALLER_URL + ' && bash ./mita-install-linux.sh ' + client.id;

async function copyText(value) {
  try {
    if (navigator.clipboard?.writeText) { await navigator.clipboard.writeText(value); return true; }
  } catch (_) { /* use the fallback */ }
  const field = document.createElement('textarea');
  field.value = value;
  field.setAttribute('readonly', '');
  field.style.position = 'fixed';
  field.style.opacity = '0';
  document.body.appendChild(field);
  try { field.select(); return document.execCommand('copy'); }
  catch (_) { return false; }
  finally { field.remove(); }
}

function DownloadIcon() {
  return html`<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"
    stroke-linejoin="round" aria-hidden="true"><path d="M12 3v12m-5-5 5 5 5-5M5 17v4h14v-4"/></svg>`;
}
function OpenIcon() {
  return html`<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"
    stroke-linejoin="round" aria-hidden="true"><path d="M7 17 17 7M8 7h9v9"/><path d="M5 5h5M5 5v14h14v-5"/></svg>`;
}
function ActionButton({href, children, secondary = false, onClick, ...rest}) {
  return href ? html`<a class=${'button ' + (secondary ? 'secondary' : 'primary')} href=${href} ...${rest} onClick=${onClick}>${children}</a>`
    : html`<button class=${'button ' + (secondary ? 'secondary' : 'primary')} type="button" onClick=${onClick} ...${rest}>${children}</button>`;
}

export function SubscriptionView({data, browser = {}, copy: writeClipboard = copyText}) {
  const clients = eligibleClients(data);
  const [{os, clientId}, setSelection] = useState(() => {
    const os = detectPlatform(data, browser);
    return {os, clientId: preferredClient(clients, os)};
  });
  const [{copyFeedback, terminalFeedback}, setFeedback] = useState({});
  const requests = useRef({});

  function select(os, clientId = preferredClient(clients, os)) {
    requests.current = {};
    setFeedback({});
    setSelection({os, clientId});
  }

  function showHint() {
    delete requests.current.copyFeedback;
    setFeedback(previous => ({...previous, copyFeedback:
      'Если приложение не открылось, сначала установите его из шага 1.'}));
  }

  async function copy(value, key, success) {
    const request = Symbol();
    requests.current[key] = request;
    let ok;
    try { ok = await writeClipboard(value); }
    catch { ok = false; }
    if (requests.current[key] !== request) return;
    setFeedback(previous => ({...previous,
      [key]: ok ? success : 'Не удалось скопировать. Выделите текст вручную.'}));
  }

  const client = clients.find(item => item.id === clientId);
  const downloads = downloadsFor(client, os);
  const link = os && supports(client, os) ? importUrl(data, client) : null;
  const command = client ? terminalCommand(client) : '';
  // Native Safari pickers still list hidden or disabled options, so unsupported apps are left out entirely.
  const preferred = preferredClient(clients, os);
  const ordered = clients.filter(item => !os || supports(item, os))
    .sort((a, b) => Number(b.id === preferred) - Number(a.id === preferred));
  return html`<main id="app">
    <div class="identity"><div class="logo" aria-hidden="true">M</div>
      <div><strong>Mita</strong><small>${data.protocols?.join(' · ') || 'Mieru'}</small></div></div>
    <h1>Настройка VPN</h1>
    <p class="intro">Профиль <strong>${data.username}</strong> · Установка в два шага</p>
    <section class="choice" aria-label="Выбор приложения">
      <div class="choice-grid">
        <label class="choice-field" for="clientSelect">Приложение
          <select id="clientSelect" value=${clientId} onChange=${e => select(os, e.currentTarget.value)}>
            ${ordered.map(item => html`<option key=${item.id} value=${item.id}>${item.name}</option>`)}
          </select>
        </label>
        <label class="choice-field" for="platformSelect">Устройство
          <select id="platformSelect" value=${os} onChange=${e => select(e.currentTarget.value)}>
            <option value="" disabled hidden>Платформа</option>
            ${PLATFORMS.map(value => html`<option key=${value} value=${value}>${PLATFORM_LABELS[value]}</option>`)}
          </select>
        </label>
      </div>
      ${data.hwid_required && html`<p class="notice" id="hwidRequiredNote">Профиль привязывается к устройству, поэтому показаны только приложения с поддержкой HWID.</p>`}
    </section>
    <div class="steps">
      <section class="step" aria-labelledby="installTitle">
        <div class="step-heading"><span class="step-num" aria-hidden="true">01</span>
          <div><h2 id="installTitle">Установить приложение</h2><p>Если установлено, переходите к шагу 2.</p></div></div>
        ${downloads.length ? html`<${ActionButton} href=${downloadUrl(data, client, downloads[0])}
          target="_blank" rel="noopener noreferrer"><${DownloadIcon}/>Установить ${client.name}<//>`
        : html`<div class="empty" id="missingInstall">${!os
          ? 'Выберите своё устройство выше, чтобы получить ссылку на установку.'
          : 'Для выбранной платформы нет подходящего приложения.'}</div>`}
        ${downloads.length > 0 && html`<div class="notice" id="installSource">${downloads[0].note}</div>`}
        ${downloads.length > 1 && html`<details class="alternatives" id="alternatives">
          <summary>Другие версии для этой платформы</summary>
          <div class="alternatives-list">${downloads.slice(1).map(item => html`<a class="alternative" key=${item.target || item.url}
            href=${downloadUrl(data, client, item)} target="_blank" rel="noopener noreferrer"><span>${item.label}</span><small>${item.note}</small></a>`)}</div>
        </details>`}
        ${os === 'linux' && downloads.some(item => item.target) && html`<details class="alternatives" id="terminalInstall">
          <summary>Установить через терминал</summary>
          <p class="terminal-note">Определит DEB, RPM или AppImage и загрузит актуальный релиз с GitHub. Нужны curl и Python 3. Скрипт можно проверить перед запуском.</p>
          <div class="terminal-box"><code id="terminalCommand">${command}</code></div>
          <${ActionButton} secondary onClick=${() => copy(command, 'terminalFeedback',
            'Команда скопирована. Перед запуском можно открыть и проверить скрипт.')}>Скопировать команду<//>
          ${terminalFeedback && html`<p class="feedback" role="status" aria-live="polite">${terminalFeedback}</p>`}
        </details>`}
      </section>
      <section class="step" id="connectStep" aria-labelledby="connectTitle" data-import=${link ? 'link' : 'manual'}>
        <div class="step-heading"><span class="step-num" aria-hidden="true">02</span>
          <div><h2 id="connectTitle">Открыть профиль</h2><p>Импортируйте подписку одним нажатием.</p></div></div>
        ${link && html`<${ActionButton} href=${link} onClick=${() => showHint()}>
          <${OpenIcon}/>Открыть в ${client.name}<//>`}
        <p class="notice">${link
          ? 'Нажмите после установки. Если приложение не открылось, скопируйте ссылку вручную.'
          : 'Скопируйте ссылку подписки в «Другие способы подключения» и добавьте её в приложении через импорт из URL.'}</p>
        ${copyFeedback && html`<p class="feedback" role="status" aria-live="polite">${copyFeedback}</p>`}
      </section>
    </div>
    <div class="details-footer"><details id="advanced"><summary>Другие способы подключения</summary>
      <div class="advanced-body">
        ${client?.hwid && html`<span class="badge" id="hwidBadge"><span class="badge-dot"></span>Поддержка отдельного HWID устройства</span>`}
        <${ActionButton} secondary onClick=${() => copy(data.url, 'copyFeedback',
          'Ссылка скопирована. Добавьте её в приложении через импорт подписки из URL.')}>Скопировать ссылку подписки<//>
        <code class="token">${data.url}</code>
        <p class="notice">Ссылка содержит секретный токен доступа. Не передавайте её посторонним.</p>
      </div></details></div>
    ${data.contact_email && html`<p class="contact-info">Связаться: <a href=${'mailto:' + data.contact_email}>${data.contact_email}</a></p>`}
    <p class="footer">Mita · Приватная подписка</p>
  </main>`;
}

export function mountSubscription(data, target, browser = navigator) {
  render(html`<${SubscriptionView} data=${data} browser=${browser} />`, target);
}

if (typeof window !== 'undefined' && window.__SUBSCRIPTION__) {
  mountSubscription(window.__SUBSCRIPTION__, document.getElementById('subscriptionRoot'));
}
