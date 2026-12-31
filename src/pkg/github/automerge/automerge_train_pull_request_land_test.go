package automerge

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// hivecommons/hive#28243: a train lands on a base other writers also merge
// into. Four trains in a row were closed for merges that touched none of
// their files.

// trainPRLandFiles, when set, makes trainPRTestServer answer file lists:
// "base" is what the base gained since the train was built, "train" what the
// train changes, and a number what that pull request changes.
var trainPRLandFiles map[string][]string

func trainPRLandFileList(names []string) []map[string]any {
	out := []map[string]any{}
	for _, n := range names {
		out = append(out, map[string]any{"filename": n, "status": "modified"})
	}
	return out
}

// trainPRLandCompare answers base...train and merge-base...base.
func trainPRLandCompare(path string) map[string]any {
	if strings.HasSuffix(path, "...main") {
		return map[string]any{"status": "ahead", "ahead_by": 1, "total_commits": 1, "files": trainPRLandFileList(trainPRLandFiles["base"])}
	}
	return map[string]any{
		"status": "diverged", "ahead_by": 2, "behind_by": 1,
		"merge_base_commit": map[string]string{"sha": trainPRSHA(1)}, "files": trainPRLandFileList(trainPRLandFiles["train"]),
	}
}

func trainPRLandServe(t *testing.T, c *Engine, skipDisjoint bool, files map[string][]string) {
	t.Helper()
	trainPRLandFiles = files
	t.Cleanup(func() { trainPRLandFiles = nil })
	policy := DefaultMergeTrainPolicy
	policy.SkipDisjointRefresh = skipDisjoint
	c.mergeTrainPolicy = func() MergeTrainPolicy { return policy }
}

func TestTrainPRSurvivesOnlyAHarmlessBaseMove(t *testing.T) {
	for name, tc := range map[string]struct {
		skipDisjoint bool
		base         string
		lands        bool
	}{
		"a merge that shares no file":       {true, "other.go", true},
		"the owner's switch is off":         {false, "other.go", false},
		"a merge that shares a file":        {true, "a.go", false},
		"a merge that changes dependencies": {true, "go.mod", false},
	} {
		t.Run(name, func(t *testing.T) {
			c, fake, plan, front, number := trainPRReconcileFixture(t, trainPRGreen, 10, 11)
			trainPRLandServe(t, c, tc.skipDisjoint, map[string][]string{"train": {"a.go", "b.go"}, "base": {tc.base}})
			fake.baseTip = trainPRSHA(2)
			if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
				t.Fatalf("reconcile: %v", err)
			}
			if landed := slices.Contains(fake.merged, number); landed != tc.lands {
				t.Fatalf("merged = %v closed = %v, want landed = %v", fake.merged, fake.closed, tc.lands)
			}
			if voided := slices.Contains(fake.closed, number); voided == tc.lands {
				t.Fatalf("closed = %v, want voided = %v", fake.closed, !tc.lands)
			}
		})
	}
}

func TestTrainPRLetsADisjointPullRequestMergeBesideIt(t *testing.T) {
	for name, tc := range map[string]struct {
		skipDisjoint, bypassed bool
		own                    string
		beside                 bool
	}{
		"shares no file":                      {true, false, "other.go", true},
		"the owner's switch is off":           {false, false, "other.go", false},
		"shares a file with a member":         {true, false, "b.go", false},
		"changes dependencies":                {true, false, "go.mod", false},
		"skipped its own refresh for a train": {true, true, "other.go", false},
	} {
		t.Run(name, func(t *testing.T) {
			c, fake, plan, _, _ := trainPRReconcileFixture(t, trainPRPending, 10, 11)
			trainPRLandServe(t, c, tc.skipDisjoint, map[string][]string{"10": {"a.go"}, "11": {"b.go"}, "99": {tc.own}})
			if tc.bypassed {
				plan.trainPRBypassed = map[int]bool{99: true}
			}
			outsider := trainPRMemberPR(99, trainPRSHA(99))
			outsider.Base = &gh.PullRequestBranch{Ref: gh.Ptr("main"), SHA: gh.Ptr(fake.baseTip)}
			reason, err := c.tryTrainPullRequest(trainPRContext(plan, 99), outsider)
			if err != nil {
				t.Fatalf("routing: %v", err)
			}
			if (reason == "") != tc.beside || (!tc.beside && !strings.HasPrefix(reason, "train-pr:open#")) {
				t.Fatalf("reason = %q, want merged beside the train = %v", reason, tc.beside)
			}
			if tc.bypassed {
				return
			}
			// A refresh slot owner's turn reaches the merge point with no
			// lane plan and gets the same answer.
			outsider.Base.Repo = &gh.Repository{Name: gh.Ptr("widget"), FullName: gh.Ptr("acme/widget"), Owner: &gh.User{Login: gh.Ptr("acme")}}
			reason, err = c.tryTrainPullRequest(t.Context(), outsider)
			if err != nil || (reason == "") != tc.beside {
				t.Fatalf("without a plan: reason/err = %q/%v, want merged beside the train = %v", reason, err, tc.beside)
			}
		})
	}
	t.Run("a member never does", func(t *testing.T) {
		c, _, plan, front, _ := trainPRReconcileFixture(t, trainPRPending, 10, 11)
		trainPRLandServe(t, c, true, map[string][]string{"10": {"a.go"}, "11": {"b.go"}})
		if reason, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil || !strings.HasPrefix(reason, "train-pr:open#") {
			t.Fatalf("reason/err = %q/%v, want the member parked", reason, err)
		}
	})
}

