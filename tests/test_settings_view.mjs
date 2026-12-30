import test from 'node:test';
import assert from 'node:assert/strict';
import {installDom, fire} from './dom_shim.mjs';

const document = installDom();
const {options} = await import('../mita/web/assets/vendor/preact.mjs');
options.requestAnimationFrame = queueMicrotask;
const {hysteriaStatus, logDbStatus, backupStatus} = await import('../mita/web/assets/settings.mjs');

const tick = () => new Promise(resolve => setTimeout(resolve, 0));
const SETTINGS = {
  public_mieru_host: 'vpn.example', public_mieru_port: 8443, subscription_base_url: 'https://vpn.example',
  contact_email: '', hysteria2_enabled: true, hysteria2_host: '', hysteria2_port: 443, hysteria2_sni: '',
  log_level: 'INFO', postgres_dsn: 'postgresql://u:p@db/x', postgres_outbound: 'gone', outbounds: [{name: 'nl'}],
};
const field = (view, name) => view.querySelector(`[name="${name}"]`);
const forms = view => view.querySelectorAll('form');
const edit = async (view, kind) => {
  fire(view.querySelectorAll('button').find(b => b.textContent === (kind === 'connection' ? 'Edit connection' : 'Edit server')), 'click');
  await tick();
};

async function mount(services = {}) {
  const calls = [];
  const toasts = [];
  const view = document.createElement('mita-settings');
  view.services = {
    saveSettings: async body => { calls.push(['save', body]); },
    readLogDb: async () => ({status: {enabled: true, connected: true, rows_written: 5}}),
    readBackup: async () => ({status: {enabled: true, connected: false, last_error: 'timeout'}}),
    displayTime: value => 'abs:' + value,
    toast: (message, kind) => toasts.push([message, kind]),
    ...services,
  };
  view.hysteria = {enabled: true, running: true, online: 1};
  view.settings = SETTINGS;
  document.body.appendChild(view);
  await tick();
  return {view, calls, toasts};
}

test('status texts', () => {
  assert.equal(hysteriaStatus({enabled: false}), null);
  assert.deepEqual(hysteriaStatus({enabled: true, running: true, online: 1}),
    {state: 'ok', text: 'Hysteria 2 is running · 1 client online.'});
  assert.match(hysteriaStatus({enabled: true, running: false, error: 'Hysteria is not answering'}).text,
    /include Hysteria 2, but it is not working: Hysteria is not answering/);
  assert.equal(logDbStatus({enabled: false}, String).state, 'off');
  assert.match(logDbStatus({enabled: true, connected: true, rows_written: 3, last_write: 'T'}, v => 'abs:' + v).text,
    /3 rows written · last write abs:T/);
  assert.match(backupStatus({enabled: true, connected: false, last_error: 'boom'}, String).text,
    /Backup pending · boom · retrying automatically/);
});

test('fills both forms; Connect via keeps a saved outbound that no longer exists', async () => {
  const {view} = await mount();
  assert.equal(forms(view).length, 0, 'forms remain hidden until editing');
  await edit(view, 'connection');
  assert.equal(field(view, 'public_mieru_host').value, 'vpn.example');
  assert.equal(field(view, 'public_mieru_port').value, '8443');
  assert.equal(field(view, 'hysteria2_enabled').checked, true);
  assert.match(view.querySelector('.status-line[data-state="ok"]').textContent, /running · 1 client online/);
  fire(view.querySelectorAll('dialog')[0].querySelectorAll('button').find(b => b.textContent === 'Cancel'), 'click');
  await tick();
  await edit(view, 'server');
  const via = field(view, 'postgres_outbound');
  assert.deepEqual(via.querySelectorAll('option').map(o => [o.value, o.textContent]), [['', 'Direct'], ['nl', 'nl'], ['gone', 'gone']]);
  assert.equal(via.value, 'gone');
  assert.equal(field(view, 'postgres_dsn').getAttribute('type'), 'password');
});

test('Hysteria status hides when it is off and warns when it does not answer', async () => {
  const {view} = await mount();
  view.hysteria = {enabled: true, running: false, error: 'no answer from 127.0.0.1:9090'};
  await tick();
  assert.match(view.querySelector('.status-line[data-state="error"]').textContent, /not working: no answer/);
  view.hysteria = {enabled: false};
  await tick();
  assert.equal(view.querySelector('.status-line[data-state="error"]'), null);
});

