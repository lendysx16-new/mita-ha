import test from 'node:test';
import assert from 'node:assert/strict';
import {installDom, fire} from './dom_shim.mjs';

const document = installDom();
const {filterDevices, sortedDevices} = await import('../mita/web/assets/devices.mjs');
const tick = () => new Promise(resolve => setTimeout(resolve, 0));
const parseTime = value => value ? Date.parse(value) || null : null;
const clock = {parseTime, displayTime: value => 'absolute:' + value,
  displayRelativeTime: value => 'relative:' + value};
const recent = new Date(Date.now() - 30_000).toISOString();

const users = () => [
  {username: 'alice', devices: [
    {id: '1', name: 'Laptop', hwid: 'secret-laptop', os: 'Linux', os_version: '6', last_seen: '2026-01-01T00:00:00Z'},
  ]},
  {username: 'bob', devices: [
    {id: '2', name: 'Phone', hwid: 'phone-hwid', os: 'iOS', os_version: '18', last_seen: recent},
  ]},
];

async function mount(value = users()) {
  const view = document.createElement('mita-devices');
  view.services = {clock};
  view.users = value;
  document.body.appendChild(view);
  await tick();
  return view;
}

const rows = view => view.querySelector('tbody').querySelectorAll('tr');

test('sorts by refresh and filters by name, owner, HWID and system', () => {
  const list = sortedDevices(users(), parseTime);
  assert.deepEqual(list.map(row => row.device.name), ['Phone', 'Laptop']);
  for (const search of ['PHONE', 'bob', 'phone-hwid', 'iOS', '18']) {
    assert.deepEqual(filterDevices(list, search).map(row => row.device.name), ['Phone']);
  }
  assert.deepEqual(filterDevices(list, '  secret-LAPTOP ' ).map(row => row.device.name), ['Laptop']);
  assert.deepEqual(filterDevices(list, 'nothing'), []);
});

test('renders Tabler-style device cells, count, activity and switchable timestamps', async () => {
  const view = await mount();
  assert.equal(rows(view).length, 2);
  assert.match(view.textContent, /2 devices · most recent first/);
  assert.match(rows(view)[0].textContent, /Phone/);
  assert.match(rows(view)[0].innerHTML, /device-cell/);
  assert.match(rows(view)[0].innerHTML, /<svg/);
  assert.match(rows(view)[0].innerHTML, /activity-dot active/);
  assert.match(rows(view)[0].textContent, /iOS 18/);
  const timestamp = rows(view)[0].querySelector('.timestamp-toggle');
  assert.match(timestamp.textContent, /relative:/);
  fire(timestamp, 'click');
  await tick();
  assert.match(rows(view)[0].textContent, /absolute:/);
  assert.equal(rows(view)[0].querySelector('.timestamp-toggle').getAttribute('title'), 'Show relative time');
});

test('search stays local to Preact and survives a state reload', async () => {
  const view = await mount();
  const search = view.querySelector('input[type="search"]');
  fire(search, 'input', {value: 'laptop'});
  await tick();
  assert.equal(rows(view).length, 1);
  assert.match(rows(view)[0].textContent, /Laptop/);
  view.users = users();
  await tick();
  assert.equal(view.querySelector('input[type="search"]').value, 'laptop');
  assert.equal(rows(view).length, 1);
  view.focusSearch();
  assert.equal(view.querySelector('input[type="search"]').focused, true);
  fire(view.querySelector('input[type="search"]'), 'input', {value: 'zzz'});
  await tick();
  assert.match(view.textContent, /No devices match your search/);
});

test('owner and device buttons open the correct user', async () => {
  const view = await mount();
  const opened = [];
  view.addEventListener('open-user', event => opened.push(event.detail.username));
  fire(rows(view)[0].querySelector('.device-owner'), 'click');
  fire(rows(view)[1].querySelector('.device-cell'), 'click');
  fire(rows(view)[1].querySelector('button.btn-sm'), 'click');
  assert.deepEqual(opened, ['bob', 'alice', 'alice']);
});

test('untrusted device names and IDs are escaped; empty and error states are readable', async () => {
  const value = [{username: 'bad', devices: [{id: '3', name: '<img src=x onerror=alert(1)>',
    hwid: 'hw"id', last_seen: '', os: '', os_version: ''}]}];
  const view = await mount(value);
  assert.doesNotMatch(view.innerHTML, /<img/);
  assert.match(view.innerHTML, /&lt;img src=x/);
  assert.match(view.innerHTML, /hw&quot;id/);
  view.users = [];
  await tick();
  assert.match(view.textContent, /No registered devices yet/);
  view.users = null;
  await tick();
  assert.match(view.textContent, /Loading devices/);
  view.error = 'backend down';
  await tick();
  assert.match(view.textContent, /Unable to load devices: backend down/);
});

test('shows protocol-specific IPs and filters by address', async () => {
  const data = users();
  data[1].devices[0].mita_ips = ['192.0.2.12', '2001:db8::1'];
  data[1].devices[0].hy2_last_ip = '198.51.100.5';
  const view = await mount(data);
  assert.match(rows(view)[0].textContent, /Mieru: 192\.0\.2\.12/);
  assert.match(rows(view)[0].textContent, /2001:db8::1/);
  assert.match(rows(view)[0].textContent, /Hysteria2 \(last auth\): 198\.51\.100\.5/);
  assert.equal(filterDevices(sortedDevices(data, parseTime), '2001:db8').length, 1);
  assert.equal(filterDevices(sortedDevices(data, parseTime), '198.51.100.5').length, 1);
});
