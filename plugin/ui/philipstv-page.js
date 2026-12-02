// @ts-nocheck -- plain browser JS served as-is by the core
// philipstv-page: the paired TVs of this system (list, remove) and, inside the
// "Gerät hinzufügen" dialog, the search and pairing (philipstv-add-page). The
// plugin validates everything again and stays authoritative. DOM is built with
// createElement/textContent only. The page runs in a sandboxed iframe: no form
// submit, no fetch of /api, texts via window.smarthome.t.
const PLUGIN_ID = 'philipstv';
const REFRESH_MS = 5000;

// --- texts ---------------------------------------------------------------------
// Inside the sandbox frame of market plugins the page has an opaque origin: it
// cannot fetch /api and cannot submit forms. Texts therefore come from
// window.smarthome.t (the bridge knows the plugin's translations); only
// outside the sandbox the config-schema endpoint is the fallback.

let texts = {};

async function loadTexts() {
  if (window.origin === 'null') return; // sandboxed: no fetch of /api possible
  try {
    const res = await fetch(`/api/v1/admin/plugins/${PLUGIN_ID}/config-schema`, { credentials: 'same-origin' });
    if (!res.ok) return;
    const tr = (await res.json()).translations || {};
    const lang = (document.documentElement.lang || 'de').slice(0, 2);
    texts = { ...(tr.de || {}), ...(tr[lang] || {}) };
  } catch {
    texts = {};
  }
}

/** The text for key, or undefined if neither the bridge nor the fallback knows it. */
function lookup(key) {
  const t = window.smarthome && window.smarthome.t;
  if (typeof t === 'function') {
    const v = t(key);
    if (typeof v === 'string' && v !== '' && v !== key) return v;
  }
  return texts[key];
}

function tr(key, params) {
  let msg = lookup(key);
  if (msg === undefined) msg = key;
  if (params) msg = msg.replace(/\{(\w+)\}/g, (whole, name) => (name in params ? String(params[name]) : whole));
  return msg;
}

const call = (action, payload) => window.smarthome.pluginAction(PLUGIN_ID, action, payload || {});

/** The plugin's own error code ("plugin_wrong_pin" -> "wrong_pin"). */
function errorCode(e) {
  const code = e && e.code ? String(e.code) : '';
  return code.startsWith('plugin_') ? code.slice('plugin_'.length) : code;
}

/** The error in plain language: the translated code, else the message. */
function errorText(e) {
  const code = errorCode(e);
  const known = code ? lookup(`philipstv.err.${code}`) : undefined;
  if (known !== undefined) return known;
  return e && e.message ? e.message : String(e);
}

// --- validation, the same rules as the Go side --------------------------------

const isIPv4 = (s) => /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.test(s) && s.split('.').every((p) => Number(p) <= 255);

/** IPv4 or a host name; the plugin additionally accepts only addresses of the local network. */
export function validHost(h) {
  if (h.length === 0 || h.length > 253) return false;
  if (isIPv4(h)) return true;
  if (h.includes(':')) return /^[0-9a-fA-F:.]+$/.test(h) && (h.match(/:/g) || []).length >= 2 && h.length <= 45;
  return h.split('.').every((l) => l.length > 0 && l.length <= 63 && !l.startsWith('-') && !l.endsWith('-') && /^[A-Za-z0-9_-]+$/.test(l));
}

export const validPIN = (pin) => /^\d{4,8}$/.test(pin);

// --- DOM -----------------------------------------------------------------------

function el(tag, props = {}, ...children) {
  const node = document.createElement(tag);
  Object.assign(node, props);
  node.append(...children);
  return node;
}

function button(label, onClick, className = '') {
  const b = el('button', { type: 'button', textContent: label, className });
  b.addEventListener('click', onClick);
  return b;
}

