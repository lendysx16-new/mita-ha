// <mita-traffic>: the Traffic tab (per-user totals and per-device daily charts) as a custom element.
//
// Properties:
//   services  {clock: {parseTime, displayTime, displayRelativeTime}, displayClock() -> string,
//              readTraffic() -> Promise<{users}>,
//              readHistory(username, deviceId or null for the whole account) -> Promise<{buckets}>}
// Methods:
//   refresh() -> Promise   reload the totals (the panel calls it when the tab opens and while polling)
import {Fragment, createRef} from './vendor/preact.mjs';
import {FALLBACK_CLOCK, PreactElement, TimeToggle, html} from './ui.mjs';
import {useState, useRef, useLayoutEffect, useImperativeHandle} from './vendor/hooks.mjs';
import {QueryClient, useQuery} from './vendor/query.mjs';
import {Modal} from './modal.mjs';
import {Button} from './components.mjs';

const periods = [['24 hours', 'day'], ['7 days', 'week'], ['30 days', 'month']];
const DAY_MS = 24 * 60 * 60 * 1000;
// No timeZone option: dates follow the browser, like every other time in the panel.
const shortDate = new Intl.DateTimeFormat(undefined, {day: 'numeric', month: 'short'});
const longDate = new Intl.DateTimeFormat(undefined, {weekday: 'short', day: 'numeric', month: 'long'});
const byteNumber = new Intl.NumberFormat(undefined, {maximumFractionDigits: 1});
const timeZone = new Intl.DateTimeFormat().resolvedOptions().timeZone;

export function formatBytes(bytes) {
  let value = bytes;
  let unit = 0;
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit++;
  }
  return byteNumber.format(value) + ' ' + units[unit];
}

const pad = number => String(number).padStart(2, '0');
export const localDayKey = date => date.getFullYear() + '-' + pad(date.getMonth() + 1) + '-' + pad(date.getDate());

/**
 * Group history buckets ({start, width, down, up}) into the last `count` calendar days of the
 * browser's time zone, newest first. Hourly buckets land on their exact local day; a UTC-day
 * bucket (Mieru's history older than 8 days) lands on the local day containing its midpoint.
 */
export function groupByLocalDay(buckets, count, now = new Date()) {
  const days = [];
  const byKey = new Map();
  for (let ago = 0; ago < count; ago++) {
    const date = new Date(now.getFullYear(), now.getMonth(), now.getDate() - ago);
    const day = {key: localDayKey(date), date, down: 0, up: 0};
    byKey.set(day.key, day);
    days.push(day);
  }
  for (const bucket of buckets) {
    const at = bucket.width >= DAY_MS ? bucket.start + bucket.width / 2 : bucket.start;
    const day = byKey.get(localDayKey(new Date(at)));
    if (day) {
      day.down += bucket.down;
      day.up += bucket.up;
    }
  }
  return days;
}

