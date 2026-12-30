// Every list of the governor's modes reads from the least load to the most
// (hivecommons/hive#28292).
// Run: node --test src/pkg/dashboard/governor_mode_order.test.js
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const dir = path.join(__dirname, 'static-src', 'js');
const js = name => fs.readFileSync(path.join(dir, name + '.js'), 'utf8');
const ORDER = ['idle', 'quiet', 'busy', 'surge'];
const constant = js('core').match(/const GOVERNOR_MODES = .*;/)[0];

test('the Cadences tab lists the modes in ascending order', () => {
  const list = js('config-agent').match(/<div class="cadence-mode-list">\s*\$\{([\s\S]*?)\}\s*<\/div>/)[1];
  const drawn = [];
  const c = { idle: 1, quiet: 2, busy: 3, surge: 4 };
  new Function('renderCadenceBuilder', 'c', '_continuous', constant + ' return ' + list)((mode, value) => { drawn.push([mode, value]); return ''; }, c, false);
  assert.deepEqual(drawn, ORDER.map(m => [m, c[m]]));
});

test('there is one copy of the order, and the Governor table uses it', () => {
  assert.match(js('governor-view'), /const modes = GOVERNOR_MODES;/);
  const copies = [];
  for (const f of fs.readdirSync(dir).filter(n => n.endsWith('.js'))) {
    const src = fs.readFileSync(path.join(dir, f), 'utf8');
    for (const m of src.matchAll(/\[\s*'(?:idle|surge)'\s*,\s*'(?:quiet|busy)'\s*,\s*'(?:quiet|busy)'\s*,\s*'(?:idle|surge)'\s*\]/g)) copies.push(f + ': ' + m[0]);
    assert.doesNotMatch(src, /surge: [^,()]+, busy: [^,()]+, quiet: /, f + ' describes the modes in descending order');
  }
  assert.deepEqual(copies, ["core.js: ['idle', 'quiet', 'busy', 'surge']"]);
});
