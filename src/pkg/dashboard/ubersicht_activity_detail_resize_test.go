package dashboard

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// activityDetailWidgetSource reads the activity-detail widget's authoring copy.
// The widget is an authoring file rather than a Go asset, so these tests read
// its source; the embedded copy's equality with it is pinned by
// ubersichtwidget's drift test.
func activityDetailWidgetSource(t *testing.T) string {
	t.Helper()
	const authoring = "../../../dashboard/ubersicht/activity-detail.widget.jsx"
	data, err := os.ReadFile(authoring)
	if err != nil {
		if os.IsNotExist(err) {
			t.Skip("authoring activity-detail widget copy not present (module-only checkout)")
		}
		t.Fatalf("reading %s: %v", authoring, err)
	}
	return string(data)
}

// activityDetailMarkerBlock returns the source between two marker comments,
// inclusive of neither, or fails when a marker is missing.
func activityDetailMarkerBlock(t *testing.T, source, start, end string) string {
	t.Helper()
	from := strings.Index(source, start)
	if from < 0 {
		t.Fatalf("activity-detail widget is missing marker %q", start)
	}
	from += len(start)
	to := strings.Index(source[from:], end)
	if to < 0 {
		t.Fatalf("activity-detail widget is missing marker %q", end)
	}
	return source[from : from+to]
}

// TestActivityDetailWidgetResizesBothAxes pins the activity-detail widget's
// window-style resizing contract (hivecommons/hive): the bottom-right grip
// tracks both axes, the card width is a persisted module-scope value separate
// from the body height, and the scroll body allows horizontal overflow so a
// wide row scrolls instead of clipping. The width floor is high enough for the
// single line's fixed parts (chevrons, kind column, PR chip, indicators,
// lane/age and four letter affordances) to leave the title some room.
func TestActivityDetailWidgetResizesBothAxes(t *testing.T) {
	source := activityDetailWidgetSource(t)

	// Named constants: the width key, clamp bounds and default must exist so
	// the clamp is not expressed as a magic number.
	for _, want := range []string{
		`const WIDTH_KEY = "hive-activity-detail-widget-width";`,
		"const WIDTH_MIN = 380;",
		"const WIDTH_MAX = 900;",
		"const WIDTH_DEFAULT = 560;",
		"const ROW_LINE_H = 18;",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail widget is missing the width constant %s", want)
		}
	}

	// Module-scope width state, seeded from localStorage once at load, and
	// written back alongside the height on drag end.
	for _, want := range []string{
		"let widgetWidth = WIDTH_DEFAULT;",
		"localStorage.getItem(WIDTH_KEY)",
		"localStorage.setItem(WIDTH_KEY",
		"localStorage.setItem(HEIGHT_KEY",
		"const startX = e.clientX;",
		"const startY = e.clientY;",
		"startW + (ev.clientX - startX)",
		"startH + (ev.clientY - startY)",
		"el.style.width = widgetWidth",
		"body.style.maxHeight = widgetHeight",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail widget resize is missing %q", want)
		}
	}

	// The width is applied to the outer container; the scroll body keeps its
	// vertical overflow and gains horizontal overflow.
	for _, want := range []string{
		"width: widgetWidth",
		"minWidth: WIDTH_MIN",
		"maxWidth: WIDTH_MAX",
		"data-hive-widget-body",
		`overflowY: "auto"`,
		`overflowX: "auto"`,
		"maxHeight: widgetHeight",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail widget layout is missing %q", want)
		}
	}

	// The data path stays read-only: no client-side item cap, and the width a
	// drag adds goes to the title: the title column flexes and ellipsises, the
	// kind/number column stays a stable width, and the label is never
	// truncated to a fixed character count.
	if strings.Contains(source, ".slice(0, MAX_ITEMS") {
		t.Error("activity-detail widget must not cap items client-side")
	}
	for _, want := range []string{
		"const KIND_MIN_W = 54;",
		"minWidth: KIND_MIN_W",
		`flex: "1 1 auto"`,
		"textOverflow: \"ellipsis\"",
		"it.kind === \"pr\" ? \"PR\" : \"issue\"",
		"{label}",
		"items.map((it, i)",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail widget row layout is missing %q", want)
		}
	}
	if strings.Contains(source, "TITLE_MAX") {
		t.Error("activity-detail title must not be truncated to a fixed character count; widen the card instead")
	}
}

