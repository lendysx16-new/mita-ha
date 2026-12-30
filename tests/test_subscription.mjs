import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import {installDom, fire} from './dom_shim.mjs';
import {SubscriptionView, detectPlatform, eligibleClients, preferredClient,
  importUrl, downloadUrl, rawSubscriptionUrl, terminalCommand} from '../mita/web/assets/subscription.mjs';
import {h, render} from '../mita/web/assets/vendor/preact.mjs';

const template = fs.readFileSync(new URL('../mita/subscription.html', import.meta.url), 'utf8');
const catalog = JSON.parse(fs.readFileSync(new URL('../mita/clients.json', import.meta.url), 'utf8')).clients;
const data = (extra = {}) => ({
  username: 'Тест', url: 'https://vpn.example/sub/AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA',
  platform: 'android', hwid_required: false, clients: catalog, contact_email: '', ...extra,
});

test('public page boots Preact module without legacy inline controller', () => {
  assert.match(template, /id="subscriptionRoot"/);
  assert.match(template, /type="module" src="@@SUBSCRIPTION_MODULE_URL@@"/);
  assert.equal([...template.matchAll(/<script>([\s\S]*?)<\/script>/g)].length, 1);
  assert.match(template, /@media\s*\(max-width:\s*640px\)/);
  assert.match(template, /prefers-color-scheme:\s*dark/);
});

test('detects platform and prefers compatible application', () => {
  assert.equal(detectPlatform(data(), {userAgent: 'Mozilla/5.0 (iPhone)'}), 'ios');
  assert.equal(detectPlatform(data(), {userAgent: 'Mozilla/5.0 (Android)'}), 'android');
  assert.equal(detectPlatform(data({platform: 'windows'}), {}), 'windows');
  const eligible = eligibleClients(data({hwid_required: true}));
  assert.ok(eligible.length);
  assert.ok(eligible.every(client => client.hwid));
  assert.ok(preferredClient(eligibleClients(data()), 'android'));
});

test('import URLs carry subscription, username and device HWID', () => {
  const client = {id: 'test', scheme: 'testapp', xhwid_param: true};
  const url = new URL(importUrl(data(), client));
  assert.equal(url.protocol, 'testapp:');
  assert.equal(url.searchParams.get('xhwid'), 'true');
  assert.equal(url.searchParams.get('url'), rawSubscriptionUrl(data().url));
  assert.equal(url.searchParams.get('name'), 'Mieru Тест');
  const alternate = new URL(importUrl(data({protocols: ['AnyTLS', 'Sudoku v2']}), client));
  assert.equal(alternate.searchParams.get('name'), 'AnyTLS Тест');
  assert.equal(importUrl(data(), {scheme: null}), null);
});

test('downloads stay behind subscription token and Linux command uses installer', () => {
  assert.equal(downloadUrl(data(), {id: 'clashmi'}, {target: 'android-arm64'}),
    data().url + '/download/clashmi/android-arm64');
  assert.equal(downloadUrl(data(), {id: 'x'}, {url: 'https://example.com/app'}), 'https://example.com/app');
  assert.match(terminalCommand({id: 'clashmi'}), /mita-install-linux\.sh clashmi$/);
});

test('Preact renders setup controls and subscription actions', () => {
  const document = installDom();
  const container = document.createElement('div');
  document.body.appendChild(container);
  render(h(SubscriptionView, {data: data({contact_email: 'support@example.com'}), browser: {userAgent: 'Android'}}), container);
  const output = container.outerHTML;
  assert.match(output, /Настройка VPN/);
  assert.match(output, /clientSelect/);
  assert.match(output, /platformSelect/);
  assert.match(output, /support@example.com/);
  assert.match(output, /Другие способы подключения/);
  assert.match(output, /Установить приложение/);
  render(null, container);
});

test('the app picker lists only apps for the chosen platform and restores them on switch', async () => {
  const document = installDom();
  const container = document.createElement('div');
  document.body.appendChild(container);
  render(h(SubscriptionView, {data: data(), browser: {userAgent: 'Mozilla/5.0 (iPhone)'}}), container);
  const appOptions = () => container.querySelector('select').querySelectorAll('option').map(o => o.value);
  const supported = os => catalog.filter(client => client.downloads.some(item => item.os === os)).map(client => client.id);
  assert.deepEqual([...appOptions()].sort(), supported('ios').sort());
  assert.ok(appOptions().length < catalog.length, 'iOS drops desktop-only apps instead of disabling them');
  assert.equal(container.querySelector('select').querySelectorAll('option[disabled]').length, 0);
  const platform = container.querySelectorAll('select')[1];
  platform.value = 'windows';
  platform.dispatchEvent(Object.assign(new CustomEvent('change', {bubbles: true}), {}));
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.deepEqual([...appOptions()].sort(), supported('windows').sort());
  render(null, container);
});

test('copy feedback stays with the current platform and handles clipboard failures', async () => {
  const document = installDom();
  const container = document.createElement('div');
  document.body.appendChild(container);
  const pending = Promise.withResolvers();
  let calls = 0;
  const copy = async () => {
    if (++calls === 1) return pending.promise;
    throw new Error('clipboard unavailable');
  };
  render(h(SubscriptionView, {data: data(), browser: {userAgent: 'Android'}, copy}), container);
  const copyButton = () => container.querySelectorAll('button').find(b => b.textContent.includes('Скопировать ссылку'));
  fire(copyButton(), 'click');
  fire(container.querySelectorAll('select')[1], 'change', {value: 'windows'});
  pending.resolve(true);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(container.querySelector('.feedback'), null);
  fire(copyButton(), 'click');
  await new Promise(resolve => setImmediate(resolve));
  assert.match(container.querySelector('.feedback').textContent, /Не удалось скопировать/);
  render(null, container);
});