/** Bars for each day, oldest first. Always the same size, so loading never resizes the dialog. */
export function DailyTrafficChart({days, label, empty}) {
  const peak = Math.max(4, ...days.flatMap(day => [day.down, day.up]));
  const magnitude = 10 ** Math.floor(Math.log10(peak / 4));
  const step = [1, 2, 5, 10].find(factor => factor * magnitude * 4 >= peak) * magnitude;
  const ticks = [0, 1, 2, 3, 4];
  const every = days.length > 14 ? 7 : 1;  // weekly date labels fit even on a phone without scrolling
  return html`<div class="traffic-chart" style=${{'--days': days.length}} role="group" aria-label=${label}>
    <div class="traffic-axis" aria-hidden="true">
      ${ticks.map(level => html`<span key=${level} style=${{'--level': level * 25 + '%'}}>${empty ? '' : formatBytes(step * level)}</span>`)}
    </div>
    <div class="traffic-plot">
      ${ticks.map(level => html`<span key=${level} class="traffic-gridline" style=${{'--fraction': level / 4}} aria-hidden="true"></span>`)}
      ${days.map((day, index) => html`<div class="traffic-day" key=${day.key}>
        <div class="traffic-day-bars">
          ${!empty && [['Download', day.down], ['Upload', day.up]].map(([kind, bytes]) => html`<button key=${kind}
            type="button" class=${'traffic-bar' + (kind === 'Upload' ? ' traffic-upload' : '')}
            aria-label=${longDate.format(day.date) + ', ' + kind + ': ' + formatBytes(bytes)}
            data-value=${formatBytes(bytes)} style=${{'--bar-height': bytes / (step * 4) * 100 + '%'}}></button>`)}
        </div>
        <time class="traffic-day-label" dateTime=${day.key}>${(days.length - 1 - index) % every === 0 ? shortDate.format(day.date) : ''}</time>
      </div>`)}
    </div>
    ${empty && html`<div class="traffic-chart-state" role="status">${empty}</div>`}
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

function TrafficHistory({username, devices, initial, readHistory, close}) {
  const [selected, select] = useState(initial || '');
  const [range, setRange] = useState(7);
  // Keep the cache only for this dialog, including switches between devices.
  const [client] = useState(() => new QueryClient());
  const {data: buckets, isPending: loading, error, refetch} = useQuery({
    queryKey: ['history', username, selected],
    queryFn: async () => (await readHistory(username, selected || null)).buckets || [],
    staleTime: Infinity, gcTime: Infinity, retry: false,
  }, client);
  const device = devices.find(item => item.device_id === selected);
  const subject = device ? username + ' · ' + device.name : username;
  const days = groupByLocalDay(buckets || [], range).reverse();
  const empty = error ? html`<span>${error.message || 'Unable to load traffic.'}</span> <${Button} variant="secondary" size="sm"
      onClick=${() => refetch()}>Retry<//>`
    : loading ? 'Loading…' : days.some(day => day.down || day.up) ? '' : 'No traffic in this period';
  const segment = (active, label, onClick, key) => html`<${Button} key=${key} size="sm"
    variant=${active ? 'primary' : 'secondary'} aria-pressed=${String(active)} onClick=${onClick}>${label}<//>`;
  return html`<section class="traffic-history">
    <div class="traffic-history-header">
      <div><h3 id="trafficHistoryTitle">Daily traffic · ${subject}</h3>
        <div class="traffic-history-meta">${device ? 'This device' : 'All devices and the legacy credential'} · calendar days in ${timeZone}</div></div>
      <${Button} variant="secondary" size="sm" autofocus onClick=${close}>Close<//>
    </div>
    ${devices.length > 0 && html`<div class="traffic-history-tools traffic-history-devices" role="group" aria-label="Device">
      ${[{device_id: '', name: 'All devices'}, ...devices].map(item => segment(selected === item.device_id, item.name,
        () => select(item.device_id), item.device_id || 'all'))}
    </div>`}
    <div class="traffic-history-bar">
      <div class="traffic-history-tools" role="group" aria-label="Date range">
        ${[7, 30].map(value => segment(range === value, value + ' days', () => setRange(value), value))}
      </div>
      <div class="traffic-legend" aria-hidden="true">
        <span><i></i> Download</span><span><i class="traffic-upload"></i> Upload</span>
      </div>
    </div>
    <${DailyTrafficChart} days=${days} label=${'Daily traffic for ' + subject} empty=${empty} />
  </section>`;
}

export const ONLINE_MS = 2 * 60 * 1000;

/** A device counts as online when its last activity is under two minutes old. */
export function isOnline(lastActive, clock, now = Date.now()) {
  const time = clock.parseTime(lastActive);
  return Number.isFinite(time) && now - time < ONLINE_MS;
}

function TrafficUser({user, clock, onHistory}) {
  const now = Date.now();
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
        ${devices.map(device => {
          const online = isOnline(device.last_active, clock, now);
          const seen = !Number.isFinite(clock.parseTime(device.last_active)) ? 'no activity yet'
            : 'last activity ' + clock.displayRelativeTime(device.last_active);
          return html`<button type="button" class=${'traffic-device-badge' + (online ? ' online' : '')}
            key=${device.device_id} aria-haspopup="dialog" aria-controls="trafficHistoryDialog"
            title=${(online ? 'Online' : 'Offline') + ' · ' + seen}
            onClick=${event => open(event, device.device_id)}><span class="presence-dot" aria-hidden="true"></span>${device.name}
            <span class="sr-only">${online ? ', online' : ', offline'}</span></button>`;
        })}
      </div>`}
    </td>
    <${TrafficCells} row=${user} clock=${clock} />
  </tr>`;
}

