import test from 'node:test';
import assert from 'node:assert/strict';
import {installDom, fire} from './dom_shim.mjs';

const document = installDom();
const {options} = await import('../mita/web/assets/vendor/preact.mjs');
options.requestAnimationFrame = queueMicrotask;
const {dropIndex, buildPolicy, geoLabel, policySummary, uniqueLines} = await import('../mita/web/assets/routing.mjs');
const tick = () => new Promise(resolve => setTimeout(resolve, 0));

const geoUrl = 'https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/sing/geo/geosite/youtube.json';
const rule = {name: 'Видео <b>', domainNames: ['video.example', 'cdn.example'], ipRanges: ['198.51.100.0/24'],
  action: 'PROXY', proxyNames: ['🇳🇱 Нидерланды'], geoUrls: [geoUrl]};
const clock = {displayRelativeTime: () => 'just now'};

function services(calls, overrides = {}) {
  return {clock, toast: (...args) => calls.push(['toast', ...args]), confirm: async (...args) => {
    calls.push(['confirm', ...args]); return true;
  }, readGeoRuleSet: value => {
    calls.push(['parse', value]);
    return {domains: value.rules.flatMap(item => item.domain_suffix || []), ipRanges: ['198.51.100.0/24'], skipped: ['domain']};
  }, saveEgress: async (...args) => { calls.push(['egress', ...args]); return true; },
  saveFinal: async value => { calls.push(['final', value]); return true; },
  saveGeoSources: async value => { calls.push(['geo', value]); return true; },
  restart: async () => { calls.push(['restart']); return true; }, ...overrides};
}

async function mount(overrides = {}) {
  const calls = [];
  const view = document.createElement('mita-routing');
  view.egress = overrides.egress || {proxies: [], rules: [rule, {name: '', domainNames: ['ads.example'],
    ipRanges: [], action: 'REJECT', proxyNames: []}]};
  view.outbounds = overrides.outbounds || ['🇳🇱 Нидерланды', 'Германия'];
  view.snapshots = {[geoUrl]: {domains: 10, ip_ranges: 0}};
  view.geoSources = overrides.geoSources || {};
  view.geoDat = overrides.geoDat || {};
  view.finalTarget = '🇳🇱 Нидерланды';
  view.route = {final: 'direct', rules: [{outbound: 'out-0'}]};
  view.restartPending = overrides.restartPending ?? false;
  view.services = services(calls, overrides.services);
  document.body.appendChild(view);
  await tick();
  return {view, calls};
}

const button = (root, label) => root.querySelectorAll('button').find(item => item.textContent.trim() === label);
const policyDialog = view => view.querySelectorAll('dialog')[2];
const geoDialog = view => view.querySelectorAll('dialog')[1];
const finalDialog = view => view.querySelectorAll('dialog')[0];

test('policy helpers preserve names, labels, deduplication and no-proxy policies', () => {
  assert.equal(geoLabel(geoUrl), 'geosite:youtube');
  assert.deepEqual(uniqueLines('a\na\n b \n'), ['a', 'b']);
  assert.deepEqual(policySummary(rule, {[geoUrl]: {domains: 10}}), {
    counts: '2 domains · 1 network · geosite:youtube (10 entries)',
    preview: 'video.example, cdn.example, 198.51.100.0/24',
  });
  const existing = {proxies: ['unchanged'], rules: [rule]};
  const edit = {index: -1, name: ' New ', target: 'proxy:Германия', domains: 'a.example\na.example\nb.example',
    ipRanges: '', geoUrls: 'geosite:telegram\ngeoip:telegram'};
  const next = buildPolicy(edit, existing);
  assert.equal(existing.rules.length, 1, 'buildPolicy must not mutate original settings');
  assert.deepEqual(next.rules[1], {name: 'New', action: 'PROXY', proxyNames: ['Германия'],
    domainNames: ['a.example', 'b.example'], ipRanges: [], geoUrls: ['geosite:telegram', 'geoip:telegram']});
  assert.equal(buildPolicy({...edit, target: 'DIRECT', domains: '', geoUrls: 'geosite:telegram'}, existing).rules[1].action, 'DIRECT');
  assert.throws(() => buildPolicy({...edit, domains: '', geoUrls: ''}, existing), /Add a domain/);
});