test('connection draft survives reloads and saves the typed values', async () => {
  const {view, calls, toasts} = await mount();
  await edit(view, 'connection');
  fire(field(view, 'public_mieru_host'), 'input', {value: ' new.example '});
  fire(field(view, 'hysteria2_enabled'), 'change', {checked: false});
  await tick();
  view.settings = {...SETTINGS};  // a poll
  await tick();
  assert.equal(field(view, 'public_mieru_host').value, ' new.example ');
  fire(forms(view)[0], 'submit', {preventDefault() {}});
  await tick();
  await tick();
  assert.deepEqual(calls[0], ['save', {
    public_mieru_host: 'new.example', public_mieru_port: 8443, subscription_base_url: 'https://vpn.example',
    contact_email: '', mieru_enabled: true, hysteria2_enabled: false, hysteria2_host: '',
    naive_enabled: false, vless_enabled: false, anytls_enabled: false, sudoku_enabled: false,
  }]);
  assert.deepEqual(toasts.at(-1), ['Connection settings saved', undefined]);
  view.settings = {...SETTINGS, public_mieru_host: 'new.example'};
  await tick();
  assert.equal(view.querySelectorAll('dialog')[0].open, false, 'the editor is closed after saving');
  await edit(view, 'connection');
  assert.equal(field(view, 'public_mieru_host').value, 'new.example', 'the draft is dropped after saving');
});

test('connection protocols use the server SNI and validate shared ports', async () => {
  const {view, calls} = await mount();
  view.settings = {...SETTINGS, hysteria2_sni: 'legacy.example'};
  await tick();
  await edit(view, 'connection');
  const save = view.querySelectorAll('button').find(b => b.textContent === 'Save connection');
  const sni = field(view, 'hysteria2_sni');
  assert.equal(sni.disabled, true);
  assert.equal(sni.value, 'vpn.example');
  assert.equal(field(view, 'mieru_enabled').checked, true);
  assert.equal(field(view, 'naive_port').disabled, true);
  fire(field(view, 'public_mieru_host'), 'input', {value: 'server.example'});
  fire(field(view, 'hysteria2_host'), 'input', {value: '203.0.113.1'});
  fire(field(view, 'mieru_enabled'), 'change', {checked: false});
  fire(field(view, 'hysteria2_enabled'), 'change', {checked: false});
  await tick();
  assert.equal(sni.value, 'server.example');
  assert.equal(save.disabled, true);
  fire(forms(view)[0], 'submit', {preventDefault() {}});
  await tick();
  assert.equal(calls.length, 0);
  for (const id of ['vless', 'naive', 'anytls', 'sudoku']) {
    fire(field(view, id + '_enabled'), 'change', {checked: true});
  }
  await tick();
  assert.equal(save.disabled, false);
  assert.equal(field(view, 'naive_port').disabled, false);
  fire(field(view, 'anytls_port'), 'input', {value: '8444'});
  await tick();
  assert.equal(save.disabled, true);
  assert.match(view.querySelector('.protocol-error').textContent, /TCP 8444 is also used by AnyTLS/);
  assert.equal(field(view, 'naive_port').getAttribute('aria-invalid'), 'true');
  assert.equal(field(view, 'anytls_port').getAttribute('aria-invalid'), 'true');
  assert.equal(field(view, 'sudoku_port').getAttribute('aria-invalid'), null);
  fire(field(view, 'anytls_port'), 'input', {value: '9443'});
  await tick();
  fire(forms(view)[0], 'submit', {preventDefault() {}});
  await tick();
  assert.equal(calls.length, 1);
  const body = calls[0][1];
  assert.equal(body.anytls_port, 9443);
  assert.equal(body.vless_enabled, true);
  assert.equal(body.naive_enabled, true);
  assert.equal(body.sudoku_enabled, true);
  assert.equal(body.mieru_enabled, false);
  assert.equal('hysteria2_sni' in body, false);
});

test('checks TCP and UDP separately, including every port bound by Mieru', async () => {
  const {view, calls} = await mount();
  view.settings = {...SETTINGS, mieru_listen_ports: [2022, 8443], hysteria2_port: 8443};
  await tick();
  assert.match(view.querySelector('.connection-summary').textContent, /Server TCP 2022, 8443/);
  await edit(view, 'connection');
  const save = view.querySelectorAll('button').find(b => b.textContent === 'Save connection');
  const invalid = key => field(view, key).getAttribute('aria-invalid') === 'true';
  assert.equal(save.disabled, false);
  fire(field(view, 'sudoku_enabled'), 'change', {checked: true});
  fire(field(view, 'sudoku_port'), 'input', {value: '8443'});
  await tick();
  assert.ok(invalid('sudoku_port') && invalid('public_mieru_port') && invalid('hysteria2_port'));
  assert.match(view.querySelector('[id="sudoku-port-error"]').textContent, /TCP 8443.*Mieru.*UDP 8443.*Hysteria 2/);
  fire(forms(view)[0], 'submit', {preventDefault() {}});
  await tick();
  assert.equal(calls.length, 0);
  fire(field(view, 'sudoku_port'), 'input', {value: '2022'});
  await tick();
  assert.ok(invalid('sudoku_port') && invalid('public_mieru_port') && !invalid('hysteria2_port'));
  fire(field(view, 'mieru_enabled'), 'change', {checked: false});
  await tick();
  assert.equal(view.querySelector('.protocol-error'), null);
  assert.equal(save.disabled, false);
});

