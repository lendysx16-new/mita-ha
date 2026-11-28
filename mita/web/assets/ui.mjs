// Shared pieces for the admin panel's Preact views.
import {Component, h, render} from './vendor/preact.mjs';
import htm from './vendor/htm.mjs';

export const html = htm.bind(h);

/**
 * Base class for the panel's <mita-*> custom elements. Each declares `static properties`
 * (names) and `static defaults`, and implements `view(props)`; setting a property re-renders
 * the Preact view into the element's light DOM, so the page's design tokens and dark mode apply.
 */
export class PreactElement extends HTMLElement {
  static properties = [];
  static defaults = {};
  #props;

  constructor() {
    super();
    this.#props = {...this.constructor.defaults};
    for (const name of this.constructor.properties) {
      // A value assigned before the element was upgraded is an own property that hides the setter.
      if (Object.hasOwn(this, name)) {
        const value = this[name];
        delete this[name];
        this.#props[name] = value;
      }
    }
  }

  connectedCallback() { this.update(); }
  disconnectedCallback() { render(null, this); }
  get props() { return this.#props; }

  update() {
    if (this.isConnected) render(this.view(this.#props), this);
  }

  emit(type, detail) {
    this.dispatchEvent(new CustomEvent(type, {bubbles: true, detail}));
  }

  static define(tag) {
    for (const name of this.properties) {
      Object.defineProperty(this.prototype, name, {
        configurable: true,
        get() { return this.props[name]; },
        set(value) { this.props[name] = value; this.update(); },
      });
    }
    if (!customElements.get(tag)) customElements.define(tag, this);
  }
}

/** A timestamp shown as relative time; clicking switches to the absolute time and back. */
export class TimeToggle extends Component {
  state = {absolute: false};

  render({value, clock}, {absolute}) {
    if (clock.parseTime(value) === null) return value && value !== '-' ? value : '—';
    return html`<button type="button" class="timestamp-toggle"
      title=${absolute ? 'Show relative time' : clock.displayTime(value)}
      onClick=${event => { event.stopPropagation(); this.setState(state => ({absolute: !state.absolute})); }}
    >${absolute ? clock.displayTime(value) : clock.displayRelativeTime(value)}</button>`;
  }
}

export const FALLBACK_CLOCK = {parseTime: () => null, displayTime: String, displayRelativeTime: String};
