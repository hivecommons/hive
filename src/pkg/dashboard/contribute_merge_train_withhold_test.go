package dashboard

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#26263: base-only rework of a merge-train member waiting
// its turn is withheld from the role-work lanes with the merge-train reason
// and offered the moment it is no longer waiting; a member with a problem of
// its own, and a conflicting pull request in no train, are offered exactly
// as today.

// trainWithholdTestServer builds the lane's live shape around three 072
// rows: one the train ejected on this head for a base conflict (withheld),
// one ejected with a red check of its own (offered), and one conflicting
// with no train at all (offered as today).
func trainWithholdTestServer(t *testing.T) *Server {
	t.Helper()
	s := localClankerTestServer(t)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	store := stagelabels.NewStore("", func() time.Time { return now })
	s.stageStore = store
	s.deps.OwnerLogin = func(login string) bool { return login == "clubanderson" }
	s.presenceLookup = func(string) (automerge.ContributorPresence, bool) {
		return automerge.ContributorPresence{}, false
	}
	s.contributeHub = &ContributeWSHub{server: s, logger: s.logger}
	status := minimalPayload()
	status.HiveID = "hive"
	status.Repos = []FrontendRepo{{
		Name: "hive", Full: "hivecommons/hive",
		OpenPrs: []any{
			FrontendPR{PullRequest: ghpkg.PullRequest{Number: 26300, Title: "train member, base only", Author: "clubanderson", HeadSHA: "fff", Labels: []string{"stage/072-returned-to-contributor", "author/clanker"}}},
			FrontendPR{PullRequest: ghpkg.PullRequest{Number: 26301, Title: "train member, red check", Author: "clubanderson", HeadSHA: "ggg", Labels: []string{"stage/072-returned-to-contributor", "author/clanker"}}},
			FrontendPR{PullRequest: ghpkg.PullRequest{Number: 26302, Title: "no train", Author: "clubanderson", HeadSHA: "hhh", Labels: []string{"stage/072-returned-to-contributor", "author/clanker"}}},
		},
	}}
	seed := func(n int, head, reason string, eject bool) {
		key := stagelabels.Key("hivecommons/hive", n)
		store.Observe(key, stagelabels.ReturnedToContributor, reason)
		if eject {
			store.NoteTrainEjected(key, head, "conflicting", now)
		}
	}
	seed(26300, "fff", "conflicting", true)
	seed(26301, "ggg", "check-failing:unit", true)
	seed(26302, "hhh", "conflicting", false)
	s.UpdateStatus(status)
	return s
}

func TestRoleWorkWithholdsWaitingTrainMemberRework(t *testing.T) {
	s := trainWithholdTestServer(t)
	items, withheld, _, _ := s.clankerUnclaimedItems(context.Background(), "scanner", 0)
	offered := map[int]bool{}
	for _, it := range items {
		offered[it.Number] = true
	}
	var row *clankerRoleWorkWithheld
	for i, w := range withheld {
		if w.Number == 26300 {
			row = &withheld[i]
		}
	}
	if row == nil {
		t.Fatalf("#26300 not withheld; withheld=%+v items=%+v", withheld, items)
	}
	if row.Reason != withheldReasonMergeTrain || row.Filtered != filterExcluded {
		t.Fatalf("#26300 withheld = %+v, want reason %q / filtered %q", row, withheldReasonMergeTrain, filterExcluded)
	}
	if row.Short != "merge train · rebased when it reaches the front" {
		t.Fatalf("#26300 short = %q", row.Short)
	}
	if offered[26300] {
		t.Fatal("#26300 was offered while withheld as a waiting train member")
	}
	// A member with a problem of its own, and a conflicting PR in no train,
	// are offered exactly as today (the issue's rule 2 and negative case).
	for _, n := range []int{26301, 26302} {
		if !offered[n] {
			t.Fatalf("#%d not offered; items=%+v withheld=%+v", n, items, withheld)
		}
	}
}

