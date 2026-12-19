// Runs section empty state (hivecommons/hive). A run is long staged work
// (spec -> plan -> implement) with owner checkpoints, so a bare "No active
// runs." told a first-time operator nothing about what the section is for or
// why their hive has none. This executes the shipped helpers in a vm against
// the three /api/status shapes the section can see, so the wording can never
// drift back into silence or into claiming a feature is off when it is on.
// Run: node --test src/pkg/dashboard/*.test.js
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const file = path.join(__dirname, 'static-src', 'js', 'governor-view.js');
const source = fs.readFileSync(file, 'utf8');

const lift = (name) => {
  const found = source.match(new RegExp('    function ' + name + '\\([^\\n]*\\) \\{[\\s\\S]*?\\n    \\}'));
  assert.ok(found, name + ' not found in governor-view.js');
  return found[0];
};
const docLine = source.match(/^ {4}const RUNS_DOC_URL = .*$/m);
assert.ok(docLine, 'RUNS_DOC_URL not found');

const ctx = vm.createContext({
  escapeHtml: (s) => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
});
vm.runInContext([docLine[0], lift('runsEmptyReason'), lift('runsEmptyStateHtml'),
  'this.RUNS_DOC_URL = RUNS_DOC_URL;',
  'this.runsEmptyReason = runsEmptyReason;',
  'this.runsEmptyStateHtml = runsEmptyStateHtml;'].join('\n'), ctx);
const { runsEmptyReason, runsEmptyStateHtml, RUNS_DOC_URL } = ctx;

const text = (html) => html.replace(/<[^>]*>/g, ' ').replace(/\s+/g, ' ');
const DOC = 'https://docs.hivecommons.dev/docs/hive/spektacular-runs';

test('the reason is read off the status frame the cards use', () => {
  // Absent spektacular: the hub only publishes it when a planning engine is
  // enabled, so no stage observer is installed and no run can be admitted.
  assert.equal(runsEmptyReason(null), 'unconfigured');
  assert.equal(runsEmptyReason(undefined), 'unconfigured');
  assert.equal(runsEmptyReason({}), 'unconfigured');
  assert.equal(runsEmptyReason({ spektacular: null }), 'unconfigured');
  // Enabled but the CLI probe found nothing: stages would fail once launched.
  assert.equal(runsEmptyReason({ spektacular: { present: false } }), 'binary-missing');
  // Configured and simply quiet right now.
  assert.equal(runsEmptyReason({ spektacular: { present: true, engine: 'spektacular' } }), 'idle');
});

test('each reason renders its own sentence, never a bare "No active runs."', () => {
  const unconfigured = runsEmptyStateHtml({});
  const missing = runsEmptyStateHtml({ spektacular: { present: false } });
  const idle = runsEmptyStateHtml({ spektacular: { present: true } });

  assert.match(text(unconfigured), /not configured on this hive/);
  assert.match(text(unconfigured), /runs\.spektacular\.enabled/, 'names the setting that turns run stages on');
  assert.match(text(missing), /Spektacular CLI was not found/);
  assert.match(text(idle), /No active runs right now\./);

  // The three states never share their "why" sentence, so an operator cannot
  // read a disabled feature as an idle one or the reverse.
  const why = (html) => text(html).trim();
  assert.notEqual(why(unconfigured), why(missing));
  assert.notEqual(why(unconfigured), why(idle));
  assert.notEqual(why(missing), why(idle));
});

test('every state says what Runs is and links the page that explains it', () => {
  for (const status of [{}, { spektacular: { present: false } }, { spektacular: { present: true } }]) {
    const html = runsEmptyStateHtml(status);
    const line = text(html);
    assert.match(line, /spec → plan → implement/, 'the stage rail is named in one sentence');
    assert.match(line, /checkpoints/, 'the owner-approval checkpoint is named');
    assert.ok(html.indexOf('href="' + DOC + '"') >= 0, 'links the Spektacular runs doc');
    assert.match(html, /target="_blank" rel="noopener"/);
  }
  assert.equal(RUNS_DOC_URL, DOC);
});

test('renderRuns uses the helper, and only labels 0 active as unconfigured', () => {
  assert.match(source, /setIfChanged\(el, runsEmptyStateHtml\(window\._lastStatus \|\| null\)\)/, 'the empty grid renders the explained state');
  // The bare line survives only for the history-only case (finished runs but
  // nothing active), where "No active runs." is the accurate sentence.
  assert.equal((source.match(/>No active runs\.<\/div>/g) || []).length, 1, 'the bare empty line is no longer the whole empty state');
  // "0 active" stays the count; the suffix is a reason, not a second count,
  // and it is attached only when the hive has no run stages at all.
  assert.match(source, /activeRuns\.length \+ ' active'/);
  assert.match(source, /!runs\.length && emptyReason === 'unconfigured' \? ' · not configured' : ''/);
});
