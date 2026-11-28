import {Component, Fragment, h, render} from './vendor/preact.mjs';
import htm from './vendor/htm.mjs';

const html = htm.bind(h);
const periods = [['24 hours', 'day'], ['7 days', 'week'], ['30 days', 'month']];
const shortDate = new Intl.DateTimeFormat(undefined, {day: 'numeric', month: 'short', timeZone: 'UTC'});
const byteNumber = new Intl.NumberFormat(undefined, {maximumFractionDigits: 1});

function formatBytes(bytes) {
  let value = bytes;
  let unit = 0;
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit++;
  }
  return byteNumber.format(value) + ' ' + units[unit];
}

function DailyTrafficChart({days, deviceName}) {
  const peak = Math.max(4, ...days.flatMap(day => [day.down, day.up]));
  const magnitude = 10 ** Math.floor(Math.log10(peak / 4));
  const step = [1, 2, 5, 10].find(factor => factor * magnitude * 4 >= peak) * magnitude;
  const ticks = [0, 1, 2, 3, 4];
  return html`
    <div class="traffic-legend" aria-hidden="true">
      <span><i></i> Download</span><span><i class="traffic-upload"></i> Upload</span>
    </div>
    <div class="traffic-series-scroll">
      <div class="traffic-chart" style=${{'--days': days.length}} role="group" aria-label=${'Daily traffic for ' + deviceName + ' (UTC)'}>
        <div class="traffic-axis" aria-hidden="true">
          ${ticks.map(level => html`<span key=${level} style=${{'--level': level * 25 + '%'}}>${formatBytes(step * level)}</span>`)}
        </div>
        <div class="traffic-plot">
          ${ticks.map(level => html`<span key=${level} class="traffic-gridline" style=${{'--fraction': level / 4}} aria-hidden="true"></span>`)}
          ${days.map(day => html`<div class="traffic-day" key=${day.date}>
            <div class="traffic-day-bars">
              ${[['Download', day.down], ['Upload', day.up]].map(([label, bytes]) => html`<button key=${label}
                type="button" class=${'traffic-bar' + (label === 'Upload' ? ' traffic-upload' : '')}
                aria-label=${day.date + ' UTC, ' + label + ': ' + formatBytes(bytes)}
                data-value=${formatBytes(bytes)} style=${{'--bar-height': bytes / (step * 4) * 100 + '%'}}></button>`)}
            </div>
            <time class="traffic-day-label" dateTime=${day.date}>${shortDate.format(new Date(day.date + 'T00:00:00Z'))}</time>
          </div>`)}
        </div>
      </div>
    </div>`;
}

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

class TrafficDevice extends Component {
  state = {open: false, days: null, loading: false, error: '', range: 7};

  async load() {
    if (this.state.loading) return;
    this.setState({loading: true, error: ''});
    try {
      const {days} = await this.props.readDaily(this.props.username, this.props.device.device_id);
      this.setState({days});
    } catch (error) {
      this.setState({error: error.message || 'Unable to load daily traffic.'});
    } finally {
      this.setState({loading: false});
    }
  }

  toggle() {
    const open = !this.state.open;
    this.setState({open});
    if (open) this.load();
  }

  render({username, device, clock, visible}, {open, days, loading, error, range}) {
    const historyId = 'daily-traffic-' + username + '-' + device.device_id;
    const visibleDays = days?.slice(0, range).reverse();
    return html`<${Fragment}>
      <tr class="child-row" hidden=${!visible}>
        <td data-label="Device"><div class="traffic-device-name">
          <span>${device.name}${device.kind === 'legacy' && html` <span class="muted">(legacy)</span>`}</span>
          ${device.device_id && html`<button type="button" class="btn btn-secondary btn-sm"
            aria-expanded=${String(open)} aria-controls=${historyId}
            aria-label=${'Daily traffic for ' + device.name} onClick=${() => this.toggle()}>By day</button>`}
        </div></td>
        <${TrafficCells} row=${device} clock=${clock} />
      </tr>
      ${device.device_id && html`<tr class="traffic-history-row" id=${historyId} hidden=${!visible || !open}>
        <td colSpan="5">
          ${open && html`<section class="traffic-history" aria-label=${'Daily traffic for ' + device.name}>
            <div class="traffic-history-header">
              <div><h3>Daily traffic · ${device.name}</h3><div class="traffic-history-meta">Calendar days (UTC)</div></div>
              <div class="traffic-history-tools" role="group" aria-label="Date range">
                ${[7, 30].map(value => html`<button key=${value} type="button"
                  class=${'btn btn-sm' + (range === value ? '' : ' btn-secondary')}
                  aria-pressed=${String(range === value)} onClick=${() => this.setState({range: value})}>${value} days</button>`)}
              </div>
            </div>
            ${loading && html`<p class="traffic-history-meta" role="status">Loading daily traffic…</p>`}
            ${error && html`<p class="traffic-history-meta" role="status">${error}
              <button type="button" class="btn btn-secondary btn-sm" onClick=${() => this.load()}>Retry</button></p>`}
            ${visibleDays?.some(day => day.down || day.up)
              ? html`<${DailyTrafficChart} days=${visibleDays} deviceName=${device.name} />`
              : days && html`<p class="traffic-history-meta">No traffic recorded in this period.</p>`}
          </section>`}
        </td>
      </tr>`}
    <//>`;
  }
}

class TrafficUser extends Component {
  state = {open: false};

  render({user, clock, readDaily}, {open}) {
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
      ${children.map(device => html`<${TrafficDevice} key=${device.device_id || device.username || device.name}
        username=${user.username} device=${device} clock=${clock} visible=${open} readDaily=${readDaily} />`)}
    <//>`;
  }
}

export function renderTrafficRows(tableBody, users, clock, readDaily) {
  render(users.length
    ? users.map(user => html`<${TrafficUser} key=${user.username} user=${user} clock=${clock} readDaily=${readDaily} />`)
    : html`<tr><td colspan="5" class="table-empty">No traffic data yet.</td></tr>`, tableBody);
}
