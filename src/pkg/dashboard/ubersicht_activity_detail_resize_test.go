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

// TestActivityDetailWidgetWorkingIndicator pins the working glyph: a row held
// by a live claim draws one subtle, monochrome status glyph at the end of the
// row — the hive hexagon by default, a distinct person or ClankeR (capital R,
// user-facing) glyph when the holder is not the hive — after the hold chip and
// the action letters, inside the one line, as an SVG stroke in the inherited
// muted colour with no filled background or chip frame. The kinds differ by
// glyph shape, never by colour alone, and the tooltip and aria-label name the
// state in plain words. An unheld row draws nothing; an empty or unknown
// claimant kind falls back to the hive default (CLAIMANT_KIND_DEFAULT, one
// named constant); the row still measures one line.
func TestActivityDetailWidgetWorkingIndicator(t *testing.T) {
	source := activityDetailWidgetSource(t)

	// The pure claimant block, lifted by its markers, and the named kinds and
	// fallback. ClankeR keeps its capital R in user-facing words while the
	// kind identifiers and JSON stay lowercase.
	for _, want := range []string{
		"// hive-widget-claimant:start",
		"// hive-widget-claimant:end",
		`const CLAIMANT_KIND_HIVE = "hive";`,
		`const CLAIMANT_KIND_HUMAN = "human";`,
		`const CLAIMANT_KIND_CLANKER = "clanker";`,
		"const CLAIMANT_KIND_DEFAULT = CLAIMANT_KIND_HIVE;",
		`[CLAIMANT_KIND_CLANKER]: "ClankeR"`,
		"function hiveWidgetClaimantSpec",
		"function hiveWidgetClaimantIcon",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail working indicator is missing %q", want)
		}
	}

	// The glyph is a fixed square at the end of the row: drawn from the
	// payload's claimant facts, sized by a named constant to fit ROW_LINE_H,
	// never flexed to grow, a monochrome SVG stroke in the inherited muted
	// colour (no filled background, no chip frame), and rendered after the
	// hold chip and the action cluster so it reads as quiet state, not as
	// another chip competing with h / NH.
	for _, want := range []string{
		"const claimant = hiveWidgetClaimantSpec(it);",
		"{claimant && (",
		"style={claimantGlyph}",
		"title={claimant.tooltip}",
		"aria-label={claimant.tooltip}",
		`role="img"`,
		"data-hive-claimant={claimant.kind}",
		"data-hive-claimant-working",
		"{hiveWidgetClaimantIcon(claimant.kind)}",
		"const CLAIMANT_ICON_SIZE = 12;",
		"height: ROW_LINE_H - 6",
		`whiteSpace: "nowrap"`,
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail working glyph is missing %q", want)
		}
	}
	claimantGlyph := strings.Index(source, "data-hive-claimant-working")
	hold := strings.Index(source, "data-hive-hold-indicator")
	cluster := strings.Index(source, "data-hive-row-actions")
	if claimantGlyph < 0 || hold < 0 || cluster < 0 {
		t.Fatal("activity-detail row lost the working glyph, hold indicator or action cluster")
	}
	if claimantGlyph < hold || claimantGlyph < cluster {
		t.Error("the working glyph must render after the hold chip and the action cluster")
	}

	// One-line regression: the row keeps its fixed height and cannot wrap, and
	// the glyph is a non-growing fixed item inside it, so the indicator adds no
	// second line and pushes neither the title nor the lane.
	for _, want := range []string{
		`const ROW_LINE_H = 18;`,
		"height: ROW_LINE_H",
		`flexWrap: "nowrap"`,
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail one-line row lost %q", want)
		}
	}
	if !strings.Contains(source, `flex: "0 0 auto", display: "inline-flex", alignItems: "center", justifyContent: "center"`) {
		t.Error("the working glyph must be a fixed, non-growing inline-flex item")
	}
}

