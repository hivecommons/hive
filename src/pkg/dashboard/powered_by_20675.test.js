// "Powered by" header badges (#20675): Customers credits Colony, the
// meetings surfaces credit Quorum, and Inception keeps Spektacular. The
// helper and the section card config are evaluated from static-src so the
// test sees the exact markup each header renders.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const js = (name) => fs.readFileSync(path.join(__dirname, 'static-src', 'js', name), 'utf8');
const sections = js('sections.js');

const helperSrc = sections.match(/ {4}const POWERED_BY_PROJECTS = Object\.freeze\(\{[\s\S]*?\n {4}\}\);\n {4}function poweredByBadgeHtml\(key\) \{[\s\S]*?\n {4}\}\n/);
assert.ok(helperSrc, 'POWERED_BY_PROJECTS / poweredByBadgeHtml not found in sections.js');
const poweredByBadgeHtml = new Function(helperSrc[0] + '; return poweredByBadgeHtml;')();

const COLONY_URL = 'https://github.com/hivecommons/colony';
const QUORUM_URL = 'https://github.com/hivecommons/quorum';
const SPEKTACULAR_URL = 'https://github.com/jumppad-labs/spektacular';

// The badge HTML a section's card config gives its header.
function sectionBadgeHtml(sectionId) {
  const re = new RegExp("^ {6}'" + sectionId + "': \\{[^\\n]*badgeHtml: (poweredByBadgeHtml\\('[a-z]+'\\))", 'm');
  const m = sections.match(re);
  assert.ok(m, sectionId + ' has no poweredByBadgeHtml badge in DASHBOARD_SECTION_CARD_CONFIG');
  return new Function('poweredByBadgeHtml', 'return ' + m[1] + ';')(poweredByBadgeHtml);
}

function assertBadge(html, name, url) {
  assert.match(html, /^<a class="dash-card-badge" /);
  assert.ok(html.includes(' href="' + url + '"'), 'href should be ' + url + ': ' + html);
  assert.ok(html.includes(' target="_blank"'), 'badge must open in a new tab: ' + html);
  assert.ok(html.includes(' rel="noopener noreferrer"'), 'badge must carry rel="noopener noreferrer": ' + html);
  assert.ok(html.includes(' data-stop="1"'), 'a click on the badge must not toggle the section: ' + html);
  assert.ok(html.endsWith('>⚡ Powered by ' + name + '</a>'), 'badge text should credit ' + name + ': ' + html);
}

test('Customers header credits Colony', () => {
  assertBadge(sectionBadgeHtml('customers-section'), 'Colony', COLONY_URL);
});

test('Meetings and Calendar headers credit Quorum', () => {
  assertBadge(sectionBadgeHtml('meetings-section'), 'Quorum', QUORUM_URL);
  assertBadge(sectionBadgeHtml('calendar-section'), 'Quorum', QUORUM_URL);
});

test('Inception keeps its Spektacular credit', () => {
  assertBadge(sectionBadgeHtml('sessions-section'), 'Spektacular', SPEKTACULAR_URL);
});

test('the Meetings and Meeting attendee settings headers credit Quorum', () => {
  assert.ok(js('meetings.js').includes(`<h3>Meetings ' + poweredByBadgeHtml('quorum') + '</h3>`));
  assert.ok(js('meeting-attendee.js').includes(`<h3>Meeting attendee ' + poweredByBadgeHtml('quorum') + '</h3>`));
});

test('an unknown project renders no badge', () => {
  assert.strictEqual(poweredByBadgeHtml('nope'), '');
  assert.strictEqual(poweredByBadgeHtml('toString'), '');
});
