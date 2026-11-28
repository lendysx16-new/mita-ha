// <mita-traffic>: the Traffic tab (per-user totals and per-device daily charts) as a custom element.
//
// Properties:
//   services  {clock: {parseTime, displayTime, displayRelativeTime}, displayClock() -> string,
//              readTraffic() -> Promise<{users}>,
//              readDaily(username, deviceId or null for the whole account) -> Promise<{days}>}
// Methods:
//   refresh() -> Promise   reload the totals (the panel calls it when the tab opens and while polling)
import {Component, Fragment, createRef} from './vendor/preact.mjs';
import {FALLBACK_CLOCK, PreactElement, TimeToggle, html} from './ui.mjs';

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

export function DailyTrafficChart({days, deviceName}) {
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

function TrafficCells({row, clock}) {
  return html`<${Fragment}>
    <td data-label="Last active"><${TimeToggle} value=${row.last_active} clock=${clock} /></td>
    ${periods.map(([label, key]) => html`<td data-label=${label} key=${key}>
      <div class="traffic-pair"><span>↓ ${row[key + '_down'] || '—'}</span><span>↑ ${row[key + '_up'] || '—'}</span></div>
    </td>`)}
  <//>`;
}

class TrafficHistory extends Component {
  // selected: '' for the whole account, or a device_id.
  state = {selected: this.props.initial || '', days: null, loading: true, error: '', range: 7};
  cache = new Map();

  componentDidMount() {
    this.load();
  }

  select(selected) {
    if (selected === this.state.selected) return;
    this.setState({selected}, () => this.load());
  }

  async load() {
    const {selected} = this.state;
    if (this.cache.has(selected)) {
      this.setState({days: this.cache.get(selected), loading: false, error: ''});
      return;
    }
    this.setState({days: null, loading: true, error: ''});
    try {
      const {days} = await this.props.readDaily(this.props.username, selected || null);
      this.cache.set(selected, days);
      if (this.state.selected === selected) this.setState({days});
    } catch (error) {
      if (this.state.selected === selected) this.setState({error: error.message || 'Unable to load daily traffic.'});
    } finally {
      if (this.state.selected === selected) this.setState({loading: false});
    }
  }

  render({username, devices, close}, {selected, days, loading, error, range}) {
    const device = devices.find(item => item.device_id === selected);
    const subject = device ? username + ' · ' + device.name : username;
    const visibleDays = days?.slice(0, range).reverse();
    return html`<section class="traffic-history">
      <div class="traffic-history-header">
        <div><h3 id="trafficHistoryTitle">Daily traffic · ${subject}</h3>
          <div class="traffic-history-meta">${device ? 'This device' : 'All devices and the legacy credential'} · calendar days (UTC)</div></div>
        <button type="button" class="btn btn-secondary btn-sm" autofocus onClick=${close}>Close</button>
      </div>
      ${devices.length > 0 && html`<div class="traffic-history-tools traffic-history-devices" role="group" aria-label="Device">
        ${[{device_id: '', name: 'All devices'}, ...devices].map(item => html`<button key=${item.device_id || 'all'} type="button"
          class=${'btn btn-sm' + (selected === item.device_id ? '' : ' btn-secondary')}
          aria-pressed=${String(selected === item.device_id)} onClick=${() => this.select(item.device_id)}>${item.name}</button>`)}
      </div>`}
      <div class="traffic-history-tools" role="group" aria-label="Date range">
        ${[7, 30].map(value => html`<button key=${value} type="button"
          class=${'btn btn-sm' + (range === value ? '' : ' btn-secondary')}
          aria-pressed=${String(range === value)} onClick=${() => this.setState({range: value})}>${value} days</button>`)}
      </div>
      ${loading && html`<p class="traffic-history-meta" role="status">Loading daily traffic…</p>`}
      ${error && html`<p class="traffic-history-meta" role="status">${error}
        <button type="button" class="btn btn-secondary btn-sm" onClick=${() => this.load()}>Retry</button></p>`}
      ${visibleDays?.some(day => day.down || day.up)
        ? html`<${DailyTrafficChart} days=${visibleDays} deviceName=${subject} />`
        : days && html`<p class="traffic-history-meta">No traffic recorded in this period.</p>`}
    </section>`;
  }
}

function TrafficUser({user, clock, onHistory}) {
  const devices = (user.children || []).filter(device => device.device_id);
  const open = (event, deviceId = '') => {
    event.stopPropagation();
    onHistory(event.currentTarget, user, deviceId);
  };
  return html`<tr class="traffic-parent-row" onClick=${event => onHistory(event.currentTarget.querySelector('.traffic-user'), user, '')}>
    <td data-label="User">
      <button type="button" class="link-button traffic-user" aria-haspopup="dialog" aria-controls="trafficHistoryDialog"
        title="Daily traffic for all devices" onClick=${event => open(event)}>${user.username}</button>
      ${devices.length > 0 && html`<div class="traffic-devices">
        ${devices.map(device => html`<button type="button" class="traffic-device-badge"
          key=${device.device_id} aria-haspopup="dialog" aria-controls="trafficHistoryDialog"
          onClick=${event => open(event, device.device_id)}>${device.name}</button>`)}
      </div>`}
    </td>
    <${TrafficCells} row=${user} clock=${clock} />
  </tr>`;
}

class TrafficView extends Component {
  state = {users: null, error: '', updated: '', loading: false, history: null};
  dialog = createRef();
  trigger = null;

  async refresh() {
    if (this.state.loading) return;
    const {services} = this.props;
    this.setState({loading: true});
    try {
      const data = await services.readTraffic();
      this.setState({users: data.users || [], error: '', updated: services.displayClock()});
    } catch (error) {
      this.setState({error: error.message || String(error)});
    } finally {
      this.setState({loading: false});
    }
  }

  openHistory(trigger, user, deviceId) {
    if (this.state.history) return;
    this.trigger = trigger;
    const devices = (user.children || []).filter(device => device.device_id)
      .map(({device_id, name}) => ({device_id, name}));
    this.setState({history: {username: user.username, devices, initial: deviceId}},
      () => this.dialog.current?.showModal());
  }

  closed() {
    // The dialog's close event: Escape, the Close button or a programmatic close.
    this.setState({history: null});
    if (this.trigger?.isConnected) this.trigger.focus();
    this.trigger = null;
  }

  render({services}, {users, error, updated, loading, history}) {
    const status = error ? 'Unable to load traffic: ' + error
      : updated ? 'Updated ' + updated + '. Rolling counters from mita.'
      : 'Traffic counters are reported by mita per authenticated user.';
    return html`<section class="card">
        <div class="card-header">
          <div><h2>Traffic</h2><p class="card-subtitle">Per-user transfer totals and last activity. Refreshes every 30 seconds.</p></div>
          <button class="btn btn-secondary" type="button" disabled=${loading} aria-busy=${String(loading)}
            onClick=${() => this.refresh()}>Refresh</button>
        </div>
        <div class="muted traffic-updated" aria-live="polite">${status}</div>
        <div class="table-scroll"><table class="traffic-table">
          <thead><tr><th>User / Device</th><th>Last active</th><th>24 hours</th><th>7 days</th><th>30 days</th></tr></thead>
          <tbody>${users?.length
            ? users.map(user => html`<${TrafficUser} key=${user.username} user=${user} clock=${services.clock}
                onHistory=${(trigger, user, deviceId) => this.openHistory(trigger, user, deviceId)} />`)
            : html`<tr><td colspan="5" class="table-empty">${users ? 'No traffic data yet.' : 'Loading traffic…'}</td></tr>`}</tbody>
        </table></div>
      </section>
      <dialog id="trafficHistoryDialog" ref=${this.dialog} aria-labelledby="trafficHistoryTitle" onClose=${() => this.closed()}>
        ${history && html`<${TrafficHistory} key=${history.username + '/' + history.initial}
          username=${history.username} devices=${history.devices} initial=${history.initial} readDaily=${services.readDaily}
          close=${() => this.dialog.current?.close()} />`}
      </dialog>`;
  }
}

const DEFAULT_SERVICES = {
  clock: FALLBACK_CLOCK,
  displayClock: () => '',
  readTraffic: () => Promise.reject(new Error('The panel is still loading.')),
  readDaily: () => Promise.reject(new Error('The panel is still loading.')),
};

export class MitaTraffic extends PreactElement {
  static properties = ['services'];
  static defaults = {services: DEFAULT_SERVICES};
  #view = createRef();

  refresh() {
    return this.#view.current ? this.#view.current.refresh() : Promise.resolve();
  }

  view({services}) {
    return html`<${TrafficView} ref=${this.#view} services=${{...DEFAULT_SERVICES, ...services}} />`;
  }
}

MitaTraffic.define('mita-traffic');
