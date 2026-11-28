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

class TrafficHistory extends Component {
  state = {days: null, loading: true, error: '', range: 7};

  componentDidMount() {
    this.load();
  }

  async load() {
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

  render({device, close}, {days, loading, error, range}) {
    const visibleDays = days?.slice(0, range).reverse();
    return html`<section class="traffic-history">
      <div class="traffic-history-header">
        <div><h3 id="trafficHistoryTitle">Daily traffic · ${device.name}</h3><div class="traffic-history-meta">Calendar days (UTC)</div></div>
        <button type="button" class="btn btn-secondary btn-sm" autofocus onClick=${close}>Close</button>
      </div>
      <div class="traffic-history-tools" role="group" aria-label="Date range">
        ${[7, 30].map(value => html`<button key=${value} type="button"
          class=${'btn btn-sm' + (range === value ? '' : ' btn-secondary')}
          aria-pressed=${String(range === value)} onClick=${() => this.setState({range: value})}>${value} days</button>`)}
      </div>
      ${loading && html`<p class="traffic-history-meta" role="status">Loading daily traffic…</p>`}
      ${error && html`<p class="traffic-history-meta" role="status">${error}
        <button type="button" class="btn btn-secondary btn-sm" onClick=${() => this.load()}>Retry</button></p>`}
      ${visibleDays?.some(day => day.down || day.up)
        ? html`<${DailyTrafficChart} days=${visibleDays} deviceName=${device.name} />`
        : days && html`<p class="traffic-history-meta">No traffic recorded in this period.</p>`}
    </section>`;
  }
}

function openTrafficHistory(dialog, trigger, username, device, readDaily) {
  const finish = () => {
    if (dialog.open) return;
    dialog.onclose = null;
    render(null, dialog);
    if (trigger.isConnected) trigger.focus();
  };
  const close = () => {
    dialog.close();
    finish();
  };
  render(html`<${TrafficHistory} username=${username} device=${device} readDaily=${readDaily} close=${close} />`, dialog);
  dialog.onclose = finish;
  dialog.showModal();
}

function TrafficUser({user, clock, readDaily, dialog}) {
  const devices = (user.children || []).filter(device => device.device_id);
  return html`<tr class="traffic-parent-row">
    <td data-label="User">
      <strong>${user.username}</strong>
      ${devices.length > 0 && html`<div class="traffic-devices">
        ${devices.map(device => html`<button type="button" class="traffic-device-badge"
          key=${device.device_id} aria-haspopup="dialog" aria-controls="trafficHistoryDialog"
          onClick=${event => openTrafficHistory(dialog, event.currentTarget, user.username, device, readDaily)}>${device.name}</button>`)}
      </div>`}
    </td>
    <${TrafficCells} row=${user} clock=${clock} />
  </tr>`;
}

export function renderTrafficRows(tableBody, users, clock, readDaily, dialog) {
  render(users.length
    ? users.map(user => html`<${TrafficUser} key=${user.username} user=${user} clock=${clock} readDaily=${readDaily} dialog=${dialog} />`)
    : html`<tr><td colspan="5" class="table-empty">No traffic data yet.</td></tr>`, tableBody);
}
