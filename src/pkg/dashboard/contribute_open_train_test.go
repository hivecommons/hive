package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#26761: a push to a member of an open train pull request
// voids it, so the rework lane does not offer one.
func TestOpenTrainMemberIsNotOfferedAsRework(t *testing.T) {
	const head = "abc"
	s, _ := hiveReworkTestServer(t, nil)
	now := time.Now()
	ci := stageTrackerCIActivity(github.PullRequest{HeadSHA: head, CIActivity: &github.PRCIActivity{
		Head: head, Source: "github-check-runs", ObservedAt: &now,
		Checks: []github.PRActivityCheck{{Name: "lint", State: "completed", Conclusion: "failure", Head: head}}}}, now)
	it := StageTrackerItem{Kind: "pr", Repo: oneFixerRepo, Number: 27000, Author: hiveReworkBot, AuthorKind: authorKindHive,
		Head: head, Stage: stagelabels.Fixing.Number(), CIActivity: ci}
	verdict := func() authorOwnedLaneVerdict {
		return s.authorOwnedReworkLaneVerdict(it, "scanner", s.stageTrackerPresence(), s.clankerLaneClaims())
	}
	if v := verdict(); !v.admitted {
		t.Fatalf("verdict %+v, want the red row admitted before any train", v)
	}
	repo := s.canonicalLaneRepo(oneFixerRepo)
	s.deps.GHClient.SetOpenTrain(repo, "main", 500, map[int]string{27000: head})
	if v := verdict(); v.admitted || v.withheldReason != withheldReasonInFlight || v.detail != openTrainHoldDetail(500) {
		t.Fatalf("verdict %+v, want it withheld for the open train", v)
	}
	s.deps.GHClient.SetOpenTrain(repo, "main", 0, nil)
	if v := verdict(); !v.admitted {
		t.Fatalf("verdict %+v, want it offered again after the train closed", v)
	}
}

// The board's hover says when a row stands in line; the chevron's words do not
// change.
func TestSimpleRowSaysItStandsInTheTrainLine(t *testing.T) {
	if !stageTrackerInTrainLine([]string{"lgtm", "approved", github.TrainTideHoldLabel}) || stageTrackerInTrainLine([]string{"lgtm", "approved"}) {
		t.Fatal("the row's place in line must follow the hive's own label")
	}
}
