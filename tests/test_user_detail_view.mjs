import test from 'node:test';
import assert from 'node:assert/strict';
import {installDom, fire} from './dom_shim.mjs';

const document = installDom();
const {options} = await import('../mita/web/assets/vendor/preact.mjs');
options.requestAnimationFrame = queueMicrotask;
await import('../mita/web/assets/user-detail.mjs');

const tick = () => new Promise(resolve => setTimeout(resolve, 0));
const clock = {parseTime: v => (v ? Date.parse(v) : null), displayTime: v => 'abs:' + v, displayRelativeTime: v => 'rel:' + v};
const buttonText = (view, text) => view.querySelectorAll('button').find(b => b.textContent.trim() === text);

function alice(overrides = {}) {
  return {username: 'alice', allow_private_ip: false, legacy_enabled: true, device_limit: 2,
    subscription_url: 'https://vpn.example/sub/SECRET_TOKEN',
    devices: [{id: '0123456789abcdef', name: '<img src=x>', hwid: 'hw"id', last_seen: '2026-11-28T10:00:00Z', os: 'Linux', os_version: '6'}],
    ...overrides};
}

async function mount({user = alice(), confirm = true, ...props} = {}) {
  const calls = [];
  const toasts = [];
  const view = document.createElement('mita-user-detail');
  const record = name => async (...args) => {
    calls.push([name, ...args]);
    return name === 'resetPassword' ? {generated_password: 'NEW-SECRET'} : {};
  };
  view.services = {
    clock,
    api: Object.fromEntries(['updateUser', 'resetPassword', 'rotateToken', 'deleteUser', 'removeDevice']
      .map(name => [name, record(name)])),
    refresh: async () => calls.push(['refresh']),
    confirm: async (title, text, action) => { calls.push(['confirm', action]); return confirm; },
    copyText: async text => calls.push(['copy', text]),
    toast: (message, kind) => toasts.push([message, kind]),
  };
  Object.assign(view, {canDelete: true}, props);
  view.user = user;
  document.body.appendChild(view);
  await tick();
  return {view, calls, toasts};
}

test('renders the account with escaped device fields and copies the link', async () => {
  const {view, calls} = await mount();
  const markup = view.innerHTML;
  assert.match(view.querySelector('h2').textContent, /alice/);
  assert.match(view.querySelector('code.detail-subscription').textContent, /SECRET_TOKEN/);
  assert.doesNotMatch(markup, /<img/);
  assert.match(markup, /&lt;img src=x&gt;/);
  assert.match(markup, /hw&quot;id/);
  assert.match(markup, /1 \/ 2 devices/);
  assert.match(markup, /Public only · Legacy/);
  assert.equal(view.querySelector('.notice-warning'), null);
  fire(buttonText(view, 'Copy link'), 'click');
  await tick();
  assert.deepEqual(calls.at(-1), ['copy', 'https://vpn.example/sub/SECRET_TOKEN']);
});

test('backend invariants: last user and last device of a HWID-only account are locked', async () => {
  const {view} = await mount({canDelete: false, user: alice({legacy_enabled: false})});
  assert.equal(buttonText(view, 'Delete user').disabled, true);
  const remove = buttonText(view, 'Remove');
  assert.equal(remove.disabled, true);
  assert.match(remove.getAttribute('title'), /Enable legacy access/);
});

test('default password warning offers a reset', async () => {
  const {view, calls, toasts} = await mount({user: alice({default_password: true, legacy_enabled: false})});
  const warning = view.querySelector('.notice-warning');
  assert.match(warning.textContent, /inactive while legacy access is off/);
  assert.doesNotMatch(view.querySelector('.card-subtitle').textContent, /Default password/);
  fire(warning.querySelector('button'), 'click');
  await tick();
  await tick();
  assert.deepEqual(calls.slice(0, 3), [['confirm', 'Reset'], ['resetPassword', 'alice'], ['refresh']]);
  assert.equal(view.querySelector('input[name="newPassword"]').value, 'NEW-SECRET');
  assert.match(toasts.at(-1)[0], /Save the new password/);
});

test('the generated password is cleared when another user is shown', async () => {
  const {view} = await mount();
  fire(buttonText(view, 'Reset password'), 'click');
  await tick();
  await tick();
  assert.equal(view.querySelector('input[name="newPassword"]').value, 'NEW-SECRET');
  view.user = alice({username: 'bob'});
  await tick();
  await tick();
  assert.equal(view.querySelector('input[name="newPassword"]'), null);
});