function TrafficView({services, refreshRef}) {
  const [client] = useState(() => new QueryClient());
  const {data, error, isFetching: loading, refetch} = useQuery({
    queryKey: ['traffic'],
    queryFn: async () => {
      const result = await services.readTraffic();
      return {users: result.users || [], updated: services.displayClock()};
    },
    // The shell triggers refresh only on the active tab.
    enabled: false, retry: false, gcTime: Infinity,
  }, client);
  const {users, updated} = data || {};
  const refresh = () => refetch({cancelRefetch: false});
  useImperativeHandle(refreshRef, () => refresh, [refetch]);

  const [history, setHistory] = useState(null);
  const dialog = useRef(null);
  const opener = useRef(null);
  useLayoutEffect(() => {
    if (history) dialog.current?.showModal();
  }, [history]);

  function openHistory(trigger, user, deviceId) {
    if (history) return;
    opener.current = trigger;
    const devices = (user.children || []).filter(device => device.device_id)
      .map(({device_id, name}) => ({device_id, name}));
    setHistory({username: user.username, devices, initial: deviceId});
  }

  function closed() {
    setHistory(null);
    if (opener.current?.isConnected) opener.current.focus();
    opener.current = null;
  }

  const status = error ? 'Unable to load traffic: ' + (error.message || String(error))
    : updated ? 'Updated ' + updated + '. Rolling counters from mita.'
    : 'Traffic counters are reported by mita per authenticated user.';
  return html`<section class="card">
      <div class="card-header">
        <div><h2>Traffic</h2><p class="card-subtitle">Per-user transfer totals and last activity. Refreshes every 30 seconds.</p></div>
        <${Button} variant="secondary" busy=${loading}
          onClick=${refresh}>Refresh<//>
      </div>
      <div class="muted traffic-updated" aria-live="polite">${status}</div>
      <div class="table-scroll"><table class="traffic-table">
        <thead><tr><th>User / Device</th><th>Last active</th><th>24 hours</th><th>7 days</th><th>30 days</th></tr></thead>
        <tbody>${users?.length
          ? users.map(user => html`<${TrafficUser} key=${user.username} user=${user} clock=${services.clock}
              onHistory=${openHistory} />`)
          : html`<tr><td colspan="5" class="table-empty">${users ? 'No traffic data yet.' : error ? 'Traffic unavailable.' : 'Loading traffic…'}</td></tr>`}</tbody>
      </table></div>
    </section>
    <${Modal} id="trafficHistoryDialog" modalRef=${dialog} className="traffic-modal"
      labelledby="trafficHistoryTitle" onClose=${closed}>
      ${history && html`<${TrafficHistory} key=${history.username + '/' + history.initial}
        username=${history.username} devices=${history.devices} initial=${history.initial} readHistory=${services.readHistory}
        close=${() => dialog.current?.close()} />`}
    <//>`;
}

const DEFAULT_SERVICES = {
  clock: FALLBACK_CLOCK,
  displayClock: () => '',
  readTraffic: () => Promise.reject(new Error('The panel is still loading.')),
  readHistory: () => Promise.reject(new Error('The panel is still loading.')),
};

export class MitaTraffic extends PreactElement {
  static properties = ['services'];
  static defaults = {services: DEFAULT_SERVICES};
  #view = createRef();

  refresh() {
    return this.#view.current ? this.#view.current() : Promise.resolve();
  }

  view({services}) {
    return html`<${TrafficView} refreshRef=${this.#view} services=${{...DEFAULT_SERVICES, ...services}} />`;
  }
}

MitaTraffic.define('mita-traffic');
