import test from 'node:test';
import assert from 'node:assert/strict';
import {installDom, fire} from './dom_shim.mjs';

const document = installDom();
const {options} = await import('../mita/web/assets/vendor/preact.mjs');
// Flush hook effects without waiting for a browser paint in the DOM shim.
options.requestAnimationFrame = queueMicrotask;
const {groupByLocalDay, localDayKey, isOnline} = await import('../mita/web/assets/traffic.mjs');

const tick = () => new Promise(resolve => setTimeout(resolve, 0));
const clock = {parseTime: v => (v ? Date.parse(v) : null), displayTime: v => 'abs:' + v, displayRelativeTime: v => 'rel:' + v};
const HOUR = 3600 * 1000;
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
    readHistory: async (user, id) => {
      calls.push(['daily', user, id]);
      return {buckets: [{start: Date.now() - 60 * 1000, width: HOUR, down: 2048, up: 1024}]};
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
  const bars = dialog.querySelectorAll('button.traffic-bar');
  assert.equal(bars.length, 14, '7 local days × download/upload');
  assert.match(bars.at(-2).getAttribute('aria-label'), /Download: 2 KiB$/, 'today is the last day');
  assert.match(bars[0].getAttribute('aria-label'), /Download: 0 B$/);
  const range = dialog.querySelectorAll('button.btn-sm').find(b => b.textContent === '30 days');
  fire(range, 'click');
  await tick();
  assert.equal(range.getAttribute('aria-pressed'), 'true');
  assert.equal(dialog.querySelectorAll('button.traffic-bar').length, 60);
  const labels = dialog.querySelectorAll('time').map(t => t.textContent).filter(Boolean);
  assert.equal(labels.length, 5, 'weekly date labels so 30 days fit without scrolling');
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

test('history buckets are grouped into the browser\'s calendar days', () => {
  const now = new Date(2026, 10, 28, 15, 0);  // local time
  const at = (day, hour) => new Date(2026, 10, day, hour).getTime();
  const days = groupByLocalDay([
    {start: at(28, 0), width: HOUR, down: 10, up: 1},
    {start: at(27, 23), width: HOUR, down: 5, up: 0},
    {start: at(28, 14), width: HOUR, down: 1, up: 1},
    {start: Date.UTC(2026, 10, 20), width: 24 * HOUR, down: 7, up: 7},   // an old UTC day: its midpoint decides
    {start: new Date(2026, 9, 1, 12).getTime(), width: HOUR, down: 999, up: 999},  // outside the range
  ], 30, now);
  assert.equal(days.length, 30);
  assert.equal(days[0].key, localDayKey(now));
  assert.deepEqual([days[0].down, days[0].up], [11, 2]);
  assert.deepEqual([days[1].down, days[1].up], [5, 0]);
  const old = days.find(day => day.key === localDayKey(new Date(Date.UTC(2026, 10, 20, 12))));
  assert.deepEqual([old.down, old.up], [7, 7]);
  assert.equal(days.reduce((sum, day) => sum + day.down, 0), 23);
});

test('loading, empty and error states keep the chart in place; a backdrop click closes the dialog', async () => {
  let release;
  let fail = false;
  const {view} = await mount({readHistory: () => new Promise((resolve, reject) => {
    release = () => (fail ? reject(new Error('mita is busy')) : resolve({buckets: []}));
  })});
  await view.refresh();
  await tick();
  fire(view.querySelector('button.traffic-user'), 'click');
  await tick();
  const dialog = view.querySelector('dialog');
  const chart = () => dialog.querySelector('.traffic-chart');
  assert.ok(chart(), 'the chart frame is drawn while loading');
  assert.equal(chart().querySelectorAll('.traffic-day').length, 7);
  assert.match(dialog.querySelector('.traffic-chart-state').textContent, /Loading/);
  release();
  await tick();
  await tick();
  assert.match(dialog.querySelector('.traffic-chart-state').textContent, /No traffic in this period/);
  assert.equal(chart().querySelectorAll('.traffic-day').length, 7);

  fail = true;
  fire(dialog.querySelector('.traffic-history-devices').querySelectorAll('button')[1], 'click');
  await tick();
  release();
  await tick();
  await tick();
  const state = dialog.querySelector('.traffic-chart-state');
  assert.match(state.textContent, /mita is busy/);
  assert.ok(state.querySelectorAll('button').find(b => b.textContent === 'Retry'));

  fire(dialog.querySelector('h3'), 'mousedown');
  fire(dialog.querySelector('h3'), 'click');
  assert.equal(dialog.open, true, 'clicks inside the dialog keep it open');
  fire(dialog, 'mousedown');
  fire(dialog, 'click');
  await tick();
  assert.equal(dialog.open, false, 'a click on the backdrop closes it');
});

test('device badges show who is online: activity under two minutes ago', async () => {
  const now = Date.now();
  assert.equal(isOnline(new Date(now - 119 * 1000).toISOString(), clock, now), true);
  assert.equal(isOnline(new Date(now - 121 * 1000).toISOString(), clock, now), false);
  assert.equal(isOnline('-', {...clock, parseTime: () => null}, now), false);

  const {view} = await mount({readTraffic: async () => ({users: [{username: 'alice', children: [
    {device_id: '0123456789abcdef', name: 'Phone', last_active: new Date(Date.now() - 30 * 1000).toISOString()},
    {device_id: '1123456789abcdef', name: 'Laptop', last_active: new Date(Date.now() - 3600 * 1000).toISOString()},
    {device_id: '2123456789abcdef', name: 'New', last_active: '-'},
  ]}]})});
  await view.refresh();
  await tick();
  const badges = view.querySelectorAll('button.traffic-device-badge');
  assert.deepEqual(badges.map(b => (b.getAttribute('class') || '').includes('online')), [true, false, false]);
  assert.match(badges[0].getAttribute('title'), /^Online · last activity rel:/);
  assert.match(badges[1].getAttribute('title'), /^Offline · last activity rel:/);
  assert.equal(badges[2].getAttribute('title'), 'Offline · no activity yet');
  assert.match(badges[0].textContent, /Phone\s*, online/);
});

test('manual refresh and polling share an in-flight traffic request', async () => {
  let calls = 0;
  const pending = Promise.withResolvers();
  const {view} = await mount({readTraffic: () => { calls++; return pending.promise; }});
  const requests = [view.refresh(), view.refresh()];
  pending.resolve(TRAFFIC);
  await Promise.all(requests);
  await tick();
  assert.equal(calls, 1);
  assert.match(view.querySelector('.traffic-updated').textContent, /Updated 12:00/);
});
