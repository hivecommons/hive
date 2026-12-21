package automerge

import (
	"context"
	"testing"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// cancelledCheckRerunStubTransport records the engine's cancelled-check
// re-run calls and answers with the configured outcome.
type cancelledCheckRerunStubTransport struct {
	stubTransport
	outcome hgithub.CIShutdownRerunOutcome
	calls   int
}

func (t *cancelledCheckRerunStubTransport) RerunCancelledCheckHead(context.Context, string, int, string, string) (hgithub.CIShutdownRerunOutcome, error) {
	t.calls++
	return t.outcome, nil
}

// otherwiseReadyObservation is a contributor PR the reviewer approved with a
// red CI reason.
func otherwiseReadyObservation() stageObservation {
	return prstage.Observation{
		Lane: "contributor", Display: "acme/widget", Owner: "acme", Repo: "widget",
		Number: 7, HeadSHA: "head123", Author: "contributor",
		Reason: "required-check-failing:Accessibility gate (WebKitGTK)",
		Detail: prstage.Detail{
			VerdictKnown: true,
			Verdict:      prstage.ReviewVerdict{Configured: true, Approved: true},
		},
	}
}

func approvedFixingVerdict() stageVerdict {
	return stageVerdict{Stage: stagelabels.Fixing, Rank: stageRankOwned}
}

// A cancelled required check on an approved, otherwise-ready PR is re-run and
// the wait is recorded as check-cancelled:rerun (CI pending), not as a red
// that sends the PR to a fixer (hivecommons/forager#145).
func TestRerunCancelledRequiredCheck(t *testing.T) {
	t.Run("an accepted re-run records the progressing reason", func(t *testing.T) {
		transport := &cancelledCheckRerunStubTransport{outcome: hgithub.CIShutdownRerunOutcome{Rerun: true}}
		c := &Engine{transport: transport}
		obs := otherwiseReadyObservation()
		if !c.rerunCancelledRequiredCheck(context.Background(), &obs, approvedFixingVerdict()) {
			t.Fatal("a cancelled required check on an approved PR must be re-run")
		}
		if transport.calls != 1 {
			t.Fatalf("calls = %d, want 1", transport.calls)
		}
		if obs.Reason != stageengine.StageReasonCheckCancelledRerun {
			t.Fatalf("reason = %q, want %q", obs.Reason, stageengine.StageReasonCheckCancelledRerun)
		}
		if got := stageengine.ClassifyCIReason(obs.Reason); got != stageengine.CIReasonPending {
			t.Fatalf("classify(%q) = %v, want pending so the PR progresses instead of waiting", obs.Reason, got)
		}
	})

	t.Run("an in-flight re-run also records the progressing reason", func(t *testing.T) {
		transport := &cancelledCheckRerunStubTransport{outcome: hgithub.CIShutdownRerunOutcome{Waiting: true}}
		c := &Engine{transport: transport}
		obs := otherwiseReadyObservation()
		if !c.rerunCancelledRequiredCheck(context.Background(), &obs, approvedFixingVerdict()) {
			t.Fatal("a settling re-run must hold the PR in the progressing stage")
		}
		if obs.Reason != stageengine.StageReasonCheckCancelledRerun {
			t.Fatalf("reason = %q, want %q", obs.Reason, stageengine.StageReasonCheckCancelledRerun)
		}
	})

	t.Run("a skipped re-run leaves the red reason alone", func(t *testing.T) {
		for _, skipped := range []string{"no-failed-runs", "not-shutdown", "already-rerun", "carried", "rerun-forbidden"} {
			transport := &cancelledCheckRerunStubTransport{outcome: hgithub.CIShutdownRerunOutcome{Skipped: skipped}}
			c := &Engine{transport: transport}
			obs := otherwiseReadyObservation()
			before := obs.Reason
			if c.rerunCancelledRequiredCheck(context.Background(), &obs, approvedFixingVerdict()) {
				t.Fatalf("skipped %q must not rewrite the reason", skipped)
			}
			if obs.Reason != before {
				t.Fatalf("skipped %q: reason = %q, want unchanged %q", skipped, obs.Reason, before)
			}
		}
	})

	t.Run("a human-held PR is never re-run", func(t *testing.T) {
		for _, held := range [][]string{
			{"hold"},
			{"needs-human"},
			{"needs-decision"},
			{"blocked"},
			{"do-not-merge/hold"},
			// The hold family is prefix- and gate-matched, not listed
			// verbatim: every variant a person can park a PR with counts.
			{"do-not-merge/wip"},
			{"do-not-merge/blocked"},
			{"on-hold"},
			{"hold/review"},
			{"decision-needed"},
			{"ready-for-review"},
			{stagelabels.NeedsDecision.Label()},
		} {
			transport := &cancelledCheckRerunStubTransport{outcome: hgithub.CIShutdownRerunOutcome{Rerun: true}}
			c := &Engine{transport: transport}
			obs := otherwiseReadyObservation()
			obs.Labels = held
			if c.rerunCancelledRequiredCheck(context.Background(), &obs, approvedFixingVerdict()) {
				t.Fatalf("labels %v: a human-held PR must not be re-run", held)
			}
			if transport.calls != 0 {
				t.Fatalf("labels %v: calls = %d, want none", held, transport.calls)
			}
		}
	})

	t.Run("a human decision verdict is not an otherwise-ready PR", func(t *testing.T) {
		transport := &cancelledCheckRerunStubTransport{outcome: hgithub.CIShutdownRerunOutcome{Rerun: true}}
		c := &Engine{transport: transport}
		obs := otherwiseReadyObservation()
		verdict := stageVerdict{Stage: stagelabels.NeedsDecision, Rank: stageRankOwned, Human: true}
		if c.rerunCancelledRequiredCheck(context.Background(), &obs, verdict) {
			t.Fatal("a requires-human verdict must not re-run anything")
		}
		if transport.calls != 0 {
			t.Fatalf("calls = %d, want none", transport.calls)
		}
	})

	t.Run("an unapproved PR is not otherwise ready", func(t *testing.T) {
		transport := &cancelledCheckRerunStubTransport{outcome: hgithub.CIShutdownRerunOutcome{Rerun: true}}
		c := &Engine{transport: transport}
		obs := otherwiseReadyObservation()
		obs.Detail.Verdict.Approved = false
		if c.rerunCancelledRequiredCheck(context.Background(), &obs, approvedFixingVerdict()) {
			t.Fatal("only an approved head is otherwise ready")
		}
		if transport.calls != 0 {
			t.Fatalf("calls = %d, want none", transport.calls)
		}
	})

	t.Run("a pending or non-CI reason does not re-run", func(t *testing.T) {
		for _, reason := range []string{"check-pending", "behind", "changes-requested"} {
			transport := &cancelledCheckRerunStubTransport{outcome: hgithub.CIShutdownRerunOutcome{Rerun: true}}
			c := &Engine{transport: transport}
			obs := otherwiseReadyObservation()
			obs.Reason = reason
			if c.rerunCancelledRequiredCheck(context.Background(), &obs, approvedFixingVerdict()) {
				t.Fatalf("reason %q must not reach the re-run hook", reason)
			}
			if transport.calls != 0 {
				t.Fatalf("reason %q: calls = %d, want none", reason, transport.calls)
			}
		}
	})

	t.Run("a transport without the hook changes nothing", func(t *testing.T) {
		c := &Engine{transport: stubTransport{}}
		obs := otherwiseReadyObservation()
		if c.rerunCancelledRequiredCheck(context.Background(), &obs, approvedFixingVerdict()) {
			t.Fatal("a transport without the hook must not rewrite the reason")
		}
	})
}
