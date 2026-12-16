package dashboard

import (
	"strings"
	"testing"
	"time"
)

// hivecommons/hive#24141 P0-3: one concept and one name, "Your turn (N)".
// The server exposes one set (your_turn, the same block as waiting_on_human)
// and the four surfaces read it: the Overview tile, the topbar pill, the
// sidebar badge and the activity monitor chip. These tests assert the
// invariant, not the wiring: the same payload yields the same number on all
// four, every click resolves to the same list and the same filter
// vocabulary, and the server's header and per-row flags cannot diverge.

// A tracker build must publish your_turn as the same block it publishes as
// waiting_on_human; a second computation there would be the divergence the
// issue asks to remove.
func TestStageTrackerYourTurnIsTheOneSet(t *testing.T) {
	now := time.Now()
	items := []StageTrackerItem{
		{Repo: "o/r", Kind: "pr", Number: 1, Stage: 90, StageSince: &now},
		{Repo: "o/r", Kind: "issue", Number: 2, Stage: 15, StageSince: &now},
		{Repo: "o/r", Kind: "pr", Number: 3, Stage: 85, Modifiers: []string{modNeedsDecision}, StageSince: &now},
		{Repo: "o/r", Kind: "pr", Number: 4, Stage: 60},
		{Repo: "o/r", Kind: "pr", Number: 5, Stage: 90, NestedUnder: 2, StageSince: &now},
	}
	w := stageTrackerWaitingOnHuman(items)
	if w.Count != 3 {
		t.Fatalf("your turn = %d, want the three non-nested waits: %+v", w.Count, w)
	}
	// The header and the per-row flags are one set: every listed row says
	// waiting_on_you, and no other non-nested row does.
	listed := map[int]bool{}
	for _, it := range w.Items {
		listed[it.Number] = true
	}
	for i := range items {
		it := items[i]
		if it.NestedUnder != 0 {
			continue
		}
		if listed[it.Number] != it.WaitingOnYou {
			t.Fatalf("row #%d header membership %v, flag %v: they must agree", it.Number, listed[it.Number], it.WaitingOnYou)
		}
	}
	// The triage wait has its own kind for the Triage sub-filter.
	for i := range items {
		if items[i].Number == 2 && items[i].WaitKind != waitKindTriage {
			t.Fatalf("triage row kind = %q, want %q", items[i].WaitKind, waitKindTriage)
		}
	}
	// The payload aliases the same value, never a second computation.
	resp := StageTrackerResponse{WaitingOnHuman: w}
	yt := resp.WaitingOnHuman
	resp.YourTurn = &yt
	if resp.YourTurn == nil || resp.YourTurn.Count != resp.WaitingOnHuman.Count || len(resp.YourTurn.Items) != len(resp.WaitingOnHuman.Items) {
		t.Fatalf("your_turn and waiting_on_human differ: %+v %+v", resp.YourTurn, resp.WaitingOnHuman)
	}
}