// TestActivityDetailWidgetSingleLineRows pins the one-line-per-row contract: a
// paired row never stacks a second line. The row is a single flex line of a
// fixed height that cannot wrap, the title ellipsises instead of wrapping, and
// the paired PR is a compact inline chip whose title lives only in its
// tooltip. The previous two-line pair layout (pairRow / a stacked second line
// with a hidden chevron strip) is gone.
func TestActivityDetailWidgetSingleLineRows(t *testing.T) {
	source := activityDetailWidgetSource(t)

	// The row line is fixed-height, non-wrapping, clipped: nothing can grow a
	// second line, and the row holds exactly one horizontal line of content.
	for _, want := range []string{
		`const ROW_LINE_H = 18;`,
		"height: ROW_LINE_H",
		`flexWrap: "nowrap"`,
		`whiteSpace: "nowrap"`,
		`overflow: "hidden"`,
		"style={rowLine}",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail single-line row is missing %q", want)
		}
	}

	// Titles ellipsise, never wrap.
	for _, want := range []string{
		"const titleCol = { overflow: \"hidden\", textOverflow: \"ellipsis\", whiteSpace: \"nowrap\"",
		"{label}",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail title must truncate with an ellipsis, missing %q", want)
		}
	}

	// The pair is an inline chip on the row, keyed off the payload's PR
	// number, with the PR's own title only in the tooltip.
	for _, want := range []string{
		"const paired = !!it.PR;",
		"const prLabel = it.prTitle || `PR #${it.PR}`;",
		"{paired && prHref && (",
		"style={pairChip}",
		"PR #{it.PR}",
		"title={`PR #${it.PR} — ${prLabel}`}",
		"data-hive-pair-chip",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail inline PR chip is missing %q", want)
		}
	}

	// No stacked pair layout survives: no column-direction row, no second
	// line, no hidden chevron strip faking an indent.
	for _, banned := range []string{
		"pairRow",
		"flexDirection: \"column\"",
		"visibility: \"hidden\"",
		"style={line}",
	} {
		if strings.Contains(source, banned) {
			t.Errorf("activity-detail widget still carries the stacked pair layout (%q)", banned)
		}
	}
	if strings.Count(source, "{label}") != 1 {
		t.Errorf("activity-detail widget renders the title %d times, want 1 (one line per row)", strings.Count(source, "{label}"))
	}
}

// TestActivityDetailWidgetLetterAffordances pins the action affordances: the
// four single letters of the operator's key map (a approve, l let hive decide,
// m merge, h hold), rendered as small outlined chips rather than words, with
// the full name and what a click does in the tooltip, and a link to the exact
// item in the dashboard activity monitor where the action runs. Only the verbs
// the payload offers are drawn; a disabled one is muted text with the server's
// reason, never a dead link. Verbs outside the key map (accept triage) are not
// lettered.
func TestActivityDetailWidgetLetterAffordances(t *testing.T) {
	source := activityDetailWidgetSource(t)

	for _, want := range []string{
		"// hive-widget-actions:start",
		"// hive-widget-actions:end",
		`{ action: "decide:approve", letter: "a", name: "Approve" },`,
		`{ action: "decide:delegate", letter: "l", name: "Let hive decide" },`,
		`{ action: "decide:merge-now", letter: "m", name: "Merge" },`,
		`{ action: "decide:queue-merge", letter: "m", name: "Merge" },`,
		`{ action: "hold", letter: "h", name: "Hold" },`,
		`{ action: "release", letter: "h", name: "Release hold" },`,
		"const ACTION_LETTERS = [",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail action table is missing %q", want)
		}
	}

	// The row's letters come from the payload (only the actions that apply),
	// and render as square chips, not words: the letter text is `{act.letter}`
	// and the full name is the tooltip.
	for _, want := range []string{
		"const actions = hiveWidgetRowActions(it);",
		"{actions.length > 0 && (",
		"style={actionCluster}",
		"data-hive-row-actions",
		"{actions.map((act) => act.enabled ? (",
		"style={actionChip(true)}",
		"style={actionChip(false)}",
		"title={`${act.name} — opens this item in the hive dashboard, where ${act.name} runs`}",
		"title={`${act.name} — unavailable: ${act.reason || \"not available on this row\"}`}",
		"href={monitorHref(it)}",
		"{act.letter}",
		"data-hive-action={act.letter}",
		"const ACTION_CHIP_SIZE = 14;",
		"width: ACTION_CHIP_SIZE, height: ACTION_CHIP_SIZE",
		"am.kind=",
		"am.repo=",
		"am.q=",
		"#activity-monitor-section",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail letter affordance is missing %q", want)
		}
	}

	// The letter is the affordance, so no decision label is rendered as text
	// on the row any more (labels live in tooltips).
	if strings.Contains(source, "{dec.label}") {
		t.Error("activity-detail widget must render decision letters, not decision words")
	}
}

