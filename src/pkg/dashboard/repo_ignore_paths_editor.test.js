// Settings -> Repos -> per-repo ignore paths (#21574): the editor renders
// the stored patterns, its empty state, escaping, and the read-only lock.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const src = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'config-governor.js'), 'utf8');
const start = src.indexOf('function repoIgnorePathsEditorHtml');
const end = src.indexOf('/* Per-repo path ignore list (#21574). The textarea', start);
assert.ok(start >= 0 && end > start, 'repoIgnorePathsEditorHtml not found in config-governor.js');
const helper = src.slice(start, end);

const esc = s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
const render = new Function('esc', 'yamlHint', 'settingHelpMark',
  helper + '\nreturn repoIgnorePathsEditorHtml;')(esc, () => '', () => '');

test('empty state says every path is in scope', () => {
  const html = render('acme/flux', [], false);
  assert.match(html, /None - every path in this repo is in scope/);
  assert.match(html, /No patterns: every path in this repo is in scope\./);
  assert.match(html, /data-change-action="setRepoIgnorePaths"/);
  assert.match(html, /data-arg0="acme\/flux"/);
  assert.doesNotMatch(html, /disabled/);
});

test('stored patterns render one per line, escaped', () => {
  const html = render('acme/flux', ['apps/sandbox/**', 'personal-*'], false);
  assert.match(html, /apps\/sandbox\/\*\*\npersonal-\*/);
  assert.match(html, /2 pattern\(s\) out of scope/);
  assert.doesNotMatch(html, /No patterns:/);
});

test('repo name and patterns are escaped', () => {
  const evil = '<img src=x onerror=alert(1)>';
  const html = render(evil, [evil], false);
  assert.ok(!html.includes('<img src=x'), 'raw markup leaked into the editor');
  assert.match(html, /&lt;img src=x onerror=alert\(1\)&gt;/);
});

test('a caller without repo write gets a disabled editor', () => {
  assert.match(render('acme/flux', ['apps/**'], true), /disabled/);
});

test('.hiveignore patterns render read-only and escaped next to the editor', () => {
  const html = render('acme/flux', ['apps/sandbox/**'], false, ['personal-*', '<b>x</b>']);
  assert.match(html, /committed <code>\.hiveignore<\/code> \(read-only/);
  assert.match(html, /<code>personal-\*<\/code>/);
  assert.match(html, /&lt;b&gt;x&lt;\/b&gt;/);
  // The file's patterns are not put into the editable textarea.
  assert.match(html, />apps\/sandbox\/\*\*<\/textarea>/);
  assert.doesNotMatch(render('acme/flux', [], false, []), /hiveignore/);
  assert.doesNotMatch(render('acme/flux', [], false), /hiveignore/);
});