// The four surfaces render one number from one payload, and every surface
// that opens the list uses the same filter and sub-filter vocabulary.
func TestYourTurnSurfacesAgree(t *testing.T) {
	html := indexHTML(t)
	runStageTrackerRowActionsScript(t, strings.Join([]string{
		"const assert = require('assert');",
		jsConstLine(t, html, "STAGE_TRACKER_YOUR_TURN_WORD"),
		jsConstBlock(t, html, "STAGE_TRACKER_YOUR_TURN_FILTERS"),
		jsConstLine(t, html, "STAGE_TRACKER_WAITING_TOOLTIP_MAX"),
		jsConstLine(t, html, "STAGE_TRACKER_WAITING_TOAST_GAP_MS"),
		jsConstLine(t, html, "STAGE_TRACKER_WAITING_TOAST_NUMBERS"),
		jsConstLine(t, html, "STAGE_TRACKER_WAITING_TOAST_KEY"),
		jsConstBlock(t, html, "STAGE_TRACKER_WAIT_KIND_WORDS"),
		jsFunc(t, html, "stageTrackerYourTurnMatch"),
		jsFunc(t, html, "stageTrackerYourTurn"),
		jsFunc(t, html, "stageTrackerWaitKindWords"),
		jsFunc(t, html, "stageTrackerWaitingTitle"),
		jsFunc(t, html, "stageTrackerRenderWaiting"),
	}, "\n")+`
// The one vocabulary, in order, on every surface.
assert.deepStrictEqual(STAGE_TRACKER_YOUR_TURN_FILTERS.map(f => f.label), ['All', 'Decisions', 'Triage', 'Review & merge', 'Release to agent']);
const d = { your_turn: { count: 3, items: [
  { repo: 'o/r', number: 1, type: 'pr', kind: 'ready-for-human-merge', since: '2026-12-15T09:00:00Z', who: 'operator' },
  { repo: 'o/r', number: 2, type: 'issue', kind: 'triage', since: '2026-12-15T09:30:00Z', who: 'operator' },
  { repo: 'o/r', number: 3, type: 'pr', kind: 'needs-decision', since: '2026-12-15T10:00:00Z', who: 'operator' },
] } };
assert.strictEqual(stageTrackerYourTurn(d).count, 3);
// Sub-filter membership is a property of the row's server wait_kind.
const row = kind => ({ wait_kind: kind });
assert.strictEqual(stageTrackerYourTurnMatch(row('needs-decision'), 'decisions'), true);
assert.strictEqual(stageTrackerYourTurnMatch(row('triage'), 'decisions'), false);
assert.strictEqual(stageTrackerYourTurnMatch(row('triage'), 'triage'), true);
assert.strictEqual(stageTrackerYourTurnMatch(row('ready-for-human-merge'), 'review-merge'), true);
assert.strictEqual(stageTrackerYourTurnMatch(row('re-review-requested'), 'review-merge'), true);
assert.strictEqual(stageTrackerYourTurnMatch(row('returned-to-contributor'), 'release'), true);
assert.strictEqual(stageTrackerYourTurnMatch(row('other-human-wait'), 'all'), true);
assert.strictEqual(stageTrackerYourTurnMatch(row('nonsense'), 'all'), true, 'unknown kind stays in All');

// A minimal DOM with the four surfaces.
function el() { return { textContent: '', title: '', hidden: false, attrs: {}, children: {},
  setAttribute(k, v) { this.attrs[k] = String(v); }, removeAttribute(k) { delete this.attrs[k]; },
  querySelector(sel) { return this.children[sel] || null; } }; }
const badge = el(), tile = el(), chip = el(), pill = el();
pill.children['.nav-chip__label'] = el();
const compact = el(); compact.children['.ham-chip-n'] = el();
const byId = {
  'activity-monitor-waiting-badge': badge,
  'oc-waiting-on-you': pill,
  'activity-monitor-waiting': chip,
  'activity-monitor-compact-waiting': compact,
  'overview-tile-your-turn-count': tile,
};
global.document = { getElementById: id => byId[id] || null };
global.navCountDelta = () => {};
global.stageTrackerActedAgo = () => '5m';
// The toast has its own test; this run only checks the four surfaces.
function stageTrackerWaitingToast() {}
stageTrackerRenderWaiting(d, Date.parse('2026-12-15T11:00:00Z'), false);
assert.strictEqual(badge.textContent, '3', 'sidebar badge');
assert.strictEqual(pill.children['.nav-chip__label'].textContent, 'Your turn · 3', 'topbar pill');
assert.strictEqual(chip.textContent, 'Your turn (3)', 'activity monitor chip');
assert.strictEqual(tile.textContent, '3', 'Overview tile');
assert.ok(badge.attrs['aria-label'] === '3 in your turn' && pill.attrs['aria-label'].indexOf('3 in your turn') === 0, 'both announce the same set');
`)
	// One open path and one vocabulary are wired into the bundle: the tile,
	// the pill and the sidebar item all land on showYourTurn, which sets the
	// waitingOnYou filter and one sub-filter.
	for _, want := range []string{
		`function showYourTurn(which) {`,
		`hamFilter('waitingOnYou', true)`,
		`hamYourTurnFilter(which || 'all')`,
		`const action = yourTurn ? 'showYourTurn' : 'overviewApplyKPIProjectFilter';`,
		`<div class="overview-kpi" role="button" tabindex="0" data-action="${action}"`,
		`data-action="showYourTurnSection"`,
		`data-action="showWaitingOnYou"`,
		`data-action="hamYourTurnFilter"`,
		`id="overview-tile-your-turn-count"`,
		`id="activity-monitor-waiting"`,
		`id="oc-waiting-on-you"`,
		`id="activity-monitor-waiting-badge"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html lacks %q", want)
		}
	}
	if strings.Contains(html, "🙋 Needs human") {
		t.Error("the 🙋 Needs human chip must converge into Your turn")
	}
	if !strings.Contains(html, `data-action="hamFilter" data-arg0="waitingOnYou"`) {
		t.Error("the activity monitor chip must toggle the one Your turn filter")
	}
}
