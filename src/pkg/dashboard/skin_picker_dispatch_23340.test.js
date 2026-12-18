// #23340: the top-bar skin picker's hiveSkinChoose handler must read the
// clicked button from `this`, because the generic action dispatcher calls
// handlers with the element as `this` and no positional argument (the buttons
// declare no data-arg-types).
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = (f) => fs.readFileSync(path.join(__dirname, 'static-src/js', f), 'utf8');

function fn(s, name) {
  const start = s.indexOf('function ' + name + '(');
  assert.ok(start >= 0, name + ' not found');
  let i = s.indexOf('{', s.indexOf(')', start));
  let depth = 0;
  for (; i < s.length; i++) {
    if (s[i] === '{') depth++;
    else if (s[i] === '}' && --depth === 0) return s.slice(start, i + 1);
  }
  throw new Error('unbalanced ' + name);
}

function setup() {
  const puts = [];
  const win = {};
  const doc = {
    readyState: 'loading',
    addEventListener: () => {},
    getElementById: () => null,
    documentElement: { setAttribute: () => {}, removeAttribute: () => {} },
  };
  const ctx = vm.createContext({
    URL,
    window: win,
    document: doc,
    navigator: {},
    history: { replaceState: () => {} },
    localStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {}, key: () => null, length: 0 },
    fetch: (url, opts) => {
      if (opts && opts.method === 'PUT') puts.push(JSON.parse(opts.body));
      return Promise.resolve({ ok: true, json: () => Promise.resolve({}) });
    },
  });
  vm.runInContext(read('skins.js'), ctx);
  const src = read('tooltips-dialogs.js');
  const dispatch = vm.runInContext(
    fn(src, 'hiveResolveActionArgs') + '\n' + fn(src, 'hiveDispatchAction') + '\n(hiveDispatchAction)',
    vm.createContext({ window: win, HIVE_GEN_HANDLERS: {} })
  );
  return { puts, dispatch };
}

function button(skinId) {
  const attrs = { 'data-skin-id': skinId };
  const el = {
    dataset: { action: 'hiveSkinChoose' },
    getAttribute: (k) => (k in attrs ? attrs[k] : null),
  };
  const event = { target: { closest: () => el }, stopPropagation() {}, preventDefault() {} };
  return { el, event };
}

const flush = () => new Promise((r) => setTimeout(r, 0));

test('dispatching hiveSkinChoose for a named skin selects that skin', async () => {
  const { puts, dispatch } = setup();
  const { event } = button('hive/nord');
  assert.equal(dispatch('action', event), true);
  await flush();
  assert.equal(puts.length, 1);
  assert.equal(puts[0].skin_id, 'hive/nord');
  assert.equal(puts[0].scope, 'person');
});

test('dispatching hiveSkinChoose for the default button selects the empty skin', async () => {
  const { puts, dispatch } = setup();
  const { event } = button('');
  assert.equal(dispatch('action', event), true);
  await flush();
  assert.equal(puts.length, 1);
  assert.equal(puts[0].skin_id, '');
});
