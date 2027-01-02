// The owner-grace countdown on an actionable card (hivecommons/hive#29462):
// a row the admission ladder withholds for owner_grace waits out a clock the
// card never showed, and the operator read the quiet 15-minute window as
// scanners idling. The lit chevron now carries a timer chip (clock glyph +
// what is left) whose hover says, in the tracker's own words, whose pick the
// row is and when workers are offered it. The server stamps the deadline
// (withheld.until, created_at + the configured grace) so the chip never
// duplicates the window; these tests hold the chip to that contract.
// Run: node --test src/pkg/dashboard/stage_tracker_owner_grace_chip.test.js
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const root = path.join(__dirname, 'static-src', 'js');
const src = name => fs.readFileSync(path.join(root, name + '.js'), 'utf8');
const strip = src('tracker-row-strip');
const words = src('tracker-words-stage');
const simple = src('tracker-row-simple');
function fn(source, name) {
  const match = source.match(new RegExp('function ' + name + '\\([^]*?\\n    \\}'));
  assert.ok(match, name);
  return match[0];
}
// A one-line function: the multi-line extractor would swallow the code after
// it up to the next function's closing brace.
function fnLine(source, name) {
  const match = source.match(new RegExp('function ' + name + '\\([^\\n]*\\n'));
  assert.ok(match, name);
  return match[0];
}
const esc = v => String(v == null ? '' : v).replace(/[&<>"']/g, ch => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[ch]));
const ico = (key, cls, label) => `<svg class="${cls}" data-icon="${key}"${label ? ` aria-label="${esc(label)}"` : ''}></svg>`;
const MINUTE = 60 * 1000;
const NOW = Date.parse('2027-01-01T20:15:00Z');

// The chip and its helpers, with the shipped short-left and ago words;
// stageTrackerClockText stays undefined so the hover's clock time is the
// deterministic ISO fallback.
const chipBody = [fn(strip, 'stageTrackerOwnerGraceOf'), fn(strip, 'stageTrackerOwnerGraceTip'), fn(strip, 'stageTrackerOwnerGraceChipHtml'), fn(words, 'stageTrackerShortLeft'), fnLine(strip, 'stageTrackerAgoWord')].join('\n');
const chip = new Function('esc', 'stageTrackerIcon', chipBody + '\nreturn stageTrackerOwnerGraceChipHtml;')(esc, ico);
const tip = new Function('esc', 'stageTrackerIcon', [fn(strip, 'stageTrackerOwnerGraceOf'), fn(strip, 'stageTrackerOwnerGraceTip'), fnLine(strip, 'stageTrackerAgoWord')].join('\n') + '\nreturn stageTrackerOwnerGraceTip;')(esc, ico);

// The Simple view's lit chevron draws the chip the row hands it (work.grace).
// stageTrackerClockText stays undefined here too, so the hover line the test
// reads is the deterministic ISO fallback.
const SIMPLE_COLUMNS = [
  { name: 'Open', icon: 0, sort: '0' },
  { name: 'Actionable', icon: 10, sort: '10' },
  { name: 'Claimed', icon: 20, sort: '20' },
  { name: 'PR in progress', icon: 30, sort: '30' },
  { name: 'CI', icon: 'ci', sort: 'ci' },
  { name: 'Review', icon: 50, sort: 'review' },
  { name: 'Merge queue', icon: 80, sort: '80' },
];
const simpleStrip = new Function('esc', 'stageTrackerIcon', 'stageTrackerHoverAttr', 'stageTrackerChevronHover', 'stageTrackerSimpleSecurityHtml', 'stageTrackerRowDetailsIconHtml', 'STAGE_TRACKER_SIMPLE_COLUMNS', 'STAGE_TRACKER_SIMPLE_MERGE',
  fn(simple, 'stageTrackerSimpleStripHtml') + '\nreturn stageTrackerSimpleStripHtml;')(esc, ico, t => esc(t), (w, lines) => [w].concat(lines || []).filter(Boolean).join(' · '), () => '', () => '<svg class="ham-ico"></svg>', SIMPLE_COLUMNS, 'Merge queue');

const graceRow = (untilMs, createdMs) => ({
  kind: 'issue', repo: 'hivecommons/hive', number: 29462, title: 'grace-held issue',
  created_at: new Date(createdMs).toISOString(),
  withheld: { reason: 'owner_grace', until: new Date(untilMs).toISOString(), pill: 'not handed out to agents: owner\u2019s first pick', detail: 'owner grace: filed by andy 8m ago' },
});

test('an owner-grace row wears the timer chip: clock glyph, what is left, and the whole sentence on hover', () => {
  const html = chip(graceRow(NOW + 7 * MINUTE, NOW - 8 * MINUTE), NOW);
  assert.match(html, /class="ham-owner-grace"/);
  assert.match(html, /role="timer"/);
  assert.match(html, /data-icon="wait"/);
  assert.match(html, /7m/);
  assert.match(html, /Owner&#39;s first pick — filed by the owner 8m ago; workers are offered this at 2027-01-01T20:22:00.000Z/);
  assert.match(html, /or immediately if a person adds `help wanted`/);
  // The accessible name is the same sentence, so a screen reader hears it too.
  const label = /aria-label="([^"]*)"/.exec(html);
  assert.ok(label && /Owner&#39;s first pick/.test(label[1]));
});

test('the chip is the grace\u2019s alone: other withheld reasons, no deadline or an unreadable one draw nothing', () => {
  const other = Object.assign({}, graceRow(NOW + 7 * MINUTE, NOW - 8 * MINUTE), { withheld: { reason: 'issue_claim', until: new Date(NOW + 7 * MINUTE).toISOString() } });
  assert.equal(chip(other, NOW), '');
  const noUntil = Object.assign({}, graceRow(NOW + 7 * MINUTE, NOW - 8 * MINUTE), { withheld: { reason: 'owner_grace' } });
  assert.equal(chip(noUntil, NOW), '');
  const badUntil = Object.assign({}, graceRow(NOW + 7 * MINUTE, NOW - 8 * MINUTE), { withheld: { reason: 'owner_grace', until: 'not a time' } });
  assert.equal(chip(badUntil, NOW), '');
  assert.equal(chip({}, NOW), '');
  assert.equal(chip(null, NOW), '');
});

test('a window with under a minute left counts seconds; a passed one says due', () => {
  assert.match(chip(graceRow(NOW + 42 * 1000, NOW - 14 * MINUTE), NOW), /42s/);
  assert.match(chip(graceRow(NOW + 200, NOW - 15 * MINUTE), NOW), /1s/);
  assert.match(chip(graceRow(NOW - MINUTE, NOW - 16 * MINUTE), NOW), /due/);
});

test('the hover sentence survives a row without created_at, and an old one names days', () => {
  const row = graceRow(NOW + 7 * MINUTE, NOW - 8 * MINUTE);
  delete row.created_at;
  assert.match(tip(row, { until: NOW + 7 * MINUTE }, NOW), /filed by the owner moments ago/);
  assert.match(tip(graceRow(NOW + 7 * MINUTE, NOW - 3 * 24 * 60 * MINUTE), { until: NOW + 7 * MINUTE }, NOW), /filed by the owner 3d ago/);
});

test('the Simple view\u2019s lit chevron draws the chip beside the stage word and its sentence in the hover', () => {
  const row = graceRow(NOW + 7 * MINUTE, NOW - 8 * MINUTE);
  const work = { grace: chip(row, NOW), face: '', say: '', lines: [tip(row, { until: NOW + 7 * MINUTE }, NOW)] };
  const html = simpleStrip({ stage: 'Open' }, 'Open · withheld from agents', 'hivecommons/hive/issue#29462', false, work);
  assert.match(html, /ham-seg active/);
  assert.match(html, /ham-seg-t">Open · withheld from agents<\/span>/);
  // The chip sits inside the lit chevron, after the stage word.
  const lit = /class="ham-seg active[^"]*"[^>]*>([^]*)/.exec(html)[1];
  assert.ok(lit.indexOf('ham-seg-t">Open') < lit.indexOf('ham-owner-grace'), 'the chip rides the lit chevron after the stage word');
  assert.match(lit, /ham-owner-grace/);
  // The chevron's own hover carries the sentence too, not only the chip's.
  assert.match(html, /title="[^"]*Owner&#39;s first pick[^"]*"/);
});