test('Routing board escapes policy names and renders generated route, status, and target', async () => {
  const {view} = await mount({restartPending: true});
  assert.equal(view.querySelectorAll('textarea.ob-list').length, 2);
  assert.match(view.innerHTML, /Видео &lt;b&gt;/);
  assert.doesNotMatch(view.innerHTML, /Видео <b>/);
  assert.match(view.innerHTML, /2 domains · 1 network · geosite:youtube \(10 entries\)/);
  assert.match(view.textContent, /Unnamed policy/);
  assert.match(view.textContent, /Block/);
  assert.match(view.textContent, /needs a restart/);
  assert.match(view.textContent, /"outbound": "out-0"/);
  assert.match(view.textContent, /Everything else[\s\S]*🇳🇱 Нидерланды/);
  assert.equal(view.querySelector('select[name="target"]'), null, 'fallback editing stays in a modal');
  assert.equal(view.querySelectorAll('button[aria-label="Move up"]')[0].disabled, true);
  assert.equal(view.querySelectorAll('button[aria-label="Move down"]')[1].disabled, true);
});

test('adding a policy uses the common modal and submits deduplicated form values', async () => {
  const {view, calls} = await mount();
  fire(button(view, '+ Add policy'), 'click');
  await tick();
  const dialog = policyDialog(view);
  assert.equal(dialog.open, true);
  assert.equal(dialog.getAttribute('aria-labelledby'), 'routingModalTitle');
  fire(dialog.querySelector('input[name="name"]'), 'input', {value: ' Работа '});
  fire(dialog.querySelector('select[name="target"]'), 'change', {value: 'proxy:Германия'});
  fire(dialog.querySelector('textarea[name="domains"]'), 'input', {value: 'corp.example\n corp.example\nmail.example'});
  fire(dialog.querySelector('textarea[name="geoUrls"]'), 'input', {value: 'geosite:telegram'});
  await tick();
  fire(dialog.querySelector('form'), 'submit');
  await tick();
  await tick();
  const saved = calls.find(call => call[0] === 'egress');
  assert.equal(saved[2], 'Policy saved.');
  assert.deepEqual(saved[1].rules[2], {name: 'Работа', domainNames: ['corp.example', 'mail.example'],
    ipRanges: [], geoUrls: ['geosite:telegram'], action: 'PROXY', proxyNames: ['Германия']});
  assert.equal(dialog.open, false);
});

test('editing a policy restores category labels and saves in place', async () => {
  const {view, calls} = await mount();
  fire(button(view, 'Edit'), 'click');
  await tick();
  const dialog = policyDialog(view);
  assert.equal(dialog.querySelector('input[name="name"]').value, 'Видео <b>');
  assert.equal(dialog.querySelector('textarea[name="geoUrls"]').value, 'geosite:youtube');
  assert.equal(dialog.querySelector('select[name="target"]').value, 'proxy:🇳🇱 Нидерланды');
  fire(dialog.querySelector('select[name="target"]'), 'change', {value: 'REJECT'});
  await tick();
  fire(dialog.querySelector('form'), 'submit');
  await tick();
  assert.equal(calls.find(call => call[0] === 'egress')[1].rules[0].action, 'REJECT');
  assert.equal(calls.find(call => call[0] === 'egress')[1].rules.length, 2);
});

test('Geo import deduplicates compatible rules and reports skipped selectors', async () => {
  const {view, calls} = await mount();
  fire(button(view, '+ Add policy'), 'click');
  await tick();
  const dialog = policyDialog(view);
  const input = dialog.querySelector('input[name="geoFiles"]');
  fire(input, 'change', {files: [{size: 100, text: async () => JSON.stringify({version: 3,
    rules: [{domain_suffix: ['a.example', 'a.example']}]})}]});
  await tick();
  await tick();
  assert.equal(dialog.querySelector('textarea[name="domains"]').value, 'a.example');
  assert.equal(dialog.querySelector('textarea[name="ipRanges"]').value, '198.51.100.0/24');
  assert.match(dialog.textContent, /Skipped: domain/);
  assert.ok(calls.some(call => call[0] === 'parse'));
  fire(input, 'change', {files: [{size: 4 * 1024 * 1024 + 1}]});
  await tick();
  assert.match(calls.at(-1).join(' '), /at most 4 MiB/);
});

