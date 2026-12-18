// Boot-time temporal-dead-zone guard for the generated dashboard.
//
// The served dashboard is one classic script (static/index.html's main
// <script>, externalized with `defer` by webstatic.ExternalizeDashboardScript).
// Because it is deferred, document.readyState is "interactive" while it
// evaluates. A bootstrap that runs inline in the `else` branch of a
// readyState check therefore executes the dashboard pipeline before later
// files in the same concatenated script have initialized their top-level
// let/const declarations, and the page dies with
// "Cannot access 'X' before initialization".
//
// This harness evaluates the real generated script in a stub browser where
// readyState is "interactive", then drains the microtasks and DOMContentLoaded
// listeners the script queued. Any evaluation error, and any TDZ reference,
// fails the test.

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const html = fs.readFileSync(path.join(__dirname, 'static/index.html'), 'utf8');
const MARKER =
  "<script>\n    // Wrap fetch to inject auth token for mutation requests (PUT/POST/PATCH/DELETE)";

function extractMainScript() {
  const start = html.indexOf(MARKER);
  assert.ok(start >= 0, 'the externalized main script marker must be present in static/index.html');
  const bodyStart = start + '<script>'.length;
  const close = html.indexOf('</script>', bodyStart);
  assert.ok(close > bodyStart, 'the main script must be terminated by </script>');
  return html.slice(bodyStart, close);
}

function stubElement() {
  const style = new Proxy(
    {},
    {
      get(target, prop) {
        if (prop === 'setProperty' || prop === 'removeProperty') return () => '';
        if (prop === 'getPropertyValue') return () => '';
        return target[prop];
      },
      set(target, prop, value) {
        target[prop] = value;
        return true;
      },
    }
  );
  const element = {
    style,
    dataset: {},
    classList: { add() {}, remove() {}, toggle() {}, contains() { return false; } },
    children: [],
    hidden: false,
    innerHTML: '',
    textContent: '',
    value: '',
    checked: false,
    scrollHeight: 100,
    clientHeight: 100,
    scrollWidth: 100,
    clientWidth: 100,
    offsetWidth: 100,
    offsetHeight: 100,
    offsetTop: 0,
    offsetLeft: 0,
    scrollTop: 0,
    addEventListener() {},
    removeEventListener() {},
    dispatchEvent() { return true; },
    appendChild(child) { this.children.push(child); return child; },
    insertBefore(child) { this.children.push(child); return child; },
    replaceChildren() { this.children = []; },
    append() {},
    prepend() {},
    before() {},
    after() {},
    remove() {},
    removeChild() {},
    setAttribute() {},
    getAttribute() { return null; },
    removeAttribute() {},
    hasAttribute() { return false; },
    querySelector() { return null; },
    querySelectorAll() { return []; },
    getElementsByClassName() { return []; },
    getElementsByTagName() { return []; },
    closest() { return null; },
    matches() { return false; },
    contains() { return false; },
    cloneNode() { return stubElement(); },
    getBoundingClientRect() { return { left: 0, top: 0, width: 0, height: 0, right: 0, bottom: 0 }; },
    getClientRects() { return []; },
    focus() {},
    blur() {},
    click() {},
    select() {},
    scrollTo() {},
    setPointerCapture() {},
    releasePointerCapture() {},
    hasPointerCapture() { return false; },
    animate() { return { finished: Promise.resolve(), cancel() {}, addEventListener() {} }; },
    play() { return Promise.resolve(); },
    pause() {},
    parentElement: null,
    nextElementSibling: null,
    previousElementSibling: null,
    firstElementChild: null,
    lastElementChild: null,
  };
  return element;
}

function storage() {
  const map = new Map();
  return {
    getItem: key => (map.has(key) ? map.get(key) : null),
    setItem: (key, value) => { map.set(key, String(value)); },
    removeItem: key => { map.delete(key); },
    clear: () => map.clear(),
    key: () => null,
    get length() { return map.size; },
  };
}

