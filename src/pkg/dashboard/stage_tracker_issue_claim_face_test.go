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
// the shipped page: the issue ref and the claim chevron each draw the holder's
// face when a clanker holds it with a login, and the existing glyph otherwise.
func TestIssueLeadIconAndClaimFaceJS(t *testing.T) {
	html := indexHTML(t)
	script := strings.Join([]string{
		jsConstBlock(t, html, "STAGE_TRACKER_ICONS"),
		jsConstLine(t, html, "STAGE_TRACKER_CLAIMANT_ICON"),
		jsConstLine(t, html, "STAGE_TRACKER_CLAIMANT_SOURCE"),
		jsConstLine(t, html, "STAGE_TRACKER_ISSUE_FACE_PX"),
		jsConstLine(t, html, "CLANKER_FACE_PX"),
		jsFunc(t, html, "esc"),
		jsFunc(t, html, "ghAvatarURL"),
		jsFunc(t, html, "stageTrackerIcon"),
		jsFunc(t, html, "clankerFace"),
		jsFunc(t, html, "stageTrackerClaimant"),
		jsFunc(t, html, "stageTrackerClaimantIconKind"),
		jsFunc(t, html, "stageTrackerClaimantLine"),
		jsFunc(t, html, "stageTrackerIssueLeadActor"),
		jsFunc(t, html, "stageTrackerIssueLeadLabel"),
		jsFunc(t, html, "stageTrackerIssueLeadIcon"),
		jsFunc(t, html, "stageTrackerStageActor"),
		jsFunc(t, html, "stageTrackerActorFaceLogin"),
	}, "\n") + `
const assert = require('assert');

// 1. The issue ref: a clanker holder's face.
const held = { kind: 'issue', number: 128, repo: 'forager/forager', claimant: {
  kind: 'clanker', login: 'Danathar', source: 'claim-ledger',
  contributor_id: 'c-0123456789ab', since: '2026-12-18T12:00:00Z' } };
const face = stageTrackerIssueLeadIcon(held);
assert.ok(face.includes('<img'), 'the issue ref carries a face: ' + face);
assert.ok(face.includes('avatars.githubusercontent.com/Danathar?s=24'), face);
assert.ok(face.includes('class="ham-kind-ico ham-face"'), 'it takes the issue glyph slot: ' + face);
assert.ok(face.includes('Held by: @Danathar&#39;s clanker'), face);
assert.ok(face.includes('relay c-0123456789ab'), 'the hover names the relay id: ' + face);
assert.ok(!face.includes('c-0123456789ab?s='), 'a c-id is never a URL: ' + face);

// An unclaimed issue filed by a clanker falls back to its author.
const filed = { kind: 'issue', number: 25162, author: 'clubanderson', author_kind: 'clanker' };
const filedFace = stageTrackerIssueLeadIcon(filed);
assert.ok(filedFace.includes('<img'), filedFace);
assert.ok(filedFace.includes('Filed by @clubanderson&#39;s clanker'), filedFace);

// 2. The claim chevron: stage 20 takes its kind from claimant_kind, and its
// login must come from the holder when stage_actor is absent.
assert.strictEqual(stageTrackerActorFaceLogin(held, 'clanker'), 'Danathar');
const chevronFace = clankerFace('clanker', stageTrackerActorFaceLogin(held, 'clanker'), 'ham-ico ham-actor-ico', 'Next move: clanker');
assert.ok(chevronFace.includes('<img'), 'the claim chevron carries the holder face: ' + chevronFace);
assert.ok(chevronFace.includes('Danathar?s=26'), chevronFace);

// No login -> the existing glyph, never an id-derived or broken image.
for (const item of [
  { kind: 'issue', number: 1, claimant: { kind: 'clanker', login: '', source: 'claim-ledger', contributor_id: 'c-0123456789ab' } },
  { kind: 'issue', number: 2, claimant: { kind: 'hive-agent', agent: 'quality', source: 'claim-comment' } },
  { kind: 'issue', number: 3, author: 'alice', author_kind: 'human' },
  { kind: 'issue', number: 4 },
]) {
  const glyph = stageTrackerIssueLeadIcon(item);
  assert.ok(!glyph.includes('<img'), 'no login must keep the glyph: ' + glyph);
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
		"clankerFace('clanker', actor.login, 'ham-kind-ico', stageTrackerIssueLeadLabel(item), STAGE_TRACKER_ISSUE_FACE_PX)",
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
