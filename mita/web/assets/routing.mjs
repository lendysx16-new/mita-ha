// <mita-routing>: routing policies, Geo sources and generated routes in Preact.
// The editor shares the same slotted Modal as Outbounds and confirmation dialogs.
import {useRef, useState, useLayoutEffect} from './vendor/hooks.mjs';
import {usePanelAction} from './admin-state.mjs';
import {PreactElement, html} from './ui.mjs';
import {Modal} from './modal.mjs';
import {Button, Form, Input} from './components.mjs';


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

const icons = {
  up: 'M6 15l6-6 6 6', down: 'M6 9l6 6 6-6', swap: 'M4 8h16l-4-4M20 16H4l4 4',
  test: 'M2 12h5l3-9 4 18 3-9h5',
  edit: 'M4 16 16 4a2.8 2.8 0 0 1 4 4L8 20l-5 1z M14 6l4 4',
  delete: 'M3 6h18M9 6V3h6v3M5 6l1 15h12l1-15M10 10v7m4-7v7',
  copy: 'M9 8h11v13H9z M15 5V3H4v13h2',
  clear: 'M3 14 14 3l7 7-11 11H8z M8 9l7 7M10 21h11',
};

export function Tool({icon, label, title = label, ...attrs}) {
  return html`<button type="button" class=${'ob-tool ob-' + icon} title=${title} aria-label=${label} ...${attrs}>
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round"
      stroke-linejoin="round" aria-hidden="true"><path d=${icons[icon]}/></svg><span class="sr-only">${label}</span>
  </button>`;
}

export function destinations(text) {
  const domainNames = [], ipRanges = [], geoUrls = [];
  for (const line of uniqueLines(text)) {
    if (/^(geosite:|geoip:|https?:\/\/)/i.test(line)) geoUrls.push(line);
    else if (line.includes('/')) ipRanges.push(line);
    else if (/^\d+(?:\.\d+){3}$/.test(line)) ipRanges.push(line + '/32');
    else if (line.includes(':')) ipRanges.push(line + '/128');
    else domainNames.push(line);
  }
  return {domainNames, ipRanges: [...new Set(ipRanges)], geoUrls};
}

// Vertical handle drag, following react-draggable's transform-based approach.
// Keep the DOM order stable until the server returns the saved policies.
export function dropIndex(rects, from, delta) {
  const box = rects[from];
  let to = from;
  while (to + 1 < rects.length && box.bottom + delta > rects[to + 1].top + rects[to + 1].height / 2) to++;
  while (to > 0 && box.top + delta < rects[to - 1].top + rects[to - 1].height / 2) to--;
  return to;
}

