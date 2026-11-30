// Hash router + RouterView for the Preact admin panel. All views remain mounted
// while only the active panel is displayed, preserving searches, drafts and modals.
import {html, PreactElement} from './ui.mjs';
import {Button} from './components.mjs';

const ROUTES = {usersTab: 'users', userDetailTab: 'users', devicesTab: 'devices',
  trafficTab: 'traffic', outboundsTab: 'outbounds', routingTab: 'routing',
  notificationsTab: 'notifications', confTab: 'settings'};
const RESTRICTED = new Set(['outboundsTab', 'routingTab']);

export function hashFor(tab, username = '') {
  return tab === 'userDetailTab' && username ? '#/users/' + encodeURIComponent(username)
    : '#/' + (ROUTES[tab] || 'users');
}

export function resolveHash(hash, users = [], outboundEnabled = false) {
  const [slug, rawUsername] = String(hash || '').replace(/^#\/?/, '').split('/');
  if (slug === 'users' && rawUsername) {
    let username = rawUsername;
    try { username = decodeURIComponent(rawUsername); } catch (_) { /* unknown user => directory */ }
    if (users.some(user => user.username === username)) return {tab: 'userDetailTab', username};
    return {tab: 'usersTab', username: null};
  }
  const tab = Object.keys(ROUTES).find(key => key !== 'userDetailTab' && ROUTES[key] === slug) || 'usersTab';
  return {tab: RESTRICTED.has(tab) && !outboundEnabled ? 'usersTab' : tab, username: null};
}

export function RouterView({activeTab, onBack}) {
  const panel = (tab, label, content, extra = '') => html`<div id=${tab}
    key=${tab} class=${'tab-panel ' + (extra ? extra + ' ' : '') + (tab === activeTab ? 'active' : '')}
    aria-label=${label}>${content}</div>`;
  return html`${panel('usersTab', 'Users', html`<mita-users id="usersView"></mita-users>`)}
    ${panel('userDetailTab', 'User details', html`<div class="detail-navigation">
      <${Button} id="backToUsers" variant="secondary" onClick=${onBack}>← Back<//></div>
      <mita-user-detail id="userDetailView"></mita-user-detail>`)}
    ${panel('devicesTab', 'Devices', html`<mita-devices id="devicesView"></mita-devices>`)}
    ${panel('trafficTab', 'Traffic', html`<mita-traffic id="trafficView"></mita-traffic>`)}
    ${panel('outboundsTab', 'Outbounds', html`<div class="status-line restart-bar" id="restartBarOutbounds" role="status"></div>
      <div id="singBoxStatus" class="status-line" role="status">Checking awgm-box…</div>
      <mita-outbounds id="outboundsView"></mita-outbounds>`, 'settings-stack')}
    ${panel('routingTab', 'Routing', html`<mita-routing id="routingView"></mita-routing>`, 'settings-stack')}
    ${panel('notificationsTab', 'Notifications', html`<mita-notifications id="notificationsView"></mita-notifications>`, 'settings-stack')}
    ${panel('confTab', 'Settings', html`<mita-settings id="settingsView"></mita-settings>`, 'settings-stack')}`;
}

export class MitaRouterView extends PreactElement {
  static properties = ['activeTab'];
  static defaults = {activeTab: 'usersTab'};
  onHashChange = () => this.emit('route-change', {hash:globalThis.location?.hash || ''});

  connectedCallback() {
    super.connectedCallback();
    globalThis.addEventListener?.('hashchange', this.onHashChange);
  }

  disconnectedCallback() {
    globalThis.removeEventListener?.('hashchange', this.onHashChange);
    super.disconnectedCallback();
  }

  resolve(hash, users, outboundEnabled) { return resolveHash(hash, users, outboundEnabled); }

  navigate(tab, username) {
    const hash = hashFor(tab, username);
    if (globalThis.location && globalThis.location.hash !== hash) globalThis.location.hash = hash;
  }

  view({activeTab}) { return html`<${RouterView} activeTab=${activeTab}
    onBack=${() => this.emit('back')} />`; }
}

MitaRouterView.define('mita-router-view');
