import test from 'node:test';
import assert from 'node:assert/strict';
import {installDom, fire} from './dom_shim.mjs';

const document = installDom();
const {outboundUsage, protocolLabel, outboundEndpoint} = await import('../mita/web/assets/outbounds.mjs');
const tick = () => new Promise(resolve => setTimeout(resolve, 0));
const health = {ok: true, latency_ms: 21, checked_at: '2026-11-30T11:00:00Z'};
const trojan = {type: 'trojan', server: 'nl.example', server_port: 443, password: 'secret'};
const saved = {name: '🇳🇱 Нидерланды', outbound: trojan, subscription: {refresh: false}};
const clock = {displayTime: value => 'abs:' + value, displayRelativeTime: value => 'rel:' + value};

function services(overrides = {}, calls = []) {
  return {clock, toast: (...args) => calls.push(['toast', ...args]),
    confirm: async () => true,
    subscription: async (url, headers) => { calls.push(['subscription', url, headers]); return {servers: [], groups: []}; },
    savedSubscription: async name => { calls.push(['savedSubscription', name]); return {servers: [], groups: []}; },
    savedSource: async name => { calls.push(['savedSource', name]); return {url: 'https://provider.example/sub', headers: 'User-Agent: Test'}; },
    testCandidate: async config => { calls.push(['testCandidate', config]); return {health}; },
    saveOutbound: async (...args) => { calls.push(['saveOutbound', ...args]); return {outbound: {name: args[1]}, health}; },
    test: async name => { calls.push(['test', name]); return {health}; },
    remove: async name => calls.push(['remove', name]), ...overrides};
}

async function mount(options = {}) {
  const calls = [];
  const view = document.createElement('mita-outbounds');
  view.services = services(options.services, calls);
  view.outbounds = options.outbounds ?? [saved];
  view.health = options.health ?? {[saved.name]: health};
  view.rules = options.rules ?? [{action: 'PROXY', proxyNames: [saved.name]}];
  view.users = options.users ?? [{username: 'alice', proxy_outbound: saved.name}];
  view.available = options.available ?? true;
  document.body.appendChild(view);
  await tick();
  return {view, calls};
}

const button = (root, name) => root.querySelectorAll('button').find(item => item.textContent.trim() === name);

test('Tabler-style outbound cells render health and usage without leaking credentials', async () => {
  const {view} = await mount();
  assert.equal(outboundUsage(saved.name, [{action: 'PROXY', proxyNames: [saved.name]}],
    [{proxy_outbound: saved.name}]).policies, 1);
  assert.equal(protocolLabel({type: 'vless', tls: {reality: {enabled: true}}}), 'VLESS REALITY');
  assert.equal(outboundEndpoint({type: 'awg', peers: [{address: 'vpn.example', port: 443}]}), 'vpn.example:443');
  assert.match(view.innerHTML, /<table class="routing-table outbound-table">/);
  assert.match(view.innerHTML, /avatar-tone-/);
  assert.match(view.innerHTML, /nl\.example:443/);
  assert.match(view.innerHTML, /1 policy · 1 account/);
  assert.match(view.innerHTML, /OK · 21 ms/);
  assert.doesNotMatch(view.innerHTML, /secret/);
  assert.equal(button(view, 'Delete').disabled, true);
  view.available = false;
  await tick();
  assert.equal(button(view, '+ Add outbound').disabled, true);
});

test('editing opens a shared modal and saves the existing name with new config', async () => {
  const {view, calls} = await mount({outbounds: [{name: 'nl', outbound: trojan}]});
  view.open('nl');
  await tick();
  const dialog = view.querySelector('dialog');
  assert.equal(dialog.open, true);
  assert.equal(dialog.getAttribute('aria-labelledby'), 'outboundModalTitle');
  assert.equal(dialog.querySelector('input[name="name"]').value, 'nl');
  assert.match(dialog.innerHTML, /read[oO]nly/i);
  const config = dialog.querySelector('textarea[name="config"]');
  assert.equal(JSON.parse(config.value).server, 'nl.example');
  fire(config, 'input', {value: 'trojan://new-secret@other.example:443#NL'});
  await tick();
  fire(dialog.querySelector('form'), 'submit', {preventDefault() {}});
  await tick();
  await tick();
  assert.deepEqual(calls.find(call => call[0] === 'saveOutbound'),
    ['saveOutbound', 'nl', 'nl', {config: 'trojan://new-secret@other.example:443#NL'}]);
  assert.equal(dialog.open, false);
});