function usePolicyDrag(rules, busy, move) {
  const session = useRef(null);
  useLayoutEffect(() => () => session.current?.cancel(), []);
  useLayoutEffect(() => {
    const active = session.current;
    if (!active) return;
    const replaced = active.rules !== rules && JSON.stringify(rules) !== active.order;
    if (replaced || (busy && !active.saving)) active.cancel();
  }, [rules, busy]);

  return (event, from) => {
    if (busy || session.current || event.button !== 0 || !event.isPrimary || rules.length < 2) return;
    const grip = event.currentTarget;
    const viewport = grip.ownerDocument.defaultView;
    const board = grip.closest('.ob-policies');
    const cards = [...board.querySelectorAll('article.ob-card')];
    const rects = cards.map(card => card.getBoundingClientRect());
    const gap = rects[1].top - rects[0].bottom;
    const box = rects[from];
    const start = event.clientY + viewport.scrollY;
    const pointer = event.pointerId;
    let y = event.clientY, to = from, frame = 0;
    const active = {rules, order: JSON.stringify(rules), cancel, saving: false};
    session.current = active;

    function paint() {
      frame = 0;
      const edge = 56;
      const speed = Math.min(20, Math.max(-20, (y - Math.max(edge, Math.min(viewport.innerHeight - edge, y))) / 2));
      if (speed) viewport.scrollBy(0, speed);
      const delta = Math.max(rects[0].top - box.top,
        Math.min(rects.at(-1).bottom - box.bottom, y + viewport.scrollY - start));
      const next = dropIndex(rects, from, delta);
      if (next !== to) {
        to = next;
        cards.forEach((card, i) => {
          if (i === from) return;
          const direction = i > from && i <= to ? -1 : i < from && i >= to ? 1 : 0;
          card.style.transform = direction ? 'translateY(' + direction * (box.height + gap) + 'px)' : '';
        });
      }
      cards[from].style.transform = 'translateY(' + delta + 'px)';
      if (speed) frame = viewport.requestAnimationFrame(paint);
    }

    function track(e) {
      if (e.pointerId !== pointer) return;
      y = e.clientY;
      if (!frame) frame = viewport.requestAnimationFrame(paint);
    }

    function detach() {
      viewport.cancelAnimationFrame(frame);
      grip.removeEventListener('pointermove', track);
      grip.removeEventListener('pointerup', release);
      grip.removeEventListener('pointercancel', cancel);
      grip.removeEventListener('lostpointercapture', cancel);
      viewport.removeEventListener('blur', cancel);
      viewport.removeEventListener('keydown', escape);
      if (grip.hasPointerCapture(pointer)) grip.releasePointerCapture(pointer);
    }

    function escape(e) { if (e.key === 'Escape') cancel(); }

    function cancel() {
      if (session.current !== active) return;
      if (!active.saving) detach();
      session.current = null;
      board.classList.remove('ob-sorting');
      cards[from].classList.remove('ob-floating');
      for (const card of cards) card.style.transform = '';
    }

    async function release(e) {
      if (e.pointerId !== pointer) return;
      viewport.cancelAnimationFrame(frame);
      y = e.clientY;
      paint();
      detach();
      active.saving = true;
      cards[from].classList.remove('ob-floating');
      const offset = to > from ? rects[to].bottom - box.bottom : rects[to].top - box.top;
      cards[from].style.transform = 'translateY(' + offset + 'px)';
      try {
        if (to !== from) await move(from, to - from);
      } finally {
        if (session.current === active) {
          // A cancelled or failed save returns every card to its original position.
          for (const card of cards) card.style.transform = '';
          setTimeout(cancel, 190);
        }
      }
    }

    grip.setPointerCapture(pointer);
    board.classList.add('ob-sorting');
    cards[from].classList.add('ob-floating');
    grip.addEventListener('pointermove', track);
    grip.addEventListener('pointerup', release);
    grip.addEventListener('pointercancel', cancel);
    grip.addEventListener('lostpointercapture', cancel);
    viewport.addEventListener('blur', cancel);
    viewport.addEventListener('keydown', escape);
  };
}

