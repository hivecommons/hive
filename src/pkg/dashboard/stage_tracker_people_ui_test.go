package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// stageTrackerPeopleHarness lifts the pure per-person helpers
// (tracker-people.js) plus the PR ref and group header that embed them.
func stageTrackerPeopleHarness(t *testing.T, html string) string {
	t.Helper()
	return strings.Join([]string{
		"const assert = require('assert');",
		"const window = {};",
		jsConstLine(t, html, "STAGE_TRACKER_PATH"),
		jsConstLine(t, html, "STAGE_TRACKER_TERMINAL"),
		jsConstLine(t, html, "STAGE_TRACKER_GROUP_KEY_PREFIX"),
		jsConstLine(t, html, "STAGE_TRACKER_GROUP_DIST_STEPS"),
		jsConstBlock(t, html, "STAGE_TRACKER_ICONS"),
		jsConstBlock(t, html, "STAGE_TRACKER_CLAIMANT_ICON"),
		jsFunc(t, html, "esc"),
		jsFunc(t, html, "stageTrackerIcon"),
		jsFunc(t, html, "stageTrackerClaimant"),
		jsFunc(t, html, "stageTrackerShortHive"),
		jsFunc(t, html, "stageTrackerPeopleMap"),
		jsFunc(t, html, "stageTrackerPeopleFind"),
		jsFunc(t, html, "stageTrackerPersonTitle"),
		jsFunc(t, html, "stageTrackerPersonTipHtml"),
		jsFunc(t, html, "stageTrackerPersonWrap"),
		jsFunc(t, html, "stageTrackerPersonChipHtml"),
		jsFunc(t, html, "stageTrackerPersonLogin"),
		jsFunc(t, html, "stageTrackerPRRef"),
		jsFunc(t, html, "stageTrackerColName"),
		jsFunc(t, html, "stageTrackerGroupHeaderHtml"),
	}, "\n")
}

// TestStageTrackerPeopleUI runs the per-person popover helpers under node:
// the map keys by lowercased login, the tip renders the four counts split
// all-time / this week plus the clanker's identity, a person without a
// clanker gets plain counts with no identity line, the trigger wraps the
// author icon only when the payload has an entry, and the PR ref keeps its
// shape for hive authors.
func TestStageTrackerPeopleUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH - people popover was NOT executed by this run")
	}
	html := indexHTML(t)
	script := stageTrackerPeopleHarness(t, html) + `
const people = stageTrackerPeopleMap({ people: [
  { login: 'Bob', clanker: true, backend: 'claude-code', model: 'glm-5.3',
    issues_filed: 3, issues_filed_week: 1, prs_opened: 5, prs_opened_week: 2,
    prs_merged: 4, prs_merged_week: 1, claims: 6, claims_week: 2 },
  { login: 'alice', issues_filed: 2, issues_filed_week: 0, prs_opened: 1, prs_opened_week: 1,
    prs_merged: 0, prs_merged_week: 0, claims: 1, claims_week: 1 },
] });
assert.ok(stageTrackerPeopleFind(people, 'BOB'), 'lookup is case-insensitive');
assert.ok(!stageTrackerPeopleFind(people, 'nobody'), 'unknown login has no entry');
assert.strictEqual(Object.keys(stageTrackerPeopleMap({})).length, 0, 'no people field, no entries');

// titles share the claimant vocabulary
assert.strictEqual(stageTrackerPersonTitle(people.bob), "@Bob's clanker");
assert.strictEqual(stageTrackerPersonTitle(people.alice), '@alice');

// the clanker tip: identity line, then four rows with all-time and week
const bobTip = stageTrackerPersonTipHtml(people.bob);
assert.ok(bobTip.includes('claude-code · glm-5.3'), 'identity line: ' + bobTip);
for (const row of ['Issues filed', 'PRs opened', 'PRs merged', 'Claims']) assert.ok(bobTip.includes(row), 'row ' + row);
assert.ok(bobTip.includes('>3</span><span class="ham-person-wk">1 this week'), 'issues split all-time / week');

// a person without a clanker: plain counts, no identity line
const aliceTip = stageTrackerPersonTipHtml(people.alice);
assert.ok(!aliceTip.includes('ham-person-id'), 'no identity line for a plain human');
assert.ok(aliceTip.includes('Issues filed'));

// the wrap: a trigger span with the hidden tip, only with an entry
const icon = stageTrackerIcon('clanker', 'ham-author-ico', 'x');
const wrapped = stageTrackerPersonWrap(icon, 'bob', people);
assert.ok(wrapped.startsWith('<span class="ham-person-trigger config-info"'), 'trigger opens');
assert.ok(wrapped.includes('class="config-tooltip ham-person-tip"'), 'tip rides inside');
assert.ok(wrapped.includes('ham-person-counts'), 'counts ride inside');
assert.strictEqual(stageTrackerPersonWrap(icon, 'nobody', people), icon, 'no entry, no wrap');
assert.strictEqual(stageTrackerPersonWrap('', 'bob', people), '', 'no markup, no wrap');

// the PR ref: a human / clanker author icon becomes the trigger, a hive
// author's stays plain, and the ref's own markup is unchanged otherwise.
const ref = stageTrackerPRRef(7, 'https://x/7', 'clanker', 'bob', 't', 'tip', people);
assert.ok(ref.includes('ham-person-trigger'), 'clanker author icon wrapped');
assert.ok(ref.includes('ham-pr-num'), 'the ref keeps its number');
const hiveRef = stageTrackerPRRef(7, 'https://x/7', 'hive', '', 't', 'tip', people);
assert.ok(!hiveRef.includes('ham-person-trigger'), 'hive author not wrapped');
const bareRef = stageTrackerPRRef(7, 'https://x/7', 'clanker', 'bob', 't', 'tip', null);
assert.ok(!bareRef.includes('ham-person-trigger'), 'no people payload, no wrap');

// the row's person: the claimant outranks the author
const held = { kind: 'issue', author: 'ann', claimant: { kind: 'clanker', login: 'bob' } };
assert.strictEqual(stageTrackerPersonLogin(held), 'bob');
assert.strictEqual(stageTrackerPersonLogin({ kind: 'pr', author: 'alice' }), 'alice');
assert.strictEqual(stageTrackerPersonLogin({ kind: 'pr', author: '@hive-bot', author_kind: 'hive' }), 'hive-bot');

// the group header chip: one muted merged count, nothing more
const chip = stageTrackerPersonChipHtml(people.bob);
assert.ok(chip.includes('ham-person-chip'), chip);
assert.ok(chip.includes('4 merged'), 'all-time merged figure: ' + chip);
assert.strictEqual(stageTrackerPersonChipHtml(null), '', 'no person, no chip');
`
	out, err := runNodeStdin(node, script)
	if err != nil {
		t.Fatalf("node harness failed: %v\n%s", err, out)
	}
}

