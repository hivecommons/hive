package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/github"
)

type fakeTransientRerunner struct {
	calls []github.PullRequest
	out   github.TransientCIRerunOutcome
	err   error
	// retestPosted is what PostTransientRetestComment reports; retestCalls
	// counts the /retest comment attempts.
	retestPosted bool
	retestReason string
	retestErr    error
	retestCalls  []github.PullRequest
}

func (f *fakeTransientRerunner) RerunTransientCIFailures(_ context.Context, pr github.PullRequest) (github.TransientCIRerunOutcome, error) {
	f.calls = append(f.calls, pr)
	return f.out, f.err
}

func (f *fakeTransientRerunner) PostTransientRetestComment(_ context.Context, pr github.PullRequest) (bool, string, error) {
	f.retestCalls = append(f.retestCalls, pr)
	return f.retestPosted, f.retestReason, f.retestErr
}

func transientRedPR() github.PullRequest {
	pr := redPR("widgets", 7, "hive-agent", "abc")
	pr.TransientCITriaged = true
	return pr
}

// projectbluefin/common#1647: an agent said "infrastructure, not this change"
// four times, yet the fix loop delivered six fix re-dispatches on the same
// head and escalated the PR. A head whose every failing run carries a
// hive-ci-transient marker must draw no fix kick and spend no budget, from
// the reaper or the merge watcher's hook.
func TestTransientTriagedHeadDrawsNoFixKick(t *testing.T) {
	store, clock := newTestEscalationStore(t)
	cfg := escalationTestConfig()
	actionable := actionableWith(transientRedPR())
	recordRedStaleness(cfg, actionable)
	*clock = clock.Add(escalation.RedPRStaleAfter + time.Minute)
	kicker := &fakeKicker{}

	for i := 0; i < escalation.MaxReEngagements+2; i++ {
		reapStuckRedPRs(cfg, actionable, map[string]bool{}, kicker, nil, discardLogger())
		*clock = clock.Add(escalation.MaxReEngageCooldown + time.Minute)
	}
	if hook := mergeReEngageHook(cfg, kicker, nil, discardLogger()); hook("widgets", 7) {
		t.Error("merge watcher re-engaged a transient-triaged head")
	}
	if len(kicker.kicks) != 0 {
		t.Fatalf("transient-triaged head got %d fix kicks, want 0", len(kicker.kicks))
	}
	if got := store.ReEngagements("acme/widgets", 7); got != 0 {
		t.Fatalf("transient-triaged head spent %d re-engagements, want 0", got)
	}
}

// The hive re-runs the failed jobs once per head; a head still red after
// that re-run (new run ids, so the markers are stale) is back in the
// ordinary fix loop.
func TestRerunTransientTriagedPRs_OncePerHeadThenFixLoopResumes(t *testing.T) {
	store, clock := newTestEscalationStore(t)
	cfg := escalationTestConfig()
	pr := transientRedPR()
	actionable := actionableWith(pr)
	recordRedStaleness(cfg, actionable)
	rerunner := &fakeTransientRerunner{out: github.TransientCIRerunOutcome{Settled: true, RunIDs: []int64{42}}}
	var audited []string
	audit := func(repo string, number int, detail string) { audited = append(audited, detail) }

	rerunTransientTriagedPRs(context.Background(), cfg, rerunner, actionable, map[string]bool{}, audit, discardLogger())
	rerunTransientTriagedPRs(context.Background(), cfg, rerunner, actionable, map[string]bool{}, audit, discardLogger())
	if len(rerunner.calls) != 1 {
		t.Fatalf("re-run calls = %d, want exactly one per head", len(rerunner.calls))
	}
	if len(audited) != 1 || !strings.Contains(audited[0], "runs=1") {
		t.Fatalf("audit = %v, want one line naming the re-run", audited)
	}
	if store.TransientRerunOwed("acme/widgets", 7, "abc") {
		t.Fatal("re-run still owed after it was spent")
	}

	// Red again after the re-run: the re-run gave the checks new run ids,
	// so the markers no longer cover the head.
	pr.TransientCITriaged = false
	actionable = actionableWith(pr)
	recordRedStaleness(cfg, actionable)
	*clock = clock.Add(escalation.RedPRStaleAfter + time.Minute)
	kicker := &fakeKicker{}
	reapStuckRedPRs(cfg, actionable, map[string]bool{}, kicker, nil, discardLogger())
	if len(kicker.kicks) != 1 {
		t.Fatalf("after the one re-run the fix loop must resume, got %d kicks", len(kicker.kicks))
	}

	// A new head with a fresh transient triage earns its own re-run.
	pr.HeadSHA, pr.TransientCITriaged = "def", true
	actionable = actionableWith(pr)
	recordRedStaleness(cfg, actionable)
	rerunTransientTriagedPRs(context.Background(), cfg, rerunner, actionable, map[string]bool{}, nil, discardLogger())
	if len(rerunner.calls) != 2 || rerunner.calls[1].HeadSHA != "def" {
		t.Fatalf("new head was not re-run: %+v", rerunner.calls)
	}
}

