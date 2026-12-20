// A minimal DOM, just enough for Preact 10 and custom elements in Node tests (no jsdom dependency).
const VOID = new Set(['input', 'br', 'img', 'hr', 'meta', 'link']);
const escapeText = value => String(value).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
const escapeAttr = value => escapeText(value).replace(/"/g, '&quot;');

class Node {
  constructor(nodeType) {
    this.nodeType = nodeType;
    this.parentNode = null;
    this.childNodes = [];
  }
  get firstChild() { return this.childNodes[0] || null; }
  get nextSibling() {
    const siblings = this.parentNode?.childNodes || [];
    return siblings[siblings.indexOf(this) + 1] || null;
  }
  get isConnected() {
    let node = this;
    while (node.parentNode) node = node.parentNode;
    return node === globalThis.document;
  }
  insertBefore(child, ref) {
    if (child.parentNode) child.parentNode.removeChild(child);
    const index = ref ? this.childNodes.indexOf(ref) : -1;
    if (index < 0) this.childNodes.push(child); else this.childNodes.splice(index, 0, child);
    child.parentNode = this;
    if (child.isConnected) connectTree(child);
    return child;
  }
  appendChild(child) { return this.insertBefore(child, null); }
  removeChild(child) {
    this.childNodes.splice(this.childNodes.indexOf(child), 1);
    child.parentNode = null;
    return child;
  }
  remove() { this.parentNode?.removeChild(this); }
}

function connectTree(node) {
  if (node.connectedCallback && !node._connected) {
    node._connected = true;
    node.connectedCallback();
  }
  node.childNodes.forEach(connectTree);
}

class Text extends Node {
  constructor(data) { super(3); this.data = String(data); }
  get textContent() { return this.data; }
  get outerHTML() { return escapeText(this.data); }
}

class Element extends Node {
  constructor(localName) {
    super(1);
    this.localName = localName;
    this.nodeName = localName.toUpperCase();
    this.namespaceURI = 'http://www.w3.org/1999/xhtml';
    this.attributes = new Map();
    this.listeners = {};
    this.style = {cssText: '', setProperty(name, value) { this[name] = value; }};
    // Reflected properties Preact assigns directly ("name in dom").
    this.value = '';
    this.checked = false;
    this.disabled = false;
    this.hidden = false;
    this.focused = false;
    // Preact lowercases event names only when the matching on* property exists.
    for (const type of ['click', 'input', 'change', 'submit', 'close', 'mousedown', 'pointerdown', 'pointermove', 'pointerup', 'pointercancel']) this['on' + type] = null;
  }
  setAttribute(name, value) { this.attributes.set(name, String(value)); }
  getAttribute(name) { return this.attributes.has(name) ? this.attributes.get(name) : null; }
  removeAttribute(name) { this.attributes.delete(name); }
  addEventListener(type, handler) { (this.listeners[type] ||= []).push(handler); }
  removeEventListener(type, handler) {
    this.listeners[type] = (this.listeners[type] || []).filter(item => item !== handler);
  }
  dispatchEvent(event) {
    let node = this;
    event.target ||= this;
    while (node) {
      event.currentTarget = node;
      for (const handler of node.listeners?.[event.type] || []) handler.call(node, event);
      if (!event.bubbles || event.stopped) break;
      node = node.parentNode;
    }
    return !event.defaultPrevented;
  }
  focus() { this.focused = true; }
  // <dialog>
  showModal() { this.open = true; }
  close() {
    if (!this.open) return;
    this.open = false;
    this.dispatchEvent(new CustomEvent('close'));
  }
  scrollIntoView() {}
  get textContent() { return this.childNodes.map(node => node.textContent).join(''); }
  set textContent(value) {
    this.childNodes.forEach(node => { node.parentNode = null; });
    this.childNodes = value ? [new Text(value)] : [];
  }
  get innerHTML() { return this.childNodes.map(node => node.outerHTML).join(''); }
  set innerHTML(value) { this.textContent = value; }
  get outerHTML() {
    const attrs = [...this.attributes].map(([k, v]) => ` ${k}="${escapeAttr(v)}"`);
    for (const flag of ['checked', 'disabled', 'hidden']) if (this[flag]) attrs.push(' ' + flag);
    if (this.value !== '' && this.localName === 'input') attrs.push(` value="${escapeAttr(this.value)}"`);
    const open = `<${this.localName}${attrs.join('')}>`;
    return VOID.has(this.localName) ? open : open + this.innerHTML + `</${this.localName}>`;
  }
  querySelectorAll(selector) {
    const match = compile(selector);
    const found = [];
    const walk = node => node.childNodes.forEach(child => {
      if (child.nodeType === 1) {
        if (match(child)) found.push(child);
        walk(child);
      }
    });
    walk(this);
    return found;
  }
  querySelector(selector) { return this.querySelectorAll(selector)[0] || null; }
}

// Supports "tag", ".class", "[name=value]" and combinations like "button.btn" (no descendant combinators).
function compile(selector) {
  const tag = /^[a-z][a-z0-9-]*/.exec(selector)?.[0];
  const classes = [...selector.matchAll(/\.([\w-]+)/g)].map(m => m[1]);
  const attrs = [...selector.matchAll(/\[([\w-]+)(?:="([^"]*)")?\]/g)].map(m => [m[1], m[2]]);
  return el => (!tag || el.localName === tag)
    && classes.every(name => (el.getAttribute('class') || '').split(/\s+/).includes(name))
    && attrs.every(([name, value]) => value === undefined ? el.getAttribute(name) !== null : el.getAttribute(name) === value);
}

class HTMLElement extends Element {
  constructor() { super(HTMLElement._pending || 'div'); }
}

const registry = new Map();
const customElements = {
  define(name, ctor) { registry.set(name, ctor); },
  get(name) { return registry.get(name); },
  whenDefined: async () => {},
};

class Document extends Element {
  constructor() {
    super('#document');
    this.nodeType = 9;
    this.documentElement = new Element('html');
    this.body = new Element('body');
    this.documentElement.appendChild(this.body);
    this.childNodes = [this.documentElement];
    this.documentElement.parentNode = this;
  }
  createElement(name) {
    const ctor = registry.get(name);
    if (!ctor) return new Element(name);
    HTMLElement._pending = name;
    try { return new ctor(); } finally { HTMLElement._pending = null; }
  }
  createElementNS(_ns, name) { return this.createElement(name); }
  createTextNode(data) { return new Text(data); }
}

class CustomEvent {
  constructor(type, init = {}) {
    this.type = type;
    this.bubbles = !!init.bubbles;
    this.detail = init.detail;
    this.defaultPrevented = false;
  }
  preventDefault() { this.defaultPrevented = true; }
  stopPropagation() { this.stopped = true; }
}

export function installDom() {
  Object.assign(globalThis, {document: new Document(), HTMLElement, customElements, CustomEvent});
  return globalThis.document;
}

/** Fire an event the way a browser would, after setting the given properties on the target. */
export function fire(element, type, props = {}) {
  Object.assign(element, props);
  const event = new CustomEvent(type, {bubbles: true});
  element.dispatchEvent(event);
  return event;
}
