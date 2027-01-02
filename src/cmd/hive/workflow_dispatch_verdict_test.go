package main

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// A hand-out is the verdict's answer only when the verdict gives the item to
// the workflow profile the hand-out fills (hivecommons/hive#28659).
func TestWorkflowHandoffAccepts(t *testing.T) {
	accepts := workflowHandoffAccepts(" Drafter ")
	for _, tc := range []struct {
		name  string
		offer stageengine.WorkerOffer
		want  bool
	}{
		{"its profile", stageengine.WorkerOffer{Known: true, Offered: true, Worker: "drafter", Workflow: true}, true},
		{"another profile", stageengine.WorkerOffer{Known: true, Offered: true, Worker: "verifier", Workflow: true}, false},
		{"a hive worker of the same name", stageengine.WorkerOffer{Known: true, Offered: true, Worker: "drafter"}, false},
		{"a contributor", stageengine.WorkerOffer{Known: true, Offered: true, Worker: stageengine.WorkerContributor}, false},
		{"nobody", stageengine.WorkerOffer{Known: true, Reason: "on hold"}, false},
	} {
		if got := accepts(tc.offer); got != tc.want {
			t.Errorf("%s: accepts = %v, want %v", tc.name, got, tc.want)
		}
	}
	if workflowHandoffAccepts("")(stageengine.WorkerOffer{Known: true, Offered: true, Workflow: true}) {
		t.Error("a hand-out with no profile accepted a profile-less offer")
	}
}

// With no dashboard, or decisions.worker_verdict legacy, the dispatch pass
// hands off every item it found and the implementing kicks keep every issue.
func TestVerdictGatesWithNoAnswerKeepEverything(t *testing.T) {
	items := []github.WorkflowDispatch{
		{Repo: "org/r", Number: 1, Kind: workflowmodel.KindIssue, Target: workflowmodel.DispatchTarget{Profile: "drafter"}},
		{Repo: "org/r", Number: 2, Kind: workflowmodel.KindPR, Target: workflowmodel.DispatchTarget{Profile: "verifier"}},
	}
	if got := withoutVerdictWithheldHandoffs(dashboard.KickVerdictOf(nil, time.Now()), items, nil); len(got) != 2 {
		t.Fatalf("hand-offs = %d, want 2", len(got))
	}
	gate := implementingKickVerdictGate(nil, nil, time.Now())
	if _, withhold := gate(github.Issue{Repo: "r", Number: 1}); withhold {
		t.Fatal("no dashboard withheld an issue from an implementing kick")
	}
}