// TestActivityDetailWidgetClaimantSpec runs the widget's pure claimant mapper
// under node: a hive-held row renders the default hive treatment, a human row
// the person glyph (never the clanker one), a clanker row the ClankeR glyph,
// an unheld row nothing at all (never inferred from lane or age), and an
// unknown or empty claimant kind falls back to the hive default — the
// assumption pinned explicitly.
func TestActivityDetailWidgetClaimantSpec(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — activity-detail claimant spec was NOT executed by this run")
	}
	source := activityDetailWidgetSource(t)
	block := activityDetailMarkerBlock(t, source, "// hive-widget-claimant:start", "// hive-widget-claimant:end")
	script := "const assert = require('assert');\n" + `
const AGE_MIN_UNIT = 60;
const AGE_HOUR_UNIT = 3600;
const AGE_DAY_UNIT = 86400;
const ageWord = (sec) => {
  const s = Number(sec) || 0;
  if (s < AGE_MIN_UNIT) return Math.max(0, Math.round(s)) + 's';
  if (s < AGE_HOUR_UNIT) return Math.floor(s / AGE_MIN_UNIT) + 'm';
  if (s < AGE_DAY_UNIT) return Math.floor(s / AGE_HOUR_UNIT) + 'h';
  return Math.floor(s / AGE_DAY_UNIT) + 'd';
};
` + block + `
// A hive-held row: the default treatment, named in plain words.
const hive = hiveWidgetClaimantSpec({ claimantKind: 'hive', claimantName: 'quality', claimantAgeSeconds: 720 });
assert.strictEqual(hive.kind, 'hive');
assert.strictEqual(hive.tooltip, 'Hive working · quality · claimed 12m ago');
// A human-held row: the person glyph, never the clanker one.
const human = hiveWidgetClaimantSpec({ claimantKind: 'human', claimantName: 'alice', claimantAgeSeconds: 720 });
assert.strictEqual(human.kind, 'human');
assert.strictEqual(human.tooltip, 'Human working · alice · claimed 12m ago');
// A clanker-held row: ClankeR with the capital R.
const clanker = hiveWidgetClaimantSpec({ claimantKind: 'clanker', claimantName: 'honeycomb', claimantAgeSeconds: 720 });
assert.strictEqual(clanker.kind, 'clanker');
assert.strictEqual(clanker.tooltip, 'ClankeR working · honeycomb · claimed 12m ago');
// An unheld row draws nothing, whatever its lane or age say.
assert.strictEqual(hiveWidgetClaimantSpec({}), null);
assert.strictEqual(hiveWidgetClaimantSpec(null), null);
assert.strictEqual(hiveWidgetClaimantSpec({ lane: 2, ageSeconds: 900 }), null);
assert.strictEqual(hiveWidgetClaimantSpec({ claimantKind: '', claimantName: '' }), null);
// An unknown or empty claimant kind falls back to the hive default — the
// assumption, pinned: one named constant, and it is hive.
const unknown = hiveWidgetClaimantSpec({ claimantKind: 'visitor', claimantName: 'who' });
assert.strictEqual(unknown.kind, CLAIMANT_KIND_DEFAULT);
assert.strictEqual(CLAIMANT_KIND_DEFAULT, 'hive');
const unnamedKind = hiveWidgetClaimantSpec({ claimantName: 'who' });
assert.strictEqual(unnamedKind.kind, CLAIMANT_KIND_DEFAULT);
// The glyph table covers exactly the three kinds; the fallback picks hive.
assert.ok(CLAIMANT_ICON_PATHS.hive && CLAIMANT_ICON_PATHS.human && CLAIMANT_ICON_PATHS.clanker);
assert.strictEqual(Object.keys(CLAIMANT_ICON_PATHS).length, 3);
// Name and age are optional; the tooltip still names the state.
assert.strictEqual(hiveWidgetClaimantSpec({ claimantKind: 'hive' }).tooltip, 'Hive working');
assert.strictEqual(hiveWidgetClaimantSpec({ claimantKind: 'human', claimantName: 'bob' }).tooltip, 'Human working · bob');
`
	cmd := exec.Command(node, "-e", script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node activity-detail claimant fixture failed: %v\n%s", err, out)
	}
}