test('saving settings sends the draft; polling reloads do not overwrite unsaved edits', async () => {
  const {view, calls, toasts} = await mount({user: alice({proxy_outbound: 'west'})});
  assert.equal(view.querySelector('form'), null);
  fire(buttonText(view, 'Edit access'), 'click');
  await tick();
  assert.equal(view.querySelector('dialog').open, true);
  assert.equal(view.querySelector('select'), null);
  assert.doesNotMatch(view.innerHTML, /Outbound for PROXY/);

  fire(view.querySelector('input[name="device_limit"]'), 'input', {value: '5'});
  await tick();
  view.user = alice({proxy_outbound: 'west'});  // a state reload while editing
  await tick();
  assert.equal(view.querySelector('input[name="device_limit"]').value, '5');
  assert.equal(buttonText(view, 'Save changes').disabled, false);

  fire(view.querySelector('form'), 'submit', {preventDefault() {}});
  await tick();
  await tick();
  assert.deepEqual(calls[0], ['updateUser', 'alice',
    {device_limit: 5, legacy_enabled: true, allow_private_ip: false}]);
  assert.deepEqual(calls[1], ['refresh']);
  assert.deepEqual(toasts.at(-1), ['User settings saved', undefined]);
  view.user = alice({device_limit: 5, proxy_outbound: 'west'});
  await tick();
  assert.equal(view.querySelector('dialog').open, false, 'the draft is dropped after saving');
});

test('user access settings never offer outbound assignment', async () => {
  const {view, calls} = await mount();
  assert.equal(view.querySelector('select'), null);
  fire(buttonText(view, 'Edit access'), 'click');
  await tick();
  fire(view.querySelector('form'), 'submit', {preventDefault() {}});
  await tick();
  assert.deepEqual(calls[0], ['updateUser', 'alice', {device_limit: 2, legacy_enabled: true, allow_private_ip: false}]);
});

test('destructive actions ask first and do nothing when cancelled', async () => {
  const cancelled = await mount({confirm: false});
  for (const text of ['Rotate token', 'Delete user', 'Remove']) fire(buttonText(cancelled.view, text), 'click');
  await tick();
  assert.deepEqual(cancelled.calls.map(c => c[0]), ['confirm', 'confirm', 'confirm']);

  const {view, calls, toasts} = await mount();
  fire(buttonText(view, 'Remove'), 'click');
  await tick();
  await tick();
  assert.deepEqual(calls.slice(0, 3), [['confirm', 'Remove'], ['removeDevice', 'alice', '0123456789abcdef'], ['refresh']]);
  assert.deepEqual(toasts.at(-1), ['Device removed', undefined]);
});

test('a failed action reports the error and releases the buttons', async () => {
  const {view, calls, toasts} = await mount();
  view.services = {...view.services, api: {...view.services.api,
    rotateToken: async () => { throw new Error('backend refused'); }}};
  fire(buttonText(view, 'Rotate token'), 'click');
  await tick();
  await tick();
  assert.deepEqual(toasts.at(-1), ['backend refused', 'error']);
  assert.ok(!calls.some(c => c[0] === 'refresh'));
  assert.equal(buttonText(view, 'Rotate token').disabled, false);
});

test('a late reset cannot show credentials or a success notice on another account', async () => {
  const {view, toasts} = await mount();
  const pending = Promise.withResolvers();
  view.services = {...view.services, api: {...view.services.api, resetPassword: () => pending.promise}};
  fire(buttonText(view, 'Reset password'), 'click');
  await tick();
  view.user = alice({username: 'bob'});
  await tick();
  pending.resolve({generated_password: 'ALICE-ONLY'});
  await tick();
  await tick();
  assert.match(view.querySelector('h2').textContent, /bob/);
  assert.equal(view.querySelector('input[name="newPassword"]'), null);
  assert.deepEqual(toasts, []);
});

test('a failed refresh leaves the issued password visible with the reload warning', async () => {
  const {view, toasts} = await mount();
  view.services = {...view.services, refresh: async () => { throw new Error('offline'); }};
  fire(buttonText(view, 'Reset password'), 'click');
  await tick();
  await tick();
  assert.equal(view.querySelector('input[name="newPassword"]').value, 'NEW-SECRET');
  assert.deepEqual(toasts.at(-1), ['Saved, but reloading failed: offline', 'error']);
});
