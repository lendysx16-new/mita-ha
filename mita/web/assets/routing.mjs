// <mita-routing>: routing policies, Geo sources and generated routes in Preact.
// The editor shares the same slotted Modal as Outbounds and confirmation dialogs.
import {Component, createRef} from './vendor/preact.mjs';
import {PreactElement, html} from './ui.mjs';
import {Modal} from './modal.mjs';
import {Button, Form, Input} from './components.mjs';
import {avatarTone} from './users.mjs';

const GEO_CATEGORY_PREFIX = 'https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/sing/geo/';
const plural = (n, one, many) => n + ' ' + (n === 1 ? one : many);

export function geoLabel(url) {
  const match = typeof url === 'string' && url.startsWith(GEO_CATEGORY_PREFIX)
    && /^(geosite|geoip)\/(.+)\.json$/.exec(url.slice(GEO_CATEGORY_PREFIX.length));
  return match ? match[1] + ':' + match[2] : url;
}

export const uniqueLines = value => [...new Set(String(value || '').split(/\r?\n/).map(line => line.trim()).filter(Boolean))];

export function ruleTargetValue(rule) {
  return rule.action === 'PROXY' ? 'proxy:' + (rule.proxyNames || [])[0] : rule.action;
}

export function ruleTargetLabel(rule) {
  if (rule.action === 'DIRECT') return 'Direct';
  if (rule.action === 'REJECT') return 'Block';
  return (rule.proxyNames || []).join(', ');
}

export function buildPolicy(editor, egress) {
  const domains = uniqueLines(editor.domains);
  const ipRanges = uniqueLines(editor.ipRanges);
  const geoUrls = uniqueLines(editor.geoUrls);
  if (!domains.length && !ipRanges.length && !geoUrls.length) {
    throw new Error('Add a domain, an IP network or a GeoSite / GeoIP category.');
  }
  const target = editor.target;
  const rule = {name: editor.name.trim(), domainNames: domains, ipRanges,
    action: target.startsWith('proxy:') ? 'PROXY' : target,
    proxyNames: target.startsWith('proxy:') ? [target.slice(6)] : []};
  if (geoUrls.length) rule.geoUrls = geoUrls;
  const rules = [...(egress.rules || [])];
  if (editor.index >= 0) rules[editor.index] = rule;
  else rules.push(rule);
  return {...egress, rules};
}

export function policySummary(rule, snapshots = {}) {
  const domains = rule.domainNames || [];
  const ranges = rule.ipRanges || [];
  const urls = rule.geoUrls || [];
  const remote = urls.reduce((count, url) => count + ((snapshots[url] || {}).domains || 0)
    + ((snapshots[url] || {}).ip_ranges || 0), 0);
  return {
    preview: [...domains, ...ranges].slice(0, 4).join(', ') + (domains.length + ranges.length > 4 ? ', …' : ''),
    counts: [domains.length ? plural(domains.length, 'domain', 'domains') : '',
      ranges.length ? plural(ranges.length, 'network', 'networks') : '',
      urls.length ? urls.map(geoLabel).join(', ') + ' (' + remote + ' entries)' : ''].filter(Boolean).join(' · '),
  };
}

class RoutingView extends Component {
  state = {editor: null, geoDraft: null, finalDraft: null, editingFinal: false, editingGeo: false,
    importStatus: '', busy: false, importing: false};
  modal = createRef();
  finalModal = createRef();
  geoModal = createRef();
  nameInput = createRef();
  editorVersion = 0;

  patchEditor(patch) {
    this.setState(state => state.editor ? {editor: {...state.editor, ...patch}} : null);
  }

  openEditor(index = -1) {
    const rule = this.props.egress.rules[index];
    const targets = this.targets();
    const editor = {index, name: rule?.name || '', target: rule ? ruleTargetValue(rule) : targets[0].value,
      domains: (rule?.domainNames || []).join('\n'), ipRanges: (rule?.ipRanges || []).join('\n'),
      geoUrls: (rule?.geoUrls || []).map(geoLabel).join('\n')};
    ++this.editorVersion;
    this.setState({editor, importStatus: ''}, () => {
      this.modal.current?.showModal();
      this.nameInput.current?.focus();
    });
  }

  closed() {
    ++this.editorVersion;
    this.setState({editor: null, importStatus: '', importing: false});
  }