// TestActivityDetailWidgetHoldIndicator pins the hold indicator: a row already
// on hold shows the filled "h" chip with the "On hold" tooltip, drawn only for
// onHold rows, and it is visually distinct from the outlined letter
// affordances (filled background vs transparent outline) so the state never
// reads as the action that toggles it. The h letter is the toggle (release on
// a held row) where a write path exists; the widget's read-only token means it
// deep-links instead.
func TestActivityDetailWidgetHoldIndicator(t *testing.T) {
	source := activityDetailWidgetSource(t)

	for _, want := range []string{
		`const HOLD_CHIP = "h";`,
		"{it.onHold && (",
		"style={holdIndicator}",
		"data-hive-hold-indicator",
		`title="On hold — paused on purpose"`,
		"{HOLD_CHIP}",
		"background: C.info",
		"background: C.warn", // the NH chip stays a distinct colour
		// Filled indicator vs outlined action chip: the distinction is in the
		// paint, not only in placement.
		"border: `1px solid ${enabled ? C.accent : C.border}`",
		`background: "transparent"`,
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail hold indicator is missing %q", want)
		}
	}

	// The indicator sits outside the action cluster, so a held row's state is
	// not mistaken for one of its letters.
	cluster := strings.Index(source, "data-hive-row-actions")
	indicator := strings.Index(source, "data-hive-hold-indicator")
	if cluster < 0 || indicator < 0 {
		t.Fatal("activity-detail row lost the hold indicator or the action cluster")
	}
	if indicator > cluster {
		t.Error("the hold indicator must render before (outside) the action cluster")
	}
	if !strings.Contains(source, "Release hold") {
		t.Error("activity-detail widget must name Release hold for a held row's h affordance")
	}
}

// TestActivityDetailWidgetRowAnchorsAreSiblings pins the restructured row:
// the row container is not an anchor. The identity block (chevrons,
// kind/number, title) is one link, the paired PR chip is another, and the
// letter affordances are their own small links — three anchor sources, never a
// nested anchor.
func TestActivityDetailWidgetRowAnchorsAreSiblings(t *testing.T) {
	source := activityDetailWidgetSource(t)

	// The row wrapper is a div carrying the merge key and the row marker.
	for _, want := range []string{
		"<div key={i} style={rowLine}",
		"data-hive-merge-key={hiveWidgetMergeKey(it) || undefined}",
		"data-hive-row",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail row structure is missing %q", want)
		}
	}

	// Exactly three anchors: identity, inline PR chip, letter affordances.
	if got := strings.Count(source, "<a"); got != 3 {
		t.Errorf("activity-detail widget has %d <a> tags, want 3 (identity, PR chip, letters)", got)
	}
	if got := strings.Count(source, "</a>"); got != 3 {
		t.Errorf("activity-detail widget has %d </a> tags, want 3", got)
	}
	for _, want := range []string{
		"href={href || undefined}",
		"href={prHref}",
		"href={monitorHref(it)}",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail widget is missing the anchor %q", want)
		}
	}

	// The identity anchor closes before the PR chip and the action cluster
	// begin, so the letter links are siblings of the identity link rather than
	// nested inside it.
	identity := strings.Index(source, "style={identityLink}")
	firstClose := strings.Index(source, "</a>")
	pair := strings.Index(source, "data-hive-pair-chip")
	cluster := strings.Index(source, "data-hive-row-actions")
	if identity < 0 || firstClose < 0 || pair < 0 || cluster < 0 {
		t.Fatal("activity-detail row anchors are missing")
	}
	if firstClose > pair || firstClose > cluster {
		t.Error("the identity anchor must close before the PR chip and action cluster (no nested anchors)")
	}

	// Existing invariants survive the restructure.
	for _, want := range []string{
		"minWidth: KIND_MIN_W",
		`flex: "1 1 auto"`,
		"items.map((it, i)",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail widget lost an existing invariant %q", want)
		}
	}
}