// The fix queue's items get the same withhold: a base-only item whose pull
// request waits in a train never reaches a worker, while an item with a
// failing check of its own does.
func TestFixLaneWithholdsWaitingTrainMemberRework(t *testing.T) {
	s := trainWithholdTestServer(t)
	// #26302 (no train) and #26301 (own problem) are already offered as
	// author-owned rework; queue fix items for them and for #26300 to pin
	// the fix lane's own reading.
	s.contributeHub.fixQueue().Enqueue("", fixqueue.Item{
		Repo: "hivecommons/hive", Number: 26300, HeadSHA: "fff",
		Title: "fix item", Cause: fixqueue.Cause{Signature: "conflicting"},
	})
	s.contributeHub.fixQueue().Enqueue("", fixqueue.Item{
		Repo: "hivecommons/hive", Number: 26301, HeadSHA: "ggg",
		Title: "fix item", Cause: fixqueue.Cause{Check: "unit", Signature: "check-failing:unit"},
	})
	items, withheld, _, _ := s.clankerUnclaimedItems(context.Background(), "scanner", 0)
	offered := map[int]bool{}
	for _, it := range items {
		offered[it.Number] = true
	}
	if offered[26300] {
		t.Fatalf("#26300 fix item offered; items=%+v", items)
	}
	var row *clankerRoleWorkWithheld
	for i, w := range withheld {
		if w.Number == 26300 {
			row = &withheld[i]
		}
	}
	if row == nil || row.Reason != withheldReasonMergeTrain {
		t.Fatalf("#26300 fix item not withheld with %q: %+v", withheldReasonMergeTrain, withheld)
	}
	if !offered[26301] {
		t.Fatalf("#26301 (a failing check of its own) must stay offered; items=%+v", items)
	}
}

// The claim-time re-check refuses what the listing withholds.
func TestAuthorOwnedClaimRefusesWaitingTrainMember(t *testing.T) {
	s := trainWithholdTestServer(t)
	for _, n := range []int{26300, 26302} {
		_, ok := s.claimInAuthorOwnedReworkLane(context.Background(), "scanner", "hivecommons/hive", n)
		want := n != 26300
		if ok != want {
			t.Fatalf("claim(%d) = %v, want %v", n, ok, want)
		}
	}
}

// The offer order prefers work outside every train: within one priority
// tier, rework whose files a pull request already in flight carries ranks
// after independent work, whatever the ages (the issue's rule 3).
func TestUnclaimedOrderPrefersWorkOutsideTrains(t *testing.T) {
	items := []clankerRoleWorkItem{
		{Source: clankerLaneSourceFixCI, Repo: "hivecommons/hive", Number: 26300, PriorityTier: prPriorityTier, AgeMinutes: 100, OverlapsOpenPR: true},
		{Source: clankerLaneSourceFixCI, Repo: "hivecommons/hive", Number: 26302, PriorityTier: prPriorityTier, AgeMinutes: 5},
	}
	sortUnclaimedItems(items)
	if items[0].Number != 26302 || items[1].Number != 26300 {
		t.Fatalf("order = [%d, %d], want the independent item first however young", items[0].Number, items[1].Number)
	}
	// The demotion never crosses a priority tier.
	items = []clankerRoleWorkItem{
		{Source: clankerLaneSourceIssue, Repo: "hivecommons/hive", Number: 26310, PriorityTier: prPriorityTier, AgeMinutes: 5, EndUser: true},
		{Source: clankerLaneSourceFixCI, Repo: "hivecommons/hive", Number: 26311, PriorityTier: 0, AgeMinutes: 100, OverlapsOpenPR: true},
	}
	sortUnclaimedItems(items)
	if items[0].Number != 26311 {
		t.Fatalf("tier-crossing order = [%d, %d], want the higher tier first even when it overlaps", items[0].Number, items[1].Number)
	}
}

// A tracker row's in-flight-files mark: a merge-train seat or the overlap
// hint carries it; a row short of the queue that overlaps nothing does not.
func TestStageTrackerRowOverlapsOpenPR(t *testing.T) {
	if !stageTrackerRowOverlapsOpenPR(StageTrackerItem{Overlap: &StageTrackerOverlap{}}) {
		t.Fatal("an overlap hint must mark the row's files in flight")
	}
	if !stageTrackerRowOverlapsOpenPR(StageTrackerItem{MergeTrain: &StageTrackerMergeTrain{State: MergeGateStateQueuedBehind}}) {
		t.Fatal("a merge-train seat must mark the row's files in flight")
	}
	if stageTrackerRowOverlapsOpenPR(StageTrackerItem{}) {
		t.Fatal("a row that overlaps nothing carries no mark")
	}
}