// trainPRSiblingPlanFixture builds a lane plan whose one group on main
// seats the given numbers in order, every member marked TrainPR — the
// served bases' rule: ready members form one group whatever they touch —
// with the file list files names per number. The first number is the front.
func trainPRSiblingPlanFixture(files map[string][]string, numbers ...int) *mergeTrainPlan {
	seated := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	var members []mergeTrainMember
	for i, n := range numbers {
		members = append(members, mergeTrainMember{
			Number: n, Base: "main", Head: "b", HeadSHA: trainPRSHA(n), Files: files[strconv.Itoa(n)],
			MergeableState: "clean", Readiness: mergeTrainReadinessReady, TrainPR: true,
			SeatedSince: seated.Add(time.Duration(i) * time.Minute),
		})
	}
	groups := groupMergeTrains(members)
	plan := &mergeTrainPlan{lane: stageLaneTrusted, displayRepo: "acme/widget", owner: "acme", repo: "widget", groups: groups, byNumber: map[int]*mergeTrainGroup{}}
	for _, g := range groups {
		for _, n := range g.Order {
			plan.byNumber[n] = &g
		}
	}
	return plan
}

// hivecommons/hive#28944: the lands-beside question is asked at the
// sibling's place in the lane, not only at the merge point. On a served
// base the ready members form one group whatever they touch and the open
// train's own members ride it with their landable park reason, so the
// front is often one the open train holds; every ready pull request behind
// it waited for the whole train although its merge would not have
// disturbed the proof.
func TestTrainPRSiblingsThatShareNothingWithTheOpenTrainMergeBesideIt(t *testing.T) {
	for name, tc := range map[string]struct {
		own      string
		bypassed bool
		parks    bool
	}{
		"shares no file with the train":       {"other.go", false, false},
		"shares a file with a member":         {"b.go", false, true},
		"changes dependencies":                {"go.mod", false, true},
		"skipped its own refresh for a train": {"other.go", true, true},
	} {
		t.Run(name, func(t *testing.T) {
			c, fake, _, _, number := trainPRReconcileFixture(t, trainPRPending, 10, 11)
			trainPRLandServe(t, c, true, map[string][]string{"10": {"a.go"}, "11": {"b.go"}, "99": {tc.own}})
			// The lane's group seats the open train's own front (#10, which
			// the session holds) and, behind it, the ready #99.
			plan := trainPRSiblingPlanFixture(map[string][]string{"10": {"a.go"}, "99": {tc.own}}, 10, 99)
			if tc.bypassed {
				plan.trainPRBypassed = map[int]bool{99: true}
			}
			if g, ok := plan.group(99); !ok || g.Front() != 10 {
				t.Fatalf("group = %+v, want #10 in front of the sibling", g)
			}
			sibling := trainPRMemberPR(99, trainPRSHA(99))
			if parks := c.mergeTrainParksSibling(trainPRContext(plan, 99), plan, sibling); parks != tc.parks {
				t.Fatalf("parksSibling = %v, want %v", parks, tc.parks)
			}
			if tc.parks {
				return
			}
			// Handed to the lane's normal path, the sibling passes every
			// gate again and the merge point lets it merge beside the train.
			reason, err := c.tryTrainPullRequest(trainPRContext(plan, 99), sibling)
			if err != nil || reason != "" {
				t.Fatalf("reason/err = %q/%v, want the sibling to merge beside train #%d", reason, err, number)
			}
			if slices.Contains(fake.closed, number) || slices.Contains(fake.merged, number) {
				t.Fatalf("closed = %v merged = %v: the sibling disturbed the open train", fake.closed, fake.merged)
			}
		})
	}
	// A member of the open train never leaves its place for this, front or
	// sibling.
	t.Run("a member never does", func(t *testing.T) {
		c, _, _, _, number := trainPRReconcileFixture(t, trainPRPending, 10, 11)
		trainPRLandServe(t, c, true, map[string][]string{"10": {"a.go"}, "11": {"b.go"}})
		plan := trainPRSiblingPlanFixture(map[string][]string{"10": {"a.go"}, "11": {"b.go"}}, 10, 11)
		if parks := c.mergeTrainParksSibling(trainPRContext(plan, 11), plan, trainPRMemberPR(11, trainPRSHA(11))); !parks {
			t.Fatalf("member #11 left its place behind the front of train #%d", number)
		}
	})
}

