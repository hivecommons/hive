package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/worksource"
)

func workerVerdictConfig(mode string, level int) *config.Config {
	cfg := &config.Config{}
	cfg.Decisions.WorkerVerdict = mode
	cfg.ACMMLevel = &level
	return cfg
}

func actionableIssueRow(number int) StageTrackerItem {
	return StageTrackerItem{Kind: "issue", Repo: "acme/repo", Number: number,
		Stage: stagelabels.Actionable.Number(), Simple: &StageTrackerSimple{Stage: simpleStageOpen}}
}

// TestWorkerVerdictLegacyComputesNothing: the default computes no offer and
// leaves every row as built.
func TestWorkerVerdictLegacyComputesNothing(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: &config.Config{}}
	resp := &StageTrackerResponse{Items: []StageTrackerItem{actionableIssueRow(1)}}
	stageTrackerVerdictPass(s, resp)
	if resp.Items[0].workerOffer != nil || resp.Items[0].Simple.Verdict != nil {
		t.Fatalf("legacy computed an offer %+v or a verdict %+v", resp.Items[0].workerOffer, resp.Items[0].Simple.Verdict)
	}
}

// TestWorkerVerdictPassLeavesTheBoardAlone: the lanes' setting computes the
// offer but, while the board stays legacy, no row field moves.
func TestWorkerVerdictPassLeavesTheBoardAlone(t *testing.T) {
	for level, want := range map[int]bool{4: true, 2: false} {
		s := newTestServer()
		s.deps = &Dependencies{Config: workerVerdictConfig(config.WorkerVerdictReport, level)}
		it := actionableIssueRow(2)
		before := *it.Simple
		resp := &StageTrackerResponse{Items: []StageTrackerItem{it}}
		stageTrackerVerdictPass(s, resp)
		got := resp.Items[0]
		if got.workerOffer == nil || got.workerOffer.ToContributor() != want {
			t.Fatalf("L%d offer = %+v, want offered to a contributor %v", level, got.workerOffer, want)
		}
		if got.Simple.Verdict != nil || got.Simple.Why != before.Why || got.Simple.Stage != before.Stage {
			t.Fatalf("L%d: the lanes' setting moved the board row: %+v", level, *got.Simple)
		}
	}
}

// TestWorkerOfferIndexReadsFreshBuildOnly: an old build is no answer.
func TestWorkerOfferIndexReadsFreshBuildOnly(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	offer := stageengine.WorkerOffer{Known: true, Offered: true, Worker: stageengine.WorkerContributor}
	s := newTestServer()
	row := actionableIssueRow(3)
	row.workerOffer = &offer
	pr := StageTrackerItem{Kind: "pr", Repo: "acme/repo", Number: 4, workerOffer: &offer}
	s.stageTrackerCache = stageTrackerCache{generatedAt: now.Add(-time.Minute), items: []StageTrackerItem{row, pr}}
	idx := workerOfferIndex(s, now)
	if len(idx) != 1 || !idx[workerVerdictKey("Acme/Repo", 3)].ToContributor() {
		t.Fatalf("index = %+v, want the one issue row", idx)
	}
	s.stageTrackerCache.generatedAt = now.Add(-workerVerdictMaxAge - time.Second)
	if idx := workerOfferIndex(s, now); idx != nil {
		t.Fatalf("an old build answered: %+v", idx)
	}
}

// TestWorkerVerdictGate: evaluate withholds what the verdict does not hand a
// contributor; report and legacy keep the ladder's answer; an unknown offer
// and an operator hold are left alone.
func TestWorkerVerdictGate(t *testing.T) {
	repo := FrontendRepo{Full: "acme/repo", Name: "repo"}
	issue := map[string]any{"title": "t", "url": "u"}
	ref := worksource.Ref{Repo: "acme/repo", Number: 7}
	offered := admissionOutcome{offered: &ReadyQueueItem{Repo: "acme/repo", Number: 7}}
	withheld := admissionOutcome{withheld: &AdmissionWithheldItem{Repo: "acme/repo", Number: 7, Reason: withheldReasonCooldown}}
	held := admissionOutcome{heldItem: &ReadyQueueItem{Repo: "acme/repo", Number: 7, Held: true}}
	workflowAgent := stageengine.WorkerOffer{Known: true, Offered: true, Worker: "drafter", Workflow: true}
	contributor := stageengine.WorkerOffer{Known: true, Offered: true, Worker: stageengine.WorkerContributor}
	nobody := stageengine.WorkerOffer{Known: true, Reason: "live issue claim"}
	unknown := stageengine.WorkerOffer{Reason: "no workflow bundle"}

	ladder := func(mode string, offer stageengine.WorkerOffer) *admissionLadder {
		return &admissionLadder{verdict: workerVerdictLadder{mode: mode,
			offers: map[string]stageengine.WorkerOffer{workerVerdictKey("acme/repo", 7): offer}}}
	}
	for _, tc := range []struct {
		name  string
		mode  string
		offer stageengine.WorkerOffer
		in    admissionOutcome
		want  string // "offered", "withheld:<reason>", "held"
	}{
		{"evaluate: workflow agent takes it", config.WorkerVerdictEvaluate, workflowAgent, offered, "withheld:" + withheldReasonVerdict},
		{"evaluate: nobody", config.WorkerVerdictEvaluate, nobody, offered, "withheld:" + withheldReasonVerdict},
		{"evaluate: agree", config.WorkerVerdictEvaluate, contributor, offered, "offered"},
		{"evaluate: ladder gate stands", config.WorkerVerdictEvaluate, contributor, withheld, "withheld:" + withheldReasonCooldown},
		{"evaluate: unknown keeps ladder", config.WorkerVerdictEvaluate, unknown, offered, "offered"},
		{"evaluate: operator hold", config.WorkerVerdictEvaluate, nobody, held, "held"},
		{"report keeps ladder", config.WorkerVerdictReport, workflowAgent, offered, "offered"},
		{"legacy keeps ladder", config.WorkerVerdictLegacy, nobody, offered, "offered"},
	} {
		got := ladder(tc.mode, tc.offer).workerVerdictGate(repo, issue, ref, tc.in)
		var answer string
		switch {
		case got.heldItem != nil:
			answer = "held"
		case got.offered != nil:
			answer = "offered"
		case got.withheld != nil:
			answer = "withheld:" + got.withheld.Reason
		}
		if answer != tc.want {
			t.Errorf("%s: got %s, want %s", tc.name, answer, tc.want)
		}
		if tc.want == "withheld:"+withheldReasonVerdict && got.withheld.Detail == "" {
			t.Errorf("%s: the withheld row names no detail", tc.name)
		}
	}
}
