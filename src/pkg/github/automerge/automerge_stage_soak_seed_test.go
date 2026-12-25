package automerge

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// restart drops what a hive restart drops: the soak times and the stage
// tracker are in memory, the stage store is on disk.
func (s *soakRestartStage) restart() {
	s.e.contributorSoak = NewContributorSoakTracker()
	s.e.stageTracker = NewStageTracker()
}

// The hive's own label writes start new check runs on the head in a
// repository whose workflows listen for label events. A restart after that
// must keep the soak's recorded start instead of measuring it from the newest
// run, which sent soaked PRs from 090 back to 060 (hivecommons/hive#26777).
func TestHumanRouteSoakSurvivesRestartAfterLabelRuns(t *testing.T) {
	greenAt := time.Date(2026, 11, 20, 10, 18, 0, 0, time.UTC)
	s, closeAPI := newSoakRestartStage(t, &greenAt)
	defer closeAPI()

	s.sweep(t, "role/untrusted", "stage/090-ready-for-human-merge")
	if got := stageOf(t, s.store, 9); got != stagelabels.ReadyForHumanMerge {
		t.Fatalf("before the second restart: stage = %v, want 090", got)
	}

	// A label event starts a check run on the same head, then the hive restarts.
	soakStart := greenAt
	s.clock.at = s.clock.at.Add(humanChecksTTL)
	greenAt = s.clock.at.Add(-5 * time.Minute)
	s.restart()
	s.sweep(t, "role/untrusted", "stage/090-ready-for-human-merge")
	if got := stageOf(t, s.store, 9); got != stagelabels.ReadyForHumanMerge {
		t.Fatalf("after the second restart: stage = %v, want 090 (the head's checks passed two hours ago)", got)
	}
	if first, ok := s.e.contributorSoak.FirstGreen("acme", "widget", 9, "sha"); !ok || !first.Equal(soakStart) {
		t.Fatalf("soak start = %v ok=%v, want the recorded %v", first, ok, soakStart)
	}
}

// The recorded start belongs to one head. A head the record does not name
// still soaks from when its checks went green.
func TestSoakRecordOfAnotherHeadIsNotReused(t *testing.T) {
	greenAt := time.Date(2026, 11, 20, 10, 18, 0, 0, time.UTC)
	s, closeAPI := newSoakRestartStage(t, &greenAt)
	defer closeAPI()
	s.sweep(t, "role/untrusted")

	s.store.NoteSoak(stageKey("acme", "widget", 9), "another-head", greenAt, 30*time.Minute)
	s.clock.at = s.clock.at.Add(humanChecksTTL)
	greenAt = s.clock.at.Add(-5 * time.Minute)
	s.restart()
	s.sweep(t, "role/untrusted")
	if got := stageOf(t, s.store, 9); got != stagelabels.Reviewed {
		t.Fatalf("stage = %v, want 060: the recorded soak is another head's", got)
	}
	if first, ok := s.e.contributorSoak.FirstGreen("acme", "widget", 9, "sha"); !ok || !first.Equal(greenAt) {
		t.Fatalf("soak start = %v ok=%v, want %v from the check run", first, ok, greenAt)
	}
}
