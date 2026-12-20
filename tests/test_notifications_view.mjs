import test from 'node:test';
import assert from 'node:assert/strict';
import {installDom, fire} from './dom_shim.mjs';

const document = installDom();
const {options} = await import('../mita/web/assets/vendor/preact.mjs');
options.requestAnimationFrame = queueMicrotask;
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
const cards = view => view.querySelectorAll('section.card');
const button = (form, text) => form.querySelectorAll('button').find(b => b.textContent === text);
const edit = async (view, index) => {
  fire(button(cards(view)[index], 'Edit settings'), 'click');
  await tick();
  const modal = view.querySelectorAll('dialog')[index];
  assert.equal(modal.open, true);
  return modal.querySelector('form');
};

test('loads once and fills both channels without showing stored secrets', async () => {
  const {view, calls} = await mount();
  await view.load();
  assert.deepEqual(calls, [['telegramSettings'], ['smtpSettings']]);
  assert.equal(view.querySelector('form'), null, 'notification settings are read-only outside modals');
  assert.match(view.textContent, /2 chats · via gone/);
  const telegram = await edit(view, 0);
  assert.equal(telegram.querySelector('[name="token"]').value, '');
  assert.match(telegram.textContent, /Token saved/);
  assert.equal(telegram.querySelector('[name="chat_ids"]').value, '-100123\n@alerts');
  const via = telegram.querySelector('select');
  assert.deepEqual(via.querySelectorAll('option').map(o => o.value), ['', 'nl', 'gone']);
  assert.equal(via.value, 'gone');
  fire(button(telegram, 'Cancel'), 'click');
  await tick();
  const smtp = await edit(view, 1);
  assert.equal(smtp.querySelector('[name="password"]').value, '');
  assert.equal(smtp.querySelector('[name="port"]').value, '587');
  assert.match(smtp.textContent, /Password saved/);
});

test('saving Telegram omits a blank token; testing uses the saved settings', async () => {
  const {view, calls, toasts} = await mount();
  const telegram = await edit(view, 0);
  fire(telegram.querySelector('select'), 'change', {value: 'nl'});
  await tick();
  assert.equal(button(cards(view)[0], 'Send test to saved chats').disabled, true, 'save first');
  fire(telegram, 'submit', {preventDefault() {}});
  await tick();
  await tick();
  assert.deepEqual(calls[2], ['saveTelegram', {enabled: true, chat_ids: ['-100123', '@alerts'], outbound: 'nl'}]);
  assert.deepEqual(toasts.at(-1), ['Telegram settings saved', 'success']);
  assert.equal(view.querySelectorAll('dialog')[0].open, false);
  fire(button(cards(view)[0], 'Send test to saved chats'), 'click');
  await tick();
  assert.deepEqual(calls[3], ['testTelegram']);
  const second = await edit(view, 0);
  fire(second.querySelector('[name="token"]'), 'input', {value: ' 123:abc '});
  await tick();
  fire(second, 'submit', {preventDefault() {}});
  await tick();
  assert.equal(calls[4][1].bot_token, '123:abc');
});

test('Telegram splits multiple chat IDs, trims them and removes duplicates', async () => {
  const {view, calls} = await mount();
  const telegram = await edit(view, 0);
  fire(telegram.querySelector('[name="chat_ids"]'), 'input', {value: '  -100123\n@alerts, -100123\n 12345 '});
  await tick();
  fire(telegram, 'submit', {preventDefault() {}});
  await tick();
  assert.deepEqual(calls[2][1].chat_ids, ['-100123', '@alerts', '12345']);
});

test('saving SMTP keeps the stored password unless a new one is typed', async () => {
  const {view, calls} = await mount();
  const smtp = await edit(view, 1);
  fire(smtp, 'submit', {preventDefault() {}});
  await tick();
  const {has_password: _, ...expected} = SMTP;
  assert.deepEqual(calls[2], ['saveSmtp', expected]);
  const second = await edit(view, 1);
  fire(second.querySelector('[name="password"]'), 'input', {value: 'n3w'});
  await tick();
  fire(second, 'submit', {preventDefault() {}});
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

test('Cancel dismisses channel editor without saving secrets or drafts', async () => {
  const {view, calls} = await mount();
  const telegram = await edit(view, 0);
  fire(telegram.querySelector('[name="token"]'), 'input', {value: 'UNSAVED-TOKEN'});
  await tick();
  fire(button(telegram, 'Cancel'), 'click');
  await tick();
  assert.equal(view.querySelectorAll('dialog')[0].open, false);
  assert.equal(calls.some(call => call[0] === 'saveTelegram'), false);
  const reopened = await edit(view, 0);
  assert.equal(reopened.querySelector('[name="token"]').value, '');
  assert.doesNotMatch(cards(view)[0].textContent, /UNSAVED-TOKEN/);
});

test('the Telegram summary counts chats, including a legacy single chat_id', async () => {
  const {view} = await mount({telegramSettings: async () => ({enabled: true, has_bot_token: true, chat_id: '-100123', outbound: ''})});
  assert.match(view.textContent, /1 chat · via Direct/);
});

test('retrying Telegram keeps the SMTP draft and does not reload SMTP', async () => {
  let offline = true;
  const {view, calls} = await mount({telegramSettings: async () => {
    if (offline) throw new Error('offline');
    return TELEGRAM;
  }});
  assert.equal(cards(view).length, 1);
  const form = await edit(view, 0);
  fire(form.querySelector('[name="host"]'), 'input', {value: 'draft.example'});
  await tick();
  view.outbounds = ['new'];
  offline = false;
  await view.load();
  await tick();
  assert.equal(cards(view).length, 2);
  assert.equal(view.querySelector('[name="host"]').value, 'draft.example');
  assert.equal(calls.filter(([key]) => key === 'smtpSettings').length, 1);
});

test('double clicking the test action sends one message', async () => {
  const {view, calls} = await mount();
  const send = button(cards(view)[0], 'Send test to saved chats');
  fire(send, 'click');
  fire(send, 'click');
  await tick();
  assert.equal(calls.filter(([key]) => key === 'testTelegram').length, 1);
});

test('a failed save keeps edits and allows a deliberate retry', async () => {
  let attempts = 0;
  const {view, toasts} = await mount({saveTelegram: async body => {
    attempts++;
    if (attempts === 1) throw new Error('save failed');
    return {...TELEGRAM, chat_ids: body.chat_ids};
  }});
  const form = await edit(view, 0);
  fire(form.querySelector('[name="chat_ids"]'), 'input', {value: '@draft'});
  await tick();
  fire(form, 'submit');
  fire(form, 'submit');
  await tick();
  await tick();
  assert.equal(attempts, 1);
  assert.deepEqual(toasts.at(-1), ['save failed', 'error']);
  assert.equal(view.querySelector('[name="chat_ids"]').value, '@draft');
  fire(form, 'submit');
  await tick();
  await tick();
  assert.equal(attempts, 2);
  assert.equal(view.querySelector('form'), null);
  assert.match(view.textContent, /1 chat · via gone/);
});
