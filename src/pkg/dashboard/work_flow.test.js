// The Throughput section's "Where the work went" chart
// (hivecommons/hive#28087): static/work-flow.js draws what /api/work-flow
// counted, at any width, and the picture it exports names no item or person.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const wf = require('./static/work-flow.js');
const { workFlowFixture, workFlowItemsFixture } = require('./testdata/work-flow-fixture.cjs');

const WIDTH = 1100;
const FLOW = wf.VIEW_FLOW, STAGES = wf.VIEW_STAGES;
const bandsOf = svg => [...svg.matchAll(/<g class="wtw-band[^"]*" data-wtw-band="([^"]+)" data-wtw-count="(\d+)".*?data-wtw-h="([\d.]+)"/g)]
  .map(m => ({ id: m[1], count: Number(m[2]), height: Number(m[3]) }));
const sum = (list, key) => list.reduce((n, x) => n + x[key], 0);
const resolved = name => ({ good: '#0a0' }[name] || '#123456');

test('one band per source and outcome that has issues, each as high as its share', () => {
  const dto = workFlowFixture();
  const bands = bandsOf(wf.chartSvg(dto, FLOW, WIDTH));
  const sources = bands.filter(b => b.id.startsWith('source:')), outcomes = bands.filter(b => b.id.startsWith('outcome:'));
  assert.equal(sources.length, dto.sources.length);
  assert.equal(outcomes.length, dto.outcomes.filter(o => o.count).length);
  assert.ok(dto.outcomes.some(o => !o.count), 'the fixture has an empty outcome, which draws nothing');
  assert.equal(sum(sources, 'count'), dto.total);
  assert.equal(sum(outcomes, 'count'), dto.total);
  for (const b of bands) assert.ok(Math.abs(b.height - b.count / dto.total * wf.TRUNK_PX) < 0.01, b.id + ' is ' + b.height);
});

test('by stage: what waits and what closed at each step, and the total adds up', () => {
  const dto = workFlowFixture();
  const bands = bandsOf(wf.chartSvg(dto, STAGES, WIDTH));
  assert.deepEqual(bands.map(b => b.count), dto.stages.slice(0, -1).flatMap(s => [s.waiting, s.closed]).filter(Boolean));
  assert.equal(sum(bands, 'count') + dto.stages.at(-1).entered, dto.total);
  for (const b of bands) assert.ok(Math.abs(b.height - b.count / dto.total * wf.TRUNK_PX) < 0.01, b.id + ' is ' + b.height);
  const worst = dto.stages.slice(0, -1).reduce((a, s) => s.waiting + s.closed > a.waiting + a.closed ? s : a);
  assert.ok(wf.headline(dto, STAGES).startsWith(`The biggest stop is ${worst.label}: ${worst.waiting + worst.closed} of 64 issues`));
});

test('following one source: its own numbers in every band and in the stage view', () => {
  const dto = workFlowFixture(), key = 'role:strategist', src = dto.sources.find(b => b.key === key);
  const bands = bandsOf(wf.chartSvg(dto, FLOW, WIDTH, key));
  assert.equal(sum(bands.filter(b => b.id.startsWith('outcome:')), 'count'), src.count);
  // The bands keep their whole height; the source's share is drawn on top.
  assert.equal(Math.round(sum(bands.filter(b => b.id.startsWith('outcome:')), 'height')), wf.TRUNK_PX);
  const flows = Object.keys(dto.flows[key]).length, sides = new Set(Object.keys(dto.flows[key]).map(k => k === 'merged')).size;
  assert.equal(wf.chartSvg(dto, FLOW, WIDTH, key).split('class="wtw-trace"').length - 1, flows + sides);
  const stages = wf.only(dto, key).stages;
  assert.equal(stages[0].entered, src.count);
  assert.equal(sum(bandsOf(wf.chartSvg(dto, STAGES, WIDTH, key)), 'count') + stages.at(-1).entered, src.count);
  assert.match(wf.headline(dto, FLOW, key), new RegExp(`^${dto.flows[key].merged || 0} of ${src.count} issues from Strategist opened in the last 7 days`));
});

test('the headline and the caption follow the filters', () => {
  const at = q => wf.headline(workFlowFixture(q), FLOW);
  assert.equal(at({ hours: 168 }), '31 of 64 issues opened in the last 7 days have merged, 48%.');
  assert.match(at({ hours: 720, repos: ['example-org/app'] }), /opened in the last 30 days in app have merged/);
  assert.match(at({ hours: 168, repos: ['example-org/app', 'example-org/docs'] }), /in the last 7 days in app and docs have merged/);
  const picked = workFlowFixture({ from: '2026-12-01', to: '2026-12-14' });
  assert.match(wf.headline(picked, FLOW), /opened from .*Dec.*1\b.* to .*Dec.*14\b.*\(UTC\)/);
  assert.match(wf.cohort(picked), /^Issues opened from .* Every issue is counted once\. As of /);
  // Two repositories of one name are told apart.
  const dto = workFlowFixture({ hours: 168 });
  dto.repos = ['a/x', 'b/x'];
  assert.match(wf.headline(dto, FLOW), /in a\/x and b\/x have/);
});

test('comparing: a change beside each count that is on record, and none beside the rest', () => {
  const dto = workFlowFixture({ hours: 168, compare: true });
  const svg = wf.chartSvg(dto, FLOW, WIDTH), merged = dto.outcomes[0];
  assert.ok(svg.includes(`+${merged.count - merged.previous}</tspan>  Merged`));
  const open = svg.slice(svg.indexOf('data-wtw-band="outcome:in-review"'));
  assert.ok(!/[+±−]\d/.test(open.slice(0, open.indexOf('</g>'))));
  assert.match(wf.compared(dto), /^Against the 7 days before, at the same age: opened ±0 \(64, was 64\), merged \+8 \(31, was 23\), closed without a merge \+2/);
  assert.equal(wf.compared(workFlowFixture()), '');
  dto.previous.outcomes = false;
  assert.match(wf.compared(dto), /Merges are not compared/);
  dto.previous.known = false;
  assert.match(wf.compared(dto), /^No comparison/);
});

test('names never overlap: every label in a column keeps its own line', () => {
  const dto = workFlowFixture();
  dto.sources = Array.from({ length: 14 }, (_, i) => ({ key: 'r' + i, label: 'Role ' + i, definition: 'x', count: i ? 1 : dto.total - 13 }));
  const svg = wf.chartSvg(dto, FLOW, WIDTH);
  const ys = [...svg.matchAll(/<text x="[\d.]+" y="([\d.]+)" text-anchor="end"/g)].map(m => Number(m[1])).sort((a, b) => a - b);
  assert.equal(ys.length, 14);
  ys.slice(1).forEach((y, i) => assert.ok(y - ys[i] >= 16, 'labels at ' + ys[i] + ' and ' + y));
});

test('a narrow card gets bars with the same numbers, largest first', () => {
  const dto = workFlowFixture();
  const counts = html => [...html.matchAll(/data-wtw-band="([^"]+)" data-wtw-count="(\d+)"/g)].map(m => [m[1], Number(m[2])]);
  for (const trace of ['', 'role:guide']) {
    for (const view of [FLOW, STAGES]) {
      const wide = counts(wf.chartSvg(dto, view, WIDTH, trace)).filter(([, n]) => n), narrow = counts(wf.barsHtml(dto, view, trace)).filter(([id]) => view === FLOW || id !== 'outcome:merged');
      assert.deepEqual(new Map(narrow.sort()), new Map(wide.sort()));
    }
  }
  const outcomes = counts(wf.barsHtml(dto, FLOW)).filter(([id]) => id.startsWith('outcome:')).map(([, n]) => n);
  assert.deepEqual(outcomes, [...outcomes].sort((a, b) => b - a));
  assert.ok(!wf.barsHtml(dto, FLOW).includes('wtw-ribbon'));
});

test('the table has every number, the empty bands too', () => {
  const dto = workFlowFixture();
  const rows = [...wf.tableHtml(dto, FLOW).matchAll(/<tr><th scope="row">([^<]+)<\/th><td>(\d+)<\/td>/g)];
  assert.equal(rows.length, dto.sources.length + 1 + dto.outcomes.length);
  assert.equal([...wf.tableHtml(dto, STAGES).matchAll(/<th scope="row">/g)].length, dto.stages.length);
  const compared = wf.tableHtml(workFlowFixture({ hours: 168, compare: true }), FLOW);
  assert.ok(compared.includes('Period before') && compared.includes('not on record'));
});

test('the exported picture follows the filters and holds counts and category names only', () => {
  const dto = workFlowFixture({ hours: 168, repos: ['example-org/app'], compare: true });
  for (const [view, trace] of [[FLOW, ''], [FLOW, 'role:guide'], [STAGES, ''], [STAGES, 'role:guide']]) {
    const svg = wf.exportSvg(dto, view, resolved, 'Inter, "Segoe UI"', trace);
    assert.ok(svg.startsWith('<svg xmlns="http://www.w3.org/2000/svg"'));
    for (const secret of ['Example title', 'example-org', 'in app', 'github.com', 'href', 'data-wtw', '<a ', '<script', 'var(--', 'https:']) {
      assert.ok(!svg.includes(secret), view + ' export contains ' + secret);
    }
    // The namespace is the only address in it.
    assert.equal(svg.split('://').length, 2);
    assert.ok(svg.includes('Issues opened in the last 7 days in 1 of 3 repositories'));
    assert.ok(svg.includes('Against the 7 days before'));
  }
});

test('a window the records do not cover says so, on the card and the picture', () => {
  assert.equal(wf.coverage(workFlowFixture()), '');
  const dto = workFlowFixture({ hours: 168, record: '2026-12-26T12:00:00Z', notes: ['One repository has no issue record yet and is not counted.'] });
  assert.match(wf.coverage(dto), /covers only 3 of the 7 days/);
  const svg = wf.exportSvg(dto, FLOW, resolved, '');
  assert.ok(svg.includes('covers only 3 of the') && svg.includes(dto.notes[0]));
  const early = workFlowFixture({ from: '2026-12-01', to: '2026-12-02' });
  early.from = early.to;
  assert.match(wf.coverage(early), /starts after this range/);
});

test('a band says what it counts and how long it took, and nothing it is given is markup', () => {
  const dto = workFlowFixture(), merged = dto.outcomes[0];
  merged.examples = [
    { repo: 'example-org/app', number: 7, url: 'https://github.com/example-org/app/issues/7', title: '<img src=x>' },
    { repo: 'example-org/app', number: 8, url: 'javascript:alert(1)' },
  ];
  merged.median_h = 5.2;
  const html = wf.detailHtml(dto, 'outcome:merged', false, '');
  assert.ok(html.includes(merged.definition) && html.includes('href="https://github.com/example-org/app/issues/7"') && html.includes('app#8'));
  assert.ok(html.includes('median 5 h from opened to merged'));
  assert.ok(!html.includes('<img') && !html.includes('javascript:'));
  assert.match(wf.detailHtml(dto, 'outcome:in-review', false, ''), /median age /);
  assert.match(wf.detailHtml(dto, 'outcome:closed-duplicate', false, ''), /from opened to closed/);
  assert.match(wf.detailHtml(dto, 'outcome:merged', true, 'role:guide'), /<b>Merged<\/b> from Guide/);
  assert.match(wf.detailHtml(dto, '', false, ''), /Point at a band/);
  assert.equal(wf.findBand(dto, 'outcome:superseded'), null);
  const at = dto.stages.findIndex(s => s.waiting);
  assert.equal(wf.findBand(dto, `stage:${at}:waiting`).count, dto.stages[at].waiting);
});

test('the list behind a band: links, states and ages, grouped, sorted and cut short', () => {
  const q = { hours: 168 }, dto = workFlowFixture(q);
  for (const b of dto.outcomes) assert.equal(workFlowItemsFixture(q, 'outcome:' + b.key).total, b.count);
  const data = workFlowItemsFixture(q, 'source:role:guide');
  const opts = { asOf: dto.as_of, group: 'outcome', sort: 'newest', all: false, monitor: true };
  const html = wf.itemsHtml(data, opts);
  assert.equal(html.split('<li>').length - 1, data.total);
  for (const [outcome, n] of Object.entries(dto.flows['role:guide'])) assert.ok(html.includes(dto.outcomes.find(o => o.key === outcome).label + ' · ' + n + '</h4>'));
  assert.match(html, /Merged, after \d+ h/);
  assert.match(html, /Still in flight, open for /);
  assert.ok(html.includes(`open ones in the Activity monitor`) && !wf.itemsHtml(data, { ...opts, monitor: false }).includes('data-wtw-monitor'));
  const numbers = sort => [...wf.itemsHtml(data, { ...opts, group: 'none', sort }).matchAll(/#(\d+)<\/a>/g)].map(m => Number(m[1]));
  assert.notDeepEqual(numbers('newest'), numbers('longest'));
  assert.deepEqual([...numbers('newest')].sort(), [...numbers('longest')].sort());
  const all = workFlowItemsFixture(q, 'all');
  assert.equal(wf.itemsHtml(all, { ...opts, group: 'none' }).split('<li>').length - 1, wf.ROWS_FIRST);
  assert.ok(wf.itemsHtml(all, opts).includes('Show all 64'));
  assert.ok(wf.itemsHtml({ ...all, total: 900 }, { ...opts, all: true }).includes('The newest 64 of 900.'));
});

test('a selection survives the address, which keeps what is not ours', () => {
  const sel = { repos: ['o/r', 'o/s'], hours: 168, from: '', to: '', view: STAGES, compare: true, trace: 'role:guide', people: [], as: [], rfc: '' };
  const search = wf.writeAddress('?am.q=x', sel);
  assert.equal(search, '?am.q=x&flow.repo=o/r,o/s&flow.window=168&flow.view=stages&flow.compare=1&flow.source=role:guide');
  assert.deepEqual(wf.readAddress(search), sel);
  const range = { ...sel, hours: 0, from: '2026-12-01', to: '2026-12-14', view: FLOW, compare: false, trace: '', repos: [] };
  assert.deepEqual(wf.readAddress(wf.writeAddress('', range)), range);
  assert.equal(wf.writeAddress('?am.q=x&flow.compare=1', { ...range, from: '', to: '' }), '?am.q=x');
  assert.equal(wf.readAddress('?am.q=x'), null);
  assert.equal(wf.readAddress('?flow.window=2026-12-14..2026-12-01').from, '');
  assert.equal(wf.query(sel), 'hours=168&repo=o%2Fr&repo=o%2Fs&compare=1');
  assert.equal(wf.query(range), 'from=2026-12-01&to=2026-12-14');
});

test('a picked range is checked before it is asked for', () => {
  assert.equal(wf.rangeError('2026-12-01', '2026-12-01'), '');
  assert.match(wf.rangeError('2026-12-01', ''), /both/);
  assert.match(wf.rangeError('2026-12-02', '2026-12-01'), /before/);
  assert.equal(wf.rangeError('2026-01-01', '2026-06-29'), '');
  assert.match(wf.rangeError('2026-01-01', '2026-06-30'), /180 days/);
});

test('a band moves through shapes between the old and the new one', () => {
  assert.equal(wf.tween('M0,10C5,10', 'M0,20C5,30', 0.5), 'M0,15C5,20');
  assert.equal(wf.tween('4', '8', 1), '8');
});

test('shares and ages read well at the edges', () => {
  assert.equal(wf.share(1, 1000), '<1%');
  assert.equal(wf.share(999, 1000), '>99%');
  assert.equal(wf.share(5, 5), '100%');
  assert.equal(wf.share(0, 0), '0%');
  assert.deepEqual([0.01, 0.5, 5, 47, 72, undefined].map(wf.duration), ['1 min', '30 min', '5 h', '47 h', '3 days', '']);
});

test('the page carries the loader only: no drawing code and no styles', () => {
  const page = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
  assert.ok(page.includes("const WORK_FLOW_SCRIPT = '/work-flow.js'"));
  assert.ok(!page.includes('.wtw-ribbon') && !page.includes('data-wtw-') && !page.includes('/api/work-flow'));
});

test('the script is fetched once, when its place in the section comes on screen', () => {
  const src = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'throughput.js'), 'utf8');
  const code = src.slice(src.indexOf('    const WORK_FLOW_SCRIPT'), src.indexOf('    async function fetchPRThroughput()'));
  const added = [], cards = [];
  let see, disconnected = 0;
  const element = tag => ({ tag, addEventListener(type, fn) { this['on' + type] = fn; } });
  const next = { parentNode: { insertBefore: el => cards.push(el) } };
  const document = { createElement: element, head: { appendChild: el => added.push(el) },
    getElementById: id => id === 'work-flow-card' ? cards[0] || null : next };
  class IntersectionObserver { constructor(fn) { see = fn; } observe() {} disconnect() { disconnected++; } }
  const window = {}, calls = [];
  const sync = new Function('document', 'window', 'IntersectionObserver', 'prtRepo', code + '\nreturn syncWorkFlow;')(document, window, IntersectionObserver, 'o/r');
  sync(); sync();
  assert.equal(cards.length, 1);
  see([{ isIntersecting: false }]);
  assert.equal(added.length, 0, 'nothing is fetched while the section is folded or off screen');
  see([{ isIntersecting: true }]);
  assert.deepEqual(added.map(el => el.href || el.src), ['/work-flow.css', '/work-flow.js']);
  assert.equal(disconnected, 1);
  window.HiveWorkFlow = { mount: r => calls.push('mount ' + r), update: r => calls.push('update ' + r) };
  added[1].onload();
  sync();
  assert.deepEqual(calls, ['mount o/r', 'update o/r']);
  assert.equal(added.length, 2);
});

test('people and an RFC: the chart, its words and its address follow them, and the picture names neither', () => {
  const q = { hours: 168, people: ['role:guide', 'person:alice'], rfc: 'example-org/app#2100' }, dto = workFlowFixture(q);
  assert.ok(dto.total > 5 && dto.total < workFlowFixture().total);
  for (const view of [FLOW, STAGES]) assert.ok(bandsOf(wf.chartSvg(dto, view, WIDTH)).length > 1);
  assert.equal(sum(bandsOf(wf.chartSvg(dto, FLOW, WIDTH)).filter(b => b.id.startsWith('outcome:')), 'count'), dto.total);
  assert.match(wf.headline(dto, FLOW), /opened in the last 7 days under RFC app#2100 that Guide or alice had a part in have merged/);
  assert.match(wf.headline({ ...dto, as: ['filed'] }, FLOW), /that Guide or alice filed ha/);
  assert.match(wf.cohort(dto), /issues that only mention it, are not counted/);
  assert.doesNotMatch(wf.cohort(workFlowFixture()), /RFC/);
  const picture = wf.exportSvg({ ...dto, sources: dto.sources.map(s => ({ ...s, label: 'x' })) }, FLOW, resolved, 'sans-serif', '');
  assert.match(picture, /under one RFC that any of 2 chosen people or agents had a part in/);
  assert.doesNotMatch(picture, /alice|2100|Example of/);

  const sel = { repos: [], hours: 168, from: '', to: '', view: FLOW, compare: false, trace: '', people: q.people, as: ['filed', 'merged'], rfc: q.rfc };
  assert.deepEqual(wf.readAddress(wf.writeAddress('?x=1', sel)), sel);
  assert.equal(new URLSearchParams(wf.query(sel)).get('rfc'), q.rfc);
  assert.deepEqual(new URLSearchParams(wf.query(sel)).getAll('person'), q.people);
  const odd = wf.readAddress('?flow.people=role:guide,<b>,person:&flow.as=filed,worked,merged&flow.rfc=nope');
  assert.deepEqual([odd.people, odd.as, odd.rfc], [['role:guide'], [], '']);
});

test('an RFC: what was split has its own band, comparing says so, and the rest of it is one click away', () => {
  const dto = workFlowFixture({ hours: 168, rfc: 'example-org/app#2100', compare: true });
  assert.ok(dto.outcomes.find(o => o.key === 'split').count > 0);
  assert.match(wf.chartSvg(dto, FLOW, WIDTH), /data-wtw-band="outcome:split"/);
  assert.match(wf.compared(dto), /still open or split/);
  const today = '2026-12-29', rfc = dto.rfc_options.find(r => r.id === dto.rfc), more = wf.rfcMore(dto, today);
  assert.equal(more.left, rfc.total - rfc.count);
  assert.equal(more.from, rfc.first_opened.slice(0, 10));
  assert.equal(wf.rfcMore(workFlowFixture(), today), null);
  const whole = workFlowFixture({ from: more.from, to: today, rfc: dto.rfc });
  assert.equal(whole.total, rfc.total);
  assert.equal(wf.rfcMore(whole, today), null);
  // A record that starts later than the RFC does not offer the same range again.
  assert.equal(wf.rfcMore({ ...whole, rfc_options: [{ ...rfc, count: 1 }] }, today), null);
});

test('the pickers: counts beside each choice, the choice ticked, and nothing they are given is markup', () => {
  const dto = workFlowFixture({ hours: 168, people: ['person:alice'] }), sel = { people: ['person:alice'], as: ['worked'], rfc: '' };
  const people = wf.peopleHtml(dto, sel);
  assert.match(people, /data-wtw-person="person:alice" checked> alice \(\d+\)/);
  assert.match(people, /data-wtw-as="worked" checked/);
  assert.doesNotMatch(people, /data-wtw-as="filed" checked/);
  const rfcs = wf.rfcsHtml({ rfc_options: [{ id: 'o/r#1', title: '<img src=x>', count: 1, total: 2 }], rfcs_unlinked: 1 }, sel);
  assert.match(rfcs, /r#1 &lt;img src=x&gt; \(1 of 2 issues in this range\)/);
  assert.match(rfcs, /1 more RFC has no sub-issue on record/);
  assert.doesNotMatch(rfcs, /<img/);
});