// TestActivityDetailWidgetMergeToastAndCounter pins the merge celebration the
// desktop card shares with the Activity Monitor: a compact all-time merged
// counter in the header (rendered only when the payload carries the durable
// ledger, never as a fake zero), a transient "✓ merged · repo#n" toast and a
// counter roll on a detected merge. It also re-asserts, from the merge side,
// the one-line layout the card settled on in #23958 — fixed row height, the
// stable kind/number column, the inline PR chip, the h/NH indicators, the
// lane/age column, the four letter affordances, the 380/560 width floor and
// default — plus the standing configuration block, self-updater and
// WIDGET_BUILT_AT guard, so the new elements cannot silently restructure a row
// or break the updater.
func TestActivityDetailWidgetMergeToastAndCounter(t *testing.T) {
	source := activityDetailWidgetSource(t)

	// Counter: a named marker, an all-time label whose period the tooltip
	// spells out, and a presence guard so an older hive (no merged block) hides
	// the counter instead of drawing 0.
	for _, want := range []string{
		"data-hive-merged-counters",
		"data-hive-merged-counter={spec.key}",
		"{counterSpecs.length > 0 && (",
		"hiveWidgetCounterSpecs",
		"hiveWidgetMergedPeriods",
		"\"Merged all time: \"",
		"\"Merged today: \"",
		"\"Merged in the last 7 days: \"",
		"hiveWidgetMergedNext",
		"hiveWidgetMergedSummary",
		"hiveWidgetMergedRoll",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail merged counter is missing %q", want)
		}
	}
	if strings.Contains(source, "mergedShown || 0") {
		t.Error("activity-detail counter must not fall back to a fake zero")
	}

	// Odometer: per-digit wheels with a named roll/stagger, a real transform
	// keyframe, and a value-only fallback under reduced motion.
	for _, want := range []string{
		"const MERGE_ODOMETER_ROLL_MS = 260;",
		"const MERGE_ODOMETER_STAGGER_MS = 40;",
		"hiveWidgetOdometerPlan",
		"data-hive-odometer-strip",
		"translateY(",
		"scheduleOdometerRoll",
		"fill: \"forwards\"",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail odometer is missing %q", want)
		}
	}

	// Bee flight: the dashboard's choreography ported to the card — a glyph
	// rises from the row (or the toast's check) along an arc to the counter
	// cluster, and the roll is deferred to the landing. The ordering is a pure
	// plan (celebration.roll == "landing"), the origin falls back, and reduced
	// motion values-only.
	for _, want := range []string{
		"const MERGE_FLIGHT_MS = 2000;",
		"const MERGE_FLIGHT_MAX = 3;",
		"const MERGE_FLIGHT_GLYPH = \"🐝\";",
		"hiveWidgetCelebrationPlan",
		"hiveWidgetOriginOf",
		"hiveWidgetFlightDelta",
		"data-hive-merge-toast-check",
		"launchMergeFlight",
		"popMergedCounters",
		"celebration.roll === \"landing\"",
		"scheduleOdometerRoll(counterSpecs",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail bee flight is missing %q", want)
		}
	}

	// Toast: a transient, absolutely-positioned node with its own marker, a
	// named lifetime and the ✓ line. It is an overlay, so it cannot shift the
	// rows; the Web Animations finish owns its removal (no lingering timer).
	for _, want := range []string{
		"data-hive-merge-toast",
		"const MERGE_TOAST_MS = 4000;",
		"const MERGE_TOAST_MAX = 3;",
		"const MERGE_COUNTER_ROLL_MS = 420;",
		"hiveWidgetMergeToastText",
		"\"✓ merged · \"",
		`toast.style.position = "absolute"`,
		"anim.onfinish = () => { toast.remove(); };",
		"scheduleOdometerRoll",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail merge toast is missing %q", want)
		}
	}

	// Reduced motion empties the animated list but the planner still reports
	// the merge, so the counter rises while no flash or toast plays.
	for _, want := range []string{
		"const merges = [];",
		"return { next, fresh, merges, nextRecentKeys: Array.from(recentKeys) };",
		"mergePlan.merges",
		"mergedRecent: merged ? merged.recent : null",
		"prevRecentKeys: mergeRecentKeys",
		"hiveWidgetMergePlan(mergePrev, items, lanes",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail merge planner lost %q", want)
		}
	}

	// The one-line row layout from #23958 survives the added header and toast:
	// one fixed-height line, no wrapping, the stable kind column, the inline PR
	// chip (title in its tooltip), the h hold indicator, the NH chip, lane/age
	// and the four letter affordances.
	for _, want := range []string{
		"const ROW_LINE_H = 18;",
		"height: ROW_LINE_H",
		"style={rowLine}",
		"const KIND_MIN_W = 54;",
		"minWidth: KIND_MIN_W",
		"data-hive-pair-chip",
		"PR #{it.PR}",
		"data-hive-hold-indicator",
		`const HOLD_CHIP = "h";`,
		"{NH_CHIP}",
		"ageWord(it.ageSeconds)",
		"data-hive-action={act.letter}",
		"{act.letter}",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail one-line row is missing %q", want)
		}
	}
	if got := strings.Count(source, "{label}"); got != 1 {
		t.Errorf("activity-detail widget renders the title %d times, want 1 (one line per row)", got)
	}

	// Width floor and default leave the fixed parts room for the title.
	for _, want := range []string{
		"const WIDTH_MIN = 380;",
		"const WIDTH_DEFAULT = 560;",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail width contract is missing %q", want)
		}
	}

	// Standing contracts: the configuration block, the self-updater and the
	// WIDGET_BUILT_AT monotonic downgrade guard are untouched by the merge
	// celebration.
	for _, want := range []string{
		"// hive-widget-config:start",
		"// hive-widget-config:end",
		"const AUTOUPDATE = true;",
		"const AUTOUPDATE_SCRIPT = `",
		"const WIDGET_BUILT_AT = 0;",
		"OLD_BUILT_LINE=$(grep -m1 \"^const WIDGET_BUILT_AT = \" \"$SELF\")",
		"if [ \"$NEW_BUILT\" -gt \"$OLD_BUILT\" ]; then REPLACE=1; fi",
		"export const command",
		"export const refreshFrequency",
		"export const render",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail widget is missing the source contract %q", want)
		}
	}
}

