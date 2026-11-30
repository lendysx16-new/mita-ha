// <mita-confirm>: confirmation dialog using the shared Modal content slot.
import {Component, createRef} from './vendor/preact.mjs';
import {PreactElement, html} from './ui.mjs';
import {Modal} from './modal.mjs';

class ConfirmView extends Component {
  state = {title: '', description: '', action: 'Confirm'};
  modal = createRef();
  pending = null;

  ask(title, description, action = 'Confirm') {
    if (this.pending) return Promise.resolve(false);
    return new Promise(resolve => {
      this.pending = resolve;
      this.setState({title, description, action}, () => {
        this.modal.current?.showModal();
      });
    });
  }

  close(value = 'cancel') { this.modal.current?.close(value); }

  closed() {
    const resolve = this.pending;
    this.pending = null;
    resolve?.(this.modal.current?.returnValue === 'ok');
  }

  render({}, {title, description, action}) {
    return html`<${Modal} ref=${this.modal} id="confirmDialog" labelledby="confirmTitle"
      describedby="confirmText" onClose=${() => this.closed()}>
      <div class="modal-content confirm-content">
        <h2 id="confirmTitle">${title || 'Are you sure?'}</h2>
        <p id="confirmText" class="muted">${description}</p>
        <div class="dialog-actions">
          <button type="button" class="btn btn-secondary" autofocus onClick=${() => this.close('cancel')}>Cancel</button>
          <button type="button" class="btn btn-danger" onClick=${() => this.close('ok')}>${action}</button>
        </div>
      </div>
    <//>`;
  }
}

export class MitaConfirm extends PreactElement {
  #view = createRef();
  ask(title, text, action) { return this.#view.current?.ask(title, text, action) || Promise.resolve(false); }
  view() { return html`<${ConfirmView} ref=${this.#view}/>`; }
}

MitaConfirm.define('mita-confirm');
