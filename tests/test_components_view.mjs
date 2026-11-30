import test from 'node:test';
import assert from 'node:assert/strict';
import {installDom, fire} from './dom_shim.mjs';

const document = installDom();
const {render, createRef} = await import('../mita/web/assets/vendor/preact.mjs');
const {html} = await import('../mita/web/assets/ui.mjs');
const {Button, Form, Input} = await import('../mita/web/assets/components.mjs');

test('shared Button handles type, variants, attributes and busy states', () => {
  const root = document.createElement('div');
  let clicks = 0;
  render(html`<${Button} variant="secondary" size="sm" className="special" type="submit"
    aria-label="Save" onClick=${() => clicks++}>Save<//>`, root);
  const button = root.querySelector('button');
  assert.equal(button.getAttribute('type'), 'submit');
  assert.equal(button.getAttribute('class'), 'btn btn-secondary btn-sm special');
  assert.equal(button.getAttribute('aria-label'), 'Save');
  fire(button, 'click');
  assert.equal(clicks, 1);
  render(html`<${Button} busy=${true}>Save<//>`, root);
  assert.equal(root.querySelector('button').disabled, true);
  assert.equal(root.querySelector('button').getAttribute('aria-busy'), 'true');
});

test('shared Input renders all three native field types and forwards native refs', () => {
  const root = document.createElement('div');
  const focus = createRef();
  const values = [];
  render(html`<div>
    <${Input} inputRef=${focus} label="Name" hint="Required" className="span-2" name="name"
      value="Москва" onInput=${e => values.push(e.currentTarget.value)} />
    <${Input} as="textarea" name="note" value="Hello" rows="3" />
    <${Input} as="select" name="region" value="eu">
      <option value="us">US</option><option value="eu">EU</option><//>
  </div>`, root);
  const input = root.querySelector('input');
  assert.equal(focus.current, input);
  assert.equal(input.value, 'Москва');
  assert.match(root.textContent, /NameRequired/);
  assert.equal(input.parentNode.getAttribute('class'), 'span-2');
  assert.equal(root.querySelector('textarea').value, 'Hello');
  assert.equal(root.querySelector('select').value, 'eu');
  fire(input, 'input', {value: 'Киев'});
  assert.deepEqual(values, ['Киев']);
});

test('shared Form preserves submit and native attributes', () => {
  const root = document.createElement('div');
  let submits = 0;
  render(html`<${Form} className="editor-form" autocomplete="off" onSubmit=${e => { e.preventDefault(); submits++; }}>
    <${Input} name="title" required value="Rule" /><${Button} type="submit">Save<//>
  <//>`, root);
  const form = root.querySelector('form');
  assert.equal(form.getAttribute('class'), 'editor-form');
  assert.equal(form.getAttribute('autocomplete'), 'off');
  assert.equal(form.querySelector('input').value, 'Rule');
  fire(form, 'submit');
  assert.equal(submits, 1);
});
