package review

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// demandReductionReviewers are enough reviewers to dispatch a whole default
// set in one cycle, so a head that is queued is queued for a real reason
// rather than for lack of a free reviewer.
func demandReductionReviewers() []AgentCapability {
	return []AgentCapability{reviewer("r1"), reviewer("r2"), reviewer("r3"), reviewer("r4"), reviewer("r5")}
}

func demandReductionOpts(now time.Time) DispatchOptions {
	o := swarmOpts(demandReductionReviewers()...)
	o.Now = now
	return o
}

// TestSettledForMergeHeadIsNotQueued: a head that already carries the label
// that makes it merge-eligible is not review work. Before this rule the
// planner asked the swarm about such a head whenever the hive had written no
// verdict of its own for it, and a hive whose reviewers are at their ceiling
// spent every perspective on a decision a person had already made.
func TestSettledForMergeHeadIsNotQueued(t *testing.T) {
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	pr := dispatchPR("sha1")
	pr.Labels = []string{"triage/accepted", config.DefaultAutoMergeLabel}
	plan := PlanDispatch([]PullRequest{pr}, Artifact{}, DispatchState{}, demandReductionOpts(now))
	if len(plan.ReviewKicks) != 0 || len(plan.State.Pending) != 0 {
		t.Fatalf("settled head queued: kicks=%d pending=%d", len(plan.ReviewKicks), len(plan.State.Pending))
	}
	if len(plan.Waiting) != 0 {
		t.Fatalf("settled head recorded a wait: %+v", plan.Waiting)
	}
	if len(plan.SettledForMerge) != 1 || plan.SettledForMerge[0].Reason != ReviewSettledForMerge {
		t.Fatalf("settled head not recorded: %+v", plan.SettledForMerge)
	}
}

// TestUnboundApprovalLabelsDoNotSettle: only a head-bound approval settles a
// head. `approved` survives while `lgtm` is gone (the stale-approval shape)
// and `reviewer-passed` is a bare label unless the escalation ledger records
// the pass on this exact head.
func TestUnboundApprovalLabelsDoNotSettle(t *testing.T) {
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name string
		pr   func() PullRequest
	}{
		{"approved alone", func() PullRequest {
			pr := dispatchPR("sha1")
			pr.Labels = []string{MergeApprovalLabelApproved}
			return pr
		}},
		{"reviewer-passed without a ledger pass", func() PullRequest {
			pr := dispatchPR("sha1")
			pr.Labels = []string{MergeApprovalLabelReviewerPassed}
			return pr
		}},
		{"reviewer-passed passed on an earlier head", func() PullRequest {
			pr := dispatchPR("sha1")
			pr.Labels = []string{MergeApprovalLabelReviewerPassed}
			pr.ReviewerPassedHead = "earlier"
			return pr
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			plan := PlanDispatch([]PullRequest{tt.pr()}, Artifact{}, DispatchState{}, demandReductionOpts(now))
			if len(plan.SettledForMerge) != 0 {
				t.Fatalf("unbound approval settled the head: %+v", plan.SettledForMerge)
			}
			if len(plan.ReviewKicks) == 0 {
				t.Fatal("unbound approval skipped the review")
			}
		})
	}
	pr := dispatchPR("sha1")
	pr.Labels = []string{MergeApprovalLabelReviewerPassed}
	pr.ReviewerPassedHead = "sha1"
	plan := PlanDispatch([]PullRequest{pr}, Artifact{}, DispatchState{}, demandReductionOpts(now))
	if len(plan.SettledForMerge) != 1 {
		t.Fatalf("head-bound reviewer pass did not settle: %+v", plan.SettledForMerge)
	}
}

// TestHeldHeadIsNeverSettled: a head the enumeration holds, or one carrying a
// hold-class label, stays in the queue whatever approval label it also wears.
func TestHeldHeadIsNeverSettled(t *testing.T) {
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name string
		pr   func() PullRequest
	}{
		{"held class", func() PullRequest {
			pr := dispatchPR("sha1")
			pr.Labels = []string{config.DefaultAutoMergeLabel}
			pr.Held = true
			return pr
		}},
		{"sentinel alert", func() PullRequest {
			pr := dispatchPR("sha1")
			pr.Labels = []string{config.DefaultAutoMergeLabel, config.DefaultSentinelLabel}
			return pr
		}},
		{"needs-human", func() PullRequest {
			pr := dispatchPR("sha1")
			pr.Labels = []string{config.DefaultAutoMergeLabel, "needs-human"}
			return pr
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			plan := PlanDispatch([]PullRequest{tt.pr()}, Artifact{}, DispatchState{}, demandReductionOpts(now))
			if len(plan.SettledForMerge) != 0 {
				t.Fatalf("held head treated as settled: %+v", plan.SettledForMerge)
			}
		})
	}
	// A hive that renamed its hold labels is covered by the configured names,
	// not only by the built-in spellings.
	opts := demandReductionOpts(now)
	opts.HoldLabels = []string{"hive/security-hold"}
	pr := dispatchPR("sha1")
	pr.Labels = []string{config.DefaultAutoMergeLabel, "hive/security-hold"}
	plan := PlanDispatch([]PullRequest{pr}, Artifact{}, DispatchState{}, opts)
	if len(plan.SettledForMerge) != 0 {
		t.Fatalf("configured hold label treated as settled: %+v", plan.SettledForMerge)
	}
}