// TestActivityDetailWidgetMergeAnimationSurvives pins the merge animation
// (#23905) and reduced motion after the row restructure: the pure planner
// markers stay, the header keeps its vanish anchor, the row wrapper carries the
// identity the animation looks up, and the preference is still honoured.
func TestActivityDetailWidgetMergeAnimationSurvives(t *testing.T) {
	source := activityDetailWidgetSource(t)
	for _, want := range []string{
		"// hive-widget-merge:start",
		"// hive-widget-merge:end",
		"data-hive-merge-header",
		"data-hive-merge-key={hiveWidgetMergeKey(it) || undefined}",
		`querySelectorAll("[data-hive-merge-key]")`,
		"prefers-reduced-motion: reduce",
		"hiveWidgetReducedMotion()",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail widget lost a merge-animation invariant %q", want)
		}
	}
}

// TestActivityDetailWidgetActionLetters runs the widget's pure action mapper
// under node: the four letters come from the payload's decisions in order,
// verbs outside the key map are not lettered, the merge twins collapse to one
// m with the enabled twin winning, a disabled letter keeps the server's
// reason, and a row with no decisions draws no letters.
func TestActivityDetailWidgetActionLetters(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — activity-detail action letters were NOT executed by this run")
	}
	source := activityDetailWidgetSource(t)
	block := activityDetailMarkerBlock(t, source, "// hive-widget-actions:start", "// hive-widget-actions:end")
	script := "const assert = require('assert');\n" + block + `
const letters = (it) => hiveWidgetRowActions(it).map(a => a.letter).join('');
const byLetter = (it) => Object.fromEntries(hiveWidgetRowActions(it).map(a => [a.letter, a]));
const D = (action, enabled, reason) => ({ action, label: action, enabled: enabled !== false, reason });

// The four letters, in the payload's order.
assert.strictEqual(letters({ decisions: [D('decide:delegate'), D('decide:approve'), D('decide:queue-merge'), D('hold')] }), 'lamh');
// A held row offers release instead of hold: still one h, named Release hold.
const held = byLetter({ decisions: [D('decide:delegate', false, 'On hold — release the hold first'), D('decide:approve'), D('release')] });
assert.strictEqual(held.h.name, 'Release hold');
assert.strictEqual(held.h.action, 'release');
// A disabled letter keeps the server's reason and stays a letter.
assert.strictEqual(held.l.enabled, false);
assert.strictEqual(held.l.reason, 'On hold — release the hold first');
// Merge twins collapse to one m, and the enabled twin wins.
const both = hiveWidgetRowActions({ decisions: [D('decide:merge-now', false, 'not yet'), D('decide:queue-merge', true)] });
assert.strictEqual(both.filter(a => a.letter === 'm').length, 1);
assert.strictEqual(both.find(a => a.letter === 'm').action, 'decide:queue-merge');
// Verbs outside the key map are not lettered (accept triage lives in the dashboard menu).
assert.strictEqual(letters({ decisions: [D('accept-triage'), D('hold')] }), 'h');
// Only the actions that apply: no decisions, no letters; junk is ignored.
assert.strictEqual(letters({}), '');
assert.strictEqual(letters(null), '');
assert.strictEqual(letters({ decisions: 'nope' }), '');
assert.strictEqual(hiveWidgetActionLetter('decide:direction'), null);
`
	cmd := exec.Command(node, "-e", script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node activity-detail action-letter fixture failed: %v\n%s", err, out)
	}
}
