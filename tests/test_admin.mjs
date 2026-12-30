import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';
import {createStateLoader} from '../mita/web/assets/admin-state.mjs';

const html = fs.readFileSync(new URL('../mita/web/admin.html', import.meta.url), 'utf8');
const routerSource = fs.readFileSync(new URL('../mita/web/assets/router.mjs', import.meta.url), 'utf8');
const script = /<script>([\s\S]*?)<\/script>/.exec(html)?.[1];
assert.ok(script, 'Admin UI must expose its client-side script');

test('overview is a compact directory, while account actions are on user detail', () => {
  const directory = /panel\('usersTab'[\s\S]*?(?=panel\('userDetailTab')/.exec(routerSource)?.[0] || '';
  const detail = /panel\('userDetailTab'[\s\S]*?(?=panel\('devicesTab')/.exec(routerSource)?.[0] || '';
  const deviceDirectory = /panel\('devicesTab'[\s\S]*?(?=panel\('trafficTab')/.exec(routerSource)?.[0] || '';
  const settings = routerSource.slice(routerSource.indexOf("panel('confTab'"));
  assert.match(directory, /<mita-users id="usersView"><\/mita-users>/);
  assert.doesNotMatch(directory, /Subscription base URL|id="detailRotate"|id="detailDelete"|id="host"/);
  assert.match(detail, /id="backToUsers"/);
  assert.match(detail, /<mita-user-detail id="userDetailView"><\/mita-user-detail>/);
  assert.match(routerSource, /panel\('trafficTab'[\s\S]*?<mita-traffic id="trafficView"><\/mita-traffic>/);
  assert.match(deviceDirectory, /<mita-devices id="devicesView"><\/mita-devices>/);
  assert.match(routerSource, /<mita-routing id="routingView"><\/mita-routing>/);
  assert.match(html, /<mita-router-view id="routerView"><\/mita-router-view>/);
  assert.match(html, /<mita-sidebar class="sidebar" id="sidebarView"><\/mita-sidebar>/);
  assert.match(html, /<mita-topbar class="topbar" id="topbarView" role="banner"><\/mita-topbar>/);
  assert.match(html, /<mita-overview id="overviewView"><\/mita-overview>/);
  assert.match(settings, /<mita-settings id="settingsView"><\/mita-settings>/);
  assert.match(routerSource, /panel\('notificationsTab'[\s\S]*?<mita-notifications id="notificationsView"><\/mita-notifications>/);
  assert.match(html, /@media \(max-width: 700px\)[\s\S]*?\.user-table tr \{ display: grid/);
});

test('Outbounds and Routing use available desktop width without clipping table actions', () => {
  assert.match(html, /#outboundsTab\.settings-stack, #routingTab\.settings-stack \{ max-width: none; \}/);
  assert.match(html, /\.ob-board \{[^}]*grid-template-columns:minmax\(0,1fr\)/);
  assert.match(html, /\.ob-head \{ flex-wrap:wrap/);
  assert.match(html, /\.ob-panel textarea\.ob-list \{[^}]*overflow-wrap:anywhere/);
});

function setup(overrides = {}) {
  const values = new Map();
  function element(key) {
    if (!values.has(key)) {
      const node = {
        hidden: false, value: '', textContent: '', innerHTML: '', dataset: {},
        style: {}, onclick: null, disabled: false,
        classList: { active: false, toggle(name, value) { if (name === 'active') this.active = value; } },
        listeners: {}, addEventListener(event, callback) { this.listeners[event] = callback; },
        querySelectorAll() { return []; },
        scrollIntoView() {}, focus() {}, setAttribute() {},
      };
      values.set(key, node);
    }
    return values.get(key);
  }
  const state = { outbound_enabled: overrides.outboundEnabled, users: [{
    username: 'alice', allow_private_ip: false, allow_loopback_ip: false,
    legacy_enabled: true, device_limit: 2, subscription_url: 'https://vpn.example/sub/SECRET_TOKEN',
    devices: [{id: '0123456789abcdef', name: 'Laptop', hwid: 'sensitive-hwid',
      last_seen: '2026-10-10T13:00:00Z', os: 'Linux', os_version: '6'}],
  }, ...(overrides.extraUsers || [])], settings: {
    public_mieru_host: 'vpn.example', public_mieru_port: 8443,
    subscription_base_url: 'https://vpn.example', contact_email: '',
    log_level: 'INFO', postgres_dsn: '',
  }};
  const document = {
    title: '', hidden: false,
    addEventListener() {},
    querySelector: element,
    querySelectorAll() { return []; },
  };
  const ctx = vm.createContext({
    document, createStateLoader,
    navigator: { languages: ['en-US'], clipboard: { async writeText(v) { ctx.copied = v; } } },
    location: { href: 'http://127.0.0.1:8098/' },
    fetch: async url => ({ ok: true, json: async () =>
      String(url).includes('api/backup-status') ? {status:{enabled:false}} : state }),
    Intl, Date, URL,
    customElements: { whenDefined: async () => {} },
    alert() {}, confirm() { return true; }, addEventListener() {},
    setTimeout() { return 1; }, clearTimeout() {},
    setInterval() { return 1; }, clearInterval() {},
  });
  element('#settingsView').refreshStatuses = async () => {};
  element('#notificationsView').load = async () => {};
  element('#trafficView').refresh = async () => { ctx.trafficRefreshes = (ctx.trafficRefreshes || 0) + 1; };
  const paths = {usersTab: 'users', userDetailTab: 'users', devicesTab: 'devices', trafficTab: 'traffic',
    outboundsTab: 'outbounds', routingTab: 'routing', notificationsTab: 'notifications', confTab: 'settings'};
  element('#routerView').navigate = (tab, username) => {
    ctx.location.hash = tab === 'userDetailTab' && username ? '#/users/' + encodeURIComponent(username)
      : '#/' + (paths[tab] || 'users');
  };
  element('#routerView').resolve = (hash, users, enabled) => {
    const [slug, value] = String(hash || '').replace(/^#\/?/, '').split('/');
    if (slug === 'users' && value) {
      let username = value;
      try { username = decodeURIComponent(value); } catch (_) { /* unknown */ }
      return users.some(user => user.username === username)
        ? {tab: 'userDetailTab', username} : {tab: 'usersTab', username: null};
    }
    const tab = Object.keys(paths).find(key => key !== 'userDetailTab' && paths[key] === slug) || 'usersTab';
    return {tab: !enabled && ['outboundsTab', 'routingTab'].includes(tab) ? 'usersTab' : tab, username: null};
  };
  // The VM has no browser module loader. Supply the real state module.
  const source = script.replace("import(new URL('assets/admin-state.mjs', BASE_URL).href)", 'Promise.resolve({createStateLoader})');
  vm.runInContext(source, ctx, {filename:'admin.html'});
  return { ctx, element, state };
}

test('Notifications loads when opened and its services hit the notification endpoints', async () => {
  const {ctx, element, state} = setup();
  state.settings.outbounds = [{name: 'nl'}];
  let loads = 0;
  element('#notificationsView').load = async () => { loads++; };
  await ctx.load();
  assert.deepEqual(element('#notificationsView').outbounds, ['nl']);
  ctx.location.hash = '#/notifications';
  ctx.applyRoute();
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(element('#routerView').activeTab, 'notificationsTab');
  assert.equal(loads, 1);

  const requests = [];
  ctx.fetch = async (url, options = {}) => {
    requests.push([new URL(String(url)).pathname, options.method || 'GET', options.headers?.['Content-Type']]);
    return {ok: true, json: async () => ({})};
  };
  const {api} = element('#notificationsView').services;
  await api.telegramSettings();
  await api.saveTelegram({enabled: true});
  await api.testTelegram();
  await api.smtpSettings();
  await api.saveSmtp({enabled: false});
  await api.testSmtp();
  assert.deepEqual(requests.map(([path, method]) => [path, method]), [
    ['/api/notifications', 'GET'], ['/api/notifications', 'PUT'], ['/api/notifications/test', 'POST'],
    ['/api/notifications/smtp', 'GET'], ['/api/notifications/smtp', 'PUT'], ['/api/notifications/smtp/test', 'POST'],
  ]);
  assert.ok(requests.filter(([, method]) => method !== 'GET').every(([, , type]) => type === 'application/json'));
});
test('user directory hides tokens; profile and device table link to owner', async () => {
  const {ctx,element} = setup();
  await ctx.load();
  assert.deepEqual(element('#usersView').users.map(u => u.username), ['alice']);
  assert.equal(element('#usersView').error, '');
  assert.equal(element('#devicesView').users[0].devices[0].hwid, 'sensitive-hwid');
  assert.equal(element('#devicesView').error, '');

  ctx.openUser('alice');
  assert.equal(element('#routerView').activeTab, 'userDetailTab');
  assert.equal(element('#sidebarView').activeTab, 'userDetailTab');
  assert.equal(element('#overviewView').activeTab, 'userDetailTab');
  const view = element('#userDetailView');
  assert.equal(view.user.username, 'alice');
  assert.equal(view.canDelete, false, 'the last remaining user cannot be deleted');
  await view.services.copyText(view.user.subscription_url);
  assert.equal(ctx.copied, 'https://vpn.example/sub/SECRET_TOKEN');
  element('#routerView').listeners.back();
  assert.equal(element('#routerView').activeTab, 'usersTab');
  assert.equal(element('#overviewView').activeTab, 'usersTab');
});

test('Users view gets services that create a user and reload; device directory opens owner', async () => {
  const {ctx,element,state} = setup();
  await ctx.load();
  const view = element('#usersView');
  assert.equal(view.defaultAllowPrivate, false);
  const requests = [];
  const fetch = ctx.fetch;
  ctx.fetch = async (url, options = {}) => {
    requests.push([new URL(String(url)).pathname, options.method || 'GET']);
    if (options.method === 'POST') return {ok: true, json: async () => ({user: {username: 'carol'}, generated_password: 'PW'})};
    return fetch(url, options);
  };
  const result = await view.services.createUser({username: 'carol', password: ''});
  assert.equal(result.generated_password, 'PW');
  assert.deepEqual(requests, [['/api/users', 'POST'], ['/api/state', 'GET']]);
  assert.equal(view.users, state.users, 'the view is refreshed after creating a user');
  ctx.setTab('devicesTab');
  ctx.openUser('alice');
  assert.equal(element('#routerView').activeTab, 'userDetailTab');
  element('#routerView').listeners.back();
  assert.equal(element('#routerView').activeTab, 'devicesTab');
});

test('device directory receives clock and users from the admin state', async () => {
  const {ctx, element, state} = setup();
  await ctx.load();
  const view = element('#devicesView');
  assert.equal(view.users, state.users);
  assert.equal(view.services.clock.parseTime('2026-11-30T12:00:00Z'), Date.parse('2026-11-30T12:00:00Z'));
  assert.equal(view.services.clock.displayTime(''), '—');
});

test('Preact shell receives user counts and navigation keeps deep-linkable tab state', async () => {
  const {ctx, element, state} = setup();
  await ctx.load();
  assert.equal(element('#sidebarView').activeTab, 'usersTab');
  assert.equal(element('#sidebarView').outboundEnabled, false);
  assert.equal(element('#overviewView').users, state.users);
  assert.equal(element('#overviewView').description, 'Manage access, credentials and subscriptions.');
  assert.equal(element('#topbarView').title, 'Users');
  element('#sidebarView').listeners.navigate({detail: {tab: 'devicesTab'}});
  assert.equal(ctx.location.hash, '#/devices');
  assert.equal(element('#sidebarView').activeTab, 'devicesTab');
  assert.equal(element('#overviewView').activeTab, 'devicesTab');
});

test('routing writes a deep-linkable hash and restores it', async () => {
  const {ctx,element} = setup();
  await ctx.load();
  ctx.openUser('alice');
  assert.equal(ctx.location.hash, '#/users/alice');
  ctx.setTab('trafficTab');
  assert.equal(ctx.location.hash, '#/traffic');
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(ctx.trafficRefreshes, 1, 'opening Traffic refreshes the view');
  ctx.location.hash = '#/users/alice';
  ctx.applyRoute();
  assert.equal(element('#routerView').activeTab, 'userDetailTab');
  ctx.location.hash = '#/users/nobody';
  ctx.applyRoute();
  assert.equal(element('#routerView').activeTab, 'usersTab');
  ctx.location.hash = '#/settings';
  ctx.applyRoute();
  assert.equal(element('#routerView').activeTab, 'confTab');
  assert.equal(element('#overviewView').title, 'Settings');
  assert.equal(element('#topbarView').title, 'Settings');
});

test('user detail no longer receives outbound assignment controls', async () => {
  const {ctx, element, state} = setup({outboundEnabled: true, extraUsers: [{
    username: 'bob', allow_private_ip: false, legacy_enabled: true, device_limit: 0,
    subscription_url: 'https://vpn.example/sub/OTHER', devices: [],
  }]});
  await ctx.load();
  ctx.openUser('bob');
  const view = element('#userDetailView');
  assert.equal(view.user.username, 'bob');
  assert.equal(view.canDelete, true);
  assert.equal(view.outboundEnabled, undefined);
  assert.equal(view.proxyOutbounds, undefined);
  assert.equal(view.pendingProxyOutbounds, undefined);
  state.users = state.users.filter(u => u.username !== 'bob');
  await ctx.load();
  assert.equal(view.user, null, 'the detail view is cleared');
  assert.equal(element('#overviewView').title, 'Users', 'a deleted user returns to the directory');
});
test('device directory receives refreshed data without re-creating the view', async () => {
  const {ctx,element} = setup({extraUsers: [{
    username: 'bob', allow_private_ip: false, allow_loopback_ip: false, legacy_enabled: true, device_limit: 0,
    subscription_url: 'https://vpn.example/sub/OTHER',
    devices: [{id: 'fedcba9876543210', name: 'Phone', hwid: 'phone-hwid', last_seen: '2026-10-11T13:00:00Z', os: 'iOS', os_version: '18'}],
  }]});
  await ctx.load();
  assert.equal(element('#devicesView').users.length, 2);
  ctx.renderDeviceDirectory();
  assert.equal(element('#devicesView').users[1].devices[0].name, 'Phone');
});

test('user detail services send JSON mutations to the user endpoints', async () => {
  const {ctx, element, state} = setup();
  await ctx.load();
  ctx.openUser('alice');
  const calls = [];
  ctx.fetch = async (url, opts = {}) => {
    calls.push({url: new URL(String(url)).pathname, method: opts.method || 'GET', type: opts.headers?.['Content-Type'], body: opts.body});
    const payload = String(url).endsWith('/password') ? {user: state.users[0], generated_password: 'NEW-SECRET'} : state;
    return {ok: true, json: async () => payload};
  };
  const {api} = element('#userDetailView').services;
  await api.updateUser('alice', {device_limit: 3});
  assert.equal((await api.resetPassword('alice')).generated_password, 'NEW-SECRET');
  await api.rotateToken('alice');
  await api.removeDevice('alice', '0123456789abcdef');
  await api.deleteUser('alice');
  assert.deepEqual(calls.map(c => [c.method, c.url]), [
    ['PATCH', '/api/users/alice'], ['POST', '/api/users/alice/password'], ['POST', '/api/users/alice/rotate-token'],
    ['DELETE', '/api/users/alice/devices/0123456789abcdef'], ['DELETE', '/api/users/alice'],
  ]);
  assert.ok(calls.every(c => c.type === 'application/json'), 'mutations must carry the CSRF-safe content type');
  assert.deepEqual(JSON.parse(calls[0].body), {device_limit: 3});
});
test('users on the placeholder password reach both views', async () => {
  const {ctx,element,state} = setup();
  state.users[0].default_password = true;
  await ctx.load();
  assert.equal(element('#usersView').users[0].default_password, true);
  ctx.openUser('alice');
  assert.equal(element('#userDetailView').user.default_password, true);
  state.users[0].default_password = false;
  await ctx.load();
  assert.equal(element('#userDetailView').user.default_password, false);
});
test('routing tab shows Everything else and the generated sing-box route', async () => {
  const {ctx, element, state} = setup({outboundEnabled: true});
  state.routing_active = true;
  state.sing_box_running = true;
  state.sing_box_available = true;
  state.settings.outbounds = [{name: 'nl', port: 1081, outbound: {type: 'trojan', server: 't.example', server_port: 443}}];
  state.settings.routing_final = 'nl';
  state.sing_box_route = {final: 'direct', rules: [{inbound: ['router'], outbound: 'out-0'}]};
  await ctx.load();
  assert.equal(element('#routingView').finalTarget, 'nl');
  assert.deepEqual(JSON.parse(JSON.stringify(element('#routingView').route)), state.sing_box_route);
  assert.match(element('#singBoxStatus').textContent, /awgm-box routes all traffic with 1 outbound/);
  state.sing_box_running = false;
  await ctx.load();
  assert.equal(element('#singBoxStatus').dataset.state, 'error');
  state.routing_active = false;
  state.sing_box_route = null;
  await ctx.load();
  assert.match(element('#singBoxStatus').textContent, /Routing is off/);
  assert.equal(element('#routingView').route, null);
  assert.match(routerSource, /<mita-routing id="routingView"><\/mita-routing>/);
});


test('Geo source import preserves suffix and CIDR selectors and rejects unsupported matches', () => {
  const {ctx} = setup();
  const source = {version: 3, rules: [
    {domain_suffix: ['Example.com.', '_dmarc.example.com', 'пример.рф'], domain: ['exact.example'], domain_regex: ['.*']},
    {ip_cidr: ['198.51.100.0/24']},
  ]};
  const parsed = ctx.readGeoRuleSet(source);
  assert.deepEqual([...parsed.domains], ['example.com']);
  assert.deepEqual([...parsed.ipRanges], ['198.51.100.0/24']);
  assert.deepEqual([...parsed.skipped], ['domain', 'domain_regex', 'invalid domain suffixes']);
  assert.throws(() => ctx.readGeoRuleSet({version: 3, rules: [{domain: ['example.com']}]}), /no compatible/);
  assert.throws(() => ctx.readGeoRuleSet({version: 3, rules: [
    {domain_suffix: ['example.com'], ip_cidr: ['198.51.100.0/24']},
  ]}), /no compatible/);
});

test('GeoIP import keeps valid networks and skips what the server would reject', () => {
  const {ctx} = setup();
  const parsed = ctx.readGeoRuleSet({version: 2, rules: [{ip_cidr: [
    '1.0.1.0/24', ' 10.0.0.1/8 ', '2001:DB8::/32', '::ffff:192.0.2.0/120', '::/1',
    '0.0.0.0/0', '::/0', 'nope', '1.2.3.4', '256.1.1.1/8', '1.2.3/24', '1.2.3.4/33',
    '2001:db8::1::/64', '2001:db8:1:2:3:4:5:6:7/64', '1.2.3.4/24/1', 42,
    '192.0.2.1::/64', '01.2.3.4/24', '::ffff:192.000.2.1/120', '1.2.3.4::5/64',
  ]}]});
  assert.deepEqual([...parsed.ipRanges],
    ['1.0.1.0/24', '10.0.0.1/8', '2001:db8::/32', '::ffff:192.0.2.0/120', '::/1']);
  assert.deepEqual([...parsed.skipped], ['invalid CIDRs']);
  assert.throws(() => ctx.readGeoRuleSet({version: 2, rules: [{ip_cidr: ['0.0.0.0/0']}]}), /no compatible/);
});


test('outbounds and routing policies receive state and mutations through their Preact views', async () => {
  const {ctx, element, state} = setup({outboundEnabled: true});
  state.sing_box_available = true;
  state.sing_box_running = true;
  state.settings.outbounds = [
    {name: 'nl', port: 1081, outbound: {type: 'hysteria2', server: 'hy.example', server_port: 8443, password: 'SECRET'}},
    {name: 'de', port: 1082, outbound: {type: 'vless', server: 'v.example', server_port: 443, uuid: 'u', tls: {enabled: true, reality: {enabled: true}}}},
  ];
  state.settings.geo_snapshots = {'https://raw.githubusercontent.com/o/r/main/g.json': {domains: 120, ip_ranges: 3},
    'https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/sing/geo/geosite/youtube.json': {domains: 10, ip_ranges: 0}};
  state.settings.egress = {
    proxies: [],
    rules: [{name: 'Streaming <b>', domainNames: ['video.example', 'cdn.example'], ipRanges: ['198.51.100.0/24'], action: 'PROXY', proxyNames: ['nl'],
             geoUrls: ['https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/sing/geo/geosite/youtube.json', 'https://raw.githubusercontent.com/o/r/main/g.json']},
      {domainNames: ['ads.example'], ipRanges: [], action: 'REJECT', proxyNames: []}],
  };
  await ctx.load();
  assert.equal(element('#sidebarView').outboundEnabled, true);
  assert.match(element('#singBoxStatus').textContent, /Routing is off|routes all traffic/);
  const outbounds = element('#outboundsView');
  assert.equal(outbounds.outbounds.length, 2);
  assert.equal(outbounds.outbounds[0].name, 'nl');
  assert.equal(outbounds.rules.length, 2);
  assert.equal(outbounds.available, true);
  const routing = element('#routingView');
  assert.equal(routing.egress.rules.length, 2);
  assert.deepEqual([...routing.outbounds], ['nl', 'de']);
  assert.equal(routing.egress.rules[0].name, 'Streaming <b>');
  assert.equal(routing.snapshots['https://raw.githubusercontent.com/o/r/main/g.json'].domains, 120);
  const requests = [];
  const fetchState = ctx.fetch;
  ctx.fetch = async (url, options = {}) => {
    requests.push([new URL(String(url)).pathname, options.method || 'GET', options.body]);
    return fetchState(url, options);
  };
  const nextEgress = {proxies: [], rules: [{name: 'Work', domainNames: ['mail.example'], ipRanges: [], action: 'DIRECT', proxyNames: []}]};
  assert.equal(await routing.services.saveEgress(nextEgress, 'Policy saved.'), true);
  assert.deepEqual(JSON.parse(requests[0][2]), {egress: nextEgress});
  assert.equal(requests[0][1], 'PUT');
});

test('outbound editor shows the saved sing-box JSON and the status explains a missing binary', async () => {
  const {ctx, element, state} = setup({outboundEnabled: true});
  state.sing_box_available = false;
  state.settings.outbounds = [{name: 'nl', port: 1081, outbound: {type: 'trojan', server: 't.example', server_port: 443, password: 'p'}}];
  await ctx.load();
  assert.match(element('#singBoxStatus').textContent, /not installed/);
  assert.equal(element('#outboundsView').available, false);
  assert.deepEqual(JSON.parse(JSON.stringify(element('#outboundsView').outbounds[0].outbound)),
    {type: 'trojan', server: 't.example', server_port: 443, password: 'p'});
});

test('outbounds and routing are separate tabs; policies only pick saved outbounds', () => {
  const outboundsTab = /panel\('outboundsTab'[\s\S]*?(?=panel\('routingTab')/.exec(routerSource)?.[0] || '';
  const routingTab = /panel\('routingTab'[\s\S]*?(?=panel\('notificationsTab')/.exec(routerSource)?.[0] || '';
  assert.match(outboundsTab, /<mita-outbounds id="outboundsView"><\/mita-outbounds>/);
  assert.doesNotMatch(outboundsTab, /id="outboundEditor"|name="config"/);
  assert.match(html, /<mita-confirm id="confirmDialog"><\/mita-confirm>/);
  assert.doesNotMatch(outboundsTab, /name="host"|id="singBoxForm"/);
  assert.doesNotMatch(outboundsTab, /id="listEditor"/);
  assert.match(routingTab, /<mita-routing id="routingView"><\/mita-routing>/);
  assert.doesNotMatch(routingTab, /id="listEditor"|name="geoUrls"/);
  assert.doesNotMatch(routingTab, /<mita-outbounds|name="config"/);
});

test('outbound status shows the last check and Test refreshes it', async () => {
  const {ctx, element, state} = setup({outboundEnabled: true});
  state.sing_box_available = true;
  state.sing_box_running = true;
  state.settings.outbounds = [
    {name: 'nl', port: 1081, outbound: {type: 'hysteria2', server: 'hy.example', server_port: 443, password: 'p'}},
    {name: 'de', port: 1082, outbound: {type: 'trojan', server: 't.example', server_port: 443, password: 'p'}},
    {name: 'fi', port: 1083, outbound: {type: 'trojan', server: 'f.example', server_port: 443, password: 'p'}},
  ];
  state.outbound_health = {
    nl: {ok: true, latency_ms: 142, error: '', checked_at: '2026-11-24T20:00:00Z'},
    de: {ok: false, latency_ms: null, error: 'the outbound timed out <x>', checked_at: '2026-11-24T20:00:00Z'},
  };
  await ctx.load();
  const view = element('#outboundsView');
  assert.equal(view.health.nl.latency_ms, 142);
  assert.equal(view.health.de.error, 'the outbound timed out <x>');
  assert.equal(view.health.fi, undefined);

  let tested;
  const fetchState = ctx.fetch;
  ctx.fetch = async (url, options) => {
    if (String(url).endsWith('api/outbounds/fi/test')) {
      tested = options.method;
      return {ok: true, json: async () => ({health: {ok: true, latency_ms: 77, error: '', checked_at: '2026-11-24T20:01:00Z'}})};
    }
    return fetchState(url, options);
  };
  await view.services.test('fi');
  assert.equal(tested, 'POST');
  assert.equal(view.health.fi.latency_ms, 77);
});

test('restart bar and Geo sources reflect the server state', async () => {
  const {ctx, element, state} = setup({outboundEnabled: true});
  state.routing_active = true;
  state.sing_box_running = true;
  state.restart_pending = true;
  state.settings.geo_sources = {geosite: 'https://github.com/o/r/releases/latest/download/geosite.dat'};
  state.geo_dat = {geosite: {url: 'https://github.com/o/r/releases/latest/download/geosite.dat', downloaded_at: '2026-11-24T20:00:00Z', bytes: 3145728}};
  await ctx.load();
  assert.equal(element('#restartBarOutbounds').dataset.state, 'warn');
  assert.match(element('#restartBarOutbounds').innerHTML, /needs a restart[\s\S]*data-routing="restart-mita"/);
  assert.equal(element('#routingView').restartPending, true);
  assert.equal(element('#routingView').routingActive, true);
  state.sing_box_running = false;
  await ctx.load();
  assert.equal(element('#routingView').routingActive, false);
  assert.equal(element('#routingView').geoDat.geosite.bytes, 3145728);
  assert.deepEqual(JSON.parse(JSON.stringify(element('#routingView').geoSources)), state.settings.geo_sources);

  state.restart_pending = false;
  state.geo_dat = {};
  await ctx.load();
  assert.equal(element('#restartBarOutbounds').dataset.state, 'ok');
  assert.match(element('#restartBarOutbounds').innerHTML, /Policy changes apply instantly/);
  assert.equal(element('#routingView').restartPending, false);
  assert.deepEqual(JSON.parse(JSON.stringify(element('#routingView').geoDat)), {});

  let restarted;
  const fetchState = ctx.fetch;
  ctx.fetch = async (url, options) => {
    if (String(url).endsWith('api/mita/restart')) { restarted = options.method; return {ok: true, json: async () => ({restarted: true})}; }
    return fetchState(url, options);
  };
  assert.equal(await element('#routingView').services.restart(), true);
  assert.equal(restarted, 'POST');
  assert.match(element('#msg').textContent, /Mihomo restarted/);
});

test('Settings gets the state it renders, saves through the API and polls statuses on its tab', async () => {
  const {ctx, element, state} = setup();
  state.hysteria2 = {enabled: true, running: false, error: 'Hysteria is not answering'};
  let refreshes = 0;
  element('#settingsView').refreshStatuses = async () => { refreshes++; };
  await ctx.load();
  const view = element('#settingsView');
  assert.equal(view.settings.public_mieru_host, 'vpn.example');
  assert.equal(view.hysteria.error, 'Hysteria is not answering');
  ctx.setTab('confTab');
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(refreshes, 1);

  const requests = [];
  const fetchState = ctx.fetch;
  ctx.fetch = async (url, options = {}) => {
    requests.push([new URL(String(url)).pathname, options.method || 'GET', options.body]);
    return fetchState(url, options);
  };
  await view.services.saveSettings({log_level: 'DEBUG'});
  assert.deepEqual(requests.map(([path, method]) => [path, method]), [['/api/settings', 'PUT'], ['/api/state', 'GET']]);
  assert.deepEqual(JSON.parse(requests[0][2]), {log_level: 'DEBUG'});
});
test('outbound subscription APIs remain available to the Preact view', async () => {
  const {ctx, element} = setup({outboundEnabled: true});
  await ctx.load();
  const requests = [];
  ctx.fetch = async (url, opts = {}) => {
    requests.push([new URL(url).pathname, opts.method, JSON.parse(opts.body)]);
    return {ok: true, json: async () => ({})};
  };
  const services = element('#outboundsView').services;
  await services.subscription('https://provider.example/sub', 'User-Agent: Test');
  await services.savedSubscription('🇳🇱 Нидерланды');
  await services.savedSource('nl');
  await services.testCandidate({type: 'trojan'});
  assert.deepEqual(requests.map(([path]) => path), [
    '/api/outbound-subscription',
    '/api/outbounds/%F0%9F%87%B3%F0%9F%87%B1%20%D0%9D%D0%B8%D0%B4%D0%B5%D1%80%D0%BB%D0%B0%D0%BD%D0%B4%D1%8B/subscription',
    '/api/outbounds/nl/subscription/source', '/api/outbound-candidate/test',
  ]);
});

test('older state responses cannot overwrite a newer refresh', async () => {
  const {ctx, element, state} = setup();
  await new Promise(resolve => setImmediate(resolve));
  const pending = Promise.withResolvers();
  const fetch = ctx.fetch;
  ctx.fetch = () => pending.promise;
  const old = ctx.load();
  await new Promise(resolve => setImmediate(resolve));
  ctx.fetch = fetch;
  await ctx.load({fresh: true});
  pending.resolve({ok: true, json: async () => ({users: []})});
  await old;
  assert.equal(element('#usersView').users, state.users);
});

test('settings distinguish a committed save from a failed reload', async () => {
  const {ctx, element} = setup();
  await new Promise(resolve => setImmediate(resolve));
  ctx.fetch = async (_, options) => {
    if (options.method === 'PUT') return {ok: true, json: async () => ({})};
    throw new Error('offline');
  };
  assert.equal(await element('#settingsView').services.saveSettings({log_level: 'INFO'}), false);
  assert.equal(element('#msg').textContent, 'Saved, but reloading failed: offline');
  assert.equal(element('#msg').dataset.kind, 'error');
});

test('polls share a request and a write supersedes it for every caller', async () => {
  const calls = [];
  const applied = [];
  const load = createStateLoader(signal => {
    const pending = Promise.withResolvers();
    calls.push({signal, ...pending});
    return pending.promise;
  }, data => applied.push(data));
  const first = load();
  const second = load();
  assert.equal(calls.length, 1);
  const saved = load({fresh: true});
  assert.equal(calls.length, 2);
  assert.equal(calls[0].signal.aborted, true);
  calls[1].resolve('current');
  await Promise.all([first, second, saved]);
  calls[0].resolve('stale');
  await new Promise(resolve => setImmediate(resolve));
  assert.deepEqual(applied, ['current']);
});

test('routing verifies a lost PUT response without repeating the write', async () => {
  const {ctx, element, state} = setup();
  state.outbound_enabled = true;
  await ctx.load();
  ctx.setTimeout = fn => queueMicrotask(fn);
  let writes = 0, reads = 0;
  ctx.fetch = async (url, opts) => {
    if (opts.method === 'PUT') {
      writes++;
      throw new TypeError('Load failed');
    }
    if (++reads === 1) throw new TypeError('Load failed');
    state.settings.egress = {rules: [{proxyNames: ['nl'], action: 'PROXY'}], proxies: []};
    return {ok: true, json: async () => state};
  };
  const view = element('#routingView');
  assert.equal(await view.services.saveEgress({proxies: [], rules: [
    {action: 'PROXY', proxyNames: ['nl'], geoUrls: []}
  ]}, 'Saved'), true);
  assert.equal(writes, 1);
  assert.equal(reads, 2);
  assert.equal(view.egress.rules[0].proxyNames[0], 'nl');
  assert.equal(await view.services.saveFinal('missing'), false);
  assert.equal(writes, 2);
});
