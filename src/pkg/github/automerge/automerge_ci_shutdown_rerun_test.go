package automerge

import (
	"context"
	"errors"
	"testing"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// The stage-072 nudge answers a runner-shutdown CI failure with a
// failed-jobs re-run through the Actions API, not a fix task
// (hivecommons/hive#22622): the hub re-runs (the relay's task token has no
// Actions write), the contributor is not interrupted, and no empty
// "retrigger CI" commit is invited while the re-run settles.

// ciShutdownRerunStubTransport satisfies Transport plus the runner-shutdown
// re-run hook, recording what the engine asked for.
type ciShutdownRerunStubTransport struct {
	stubTransport
	outcome hgithub.CIShutdownRerunOutcome
	err     error
	calls   []string
}

func (t *ciShutdownRerunStubTransport) RerunShutDownCIHead(_ context.Context, repo string, number int, headSHA, author string) (hgithub.CIShutdownRerunOutcome, error) {
	t.calls = append(t.calls, repo+"#"+string(rune('0'+number))+"@"+headSHA+" by "+author)
	return t.outcome, t.err
}

func ciShutdownObservation() stageObservation {
	return prstage.Observation{
		Lane: "contributor", Display: "acme/widget", Owner: "acme", Repo: "widget",
		Number: 7, HeadSHA: "head123", Author: "contributor",
		Reason: "check-failing:ci",
	}
}

func TestSuppressNudgeWithCIRerun(t *testing.T) {
	t.Run("a re-run that reached GitHub suppresses the nudge", func(t *testing.T) {
		transport := &ciShutdownRerunStubTransport{outcome: hgithub.CIShutdownRerunOutcome{Rerun: true}}
		c := &Engine{transport: transport}
		if !c.suppressNudgeWithCIRerun(context.Background(), ciShutdownObservation()) {
			t.Fatal("a settled re-run must suppress the contributor nudge")
		}
		if len(transport.calls) != 1 || transport.calls[0] != "acme/widget#7@head123 by contributor" {
			t.Fatalf("calls = %v, want one re-run for acme/widget#7@head123", transport.calls)
		}
	})
	t.Run("an in-flight re-run suppresses the nudge", func(t *testing.T) {
		c := &Engine{transport: &ciShutdownRerunStubTransport{outcome: hgithub.CIShutdownRerunOutcome{Waiting: true}}}
		if !c.suppressNudgeWithCIRerun(context.Background(), ciShutdownObservation()) {
			t.Fatal("an in-flight re-run must suppress the contributor nudge")
		}
	})
	t.Run("a re-run deferred by a saturated queue holds the nudge", func(t *testing.T) {
		c := &Engine{transport: &ciShutdownRerunStubTransport{outcome: hgithub.CIShutdownRerunOutcome{Skipped: hgithub.CIShutdownRerunSkippedQueueSaturated}}}
		if !c.suppressNudgeWithCIRerun(context.Background(), ciShutdownObservation()) {
			t.Fatal("a queue-saturated skip must hold the contributor nudge until the queue drains")
		}
	})
	t.Run("a skipped re-run lets the nudge proceed", func(t *testing.T) {
		for _, skipped := range []string{"not-shutdown", "already-rerun", "carried", "rerun-forbidden", "no-failed-runs"} {
			c := &Engine{transport: &ciShutdownRerunStubTransport{outcome: hgithub.CIShutdownRerunOutcome{Skipped: skipped}}}
			if c.suppressNudgeWithCIRerun(context.Background(), ciShutdownObservation()) {
				t.Fatalf("skipped %q must let the contributor nudge proceed", skipped)
			}
		}
	})
	t.Run("an error lets the nudge proceed", func(t *testing.T) {
		c := &Engine{transport: &ciShutdownRerunStubTransport{err: errors.New("github down")}}
		if c.suppressNudgeWithCIRerun(context.Background(), ciShutdownObservation()) {
			t.Fatal("an errored re-run must let the contributor nudge proceed")
		}
	})
	t.Run("a transport without the hook changes nothing", func(t *testing.T) {
		c := &Engine{transport: stubTransport{}}
		if c.suppressNudgeWithCIRerun(context.Background(), ciShutdownObservation()) {
			t.Fatal("a transport without the re-run hook must not suppress the nudge")
		}
	})
	t.Run("an observation without a head or repo changes nothing", func(t *testing.T) {
		transport := &ciShutdownRerunStubTransport{outcome: hgithub.CIShutdownRerunOutcome{Rerun: true}}
		c := &Engine{transport: transport}
		for _, obs := range []stageObservation{
			{Owner: "acme", Repo: "widget", Number: 7},
			{Owner: "acme", Repo: "", Number: 7, HeadSHA: "head123"},
			{Owner: "", Repo: "widget", Number: 7, HeadSHA: "head123"},
		} {
			if c.suppressNudgeWithCIRerun(context.Background(), obs) {
				t.Fatalf("observation %+v must not reach the re-run hook", obs)
			}
		}
		if len(transport.calls) != 0 {
			t.Fatalf("calls = %v, want none", transport.calls)
		}
	})
}
