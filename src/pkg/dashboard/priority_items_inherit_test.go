package dashboard

import (
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#26447: a pull request takes the priority mark of the
// open issues it closes. The stage-tracker build works it out from the rows it
// already holds (a pull request row lists the issues it closes), writes it on
// the row, and keeps it for the lanes' classifier, so the board, the role-work
// lanes, the round-robin and the merge-train order give one answer.

func wantPriorityReasons(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s: reasons = %v, want %v", what, got, want)
	}
}

func priorityInheritRow(t *testing.T, items []StageTrackerItem, repo string, number int) StageTrackerItem {
	t.Helper()
	for _, it := range items {
		if it.Repo == repo && it.Number == number {
			return it
		}
	}
	t.Fatalf("no row for %s#%d", repo, number)
	return StageTrackerItem{}
}

// priorityInheritCloses is a pull request row's closing links to open issues
// that have a row of their own, as stageTrackerResolveLinkedPRs leaves them.
func priorityInheritCloses(numbers ...int) []StageTrackerLinkedIssue {
	var out []StageTrackerLinkedIssue
	for _, n := range numbers {
		out = append(out, StageTrackerLinkedIssue{Number: n, State: "open", Listed: true})
	}
	return out
}

func TestStageTrackerPullRequestTakesThePriorityOfTheIssueItCloses(t *testing.T) {
	s := priorityLaneServer(t)
	starAs(t, s, "olive", config.RoleOwner, "myorg/repo1#9")
	items := []StageTrackerItem{
		{Kind: "issue", Repo: "myorg/repo1", Number: 7, EndUserIssue: true},
		{Kind: "issue", Repo: "myorg/repo1", Number: 8, Labels: []string{"kind/bug"}},
		{Kind: "issue", Repo: "myorg/repo1", Number: 9},
		{Kind: "issue", Repo: "myorg/repo1", Number: 10, Labels: []string{"priority/critical-urgent"}},
		{Kind: "issue", Repo: "myorg/other", Number: 7, Labels: []string{"kind/bug"}},
		{Kind: "pr", Repo: "myorg/repo1", Number: 30, LinkedIssues: priorityInheritCloses(7)},
		{Kind: "pr", Repo: "myorg/repo1", Number: 31, LinkedIssues: priorityInheritCloses(8, 9)},
		{Kind: "pr", Repo: "myorg/repo1", Number: 32, LinkedIssues: []StageTrackerLinkedIssue{{Number: 7, State: "open", Listed: true, Via: ghpkg.PRLinkViaRefs}}},
		{Kind: "pr", Repo: "myorg/other", Number: 34, LinkedIssues: priorityInheritCloses(7)},
		{Kind: "pr", Repo: "myorg/repo1", Number: 35, LinkedIssues: []StageTrackerLinkedIssue{{Number: 99, State: "closed", StateReason: "completed"}}},
		{Kind: "pr", Repo: "myorg/repo1", Number: 36, Labels: []string{"priority/critical-urgent"}, LinkedIssues: priorityInheritCloses(7, 9)},
		{Kind: "pr", Repo: "myorg/repo1", Number: 37, LinkedIssues: priorityInheritCloses(10)},
	}
	s.stageTrackerApplyPriority(items)
	reasons := func(repo string, number int) []string {
		return priorityInheritRow(t, items, repo, number).PriorityReasons
	}
	endUser := []string{ghpkg.PriorityReasonEndUser}
	starred := []string{ghpkg.PriorityReasonStarred}
	high := []string{ghpkg.PriorityReasonHighPriority}

	wantPriorityReasons(t, "a pull request that closes an end-user issue", reasons("myorg/repo1", 30), endUser)
	wantPriorityReasons(t, "a pull request that closes two issues, one of them starred", reasons("myorg/repo1", 31), starred)
	wantPriorityReasons(t, "a pull request that closes a high-priority issue", reasons("myorg/repo1", 37), high)
	wantPriorityReasons(t, "a labelled pull request that closes an end-user issue and a starred issue", reasons("myorg/repo1", 36),
		[]string{ghpkg.PriorityReasonStarred, ghpkg.PriorityReasonEndUser, ghpkg.PriorityReasonHighPriority})
	wantPriorityReasons(t, "a pull request that only refers to a priority issue (Refs)", reasons("myorg/repo1", 32), nil)
	wantPriorityReasons(t, "a pull request that closes an ordinary issue with a priority issue's number in another repository", reasons("myorg/other", 34), nil)
	wantPriorityReasons(t, "a pull request whose only issue is closed and has no row", reasons("myorg/repo1", 35), nil)

	// The issue rows keep exactly their own reasons.
	wantPriorityReasons(t, "the end-user issue", reasons("myorg/repo1", 7), endUser)
	wantPriorityReasons(t, "the ordinary issue", reasons("myorg/repo1", 8), nil)
	wantPriorityReasons(t, "the starred issue", reasons("myorg/repo1", 9), starred)
	wantPriorityReasons(t, "the ordinary issue in the other repository", reasons("myorg/other", 7), nil)

	// Every other reader asks the lanes' classifier and gets the row's answer.
	prio := s.priorityClassifier()
	wantPriorityReasons(t, "the lanes' classifier for the pull request that closes an end-user issue", prio.Reasons(30, nil, false, "myorg/repo1"), endUser)
	lane := s.arrangeLanePriority([]clankerRoleWorkItem{
		{Repo: "myorg/repo1", Number: 40},
		{Repo: "myorg/repo1", Number: 30},
		{Repo: "myorg/repo1", Number: 32},
	})
	if got, want := laneNumbers(lane), []int{30, 40, 32}; !slices.Equal(got, want) {
		t.Fatalf("lane order = %v, want the inheriting pull request first %v", got, want)
	}
	if !lane[0].Priority || !slices.Equal(lane[0].PriorityReasons, endUser) {
		t.Fatalf("the lane row of #30 must say why it leads: %+v", lane[0])
	}
	if lane[1].Priority || lane[2].Priority {
		t.Fatalf("ordinary lane rows were marked: %+v", lane[1:])
	}
	if !s.rotationPriorityItem(prio, "myorg/repo1", 31, nil, false) {
		t.Fatalf("the round-robin must treat #31, which closes a starred issue, as a priority item")
	}
	if s.rotationPriorityItem(prio, "myorg/repo1", 32, nil, false) {
		t.Fatalf("the round-robin must not treat #32, which only refers to a priority issue, as a priority item")
	}
}

