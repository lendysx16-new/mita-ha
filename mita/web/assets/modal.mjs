// Shared native-dialog wrapper for Preact views. `children` is the content slot.
// All dialogs use the same Escape, backdrop, close and focus behavior.
import {Component, createRef} from './vendor/preact.mjs';
import {html} from './ui.mjs';

export class Modal extends Component {
  dialog = createRef();
  backdropDown = false;

  showModal() {
    if (!this.dialog.current) return;
    this.dialog.current.returnValue = '';
    this.dialog.current.showModal();
  }

  close(value) {
    if (!this.dialog.current) return;
    if (value !== undefined) this.dialog.current.returnValue = value;
    this.dialog.current.close();
  }

  get returnValue() { return this.dialog.current?.returnValue || ''; }

  render({id, className = '', labelledby, describedby, onClose, children}) {
    return html`<dialog id=${id} ref=${this.dialog} class=${'mita-modal ' + className}
      aria-labelledby=${labelledby} aria-describedby=${describedby} onClose=${onClose}
      onMouseDown=${event => { this.backdropDown = event.target === event.currentTarget; }}
      onClick=${event => {
        if (this.backdropDown && event.target === event.currentTarget) this.close();
        this.backdropDown = false;
      }}>${children}</dialog>`;
  }
}
