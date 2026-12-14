// Activity monitor per-person clanker counts (hivecommons/hive#22383): the
// hover card on a person's icon, the off-by-default Group → Contributor
// option and its one-chip header. Helpers are lifted out of index.html so
// this runs against the shipped source.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');

function pick(re, what) {
  const m = html.match(re);
  assert.ok(m, what + ' not found in index.html');
  return m[0];
}
const fn = (name) => pick(new RegExp('function ' + name + '\\([^)]*\\) \\{[\\s\\S]*?\\n    \\}\\n'), name);

const src = [
  "const esc = (s) => String(s == null ? '' : s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/\"/g, '&quot;');",
  'var _stageTracker = null;',
  pick(/const STAGE_TRACKER_GROUP_KEY_PREFIX = '[^\n]*';/, 'STAGE_TRACKER_GROUP_KEY_PREFIX'),
  pick(/const STAGE_TRACKER_PERSON_UNKNOWN = '[^\n]*';/, 'STAGE_TRACKER_PERSON_UNKNOWN'),
  fn('stageTrackerPersonKey'), fn('stageTrackerPersonCountsText'), fn('stageTrackerPersonCardText'), fn('stageTrackerPerson'),
  fn('stageTrackerWithPersonCard'), fn('stageTrackerRowPerson'), fn('stageTrackerPersonGroups'), fn('stageTrackerPersonGroupHeaderHtml'),
].join('\n');
const api = new Function(src + '; return { card: stageTrackerPersonCardText, withCard: stageTrackerWithPersonCard, rowPerson: stageTrackerRowPerson, groups: stageTrackerPersonGroups, header: stageTrackerPersonGroupHeaderHtml, setData: (d) => { _stageTracker = d; } };')();

const data = { people: {
  karibhou: { login: 'Karibhou', kind: 'clanker', clanker: true, agent: 'contributor', backend: 'claude', model: 'claude-opus-5-5',
    week: { issues_filed: 0, prs_opened: 1, prs_merged: 1, claims: 1 }, all_time: { issues_filed: 2, prs_opened: 4, prs_merged: 2, claims: 1 } },
  pat: { login: 'pat', kind: 'human', week: { issues_filed: 1, prs_opened: 0, prs_merged: 0, claims: 0 }, all_time: { issues_filed: 3, prs_opened: 0, prs_merged: 0, claims: 0 } },
} };

test('card names the clanker identity and splits this week from all on record', () => {
  const c = api.card('karibhou', data.people.karibhou);
  assert.strictEqual(c, "@Karibhou's clanker — claude · claude-opus-5-5 (agent contributor)\n"
    + 'This week: 0 issues filed · 1 PR opened · 1 merged · 1 claim\n'
    + 'All on record: 2 issues filed · 4 PRs opened · 2 merged · 1 claim');
});

test('a person without a registered clanker shows their plain human counts', () => {
  const c = api.card('pat', data.people.pat);
  assert.ok(c.startsWith('@pat — no registered clanker; their own counts\n'), c);
  assert.ok(c.includes('This week: 1 issue filed') && c.includes('All on record: 3 issues filed'), c);
  assert.strictEqual(api.card('nobody', null), '');
});

test('the card rides the icon as an SVG <title>: rows keep their markup otherwise', () => {
  const svg = '<svg class="ham-author-ico" viewBox="0 0 16 16"><path d="M0 0"/></svg>';
  const out = api.withCard(svg, '@KARIBHOU', data);
  assert.ok(out.startsWith(`<svg class="ham-author-ico" viewBox="0 0 16 16"><title>@Karibhou's clanker`), out);
  assert.ok(out.endsWith('<path d="M0 0"/></svg>'), out);
  // No entry, no payload: byte for byte unchanged.
  assert.strictEqual(api.withCard(svg, 'stranger', data), svg);
  api.setData(null);
  assert.strictEqual(api.withCard(svg, 'karibhou'), svg);
  api.setData(data);
  assert.notStrictEqual(api.withCard(svg, 'karibhou'), svg, 'reads the live payload when none is passed');
  api.setData(null);
});

test('rows group by PR author, covering PR author, claim holder, then filer', () => {
  const rows = [
    { repo: 'o/r', number: 1, kind: 'pr', author: 'Karibhou' },
    { repo: 'o/r', number: 2, kind: 'issue', author: 'pat', linked_prs: [{ number: 9, author: 'karibhou' }] },
    { repo: 'o/r', number: 3, kind: 'issue', author: 'lee', claimant: { kind: 'person', login: 'pat' } },
    { repo: 'o/r', number: 4, kind: 'issue', author: 'pat' },
    { repo: 'o/r', number: 5, kind: 'issue' },
  ];
  assert.deepStrictEqual(rows.map(api.rowPerson), ['karibhou', 'karibhou', 'pat', 'pat', '']);
  const g = api.groups(rows, { collapsed: { '@pat': true } });
  assert.deepStrictEqual(g.map(x => [x.repo, x.count, x.collapsed]), [['@karibhou', 2, false], ['@pat', 2, true], ['@', 1, false]]);
  assert.strictEqual(g[0].key, 'group:@karibhou');
});

test('a contributor header carries one muted count chip and the card as its hover', () => {
  const [g] = api.groups([{ kind: 'pr', author: 'karibhou' }, { kind: 'pr', author: 'karibhou' }], {});
  const h = api.header(g, data);
  assert.strictEqual((h.match(/class="ham-badge ham-group-chip"/g) || []).length, 1, h);
  assert.ok(h.includes('>2</span>') && h.includes(`<span class="ham-group-name" title="@Karibhou's clanker`), h);
  assert.ok(h.includes('data-action="hamGroupToggle" data-arg0="@karibhou"'), h);
  assert.ok(!h.includes('ham-group-attn') && !h.includes('ham-group-dist'), 'no extra counters on a contributor header');
  const none = api.header(api.groups([{ kind: 'issue' }], {})[0], data);
  assert.ok(none.includes('(no contributor)') && none.includes('title="1 row"'), none);
});

test('grouping is offered and off by default', () => {
  assert.ok(/const STAGE_TRACKER_GROUPS = \['none', 'repo', 'contributor'\];/.test(html));
  assert.ok(/const STAGE_TRACKER_GROUP_DEFAULT = 'none';/.test(html));
  assert.ok(html.includes('<option value="repo">Repo</option><option value="contributor">Contributor</option>'));
});
