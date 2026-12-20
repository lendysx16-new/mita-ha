import test from 'node:test';
import assert from 'node:assert/strict';
import {installDom, fire} from './dom_shim.mjs';

const document = installDom();
const {options} = await import('../mita/web/assets/vendor/preact.mjs');
options.requestAnimationFrame = queueMicrotask;
const {accessBadges, filterUsers, lastRefresh, avatarTone} = await import('../mita/web/assets/users.mjs');

const rows = view => view.querySelector('tbody').querySelectorAll('tr');
const tick = () => new Promise(resolve => setTimeout(resolve, 0));
const parseTime = value => (value ? Date.parse(value) : null);
const clock = {parseTime, displayTime: value => 'abs:' + value, displayRelativeTime: value => 'rel:' + value};
const recent = new Date(Date.now() - 60 * 60 * 1000).toISOString();

function users() {
  return [
    {username: 'alice', allow_private_ip: false, legacy_enabled: true, device_limit: 2,
      subscription_url: 'https://vpn.example/sub/SECRET_TOKEN',
      devices: [{id: '0123456789abcdef', name: 'Laptop', last_seen: recent}]},
    {username: '<img src=x onerror=alert(1)>', allow_private_ip: true, legacy_enabled: false, device_limit: 0,
      default_password: true, devices: []},
  ];
}

async function mount(services = {}) {
  const view = document.createElement('mita-users');
  // Assigned before connecting, like admin.html does before the module finishes loading.
  view.services = {clock, toast() {}, copyText: async () => {}, createUser: async () => ({}), ...services};
  view.users = users();
  document.body.appendChild(view);
  await tick();
  return view;
}

test('helpers: badges, search, last refresh and stable avatar tones', () => {
  const [alice, bob] = users();
  assert.deepEqual(accessBadges(alice).map(([text]) => text), ['Public only', 'Legacy']);
  assert.deepEqual(accessBadges(bob).map(([text]) => text), ['Default password', 'LAN', 'HWID only']);
  assert.deepEqual(filterUsers([alice, bob], ' ALI ').map(u => u.username), ['alice']);
  assert.equal(filterUsers([alice, bob], '').length, 2);
  assert.equal(lastRefresh(alice, parseTime).value, recent);
  assert.equal(lastRefresh(bob, parseTime), null);
  assert.equal(avatarTone('alice'), avatarTone('alice'));
  assert.ok(avatarTone('alice') >= 0 && avatarTone('alice') < 6);
});