// hivecommons/hive#17002 review: the reaper runs right after the re-run step,
// in the same cycle and on the same snapshot, where the head still reads red
// and stale and the re-run is no longer owed. With no earlier kick (the agent
// stamped the marker in its own session), no cooldown stands in the way, so
// the cycle that re-ran the jobs must not also kick a fixer.
func TestRerunTransientTriagedPRs_SameCycleDrawsNoFixKick(t *testing.T) {
	sameCycle := func(t *testing.T, skip func(escalated, reran map[string]bool) map[string]bool) int {
		t.Helper()
		_, clock := newTestEscalationStore(t)
		cfg := escalationTestConfig()
		actionable := actionableWith(transientRedPR())
		recordRedStaleness(cfg, actionable)
		*clock = clock.Add(escalation.RedPRStaleAfter + time.Minute)
		rerunner := &fakeTransientRerunner{out: github.TransientCIRerunOutcome{Settled: true, RunIDs: []int64{42}}}
		escalated := map[string]bool{}
		reran := rerunTransientTriagedPRs(context.Background(), cfg, rerunner, actionable, escalated, nil, discardLogger())
		if len(rerunner.calls) != 1 || !reran["acme/widgets#7"] {
			t.Fatalf("re-run calls = %d, reran = %v; want the head re-run and reported", len(rerunner.calls), reran)
		}
		kicker := &fakeKicker{}
		reapStuckRedPRs(cfg, actionable, skip(escalated, reran), kicker, nil, discardLogger())
		return len(kicker.kicks)
	}
	if got := sameCycle(t, func(escalated, _ map[string]bool) map[string]bool { return escalated }); got != 1 {
		t.Fatalf("test premise: reaping with the escalated set alone kicks the re-run head (got %d kicks, want 1)", got)
	}
	if got := sameCycle(t, reaperSkipAfterRerun); got != 0 {
		t.Fatalf("the cycle that re-ran the jobs also sent %d fix kicks, want 0", got)
	}

	// A skipped re-run (no failed runs) is not reported: the fix loop resumes.
	_, clock := newTestEscalationStore(t)
	cfg := escalationTestConfig()
	actionable := actionableWith(transientRedPR())
	recordRedStaleness(cfg, actionable)
	*clock = clock.Add(escalation.RedPRStaleAfter + time.Minute)
	skipped := &fakeTransientRerunner{out: github.TransientCIRerunOutcome{Settled: true, Skipped: "no-failed-runs"}}
	if reran := rerunTransientTriagedPRs(context.Background(), cfg, skipped, actionable, map[string]bool{}, nil, discardLogger()); len(reran) != 0 {
		t.Fatalf("a skipped re-run was reported as re-ran: %v", reran)
	}
}

