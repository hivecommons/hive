'use strict';

// hivecommons/hive#28901: Hive News renders today's front page (lead,
// highlights spread across repositories, theme sections, a row per managed
// repository including quiet ones) and the archive list, and every item
// link uses only the URL the record carried — never one built by hand from
// a code host.

const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const html = fs.readFileSync(path.join(__dirname, 'static/index.html'), 'utf8');

// The Hive News block of the generated dashboard script.
function hiveNewsSource() {
  const start = html.indexOf('    // ── Hive News (hivecommons/hive#28901)');
  const end = html.indexOf("dashboardScheduleWork('hive-news'", start);
  assert.ok(start >= 0 && end > start, 'hive-news.js block not found in generated index.html');
  return html.slice(start, end);
}

const esc = s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;');

function harness() {
  const panel = { innerHTML: '' };
  const summaries = {};
  const context = {
    esc,
    formatDashboardDateTime: v => String(v || '').replace('T', ' ').replace(/Z$/, ' UTC'),
    refreshSectionCardShell: () => {},
    setSectionSummary: (id, text) => { summaries[id] = text; },
    showToast: () => {},
    document: { getElementById: id => (id === 'hive-news-panel' ? panel : null) },
    fetch: async () => { throw new Error('not expected in this test'); },
    console: { error: () => {} },
  };
  context.window = context;
  vm.runInNewContext(hiveNewsSource() + '\n', context);
  return { panel, summaries, context };
}

const edition = () => ({
  date: '2026-12-30',
  generated_at: '2026-12-30T21:00:00Z',
  window_start: '2026-12-30T00:00:00Z',
  window_end: '2026-12-31T00:00:00Z',
  generated_from: 3,
  live: true,
  lead: 's1',
  highlights: ['s2'],
  sections: [
    { slug: 'fix', title: 'Problems fixed', stories: ['s1'] },
    { slug: 'feature', title: 'New things you can do', stories: ['s2'] },
  ],
  repos: [
    { repo: 'acme/widget', private: false, managed: true, merged: 1, open_prs: 1, open_issues: 0, issues_opened: 1, stories: ['s1', 's2'] },
    { repo: 'acme/quiet', private: true, managed: true, merged: 0, open_prs: 0, open_issues: 0, issues_opened: 0, stories: [], quiet: true },
  ],
  stories: [
    { id: 's1', repo: 'acme/widget', kind: 'fix', headline: '1 fix merged in acme/widget',
      summary: '1 pull request was merged. 1 new issue opened in the period.',
      why_it_matters: 'Problems like these are closed for everyone who uses this project.',
      items: [
        { repo: 'acme/widget', number: 11, kind: 'pr', title: '🐛 Fix the sweep', url: 'https://example/pr/11', state: 'merged' },
        { repo: 'acme/widget', number: 7, kind: 'issue', title: 'Sweep skips drafts', state: 'open' },
      ],
      merged: 1, open: 0, issues_opened: 1 },
    { id: 's2', repo: 'acme/other', kind: 'feature', headline: '1 new feature in progress in acme/other',
      summary: '1 pull request is still open.',
      why_it_matters: 'When this work merges, people who use this project will be able to do something new.',
      items: [{ repo: 'acme/other', number: 12, kind: 'pr', title: '✨ Add a thing', url: 'https://example/pr/12', state: 'open' }],
      merged: 0, open: 1, issues_opened: 0 },
  ],
});

test('front page renders the lead, highlights, sections and every repository', () => {
  const { context } = harness();
  const out = context.hiveNewsFrontPageHTML(edition());
  assert.match(out, /hive-news-story--lead/);
  assert.match(out, /1 fix merged in acme\/widget/);
  assert.match(out, /Why it matters:/);
  assert.match(out, /data-hive-news-section="fix"/);
  assert.match(out, /Problems fixed/);
  // Every managed repository is named, also the quiet one.
  assert.match(out, /acme\/quiet/);
  assert.match(out, /nothing happened in this window/);
  assert.match(out, /private/);
  // The generated-from line names the item count and the window.
  assert.match(out, /Generated from 3 items at/);
  assert.match(out, /covering 2026-12-30 00:00:00 UTC to 2026-12-31 00:00:00 UTC/);
  assert.match(out, /Live edition/);
});