func TestTrainPRConflictingMemberDoesNotStopTheOnesBehindIt(t *testing.T) {
	c, fake := trainPRFixture(t, trainPRAllGreen)
	fake.conflictHeads[trainPRSHA(11)] = true
	plan, front := trainPRPlanFixture(10, 11, 12)
	trainPRSeedMembers(fake, 10, 11, 12)
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("build: %v", err)
	}
	s := c.trainPRSessionFor(trainPRSessionKey("acme", "widget", "main"))
	if s == nil || len(s.Members) != 2 || s.Members[1].PR != 12 {
		t.Fatalf("session = %+v, want 10 and 12", s)
	}
}

// The App may not push one member's workflow change: that member leaves, and
// the base is not put in a cooldown for it.
func TestTrainPRWorkflowRefusalCostsOnlyThatMember(t *testing.T) {
	c, fake := trainPRFixture(t, trainPRAllGreen)
	fake.workflowHeads = map[string]bool{trainPRSHA(11): true}
	plan, front := trainPRPlanFixture(10, 11, 12)
	trainPRSeedMembers(fake, 10, 11, 12)
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("build: %v", err)
	}
	s := c.trainPRSessionFor(trainPRSessionKey("acme", "widget", "main"))
	if s == nil || len(s.Members) != 2 || s.Members[1].PR != 12 {
		t.Fatalf("session = %+v, want 10 and 12", s)
	}
	if !c.trainPRServesBase("acme", "widget", "main") {
		t.Fatal("the base is cooling down for one member's workflow change")
	}
}

// The train branch runs its workflows with the repository's secrets, so a
// fork's pull request does not ride and keeps its own refresh.
func TestTrainPRForkDoesNotRide(t *testing.T) {
	c, fake := trainPRFixture(t, trainPRAllGreen)
	plan, front := trainPRPlanFixture(10, 11, 12)
	trainPRSeedMembers(fake, 10, 11, 12)
	g, _ := plan.group(11)
	m := g.members[11]
	m.Fork = true
	g.members[11] = m
	if c.trainPRBypassCurrentBase(trainPRContext(plan, 11), "acme", "widget", "main", 11) {
		t.Fatal("a fork's pull request skipped its refresh for a train it cannot ride")
	}
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("build: %v", err)
	}
	s := c.trainPRSessionFor(trainPRSessionKey("acme", "widget", "main"))
	if s == nil || len(s.Members) != 2 || s.Members[0].PR != 10 || s.Members[1].PR != 12 {
		t.Fatalf("session = %+v, want 10 and 12", s)
	}
	fork := trainPRMemberPR(11, trainPRSHA(11))
	fork.Head.Repo = &gh.Repository{FullName: gh.Ptr("somebody/widget"), Fork: gh.Ptr(true)}
	fork.Base.Repo = &gh.Repository{FullName: gh.Ptr("acme/widget")}
	fake.prs[11] = fork
	if ok, reason, err := c.trainPRMemberEligible(t.Context(), plan, trainPRMemberRef{PR: 11, Head: trainPRSHA(11)}); err != nil || ok || reason != trainPRMemberFork {
		t.Fatalf("eligible=%v reason=%q err=%v, want the fork refused on the fresh read", ok, reason, err)
	}
}

// A pass that found the merge guard busy evaluated nothing, so the head
// stays as ready as the last pass that did look found it.
func TestTrainPRBusyMergeGuardKeepsTheVerdict(t *testing.T) {
	c, _, prs := trainPRSeatFixture(t, true)
	c.noteMergeTrainOutcome(stageLaneTrusted, "acme", "widget", 60, "sha60", basePreparationSlotsInUse)
	c.noteMergeTrainOutcome(stageLaneTrusted, "acme", "widget", 61, "sha61", basePreparationSlotsInUse)
	c.noteMergeTrainOutcome(stageLaneTrusted, "acme", "widget", 61, "sha61", "base-refresh:merge-guard")
	if g, ok := trainPRSeatPlan(c, prs).group(60); !ok || !slices.Equal(g.Order, []int{60, 61}) {
		t.Fatalf("train = %+v, want 60 and 61", g)
	}
	// It says nothing about another head.
	c.noteMergeTrainOutcome(stageLaneTrusted, "acme", "widget", 61, "moved", "base-refresh:merge-guard")
	if _, ok := c.mergeTrainVerdictFor(stageLaneTrusted, "acme", "widget", 61, "moved"); ok {
		t.Fatal("a busy guard gave a head nobody evaluated a verdict")
	}
}
