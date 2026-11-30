const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static/index.html'), 'utf8');
const start = html.indexOf('    // Keep the current pack\'s declared requirements visible');
const end = html.indexOf('    function render(data)', start);
assert.ok(start >= 0 && end > start);
const esc = s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');

test('current level checklist follows fresh preflight without a reload', async () => {
  const el = { hidden: true, innerHTML: '' };
  let reply = { ready: false, unmet: [
    { reason: 'Input classifier needs an endpoint', settings: 'Security', anchor: '#config/governor/Security/ioscan.classifier' },
    { reason: 'Trajectory Review needs a reviewer', settings: 'Features', anchor: '#config/governor/Features/governor.trajectory.endpoint' },
  ] };
  const calls = [];
  const fetch = async url => { calls.push(url); return { ok: true, json: async () => reply }; };
  const checklist = new Function('document', 'fetch', 'esc', 'setInterval', html.slice(start, end) + '\nreturn { refreshACMMChecklist, updateACMMChecklist };')({ getElementById: () => el }, fetch, esc, () => 1);
  await checklist.refreshACMMChecklist(5);
  assert.equal(el.hidden, false);
  assert.match(el.innerHTML, /Input classifier needs an endpoint/);
  assert.match(el.innerHTML, /Trajectory Review needs a reviewer/);
  assert.match(el.innerHTML, /href="#config\/governor\/Security\/ioscan.classifier"/);
  assert.match(el.innerHTML, /href="#config\/governor\/Features\/governor.trajectory.endpoint"/);
  reply = { ready: true, unmet: [] };
  await checklist.refreshACMMChecklist(5);
  assert.equal(el.hidden, true);
  assert.equal(el.innerHTML, '');
  assert.deepEqual(calls, ['/api/packs/5/preflight', '/api/packs/5/preflight']);
});
