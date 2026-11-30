// Admin shell: Preact navigation, breadcrumb, page heading and overview counters.
// Each element owns a stable region so switching tabs never remounts their views.
import {PreactElement, html} from './ui.mjs';

export const NAV_ITEMS = [
  {tab: 'usersTab', slug: 'users', label: 'Users', icon: 'users'},
  {tab: 'devicesTab', slug: 'devices', label: 'Devices', icon: 'devices'},
  {tab: 'trafficTab', slug: 'traffic', label: 'Traffic', icon: 'traffic'},
  {tab: 'outboundsTab', slug: 'outbounds', label: 'Outbounds', icon: 'outbounds', routing: true},
  {tab: 'routingTab', slug: 'routing', label: 'Routing', icon: 'routing', routing: true},
  {tab: 'notificationsTab', slug: 'notifications', label: 'Notifications', icon: 'notifications'},
  {tab: 'confTab', slug: 'settings', label: 'Settings', icon: 'settings'},
];

export function overviewStats(users = []) {
  return {users: users.length,
    devices: users.reduce((count, user) => count + (user.devices || []).length, 0),
    legacy: users.filter(user => user.legacy_enabled).length};
}

function navIcon(icon) {
  const shape = {
    users: html`<path d="M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2"/><circle cx="9" cy="7" r="4"/><path d="M22 21v-2a4 4 0 0 0-3-3.87M16 3.13a4 4 0 0 1 0 7.75"/>`,
    devices: html`<rect x="2" y="3" width="20" height="14" rx="2"/><path d="M8 21h8m-4-4v4"/>`,
    traffic: html`<path d="M3 3v18h18"/><path d="m7 16 4-5 4 3 5-7"/>`,
    outbounds: html`<rect x="3" y="4" width="18" height="6" rx="1.5"/><rect x="3" y="14" width="18" height="6" rx="1.5"/><path d="M7 7h.01M7 17h.01"/>`,
    routing: html`<circle cx="6" cy="6" r="2"/><circle cx="6" cy="18" r="2"/><circle cx="18" cy="12" r="2"/><path d="M8 6h3a3 3 0 0 1 3 3v0a3 3 0 0 0 3 3M8 18h3a3 3 0 0 0 3-3v0a3 3 0 0 1 3-3"/>`,
    notifications: html`<path d="M18 8a6 6 0 0 0-12 0c0 7-3 7-3 9h18c0-2-3-2-3-9m-8 12a2 2 0 0 0 4 0"/>`,
    settings: html`<path d="M4 7h16M4 17h16"/><circle cx="9" cy="7" r="2" fill="var(--card)"/><circle cx="15" cy="17" r="2" fill="var(--card)"/>`,
  }[icon];
  return html`<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-linecap="round"
    stroke-linejoin="round" aria-hidden="true">${shape}</svg>`;
}

export class MitaSidebar extends PreactElement {
  static properties = ['activeTab', 'outboundEnabled'];
  static defaults = {activeTab: 'usersTab', outboundEnabled: false};

  navigate(event, tab) {
    // Preserve native link behavior for opening new tabs and copying destinations.
    if (event.defaultPrevented || (event.button !== undefined && event.button !== 0)
      || event.metaKey || event.ctrlKey || event.altKey || event.shiftKey) return;
    event.preventDefault();
    this.emit('navigate', {tab});
  }

  async signOut() {
    try {
      const base = location.pathname.replace(/\/?$/, '/');
      const response = await fetch(base + 'api/logout', {method: 'POST', headers: {'Content-Type': 'application/json'},
        body: '{}', credentials: 'same-origin'});
      if (!response.ok) throw new Error('Logout failed (' + response.status + ')');
      location.assign(base);
    } catch (error) {
      globalThis.alert?.('Could not sign out: ' + error.message);
    }
  }

  view({activeTab, outboundEnabled}) {
    const selected = activeTab === 'userDetailTab' ? 'usersTab' : activeTab;
    return html`<div class="brand"><span class="brand-mark">M</span><div>Mita<small>Server management</small></div></div>
      <p class="nav-label">Workspace</p>
      <nav class="tabs" aria-label="Sections">
        ${NAV_ITEMS.map(item => html`<a key=${item.tab} class=${'tab' + (item.tab === selected ? ' active' : '')}
          href=${'#/' + item.slug} data-tab=${item.tab} hidden=${!!item.routing && !outboundEnabled}
          aria-current=${item.tab === selected ? 'page' : 'false'}
          onClick=${event => this.navigate(event, item.tab)}>${navIcon(item.icon)}${item.label}</a>`)}
      </nav>
      <div class="sidebar-footer"><div class="connection"><span class="status-dot"></span>Local admin panel</div>
        <small class="muted">Signed in as admin</small>
        <button type="button" class="sign-out" onClick=${() => this.signOut()}>Sign out</button></div>`;
  }
}

export class MitaTopbar extends PreactElement {
  static properties = ['title'];
  static defaults = {title: 'Users'};

  view({title}) {
    return html`<div class="crumb">Mita<span class="crumb-sep">/</span><strong>${title}</strong></div>
      <div class="topbar-right"><span class="status-dot"></span>Local admin panel</div>`;
  }
}

export class MitaOverview extends PreactElement {
  static properties = ['title', 'description', 'activeTab', 'users'];
  static defaults = {title: 'Users', description: 'Manage access, credentials and subscriptions.',
    activeTab: 'usersTab', users: []};

  view({title, description, activeTab, users}) {
    const stats = overviewStats(users);
    return html`<div class="page-heading"><p class="eyebrow">Server administration</p>
        <h1>${title}</h1><p class="heading-subtitle muted">${description}</p></div>
      <div class="stat-grid" aria-label="Server overview" hidden=${activeTab !== 'usersTab'}>
        <div class="stat-card"><div class="stat-label">Users</div><div class="stat-number">${stats.users}</div></div>
        <div class="stat-card"><div class="stat-label">Registered devices</div><div class="stat-number">${stats.devices}</div></div>
        <div class="stat-card"><div class="stat-label">Legacy enabled</div><div class="stat-number">${stats.legacy}</div></div>
      </div>`;
  }
}

MitaSidebar.define('mita-sidebar');
MitaTopbar.define('mita-topbar');
MitaOverview.define('mita-overview');