test('delete confirmation, moving, and cancellation preserve policy order', async () => {
  const {view, calls} = await mount();
  fire(button(view, 'Delete'), 'click');
  await tick();
  assert.match(calls.find(call => call[0] === 'confirm')[1], /Видео <b>/);
  assert.equal(calls.find(call => call[0] === 'egress')[1].rules.length, 1);
  calls.length = 0;
  fire(view.querySelectorAll('button[aria-label="Move down"]')[0], 'click');
  await tick();
  assert.equal(calls.find(call => call[0] === 'egress')[1].rules[0].action, 'REJECT');
  calls.length = 0;
  view.services = services(calls, {confirm: async () => false});
  await tick();
  fire(button(view, 'Delete'), 'click');
  await tick();
  assert.equal(calls.some(call => call[0] === 'egress'), false);
});

test('Geo source drafts survive polling and save trimmed URLs with current status', async () => {
  const url = 'https://github.com/owner/r/releases/latest/download/geosite.dat';
  const {view, calls} = await mount({geoSources: {geosite: url}, geoDat: {
    geosite: {url, downloaded_at: '2026-11-30T10:00:00Z', bytes: 3145728},
  }});
  assert.match(view.textContent, /Downloaded just now · 3\.0 MiB/);
  assert.match(view.textContent, /Using MetaCubeX geoip categories/);
  assert.equal(view.querySelector('input[name="geosite"]'), null);
  fire(button(view, 'Edit Geo sources'), 'click');
  await tick();
  assert.equal(geoDialog(view).open, true);
  const geo = view.querySelector('input[name="geosite"]');
  fire(geo, 'input', {value: ' https://github.com/new/r/releases/latest/download/geosite.dat '});
  await tick();
  view.geoDat = {};
  await tick();
  assert.match(view.querySelector('input[name="geosite"]').value, /^ https:\/\/github/);
  const form = view.querySelectorAll('form').find(form => form.querySelector('input[name="geosite"]'));
  fire(form, 'submit');
  await tick();
  assert.deepEqual(calls.find(call => call[0] === 'geo')[1], {
    geosite: 'https://github.com/new/r/releases/latest/download/geosite.dat', geoip: '',
  });
  assert.equal(geoDialog(view).open, false);
});

test('final target, restart, and backdrop close use injected services', async () => {
  const {view, calls} = await mount();
  assert.equal(view.querySelector('select[name="target"]'), null);
  fire(button(view, 'Edit fallback'), 'click');
  await tick();
  assert.equal(finalDialog(view).open, true);
  const form = view.querySelectorAll('form').find(form => form.querySelector('select[name="target"]'));
  fire(form.querySelector('select[name="target"]'), 'change', {value: 'block'});
  await tick();
  fire(form, 'submit');
  await tick();
  assert.deepEqual(calls.find(call => call[0] === 'final'), ['final', 'block']);
  assert.equal(finalDialog(view).open, false);
  fire(button(view, 'Restart Mihomo'), 'click');
  await tick();
  assert.ok(calls.some(call => call[0] === 'restart'));
  fire(button(view, '+ Add policy'), 'click');
  await tick();
  const dialog = policyDialog(view);
  fire(dialog, 'mousedown');
  fire(dialog, 'click');
  await tick();
  assert.equal(dialog.open, false);
  assert.equal(calls.some(call => call[0] === 'egress'), false);
});

test('a reordered policy cannot be overwritten by a stale editor', async () => {
  const {view, calls} = await mount();
  fire(button(view, 'Edit'), 'click');
  await tick();
  const dialog = policyDialog(view);
  fire(dialog.querySelector('input[name="name"]'), 'input', {value: 'Draft'});
  view.egress = {...view.egress, rules: [...view.egress.rules].reverse()};
  await tick();
  fire(dialog.querySelector('form'), 'submit');
  await tick();
  assert.equal(dialog.open, true);
  assert.equal(dialog.querySelector('input[name="name"]').value, 'Draft');
  assert.equal(calls.some(([type]) => type === 'egress'), false);
  assert.match(calls.at(-1)[1], /policy changed/);
});

test('double submit writes the policy once', async () => {
  const {view, calls} = await mount();
  fire(button(view, 'Edit'), 'click');
  await tick();
  const form = policyDialog(view).querySelector('form');
  fire(form, 'submit');
  fire(form, 'submit');
  await tick();
  assert.equal(calls.filter(([type]) => type === 'egress').length, 1);
});