function PolicyCard({rule, index, rules, targets, health, routingActive, snapshots, services, busy, save, edit, remove, move, drag}) {
  const [expanded, setExpanded] = useState(true);
  const [choice, setChoice] = useState(null);
  const picker = useRef(null);
  const picking = !!choice;
  useLayoutEffect(() => {
    if (!picking) return;
    const dismiss = event => {
      if (!picker.current?.contains(event.target)) setChoice(null);
    };
    document.body.addEventListener('pointerdown', dismiss);
    return () => document.body.removeEventListener('pointerdown', dismiss);
  }, [picking]);
  const [draft, setDraft] = useState(null);
  const original = [...(rule.geoUrls || []).map(geoLabel), ...(rule.domainNames || []), ...(rule.ipRanges || [])].join('\n');
  const text = draft?.text ?? original;
  const list = destinations(text);
  const networks = list.ipRanges.length + list.geoUrls.filter(line => /^geoip:/i.test(line)).length;
  const domains = list.domainNames.length + list.geoUrls.length + list.ipRanges.length - networks;
  const update = value => setDraft(previous => value === original ? null :
    {text: value, snapshot: previous?.snapshot ?? JSON.stringify(rule)});
  const local = rule.action === 'DIRECT' || rule.action === 'REJECT';
  const status = local ? (routingActive ? {ok: true} : null) : health[rule.proxyNames[0]];
  const statusTitle = local ? (routingActive ? 'Routing active' : 'Routing inactive')
    : status ? (status.ok ? 'Online' : 'Offline') : 'Not checked';
  const changed = draft && draft.snapshot !== JSON.stringify(rule);
  const name = rule.name || 'Unnamed policy';

  async function copy() {
    try { await services.copyText(text); services.toast('Destinations copied'); }
    catch (error) { services.toast(error.message, 'error'); }
  }

  async function applyTarget() {
    if (choice.original !== JSON.stringify(rule)) {
      services.toast('Policy changed. Reopen the connection picker.', 'error');
      return;
    }
    const proxy = choice.target.startsWith('proxy:');
    if (await save({...rule, action: proxy ? 'PROXY' : choice.target,
      proxyNames: proxy ? [choice.target.slice(6)] : []})) setChoice(null);
  }

  return html`<article class="ob-card" id=${'policy-' + index} tabindex="-1">
    <div class="ob-head">
      <span class="ob-grip" title="Drag to reorder" onPointerDown=${event => drag(event, index)}>⠿</span>
      <button class="ob-summary" type="button" aria-expanded=${String(expanded)} onClick=${() => setExpanded(!expanded)}>
        <span class="ob-dot" title=${statusTitle} aria-label=${statusTitle} role="img"
          data-state=${!status ? '' : status.ok ? 'ok' : 'error'}></span>
        <strong>${name}</strong>
        <svg class="ob-chevron" viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="2"
          aria-hidden="true"><path d="m7 4 6 6-6 6"/></svg>
        ${draft && html`<span class="ob-unsaved">Unsaved</span>`}
      </button>
      <div class="ob-picker" ref=${picker} onKeyDown=${event => { if (event.key === 'Escape') setChoice(null); }}>
        <button type="button" class="ob-target" title="Choose outbound" disabled=${busy || !!draft}
          aria-expanded=${String(!!choice)} onClick=${() => setChoice(choice ? null : {target: ruleTargetValue(rule), original: JSON.stringify(rule)})}>
          <span class="badge badge-subtle ob-badge">${ruleTargetLabel(rule)}</span><svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><path d=${icons.swap}/></svg>
        </button>
        ${choice && html`<div class="ob-menu" role="group" aria-label="Choose outbound">
          <strong>Choose outbound</strong>
          <div class="ob-options">${targets.map(target => {
            const check = target.value.startsWith('proxy:') ? health[target.label] : routingActive && {ok: true};
            return html`<label key=${target.value}><input type="radio" name=${'connection-' + index} checked=${choice.target === target.value}
              onChange=${() => setChoice({...choice, target: target.value})}/>${target.label}
              ${check && html`<span class="ob-dot" data-state=${check.ok ? 'ok' : 'error'}></span>`}</label>`;
          })}</div>
          <div class="ob-foot"><button type="button" class="btn btn-secondary btn-sm" onClick=${() => setChoice(null)}>Cancel</button>
            <button type="button" class="btn btn-sm ob-save" disabled=${busy || choice.target === ruleTargetValue(rule)} onClick=${applyTarget}>Save</button></div>
        </div>`}
      </div>
      <div class="ob-tools">
        <${Tool} icon="edit" label="Edit" disabled=${busy || !!draft} onClick=${edit}/>
        <${Tool} icon="delete" label="Delete" disabled=${busy} onClick=${remove}/>
        <${Tool} icon="up" label="Move up" disabled=${busy || !index} onClick=${() => move(index, -1)}/>
        <${Tool} icon="down" label="Move down" disabled=${busy || index === rules.length - 1} onClick=${() => move(index, 1)}/>
      </div>
    </div>
    ${expanded && html`<div class="ob-panel">
      <div class="ob-line"><strong>Destinations</strong>
        <div class="ob-tools"><${Tool} icon="clear" label="Clear list" disabled=${!text || busy} onClick=${() => update('')}/>
          <${Tool} icon="copy" label="Copy list" disabled=${!text} onClick=${copy}/></div>
      </div>
      <textarea class="ob-list" aria-label=${'Destinations for ' + name} rows="5" spellcheck="false"
        placeholder=${'example.com\ngeosite:youtube\ngeoip:google\n192.0.2.0/24'}
        readOnly=${busy || !!choice} value=${text} onInput=${event => update(event.currentTarget.value)}></textarea>
      <div class="ob-foot">
        <span title=${policySummary(rule, snapshots).counts}>Domains <b>${domains}</b> · CIDR <b>${networks}</b></span>
        ${changed && html`<span role="alert">Policy changed. Reset to reload.</span>`}
        ${draft && html`<div class="ob-tools">
          <button type="button" class="btn btn-secondary btn-sm" disabled=${busy} onClick=${() => setDraft(null)}>Reset</button>
          <button type="button" class="btn btn-sm ob-save" disabled=${busy || changed || !(domains + networks)}
            onClick=${async () => { if (await save({...rule, ...list})) setDraft(null); }}>Save list</button>
        </div>`}
      </div>
    </div>`}
  </article>`;
}