func TestRerunTransientTriagedPRs_Skips(t *testing.T) {
	t.Run("escalated PR is a person's", func(t *testing.T) {
		newTestEscalationStore(t)
		cfg := escalationTestConfig()
		pr := transientRedPR()
		pr.Labels = []string{escalation.NeedsHumanLabel}
		actionable := actionableWith(pr)
		recordRedStaleness(cfg, actionable)
		rerunner := &fakeTransientRerunner{out: github.TransientCIRerunOutcome{Settled: true}}
		rerunTransientTriagedPRs(context.Background(), cfg, rerunner, actionable, map[string]bool{"acme/widgets#7": true}, nil, discardLogger())
		if len(rerunner.calls) != 0 {
			t.Fatal("re-ran an escalated PR")
		}
	})
	t.Run("human-authored PR", func(t *testing.T) {
		newTestEscalationStore(t)
		cfg := escalationTestConfig()
		pr := transientRedPR()
		pr.Author = "someone"
		actionable := actionableWith(pr)
		recordRedStaleness(cfg, actionable)
		rerunner := &fakeTransientRerunner{out: github.TransientCIRerunOutcome{Settled: true}}
		rerunTransientTriagedPRs(context.Background(), cfg, rerunner, actionable, map[string]bool{}, nil, discardLogger())
		if len(rerunner.calls) != 0 {
			t.Fatal("re-ran a human-authored PR")
		}
	})
	t.Run("untriaged red PR", func(t *testing.T) {
		newTestEscalationStore(t)
		cfg := escalationTestConfig()
		actionable := actionableWith(redPR("widgets", 7, "hive-agent", "abc"))
		recordRedStaleness(cfg, actionable)
		rerunner := &fakeTransientRerunner{out: github.TransientCIRerunOutcome{Settled: true}}
		rerunTransientTriagedPRs(context.Background(), cfg, rerunner, actionable, map[string]bool{}, nil, discardLogger())
		if len(rerunner.calls) != 0 {
			t.Fatal("re-ran a PR nobody triaged as transient")
		}
	})
	t.Run("listing error is retried next pass", func(t *testing.T) {
		store, _ := newTestEscalationStore(t)
		cfg := escalationTestConfig()
		actionable := actionableWith(transientRedPR())
		recordRedStaleness(cfg, actionable)
		rerunner := &fakeTransientRerunner{err: errors.New("502")}
		rerunTransientTriagedPRs(context.Background(), cfg, rerunner, actionable, map[string]bool{}, nil, discardLogger())
		if !store.TransientRerunOwed("acme/widgets", 7, "abc") {
			t.Fatal("an API error spent the head's re-run")
		}
		rerunner.err, rerunner.out = nil, github.TransientCIRerunOutcome{Settled: true, Skipped: "repo-mode-off"}
		rerunTransientTriagedPRs(context.Background(), cfg, rerunner, actionable, map[string]bool{}, nil, discardLogger())
		if len(rerunner.calls) != 2 || store.TransientRerunOwed("acme/widgets", 7, "abc") {
			t.Fatalf("a settled refusal must spend the re-run: calls=%d", len(rerunner.calls))
		}
	})
}

// The fix kick must tell the agent how to make an infra verdict visible to
// the hive (the transient marker) and forbid a retrigger push; on
// projectbluefin/common#1647 the prose-only verdict was invisible and a lane
// pushed an empty "retrigger CI" commit.
func TestRedPRFixKickInfraVerdictUsesTransientMarker(t *testing.T) {
	got := redPRFixKick(escalation.Observation{Repo: "projectbluefin/common", Number: 1647, HeadSHA: "6772623"}, false, false)
	for _, want := range []string{
		"do NOT push anything",
		"\"retrigger CI\" commit",
		"transient_marker",
		"hive-baseline-check.sh projectbluefin/common '<failing check>' 1647 --json",
		"Hive\nre-runs the failed jobs itself, once.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("fix kick missing %q in:\n%s", want, got)
		}
	}
}