const style = `
  :host { display: block; padding: 1rem; font-family: inherit; }
  h2 { margin: 0 0 .75rem; font-size: 1.25rem; }
  h3 { margin: 1rem 0 .5rem; font-size: 1rem; }
  .row { display: flex; flex-wrap: wrap; gap: .5rem; align-items: center; }
  .meta { color: var(--color-text-muted, #888); font-size: .85rem; }
  .error { color: var(--color-problem, #c00); }
  .ok { color: var(--color-accent, #080); }
  .table-wrap { overflow-x: auto; }
  table { border-collapse: collapse; width: 100%; }
  th, td { text-align: left; padding: .35rem .6rem; border-bottom: 1px solid var(--color-border, #8883); white-space: nowrap; }
  td.actions { display: flex; gap: .5rem; align-items: center; }
  details { margin-block: .75rem; }
  summary { cursor: pointer; font-weight: 600; margin-bottom: .5rem; }
  label.field { display: grid; gap: .35rem; margin-block: .6rem; max-width: 28rem; }
  /* Same look as the app's controls: the theme tokens reach into the shadow DOM. */
  input {
    font: inherit; padding: var(--space-2, .5rem) var(--space-3, .75rem); min-height: var(--control-height, 2.5rem); box-sizing: border-box;
    border-radius: var(--radius-m, .625rem); border: 1px solid var(--color-border, #8884);
    background: var(--color-surface-raised, #fff); color: var(--color-text, inherit); max-width: 100%;
  }
  input[aria-invalid="true"] { border-color: var(--color-problem, #c00); }
  input.pin { letter-spacing: .4em; font-size: 1.4rem; text-align: center; max-width: 10rem; }
  input:focus-visible { outline: 2px solid var(--color-accent, #0c625c); outline-offset: 1px; }
  button {
    font: inherit; font-weight: 600; cursor: pointer; padding: var(--space-1, .25rem) var(--space-3, .75rem); min-height: 2rem;
    border-radius: var(--radius-m, .625rem); border: 1px solid var(--color-border, #8884);
    background: var(--color-surface-raised, #fff); color: var(--color-text, inherit);
  }
  button:hover:not(:disabled) { border-color: color-mix(in srgb, var(--color-text, #000) 30%, var(--color-border, #8884)); }
  button:focus-visible { outline: 2px solid var(--color-accent, #0c625c); outline-offset: 2px; }
  button:disabled { opacity: .55; cursor: default; }
  button.primary, button.danger { min-height: var(--control-height, 2.5rem); padding-inline: var(--space-4, 1rem); border-color: transparent; }
  button.primary { background: var(--color-accent, #0c625c); color: var(--color-accent-text, #fff); }
  button.danger { background: var(--color-problem, #c0392b); color: #fff; }
`;

const collator = new Intl.Collator(undefined, { sensitivity: 'base', numeric: true });

/** TVs sorted by name (case-insensitive, natural numbers), then address. */
function sortedByName(list) {
  return [...list].sort((a, b) => collator.compare(a.name, b.name) || collator.compare(a.host, b.host));
}

function messageNodes(message) {
  if (!message) return [];
  return [el('p', { className: message.kind, role: message.kind === 'error' ? 'alert' : 'status', textContent: message.text })];
}

class PhilipsTvPage extends HTMLElement {
  data = null; // {tvs}
  message = null; // {kind: 'error' | 'ok', text}
  confirmId = null; // TV waiting for the removal confirmation

  async connectedCallback() {
    this.attachShadow({ mode: 'open' });
    await loadTexts();
    await this.refresh();
    this.timer = setInterval(() => this.refresh(true), REFRESH_MS);
  }

  disconnectedCallback() {
    clearInterval(this.timer);
  }

  async refresh(quiet = false) {
    try {
      this.data = await call('list');
      if (!quiet) this.message = this.message && this.message.kind === 'ok' ? this.message : null;
    } catch (e) {
      if (!quiet) this.message = { kind: 'error', text: `${tr('philipstv.ui.error')}: ${errorText(e)}` };
    }
    this.render();
  }

  render() {
    const parts = [el('style', { textContent: style }), ...messageNodes(this.message)];
    if (this.data) parts.push(this.table(sortedByName(this.data.tvs)));
    parts.push(el('p', {}, button(tr('philipstv.ui.refresh'), () => this.refresh())));
    this.shadowRoot.replaceChildren(...parts);
  }

