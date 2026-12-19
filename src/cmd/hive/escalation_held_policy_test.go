package main

import (
	"context"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/github"
)

// The annotation native-queue-policy left on hivecommons/hive#25338 at
// 8fd92f33, as fetchFailureExcerpts records it ("<check>: <message>").
const heldByNeedsHumanAnnotation = "native-queue-policy: Unhandled error: Error: #7 is held by label needs-human; not eligible for admission (PR state, not a CI failure: re-evaluated on the next synchronize, ready_for_review or hold-label change)"

// heldPolicyPR is the shape of hivecommons/hive#25338 after its fix: every
// check green except native-queue-policy, which fails only because the
// hive's own needs-human is on, on a repo with no required checks known.
func heldPolicyPR(headSHA string) github.PullRequest {
	pr := redPR("widgets", 7, "hive-agent", headSHA)
	pr.FailingChecks = []string{github.NativeQueuePolicyCheck}
	pr.CIFailureAnnotations = heldByNeedsHumanAnnotation
	pr.Labels = []string{escalation.NeedsHumanLabel}
	return pr
}

func TestEscalationObservationHeldOnlyByNeedsHuman(t *testing.T) {
	cfg := escalationTestConfig()
	with := func(edit func(*github.PullRequest)) github.PullRequest {
		pr := heldPolicyPR("abc")
		edit(&pr)
		return pr
	}
	for _, tc := range []struct {
		name        string
		pr          github.PullRequest
		wantRed     bool
		wantPending bool
	}{
		{"only native-queue-policy, held by needs-human", heldPolicyPR("abc"), false, false},
		{"another check failing too", with(func(p *github.PullRequest) {
			p.FailingChecks = []string{github.NativeQueuePolicyCheck, "test"}
		}), true, false},
		{"native-queue-policy red for a provider", with(func(p *github.PullRequest) {
			p.CIFailureAnnotations = "native-queue-policy: Admission blocked: dco is failure on this PR"
		}), true, false},
		{"held by needs-human and another blocking label", with(func(p *github.PullRequest) {
			p.CIFailureAnnotations = strings.Replace(heldByNeedsHumanAnnotation, "label needs-human;", "label needs-human, do-not-merge/work-in-progress;", 1)
		}), true, false},
		{"needs-human already removed", with(func(p *github.PullRequest) { p.Labels = nil }), true, false},
		{"checks still running", with(func(p *github.PullRequest) { p.CIChecksRunning = true }), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := escalationObservation(cfg, tc.pr, nil)
			if o.Red != tc.wantRed || o.Pending != tc.wantPending {
				t.Errorf("Red = %v, Pending = %v; want Red = %v, Pending = %v", o.Red, o.Pending, tc.wantRed, tc.wantPending)
			}
		})
	}
}

// End to end, the #25338 incident: the hive escalates the PR, the next head
// is green except native-queue-policy held by that needs-human, and the
// sweep lifts its own label with one un-park comment.
func TestRunEscalationSweep_HeldOnlyByOwnNeedsHumanLifts(t *testing.T) {
	newTestEscalationStore(t)
	cfg := escalationTestConfig()
	w := &provenanceWriter{byApp: true}
	key := escalation.Key("acme/widgets", 7)
	escalateWidgets(t, cfg, w)

	got := runEscalationSweep(context.Background(), cfg, w, actionableWith(heldPolicyPR("sha-3")), nil, nil, discardLogger())
	if got[key] {
		t.Fatalf("escalated = %v, want the PR out of the escalated set", got)
	}
	if want := key + ": " + escalation.NeedsHumanLabel; len(w.removes) != 1 || w.removes[0] != want {
		t.Fatalf("removes = %v, want [%q]", w.removes, want)
	}
	if len(w.comments) != 2 {
		t.Fatalf("comments = %v, want the escalation comment and one un-park comment", w.comments)
	}
}

// A needs-human a person applied is never lifted, even when the only red
// check is native-queue-policy held by that label.
func TestRunEscalationSweep_HeldOnlyByPersonsNeedsHumanStays(t *testing.T) {
	newTestEscalationStore(t)
	cfg := escalationTestConfig()
	w := &provenanceWriter{byApp: true}
	pr := heldPolicyPR("sha-1")
	for i := 0; i < 3; i++ {
		got := runEscalationSweep(context.Background(), cfg, w, actionableWith(pr), nil, nil, discardLogger())
		if !got[escalation.Key("acme/widgets", 7)] {
			t.Fatalf("pass %d: escalated = %v, want the person's needs-human kept", i, got)
		}
	}
	if len(w.removes) != 0 || len(w.comments) != 0 || len(w.adds) != 0 {
		t.Fatalf("a person's needs-human was touched: comments=%v adds=%v removes=%v", w.comments, w.adds, w.removes)
	}
}