test('server conflicts mark the matching fields, retain the draft and allow retry', async () => {
  let saves = 0;
  const {view} = await mount({saveSettings: async () => {
    if (++saves === 1) {
      const error = new Error('Ports unavailable');
      error.portConflicts = [
        {protocol: 'hysteria2', network: 'udp', port: 443, message: 'UDP 443 is already in use on the server.'},
        {protocol: 'naive', network: 'tcp', port: 8444, message: 'TCP 8444 is already in use on the server.'},
      ];
      throw error;
    }
  }});
  await edit(view, 'connection');
  fire(field(view, 'naive_enabled'), 'change', {checked: true});
  await tick();
  fire(forms(view)[0], 'submit', {preventDefault() {}});
  await tick();
  await tick();
  assert.equal(view.querySelectorAll('.protocol-error').length, 2);
  assert.equal(field(view, 'hysteria2_port').getAttribute('aria-invalid'), 'true');
  assert.equal(field(view, 'hysteria2_port').focused, true);
  assert.equal(field(view, 'naive_port').getAttribute('aria-describedby'), 'naive-port-error');
  assert.equal(field(view, 'public_mieru_port').getAttribute('aria-invalid'), null);
  fire(field(view, 'hysteria2_port'), 'input', {value: '4443'});
  await tick();
  assert.equal(field(view, 'hysteria2_port').getAttribute('aria-invalid'), null);
  assert.equal(field(view, 'naive_port').getAttribute('aria-invalid'), 'true');
  fire(forms(view)[0], 'submit', {preventDefault() {}});
  await tick();
  await tick();
  assert.equal(saves, 2);
  assert.equal(forms(view).length, 0);
});

test('server settings: show the DSN, save and refresh the statuses', async () => {
  let reads = 0;
  const {view, calls} = await mount({readLogDb: async () => { reads++; return {status: {enabled: false}}; }});
  await view.refreshStatuses();
  await tick();
  assert.match(view.innerHTML, /PostgreSQL logging disabled/);
  assert.match(view.innerHTML, /Backup pending · timeout/);
  await edit(view, 'server');
  const show = view.querySelectorAll('button').find(b => b.textContent === 'Show connection');
  fire(show, 'click');
  await tick();
  assert.equal(field(view, 'postgres_dsn').getAttribute('type'), 'text');
  assert.equal(show.getAttribute('aria-pressed'), 'true');
  fire(field(view, 'log_level'), 'change', {value: 'DEBUG'});
  fire(field(view, 'postgres_outbound'), 'change', {value: 'nl'});
  await tick();
  fire(forms(view)[0], 'submit', {preventDefault() {}});
  await tick();
  await tick();
  assert.deepEqual(calls[0], ['save', {log_level: 'DEBUG', postgres_dsn: 'postgresql://u:p@db/x', postgres_outbound: 'nl'}]);
  assert.equal(reads, 2, 'saving server settings refreshes the statuses');
});

test('a failed save keeps the draft and reports the error', async () => {
  const {view, toasts} = await mount({saveSettings: async () => { throw new Error('invalid hostname'); }});
  await edit(view, 'connection');
  fire(field(view, 'public_mieru_host'), 'input', {value: 'bad host'});
  await tick();
  fire(forms(view)[0], 'submit', {preventDefault() {}});
  await tick();
  await tick();
  assert.deepEqual(toasts.at(-1), ['invalid hostname', 'error']);
  assert.equal(view.querySelector('.protocol-error').textContent, 'invalid hostname');
  assert.equal(field(view, 'public_mieru_host').value, 'bad host');
});

test('a committed save closes the form without masking a refresh warning', async () => {
  const {view, toasts} = await mount({saveSettings: async () => false});
  await edit(view, 'connection');
  fire(forms(view)[0], 'submit', {preventDefault() {}});
  await tick();
  await tick();
  assert.deepEqual(toasts, []);
  assert.equal(view.querySelector('dialog').open, false);
});

test('two submits in the same tick save only once', async () => {
  const {view, calls} = await mount();
  await edit(view, 'connection');
  const form = forms(view)[0];
  fire(form, 'submit', {preventDefault() {}});
  fire(form, 'submit', {preventDefault() {}});
  await tick();
  await tick();
  assert.equal(calls.length, 1);
});

test('overlapping status refreshes share requests and report failures independently', async () => {
  let reads = 0;
  const {view} = await mount({
    readLogDb: async () => { reads++; throw new Error('offline'); },
    readBackup: async () => ({status: {enabled: true, connected: true, backup_count: 7}}),
  });
  await Promise.all([view.refreshStatuses(), view.refreshStatuses()]);
  await tick();
  assert.equal(reads, 1);
  assert.match(view.innerHTML, /Unable to read PostgreSQL status: offline/);
  assert.match(view.innerHTML, /7 backups saved/);
});