  table(list) {
    if (list.length === 0) return el('p', { className: 'meta', textContent: tr('philipstv.ui.empty') });
    const th = (k) => el('th', { textContent: tr(k) });
    const rows = list.map((t) => el('tr', {},
      el('td', { textContent: t.name }), el('td', { textContent: t.model }), el('td', { textContent: t.host }),
      el('td', { textContent: tr(`philipstv.status.${t.state}`) }),
      el('td', { className: 'actions' }, ...this.actionsOf(t))));
    return el('div', { className: 'table-wrap' }, el('table', {},
      el('thead', {}, el('tr', {}, th('philipstv.ui.col.name'), th('philipstv.ui.col.model'), th('philipstv.ui.col.host'),
        th('philipstv.ui.col.state'), el('th'))),
      el('tbody', {}, ...rows)));
  }

  actionsOf(t) {
    if (this.confirmId === t.id) {
      return [el('span', { textContent: tr('philipstv.ui.remove_confirm', { name: t.name }) }),
        button(tr('philipstv.ui.remove_yes'), () => this.remove(t), 'danger'),
        button(tr('philipstv.ui.remove_no'), () => { this.confirmId = null; this.render(); })];
    }
    return [button(tr('philipstv.ui.remove'), () => { this.confirmId = t.id; this.render(); })];
  }

  async remove(t) {
    this.confirmId = null;
    this.message = null;
    try {
      await call('remove', { id: t.id });
      this.message = { kind: 'ok', text: tr('philipstv.ui.removed', { name: t.name }) };
    } catch (e) {
      this.message = { kind: 'error', text: errorText(e) };
    }
    await this.refresh(true);
  }
}

if (!customElements.get('philipstv-page')) customElements.define('philipstv-page', PhilipsTvPage);

/**
 * The "Gerät hinzufügen" dialog: searches the network, "Koppeln" starts the
 * pairing (the TV shows a PIN), the PIN completes it. An address is only an
 * optional fallback. No <form>: the sandbox frame does not allow submitting,
 * so buttons and Enter call the handlers directly.
 */
class PhilipsTvAddPage extends HTMLElement {
  phase = 'search'; // search | list | pin | done
  found = [];
  host = ''; // the TV of the pairing in progress
  tvName = ''; // its name for the messages
  manual = { host: '', name: '' };
  pin = '';
  shown = {}; // field errors
  busy = false;
  message = null;
  detailsOpen = false;
  inputs = {};

  async connectedCallback() {
    this.attachShadow({ mode: 'open' });
    await loadTexts();
    this.render();
    await this.search();
  }

  async search() {
    this.phase = 'search';
    this.message = null;
    this.busy = true;
    this.render();
    try {
      this.found = (await call('discover')).tvs || [];
    } catch (e) {
      this.found = [];
      this.message = { kind: 'error', text: errorText(e) };
    }
    this.busy = false;
    this.phase = 'list';
    this.render();
  }

  input(name, labelKey, props = {}) {
    const id = `f-${name}`;
    const target = name === 'pin' ? this : this.manual;
    const input = el('input', { id, type: 'text', value: target[name], autocomplete: 'off', spellcheck: false, ...props });
    input.disabled = this.busy;
    this.inputs[name] = input;
    const err = this.shown[name];
    if (err) input.setAttribute('aria-invalid', 'true');
    const kids = [el('span', { className: 'meta', textContent: tr(labelKey) }), input];
    if (err) kids.push(el('span', { className: 'error', role: 'alert', textContent: err }));
    input.addEventListener('input', () => {
      target[name] = input.value;
      if (this.shown[name]) { // the message goes away as soon as the value is fine
        delete this.shown[name];
        input.removeAttribute('aria-invalid');
        const note = input.parentNode.querySelector('.error');
        if (note) note.remove();
      }
    });
    input.addEventListener('keydown', (ev) => {
      if (ev.key === 'Enter') { ev.preventDefault(); name === 'pin' ? this.confirm() : this.start(this.manual.host.trim(), this.manual.name.trim(), true); }
    });
    return el('label', { className: 'field', htmlFor: id }, ...kids);
  }