// TestActivityDetailWidgetBodyScrollbarIsHidden pins the widget body's
// scrollbar contract: it is hidden, not merely transparent. On macOS
// Übersicht the native overlay scrollbar ignored the former
// transparent-thin styling (and scrollbar-color appears to request that
// native bar), painting an opaque white bar over the row text. The body
// still scrolls by wheel, trackpad and keyboard; only the painted indicator
// is gone.
func TestActivityDetailWidgetBodyScrollbarIsHidden(t *testing.T) {
	source := activityDetailWidgetSource(t)
	for _, want := range []string{
		"function hiveWidgetScrollbarCss",
		"[data-hive-widget-body]{scrollbar-width:none;-ms-overflow-style:none;}",
		"[data-hive-widget-body]::-webkit-scrollbar{display:none;width:0;height:0;}",
		"dangerouslySetInnerHTML={{ __html: hiveWidgetScrollbarCss() }}",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("activity-detail scrollbar styling is missing %q", want)
		}
	}
	// No painted bar of any kind: scrollbar-color forces the native overlay
	// bar on macOS, and a visible thumb/background repaints it.
	for _, bad := range []string{
		"scrollbar-color",
		"::-webkit-scrollbar-thumb{background",
		"::-webkit-scrollbar{background",
		"scrollbar-width:thin",
		"function hiveWidgetAlpha",
	} {
		if strings.Contains(source, bad) {
			t.Errorf("activity-detail scrollbar must be hidden, not styled: found %q", bad)
		}
	}
}
