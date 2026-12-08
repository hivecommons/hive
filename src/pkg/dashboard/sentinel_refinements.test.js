// Security tab sentinel refinement proposals (hivecommons/hive#22246,
// #22247): the panel groups recorded releases into proposed (path, shape)
// refinements with Confirm and Dismiss, lists confirmed refinements with
// Revert, escapes every API value, and the actions POST to the API and
// repaint from the response.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = (f) => fs.readFileSync(path.join(__dirname, 'static-src/js', f), 'utf8');

function loadPanel(globals) {
  const ctx = vm.createContext(Object.assign({
    esc: (s) => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    formatDashboardDateTime: (at) => String(at || '').slice(0, 10),
    yamlHint: () => '',
  }, globals || {}));
  vm.runInContext(read('config-sentinel.js') + '\nthis.render = renderSentinelRefinementsPanel; this.act = sentinelRefinementAction;', ctx);
  return ctx;
}

test('panel: proposals with supporting releases, confirmed with revert', () => {
  const P = loadPanel();
  const html = P.render({
    proposals: [{
      path: 'discord/package.json',
      shape: 'package.json scripts-only',
      releases: [
        { repo: 'hivecommons/hive', number: 22173, released_by: 'clubanderson', at: '2026-12-07T22:35:20Z' },
        { repo: 'myorg/repo1', number: 5, released_by: 'danathar', at: '2026-12-08T09:00:00Z' },
      ],
    }],
    confirmed: [{ path: '.github/workflows/mutation.yml', shape: 'workflow non-permission hunks' }],
  });
  assert.match(html, /Do not alert on <code>package\.json scripts-only<\/code> under <code>discord\/package\.json<\/code>/);
  assert.match(html, /hivecommons\/hive#22173 by @clubanderson/);
  assert.match(html, /myorg\/repo1#5 by @danathar/);
  assert.equal((html.match(/data-action="sentinelRefinementAction"/g) || []).length, 3,
    'two proposal buttons and one revert button');
  assert.match(html, /data-arg0="confirm" data-arg1="discord\/package\.json" data-arg2="package\.json scripts-only"/);
  assert.match(html, /data-arg0="dismiss" data-arg1="discord\/package\.json"/);
  assert.match(html, /data-arg0="revert" data-arg1="\.github\/workflows\/mutation\.yml"/);
  assert.match(html, /Confirmed refinements/);
});

test('panel: empty states and escaping of API values', () => {
  const P = loadPanel();
  let html = P.render({ proposals: [], confirmed: [] });
  assert.match(html, /No unconfirmed proposals/);
  assert.doesNotMatch(html, /Confirmed refinements/);
  html = P.render({
    proposals: [{
      path: '<img src=x onerror=alert(1)>',
      shape: 'package.json scripts-only',
      releases: [{ repo: 'o/r', number: 1, released_by: '<b>evil', at: '' }],
    }],
    confirmed: [],
  });
  assert.ok(!html.includes('<img'), 'paths are escaped');
  assert.ok(!html.includes('<b>'), 'logins are escaped');
  assert.match(html, /&lt;img src=x onerror=alert\(1\)&gt;/);
});

test('action: confirm posts the pair and repaints from the response', async () => {
  const calls = [];
  const host = { innerHTML: '' };
  const P = loadPanel({
    fetch: (url, opts) => {
      calls.push({ url, opts });
      return Promise.resolve({
        ok: true,
        json: () => Promise.resolve({ proposals: [], confirmed: [{ path: 'p', shape: 's' }] }),
      });
    },
    document: { getElementById: (id) => (id === 'sentinel-refinements-host' ? host : null) },
  });
  await P.act('confirm', 'discord/package.json', 'package.json scripts-only');
  assert.equal(calls.length, 1);
  assert.equal(calls[0].url, '/api/sentinel/refinements/confirm');
  assert.equal(calls[0].opts.method, 'POST');
  assert.deepEqual(JSON.parse(calls[0].opts.body), { path: 'discord/package.json', shape: 'package.json scripts-only' });
  assert.match(host.innerHTML, /Confirmed refinements/, 'the panel is repainted from the response');
});

test('action: a refused action surfaces the error, never silently', async () => {
  const host = { innerHTML: '', injected: '' };
  host.insertAdjacentHTML = (pos, html) => { host.injected = html; };
  const P = loadPanel({
    fetch: () => Promise.resolve({ ok: false, status: 403, json: () => Promise.resolve({ error: 'owner access required' }) }),
    document: { getElementById: (id) => (id === 'sentinel-refinements-host' ? host : null) },
  });
  await P.act('dismiss', 'p', 's');
  assert.match(host.injected, /owner access required/);
});

test('panel: auto-refinement journal lists supporting releases and Revert (#22248)', () => {
  const P = loadPanel();
  const html = P.render({
    proposals: [],
    confirmed: [],
    auto_refine: { enabled: true, min_releases: 3, max_shapes: 5 },
    auto: [
      {
        path: 'discord/package.json',
        shape: 'package.json scripts-only',
        applied_at: '2026-12-08T10:00:00Z',
        releases: [
          { repo: 'o/r', number: 1, head: 'h1', released_by: 'alice', at: '2026-12-08T09:00:00Z' },
          { repo: 'o/r', number: 2, head: 'h2', released_by: '<b>bob', at: '2026-12-08T09:10:00Z' },
          { repo: 'o/r', number: 3, head: 'h3', released_by: 'carol', at: '2026-12-08T09:20:00Z' },
        ],
      },
      {
        path: '.github/workflows/ci.yml',
        shape: 'workflow non-permission hunks',
        applied_at: '2026-12-01T10:00:00Z',
        releases: [],
        reverted_at: '2026-12-02T10:00:00Z',
        reverted_by: 'dana',
      },
    ],
  });
  assert.match(html, /Automatic refinements/);
  assert.match(html, /Auto-refinement is on: a pair released at 3 distinct heads/);
  assert.match(html, /from 3 release\(s\) at distinct heads/);
  assert.match(html, /o\/r#1 by @alice/);
  assert.ok(!html.includes('<b>'), 'logins are escaped');
  assert.equal((html.match(/data-arg0="revert"/g) || []).length, 1, 'only the active entry can be reverted');
  assert.match(html, /data-arg0="revert" data-arg1="discord\/package\.json" data-arg2="package\.json scripts-only"/);
  assert.match(html, /Reverted by @dana/);
});