function runBundle() {
  const microtasks = [];
  const timed = [];
  const errors = [];
  const listeners = {};
  const elems = new Map();

  const document = {
    readyState: 'interactive',
    documentElement: stubElement(),
    body: stubElement(),
    head: stubElement(),
    currentScript: null,
    _els: elems,
    getElementById(id) {
      if (!elems.has(id)) {
        const el = stubElement();
        el.id = id;
        elems.set(id, el);
      }
      return elems.get(id);
    },
    querySelector() { return null; },
    querySelectorAll() { return []; },
    createElement() { return stubElement(); },
    createElementNS() { return stubElement(); },
    createTextNode() { return {}; },
    createDocumentFragment() { return stubElement(); },
    addEventListener(type, fn) { (listeners[type] = listeners[type] || []).push(fn); },
    removeEventListener() {},
    dispatchEvent() { return true; },
    hasFocus() { return false; },
    execCommand() {},
  };

  const win = {
    document,
    location: { href: 'https://hive.test/', hash: '', search: '', pathname: '/', origin: 'https://hive.test' },
    navigator: { userAgent: 'node', language: 'en', languages: ['en'], onLine: true, sendBeacon() { return true; } },
    innerWidth: 1400,
    innerHeight: 900,
    devicePixelRatio: 1,
    addEventListener(type, fn) { (listeners['win:' + type] = listeners['win:' + type] || []).push(fn); },
    removeEventListener() {},
    matchMedia() { return { matches: false, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {} }; },
    // Never resolve: keeps async render paths from running against stubs. The
    // TDZ failures happen during synchronous evaluation and microtasks.
    fetch() { return new Promise(() => {}); },
    getComputedStyle() { return { getPropertyValue() { return ''; } }; },
    requestAnimationFrame() { return 0; },
    cancelAnimationFrame() {},
    requestIdleCallback(fn) { return 0; },
    cancelIdleCallback() {},
    scrollTo() {},
    setTimeout(fn) { timed.push(fn); return timed.length; },
    clearTimeout() {},
    setInterval() { return 0; },
    clearInterval() {},
  };
  win.window = win;
  win.self = win;
  win.__hiveSkinBoot = {
    layouts: {
      desktop: { order: [], hide: [], collapse: [], spans: {}, regions: {}, widgets: {} },
    },
    active: 'default',
  };

  const sandbox = {
    window: win,
    document,
    localStorage: storage(),
    sessionStorage: storage(),
    navigator: win.navigator,
    location: win.location,
    history: { replaceState() {}, pushState() {}, back() {}, length: 1, state: null },
    screen: { width: 1400, height: 900 },
    performance: { now: () => Date.now() },
    console: { log() {}, warn() {}, error() {}, info() {}, debug() {} },
    setTimeout: win.setTimeout,
    clearTimeout: win.clearTimeout,
    setInterval: win.setInterval,
    clearInterval: win.clearInterval,
    queueMicrotask(fn) { microtasks.push(fn); },
    requestAnimationFrame: win.requestAnimationFrame,
    cancelAnimationFrame: win.cancelAnimationFrame,
    requestIdleCallback: win.requestIdleCallback,
    cancelIdleCallback: win.cancelIdleCallback,
    getComputedStyle: win.getComputedStyle,
    matchMedia: win.matchMedia,
    fetch: win.fetch,
    EventTarget,
    Event,
    CustomEvent,
    URL,
    URLSearchParams,
    AbortController,
    AbortSignal,
    TextEncoder,
    TextDecoder,
    Blob,
    FormData: class { append() {} },
    File: class {},
    EventSource: class { constructor() { this.readyState = 0; } addEventListener() {} close() {} },
    WebSocket: class { constructor() {} addEventListener() {} close() {} send() {} },
    MutationObserver: class { observe() {} disconnect() {} takeRecords() { return []; } },
    ResizeObserver: class { observe() {} unobserve() {} disconnect() {} },
    IntersectionObserver: class { observe() {} unobserve() {} disconnect() {} },
    Notification: class { static requestPermission() { return Promise.resolve('denied'); } },
    BroadcastChannel: class { postMessage() {} close() {} addEventListener() {} },
    crypto: require('node:crypto').webcrypto,
    atob: data => Buffer.from(data, 'base64').toString('binary'),
    btoa: data => Buffer.from(data, 'binary').toString('base64'),
    structuredClone: value => JSON.parse(JSON.stringify(value)),
    CSS: { escape: value => String(value) },
  };
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);

  // A sentinel appended after the bundle proves the whole script evaluated,
  // i.e. every top-level declaration was initialized.
  const source = extractMainScript() + '\n;globalThis.__TDZ_BOOT_SENTINEL__ = true;\n';
  try {
    new vm.Script(source, { filename: 'dashboard-main.js' }).runInContext(sandbox, { timeout: 20000 });
  } catch (error) {
    errors.push({ phase: 'evaluate', error });
  }

  const sentinel = sandbox.__TDZ_BOOT_SENTINEL__ === true;

  const invoke = (phase, fn) => {
    try {
      fn({ type: phase });
    } catch (error) {
      errors.push({ phase, error });
    }
  };
  for (const fn of listeners.DOMContentLoaded || []) invoke('DOMContentLoaded', fn);
  while (microtasks.length) invoke('microtask', microtasks.shift());

  return { errors, sentinel };
}

test('the generated main script evaluates and bootstraps without a temporal dead zone', () => {
  const { errors, sentinel } = runBundle();

  const describe = ({ phase, error }) =>
    `${phase}: ${error && error.name}: ${error && error.message}`;
  assert.equal(
    sentinel,
    true,
    'the main script must evaluate to completion (all top-level declarations initialized): ' +
      errors.map(describe).join('; ')
  );
  assert.deepEqual(errors.map(describe), [], 'boot must not throw');
});

test('the three previously-failing identifiers are never read before initialization', () => {
  const { errors } = runBundle();
  const forbidden = ['NAV_GROUP_DEFAULT_ORDER', 'HIVE_MODAL_SCROLL_EPS', '_acmmEvalData'];
  for (const { phase, error } of errors) {
    const message = String((error && error.message) || '');
    for (const id of forbidden) {
      assert.ok(
        !message.includes(id) || !/before initialization/.test(message),
        `${phase} hit a temporal dead zone for ${id}: ${message}`
      );
    }
  }
});
