// Shared Tabler-style Preact form primitives. Native attributes and event handlers
// are forwarded so validation, refs, keyboard behavior and accessibility stay intact.
import {html} from './ui.mjs';

export function Button({children, variant = 'primary', size = '', className = '',
  busy = false, disabled = false, type = 'button', ...attrs}) {
  const classes = ['btn', variant !== 'primary' ? 'btn-' + variant : '', size ? 'btn-' + size : '', className]
    .filter(Boolean).join(' ');
  return html`<button ...${attrs} type=${type} class=${classes} disabled=${disabled || busy}
    aria-busy=${String(busy)}>${children}</button>`;
}

export function Input({as = 'input', label, hint, className = '', inputRef, children, ...attrs}) {
  const controlAttrs = {...attrs, ...(className && label === undefined ? {class: className} : {})};
  const control = as === 'textarea'
    ? html`<textarea ...${controlAttrs} ref=${inputRef}>${children}</textarea>`
    : as === 'select'
      ? html`<select ...${controlAttrs} ref=${inputRef}>${children}</select>`
      : html`<input ...${controlAttrs} ref=${inputRef} />`;
  return label === undefined ? control : html`<label class=${className}>${label}${control}
    ${hint && html`<span class="field-help">${hint}</span>`}</label>`;
}

export function Form({children, className = '', ...attrs}) {
  return html`<form ...${attrs} class=${className}>${children}</form>`;
}
