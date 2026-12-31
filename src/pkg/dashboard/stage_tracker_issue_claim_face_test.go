package dashboard

import (
	"strings"
	"testing"
)

// TestContributorIDFromHolderID: a claim's HolderID may carry a session suffix,
// and only the c-<hex> part is a relay identity. Anything else is dropped so a
// row never presents a session label as a contributor id.
func TestContributorIDFromHolderID(t *testing.T) {
	cases := map[string]string{
		"c-0123456789ab":         "c-0123456789ab",
		"c-0123456789ab#relay-2": "c-0123456789ab",
		"  c-0123456789ab  ":     "c-0123456789ab",
		"":                       "",
		"relay-2":                "",
		"c-nothex":               "",
		"#session":               "",
	}
	for in, want := range cases {
		if got := contributorIDFromHolderID(in); got != want {
			t.Errorf("contributorIDFromHolderID(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestIssueLeadIconAndClaimFaceJS executes the two follow-up surfaces against
// the shipped page: the issue ref draws whoever OPENED the issue, claimed or
// not, and the claim chevron alone draws the holder (hivecommons/hive#29027).
func TestIssueLeadIconAndClaimFaceJS(t *testing.T) {
	html := indexHTML(t)
	script := strings.Join([]string{
		jsConstBlock(t, html, "STAGE_TRACKER_ICONS"),
		jsConstLine(t, html, "STAGE_TRACKER_CLAIMANT_ICON"),
		jsConstLine(t, html, "STAGE_TRACKER_ISSUE_FACE_PX"),
		jsConstLine(t, html, "CLANKER_FACE_PX"),
		jsFunc(t, html, "esc"),
		jsFunc(t, html, "ghAvatarURL"),
		jsFunc(t, html, "stageTrackerIcon"),
		jsFunc(t, html, "clankerFace"),
		jsFunc(t, html, "stageTrackerClaimant"),
		jsFunc(t, html, "stageTrackerClaimantIconKind"),
		jsFunc(t, html, "stageTrackerIssueLeadIcon"),
		jsFunc(t, html, "stageTrackerStageActor"),
		jsFunc(t, html, "stageTrackerActorFaceLogin"),
	}, "\n") + `
const assert = require('assert');

// 1. The issue ref: the opener's face, never the claimant's.
const held = { kind: 'issue', number: 29015, repo: 'hivecommons/hive', author: 'alice', author_kind: 'clanker', claimant: {
  kind: 'clanker', login: 'Danathar', source: 'claim-ledger',
  contributor_id: 'c-0123456789ab', since: '2026-12-18T12:00:00Z' } };
const face = stageTrackerIssueLeadIcon(held);
assert.ok(face.includes('avatars.githubusercontent.com/alice?s=24'), 'the opener leads a claimed issue: ' + face);
assert.ok(face.includes('class="ham-kind-ico ham-face"'), 'it takes the issue glyph slot: ' + face);
assert.ok(face.includes('title="Opened by @alice"'), face);
assert.ok(!face.includes('Danathar'), 'the claimant is on the chevron only: ' + face);
assert.strictEqual(stageTrackerIssueLeadIcon(Object.assign({}, held, { claimant: undefined })), face, 'a claim does not change who opened it');

// Whatever kind the claimant is, and whoever the opener is.
for (const kind of ['person', 'hive-agent', 'clanker']) {
  const item = { kind: 'issue', number: 5, author: '@bob', author_kind: 'human', claimant: { kind, login: 'carol', agent: 'quality' } };
  const human = stageTrackerIssueLeadIcon(item);
  assert.ok(human.includes('/bob?s=24') && human.includes('Opened by @bob') && !human.includes('carol'), human);
}
const unlabelled = stageTrackerIssueLeadIcon({ kind: 'issue', number: 6, author: 'bob' });
assert.ok(unlabelled.includes('/bob?s=24'), 'no author_kind still draws the opener: ' + unlabelled);

// A bot has no face: the issue glyph, even when claimed.
const bot = stageTrackerIssueLeadIcon({ kind: 'issue', number: 7, author: 'example[bot]', author_kind: 'hive', claimant: held.claimant });
assert.ok(!bot.includes('<img') && bot.includes(STAGE_TRACKER_ICONS.issue), bot);

// 2. The claim chevron: stage 20 takes its kind from claimant_kind, and its
// login must come from the holder when stage_actor is absent.
assert.strictEqual(stageTrackerActorFaceLogin(held, 'clanker'), 'Danathar');
const chevronFace = clankerFace('clanker', stageTrackerActorFaceLogin(held, 'clanker'), 'ham-ico ham-actor-ico', 'Next move: clanker');
assert.ok(chevronFace.includes('<img'), 'the claim chevron carries the holder face: ' + chevronFace);
assert.ok(chevronFace.includes('Danathar?s=26'), chevronFace);

// No known author -> the plain glyph, never the claimant or a broken image.
for (const item of [
  { kind: 'issue', number: 1, claimant: { kind: 'clanker', login: 'Danathar', source: 'claim-ledger', contributor_id: 'c-0123456789ab' } },
  { kind: 'issue', number: 2, claimant: { kind: 'hive-agent', agent: 'quality', source: 'claim-comment' } },
  { kind: 'issue', number: 3, author: '', author_kind: 'human' },
  { kind: 'issue', number: 4 },
]) {
  const glyph = stageTrackerIssueLeadIcon(item);
  assert.ok(!glyph.includes('<img'), 'no author must keep the glyph: ' + glyph);
  assert.ok(glyph.includes('<svg'), glyph);
  assert.ok(glyph.includes(STAGE_TRACKER_ICONS.issue), 'the issue glyph, unchanged: ' + glyph);
}

// The chevron keeps the glyph for a hive agent and for a login-less claim.
assert.strictEqual(stageTrackerActorFaceLogin({ kind: 'issue', claimant: { kind: 'hive-agent', agent: 'quality' } }, 'hive'), '');
assert.strictEqual(stageTrackerActorFaceLogin({ kind: 'issue', claimant: { kind: 'clanker', login: 'x' } }, 'human'), '',
  'a face is only for the kind the chevron is drawing');
`
	runStageTrackerRowActionsScript(t, script)
}

// TestIssueAndClaimFaceWiring pins both call sites so a refactor cannot quietly
// drop the face or the relay id from the hover.
func TestIssueAndClaimFaceWiring(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		"typeof stageTrackerIssueLeadIcon === 'function' ? stageTrackerIssueLeadIcon(item) : stageTrackerIcon('issue', 'ham-kind-ico')",
		"clankerFace(kind, login, 'ham-kind-ico', label, STAGE_TRACKER_ISSUE_FACE_PX, true)",
		"stageTrackerClaimantIconKind(c)) === String(actorKind)) return String(c.login);",
		"' · relay ' + c.contributor_id",
		"const STAGE_TRACKER_ISSUE_FACE_PX = 12;",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html is missing the issue/claim face wiring %q", want)
		}
	}
}

// TestPRRowIssueSlotKeepsGlyph: on a PR row the issue slot shows the PR's
// linked issue, but the row item is the PR, so its claimant and author are the
// PR's. The face must be drawn only by the issue row's own lead; the PR row's
// linked-issue slot keeps the plain glyph so the issue is never attributed to
// the PR's holder.
func TestPRRowIssueSlotKeepsGlyph(t *testing.T) {
	html := indexHTML(t)
	call := "typeof stageTrackerIssueLeadIcon === 'function' ? stageTrackerIssueLeadIcon(item) : stageTrackerIcon('issue', 'ham-kind-ico')"
	if n := strings.Count(html, call); n != 1 {
		t.Errorf("stageTrackerIssueLeadIcon(item) is called from %d issue slots, want 1 (the issue row only)", n)
	}
	prSlot := "<div class=\"ham-head-main${li.closed ? ' ham-issue-closed' : ''}\">\n            ${stageTrackerIcon('issue', 'ham-kind-ico')}${chip}"
	if !strings.Contains(html, prSlot) {
		t.Errorf("the PR row's linked-issue slot must keep the plain issue glyph")
	}
}