// The mark is worked out again on every build from the issues' own reasons. A
// pull request must not keep a mark its issue lost.
func TestPriorityInheritedMarkGoesWhenTheIssueLosesIt(t *testing.T) {
	s := priorityLaneServer(t)
	starAs(t, s, "olive", config.RoleOwner, "myorg/repo1#9")
	rows := func() []StageTrackerItem {
		return []StageTrackerItem{
			{Kind: "issue", Repo: "myorg/repo1", Number: 9},
			{Kind: "pr", Repo: "myorg/repo1", Number: 31, LinkedIssues: priorityInheritCloses(9)},
		}
	}
	first := rows()
	s.stageTrackerApplyPriority(first)
	wantPriorityReasons(t, "a pull request that closes a starred issue", first[1].PriorityReasons, []string{ghpkg.PriorityReasonStarred})

	if _, err := s.stars().Set("olive", "myorg/repo1#9", false); err != nil {
		t.Fatalf("remove the star: %v", err)
	}
	second := rows()
	s.stageTrackerApplyPriority(second)
	wantPriorityReasons(t, "after the star is removed, the issue", second[0].PriorityReasons, nil)
	wantPriorityReasons(t, "after the star is removed, the pull request", second[1].PriorityReasons, nil)
	wantPriorityReasons(t, "after the star is removed, the lanes' classifier", s.priorityClassifier().Reasons(31, nil, false, "myorg/repo1"), nil)
}

