package dashboard

import (
	"slices"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#29179: what a blocked item waits for is handed out first,
// on the board and on the lanes alike, and so is the pull request that closes it.
func TestStageTrackerWhatABlockedItemWaitsForIsHandedOutFirst(t *testing.T) {
	s := priorityLaneServer(t)
	items := []StageTrackerItem{
		{Kind: "issue", Repo: "myorg/repo1", Number: 1, BlockedOn: []string{"myorg/repo1#2"}},
		// The middle of a chain: it is waited for, and it waits.
		{Kind: "issue", Repo: "myorg/repo1", Number: 2, BlockedOnPR: &StageTrackerBlockedOnPR{Repo: "myorg/other", Number: 30}},
		{Kind: "pr", Repo: "myorg/other", Number: 30},
		{Kind: "pr", Repo: "myorg/repo1", Number: 31, LinkedIssues: priorityInheritCloses(2)},
		// A person stopped #3, so nothing is hurried for it.
		{Kind: "issue", Repo: "myorg/repo1", Number: 3, OnHold: true, BlockedOn: []string{"myorg/repo1#4"}},
		{Kind: "issue", Repo: "myorg/repo1", Number: 4},
	}
	s.stageTrackerApplyPriority(items)
	unblocks := []string{ghpkg.PriorityReasonUnblocks}
	for _, tc := range []struct {
		repo   string
		number int
		want   []string
	}{
		{"myorg/repo1", 1, nil},
		{"myorg/repo1", 2, unblocks},
		{"myorg/other", 30, unblocks},
		{"myorg/repo1", 31, unblocks},
		{"myorg/repo1", 4, nil},
	} {
		wantPriorityReasons(t, ghpkg.PriorityItemKey(tc.repo, tc.number), priorityInheritRow(t, items, tc.repo, tc.number).PriorityReasons, tc.want)
	}
	lane := s.arrangeLanePriority([]clankerRoleWorkItem{
		{Repo: "myorg/repo1", Number: 4},
		{Repo: "myorg/repo1", Number: 2},
	})
	if got, want := laneNumbers(lane), []int{2, 4}; !slices.Equal(got, want) {
		t.Fatalf("lane order = %v, want the blocker first %v", got, want)
	}

	// The mark goes with the block.
	free := []StageTrackerItem{{Kind: "issue", Repo: "myorg/repo1", Number: 1}, {Kind: "issue", Repo: "myorg/repo1", Number: 2}}
	s.stageTrackerApplyPriority(free)
	wantPriorityReasons(t, "nothing waits for it any more", free[1].PriorityReasons, nil)
	wantPriorityReasons(t, "the lanes' classifier", s.priorityClassifier().Reasons(2, nil, false, "myorg/repo1"), nil)
}

func TestStageTrackerBlockerWorkNamesAHold(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	got := stageTrackerBlockerWork("#28656", StageTrackerItem{Kind: "issue", Number: 28656, OnHold: true}, now)
	if want := "#28656 is on hold, and stays there until a person releases it."; got != want {
		t.Fatalf("blocker line = %q, want %q", got, want)
	}
}