  openFinal() {
    this.setState({finalDraft: this.props.finalTarget, editingFinal: true}, () => this.finalModal.current?.showModal());
  }

  openGeo() {
    this.setState({geoDraft: {...this.props.geoSources}, editingGeo: true}, () => this.geoModal.current?.showModal());
  }

  targets() {
    return [...this.props.outbounds.map(name => ({value: 'proxy:' + name, label: name})),
      {value: 'DIRECT', label: 'Direct (no proxy)'}, {value: 'REJECT', label: 'Block'}];
  }

  async importFiles(event) {
    const input = event.currentTarget;
    const files = Array.from(input.files || []);
    const version = this.editorVersion;
    if (!files.length || this.state.importing) return;
    if (files.reduce((sum, file) => sum + file.size, 0) > 4 * 1024 * 1024) {
      this.props.services.toast('Choose rule sets totaling at most 4 MiB.', 'error');
      input.value = '';
      return;
    }
    this.setState({importing: true, importStatus: 'Importing…'});
    try {
      const sets = await Promise.all(files.map(async file => this.props.services.readGeoRuleSet(JSON.parse(await file.text()))));
      if (version !== this.editorVersion) return;
      const editor = this.state.editor;
      this.patchEditor({domains: uniqueLines([editor.domains, ...sets.flatMap(set => set.domains)].join('\n')).join('\n'),
        ipRanges: uniqueLines([editor.ipRanges, ...sets.flatMap(set => set.ipRanges)].join('\n')).join('\n')});
      const skipped = [...new Set(sets.flatMap(set => set.skipped))].sort();
      this.setState({importStatus: skipped.length ? 'Skipped: ' + skipped.join(', ') : 'Imported.'});
    } catch (error) {
      if (version === this.editorVersion) this.props.services.toast(error.message, 'error');
    } finally {
      input.value = '';
      if (version === this.editorVersion) this.setState({importing: false});
    }
  }

  async perform(task) {
    if (this.state.busy) return false;
    this.setState({busy: true});
    try { return await task(); }
    finally { this.setState({busy: false}); }
  }

  async savePolicy(event) {
    event.preventDefault();
    const editor = this.state.editor;
    if (!editor || this.state.busy || this.state.importing) return;
    let egress;
    try { egress = buildPolicy(editor, this.props.egress); }
    catch (error) { this.props.services.toast(error.message, 'error'); return; }
    if (await this.perform(() => this.props.services.saveEgress(egress, 'Policy saved.'))) this.modal.current?.close();
  }

  async deletePolicy(index) {
    if (this.state.busy) return;
    const rules = this.props.egress.rules;
    const rule = rules[index];
    if (!rule || !await this.props.services.confirm('Delete policy ' + (rule.name || index + 1) + '?',
      'Its destinations will fall through to the next policy.', 'Delete')) return;
    const next = rules.filter((_, i) => i !== index);
    await this.perform(() => this.props.services.saveEgress({...this.props.egress, rules: next}, 'Policy deleted.'));
  }

  async movePolicy(index, step) {
    if (this.state.busy) return;
    const rules = [...this.props.egress.rules];
    const destination = index + step;
    if (destination < 0 || destination >= rules.length) return;
    [rules[index], rules[destination]] = [rules[destination], rules[index]];
    await this.perform(() => this.props.services.saveEgress({...this.props.egress, rules}, 'Policy order saved.'));
  }

  async saveFinal(event) {
    event.preventDefault();
    if (this.state.busy) return;
    const target = this.state.finalDraft ?? this.props.finalTarget;
    if (await this.perform(() => this.props.services.saveFinal(target))) this.finalModal.current?.close();
  }

  async saveGeoSources(event) {
    event.preventDefault();
    if (this.state.busy) return;
    const geo = {geosite: '', geoip: '', ...this.props.geoSources, ...this.state.geoDraft};
    const done = await this.perform(() => this.props.services.saveGeoSources({geosite: geo.geosite.trim(), geoip: geo.geoip.trim()}));
    if (done) this.geoModal.current?.close();
  }