function RoutingView(props) {
  const {run, busy: pending} = usePanelAction(props.services);
  const busy = !!pending;
  const [editor, setEditor] = useState(null);
  const [finalDraft, setFinalDraft] = useState(null);
  const [geoDraft, setGeoDraft] = useState(null);
  const [importStatus, setImportStatus] = useState('');
  const [importing, setImporting] = useState(false);
  const modal = useRef(null);
  const finalModal = useRef(null);
  const geoModal = useRef(null);
  const nameInput = useRef(null);
  const versionRef = useRef(0);
  const drag = usePolicyDrag(props.egress.rules, busy, movePolicy);
  const latest = useRef(props.egress);
  latest.current = props.egress;
  const editorRef = useRef(editor);
  editorRef.current = editor;
  const editingFinal = finalDraft !== null;
  const editingGeo = geoDraft !== null;
  const editingPolicy = !!editor;
  useLayoutEffect(() => {
    if (editingPolicy) {
      modal.current?.showModal();
      nameInput.current?.focus();
    }
  }, [editingPolicy]);
  useLayoutEffect(() => { if (editingFinal) finalModal.current?.showModal(); }, [editingFinal]);
  useLayoutEffect(() => { if (editingGeo) geoModal.current?.showModal(); }, [editingGeo]);

  const targets = [...props.outbounds.map(name => ({value: 'proxy:' + name, label: name})),
    {value: 'DIRECT', label: 'Direct (no proxy)'}, {value: 'REJECT', label: 'Block'}];
  const perform = task => run('routing', task);
  const openFinal = () => setFinalDraft(props.finalTarget);
  const openGeo = () => setGeoDraft({...props.geoSources});
  const editGeo = (kind, value) => setGeoDraft(previous => ({...previous, [kind]: value}));
  const patchEditor = patch => setEditor(previous => previous && {...previous, ...patch});

  function openEditor(index = -1) {
    const rule = props.egress.rules[index];
    versionRef.current++;
    setEditor({index, original: JSON.stringify(rule), name: rule?.name || '', target: rule ? ruleTargetValue(rule) : targets[0].value,
      domains: (rule?.domainNames || []).join('\n'), ipRanges: (rule?.ipRanges || []).join('\n'),
      geoUrls: (rule?.geoUrls || []).map(geoLabel).join('\n')});
  }

  function closed() {
    versionRef.current++;
    setEditor(null);
    setImportStatus('');
    setImporting(false);
  }

  async function importFiles(event) {
    const input = event.currentTarget;
    const files = Array.from(input.files || []);
    const version = versionRef.current;
    if (!files.length || importing) return;
    if (files.reduce((sum, file) => sum + file.size, 0) > 4 * 1024 * 1024) {
      props.services.toast('Choose rule sets totaling at most 4 MiB.', 'error');
      input.value = '';
      return;
    }
    setImporting(true);
    setImportStatus('Importing…');
    try {
      const sets = await Promise.all(files.map(async file => props.services.readGeoRuleSet(JSON.parse(await file.text()))));
      if (version !== versionRef.current) return;
      const editor = editorRef.current;
      patchEditor({domains: uniqueLines([editor.domains, ...sets.flatMap(set => set.domains)].join('\n')).join('\n'),
        ipRanges: uniqueLines([editor.ipRanges, ...sets.flatMap(set => set.ipRanges)].join('\n')).join('\n')});
      const skipped = [...new Set(sets.flatMap(set => set.skipped))].sort();
      setImportStatus(skipped.length ? 'Skipped: ' + skipped.join(', ') : 'Imported.');
    } catch (error) {
      if (version === versionRef.current) {
        setImportStatus('');
        props.services.toast(error.message, 'error');
      }
    } finally {
      input.value = '';
      if (version === versionRef.current) setImporting(false);
    }
  }

  async function savePolicy(event) {
    event.preventDefault();
    const editor = editorRef.current;
    if (!editor || busy || importing) return;
    if (editor.index >= 0 && JSON.stringify(props.egress.rules[editor.index]) !== editor.original) {
      props.services.toast('The policy changed. Reopen it before saving.', 'error');
      return;
    }
    let egress;
    try { egress = buildPolicy(editor, props.egress); }
    catch (error) { props.services.toast(error.message, 'error'); return; }
    const version = versionRef.current;
    const saved = await perform(() => props.services.saveEgress(egress, 'Policy saved.'));
    if (saved && version === versionRef.current) modal.current?.close();
  }

  async function deletePolicy(index) {
    if (busy) return;
    const rules = props.egress.rules;
    const rule = rules[index];
    if (!rule || !await props.services.confirm('Delete policy ' + (rule.name || index + 1) + '?',
      'Its destinations will fall through to the next policy.', 'Delete')) return;
    if (JSON.stringify(latest.current.rules) !== JSON.stringify(rules)) {
      props.services.toast('Policies changed. Review them before deleting.', 'error');
      return;
    }
    const next = rules.filter((_, i) => i !== index);
    await perform(() => props.services.saveEgress({...latest.current, rules: next}, 'Policy deleted.'));
  }

  async function movePolicy(index, step) {
    if (busy) return;
    const rules = [...latest.current.rules];
    const destination = index + step;
    if (destination < 0 || destination >= rules.length) return;
    const [item] = rules.splice(index, 1);
    rules.splice(destination, 0, item);
    await perform(() => props.services.saveEgress({...latest.current, rules}, 'Policy order saved.'));
  }

  async function saveFinal(event) {
    event.preventDefault();
    if (busy) return;
    const target = finalDraft ?? props.finalTarget;
    if (await perform(() => props.services.saveFinal(target))) finalModal.current?.close();
  }

  async function saveGeoSources(event) {
    event.preventDefault();
    if (busy) return;
    const geo = {geosite: '', geoip: '', ...props.geoSources, ...geoDraft};
    const done = await perform(() => props.services.saveGeoSources({geosite: geo.geosite.trim(), geoip: geo.geoip.trim()}));
    if (done) geoModal.current?.close();
  }

  function sourceStatus(kind) {
    const url = props.geoSources[kind];
    const info = props.geoDat[kind];
    return !url ? 'Using MetaCubeX ' + kind + ' categories.'
      : info && info.url === url
        ? 'Downloaded ' + props.services.clock.displayRelativeTime(info.downloaded_at)
          + (info.bytes ? ' · ' + (info.bytes / 1048576).toFixed(1) + ' MiB' : '') + '.'
        : 'Not downloaded yet.';
  }

  const {egress, outbounds, snapshots, finalTarget, geoSources, route, restartPending} = props;
  const rules = egress.rules || [];
  const occurrences = new Map();
  const finalTargets = [{value: 'direct', label: 'Direct (no proxy)'}, {value: 'block', label: 'Block'},
    ...outbounds.map(name => ({value: name, label: name}))];
  const geo = {geosite: '', geoip: '', ...geoSources, ...geoDraft};
  const restartText = restartPending
    ? 'Mihomo needs a restart to enable or disable routing through awgm-box. Active connections drop for a few seconds.'
    : 'Mihomo is up to date. Policy changes apply instantly through awgm-box.';
  const edit = (field, value) => patchEditor({[field]: value});
  return html`<div class="settings-stack">
    <div class="status-line restart-bar" role="status" data-state=${restartPending ? 'warn' : 'ok'}>
      <span>${restartText}</span><${Button} size="sm" variant=${restartPending ? 'primary' : 'secondary'}
        disabled=${busy} onClick=${() => perform(() => props.services.restart())}>Restart Mihomo<//>
    </div>
    <section class="ob-board ob-policies">
      <div class="ob-top"><div><h2>Routing policies</h2>
        <p class="card-subtitle">First match wins. Drag to reorder. Enter one domain, CIDR or Geo tag per line.</p></div>
        <button type="button" class="btn ob-add" disabled=${busy} onClick=${() => openEditor()}>+ Add policy</button>
      </div>
      ${rules.length ? rules.map((rule, index) => {
        const ordinal = occurrences.get(rule.name) || 0;
        occurrences.set(rule.name, ordinal + 1);
        return html`<${PolicyCard} key=${JSON.stringify([rule.name, ordinal])}
        rule=${rule} index=${index} rules=${rules} targets=${targets} health=${props.health} routingActive=${props.routingActive} snapshots=${snapshots}
        services=${props.services} busy=${busy} drag=${drag} edit=${() => openEditor(index)}
        remove=${() => deletePolicy(index)} move=${movePolicy} save=${next => perform(() => props.services.saveEgress(
          {...egress, rules: rules.map((item, i) => i === index ? next : item)}, 'Policy saved.'))} />`; })
        : html`<div class="ob-card">No policies yet. Traffic uses the fallback below.</div>`}
    </section>
    <section class="card">
      <div class="card-actions final-row">
        <div><span class="field-help">Everything else</span><strong>${finalTargets.find(target => target.value === finalTarget)?.label || finalTarget}</strong>
          <span class="field-help">Traffic no policy matched.</span></div>
        <${Button} variant="secondary" disabled=${busy} onClick=${() => openFinal()}>Edit fallback<//>
      </div>
    </section>
    <section class="card">
      <div class="card-header"><div><h2>Geo sources</h2>
        <p class="card-subtitle">Where <code>geosite:</code> and <code>geoip:</code> categories come from. Leave a field empty to use MetaCubeX categories; set a v2ray <code>.dat</code> link to read categories from it instead.</p></div>
        <${Button} variant="secondary" disabled=${busy} onClick=${() => openGeo()}>Edit Geo sources<//></div>
      <div class="card-body"><div class="settings-summary">
        ${['geosite', 'geoip'].map(kind => html`<div key=${kind}><span class="field-help">${kind}.dat</span><strong>${geoSources[kind] || 'MetaCubeX categories'}</strong><span class="field-help">${sourceStatus(kind)}</span></div>`)}
      </div></div>
    </section>
    <section class="card"><details class="routing-preview">
      <summary class="card-header"><div><h2>Generated awgm-box route</h2><p class="card-subtitle">Read-only: the routing rules awgm-box runs, built from the policies above.</p></div></summary>
      <div class="card-body"><pre class="route-preview">${route ? JSON.stringify(route, null, 2)
        : 'Routing is off until you add an outbound or a policy.'}</pre></div>
    </details></section>
    <${Modal} modalRef=${finalModal} id="routingFinalModal" className="settings-modal"
      labelledby="routingFinalModalTitle" onClose=${() => setFinalDraft(null)}>
      ${editingFinal && html`<${Form} className="modal-form" onSubmit=${event => saveFinal(event)}>
        <div class="modal-header"><h2 id="routingFinalModalTitle">Edit fallback route</h2>
          <${Button} variant="secondary" size="sm" onClick=${() => finalModal.current?.close()}>Close<//></div>
        <div class="modal-content"><label>Everything else<${Input} as="select" name="target" value=${finalDraft ?? finalTarget}
          disabled=${busy} onChange=${event => setFinalDraft(event.currentTarget.value)}>
            ${finalTargets.map(target => html`<option key=${target.value} value=${target.value}>${target.label}</option>`)}<//></label>
          <p class="field-help">Traffic no policy matched.</p></div>
        <div class="modal-footer"><${Button} variant="secondary" onClick=${() => finalModal.current?.close()}>Cancel<//>
          <${Button} type="submit" busy=${busy}>Save fallback<//></div>
      <//>`}
    <//>
    <${Modal} modalRef=${geoModal} id="routingGeoModal" className="settings-modal"
      labelledby="routingGeoModalTitle" onClose=${() => setGeoDraft(null)}>
      ${editingGeo && html`<${Form} className="modal-form" autocomplete="off" onSubmit=${event => saveGeoSources(event)}>
        <div class="modal-header"><h2 id="routingGeoModalTitle">Edit Geo sources</h2>
          <${Button} variant="secondary" size="sm" onClick=${() => geoModal.current?.close()}>Close<//></div>
        <div class="modal-content"><div class="form-grid">
          ${['geosite', 'geoip'].map(kind => html`<label key=${kind} class="span-2">${kind}.dat URL (optional)
            <${Input} type="url" name=${kind} value=${geo[kind] || ''} disabled=${busy} spellcheck="false"
              placeholder=${kind === 'geosite' ? 'https://github.com/runetfreedom/russia-v2ray-rules-dat/releases/latest/download/geosite.dat' : 'https://github.com/runetfreedom/russia-v2ray-rules-dat/releases/latest/download/geoip.dat'}
              onInput=${event => editGeo(kind, event.currentTarget.value)} />
            <span class="field-help">${sourceStatus(kind)}</span></label>`)}
        </div><p class="field-help">Links must point to GitHub or jsDelivr. Files are cached and refreshed daily. Category names are those inside the file, e.g. <code>geosite:ru-blocked</code> or <code>geoip:ru-blocked</code>.</p></div>
        <div class="modal-footer"><${Button} variant="secondary" onClick=${() => geoModal.current?.close()}>Cancel<//>
          <${Button} type="submit" busy=${busy}>Save Geo sources<//></div>
      <//>`}
    <//>
    <${Modal} modalRef=${modal} id="routingModal" className="routing-modal"
      labelledby="routingModalTitle" onClose=${() => closed()}>
      ${editor && html`<${Form} className="modal-form" autocomplete="off" onSubmit=${event => savePolicy(event)}>
        <div class="modal-header"><div><h2 id="routingModalTitle">${editor.index < 0 ? 'Add policy' : 'Edit policy'}</h2>
          <p class="card-subtitle">First matching policy wins.</p></div>
          <${Button} variant="secondary" size="sm" onClick=${() => modal.current?.close()}>Close<//></div>
        <div class="modal-content"><div class="form-grid">
          <label>Name<${Input} inputRef=${nameInput} name="name" required maxlength="64" value=${editor.name}
            placeholder="e.g. Streaming" spellcheck="false" onInput=${event => edit('name', event.currentTarget.value)} /></label>
          <label>Outbound<${Input} as="select" name="target" required value=${editor.target}
            onChange=${event => edit('target', event.currentTarget.value)}>
            ${targets.map(target => html`<option key=${target.value} value=${target.value}>${target.label}</option>`)}<//>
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
            onChange=${event => importFiles(event)} />
            <span class="field-help" role="status">${importStatus}</span>
            <span class="field-help">sing-box source rule sets. Domain suffixes and CIDRs are added to the fields above; other selectors are skipped.</span></label>
        </div></div>
        <div class="modal-footer"><${Button} variant="secondary" disabled=${busy}
          onClick=${() => modal.current?.close()}>Cancel<//>
          <${Button} type="submit" busy=${busy} disabled=${busy || importing}>Save policy<//></div>
      <//>`}
    <//>
  </div>`;
}

export class MitaRouting extends PreactElement {
  static properties = ['routingActive', 'health', 'egress', 'outbounds', 'snapshots', 'finalTarget', 'geoSources', 'geoDat',
    'route', 'restartPending', 'services'];
  static defaults = {routingActive: false, health: {}, egress: {proxies: [], rules: []}, outbounds: [], snapshots: {}, finalTarget: 'direct',
    geoSources: {}, geoDat: {}, route: null, restartPending: false,
    services: {clock: {displayRelativeTime: String}, toast: () => {}, confirm: async () => false}};

  view(props) { return html`<${RoutingView} ...${props} />`; }
}

MitaRouting.define('mita-routing');
