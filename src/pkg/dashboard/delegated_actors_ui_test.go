package dashboard

import (
	"strings"
	"testing"
)

// TestDelegatedPlanClankersHtmlJS executes the dialog's Clanker block against
// the shipped page: a face only where the hive resolved both a login and its
// contributor id, initials otherwise, and the hover names the id, the role and
// the last action.
func TestDelegatedPlanClankersHtmlJS(t *testing.T) {
	html := indexHTML(t)
	script := strings.Join([]string{
		jsFunc(t, html, "esc"),
		jsFunc(t, html, "ghAvatarURL"),
		jsFunc(t, html, "avatarImg"),
		jsConstLine(t, html, "STAGE_TRACKER_PLAN_ACTOR_PX"),
		jsFunc(t, html, "stageTrackerPlanClankers"),
		jsFunc(t, html, "stageTrackerPlanActorFacts"),
		jsFunc(t, html, "stageTrackerPlanActorTitle"),
		jsFunc(t, html, "stageTrackerPlanActorLabel"),
		jsFunc(t, html, "stageTrackerPlanActorFace"),
		jsFunc(t, html, "stageTrackerPlanClankersHtml"),
	}, "\n") + `
const assert = require('assert');

const plan = { clankers: [
  { login: 'alice', contributorId: 'c-aaaa1111', initials: 'AL', role: 'security', action: 'reviewed', head: 'abc1234', at: '2026-12-18T12:00:00Z', count: 3 },
  { login: 'code-reviewer-sol', initials: 'CR', role: 'correctness', action: 'reviewed', at: '2026-12-18T11:00:00Z', count: 1 },
  { bad: true },
] };
const list = stageTrackerPlanClankers(plan);
assert.strictEqual(list.length, 2, 'a malformed entry is dropped: ' + JSON.stringify(list));

const out = stageTrackerPlanClankersHtml(list, esc);
assert.ok(out.includes('Who has been on this (2)'), out);
// Resolved contributor: a real avatar, at the fixed size.
assert.ok(out.includes('avatars.githubusercontent.com/alice?s=40'), out);
// Unresolved actor: initials, never a broken image.
assert.ok(!out.includes('avatars.githubusercontent.com/code-reviewer-sol'), 'no avatar without a resolved contributor: ' + out);
assert.ok(out.includes('ham-plan-actor-initials'), out);
assert.ok(out.includes('>CR<'), out);
// The hover carries the identity, the role and the LAST action.
assert.strictEqual(stageTrackerPlanActorTitle(list[0]), 'alice (c-aaaa1111) · security · reviewed · head abc1234 · 3 actions');
assert.ok(out.includes('title="alice (c-aaaa1111) · security · reviewed · head abc1234 · 3 actions"'), out);
assert.ok(out.includes('title="code-reviewer-sol · correctness · reviewed"'), out);
// Screen readers: the avatar has an empty alt and the initials are hidden, so
// each face carries its own accessible name (who, role).
assert.ok(out.includes('aria-label="alice, security"'), out);
assert.ok(out.includes('aria-label="code-reviewer-sol, correctness"'), out);

// Server order is preserved: newest first, no client re-sort.
assert.ok(out.indexOf('alice') < out.indexOf('code-reviewer-sol'), 'newest first: ' + out);

// No actors -> no block at all, so an item nobody touched keeps the old dialog.
assert.strictEqual(stageTrackerPlanClankersHtml([], esc), '');
assert.strictEqual(stageTrackerPlanClankersHtml(null, esc), '');
assert.deepStrictEqual(stageTrackerPlanClankers({}), []);

// A hostile login is escaped text and an encoded URL path.
const evil = stageTrackerPlanClankersHtml(stageTrackerPlanClankers({ clankers: [{ login: 'a"b', contributorId: 'c-x', role: '<b>' }] }), esc);
assert.ok(evil.includes('a%22b'), evil);
assert.strictEqual((evil.match(/<img/g) || []).length, 1, evil);
assert.ok(evil.includes('&lt;b&gt;'), evil);
assert.ok(evil.includes('aria-label="a&quot;b, &lt;b&gt;"'), evil);
`
	runStageTrackerRowActionsScript(t, script)
}

// TestDelegatedPlanClankersWiring pins the modal site so a refactor cannot drop
// the block silently.
func TestDelegatedPlanClankersWiring(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		"stageTrackerPlanClankersHtml(view.clankers, esc)",
		"clankers: plans.length === 1 ? stageTrackerPlanClankers(plans[0]) : []",
		"Who has been on this",
		"const STAGE_TRACKER_PLAN_ACTOR_PX = 20;",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html is missing the who-has-been-on-this wiring %q", want)
		}
	}
}
