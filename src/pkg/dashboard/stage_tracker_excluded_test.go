package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The excluded stage on the board (operator directive, 2026-12-21): an open
// issue the pipeline holds out on purpose wears stage/005-excluded and the
// tracker keeps it — the row lands in a lane with its reason, instead of the
// blank stage that made held, blocked and sidelined issues invisible. A
// held issue keeps the hold pill and its "Open · on hold" reading beside the
// stage; an issue still wearing a pre-hold stage label (the reconciler's
// write pending) still blanks as before.
func TestStageTrackerExcludedStageShows(t *testing.T) {
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	s := newTestServer()
	store := stagelabels.NewStore("", func() time.Time { return now })

	status := minimalPayload()
	status.HiveID = "hv-test"
	status.Repos = []FrontendRepo{{
		Name: "console", Full: "acme/console",
		ActionableIssues: []any{
			github.Issue{Number: 31, Title: "Held with the excluded stage", Author: "pat", AuthorIsHuman: true, Labels: []string{"hold", "stage/005-excluded"}},
			github.Issue{Number: 32, Title: "Blocked with the excluded stage", Author: "pat", AuthorIsHuman: true, Labels: []string{"blocked", "stage/005-excluded"}},
			github.Issue{Number: 33, Title: "Held wearing a stale park", Author: "pat", AuthorIsHuman: true, Labels: []string{"hold", "stage/045-needs-decision"}},
		},
	}}
	s.UpdateStatus(status)
	resp := s.buildStageTracker(s.status, store, now)

	held := trackerItem(t, resp, "issue", 31)
	if held.Stage != stagelabels.Excluded.Number() || held.StageLabel != stagelabels.Excluded.Label() {
		t.Fatalf("held issue with the excluded stage = %d (%q), want %d (%q)", held.Stage, held.StageLabel, stagelabels.Excluded.Number(), stagelabels.Excluded.Label())
	}
	if !hasMod(held, modHold) {
		t.Fatalf("held issue modifiers %v, want the hold pill beside the stage", held.Modifiers)
	}

	blocked := trackerItem(t, resp, "issue", 32)
	if blocked.Stage != stagelabels.Excluded.Number() {
		t.Fatalf("blocked issue with the excluded stage = %d, want %d", blocked.Stage, stagelabels.Excluded.Number())
	}
	if !hasMod(blocked, modBlocked) {
		t.Fatalf("blocked issue modifiers %v, want blocked", blocked.Modifiers)
	}

	// A stale park the hold caught (the reconciler's 005 write still due)
	// still blanks: the guard passes only the excluded stage through.
	stale := trackerItem(t, resp, "issue", 33)
	if stale.Stage != 0 {
		t.Fatalf("held issue wearing a stale 045 = stage %d, want blanked", stale.Stage)
	}

	// The caption names the pipeline exit; the short word feeds the strip.
	caption, actor := stageTrackerCaption(stagelabels.Excluded, "held: hold", "", "issue", false, stagelabels.Record{}, false, 0, "")
	if !strings.HasPrefix(caption, "Out of the pipeline") || !strings.Contains(caption, "held: hold") || actor != "maintainer" {
		t.Fatalf("excluded caption = %q actor %q", caption, actor)
	}
	if got := stageTrackerShort(stagelabels.Excluded); got != "Out of the pipeline" {
		t.Fatalf("excluded short = %q", got)
	}

	// The payload's stage list carries the new stage, so the SPA can name it.
	found := false
	for _, st := range resp.Stages {
		if st.Number == stagelabels.Excluded.Number() {
			found = true
		}
	}
	if !found {
		t.Fatalf("the stage list does not carry %s", stagelabels.Excluded.Label())
	}
}

// The scanner band never offers an excluded issue: 005 is bookkeeping, and
// the lane's predicate resolves the stage exactly as the board does. The
// same issue at 010 is offered, so the pin is the stage, not the harness.
func TestScannerLaneDoesNotClaimExcludedStage(t *testing.T) {
	h := &ContributeWSHub{}
	now := time.Now()
	if h.scannerLaneClaimable("acme/console", map[string]any{
		"number": float64(31), "title": "Sidelined", "labels": []any{stagelabels.Excluded.Label()},
	}, now) {
		t.Fatal("an excluded issue was offered to the scanner lane")
	}
	if !h.scannerLaneClaimable("acme/console", map[string]any{
		"number": float64(32), "title": "Work", "labels": []any{stagelabels.Actionable.Label()},
	}, now) {
		t.Fatal("an actionable issue must stay scanner-claimable")
	}
}