// TestStageTrackerPeopleContributorHeader pins the group-by-contributor
// header under node: the person's name is the popover trigger, the repo
// chip is replaced by the kind icon, and the one muted chip carries the
// all-time merged figure.
func TestStageTrackerPeopleContributorHeader(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH - contributor header was NOT executed by this run")
	}
	html := indexHTML(t)
	script := stageTrackerPeopleHarness(t, html) + `
const people = stageTrackerPeopleMap({ people: [ { login: 'bob', clanker: true, backend: 'b', model: 'm', prs_merged: 9 } ] });
const stages = [{ number: 20, label: 'Claimed', short: 'Claimed' }];
const g = { repo: 'bob', key: 'group:bob', person: true, count: 2, attention: 0,
  cols: [1, 0, 2, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0], collapsed: false, rows: [] };
const head = stageTrackerGroupHeaderHtml(g, stages, { people });
assert.ok(head.includes('data-ham-repo="bob"'), 'collapsed toggle keyed by login');
assert.ok(head.includes('ham-person-trigger'), 'the name is the popover trigger');
assert.ok(head.includes('@bob'), 'the header names the person');
assert.ok(head.includes('9 merged'), 'the one muted chip carries all-time merges');
assert.ok(!head.includes('ham-repo-chip'), 'no repo chip on a person header');
assert.ok(head.includes('2 rows'), 'row count kept');
`
	out, err := runNodeStdin(node, script)
	if err != nil {
		t.Fatalf("node harness failed: %v\n%s", err, out)
	}
}

// TestStageTrackerPeopleWiring pins the surfaces the helpers hang off: the
// payload's people field threading (ctx.people), the group mode vocabulary
// with its off-by-default setting, the Contributor options in the toolbar
// and settings selects, and the CSS block's tokens.
func TestStageTrackerPeopleWiring(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		`const STAGE_TRACKER_GROUPS = ['none', 'repo', 'contributor'];`,
		`ctx.people = typeof stageTrackerPeopleMap === 'function' ? stageTrackerPeopleMap(d) : {};`,
		`by: _stageTrackerGroup === 'contributor' ? 'contributor' : 'repo'`,
		`<option value="contributor">Contributor</option>`,
		`<option value="contributor"${group === 'contributor' ? ' selected' : ''}>Contributor</option>`,
		`.config-info.ham-person-trigger { display: inline;`,
		`.ham-person-counts { margin-top: var(--sp-2); display: grid;`,
		`stageTrackerPRRef(item.number, item.url, item.author_kind || '', item.author, title, (title ? title + ' · ' : '') + stageTrackerTooltip(shown, nowMs), ctx && ctx.people)`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html missing people wiring %q", want)
		}
	}
}