test('renders the directory with escaped names and without subscription tokens', async () => {
  const view = await mount();
  const markup = view.innerHTML;
  assert.match(markup, /<table class="user-table">/);
  assert.equal(rows(view).length, 2);
  assert.doesNotMatch(markup, /<img/);
  assert.match(markup, /&lt;img src=x/);
  assert.doesNotMatch(markup, /SECRET_TOKEN/);
  assert.match(markup, /badge badge-warning">Default password/);
  assert.match(markup, />HWID only</);
  assert.match(markup, /1 of 2 devices/);
  assert.match(markup, /activity-dot active/);
  assert.match(markup, /title="abs:/);
  assert.match(markup, /Never/);
});

test('search filters rows and explains an empty result; "/" focus goes to the search box', async () => {
  const view = await mount();
  const search = view.querySelector('input[type="search"]');
  fire(search, 'input', {value: 'zzz'});
  await tick();
  assert.equal(rows(view).length, 0);
  assert.match(view.querySelector('.users-empty').textContent, /No users match “zzz”/);
  fire(search, 'input', {value: 'ali'});
  await tick();
  assert.equal(rows(view).length, 1);
  assert.equal(view.querySelector('.users-empty'), null);
  view.focusSearch();
  assert.equal(search.focused, true);
});

test('clicking a row emits open-user', async () => {
  const view = await mount();
  const opened = [];
  document.body.addEventListener('open-user', e => opened.push(e.detail.username));
  fire(rows(view)[0], 'click');
  assert.deepEqual(opened, ['alice']);
});

test('loading and error states', async () => {
  const view = await mount();
  view.users = null;
  await tick();
  assert.match(view.querySelector('.users-empty').textContent, /Loading users/);
  view.error = 'boom';
  await tick();
  assert.match(view.querySelector('.users-empty').textContent, /Unable to load users: boom/);
  view.error = '';
  view.users = [];
  await tick();
  assert.match(view.querySelector('.users-empty').textContent, /No users yet/);
});

test('add user: sends the form, shows a generated password once, then opens the user', async () => {
  const calls = [];
  const toasts = [];
  const view = await mount({
    createUser: async body => { calls.push(body); return {user: {username: 'carol'}, generated_password: 'GEN-PW'}; },
    copyText: async text => calls.push(['copy', text]),
    toast: message => toasts.push(message),
  });
  view.defaultAllowPrivate = true;
  assert.equal(view.querySelector('form'), null, 'the form stays hidden until requested');
  fire(view.querySelector('button.btn[aria-expanded="false"]'), 'click');
  await tick();
  const modal = view.querySelector('dialog');
  assert.equal(modal.open, true);
  assert.equal(modal.getAttribute('aria-labelledby'), 'addUserModalTitle');
  const form = view.querySelector('form');
  assert.equal(form.querySelector('input[name="username"]').focused, true);
  assert.equal(form.querySelector('input[name="allowPrivate"]').checked, true, 'uses the server default');
  fire(form.querySelector('input[name="username"]'), 'input', {value: ' carol '});
  fire(form.querySelector('input[name="legacy"]'), 'change', {checked: false});
  await tick();
  fire(form, 'submit', {preventDefault() {}});
  await tick();
  assert.deepEqual(calls[0], {username: 'carol', password: '', allow_private_ip: true, legacy_enabled: false});
  assert.equal(view.querySelector('input[name="generated"]').value, 'GEN-PW');
  assert.equal(view.querySelector('input[name="username"]').value, '', 'the form is cleared');
  assert.match(toasts.join('|'), /Save the generated password/);

  const buttons = () => view.querySelector('.generated-credential').querySelectorAll('button');
  fire(buttons()[0], 'click');
  await tick();
  assert.deepEqual(calls[1], ['copy', 'GEN-PW']);
  const opened = [];
  view.addEventListener('open-user', e => opened.push(e.detail.username));
  fire(buttons()[1], 'click');
  await tick();
  assert.deepEqual(opened, ['carol']);
  assert.equal(modal.open, false);
  assert.equal(view.querySelector('form'), null, 'opening the user closes the form');
  assert.doesNotMatch(view.innerHTML, /GEN-PW/);
});

test('add user: a server error keeps the form and its values', async () => {
  const toasts = [];
  const view = await mount({
    createUser: async () => { throw new Error('username already exists'); },
    toast: (message, kind) => toasts.push([message, kind]),
  });
  fire(view.querySelector('button.btn[aria-expanded="false"]'), 'click');
  await tick();
  const form = view.querySelector('form');
  fire(form.querySelector('input[name="username"]'), 'input', {value: 'alice'});
  await tick();
  fire(form, 'submit', {preventDefault() {}});
  await tick();
  assert.deepEqual(toasts, [['username already exists', 'error']]);
  assert.equal(view.querySelector('input[name="username"]').value, 'alice');
  assert.equal(view.querySelector('button[type="submit"]').disabled, false);
});

test('canceling Add user discards the draft without a mutation', async () => {
  const calls = [];
  const view = await mount({createUser: async body => { calls.push(body); return {}; }});
  fire(view.querySelector('button.btn[aria-expanded="false"]'), 'click');
  await tick();
  fire(view.querySelector('input[name="username"]'), 'input', {value: 'unfinished'});
  await tick();
  fire(view.querySelectorAll('button').find(button => button.textContent === 'Cancel'), 'click');
  await tick();
  assert.equal(view.querySelector('dialog').open, false);
  assert.equal(view.querySelector('form'), null);
  assert.deepEqual(calls, []);
  fire(view.querySelector('button.btn[aria-expanded="false"]'), 'click');
  await tick();
  assert.equal(view.querySelector('input[name="username"]').value, '');
});

test('two immediate submissions create only one account', async () => {
  let calls = 0;
  const view = await mount({createUser: async () => { calls++; return {user: {username: 'carol'}}; }});
  fire(view.querySelector('button.btn[aria-expanded="false"]'), 'click');
  await tick();
  const form = view.querySelector('form');
  fire(form.querySelector('input[name="username"]'), 'input', {value: 'carol'});
  await tick();
  fire(form, 'submit', {preventDefault() {}});
  fire(form, 'submit', {preventDefault() {}});
  await tick();
  assert.equal(calls, 1);
});
