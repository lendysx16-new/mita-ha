// <mita-confirm>: confirmation dialog using the shared Modal content slot.
import {useState, useRef, useLayoutEffect, useImperativeHandle} from './vendor/hooks.mjs';
import {createRef} from './vendor/preact.mjs';
import {PreactElement, html} from './ui.mjs';
import {Modal} from './modal.mjs';
import {Button} from './components.mjs';

function ConfirmView({askRef}) {
  const [question, setQuestion] = useState(null);
  const modal = useRef(null);
  const pending = useRef(null);

  useImperativeHandle(askRef, () => (title, description, action = 'Confirm') => {
    if (pending.current) return Promise.resolve(false);
    return new Promise(resolve => {
      pending.current = resolve;
      setQuestion({title, description, action});
    });
  }, []);

  useLayoutEffect(() => {
    if (question) modal.current?.showModal();
  }, [question]);
  useLayoutEffect(() => () => pending.current?.(false), []);

  function closed() {
    pending.current?.(modal.current?.returnValue === 'ok');
    pending.current = null;
    setQuestion(null);
  }

  const {title, description, action} = question || {};
  return html`<${Modal} modalRef=${modal} id="confirmDialog" labelledby="confirmTitle"
    describedby="confirmText" onClose=${closed}>
    <div class="modal-content confirm-content">
      <h2 id="confirmTitle">${title || 'Are you sure?'}</h2>
      <p id="confirmText" class="muted">${description}</p>
      <div class="dialog-actions">
        <${Button} variant="secondary" autofocus onClick=${() => modal.current?.close('cancel')}>Cancel<//>
        <${Button} variant="danger" onClick=${() => modal.current?.close('ok')}>${action}<//>
      </div>
    </div>
  <//>`;
}

export class MitaConfirm extends PreactElement {
  #view = createRef();
  ask(title, text, action) { return this.#view.current?.(title, text, action) || Promise.resolve(false); }
  view() { return html`<${ConfirmView} askRef=${this.#view}/>`; }
}

MitaConfirm.define('mita-confirm');
