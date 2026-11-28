import {Component, Fragment, h, render} from './vendor/preact.mjs';
import htm from './vendor/htm.mjs';

const html = htm.bind(h);
const periods = [['24 hours', 'day'], ['7 days', 'week'], ['30 days', 'month']];

class TrafficTime extends Component {
  state = {absolute: false};

  render({value, clock}, {absolute}) {
    if (clock.parseTime(value) === null) return value && value !== '-' ? value : '—';
    return html`<button type="button" class="timestamp-toggle"
      title=${absolute ? 'Show relative time' : clock.displayTime(value)}
      onClick=${() => this.setState(state => ({absolute: !state.absolute}))}
    >${absolute ? clock.displayTime(value) : clock.displayRelativeTime(value)}</button>`;
  }
}

function TrafficCells({row, clock}) {
  return html`<${Fragment}>
    <td data-label="Last active"><${TrafficTime} value=${row.last_active} clock=${clock} /></td>
    ${periods.map(([label, key]) => html`<td data-label=${label} key=${key}>
      <div class="traffic-pair"><span>↓ ${row[key + '_down'] || '—'}</span><span>↑ ${row[key + '_up'] || '—'}</span></div>
    </td>`)}
  <//>`;
}

class TrafficUser extends Component {
  state = {open: false};

  render({user, clock}, {open}) {
    const children = user.children || [];
    return html`<${Fragment}>
      <tr class="traffic-parent-row">
        <td data-label="User">
          <button type="button" class=${'traffic-toggle' + (open ? ' open' : '')}
            aria-expanded=${String(open)} disabled=${!children.length}
            onClick=${() => this.setState(state => ({open: !state.open}))}>
            <span class="chevron" aria-hidden="true">›</span><span>${user.username}</span><span class="traffic-count">${children.length}</span>
          </button>
        </td>
        <${TrafficCells} row=${user} clock=${clock} />
      </tr>
      ${children.map(device => html`<tr class="child-row" key=${device.device_id || device.username || device.name} hidden=${!open}>
        <td data-label="Device">${device.name}${device.kind === 'legacy' && html` <span class="muted">(legacy)</span>`}</td>
        <${TrafficCells} row=${device} clock=${clock} />
      </tr>`)}
    <//>`;
  }
}

export function renderTrafficRows(tableBody, users, clock) {
  render(users.length
    ? users.map(user => html`<${TrafficUser} key=${user.username} user=${user} clock=${clock} />`)
    : html`<tr><td colspan="5" class="table-empty">No traffic data yet.</td></tr>`, tableBody);
}
