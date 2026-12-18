// Skins pre-paint sheet (RFC #22969, issue #23000): the cached sheet is a
// first-paint stand-in, and it must be dropped once an authoritative sheet is
// on the document. Left in place it keeps winning the cascade wherever the
// new sheet has no equally specific rule — which is how a previous light-only
// skin's literal body background painted the page canvas light in dark mode.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = (f) => fs.readFileSync(path.join(__dirname, 'static-src/js', f), 'utf8');

function loadBoot(opts) {
  opts = opts || {};
  const elements = {};
  const parent = { removed: [], removeChild(el) { this.removed.push(el.id); delete elements[el.id]; } };
  const mkStyle = (id) => ({
    id: id, tagName: 'STYLE', textContent: '', parentNode: parent,
  });
  if (opts.existingStyle) elements['hive-skin-boot-css'] = mkStyle('hive-skin-boot-css');
  const attrs = {};
  let cached = opts.cached === undefined ? null : opts.cached;
  const ctx = vm.createContext({
    URL,
    window: { location: { href: 'https://hive.example/' } },
    document: {
      documentElement: {
        setAttribute(k, v) { attrs[k] = v; },
        removeAttribute(k) { delete attrs[k]; },
      },
      head: { appendChild(el) { elements[el.id] = el; } },
      getElementById: (id) => elements[id] || null,
      createElement: () => mkStyle(''),
    },
    localStorage: {
      _s: cached === null ? {} : { 'hive.skin.cache.v1': cached },
      getItem(k) { return Object.prototype.hasOwnProperty.call(this._s, k) ? this._s[k] : null; },
      setItem(k, v) { this._s[k] = String(v); },
      removeItem(k) { delete this._s[k]; },
    },
  });
  vm.runInContext(read('skin-boot.js') + '\nthis.drop = window.hiveSkinDropBootStyle;', ctx);
  ctx.elements = elements;
  ctx.attrs = attrs;
  ctx.parent = parent;
  return ctx;
}

test('a cached skin paints before first paint and marks the skin active', () => {
  const cached = JSON.stringify({ v: 1, id: 'hive/basic-view', digest: 'sha256:x', css: 'body{background:#f9fbfa}', layouts: null });
  const ctx = loadBoot({ cached });
  const style = ctx.elements['hive-skin-boot-css'];
  assert.ok(style, 'pre-paint sheet created from the cache');
  assert.equal(style.textContent, 'body{background:#f9fbfa}');
  assert.equal(ctx.attrs['data-skin-active'], 'on');
  assert.equal(ctx.attrs['data-skin-id'], 'hive/basic-view');
});

test('dropping the pre-paint sheet keeps the applied skin flags', () => {
  const cached = JSON.stringify({ v: 1, id: 'hive/basic-view', digest: 'sha256:x', css: 'body{background:#f9fbfa}', layouts: null });
  const ctx = loadBoot({ cached });
  assert.ok(ctx.elements['hive-skin-boot-css'], 'pre-paint sheet exists before the drop');
  ctx.drop();
  assert.equal(ctx.elements['hive-skin-boot-css'], undefined, 'pre-paint sheet removed');
  assert.deepEqual(ctx.parent.removed, ['hive-skin-boot-css']);
  // The skin is still applied: html[data-skin-active] drives layout CSS, so
  // dropping the stand-in must not clear the flags the live sheet owns.
  assert.equal(ctx.attrs['data-skin-active'], 'on');
  assert.equal(ctx.attrs['data-skin-id'], 'hive/basic-view');
});

test('no cache means no pre-paint sheet, and a drop is a no-op', () => {
  const ctx = loadBoot({});
  assert.equal(ctx.elements['hive-skin-boot-css'], undefined);
  ctx.drop();
  assert.equal(ctx.elements['hive-skin-boot-css'], undefined);
});
