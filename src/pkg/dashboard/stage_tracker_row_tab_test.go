package dashboard

import (
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// The HAM board gave the operator only the small ★ to spot a starred row.
// These tests pin the stronger left-edge tab: a starred row gets the starred
// tab, an issue an end-user customer filed (the payload's existing
// `end_user_issue` flag) gets the priority tab, a row that is both draws the
// priority tab with the starred state inside it, and an ordinary row gets
// neither. They also pin the tab as decoration only: the row always reserves
// its channel, so the tab can never change the row's width or reflow content
// when it appears or disappears, and its meaning never rests on colour alone.
func TestStageTrackerRowTabClasses(t *testing.T) {
	html := indexHTML(t)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — the row-tab helpers were NOT executed by this run")
	}
	script := strings.Join([]string{
		"const assert = require('assert');",
		jsFunc(t, html, "esc"),
		jsFunc(t, html, "hamNotesKey"),
		jsFunc(t, html, "hamStarKey"),
		jsFunc(t, html, "stageTrackerItemStarred"),
		jsFunc(t, html, "stageTrackerRowTabFlags"),
		jsFunc(t, html, "stageTrackerRowTabClass"),
		jsFunc(t, html, "stageTrackerRowTabHtml"),
	}, "\n") + `
const ctx = { starred: new Set(['o/r#1']) };

// A starred item: the starred tab, with a real label for assistive tech.
const starred = { repo: 'o/r', kind: 'pr', number: 1 };
assert.strictEqual(stageTrackerRowTabClass(starred, ctx), ' ham-tabbed ham-tab-starred');
const starredHtml = stageTrackerRowTabHtml(starred, ctx);
assert.ok(starredHtml.startsWith('<span class="ham-tab ham-tab-starred"'), starredHtml);
assert.ok(starredHtml.includes('role="img"'), starredHtml);
assert.ok(starredHtml.includes('aria-label="Starred"'), starredHtml);
assert.ok(starredHtml.includes('title="Starred"'), starredHtml);
assert.ok(starredHtml.includes('ham-tab-glyph'), starredHtml);

// An end-user customer's issue: the priority tab.
const priority = { repo: 'o/r', kind: 'issue', number: 2, end_user_issue: true };
assert.deepStrictEqual(stageTrackerRowTabFlags(priority, ctx), { starred: false, priority: true });
assert.strictEqual(stageTrackerRowTabClass(priority, ctx), ' ham-tabbed ham-tab-priority');
const priorityHtml = stageTrackerRowTabHtml(priority, ctx);
assert.ok(priorityHtml.includes('class="ham-tab ham-tab-priority"'), priorityHtml);
assert.ok(priorityHtml.includes('aria-label="End-user priority (filed by an end-user customer)"'), priorityHtml);

// Both: the priority tab is the base, the starred state rides inside it.
const both = { repo: 'o/r', kind: 'issue', number: 1, end_user_issue: true };
assert.deepStrictEqual(stageTrackerRowTabFlags(both, ctx), { starred: true, priority: true });
assert.strictEqual(stageTrackerRowTabClass(both, ctx), ' ham-tabbed ham-tab-priority ham-tab-starred');
const bothHtml = stageTrackerRowTabHtml(both, ctx);
assert.ok(bothHtml.includes('class="ham-tab ham-tab-priority ham-tab-starred"'), bothHtml);
assert.ok(bothHtml.includes('aria-label="End-user priority and starred"'), bothHtml);

// An ordinary row earns neither.
const ordinary = { repo: 'o/r', kind: 'issue', number: 3 };
assert.strictEqual(stageTrackerRowTabClass(ordinary, ctx), '');
assert.strictEqual(stageTrackerRowTabHtml(ordinary, ctx), '');

// The end-user flag is an issue signal, exactly like the existing end-user
// chip: a PR never carries it.
const prFlagged = { repo: 'o/r', kind: 'pr', number: 4, end_user_issue: true };
assert.strictEqual(stageTrackerRowTabClass(prFlagged, ctx), '');
assert.strictEqual(stageTrackerRowTabHtml(prFlagged, ctx), '');

// Stars not loaded yet (anonymous / first paint): no starred tab; the
// priority tab is per-item and unaffected.
assert.strictEqual(stageTrackerRowTabClass(starred, {}), '');
assert.strictEqual(stageTrackerRowTabClass(priority, {}), ' ham-tabbed ham-tab-priority');
assert.strictEqual(stageTrackerRowTabClass(null, ctx), '');
assert.strictEqual(stageTrackerRowTabHtml(null, ctx), '');
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node failed: %v\n%s", err, out)
	}

	// Both renderers wire the tab in: the desktop row and the phone card.
	row := jsFunc(t, html, "stageTrackerRowHtml")
	if !strings.Contains(row, "stageTrackerRowTabClass(item, ctx)") {
		t.Errorf("the desktop row must apply the tab class:\n%s", row)
	}
	if !strings.Contains(row, "stageTrackerRowTabHtml(item, ctx)") {
		t.Errorf("the desktop row must draw the tab:\n%s", row)
	}
	phone := jsFunc(t, html, "stageTrackerPhoneRowHtml")
	if !strings.Contains(phone, "stageTrackerRowTabClass(item, ctx)") {
		t.Errorf("the phone card must apply the tab class:\n%s", phone)
	}
	if !strings.Contains(phone, "stageTrackerRowTabHtml(item, ctx)") {
		t.Errorf("the phone card must draw the tab:\n%s", phone)
	}
}

// The tab is decoration only and theme-safe: its colours are named aliases of
// existing tokens (no literals), the row reserves the band's channel whether
// or not a tab is present, and the band is absolutely positioned. That is the
// contract that keeps a tab from changing the row's width or moving content
// when it appears or disappears; it is asserted here rather than by measuring
// pixels.
func TestStageTrackerRowTabDecorationOnly(t *testing.T) {
	html := indexHTML(t)

	// Named colours in the token layer, aliases of existing theme tokens.
	for _, want := range []string{
		"--ham-tab-w: 30px;",
		"--ham-tab-starred: var(--amber);",
		"--ham-tab-priority: var(--status-attention);",
		"--ham-tab-ink: var(--surface-0);",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("the token layer lacks %q", want)
		}
	}

	// The base .ham-row rule reserves the channel unconditionally; the tab
	// variant only enables a stacking context, never a width/padding change.
	rowRule := regexp.MustCompile(`\.ham-row \{ display: grid;[^}]*\}`).FindString(html)
	if rowRule == "" {
		t.Fatal("the base .ham-row rule was not found")
	}
	if !strings.Contains(rowRule, "padding: var(--sp-4) var(--sp-2) var(--sp-4) calc(var(--ham-tab-w) + var(--sp-2));") {
		t.Errorf("the row must always reserve the tab channel, got:\n%s", rowRule)
	}
	if !strings.Contains(html, ".ham-row.ham-tabbed { isolation: isolate; }") {
		t.Error("the tab's stacking context must not change the row's layout")
	}
	if regexp.MustCompile(`\.ham-row\.ham-tabbed \{[^}]*\b(width|padding|display|grid-template|margin)\b`).MatchString(html) {
		t.Error("the tabbed-row rule must not change width, padding, display or margin")
	}

	// The band itself is absolutely positioned in that channel, and it has
	// no transition or animation (nothing new to reduce for motion).
	tabRule := regexp.MustCompile(`\.ham-tab \{[^}]*\}`).FindString(html)
	if tabRule == "" {
		t.Fatal("the .ham-tab rule was not found")
	}
	for _, want := range []string{"position: absolute;", "width: var(--ham-tab-w);", "pointer-events: none;", "left: 0;", "top: 0;", "bottom: 0;"} {
		if !strings.Contains(tabRule, want) {
			t.Errorf(".ham-tab lacks %q:\n%s", want, tabRule)
		}
	}
	for _, banned := range []string{"transition", "animation"} {
		if strings.Contains(tabRule, banned) {
			t.Errorf(".ham-tab must not add %s:\n%s", banned, tabRule)
		}
	}

	// Two meanings, never colour alone: distinct glyphs and a stripe for the
	// both state.
	for _, want := range []string{
		`.ham-tab-glyph::before { content: '\2605'; }`,
		`.ham-tab.ham-tab-priority:not(.ham-tab-starred) .ham-tab-glyph::before { content: '!';`,
		`.ham-tab.ham-tab-priority.ham-tab-starred::after {`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("the tab's non-colour cue is missing %q", want)
		}
	}

	// The phone card reserves the same channel in both phone tiers, with
	// the calc inlined into the padding shorthand the way the desktop row
	// carries it (no duplicate-selector padding-left split).
	for _, want := range []string{
		"padding: var(--ham-phone-row-pad-y) calc(var(--ham-tab-w) + var(--sp-4));",
		"padding: var(--sp-2) calc(var(--ham-tab-w) + var(--sp-3));",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("the phone card must reserve the tab channel (%q)", want)
		}
	}

	// Reserving the channel narrows every phone card's content box by
	// --ham-tab-w, so the card's content must shrink with it instead of
	// scrolling sideways (the mobile-shots card probe pins
	// scrollWidth <= clientWidth; the superseded sub-row's trailing note
	// was the row that overflowed). The note is the one head item that
	// never wrapped or shrank on its own (white-space: nowrap,
	// flex: 0 0 auto upstream), so on a phone card it must shrink and
	// ellipsize inside the head's content box — its full text stays in the
	// note's own title tooltip.
	if !strings.Contains(html, "#activity-monitor-section .ham-row-phone .ham-superseded-note { flex: 0 1 auto; min-width: 0; max-width: 100%; overflow: hidden; text-overflow: ellipsis; }") {
		t.Error("a phone card's superseded note must shrink and ellipsize so the row never scrolls sideways")
	}

	// Every element that shares the rows' left edge reserves the same
	// channel, so the tab cannot knock anything out of alignment with the
	// rows: the sticky stage-column header and the group headers (their
	// labels and content must sit over/with the rows'), and the train and
	// native-queue rails (their rail lines must stay one continuous line
	// with the member rows' rails, not jog at the header).
	for _, want := range []string{
		// .ham-cols renders the same strip grid as the rows.
		"padding: 0 var(--sp-2) var(--sp-2) calc(var(--ham-tab-w) + var(--sp-2));",
		// .ham-group heads the rows it groups.
		"padding: var(--sp-2) calc(var(--ham-tab-w) + var(--sp-2));",
		// The train header's chip aligns with member-row content and its
		// rail half butt-joins the first member row's rail.
		"padding: var(--sp-2) var(--sp-2) 0 calc(var(--ham-tab-w) + var(--sp-5));",
		".ham-train-head::before { content: ''; position: absolute; left: calc(var(--ham-tab-w) + var(--sp-2) + 2px);",
		// The forge-owned merge-queues rail sits in the same panel.
		"padding: 0 var(--sp-2) var(--sp-3) calc(var(--ham-tab-w) + var(--sp-5));",
		".ham-native-rail::before { content: ''; position: absolute; left: calc(var(--ham-tab-w) + var(--sp-2) + 2px);",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("a left-edge sibling of .ham-row does not reserve the tab channel, missing %q", want)
		}
	}
	// The pre-tab offsets must not survive anywhere the rows share an edge
	// with: an unshifted rail or header is a 30px jog at the seam.
	for _, stale := range []string{
		".ham-train-head::before { content: ''; position: absolute; left: calc(var(--sp-2) + 2px);",
		".ham-native-rail::before { content: ''; position: absolute; left: calc(var(--sp-2) + 2px);",
	} {
		if strings.Contains(html, stale) {
			t.Errorf("an unshifted pre-tab rail offset survives: %q", stale)
		}
	}

	// A nested PR sub-row (.ham-sub) lives in the parent row's content box,
	// past the tab channel the parent reserves, so its own tool gutter must
	// reach back over that channel too: unshifted, the sub-row's checkbox
	// and kebab sit 30px right of the parent's tools column, inside the
	// parent's tab band, where their panel background punches holes in the
	// coloured tab and the amber star renders amber-on-amber. The gutter
	// must keep sitting in the same column as the parent row's.
	if !strings.Contains(html, ".ham-sub > .ham-row-tools { top: 0; left: calc(-1 * var(--ham-gutter) - var(--ham-tab-w) - var(--sp-2)); }") {
		t.Error("the sub-row tool gutter must reach back over the tab channel to stay in the parent's tools column")
	}
	if strings.Contains(html, ".ham-sub > .ham-row-tools { top: 0; left: calc(-1 * var(--ham-gutter) - var(--sp-2)); }") {
		t.Error("an unshifted pre-tab sub-row gutter offset survives: sub-row tools land inside the parent's tab channel")
	}
}