  render() {
    const parts = [el('style', { textContent: style }), ...messageNodes(this.message)];
    if (this.phase === 'search') {
      parts.push(el('p', { className: 'meta', role: 'status', textContent: tr('philipstv.add.searching') }));
    } else if (this.phase === 'list') {
      parts.push(el('p', { className: 'meta', textContent: tr('philipstv.add.intro') }), this.foundList(), this.manualBlock(),
        el('p', {}, button(tr('philipstv.add.search_again'), () => this.search())));
    } else if (this.phase === 'pin') {
      const pinInput = this.input('pin', 'philipstv.add.pin', { inputMode: 'numeric', maxLength: 8, className: 'pin', autocomplete: 'one-time-code' });
      const confirm = button(tr(this.busy ? 'philipstv.add.busy' : 'philipstv.add.confirm'), () => this.confirm(), 'primary');
      confirm.disabled = this.busy;
      const cancel = button(tr('philipstv.add.cancel'), () => this.search());
      cancel.disabled = this.busy;
      parts.push(el('p', { textContent: tr('philipstv.add.pin_intro', { name: this.tvName }) }), pinInput, el('div', { className: 'row' }, confirm, cancel));
    } else {
      parts.push(el('p', {}, button(tr('philipstv.add.another'), () => this.search())));
    }
    this.shadowRoot.replaceChildren(...parts);
    if (this.phase === 'pin' && this.inputs.pin) this.inputs.pin.focus();
  }

  foundList() {
    if (this.found.length === 0) return el('p', { className: 'meta', textContent: tr('philipstv.add.none') });
    const rows = sortedByName(this.found).map((t) => el('tr', {},
      el('td', { textContent: t.name }), el('td', { textContent: t.model }), el('td', { textContent: t.host }),
      el('td', {}, button(tr(t.paired ? 'philipstv.add.pair_again' : 'philipstv.add.pair'), () => this.start(t.host, '', false), 'primary'))));
    return el('div', { className: 'table-wrap' }, el('table', {},
      el('thead', {}, el('tr', {}, el('th', { textContent: tr('philipstv.ui.col.name') }), el('th', { textContent: tr('philipstv.ui.col.model') }),
        el('th', { textContent: tr('philipstv.ui.col.host') }), el('th'))),
      el('tbody', {}, ...rows)));
  }

  manualBlock() {
    const details = el('details', { open: this.detailsOpen },
      el('summary', { textContent: tr('philipstv.add.more') }),
      this.input('host', 'philipstv.add.host', { placeholder: '192.168.1.30' }),
      this.input('name', 'philipstv.add.name', { maxLength: 64, placeholder: tr('philipstv.add.name_placeholder') }),
      el('div', { className: 'row' }, button(tr('philipstv.add.pair'), () => this.start(this.manual.host.trim(), this.manual.name.trim(), true), 'primary')));
    details.addEventListener('toggle', () => { this.detailsOpen = details.open; });
    return details;
  }

  /** Starts the pairing: the TV shows a PIN (or, for old sets, is added at once). */
  async start(host, name, fromForm) {
    if (this.busy) return;
    this.message = null;
    this.shown = {};
    if (fromForm && !validHost(host)) {
      this.shown.host = tr('philipstv.val.host');
      this.detailsOpen = true;
      this.render();
      return;
    }
    this.busy = true;
    this.render();
    try {
      const r = await call('pair_start', { host, name });
      if (r.status === 'added') {
        this.message = { kind: 'ok', text: tr('philipstv.add.success', { name: r.name }) };
        this.phase = 'done';
      } else {
        this.host = host;
        this.tvName = r.name;
        this.pin = '';
        this.phase = 'pin';
      }
    } catch (e) {
      this.message = { kind: 'error', text: errorText(e) };
      this.phase = 'list';
    }
    this.busy = false;
    this.render();
  }

  async confirm() {
    if (this.busy) return;
    this.message = null;
    this.shown = {};
    const pin = this.pin.trim();
    if (!validPIN(pin)) {
      this.shown.pin = tr('philipstv.val.pin');
      this.render();
      return;
    }
    this.busy = true;
    this.render();
    try {
      const r = await call('pair_confirm', { host: this.host, pin, name: this.manual.name.trim() });
      this.message = { kind: 'ok', text: tr('philipstv.add.success', { name: r.name }) };
      this.phase = 'done';
    } catch (e) {
      // A PIN is tried once: the TV has to show a new one.
      this.message = { kind: 'error', text: errorText(e) };
      this.phase = 'list';
    }
    this.pin = '';
    this.busy = false;
    this.render();
  }
}

if (!customElements.get('philipstv-add-page')) customElements.define('philipstv-add-page', PhilipsTvAddPage);