  sourceStatus(kind) {
    const url = this.props.geoSources[kind];
    const info = this.props.geoDat[kind];
    return !url ? 'Using MetaCubeX ' + kind + ' categories.'
      : info && info.url === url
        ? 'Downloaded ' + this.props.services.clock.displayRelativeTime(info.downloaded_at)
          + (info.bytes ? ' · ' + (info.bytes / 1048576).toFixed(1) + ' MiB' : '') + '.'
        : 'Not downloaded yet.';
  }

  render(props, {editor, geoDraft, finalDraft, editingFinal, editingGeo, importStatus, busy, importing}) {
    const {egress, outbounds, snapshots, finalTarget, geoSources, route, restartPending} = props;
    const rules = egress.rules || [];
    const finalTargets = [{value: 'direct', label: 'Direct (no proxy)'}, {value: 'block', label: 'Block'},
      ...outbounds.map(name => ({value: name, label: name}))];
    const geo = {geosite: '', geoip: '', ...geoSources, ...geoDraft};
    const restartText = restartPending
      ? 'Mita needs a restart to pick up new or removed outbounds (for per-account outbounds). Active connections drop for a few seconds.'
      : 'Mita is up to date. Policy changes apply instantly through awgm-box.';
    const edit = (field, value) => this.patchEditor({[field]: value});
    return html`<div class="settings-stack">
      <div class="status-line restart-bar" role="status" data-state=${restartPending ? 'warn' : 'ok'}>
        <span>${restartText}</span><${Button} size="sm" variant=${restartPending ? 'primary' : 'secondary'}
          disabled=${busy} onClick=${() => this.perform(() => props.services.restart())}>Restart Mita<//>
      </div>
      <section class="card">
        <div class="card-header"><div><h2>Routing policies</h2>
          <p class="card-subtitle">awgm-box routes all traffic: each policy sends its domains, networks and GeoSite / GeoIP categories to one saved outbound, directly, or blocks them. Policies are checked top to bottom; the first match wins. Saving applies instantly, without restarting Mita.</p></div>
          <${Button} disabled=${busy} onClick=${() => this.openEditor()}>+ Add policy<//>
        </div>
        <div class="table-scroll"><table class="routing-table">
          <thead><tr><th>#</th><th>Policy</th><th>Destinations</th><th>Outbound</th><th><span class="sr-only">Actions</span></th></tr></thead>
          <tbody>${rules.length ? rules.map((rule, index) => {
            const {counts, preview} = policySummary(rule, snapshots);
            const name = rule.name || 'Unnamed policy';
            return html`<tr key=${index}>
              <td data-label="#">${index + 1}</td>
              <td data-label="Policy"><button type="button" class="link-button outbound-cell" onClick=${() => this.openEditor(index)}>
                <span class=${'avatar avatar-tone-' + avatarTone(name)} aria-hidden="true">${name.slice(0, 1).toUpperCase()}</span>
                <span class="user-cell-text"><span class="user-cell-name">${name}</span></span></button></td>
              <td data-label="Destinations">${counts}<span class="list-preview" title=${preview}>${preview}</span></td>
              <td data-label="Outbound"><span class=${'badge ' + (rule.action === 'REJECT' ? 'badge-warning' : 'badge-subtle') + ' target-badge'}>${ruleTargetLabel(rule)}</span></td>
              <td class="row-actions">
                <${Button} variant="secondary" size="sm" disabled=${busy || index === 0}
                  aria-label="Move up" title="Move up" onClick=${() => this.movePolicy(index, -1)}>↑<//>
                <${Button} variant="secondary" size="sm" disabled=${busy || index === rules.length - 1}
                  aria-label="Move down" title="Move down" onClick=${() => this.movePolicy(index, 1)}>↓<//>
                <${Button} variant="secondary" size="sm" disabled=${busy}
                  onClick=${() => this.openEditor(index)}>Edit<//>
                <${Button} variant="danger" size="sm" disabled=${busy}
                  onClick=${() => this.deletePolicy(index)}>Delete<//>
              </td></tr>`;
          }) : html`<tr><td colspan="5" class="table-empty">No policies yet. All traffic connects directly.</td></tr>`}</tbody>
        </table></div>
        <div class="card-actions final-row">
          <div><span class="field-help">Everything else</span><strong>${finalTargets.find(target => target.value === finalTarget)?.label || finalTarget}</strong>
            <span class="field-help">Traffic no policy matched.</span></div>
          <${Button} variant="secondary" disabled=${busy} onClick=${() => this.openFinal()}>Edit fallback<//>
        </div>
      </section>
      <section class="card">
        <div class="card-header"><div><h2>Geo sources</h2>
          <p class="card-subtitle">Where <code>geosite:</code> and <code>geoip:</code> categories come from. Leave a field empty to use MetaCubeX categories; set a v2ray <code>.dat</code> link to read categories from it instead.</p></div>
          <${Button} variant="secondary" disabled=${busy} onClick=${() => this.openGeo()}>Edit Geo sources<//></div>
        <div class="card-body"><div class="settings-summary">
          ${['geosite', 'geoip'].map(kind => html`<div key=${kind}><span class="field-help">${kind}.dat</span><strong>${geoSources[kind] || 'MetaCubeX categories'}</strong><span class="field-help">${this.sourceStatus(kind)}</span></div>`)}
        </div></div>
      </section>
      <section class="card"><details class="routing-preview">
        <summary class="card-header"><div><h2>Generated awgm-box route</h2><p class="card-subtitle">Read-only: the routing rules awgm-box runs, built from the policies above.</p></div></summary>
        <div class="card-body"><pre class="route-preview">${route ? JSON.stringify(route, null, 2)
          : 'Routing is off until you add an outbound or a policy.'}</pre></div>
      </details></section>
      <${Modal} ref=${this.finalModal} id="routingFinalModal" className="settings-modal"
        labelledby="routingFinalModalTitle" onClose=${() => this.setState({finalDraft: null, editingFinal: false})}>
        ${editingFinal && html`<${Form} className="modal-form" onSubmit=${event => this.saveFinal(event)}>
          <div class="modal-header"><h2 id="routingFinalModalTitle">Edit fallback route</h2>
            <${Button} variant="secondary" size="sm" onClick=${() => this.finalModal.current?.close()}>Close<//></div>
          <div class="modal-content"><label>Everything else<${Input} as="select" name="target" value=${finalDraft ?? finalTarget}
            disabled=${busy} onChange=${event => this.setState({finalDraft: event.currentTarget.value})}>
              ${finalTargets.map(target => html`<option key=${target.value} value=${target.value}>${target.label}</option>`)}<//></label>
            <p class="field-help">Traffic no policy matched.</p></div>
          <div class="modal-footer"><${Button} variant="secondary" onClick=${() => this.finalModal.current?.close()}>Cancel<//>
            <${Button} type="submit" busy=${busy}>Save fallback<//></div>
        <//>`}
      <//>
      <${Modal} ref=${this.geoModal} id="routingGeoModal" className="settings-modal"
        labelledby="routingGeoModalTitle" onClose=${() => this.setState({geoDraft: null, editingGeo: false})}>
        ${editingGeo && html`<${Form} className="modal-form" autocomplete="off" onSubmit=${event => this.saveGeoSources(event)}>
          <div class="modal-header"><h2 id="routingGeoModalTitle">Edit Geo sources</h2>
            <${Button} variant="secondary" size="sm" onClick=${() => this.geoModal.current?.close()}>Close<//></div>
          <div class="modal-content"><div class="form-grid">
            ${['geosite', 'geoip'].map(kind => html`<label key=${kind} class="span-2">${kind}.dat URL (optional)
              <${Input} type="url" name=${kind} value=${geo[kind] || ''} disabled=${busy} spellcheck="false"
                placeholder=${kind === 'geosite' ? 'https://github.com/runetfreedom/russia-v2ray-rules-dat/releases/latest/download/geosite.dat' : 'https://github.com/runetfreedom/russia-v2ray-rules-dat/releases/latest/download/geoip.dat'}
                onInput=${event => this.setState({geoDraft: {...geo, [kind]: event.currentTarget.value}})} />
              <span class="field-help">${this.sourceStatus(kind)}</span></label>`)}
          </div><p class="field-help">Links must point to GitHub or jsDelivr. Files are cached and refreshed daily. Category names are those inside the file, e.g. <code>geosite:ru-blocked</code> or <code>geoip:ru-blocked</code>.</p></div>
          <div class="modal-footer"><${Button} variant="secondary" onClick=${() => this.geoModal.current?.close()}>Cancel<//>
            <${Button} type="submit" busy=${busy}>Save Geo sources<//></div>
        <//>`}
      <//>
      <${Modal} ref=${this.modal} id="routingModal" className="routing-modal"
        labelledby="routingModalTitle" onClose=${() => this.closed()}>
        ${editor && html`<${Form} className="modal-form" autocomplete="off" onSubmit=${event => this.savePolicy(event)}>
          <div class="modal-header"><div><h2 id="routingModalTitle">${editor.index < 0 ? 'Add policy' : 'Edit policy'}</h2>
            <p class="card-subtitle">First matching policy wins.</p></div>
            <${Button} variant="secondary" size="sm" onClick=${() => this.modal.current?.close()}>Close<//></div>
          <div class="modal-content"><div class="form-grid">
            <label>Name<${Input} inputRef=${this.nameInput} name="name" required maxlength="64" value=${editor.name}
              placeholder="e.g. Streaming" spellcheck="false" onInput=${event => edit('name', event.currentTarget.value)} /></label>
            <label>Outbound<${Input} as="select" name="target" required value=${editor.target}
              onChange=${event => edit('target', event.currentTarget.value)}>
              ${this.targets().map(target => html`<option key=${target.value} value=${target.value}>${target.label}</option>`)}<//>
              <span class="field-help">Pick a saved outbound. Add or change outbounds in the <a href="#/outbounds">Outbounds</a> tab.</span></label>
            <label class="span-2">Domains (one per line)<${Input} as="textarea" name="domains" rows="6" spellcheck="false"
              autocapitalize="off" placeholder="ru\nexample.com" value=${editor.domains}
              onInput=${event => edit('domains', event.currentTarget.value)} />
              <span class="field-help">A domain also matches its subdomains: <code>ru</code> covers the whole .ru zone, <code>example.com</code> covers <code>www.example.com</code>. <code>*.ru</code> and <code>.ru</code> are accepted and mean the same.</span></label>
            <label class="span-2">IP networks (one CIDR per line)<${Input} as="textarea" name="ipRanges" rows="3" spellcheck="false"
              autocapitalize="off" placeholder="198.51.100.0/24" value=${editor.ipRanges}
              onInput=${event => edit('ipRanges', event.currentTarget.value)} /></label>
            <label class="span-2">GeoSite / GeoIP categories (optional, one per line)
              <${Input} as="textarea" name="geoUrls" rows="3" spellcheck="false" autocapitalize="off"
                placeholder="geosite:youtube\ngeosite:telegram\ngeoip:telegram" value=${editor.geoUrls}
                onInput=${event => edit('geoUrls', event.currentTarget.value)} />
              <span class="field-help">Write <code>geosite:&lt;name&gt;</code> for domains or <code>geoip:&lt;name&gt;</code> for IP networks, using categories from <a href="https://github.com/MetaCubeX/meta-rules-dat/tree/sing/geo" target="_blank" rel="noopener noreferrer">MetaCubeX/meta-rules-dat</a>. A GitHub link to a sing-box source .json works too. Up to 8; downloaded on save and refreshed daily.</span></label>
            <label class="span-2">Import GeoSite / GeoIP file<${Input} name="geoFiles" type="file"
              accept=".json,application/json" multiple disabled=${importing || busy}
              onChange=${event => this.importFiles(event)} />
              <span class="field-help" role="status">${importStatus}</span>
              <span class="field-help">sing-box source rule sets. Domain suffixes and CIDRs are added to the fields above; other selectors are skipped.</span></label>
          </div></div>
          <div class="modal-footer"><${Button} variant="secondary" disabled=${busy}
            onClick=${() => this.modal.current?.close()}>Cancel<//>
            <${Button} type="submit" busy=${busy} disabled=${busy || importing}>Save policy<//></div>
        <//>`}
      <//>
    </div>`;
  }
}

export class MitaRouting extends PreactElement {
  static properties = ['egress', 'outbounds', 'snapshots', 'finalTarget', 'geoSources', 'geoDat',
    'route', 'restartPending', 'services'];
  static defaults = {egress: {proxies: [], rules: []}, outbounds: [], snapshots: {}, finalTarget: 'direct',
    geoSources: {}, geoDat: {}, route: null, restartPending: false,
    services: {clock: {displayRelativeTime: String}, toast: () => {}, confirm: async () => false}};

  view(props) { return html`<${RoutingView} ...${props} />`; }
}

MitaRouting.define('mita-routing');
