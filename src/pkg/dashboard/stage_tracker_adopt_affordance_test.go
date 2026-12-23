package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestStageTrackerAdoptOneAffordance runs the browser-side suite that pins
// the one adopt offer. The same "Adopt now — hive takes it over" affordance
// used to render as an inline button, a ⋯ menu entry and a chip with three
// labels, two tints and no shared class; the suite executes the chip, button,
// menu and dialog renderers and asserts they draw the one word and the one
// .ham-adopt family.
func TestStageTrackerAdoptOneAffordance(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — adopt affordance rendering not executed")
	}
	if out, err := exec.Command(node, "--test", "stage_tracker_adopt_affordance.test.js").CombinedOutput(); err != nil {
		t.Fatalf("adopt affordance suite failed: %v\n%s", err, out)
	}
}

// TestStageTrackerAdoptNoSecondVariant is the guard the earlier pill
// consolidations used: the sources cannot grow a second hard-coded label for
// the same offer. A new surface must read STAGE_TRACKER_ADOPT_LABEL (JS) or
// decisionLabelAdoptNow (Go) instead of spelling its own.
func TestStageTrackerAdoptNoSecondVariant(t *testing.T) {
	forbidden := []string{
		"Adopt now — hive takes it over",
		"Adopt (hive takes over)",
		"Adopt as hive PR",
		"ham-badge-adoption-ask",
		"return 'adopt?'",
	}
	for _, dir := range []string{"static-src/js", "static-src/css"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			if err != nil {
				t.Fatalf("read %s: %v", entry.Name(), err)
			}
			text := string(raw)
			for _, bad := range forbidden {
				if strings.Contains(text, bad) {
					t.Errorf("%s still carries the second adopt variant %q; use STAGE_TRACKER_ADOPT_LABEL", entry.Name(), bad)
				}
			}
		}
	}
	// Go's own option labels read the one constant too.
	for _, file := range []string{
		"stage_tracker_takeover.go",
		"stage_tracker_decision_lanes.go",
		"stage_tracker_decision_pr.go",
		"stage_tracker_decision_human_merge.go",
	} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		text := string(raw)
		for _, bad := range forbidden[:3] {
			if strings.Contains(text, bad) {
				t.Errorf("%s still spells the adopt label %q; use decisionLabelAdoptNow", file, bad)
			}
		}
	}
	// One JS constant, one Go constant, and the shipped artifact carries the
	// shared class family the four render locations emit.
	js, err := os.ReadFile("static-src/js/tracker-words.js")
	if err != nil {
		t.Fatalf("read tracker-words.js: %v", err)
	}
	if got := strings.Count(string(js), "const STAGE_TRACKER_ADOPT_LABEL = "); got != 1 {
		t.Errorf("tracker-words.js defines STAGE_TRACKER_ADOPT_LABEL %d times, want 1", got)
	}
	takeover, err := os.ReadFile("stage_tracker_takeover.go")
	if err != nil {
		t.Fatalf("read stage_tracker_takeover.go: %v", err)
	}
	if got := strings.Count(string(takeover), "const decisionLabelAdoptNow = "); got != 1 {
		t.Errorf("stage_tracker_takeover.go defines decisionLabelAdoptNow %d times, want 1", got)
	}
	html := indexHTML(t)
	for _, want := range []string{
		".ham-badge.ham-adopt { color: var(--status-error);",
		".ham-lead-act.ham-adopt { --ham-act-fill: var(--status-error);",
		".ham-menu-item.ham-adopt, .ham-decision-act.ham-adopt { color: var(--status-error); }",
		"const STAGE_TRACKER_ADOPT_LABEL = 'Adopt now';",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html lacks the one adopt definition %q", want)
		}
	}
}
