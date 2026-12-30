package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// TestStageTrackerRowMovementBehaviour runs stage_tracker_row_movement.test.js:
// the set-membership diff (added/removed only, a re-order yields none), first
// paint and view changes suppressed, an added row's single flash settling, a
// removed row held marked then dropped and never returning, and the
// reduced-motion static path.
func TestStageTrackerRowMovementBehaviour(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — row movement behaviour was NOT executed by this run")
	}
	if out, err := exec.Command(node, "--test", "stage_tracker_row_movement.test.js").CombinedOutput(); err != nil {
		t.Fatalf("row movement suite failed: %v\n%s", err, out)
	}
}

// TestStageTrackerRowMovementWiring pins the movement surface: the named
// durations (JS mirrors of the tokens), the diff helpers the reconcile uses,
// the flash / hold classes and their reduced-motion branch, and the render
// path that suppresses the first paint and view changes.
func TestStageTrackerRowMovementWiring(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		`const STAGE_TRACKER_ROW_FLASH_MS = 900;`,
		`const STAGE_TRACKER_ROW_HOLD_MS = 600;`,
		`const STAGE_TRACKER_ROW_GONE_MS = STAGE_TRACKER_ROW_HOLD_MS + STAGE_TRACKER_EXIT_MS;`,
		`const STAGE_TRACKER_ROW_SAY_NEW = 'new';`,
		`const STAGE_TRACKER_ROW_SAY_GONE = 'removed';`,
		`function stageTrackerRowSetDiff(prevKeys, nextKeys)`,
		`function stageTrackerViewSignature(filter, group)`,
		`function stageTrackerRowReduced(opts)`,
		`function stageTrackerRowFlashNew(node, reduced)`,
		`function stageTrackerRowExit(node, animate, reduced)`,
		`node.classList.add('ham-leaving', 'ham-held');`,
		`node.classList.remove('ham-held');`,
		`const diff = stageTrackerRowSetDiff(Object.keys(old), rows.map(r => r.key));`,
		`const animate = !initial && !opts.suppress && stageTrackerRowMotionOn(opts.effect, opts.hidden, entering + exiting);`,
		`if (back[r.key] && held[r.key]) { held[r.key].remove(); delete held[r.key]; }`,
		`stageTrackerRowEnter(node, opts)`,
		// render path: the view signature suppresses filter/sort/page changes
		`var _stageTrackerViewSig = '';`,
		`const viewSig = stageTrackerViewSignature(f, _stageTrackerGroup);`,
		`const viewChanged = _stageTrackerViewSig !== '' && _stageTrackerViewSig !== viewSig && !pagedByData;`,
		`const rowOpts = { effect, hidden: document.hidden, suppress: viewChanged, reduced: stageTrackerReducedMotion() };`,
		`const rec = stageTrackerReconcile(el, rows, rowOpts);`,
		`stageTrackerReconcile(el, [], rowOpts);`,
		`}, STAGE_TRACKER_ROW_GONE_MS * 1.5); return; }`,
		// CSS: one fade, the held departure, the visually hidden word
		`.ham-row.ham-row-new { animation: ham-row-new var(--ham-row-flash-ms) ease-out both; }`,
		`@keyframes ham-row-new {`,
		`.ham-row.ham-entering.ham-row-new { animation-name: ham-row-enter, ham-row-new;`,
		`.ham-row.ham-row-new.static {`,
		`.ham-row.ham-leaving.ham-held { animation: none;`,
		`.ham-row-say { position: absolute; width: 1px; height: 1px; overflow: hidden; clip-path: inset(50%); white-space: nowrap; }`,
		`.ham-row.ham-row-new, .ham-row.ham-entering.ham-row-new { animation: none;`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html missing row movement wiring %q", want)
		}
	}
	// The JS durations mirror the tokens in both token files, and the theme
	// allow-list knows them (ADR-0018).
	for _, tok := range []string{"--ham-row-flash-ms: 900ms;", "--ham-row-hold-ms: 600ms;"} {
		if !strings.Contains(tokensCSS(t), tok) {
			t.Errorf("dashboard tokens.css lacks %s", tok)
		}
		if hub := gutterTestFile(t, "../hub/static/tokens.css"); !strings.Contains(hub, tok) {
			t.Errorf("hub tokens.css lacks %s", tok)
		}
	}
	if theme := gutterTestFile(t, "theme/theme.go"); !strings.Contains(theme, `"--ham-row-flash-ms": {}`) || !strings.Contains(theme, `"--ham-row-hold-ms": {}`) {
		t.Error("theme.go token allow-list lacks the row movement durations")
	}
	// The operator docs describe the hold, the flash and the reduced-motion
	// path by their token names, and the copy inventory lists the two hidden
	// words; neither may fall behind the behaviour pinned above.
	doc := gutterTestFile(t, "../../docs/dashboard-sections/activity-monitor.md")
	for _, want := range []string{"`--ham-row-flash-ms`", "`--ham-row-hold-ms`", "*new* or *removed*", "then removed without a collapse or fade"} {
		if !strings.Contains(doc, want) {
			t.Errorf("docs/dashboard-sections/activity-monitor.md does not describe row movement: missing %q", want)
		}
	}
	if strings.Contains(doc, "departing rows only fade") {
		t.Error("docs/dashboard-sections/activity-monitor.md still says departing rows only fade under reduced motion")
	}
	inv := gutterTestFile(t, "../../docs/dashboard-copy-inventory.md")
	for _, want := range []string{"`.ham-row-say`", "STAGE_TRACKER_ROW_SAY_NEW", "STAGE_TRACKER_ROW_SAY_GONE"} {
		if !strings.Contains(inv, want) {
			t.Errorf("docs/dashboard-copy-inventory.md does not list the row movement words: missing %q", want)
		}
	}
	// The allow-list is one sorted run; the two durations sit in their sorted
	// place between the repo tints and the skeleton cycle.
	if !strings.Contains(gutterTestFile(t, "theme/theme.go"), `"--ham-repo-tint-5": {}, "--ham-row-flash-ms": {}, "--ham-row-hold-ms": {}, "--ham-skeleton-cycle": {}`) {
		t.Error("theme.go allow-list: the row movement durations are not in sorted position")
	}
}