test('one target can serve multiple independent policies', async () => {
  const other = {...rule, name: 'AI', domainNames: ['ai.example']};
  const {view, calls} = await mount({egress: {proxies: [], rules: [rule, other]}});
  const cards = view.querySelectorAll('article.ob-card');
  assert.equal(cards.length, 2);
  assert.equal(cards[0].querySelectorAll('textarea').length, 1);
  fire(cards[0].querySelector('.ob-target'), 'click');
  await tick();
  fire(cards[0].querySelectorAll('input')[1], 'change', {checked: true});
  await tick();
  fire(button(cards[0], 'Save'), 'click');
  await tick();
  const saved = calls.find(([kind]) => kind === 'egress')[1].rules;
  assert.deepEqual(saved[0], {...rule, proxyNames: ['Германия']});
  assert.deepEqual(saved[1], other);
});

test('one destination field separates domains, Geo tags, IPs and CIDR without losing the target', async () => {
  const {view, calls} = await mount();
  const card = view.querySelector('article.ob-card');
  fire(card.querySelector('textarea'), 'input', {value: 'one.example\ngeosite:youtube\ngeoip:google\n192.0.2.1\n192.0.2.1/32\n2001:db8::1\none.example'});
  await tick();
  fire(button(card, 'Save list'), 'click');
  await tick();
  const saved = calls.find(([kind]) => kind === 'egress')[1].rules[0];
  assert.deepEqual(saved, {...rule, domainNames: ['one.example'], ipRanges: ['192.0.2.1/32', '2001:db8::1/128'],
    geoUrls: ['geosite:youtube', 'geoip:google']});
});

test('drop inserts a policy without reversing the remaining policies', async () => {
  const rules = [rule, {...rule, name: 'B'}, {...rule, name: 'C'}];
  const {view, calls} = await mount({egress: {rules}});
  const cards = view.querySelectorAll('article.ob-card');
  const grip = cards[0].querySelector('.ob-grip');
  const board = view.querySelector('.ob-policies');
  const rects = cards.map((_, i) => ({top: 100 + i * 100, bottom: 190 + i * 100, height: 90}));
  grip.ownerDocument = {defaultView: {scrollY: 0, innerHeight: 800, cancelAnimationFrame() {},
    addEventListener() {}, removeEventListener() {}}};
  for (const node of [board, ...cards]) node.classList = {add() {}, remove() {}};
  for (const [i, card] of cards.entries()) card.getBoundingClientRect = () => rects[i];
  grip.closest = () => board;
  grip.setPointerCapture = () => {};
  grip.hasPointerCapture = () => false;
  const pointer = (type, clientY) => grip.dispatchEvent(Object.assign(new CustomEvent(type),
    {pointerId: 1, isPrimary: true, button: 0, clientY}));
  pointer('pointerdown', 110);
  pointer('pointerup', 310);
  await tick();
  assert.deepEqual(calls.find(([kind]) => kind === 'egress')[1].rules, [rules[1], rules[2], rules[0]]);
});

test('drag thresholds follow different card heights', () => {
  const rects = [{top: 0, bottom: 100, height: 100}, {top: 110, bottom: 410, height: 300},
    {top: 420, bottom: 520, height: 100}];
  assert.equal(dropIndex(rects, 0, 159), 0);
  assert.equal(dropIndex(rects, 0, 161), 1);
  assert.equal(dropIndex(rects, 2, -161), 1);
  assert.equal(dropIndex(rects, 2, -400), 0);
});

test('Direct and Block follow routing activity while proxy checks stay independent', async () => {
  const {view} = await mount({egress: {rules: [{...rule, action: 'DIRECT'}, {...rule, action: 'REJECT'}, rule]}});
  const states = () => view.querySelectorAll('.ob-dot').map(dot => dot.getAttribute('data-state'));
  view.health = {[rule.proxyNames[0]]: {ok: false}};
  assert.deepEqual(states(), ['', '', 'error']);
  view.routingActive = true;
  assert.deepEqual(states(), ['ok', 'ok', 'error']);
  view.routingActive = false;
  assert.deepEqual(states(), ['', '', 'error']);
});
