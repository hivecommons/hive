package dashboard

import (
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// needs-triage on a covered or claimed issue is reported as a stale label
// the reconciler removes on its next pass, except where the reconciler
// leaves it: an issue the reporter-trust gate still holds (bucket
// reporter_triage, at 040 under a covering PR but still awaiting triage),
// and an issue on which the hive yielded the label to another writer
// (hivecommons/hive#18387). A claimed issue with neither keeps the stale
// chip.
func TestStageTracker_NeedsTriageNotStaleWhereTheHiveLeavesIt(t *testing.T) {
	const gated, yielded, claimed = 31, 32, 33
	now := time.Date(2026, 11, 29, 14, 0, 0, 0, time.UTC)
	s := newTestServer()
	store := stagelabels.NewStore("", func() time.Time { return now })
	s.stageStore = store
	store.Observe(stagelabels.Key("acme/console", gated), stagelabels.CoveredByPR, "open PR #41 covers it")
	store.Observe(stagelabels.Key("acme/console", yielded), stagelabels.CoveredByPR, "open PR #42 covers it")
	store.NoteTriageCleared(stagelabels.Key("acme/console", yielded), now.Add(-time.Hour))
	if !store.MarkTriageClearYielded(stagelabels.Key("acme/console", yielded)) {
		t.Fatal("yield not recorded")
	}
	store.Observe(stagelabels.Key("acme/console", claimed), stagelabels.Claimed, "live issue claim")
	status := minimalPayload()
	status.HiveID = "hv-test"
	status.Repos = []FrontendRepo{{
		Name: "console", Full: "acme/console",
		ActionableIssues: []any{
			github.Issue{Number: yielded, Title: "Covered, label yielded", Author: "alice", AuthorIsHuman: true, Labels: []string{stagelabels.CoveredByPR.Label(), "needs-triage"}},
			github.Issue{Number: claimed, Title: "Claimed", Author: "alice", AuthorIsHuman: true, Labels: []string{stagelabels.Claimed.Label(), "needs-triage"}},
		},
		NonActionableIssues: []any{
			github.RepoWorkIssue{Repo: "acme/console", Number: gated, Title: "Covered, held by the gate", Author: "newcomer", AuthorIsHuman: true,
				Labels: []string{stagelabels.CoveredByPR.Label(), "needs-triage"}, CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
				Bucket: "reporter_triage", Reason: "Awaiting maintainer triage label"},
		},
	}}
	s.UpdateStatus(status)
	resp := s.buildStageTracker(s.status, store, now)
	for _, c := range []struct {
		number int
		stage  int
		stale  bool
	}{
		{gated, trackerNumberCoveredByPR, false},
		{yielded, trackerNumberCoveredByPR, false},
		{claimed, trackerNumberClaimed, true},
	} {
		it := trackerItem(t, resp, "issue", c.number)
		if it.Stage != c.stage {
			t.Fatalf("#%d stage = %d, want %d", c.number, it.Stage, c.stage)
		}
		if got := slices.Contains(it.StaleLabels, modNeedsTriage); got != c.stale {
			t.Fatalf("#%d stale_labels = %v, want needs-triage stale=%v", c.number, it.StaleLabels, c.stale)
		}
	}
}
