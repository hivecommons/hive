// After a restart the board shows the previous process's rows until the hive
// has read it again. One line above the table says so; no row carries a
// "checking" word for it (hivecommons/hive#27873).
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const src = name => fs.readFileSync(path.join(__dirname, 'static-src/js', name + '.js'), 'utf8');
const line = { hidden: true, innerHTML: '' };
const ctx = vm.createContext({
  esc: v => String(v), document: { getElementById: () => line }, _stageTrackerFilter: {},
  formatDashboardTime: value => new Date(value).toISOString().slice(11, 16),
});
vm.runInContext(src('tracker-waiting') + '\n' + src('tracker-health') + '\n' + src('tracker-row-simple'), ctx);

const health = { moving: 2, your_turn: 1, waiting_outside: 0, stuck: 0 };

test('one notice takes the place of the counts while the board is unread', () => {
  ctx.stageTrackerRenderHealth({ health, restart: { at: '2026-12-29T03:36:36Z', unread: 33 } });
  assert.equal(line.hidden, false);
  assert.match(line.innerHTML, />The hive restarted at 03:36 and is reading the board again\.</);
  assert.doesNotMatch(line.innerHTML, /Moving|Checking/);
  ctx.stageTrackerRenderHealth({ health });
  assert.match(line.innerHTML, /Moving 2/);
  assert.doesNotMatch(line.innerHTML, /restarted/);
  ctx.stageTrackerRenderHealth({});
  assert.equal(line.hidden, true);
});

test('an unread row shows its stage only; a stale one still says checking', () => {
  const words = simple => ctx.stageTrackerSimpleLabel(simple, { kind: 'issue' }, 0, {}).words;
  assert.equal(words({ stage: 'Open', unread: true, why: 'As it was' }), 'Open');
  assert.equal(words({ stage: 'Open', checking: true }), 'Open · checking');
});