test('item links use only the URL the record carried', () => {
  const { context } = harness();
  const out = context.hiveNewsFrontPageHTML(edition());
  // The merged PR has a recorded URL and links to it.
  assert.match(out, /href="https:\/\/example\/pr\/11"/);
  // The issue has none and renders a plain citation, not a hand-built link.
  assert.match(out, /hive-news-item-ref">acme\/widget#7</);
  assert.doesNotMatch(out, /href="[^"]*acme\/widget\/issues\/7/);
  assert.doesNotMatch(out, /href="[^"]*github\.com/);
});

test('highlights render outside the lead block and sections list their stories', () => {
  const { context } = harness();
  const out = context.hiveNewsFrontPageHTML(edition());
  const lead = out.indexOf('hive-news-story--lead');
  const highlights = out.indexOf('hive-news-highlights');
  const theme = out.indexOf('data-hive-news-section="feature"');
  assert.ok(lead >= 0 && highlights > lead && theme > highlights, 'front page order: lead, highlights, sections');
  assert.match(out, /1 new feature in progress in acme\/other/);
});

test('archive lists days newest first with month headings and open-day actions', () => {
  const { context } = harness();
  const out = context.hiveNewsArchiveHTML({ days: [
    { date: '2026-12-30', headline: '2 fixes merged', items: 2, stories: 1, merged: 2, open: 0 },
    { date: '2026-12-28', headline: 'A quiet day: nothing to report.', items: 0, stories: 0, merged: 0, open: 0, late: true },
    { date: '2026-11-30', headline: '1 fix merged', items: 1, stories: 1, merged: 1, open: 0 },
  ] });
  assert.match(out, /December 2026/);
  assert.match(out, /November 2026/);
  assert.ok(out.indexOf('2026-12-30') < out.indexOf('2026-12-28'), 'newest day first');
  assert.match(out, /data-action="hiveNewsOpenDay" data-arg0="2026-12-28"/);
  assert.match(out, /late/);
  assert.match(out, /2 merged/);
});

test('archive with no editions explains itself instead of rendering nothing', () => {
  const { context } = harness();
  const out = context.hiveNewsArchiveHTML({ days: [] });
  assert.match(out, /No editions are published yet/);
});

test('renderHiveNews fills the panel and refreshes the collapsed summary', () => {
  const h = harness();
  h.context._hiveNews.edition = edition();
  h.context._hiveNews.archive = { days: [
    { date: '2026-12-29', headline: '1 fix merged', items: 1, stories: 1, merged: 1, open: 0 },
  ] };
  h.context.renderHiveNews();
  assert.match(h.panel.innerHTML, /1 fix merged in acme\/widget/);
  assert.match(h.panel.innerHTML, /hive-news-archive/);
  assert.equal(h.summaries['hive-news-section'], '2026-12-30 · 2 stories');
});

test('renderHiveNews surfaces a load failure once, with no partial page', () => {
  const h = harness();
  h.context._hiveNews.error = 'Hive News is unavailable right now (HTTP 503).';
  h.context.renderHiveNews();
  assert.match(h.panel.innerHTML, /HTTP 503/);
  assert.doesNotMatch(h.panel.innerHTML, /hive-news-story/);
  assert.equal(h.summaries['hive-news-section'], 'unavailable');
});

test('opening an archive day swaps in that day’s front page with a way back', async () => {
  const h = harness();
  h.context._hiveNews.edition = edition();
  h.context._hiveNews.archive = { days: [] };
  const dayEdition = edition();
  dayEdition.live = false;
  dayEdition.date = '2026-12-28';
  h.context.fetch = async (url) => ({ ok: true, json: async () => dayEdition });
  await h.context.hiveNewsOpenDay('2026-12-28');
  assert.match(h.panel.innerHTML, /Back to today/);
  h.context.hiveNewsBackToToday();
  assert.doesNotMatch(h.panel.innerHTML, /Back to today/);
  assert.match(h.panel.innerHTML, /Live edition/);
});
