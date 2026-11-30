import test from 'node:test';
import assert from 'node:assert/strict';
import {installDom, fire} from './dom_shim.mjs';

const document = installDom();
await import('../mita/web/assets/notifications.mjs');

const tick = () => new Promise(resolve => setTimeout(resolve, 0));
const SMTP = {enabled: true, host: 'smtp.example.com', port: 587, security: 'starttls', username: 'mita',
  has_password: true, sender: 'mita@example.com', recipient: 'admin@example.com'};
const TELEGRAM = {enabled: true, has_bot_token: true, chat_ids: ['-100123', '@alerts'], outbound: 'gone'};

async function mount(overrides = {}) {
  const calls = [];
  const toasts = [];
  const view = document.createElement('mita-notifications');
  view.outbounds = ['nl'];
  view.services = {
    api: {
      telegramSettings: async () => { calls.push(['telegramSettings']); return TELEGRAM; },
      smtpSettings: async () => { calls.push(['smtpSettings']); return SMTP; },
      saveTelegram: async body => { calls.push(['saveTelegram', body]); return {...TELEGRAM, ...body}; },
      saveSmtp: async body => { calls.push(['saveSmtp', body]); return {...SMTP, ...body}; },
      testTelegram: async () => calls.push(['testTelegram']),
      testSmtp: async () => calls.push(['testSmtp']),
      ...overrides,
    },
    toast: (message, kind) => toasts.push([message, kind]),
  };
  document.body.appendChild(view);
  await view.load();
  await tick();
  return {view, calls, toasts};
}
const cards = view => view.querySelectorAll('form');
const button = (form, text) => form.querySelectorAll('button').find(b => b.textContent === text);

test('loads once and fills both channels without showing stored secrets', async () => {
  const {view, calls} = await mount();
  await view.load();
  assert.deepEqual(calls, [['telegramSettings'], ['smtpSettings']]);
  const [telegram, smtp] = cards(view);
  assert.equal(telegram.querySelector('[name="token"]').value, '');
  assert.match(telegram.textContent, /Token saved/);
  assert.equal(telegram.querySelector('[name="chat_ids"]').value, '-100123\n@alerts');
  const via = telegram.querySelector('select');
  assert.deepEqual(via.querySelectorAll('option').map(o => o.value), ['', 'nl', 'gone']);
  assert.equal(via.value, 'gone');
  assert.equal(smtp.querySelector('[name="password"]').value, '');
  assert.equal(smtp.querySelector('[name="port"]').value, '587');
  assert.match(smtp.textContent, /Password saved/);
});

test('saving Telegram omits a blank token; testing uses the saved settings', async () => {
  const {view, calls, toasts} = await mount();
  const telegram = cards(view)[0];
  fire(telegram.querySelector('select'), 'change', {value: 'nl'});
  await tick();
  assert.equal(button(telegram, 'Send test to saved chats').disabled, true, 'save first');
  fire(telegram, 'submit', {preventDefault() {}});
  await tick();
  await tick();
  assert.deepEqual(calls[2], ['saveTelegram', {enabled: true, chat_ids: ['-100123', '@alerts'], outbound: 'nl'}]);
  assert.deepEqual(toasts.at(-1), ['Telegram settings saved', 'success']);
  fire(button(cards(view)[0], 'Send test to saved chats'), 'click');
  await tick();
  assert.deepEqual(calls[3], ['testTelegram']);
  fire(cards(view)[0].querySelector('[name="token"]'), 'input', {value: ' 123:abc '});
  await tick();
  fire(cards(view)[0], 'submit', {preventDefault() {}});
  await tick();
  assert.equal(calls[4][1].bot_token, '123:abc');
});

test('Telegram splits multiple chat IDs, trims them and removes duplicates', async () => {
  const {view, calls} = await mount();
  fire(cards(view)[0].querySelector('[name="chat_ids"]'), 'input', {value: '  -100123\n@alerts, -100123\n 12345 '});
  await tick();
  fire(cards(view)[0], 'submit', {preventDefault() {}});
  await tick();
  assert.deepEqual(calls[2][1].chat_ids, ['-100123', '@alerts', '12345']);
});

test('saving SMTP keeps the stored password unless a new one is typed', async () => {
  const {view, calls} = await mount();
  const smtp = cards(view)[1];
  fire(smtp, 'submit', {preventDefault() {}});
  await tick();
  const {has_password: _, ...expected} = SMTP;
  assert.deepEqual(calls[2], ['saveSmtp', expected]);
  fire(cards(view)[1].querySelector('[name="password"]'), 'input', {value: 'n3w'});
  await tick();
  fire(cards(view)[1], 'submit', {preventDefault() {}});
  await tick();
  assert.equal(calls[3][1].password, 'n3w');
  fire(button(cards(view)[1], 'Send test email'), 'click');
  await tick();
  assert.deepEqual(calls.at(-1), ['testSmtp']);
});

test('load errors offer a retry; delivery errors are reported', async () => {
  let fail = true;
  const {view} = await mount({smtpSettings: async () => { if (fail) throw new Error('backend down'); return SMTP; }});
  assert.match(view.textContent, /Unable to load notification settings: backend down/);
  fail = false;
  fire(view.querySelectorAll('button').find(b => b.textContent === 'Retry'), 'click');
  await tick();
  await tick();
  assert.equal(cards(view).length, 2);

  const failing = await mount({testTelegram: async () => { throw new Error('Telegram rejected the message'); }});
  fire(button(cards(failing.view)[0], 'Send test to saved chats'), 'click');
  await tick();
  assert.deepEqual(failing.toasts.at(-1), ['Telegram rejected the message', 'error']);
});
