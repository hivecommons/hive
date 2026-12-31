package automerge

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	hgithub "github.com/hivecommons/hive/pkg/github"
)

const testPartnerWait = 10 * time.Minute

// trainLineTransport is the labelling pass's transport with the hold label's
// writes, in one ordered record.
type trainLineTransport struct {
	*selfSatisfyTransport
	holds []string
}

func (t *trainLineTransport) AddLabelsFresh(_ context.Context, _ string, _ int, labels ...string) error {
	t.holds = append(t.holds, "add:"+strings.Join(labels, ","))
	return nil
}

func (t *trainLineTransport) RemoveLabelsFresh(_ context.Context, _ string, _ int, labels ...string) error {
	t.holds = append(t.holds, "remove:"+strings.Join(labels, ","))
	return nil
}

// trainLinePass is the labelling pass over one ready pull request on a base
// trains land (or not, with on false).
func trainLinePass(t *testing.T, on bool, spec selfSatisfyPRSpec) (*Engine, *trainLineTransport, func(time.Duration)) {
	t.Helper()
	engine, inner, _, _ := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{spec}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
	tr := &trainLineTransport{selfSatisfyTransport: inner}
	engine.transport = tr
	engine.trainPullRequestPolicy = func() TrainPullRequestPolicy {
		return TrainPullRequestPolicy{Enabled: on, Repos: map[string]bool{"acme/widget": true}, PartnerWait: testPartnerWait}
	}
	at := selfSatisfyTestNow
	engine.now = func() time.Time { return at }
	pass := func(later time.Duration) {
		t.Helper()
		at = at.Add(later)
		if _, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{}); err != nil {
			t.Fatalf("pass: %v", err)
		}
	}
	return engine, tr, pass
}

func readySpec(labels ...string) selfSatisfyPRSpec {
	return selfSatisfyPRSpec{Number: 7, Labels: append([]string{"author/hive", selfSatisfyTestStage}, labels...), Mergeable: "clean"}
}

// hivecommons/hive#28920: with trains on, a ready pull request stands in line
// and is not labelled for Tide; when no partner comes it goes alone.
func TestLabellingPassPutsAReadyPullRequestInLineAndLetsALoneOneGo(t *testing.T) {
	_, tr, pass := trainLinePass(t, true, readySpec())
	pass(0)
	pass(testPartnerWait - time.Second)
	if len(tr.calls) != 0 || len(tr.holds) == 0 || tr.holds[0] != "add:"+hgithub.TrainTideHoldLabel {
		t.Fatalf("labels = %v holds = %v, want it in line and not labelled for another merger", tr.calls, tr.holds)
	}
	pass(time.Second)
	if len(tr.calls) != 1 || !slices.Equal(tr.calls[0].Labels, []string{"lgtm", "approved"}) {
		t.Fatalf("labels after the wait = %v, want both: it goes alone", tr.calls)
	}
}

func TestLabellingPassIsUnchangedWithTrainsOff(t *testing.T) {
	_, tr, pass := trainLinePass(t, false, readySpec())
	pass(0)
	if len(tr.calls) != 1 || len(tr.holds) != 0 {
		t.Fatalf("trains off: labels = %v holds = %v, want both labels and no hold", tr.calls, tr.holds)
	}
}

// A lone front waits for a partner and then merges alone; the wait stands still
// while a train is open.
func TestLoneFrontWaitsForAPartnerThenGoesAlone(t *testing.T) {
	c, fake := trainPRFixture(t, trainPRAllGreen)
	base := c.trainPullRequestPolicy()
	base.PartnerWait = testPartnerWait
	c.trainPullRequestPolicy = func() TrainPullRequestPolicy { return base }
	at := time.Date(2026, 12, 30, 22, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return at }
	plan, front := trainPRPlanFixture(10)
	trainPRSeedMembers(fake, 10)
	ask := func() string {
		t.Helper()
		reason, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front)
		if err != nil {
			t.Fatalf("route: %v", err)
		}
		return reason
	}
	if got := ask(); got != trainPRPartnerReason || !trainPRLandableReason(got) {
		t.Fatalf("reason = %q, want a landable wait for a partner", got)
	}
	at = at.Add(testPartnerWait - time.Second)
	if got := ask(); got != trainPRPartnerReason {
		t.Fatalf("reason just before the wait is over = %q", got)
	}
	at = at.Add(time.Second)
	if got := ask(); got != "" {
		t.Fatalf("reason after the wait = %q, want it to merge alone", got)
	}
	open := &trainPRSession{Number: 300, Base: "main", Members: []trainPRMemberRef{{PR: 11, Head: trainPRSHA(11)}}}
	if !c.trainLineHolds(t.Context(), "acme", "widget", front, open) || c.trainLineOver("acme", "widget", 10, trainPRSHA(10)) {
		t.Fatal("a pull request behind an open train is let go: its clock did not stop")
	}
}

