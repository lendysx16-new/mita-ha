import test from 'node:test';
import assert from 'node:assert/strict';
import {installDom, fire} from './dom_shim.mjs';

const document = installDom();
await import('../mita/web/assets/confirm.mjs');
const tick = () => new Promise(resolve => setTimeout(resolve, 0));

test('shared modal provides an arbitrary content slot and backdrop dismissal', async () => {
  const view = document.createElement('mita-confirm');
  document.body.appendChild(view);
  const pending = view.ask('Delete outbound?', 'This cannot be undone.', 'Delete');
  await tick();
  const dialog = view.querySelector('dialog');
  assert.equal(dialog.open, true);
  assert.match(dialog.textContent, /Delete outbound\?/);
  assert.match(dialog.textContent, /This cannot be undone/);
  assert.equal(dialog.getAttribute('aria-describedby'), 'confirmText');
  fire(dialog, 'mousedown');
  fire(dialog, 'click');
  assert.equal(await pending, false);
});

test('confirmation and cancellation return explicit decisions', async () => {
  const view = document.createElement('mita-confirm');
  document.body.appendChild(view);
  let pending = view.ask('Restart?', 'Connections may drop.', 'Restart');
  await tick();
  let dialog = view.querySelector('dialog');
  let actions = dialog.querySelectorAll('button');
  fire(actions[1], 'click');
  assert.equal(await pending, true);
  pending = view.ask('Delete?', 'Really?', 'Delete');
  await tick();
  dialog = view.querySelector('dialog');
  actions = dialog.querySelectorAll('button');
  fire(actions[0], 'click');
  assert.equal(await pending, false);
  pending = view.ask('Restart again?', 'Escape should cancel.', 'Restart');
  await tick();
  view.querySelector('dialog').close(); // Native Escape closes with no return value.
  assert.equal(await pending, false, 'a previous confirmation must not make Escape confirm');
});

test('a concurrent question and disconnect both cancel safely', async () => {
  const view = document.createElement('mita-confirm');
  document.body.appendChild(view);
  const first = view.ask('First?', 'Original action');
  assert.equal(await view.ask('Second?', 'Other action'), false);
  await tick();
  assert.match(view.querySelector('dialog').textContent, /Original action/);
  view.remove();
  view.disconnectedCallback();
  assert.equal(await first, false);
});
