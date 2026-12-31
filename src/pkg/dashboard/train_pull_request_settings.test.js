// Settings → Auto-merge → Merge train → Train pull request (#26688): the
// block shows the saved values, a staged edit wins over them, and an edit
// stages only the key it changes.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function load() {
  const context = {
    _configState: { dirty: {}, data: { auto_merge: {} } },
    esc: s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    yamlHint: key => `[${key}]`,
    settingHelpMark: (page, anchor, label, tip) => `(${page}#${anchor} ${tip})`,
  };
  vm.createContext(context);
  const read = name => fs.readFileSync(path.join(__dirname, 'static-src', 'js', name), 'utf8');
  vm.runInContext(read('config-helpers.js'), context);
  const features = read('config-features.js');
  const start = features.indexOf('    function trainPullRequestSettingsHtml(');
  const end = features.indexOf('\n    }\n', start);
  assert.ok(start >= 0 && end > start, 'trainPullRequestSettingsHtml not found');
  vm.runInContext(features.slice(start, end + '\n    }\n'.length), context);
  return context;
}

const input = (html, id) => html.match(new RegExp(`<input[^>]*id="${id}"[^>]*>`))[0];
const staged = context => JSON.parse(JSON.stringify(context._configState.dirty['auto-merge'].train_pull_request));

test('the block shows the saved values and both cautions', () => {
  const html = load().trainPullRequestSettingsHtml({
    enabled: true, repos: ['o/a', 'o/<b>'], bases: ['o/a#main'], batch_size: 2, max_builds: 4, proof_ttl: '45m0s', check_every: '2m0s',
  });
  assert.match(html, /config-toggle-switch on"[^>]*aria-checked="true"/);
  assert.match(input(html, 'am-train-pr-repos'), /value="o\/a, o\/&lt;b&gt;"/);
  assert.match(input(html, 'am-train-pr-bases'), /value="o\/a#main"/);
  assert.match(input(html, 'am-train-pr-batch'), /value="2"/);
  const advanced = html.slice(html.indexOf('<details'));
  assert.match(input(advanced, 'am-train-pr-builds'), /value="4"/);
  assert.match(input(advanced, 'am-train-pr-proof'), /value="45m0s"/);
  assert.match(input(advanced, 'am-train-pr-every'), /value="2m0s"/);
  assert.match(html, /While a train pull request is open, every other PR on that base waits behind the train/);
  assert.match(html, /the train pull request is thrown away\. A merge bot that acts on labels is one example/);
});

test('an unset block is off with the defaults, and a staged edit wins', () => {
  const { trainPullRequestSettingsHtml: render } = load();
  const html = render(undefined, { bases: ['o/a#main'] });
  assert.match(html, /aria-checked="false"/);
  assert.match(input(html, 'am-train-pr-batch'), /value="5"/);
  assert.match(input(html, 'am-train-pr-bases'), /value="o\/a#main"/);
  assert.match(render({ enabled: true }, { enabled: false }), /aria-checked="false"/);
});

test('an edit stages only its own key', () => {
  const context = load();
  context.markDirtyTrainPullRequest('batch_size', 2);
  assert.deepEqual(staged(context), { batch_size: 2 });
  context.markDirtyTrainPullRequest('bases', ' o/a#main, o/a#Release/V6 ,');
  context.markDirtyTrainPullRequest('proof_ttl', '45m');
  assert.deepEqual(staged(context), { batch_size: 2, bases: ['o/a#main', 'o/a#Release/V6'], proof_ttl: '45m' });
});

test('the switch stages on and off', () => {
  const context = load();
  const classes = new Set();
  const el = {
    dataset: {},
    classList: { contains: c => classes.has(c), toggle: c => (classes.delete(c) ? false : !!classes.add(c)) },
    hasAttribute: () => true,
    setAttribute: () => {},
  };
  context.toggleConfigSwitch(el, 'train-pull-request', 'enabled');
  assert.deepEqual(staged(context), { enabled: true });
  context.toggleConfigSwitch(el, 'train-pull-request', 'enabled');
  assert.deepEqual(staged(context), { enabled: false });
});

// The live state from the merge engine is printed beside the toggle
// (#27656): a saved "on" the engine has not picked up must not read as on.
test('the block prints the live state the server resolved, escaped, and nothing when there is none', () => {
  const app = load();
  const pending = app.trainPullRequestSettingsHtml({ enabled: true }, null, { state: 'pending', text: 'on, not yet picked up by the merge engine <x>' });
  assert.match(pending, /id="am-train-pr-live" data-live-state="pending"/);
  assert.match(pending, /<strong>Now: on, not yet picked up by the merge engine &lt;x&gt;\.<\/strong>/);
  assert.match(pending, /Merge trains: test a temporary combined branch before merging/);
  const none = app.trainPullRequestSettingsHtml({ enabled: false });
  assert.match(none, /id="am-train-pr-live" data-live-state=""/);
  assert.doesNotMatch(none, /Now:/);
});
