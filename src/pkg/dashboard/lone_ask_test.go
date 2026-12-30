package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// loneAskRow is a trusted pull request parked where "Let hive decide" would be
// the only button.
func loneAskRow(f *autoActionFixture) StageTrackerItem {
	it := f.it
	it.hiveAuthored, it.NeedsHuman, it.Stage = true, true, stagelabels.NeedsDecision.Number()
	it.Reason = "check-failing:unit"
	it.CIActivity = &StageTrackerActivity{Head: it.Head, State: "failing", ChecksTotal: 1, ChecksFailed: 1, ChecksFailing: []string{"unit"}}
	it.DecisionNeeded = &StageTrackerDecision{Question: "What next?", BlockerReason: "worker-finding", Options: []StageTrackerDecisionOption{decisionDelegateOption(false, "")}}
	it.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonDecision}}
	return it
}

func resolveRows(s *Server, at time.Time, items ...StageTrackerItem) []StageTrackerItem {
	resp := StageTrackerResponse{Items: items, GeneratedAt: at}
	s.stageTrackerApplyConsistency(&resp)
	return resp.Items
}

// The owner, on four rows whose only button was "Let hive decide": "this should
// just be automated to do what is needed". The hive takes that step on its next
// sweep, the row asks nothing meanwhile, and its history says what was decided.
func TestNoRowSitsWithLetHiveDecideAlone(t *testing.T) {
	f := newAutoActionFixture(t, &repoItemDecisionMock{prMergeState: "blocked", prRedCI: true})
	f.s.deps.Config.Hub.PRTakeoverLimit = nil
	rows := resolveRows(f.s, f.at, loneAskRow(f))
	if row := rows[0]; !row.loneAsk || row.Simple.NeedsDecision || row.DecisionNeeded != nil {
		t.Fatalf("row = %+v, lone ask = %v; want no ask while the hive has a step of its own", *row.Simple, row.loneAsk)
	}
	if n := f.s.takeLoneAsks(t.Context(), rows, f.store, f.at); n != 1 {
		t.Fatalf("sweep acted on %d rows, want 1", n)
	}
	posted, asked := f.decisions()
	if asked || len(posted) != 1 {
		t.Fatalf("asked = %v, decisions = %v; want one decision of the hive's and no ask", asked, posted)
	}
	items := []StageTrackerItem{f.it}
	f.s.applyActionHistory(items)
	if h := items[0].ActionHistory; len(h) != 1 || h[0].Action != "The hive decided" || h[0].Note == "" {
		t.Fatalf("history = %+v, want what the hive decided", h)
	}
	// The same sweep, and the pause after it, do not repeat the step.
	if n := f.s.takeLoneAsks(t.Context(), rows, f.store, f.at.Add(time.Minute)); n != 0 {
		t.Fatal("the step was repeated without a pause")
	}
	if row := resolveRows(f.s, f.at, loneAskRow(f))[0]; row.Simple.NeedsDecision {
		t.Fatalf("between two steps the row asks: %+v", *row.Simple)
	}
}

// What a person owns still asks, with the button.
func TestALoneAskThatIsAPersonsStillAsks(t *testing.T) {
	for name, edit := range map[string]func(*StageTrackerItem){
		"a sentinel alert":       func(it *StageTrackerItem) { it.SentinelAlert = true },
		"an outside contributor": func(it *StageTrackerItem) { it.hiveAuthored = false },
		"owner only":             func(it *StageTrackerItem) { it.Labels = []string{"needs-owner"} },
		"a person's needs-human": func(it *StageTrackerItem) {
			it.Labels, it.needsHumanMark = []string{"needs-human"}, &needsHumanMark{By: "ada"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newAutoActionFixture(t, &repoItemDecisionMock{prMergeState: "blocked", prRedCI: true})
			f.s.deps.Config.Hub.PRTakeoverLimit = nil
			it := loneAskRow(f)
			edit(&it)
			if f.s.loneAskComing(it, StageTrackerSimple{NeedsDecision: true, Stage: simpleStagePR, Fact: simpleFactStuck}) {
				t.Fatal("the hive would decide this by itself")
			}
		})
	}
}

// hivecommons/hive#28104 on 2026-12-29: sent back because its base changed
// workflow files, green, approved, its author offline. The row read "Review ·
// passed" with "Approve and merge", no "Let hive decide", and "nobody else will
// fix it".
func TestASentBackForkIsNoPassedReview(t *testing.T) {
	row := func() StageTrackerItem {
		it := consistencyPR(stagelabels.ReturnedToContributor.Number(), "passing", reviewStateApproved)
		it.Reason, it.Author, it.AuthorKind, it.authorTrusted = prstage.AutoMergeReasonForkWorkflowUpdate, "sam", authorKindClanker, true
		it.Push = nil
		return it
	}
	if s := consistencyApply(row()).Items[0].Simple; s.NeedsDecision || s.Stage != simpleStagePR || s.Fact != simpleFactFixOwed {
		t.Fatalf("while somebody owes the push: %+v, want PR in progress and no ask", *s)
	}
	gone := row()
	gone.Adoption = &StageTrackerAdoption{Author: "sam", Due: true}
	gone.WaitingOnYou, gone.WaitKind = true, waitKindReturnedOffline
	gone.DecisionNeeded = decisionForWaitingOnContributor(gone, false, time.Now())
	resp := consistencyApply(gone)
	s := resp.Items[0].Simple
	if !s.NeedsDecision || s.NoDelegate || s.Approve != "" || s.Stage != simpleStagePR || s.Fact != simpleFactStuck {
		t.Fatalf("with nobody left: %+v, want PR in progress · stuck with Let hive decide and no approval", *s)
	}
	if facts := stageTrackerAskFacts(resp.Items[0]); facts.MergeKind != "" {
		t.Fatalf("merge kind = %q, want none: the pull request changes no workflow file", facts.MergeKind)
	}
}

func TestWorkerNoteAsks(t *testing.T) {
	for note, want := range map[string]bool{
		"should the old flag stay or go?":                                true,
		"the retention period needs a decision from the owner":           true,
		"waiting for the maintainer":                                     true,
		"the changes the review asks to drop are not in this diff":       false,
		"removing it requires amend + force-push, which this key cannot": false,
	} {
		if got := workerNoteAsks(note); got != want {
			t.Errorf("workerNoteAsks(%q) = %v, want %v", note, got, want)
		}
	}
	if d := config.DefaultPRTakeoverLimit; d != 1 || !strings.Contains(simpleHeldRetry, "again") {
		t.Fatalf("default immediate offers = %d, want 1", d)
	}
}
