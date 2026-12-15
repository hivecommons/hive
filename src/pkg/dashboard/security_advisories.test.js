// The account menu's security advisory count (#24076): counts only, unknown
// is never 0, and every repo links to its own GitHub advisories page.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function load() {
  const src = fs.readFileSync(path.join(__dirname, 'static-src/js/security-advisories.js'), 'utf8');
  const names = ['securityAdvisoriesHref', 'securityAdvisoriesStates', 'securityAdvisoriesModel'];
  const fns = names.map(name => {
    const m = src.match(new RegExp('function ' + name + '\\([^\\n]*\\) \\{[\\s\\S]*?\\n    \\}'));
    assert.ok(m, name + ' found');
    return m[0];
  });
  const ctx = vm.createContext({});
  vm.runInContext(fns.join('\n') + '\nthis.model = securityAdvisoriesModel;', ctx);
  return ctx.model;
}
const model = load();
const repo = (name, over) => Object.assign({ repo: name, known: true, open: 0, triage: 0, draft: 0, published: 0, closed: 0 }, over);

test('one repo: the open count links to its advisories page', () => {
  const r = repo('hivecommons/hive', { open: 2, triage: 1, draft: 1, closed: 9, published: 0 });
  const m = model(Object.assign({}, r, { repos: [r] }), 'https://github.com');
  assert.equal(m.hidden, false);
  assert.equal(m.status, 'open');
  assert.equal(m.label, 'Security advisories: 2 open');
  assert.equal(m.links.length, 1);
  assert.equal(m.links[0].href, 'https://github.com/hivecommons/hive/security/advisories');
  assert.equal(m.links[0].label, 'Security advisories: 2 open');
  assert.match(m.links[0].title, /^2 open \(1 in triage, 1 draft\) · 9 closed · 0 published\n/);
});

test('unknown shows a dash with the reason, never 0, and keeps the link', () => {
  const r = repo('hivecommons/hive', { known: false, reason: "the hive's token is not a repository admin, so GitHub would list only some advisories" });
  const m = model({ known: false, reason: 'some repositories could not be counted', open: 0, repos: [r] }, 'https://github.com');
  assert.equal(m.status, 'unknown');
  assert.equal(m.label, 'Security advisories: —');
  assert.doesNotMatch(m.label, /0/);
  assert.match(m.links[0].title, /^Unknown: the hive's token is not a repository admin/);
  assert.equal(m.links[0].href, 'https://github.com/hivecommons/hive/security/advisories');
});

test('several repos: the total plus one link per repo, breakdown in the tooltip', () => {
  const a = repo('o/a', { open: 1, triage: 1 });
  const b = repo('o/b', { open: 2, draft: 2, closed: 3 });
  const m = model({ known: true, open: 3, triage: 1, draft: 2, closed: 3, published: 0, repos: [a, b] }, 'https://ghe.example.com/');
  assert.equal(m.label, 'Security advisories: 3 open');
  assert.deepEqual(m.links.map(l => [l.label, l.href]), [
    ['o/a: 1 open', 'https://ghe.example.com/o/a/security/advisories'],
    ['o/b: 2 open', 'https://ghe.example.com/o/b/security/advisories'],
  ]);
  assert.match(m.title, /\no\/a: 1 open \(1 in triage, 0 draft\)/);
  assert.match(m.title, /\no\/b: 2 open \(0 in triage, 2 draft\) · 3 closed/);
});

test('one unreadable repo makes the total a dash while the others still count', () => {
  const a = repo('o/a', { open: 1, triage: 1 });
  const b = repo('o/b', { known: false, reason: 'listing advisories failed: GitHub answered HTTP 403' });
  const m = model({ known: false, reason: 'some repositories could not be counted', repos: [a, b] }, undefined);
  assert.equal(m.label, 'Security advisories: —');
  assert.deepEqual(m.links.map(l => l.label), ['o/a: 1 open', 'o/b: —']);
  assert.equal(m.links[1].href, 'https://github.com/o/b/security/advisories', 'no base falls back to github.com');
});

test('nothing read yet, or no repos, hides the item', () => {
  assert.equal(model(null, 'https://github.com').hidden, true);
  assert.equal(model({ known: false, repos: [] }, 'https://github.com').hidden, true);
});

// A tiny element stand-in: enough for renderSecurityAdvisories to build links.
function fakeElement(tag) {
  return {
    tag, attrs: {}, dataset: {}, children: [], hidden: true, textContent: '',
    setAttribute(k, v) { this.attrs[k] = v; },
    append(...nodes) { this.children.push(...nodes); },
    replaceChildren(...nodes) { this.children = nodes; },
  };
}

test('the rendered menu item links to the advisories page in a new tab', () => {
  const src = fs.readFileSync(path.join(__dirname, 'static-src/js/security-advisories.js'), 'utf8');
  const body = src.replace(/\n    dashboardScheduleWork[\s\S]*$/, '\n');
  const wrap = fakeElement('div');
  const ctx = vm.createContext({
    window: { _githubBaseUrl: 'https://github.com' },
    document: {
      getElementById: id => (id === 'oc-security-advisories' ? wrap : null),
      createElement: fakeElement,
      createTextNode: text => ({ text }),
    },
  });
  vm.runInContext(body + '\nthis.render = renderSecurityAdvisories;', ctx);
  const r = repo('hivecommons/hive', { open: 1, triage: 1 });
  ctx.render(Object.assign({}, r, { repos: [r] }));
  assert.equal(wrap.hidden, false);
  assert.equal(wrap.children.length, 1);
  const a = wrap.children[0];
  assert.equal(a.tag, 'a');
  assert.equal(a.href, 'https://github.com/hivecommons/hive/security/advisories');
  assert.equal(a.target, '_blank');
  assert.equal(a.rel, 'noopener noreferrer');
  assert.equal(a.children[1].text, 'Security advisories: 1 open ↗');
});
