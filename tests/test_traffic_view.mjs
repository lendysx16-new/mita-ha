import test from 'node:test';
import assert from 'node:assert/strict';
import {installDom, fire} from './dom_shim.mjs';

const document = installDom();
await import('../mita/web/assets/traffic.mjs');

const tick = () => new Promise(resolve => setTimeout(resolve, 0));
const clock = {parseTime: v => (v ? Date.parse(v) : null), displayTime: v => 'abs:' + v, displayRelativeTime: v => 'rel:' + v};
const TRAFFIC = {users: [{
  username: '<b>alice</b>', last_active: '2026-11-28T10:00:00Z', day_down: '1.0 MiB', day_up: '2.0 KiB',
  children: [{device_id: '0123456789abcdef', name: 'Laptop'}, {name: 'legacy', kind: 'legacy'}],
}]};

async function mount(overrides = {}) {
  const calls = [];
  const view = document.createElement('mita-traffic');
  view.services = {
    clock, displayClock: () => '12:00',
    readTraffic: async () => { calls.push('traffic'); return TRAFFIC; },
    readDaily: async (user, id) => {
      calls.push(['daily', user, id]);
      return {days: [{date: '2026-11-28', down: 2048, up: 1024}, {date: '2026-11-27', down: 0, up: 0}]};
    },
    ...overrides,
  };
  document.body.appendChild(view);
  await tick();
  return {view, calls};
}

test('refresh loads totals, escapes names and reports the update time', async () => {
  const {view, calls} = await mount();
  assert.match(view.innerHTML, /Loading traffic/);
  await view.refresh();
  await tick();
  assert.deepEqual(calls, ['traffic']);
  assert.match(view.innerHTML, /&lt;b&gt;alice&lt;\/b&gt;/);
  assert.doesNotMatch(view.innerHTML, /<b>alice/);
  assert.match(view.innerHTML, /↓ 1.0 MiB/);
  assert.match(view.querySelector('.traffic-updated').textContent, /Updated 12:00/);
  assert.equal(view.querySelectorAll('button.traffic-device-badge').length, 1, 'only HWID devices have charts');
});

test('a failed refresh shows the error', async () => {
  const {view} = await mount({readTraffic: async () => { throw new Error('mita is down'); }});
  await view.refresh();
  await tick();
  assert.match(view.querySelector('.traffic-updated').textContent, /Unable to load traffic: mita is down/);
});

test('a device badge opens its daily chart in the dialog and focus returns on close', async () => {
  const {view, calls} = await mount();
  await view.refresh();
  await tick();
  const badge = view.querySelector('button.traffic-device-badge');
  fire(badge, 'click');
  await tick();
  await tick();
  const dialog = view.querySelector('dialog');
  assert.equal(dialog.open, true);
  assert.deepEqual(calls.slice(1), [['daily', '<b>alice</b>', '0123456789abcdef']], 'the badge does not also open the user');
  assert.match(dialog.textContent, /Daily traffic · <b>alice<\/b> · Laptop/);
  assert.equal(dialog.querySelectorAll('button.traffic-bar').length, 4, 'two days × download/upload');
  assert.match(dialog.querySelector('button.traffic-bar').getAttribute('aria-label'), /2026-11-27 UTC, Download: 0 B/,
    'oldest day first');
  const range = dialog.querySelectorAll('button.btn-sm').find(b => b.textContent === '30 days');
  fire(range, 'click');
  await tick();
  assert.equal(range.getAttribute('aria-pressed'), 'true');
  fire(dialog.querySelectorAll('button').find(b => b.textContent === 'Close'), 'click');
  await tick();
  assert.equal(dialog.open, false);
  assert.equal(dialog.querySelector('section'), null);
  assert.equal(badge.focused, true);
});

test('clicking the user card opens the account total and can switch to a device', async () => {
  const {view, calls} = await mount();
  await view.refresh();
  await tick();
  fire(view.querySelector('tbody').querySelectorAll('tr')[0], 'click');
  await tick();
  await tick();
  const dialog = view.querySelector('dialog');
  assert.equal(dialog.open, true);
  assert.deepEqual(calls.slice(1), [['daily', '<b>alice</b>', null]]);
  assert.match(dialog.textContent, /Daily traffic · <b>alice<\/b>All devices and the legacy credential/);
  const devices = dialog.querySelector('.traffic-history-devices').querySelectorAll('button');
  assert.deepEqual(devices.map(b => b.textContent), ['All devices', 'Laptop']);
  assert.equal(devices[0].getAttribute('aria-pressed'), 'true');

  fire(devices[1], 'click');
  await tick();
  await tick();
  assert.deepEqual(calls.at(-1), ['daily', '<b>alice</b>', '0123456789abcdef']);
  assert.match(dialog.querySelector('h3').textContent, /· Laptop/);
  fire(dialog.querySelector('.traffic-history-devices').querySelectorAll('button')[0], 'click');
  await tick();
  assert.equal(calls.length, 3, 'switching back reuses the loaded days');

  dialog.close();
  await tick();
  assert.equal(view.querySelector('button.traffic-user').focused, true, 'focus returns to the user');
});
