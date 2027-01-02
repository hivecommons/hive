package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/beads"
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

// TestWorkerVerdictDispatcherSkipsWithheldWork: the websocket task selector —
// the surface that commits a claim — must not hand a relay an issue the one
// verdict gives to a bound workflow's own agent while every ladder surface
// withholds it (#28659). Before the inline twin, the listing refused the
// issue and selectTask still assigned it: two workers on one item.
func TestWorkerVerdictDispatcherSkipsWithheldWork(t *testing.T) {
	store := depTestStore(t)
	hub, s := depTestHub(t, map[string]*beads.Store{"scanner": store})
	// The board's last build leaves #601's offer on its row: the workflow
	// hands it to its own agent.
	offer := stageengine.WorkerOffer{Known: true, Offered: true, Worker: "drafter", Workflow: true}
	row := actionableIssueRow(601)
	row.Repo = "projectbluefin/dakota"
	row.workerOffer = &offer
	now := time.Now()
	s.stageTrackerCacheMu.Lock()
	s.stageTrackerCache = stageTrackerCache{generatedAt: now, items: []StageTrackerItem{row}}
	s.stageTrackerCacheMu.Unlock()

	// Control: with the setting legacy the first eligible issue, #601, is
	// offered and assigned, as before.
	assertQueue(t, hub, 601, 700)
	assertAssigns(t, hub, 601)

	// Evaluate: the ladder withholds #601 and the dispatcher hands the relay
	// the other issue, not the one the workflow kept.
	s.deps.Config.Decisions.WorkerVerdict = config.WorkerVerdictEvaluate
	assertQueue(t, hub, 700)
	assertAssigns(t, hub, 700)
}

// TestWorkerVerdictSeenKeepsNoTransientHub: the seen map is keyed by the
// server a hub serves, so the transient hubs a hub-less server builds per
// lane pass (laneAdmissionHub) must not each leave an entry behind — they
// share their server's one entry, which the first report of a new server
// adds, and the map does not grow per pass.
func TestWorkerVerdictSeenKeepsNoTransientHub(t *testing.T) {
	s := newTestServer()
	workerVerdictSeen.Lock()
	before := len(workerVerdictSeen.byServer)
	workerVerdictSeen.Unlock()
	offer := stageengine.WorkerOffer{Known: true, Reason: "live issue claim"}
	for i := 0; i < 3; i++ {
		workerVerdictReport(&ContributeWSHub{server: s}, "acme/repo#1", true, offer, admissionOutcome{})
	}
	workerVerdictSeen.Lock()
	grew := len(workerVerdictSeen.byServer) - before
	seen := workerVerdictSeen.byServer[s]
	workerVerdictSeen.Unlock()
	if grew != 1 || seen == nil || seen["acme/repo#1"] == "" {
		t.Fatalf("three transient hubs of one server left %d new seen entries, want the one they share", grew)
	}
}

// TestWorkerVerdictWithheldRowsOnTheBoard: the interplay the verdict pass
// alone does not show — with the board on legacy, the row's own fields stay
// as built, but the board's withheld rows read the same gated ladder as the
// lane's, so #601 is refused under worker_verdict from the build that has
// offers onward (#28659).
func TestWorkerVerdictWithheldRowsOnTheBoard(t *testing.T) {
	store := depTestStore(t)
	hub, s := depTestHub(t, map[string]*beads.Store{"scanner": store})
	s.deps.Config.Decisions.WorkerVerdict = config.WorkerVerdictEvaluate
	offer := stageengine.WorkerOffer{Known: true, Offered: true, Worker: "drafter", Workflow: true}
	row := actionableIssueRow(601)
	row.Repo = "projectbluefin/dakota"
	row.workerOffer = &offer
	now := time.Now()
	s.stageTrackerCacheMu.Lock()
	s.stageTrackerCache = stageTrackerCache{generatedAt: now, items: []StageTrackerItem{row}}
	s.stageTrackerCacheMu.Unlock()

	refusals, _ := admissionWithheldRefusals(hub, s.status.Repos, now, nil)
	w, ok := refusals["projectbluefin/dakota#601"]
	if !ok {
		t.Fatalf("withheld = %v, want #601 refused under worker_verdict", refusals)
	}
	if w.Reason != withheldReasonVerdict {
		t.Fatalf("reason = %q, want %q", w.Reason, withheldReasonVerdict)
	}
	if w.Detail == "" {
		t.Error("the withheld row names no detail: an operator reads who takes it")
	}
	// #700 keeps the ladder's answer: the verdict said nothing for it.
	if _, refused := refusals["projectbluefin/dakota#700"]; refused {
		t.Error("#700 has no verdict and must keep the ladder's answer")
	}
}

// TestStaleClaimAdmissionMirrorsTheVerdictGate: the verdict gate is a
// per-issue ladder gate (#28659), so the takeover mirrors it by hand like
// every other one — a lapsed claim must not reopen an issue the one verdict
// hands to a bound workflow's own agent.
func TestStaleClaimAdmissionMirrorsTheVerdictGate(t *testing.T) {
	s := fixingLaneTestServer(t)
	hub := s.laneAdmissionHub()
	now := time.Now()
	offer := stageengine.WorkerOffer{Known: true, Offered: true, Worker: "drafter", Workflow: true}
	ladder := &admissionLadder{
		hub: hub,
		now: now,
		verdict: workerVerdictLadder{mode: config.WorkerVerdictEvaluate,
			offers: map[string]stageengine.WorkerOffer{workerVerdictKey("myorg/repo1", 386): offer}},
	}
	it := claimedBoardRow(386, trackerNumberClaimed, "dana", authorKindClanker)
	w, refused := staleClaimAdmission(ladder, hub, it, now)
	if !refused {
		t.Fatal("an issue the verdict hands to the workflow's own agent must not be offered through the takeover")
	}
	if w.Reason != withheldReasonVerdict {
		t.Fatalf("withheld reason = %q, want %q", w.Reason, withheldReasonVerdict)
	}
	if w.Detail == "" {
		t.Error("the withheld row names no detail: an operator reads who takes it")
	}
	// Report keeps the takeover's answer, and legacy never reads the verdict.
	ladder.verdict.mode = config.WorkerVerdictReport
	if _, refused := staleClaimAdmission(ladder, hub, it, now); refused {
		t.Error("report mode must keep the takeover's answer")
	}
	ladder.verdict.mode = config.WorkerVerdictLegacy
	if _, refused := staleClaimAdmission(ladder, hub, it, now); refused {
		t.Error("legacy mode must keep the takeover's answer")
	}
}