test('subscription import keeps Cyrillic names, filters groups and saves the selected server', async () => {
  const nodes = [
    {name: 'A <script>', selector: 'a', groups: [0], config: {...trojan, server: 'a.example'}},
    {name: '🇳🇱 Нидерланды', selector: 'b', groups: [1], config: {...trojan, server: 'b.example'}},
  ];
  const {view, calls} = await mount({outbounds: [], rules: [], users: [], services: {
    subscription: async (...args) => { calls.push(['subscription', ...args]); return {
      servers: nodes, groups: ['Europe', 'Asia'], skipped: 1,
    }; },
  }});
  view.open();
  await tick();
  const dialog = view.querySelector('dialog');
  fire(dialog.querySelector('input[name="url"]'), 'input', {value: 'https://provider.example/sub'});
  fire(dialog.querySelector('textarea[name="headers"]'), 'input', {value: 'User-Agent: Test'});
  await tick();
  fire(button(dialog, 'Load servers'), 'click');
  await tick();
  await tick();
  assert.match(dialog.textContent, /1 unsupported entries skipped/);
  assert.doesNotMatch(dialog.innerHTML, /<script>/);
  const group = dialog.querySelectorAll('select')[0];
  fire(group, 'change', {value: '1'});
  await tick();
  const server = dialog.querySelector('select[name="server"]');
  assert.match(server.textContent, /Нидерланды/);
  assert.doesNotMatch(server.textContent, /A <script>/);
  fire(server, 'change', {value: '1'});
  await tick();
  assert.equal(dialog.querySelector('input[name="name"]').value, '🇳🇱 Нидерланды');
  assert.equal(JSON.parse(dialog.querySelector('textarea[name="config"]').value).server, 'b.example');
  assert.equal(dialog.querySelector('input[name="refresh"]').checked, true);
  fire(button(dialog, 'Test selected server'), 'click');
  await tick();
  assert.match(dialog.textContent, /works \(21 ms\)/);
  fire(dialog.querySelector('form'), 'submit', {preventDefault() {}});
  await tick();
  await tick();
  const savedCall = calls.find(call => call[0] === 'saveOutbound');
  assert.equal(savedCall[2], '🇳🇱 Нидерланды');
  assert.deepEqual(savedCall[3].subscription, {url: 'https://provider.example/sub',
    headers: 'User-Agent: Test', selector: 'b', server_name: '🇳🇱 Нидерланды', refresh: true});
});

test('subscription server name is displayed separately from the outbound alias', async () => {
  const {view} = await mount({outbounds: [{...saved, name: 'Primary', subscription: {
    refresh: true, server_name: '🇳🇱 Нидерланды',
  }}]});
  assert.match(view.textContent, /Primary/);
  assert.match(view.textContent, /🇳🇱 Нидерланды · Trojan/);
});

test('reloading a saved subscription sends its original server name', async () => {
  const nodes = [{name: '🇩🇪 Германия', selector: 'hash', groups: [], config: trojan}];
  const {view, calls} = await mount({services: {
    savedSubscription: async name => { calls.push(['savedSubscription', name]); return {
      servers: nodes, groups: [], active_index: 0,
    }; },
  }});
  view.open(saved.name);
  await tick();
  await tick();
  const dialog = view.querySelector('dialog');
  fire(button(dialog, 'Load servers'), 'click');
  await tick();
  await tick();
  fire(dialog.querySelector('form'), 'submit', {preventDefault() {}});
  await tick();
  assert.deepEqual(calls.find(call => call[0] === 'saveOutbound')[3].subscription,
    {stored: true, server_name: '🇩🇪 Германия', refresh: false});
});

test('reopening a saved subscription loads its source and respects disabled auto-refresh', async () => {
  const {view, calls} = await mount();
  view.open(saved.name);
  await tick();
  await tick();
  const dialog = view.querySelector('dialog');
  assert.equal(dialog.querySelector('input[name="url"]').value, 'https://provider.example/sub');
  assert.equal(dialog.querySelector('textarea[name="headers"]').value, 'User-Agent: Test');
  assert.equal(dialog.querySelector('input[name="refresh"]').checked, false);
  fire(button(dialog, 'Load servers'), 'click');
  await tick();
  await tick();
  assert.ok(calls.some(call => call[0] === 'savedSubscription' && call[1] === saved.name));
  fire(dialog.querySelector('form'), 'submit', {preventDefault() {}});
  await tick();
  const call = calls.find(call => call[0] === 'saveOutbound');
  assert.deepEqual(call[3].subscription, {stored: true, refresh: false});
});

test('testing and deleting use injected APIs, blocked outbounds cannot be deleted', async () => {
  const {view, calls} = await mount({outbounds: [{name: 'nl', outbound: trojan}], rules: [], users: []});
  assert.equal(button(view, 'Delete').disabled, false);
  fire(button(view, 'Test'), 'click');
  await tick();
  assert.ok(calls.some(call => call[0] === 'test' && call[1] === 'nl'));
  fire(button(view, 'Delete'), 'click');
  await tick();
  assert.ok(calls.some(call => call[0] === 'remove' && call[1] === 'nl'));
});

test('backdrop closes the editor without saving', async () => {
  const {view, calls} = await mount();
  view.open(saved.name);
  await tick();
  const dialog = view.querySelector('dialog');
  fire(dialog, 'mousedown');
  fire(dialog, 'click');
  await tick();
  assert.equal(dialog.open, false);
  assert.equal(calls.some(call => call[0] === 'saveOutbound'), false);
});