// approvedPR wears both of Tide's labels, as a person's approval on the forge
// leaves it.
func approvedPR(number int, labels ...string) *gh.PullRequest {
	return trainTidePR(number, "main", append([]string{"lgtm", "approved"}, labels...)...)
}

func trainLineReconcile(t *testing.T, checks func(string) []map[string]any) (*Engine, *trainTideFake, *time.Time, func(...*gh.PullRequest)) {
	t.Helper()
	c, tide := trainTideFixture(t, checks)
	policy := c.trainPullRequestPolicy()
	policy.PartnerWait = testPartnerWait
	c.trainPullRequestPolicy = func() TrainPullRequestPolicy { return policy }
	at := time.Date(2026, 12, 30, 22, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return at }
	plan, _ := trainPRPlanFixture(10)
	return c, tide, &at, func(prs ...*gh.PullRequest) { c.reconcileTrainHoldLabels(t.Context(), plan, prs) }
}

// A pull request a person labelled directly is held for a train, let go when
// its wait is over, and never held when a person must merge it.
func TestDirectlyLabelledPullRequestStandsInLineForALimitedTime(t *testing.T) {
	_, tide, at, reconcile := trainLineReconcile(t, trainPRAllGreen)
	reconcile(approvedPR(10), approvedPR(11, "hold"))
	add := "add:10:" + hgithub.TrainTideHoldLabel
	if !slices.Equal(tide.labels, []string{add}) {
		t.Fatalf("labels = %v, want only #10 held", tide.labels)
	}
	*at = at.Add(testPartnerWait - time.Second)
	reconcile(approvedPR(10, hgithub.TrainTideHoldLabel))
	if len(tide.labels) != 1 {
		t.Fatalf("labels = %v, want the hold kept inside the wait", tide.labels)
	}
	*at = at.Add(time.Second)
	reconcile(approvedPR(10, hgithub.TrainTideHoldLabel))
	if !slices.Contains(tide.labels, "remove:10:"+hgithub.TrainTideHoldLabel) {
		t.Fatalf("labels = %v, want the hold taken off after the wait", tide.labels)
	}
}

// The wait counts from green checks: an approved pull request still in CI
// keeps its place however long CI takes.
func TestTheWaitForAPartnerStartsWhenChecksAreGreen(t *testing.T) {
	checks := trainPRPending
	_, tide, at, reconcile := trainLineReconcile(t, func(string) []map[string]any { return checks() })
	held := approvedPR(10, hgithub.TrainTideHoldLabel)
	reconcile(held)
	*at = at.Add(3 * testPartnerWait)
	reconcile(held)
	checks = trainPRGreen
	*at = at.Add(testPartnerWait)
	reconcile(held)
	if len(tide.labels) != 0 {
		t.Fatalf("labels = %v, want it still in line when its checks turn green", tide.labels)
	}
	*at = at.Add(testPartnerWait)
	reconcile(held)
	if len(tide.labels) != 1 {
		t.Fatalf("labels = %v, want the hold off one wait after green", tide.labels)
	}
}

// An approval is put in line before it is written, unless a person merges the
// pull request, it is a fork's, it lands beside the open train, or trains are
// off.
func TestApprovalIsAdmittedToTheLine(t *testing.T) {
	const beside = "beside the open train"
	for name, tc := range map[string]struct {
		labels []string
		fork   bool
		off    bool
		want   bool
	}{
		"ready":              {want: true},
		"a person merges it": {labels: []string{"needs-human"}},
		"oversize":           {labels: []string{"size/XXL"}},
		"a fork":             {fork: true},
		"trains are off":     {off: true},
		beside:               {},
	} {
		t.Run(name, func(t *testing.T) {
			c, tide, _, _ := trainLineReconcile(t, trainPRAllGreen)
			if tc.off {
				c.trainPullRequestPolicy = nil
			}
			pr := trainTidePR(10, "main", tc.labels...)
			if tc.fork {
				pr.Head.Repo = &gh.Repository{FullName: gh.Ptr("someone/widget"), Fork: gh.Ptr(true)}
				pr.Base.Repo = &gh.Repository{FullName: gh.Ptr("acme/widget")}
			}
			if name == beside {
				trainPRLandServe(t, c, true, map[string][]string{"10": {"a.go"}, "11": {"b.go"}})
				c.trainPRSetSession(trainPRSessionKey("acme", "widget", "main"), &trainPRSession{Number: 300, Base: "main", Members: []trainPRMemberRef{{PR: 11, Head: trainPRSHA(11)}}})
			}
			got := c.trainLineAdmit(t.Context(), "acme", "widget", pr, false)
			if got != tc.want || (len(tide.labels) == 1) != tc.want {
				t.Fatalf("admitted = %v labels = %v, want %v", got, tide.labels, tc.want)
			}
		})
	}
}
