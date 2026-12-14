package dashboard

import (
	"os"
	"strings"
	"testing"
)

// TestActivityDetailWidgetResizesBothAxes pins the activity-detail widget's
// window-style resizing contract (hivecommons/hive): the bottom-right grip
// tracks both axes, the card width is a persisted module-scope value separate
// from the body height, and the scroll body allows horizontal overflow so a
// wide row scrolls instead of clipping. The widget is an authoring copy, so
// this reads the source rather than rendering it.
func TestActivityDetailWidgetResizesBothAxes(t *testing.T) {
	const authoring = "../../../dashboard/ubersicht/activity-detail.widget.jsx"
	data, err := os.ReadFile(authoring)
	if err != nil {
		if os.IsNotExist(err) {
			t.Skip("authoring activity-detail widget copy not present (module-only checkout)")
		}
		t.Fatalf("reading %s: %v", authoring, err)
	}
	source := string(data)

	// Named constants: the width key, clamp bounds and default must exist so
	// the clamp is not expressed as a magic number.
	for _, want := range []string{
		`const WIDTH_KEY = "hive-activity-detail-widget-width";`,
		"const WIDTH_MIN = 280;",
		"const WIDTH_MAX = 900;",
		"const WIDTH_DEFAULT = 480;",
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

	// The data path stays read-only: no client-side item cap, and rows remain
	// clickable links. A widened card must give the extra width to the title:
	// the title column flexes, the kind/number column stays a stable width, and
	// the label is no longer truncated to a fixed character count.
	if strings.Contains(source, ".slice(0, MAX_ITEMS") {
		t.Error("activity-detail widget must not cap items client-side")
	}
	for _, want := range []string{
		"const KIND_MIN_W = 54;",
		"minWidth: KIND_MIN_W",
		`flex: "1 1 auto"`,
		"it.kind === \"pr\" ? \"PR\" : \"issue\"",
		"{label}",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail widget row layout is missing %q", want)
		}
	}
	if strings.Contains(source, "TITLE_MAX") {
		t.Error("activity-detail title must not be truncated to a fixed character count; widen the card instead")
	}
	if !strings.Contains(source, "items.map((it, i)") || !strings.Contains(source, "href={href || undefined}") {
		t.Error("activity-detail widget must keep rendering every item as a clickable row")
	}
}

// TestActivityDetailWidgetRendersIssuePRPairs pins the paired-row contract: a
// row whose payload carries a PR renders a second compact line with that PR's
// number and title, while an unpaired row keeps the single-line layout. Both
// lines live inside the one row-level link (no nested anchors), and the
// existing invariants — no client-side cap, clickable rows, flexed ellipsised
// title — still hold.
func TestActivityDetailWidgetRendersIssuePRPairs(t *testing.T) {
	const authoring = "../../../dashboard/ubersicht/activity-detail.widget.jsx"
	data, err := os.ReadFile(authoring)
	if err != nil {
		if os.IsNotExist(err) {
			t.Skip("authoring activity-detail widget copy not present (module-only checkout)")
		}
		t.Fatalf("reading %s: %v", authoring, err)
	}
	source := string(data)

	// The pair is keyed off the payload's PR number, and the second line is
	// rendered only when it is set; the single-line row is the default.
	for _, want := range []string{
		"const paired = !!it.PR;",
		"style={paired ? pairRow : linkRow}",
		"{paired && (",
		"PR #{it.PR}",
		"{prLabel}",
		"it.prTitle",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail widget pair rendering is missing %q", want)
		}
	}

	// Both identity lines sit inside the row's single identity anchor. The
	// decision strip adds its own anchors (one per decision affordance), so
	// the source carries exactly two <a> tags: the identity block and the
	// decision-strip map. No anchor is nested in another.
	if got := strings.Count(source, "<a"); got != 2 {
		t.Errorf("activity-detail widget has %d <a> tags, want 2 (identity block + decision affordances)", got)
	}
	for _, want := range []string{
		"items.map((it, i)",
		"href={href || undefined}",
		`flex: "1 1 auto"`,
		"minWidth: KIND_MIN_W",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail widget lost an existing invariant %q", want)
		}
	}
	if strings.Contains(source, ".slice(0, MAX_ITEMS") {
		t.Error("activity-detail widget must not cap items client-side")
	}
	if strings.Contains(source, "TITLE_MAX") {
		t.Error("activity-detail title must not be truncated to a fixed character count")
	}
}

