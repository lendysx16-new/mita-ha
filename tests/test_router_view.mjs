import test from 'node:test';
import assert from 'node:assert/strict';
import {installDom, fire} from './dom_shim.mjs';

const document = installDom();
const {hashFor, resolveHash} = await import('../mita/web/assets/router.mjs');
const tick = () => new Promise(resolve => setTimeout(resolve, 0));

async function mount() {
  const view = document.createElement('mita-router-view');
  document.body.appendChild(view);
  await tick();
  return view;
}

test('router parses hash routes, Cyrillic names and unavailable or invalid destinations', () => {
  const users = [{username: 'Глеб / test'}, {username: 'alice'}];
  assert.equal(hashFor('userDetailTab', 'Глеб / test'), '#/users/%D0%93%D0%BB%D0%B5%D0%B1%20%2F%20test');
  assert.deepEqual(resolveHash('#/users/%D0%93%D0%BB%D0%B5%D0%B1%20%2F%20test', users),
    {tab: 'userDetailTab', username: 'Глеб / test'});
  assert.deepEqual(resolveHash('#/users/alice', users), {tab: 'userDetailTab', username: 'alice'});
  assert.deepEqual(resolveHash('#/users/missing', users), {tab: 'usersTab', username: null});
  assert.deepEqual(resolveHash('#/users/%BROKEN', users), {tab: 'usersTab', username: null});
  assert.deepEqual(resolveHash('#/routing', users, false), {tab: 'usersTab', username: null});
  assert.deepEqual(resolveHash('#/outbounds', users, true), {tab: 'outboundsTab', username: null});
  assert.deepEqual(resolveHash('#/settings', users), {tab: 'confTab', username: null});
  assert.deepEqual(resolveHash('#/unknown', users), {tab: 'usersTab', username: null});
  assert.deepEqual(resolveHash('', users), {tab: 'usersTab', username: null});
});

test('RouterView renders all panels and keeps view instances mounted across route changes', async () => {
  const router = await mount();
  const panels = router.querySelectorAll('div.tab-panel');
  assert.deepEqual(panels.map(panel => panel.getAttribute('id')),
    ['usersTab', 'userDetailTab', 'devicesTab', 'trafficTab', 'outboundsTab', 'routingTab',
      'notificationsTab', 'confTab']);
  assert.ok(panels[0].getAttribute('class').includes('active'));
  const userView = router.querySelector('mita-users');
  const outboundView = router.querySelector('mita-outbounds');
  const trafficView = router.querySelector('mita-traffic');
  router.activeTab = 'routingTab';
  await tick();
  assert.equal(router.querySelector('mita-users'), userView);
  assert.equal(router.querySelector('mita-outbounds'), outboundView);
  assert.equal(router.querySelector('mita-traffic'), trafficView);
  assert.equal(router.querySelectorAll('div.tab-panel').filter(panel =>
    panel.getAttribute('class').includes('active')).length, 1);
  assert.ok(router.querySelector('div[id="routingTab"]').getAttribute('class').includes('active'));
  router.activeTab = 'userDetailTab';
  await tick();
  assert.equal(router.querySelector('mita-users'), userView);
  assert.ok(router.querySelector('div[id="userDetailTab"]').getAttribute('class').includes('active'));
});

test('RouterView back button and hash changes emit navigation events', async () => {
  const router = await mount();
  const events = [];
  router.addEventListener('back', () => events.push('back'));
  router.addEventListener('route-change', event => events.push(event.detail.hash));
  fire(router.querySelector('button[id="backToUsers"]'), 'click');
  assert.deepEqual(events, ['back']);
  const previousLocation = globalThis.location;
  globalThis.location = {hash: ''};
  try {
    router.navigate('userDetailTab', 'Глеб');
    assert.equal(globalThis.location.hash, '#/users/%D0%93%D0%BB%D0%B5%D0%B1');
    router.onHashChange();
    assert.deepEqual(events, ['back', '#/users/%D0%93%D0%BB%D0%B5%D0%B1']);
    router.navigate('trafficTab');
    assert.equal(globalThis.location.hash, '#/traffic');
  } finally {
    globalThis.location = previousLocation;
  }
});

test('a mounted Preact view keeps its DOM and search input during navigation', async () => {
  await import('../mita/web/assets/users.mjs');
  const router = await mount();
  const users = router.querySelector('mita-users');
  users.users = [{username: 'alice', legacy_enabled: true, devices: [], allow_private_ip: false}];
  await tick();
  const search = users.querySelector('input');
  assert.ok(search, 'the Preact Users view should be mounted inside RouterView');
  fire(search, 'input', {value: 'alice'});
  await tick();
  router.activeTab = 'trafficTab';
  await tick();
  router.activeTab = 'usersTab';
  await tick();
  assert.equal(router.querySelector('mita-users'), users);
  assert.equal(users.querySelector('input'), search);
  assert.equal(search.value, 'alice');
});
