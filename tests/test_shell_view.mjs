import test from 'node:test';
import assert from 'node:assert/strict';
import {installDom, fire} from './dom_shim.mjs';

const document = installDom();
const {NAV_ITEMS, overviewStats} = await import('../mita/web/assets/shell.mjs');
const tick = () => new Promise(resolve => setTimeout(resolve, 0));

async function mount(name) {
  const view = document.createElement(name);
  document.body.appendChild(view);
  await tick();
  return view;
}

test('sidebar renders all tab destinations, SVG icons, and hides routing until enabled', async () => {
  const sidebar = await mount('mita-sidebar');
  const links = sidebar.querySelectorAll('a.tab');
  assert.equal(links.length, NAV_ITEMS.length);
  assert.deepEqual(links.map(link => link.getAttribute('href')),
    ['#/users', '#/devices', '#/traffic', '#/outbounds', '#/routing', '#/notifications', '#/settings']);
  assert.equal(sidebar.querySelectorAll('svg').length, links.length);
  assert.equal(links[0].getAttribute('aria-current'), 'page');
  assert.equal(links[3].hidden, true);
  assert.equal(links[4].hidden, true);
  sidebar.outboundEnabled = true;
  sidebar.activeTab = 'routingTab';
  await tick();
  assert.equal(links[3].hidden, false);
  assert.equal(links[4].hidden, false);
  assert.equal(links[4].getAttribute('aria-current'), 'page');
  assert.match(links[4].getAttribute('class'), /active/);
  assert.doesNotMatch(links[0].getAttribute('class'), /active/);
  sidebar.activeTab = 'userDetailTab';
  await tick();
  assert.equal(links[0].getAttribute('aria-current'), 'page');
});

test('navigation emits a tab event and leaves modified clicks to the browser', async () => {
  const sidebar = await mount('mita-sidebar');
  const navigations = [];
  sidebar.addEventListener('navigate', event => navigations.push(event.detail.tab));
  const devices = sidebar.querySelector('a[data-tab="devicesTab"]');
  assert.equal(fire(devices, 'click').defaultPrevented, true);
  assert.deepEqual(navigations, ['devicesTab']);
  const modified = new CustomEvent('click', {bubbles: true});
  modified.metaKey = true;
  devices.dispatchEvent(modified);
  assert.equal(modified.defaultPrevented, false);
  assert.deepEqual(navigations, ['devicesTab']);
});

test('topbar and overview show escaped headings and update aggregate counters', async () => {
  const topbar = await mount('mita-topbar');
  const overview = await mount('mita-overview');
  const users = [{legacy_enabled: true, devices: [{id: 'phone'}, {id: 'laptop'}]},
    {legacy_enabled: false, devices: [{id: 'tablet'}]}, {legacy_enabled: true}];
  assert.deepEqual(overviewStats(users), {users: 3, devices: 3, legacy: 2});
  topbar.title = 'Глеб <script>';
  overview.title = 'Глеб <script>';
  overview.description = 'Unicode & emojis ✅';
  overview.users = users;
  await tick();
  assert.match(topbar.textContent, /Глеб <script>/);
  assert.match(overview.innerHTML, /Глеб &lt;script&gt;/);
  assert.doesNotMatch(overview.innerHTML, /<script>/);
  assert.match(overview.textContent, /Unicode & emojis ✅/);
  assert.deepEqual(overview.querySelectorAll('.stat-number').map(node => node.textContent), ['3', '3', '2']);
  assert.equal(overview.querySelector('.stat-grid').hidden, false);
  overview.activeTab = 'devicesTab';
  await tick();
  assert.equal(overview.querySelector('.stat-grid').hidden, true);
  overview.activeTab = 'usersTab';
  overview.users = [{legacy_enabled: false, devices: []}];
  await tick();
  assert.deepEqual(overview.querySelectorAll('.stat-number').map(node => node.textContent), ['1', '0', '0']);
});