// hivecommons/hive#22615: a re-run deferred because the runner queue is
// saturated stays owed (the next pass re-runs it) and keeps the reaper's fix
// kick off the head this pass, so a full queue never turns a transient
// failure into a fix-pr.
func TestRerunTransientTriagedPRs_QueueSaturatedDefersAndSkipsFixKick(t *testing.T) {
	store, clock := newTestEscalationStore(t)
	cfg := escalationTestConfig()
	actionable := actionableWith(transientRedPR())
	recordRedStaleness(cfg, actionable)
	*clock = clock.Add(escalation.RedPRStaleAfter + time.Minute)
	rerunner := &fakeTransientRerunner{out: github.TransientCIRerunOutcome{Skipped: github.RerunSkippedQueueSaturated}}

	escalated := map[string]bool{}
	reran := rerunTransientTriagedPRs(context.Background(), cfg, rerunner, actionable, escalated, nil, discardLogger())
	if len(rerunner.calls) != 1 {
		t.Fatalf("re-run calls = %d, want 1", len(rerunner.calls))
	}
	if !reran["acme/widgets#7"] {
		t.Fatalf("skip set = %v, want the deferred head kept off the fix loop", reran)
	}
	kicker := &fakeKicker{}
	reapStuckRedPRs(cfg, actionable, reaperSkipAfterRerun(escalated, reran), kicker, nil, discardLogger())
	if len(kicker.kicks) != 0 {
		t.Fatalf("a deferred re-run still drew %d fix kicks", len(kicker.kicks))
	}
	if !store.TransientRerunOwed("acme/widgets", 7, "abc") {
		t.Fatal("a deferred re-run was recorded as spent; it must stay owed")
	}
	rerunner.out = github.TransientCIRerunOutcome{Settled: true, RunIDs: []int64{9}}
	rerunTransientTriagedPRs(context.Background(), cfg, rerunner, actionable, map[string]bool{}, nil, discardLogger())
	if len(rerunner.calls) != 2 {
		t.Fatalf("re-run calls = %d after the queue drained, want 2", len(rerunner.calls))
	}
}

// The /retest fallback (hivecommons/hive#24307): a transient-triaged head
// whose reds are external CI (no failed GitHub Actions run to re-run) gets
// ONE /retest comment per head when decisions.infra_retest.enabled is set,
// spent and audited like the Actions re-run; with the knob off, today's
// behaviour (record no-failed-runs, resume the fix loop) is unchanged.
func TestRerunTransientTriagedPRs_RetestComment(t *testing.T) {
	store, clock := newTestEscalationStore(t)
	cfg := escalationTestConfig()
	cfg.Decisions.InfraRetest.Enabled = true
	actionable := actionableWith(transientRedPR())
	recordRedStaleness(cfg, actionable)
	*clock = clock.Add(escalation.RedPRStaleAfter + time.Minute)
	rerunner := &fakeTransientRerunner{
		out:          github.TransientCIRerunOutcome{Settled: true, Skipped: github.RerunSkippedNoFailedRuns},
		retestPosted: true,
	}
	var audited []string
	audit := func(repo string, number int, detail string) { audited = append(audited, detail) }

	reran := rerunTransientTriagedPRs(context.Background(), cfg, rerunner, actionable, map[string]bool{}, audit, discardLogger())
	if len(rerunner.retestCalls) != 1 {
		t.Fatalf("retest comment calls = %d, want 1", len(rerunner.retestCalls))
	}
	if !reran["acme/widgets#7"] {
		t.Fatalf("retest-posted head not kept off the fix loop: %v", reran)
	}
	if len(audited) != 1 || !strings.Contains(audited[0], "retest=posted") {
		t.Fatalf("audit = %v, want one line naming the posted retest", audited)
	}
	if store.TransientRerunOwed("acme/widgets", 7, "abc") {
		t.Fatal("the posted retest must spend the head's one retest")
	}
	spent, skipped := store.TransientRerunOutcome("acme/widgets", 7, "abc")
	if !spent || skipped != "" {
		t.Fatalf("retest outcome = spent=%v skipped=%q, want spent with no skip", spent, skipped)
	}

	// The head's one retest is spent: a later pass posts no second comment.
	rerunTransientTriagedPRs(context.Background(), cfg, rerunner, actionable, map[string]bool{}, audit, discardLogger())
	if len(rerunner.retestCalls) != 1 || len(rerunner.calls) != 1 {
		t.Fatalf("second pass re-ran or re-retested the head: calls=%d retests=%d", len(rerunner.calls), len(rerunner.retestCalls))
	}

	// The reaper holds its fix kick for the head the retest just asked CI
	// to run again, in the same cycle.
	kicker := &fakeKicker{}
	reapStuckRedPRs(cfg, actionable, reaperSkipAfterRerun(map[string]bool{}, reran), kicker, nil, discardLogger())
	if len(kicker.kicks) != 0 {
		t.Fatalf("the retest-posted head drew %d fix kicks, want 0", len(kicker.kicks))
	}
}