// TestActivityDetailWidgetRendersHoldAndDecisions pins the hold indicator and
// the decision affordances: a row whose payload says onHold renders the short
// "H" chip (full sentence in the tooltip) in a colour distinct from the NH
// chip, and the payload's decisions render as labelled links to the exact item
// in the dashboard activity monitor. The widget token is read-only, so the
// affordance carries the action name and opens the dashboard where the action
// runs; the row itself stays one anchor for its identity block (the decision
// strip is a sibling, never a nested anchor).
func TestActivityDetailWidgetRendersHoldAndDecisions(t *testing.T) {
	const authoring = "../../../dashboard/ubersicht/activity-detail.widget.jsx"
	data, err := os.ReadFile(authoring)
	if err != nil {
		if os.IsNotExist(err) {
			t.Skip("authoring activity-detail widget copy not present (module-only checkout)")
		}
		t.Fatalf("reading %s: %v", authoring, err)
	}
	source := string(data)

	// The hold chip is a named constant, drawn only on onHold rows, and its
	// colour (info) is distinct from the needs-human chip (warn).
	for _, want := range []string{
		`const HOLD_CHIP = "H";`,
		"{it.onHold && (",
		"{HOLD_CHIP}",
		"background: C.info",
		"background: C.warn",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail widget hold rendering is missing %q", want)
		}
	}

	// Decisions come from the payload, render with the server's label, and
	// link to the exact dashboard item. Disabled decisions are muted text
	// with the server's reason, never a dead link.
	for _, want := range []string{
		"const decisions = Array.isArray(it.decisions) ? it.decisions : [];",
		"{decisions.length > 0 && (",
		"{dec.label}",
		"style={decisionChip(true)}",
		"style={decisionChip(false)}",
		"dec.reason",
		"href={monitorHref(it)}",
		"am.kind=",
		"am.repo=",
		"am.q=",
		"#activity-monitor-section",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail widget decision rendering is missing %q", want)
		}
	}

	// Restructured row: a wrapper div holds the single identity anchor and the
	// decision strip. Exactly two anchors exist in source — no nested links.
	if !strings.Contains(source, "<div key={i} style={rowWrap}>") {
		t.Error("activity-detail row must be a wrapper div so decisions are not nested anchors")
	}
	if got := strings.Count(source, "<a"); got != 2 {
		t.Errorf("activity-detail widget has %d <a> tags, want 2 (identity block + decision affordances)", got)
	}
	// Existing invariants survive the restructure.
	for _, want := range []string{
		"style={paired ? pairRow : linkRow}",
		"const paired = !!it.PR;",
		"{paired && (",
		`flex: "1 1 auto"`,
		"minWidth: KIND_MIN_W",
		"href={href || undefined}",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail widget lost an existing invariant %q", want)
		}
	}
	if strings.Contains(source, ".slice(0, MAX_ITEMS") {
		t.Error("activity-detail widget must not cap items client-side")
	}

	// The merge animation (#23905) survives the row restructure: its pure
	// planner markers stay, the header keeps its vanish anchor, and the row
	// wrapper carries the identity the animation looks up. Reduced motion is
	// still honoured by the planner block itself.
	for _, want := range []string{
		"// hive-widget-merge:start",
		"// hive-widget-merge:end",
		"data-hive-merge-header",
		"data-hive-merge-key={hiveWidgetMergeKey(it) || undefined}",
		`querySelectorAll("[data-hive-merge-key]")`,
		"prefers-reduced-motion: reduce",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail widget lost a merge-animation invariant %q", want)
		}
	}
}