// TestSettledForMergeUsesConfiguredLabel: the rule is data-driven. The hive's
// configured governor.labels.automerge is what settles a head, so a hive that
// renamed the label to its own convention is not left with the queue it was
// trying to escape.
func TestSettledForMergeUsesConfiguredLabel(t *testing.T) {
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	pr := dispatchPR("sha1")
	pr.Labels = []string{"hive/auto-merge"}
	opts := demandReductionOpts(now)
	opts.AutoMergeLabel = "hive/auto-merge"
	plan := PlanDispatch([]PullRequest{pr}, Artifact{}, DispatchState{}, opts)
	if len(plan.ReviewKicks) != 0 {
		t.Fatalf("configured auto-merge label did not settle the head: %d kicks", len(plan.ReviewKicks))
	}
}

// TestSettledForMergeDropsStaleWait: a head that was queued in an earlier
// cycle loses its wait record once it is settled, so the activity monitor
// stops showing it as queued review work.
func TestSettledForMergeDropsStaleWait(t *testing.T) {
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	pr := dispatchPR("sha1")
	pr.Labels = []string{"lgtm"}
	state := DispatchState{Waits: []ReviewWaitRecord{{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Reason: ReviewWaitNoFreeReviewer, Cycles: 1, FirstAt: now.Add(-time.Hour), LastAt: now.Add(-time.Minute)}}}
	plan := PlanDispatch([]PullRequest{pr}, Artifact{}, state, demandReductionOpts(now))
	if len(plan.State.Waits) != 0 {
		t.Fatalf("stale wait survived a settled head: %+v", plan.State.Waits)
	}
}

// TestSettledForMergeYieldsToBlockingVerdict: a label never outranks a hive
// verdict or a maintainer's open change request on the same head. A head whose
// aggregate asks for changes still takes the fix path, and a change request
// still takes the answer path.
func TestSettledForMergeYieldsToBlockingVerdict(t *testing.T) {
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	blocked := priorAggregate("sha1", VerdictChangesRequested, now.Add(-time.Hour))
	art := Artifact{Items: []Aggregate{blocked}}
	pr := dispatchPR("sha1")
	pr.Labels = []string{"lgtm"}
	plan := PlanDispatch([]PullRequest{pr}, art, DispatchState{}, demandReductionOpts(now))
	if len(plan.SettledForMerge) != 0 {
		t.Fatalf("blocking verdict treated as settled: %+v", plan.SettledForMerge)
	}
	if len(plan.ReviewKicks) != 0 {
		t.Fatalf("a settled-by-verdict head was reviewed again: %d kicks", len(plan.ReviewKicks))
	}

	pr2 := dispatchPR("sha1")
	pr2.Labels = []string{"lgtm"}
	pr2.HumanChangeRequest = &HumanChangeRequest{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Actor: "maintainer", Body: "please change this"}
	plan2 := PlanDispatch([]PullRequest{pr2}, Artifact{}, DispatchState{}, demandReductionOpts(now))
	if len(plan2.SettledForMerge) != 0 {
		t.Fatalf("maintainer change request treated as settled: %+v", plan2.SettledForMerge)
	}
}

// TestSettledForMergeKeepsOwningAnIncompleteHead: an incomplete aggregate
// means a perspective is still owed, and a perspective the hive owes may yet
// find a defect. The label does not settle that head; the missing perspectives
// are still asked.
func TestSettledForMergeKeepsOwningAnIncompleteHead(t *testing.T) {
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	prior := priorAggregate("sha1", VerdictApprove, now.Add(-time.Hour))
	prior.Verdict = VerdictIncomplete
	prior.MergeEligible = false
	pr := dispatchPR("sha1")
	pr.Labels = []string{"lgtm"}
	plan := PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{prior}}, DispatchState{}, demandReductionOpts(now))
	if len(plan.SettledForMerge) != 0 {
		t.Fatalf("incomplete head with an approval label treated as settled: %+v", plan.SettledForMerge)
	}
}

// TestUnsettledHeadStillQueued: the rule does not become a blanket skip. A
// head with no approval label is queued exactly as before, and age-first
// ordering and the hold states are untouched.
func TestUnsettledHeadStillQueued(t *testing.T) {
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	pr := dispatchPR("sha1")
	pr.Labels = []string{"triage/accepted"}
	plan := PlanDispatch([]PullRequest{pr}, Artifact{}, DispatchState{}, demandReductionOpts(now))
	if len(plan.ReviewKicks) == 0 {
		t.Fatal("an unapproved head was not queued for review")
	}
	// Hold state: a requires_human aggregate still holds the head for a
	// person, label or no label.
	hold := priorAggregate("sha1", VerdictRequiresHuman, now.Add(-time.Hour))
	pr2 := dispatchPR("sha1")
	pr2.Labels = []string{"lgtm"}
	plan2 := PlanDispatch([]PullRequest{pr2}, Artifact{Items: []Aggregate{hold}}, DispatchState{}, demandReductionOpts(now))
	if len(plan2.NewHuman) == 0 {
		t.Fatal("a requires_human head with an approval label lost its human hold")
	}
}