// Inheritance has no switch of its own: it follows hub.priority_items and the
// switch of each signal. A caller that spells the repository short finds the
// mark too, because every caller also asks with the canonical name.
func TestPriorityInheritedMarkFollowsTheSwitches(t *testing.T) {
	s := priorityLaneServer(t)
	rows := func() []StageTrackerItem {
		return []StageTrackerItem{
			{Kind: "issue", Repo: "myorg/repo1", Number: 7, EndUserIssue: true},
			{Kind: "pr", Repo: "myorg/repo1", Number: 30, LinkedIssues: priorityInheritCloses(7)},
		}
	}
	endUser := []string{ghpkg.PriorityReasonEndUser}

	on := rows()
	s.stageTrackerApplyPriority(on)
	wantPriorityReasons(t, "with the rule on the pull request takes the mark", on[1].PriorityReasons, endUser)
	if !s.rotationPriorityItem(s.priorityClassifier(), "repo1", 30, nil, false) {
		t.Fatalf("a caller that names the repository repo1 must find the mark the tracker stored for myorg/repo1")
	}

	no := false
	s.deps.Config.Hub.PriorityItems = &config.PriorityItemsConfig{EndUserIssues: &no}
	part := rows()
	s.stageTrackerApplyPriority(part)
	wantPriorityReasons(t, "with end_user_issues off, the pull request", part[1].PriorityReasons, nil)
	if s.rotationPriorityItem(s.priorityClassifier(), "repo1", 30, nil, false) {
		t.Fatalf("with end_user_issues off no lane may treat the pull request as a priority item")
	}

	s.deps.Config.Hub.PriorityItems = nil
	again := rows()
	s.stageTrackerApplyPriority(again)
	wantPriorityReasons(t, "with the defaults back, the pull request", again[1].PriorityReasons, endUser)

	s.deps.Config.Hub.PriorityItems = &config.PriorityItemsConfig{Enabled: &no}
	off := rows()
	s.stageTrackerApplyPriority(off)
	wantPriorityReasons(t, "with the rule off, the pull request", off[1].PriorityReasons, nil)
	wantPriorityReasons(t, "with the rule off, the lanes' classifier", s.priorityClassifier().Reasons(30, nil, false, "repo1", "myorg/repo1"), nil)

	// Turning the rule back on must not bring back marks from before it was
	// turned off: the next tracker build works them out again.
	s.deps.Config.Hub.PriorityItems = nil
	wantPriorityReasons(t, "after the rule comes back and before the next tracker build, the lanes' classifier", s.priorityClassifier().Reasons(30, nil, false, "repo1", "myorg/repo1"), nil)
}

// The merge order counts a pull request's age from the oldest open issue it
// closes; an issue it only refers to does not count (hivecommons/hive#28277).
func TestPullRequestTakesTheAgeOfTheIssueItCloses(t *testing.T) {
	s := priorityLaneServer(t)
	old, older, oldest := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.stageTrackerApplyPriority([]StageTrackerItem{
		{Kind: "issue", Repo: "myorg/repo1", Number: 1, CreatedAt: &old},
		{Kind: "issue", Repo: "myorg/repo1", Number: 2, CreatedAt: &older},
		{Kind: "issue", Repo: "myorg/repo1", Number: 3, CreatedAt: &oldest},
		{Kind: "pr", Repo: "myorg/repo1", Number: 21, LinkedIssues: []StageTrackerLinkedIssue{{Number: 1}, {Number: 2}, {Number: 3, Via: "reference"}}},
		{Kind: "pr", Repo: "myorg/repo1", Number: 22},
	})
	c := s.priorityClassifier()
	if got := c.IssueOpened(21, "myorg/repo1"); !got.Equal(older) {
		t.Fatalf("age of #21 counts from %v, want %v", got, older)
	}
	if got := c.IssueOpened(22, "myorg/repo1"); !got.IsZero() {
		t.Fatalf("#22 closes no issue, yet its age counts from %v", got)
	}
}