// The knob is the operator's assertion that the external CI trusts the
// hive's account: off (the default) keeps today's no-failed-runs outcome.
func TestRerunTransientTriagedPRs_RetestCommentDisabledByDefault(t *testing.T) {
	store, _ := newTestEscalationStore(t)
	cfg := escalationTestConfig()
	actionable := actionableWith(transientRedPR())
	recordRedStaleness(cfg, actionable)
	rerunner := &fakeTransientRerunner{
		out:          github.TransientCIRerunOutcome{Settled: true, Skipped: github.RerunSkippedNoFailedRuns},
		retestPosted: true,
	}

	rerunTransientTriagedPRs(context.Background(), cfg, rerunner, actionable, map[string]bool{}, nil, discardLogger())
	if len(rerunner.retestCalls) != 0 {
		t.Fatalf("default-off knob posted %d retest comments", len(rerunner.retestCalls))
	}
	spent, skipped := store.TransientRerunOutcome("acme/widgets", 7, "abc")
	if !spent || skipped != github.RerunSkippedNoFailedRuns {
		t.Fatalf("outcome = spent=%v skipped=%q, want the ordinary no-failed-runs record", spent, skipped)
	}
}

// A retest the write-back gate refused (posted=false) is not a retest: the
// ordinary no-failed-runs outcome is recorded and the fix loop resumes, as
// before the fallback existed.
func TestRerunTransientTriagedPRs_RetestCommentWithheld(t *testing.T) {
	store, _ := newTestEscalationStore(t)
	cfg := escalationTestConfig()
	cfg.Decisions.InfraRetest.Enabled = true
	actionable := actionableWith(transientRedPR())
	recordRedStaleness(cfg, actionable)
	rerunner := &fakeTransientRerunner{
		out:          github.TransientCIRerunOutcome{Settled: true, Skipped: github.RerunSkippedNoFailedRuns},
		retestPosted: false,
		retestReason: "level",
	}

	reran := rerunTransientTriagedPRs(context.Background(), cfg, rerunner, actionable, map[string]bool{}, nil, discardLogger())
	if len(rerunner.retestCalls) != 1 || len(reran) != 0 {
		t.Fatalf("retest calls=%d reran=%v; want one attempt reported as nothing re-ran", len(rerunner.retestCalls), reran)
	}
	spent, skipped := store.TransientRerunOutcome("acme/widgets", 7, "abc")
	if !spent || skipped != github.RerunSkippedNoFailedRuns {
		t.Fatalf("outcome = spent=%v skipped=%q, want the ordinary no-failed-runs record", spent, skipped)
	}
}
