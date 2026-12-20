// Shared native-dialog wrapper for Preact views. `children` is the content slot.
// All dialogs use the same Escape, backdrop, close and focus behavior.
import {useImperativeHandle, useRef} from './vendor/hooks.mjs';
import {html} from './ui.mjs';

export function Modal({modalRef, id, className = '', labelledby, describedby, onClose, children}) {
  const dialog = useRef(null);
  const backdropDown = useRef(false);

  function close(value) {
    if (!dialog.current) return;
    if (value !== undefined) dialog.current.returnValue = value;
    dialog.current.close();
  }

  useImperativeHandle(modalRef, () => ({
    showModal() {
      if (!dialog.current) return;
      backdropDown.current = false;
      dialog.current.returnValue = '';
      dialog.current.showModal();
    },
    close,
    get returnValue() { return dialog.current?.returnValue || ''; },
  }), []);

  return html`<dialog id=${id} ref=${dialog} class=${'mita-modal ' + className}
    aria-labelledby=${labelledby} aria-describedby=${describedby} onClose=${onClose}
    onMouseDown=${event => { backdropDown.current = event.target === event.currentTarget; }}
    onClick=${event => {
      if (backdropDown.current && event.target === event.currentTarget) close();
      backdropDown.current = false;
    }}>${children}</dialog>`;
}
