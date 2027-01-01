package dashboard

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

const relayDraftPR = 26990

// relayDraftServer is a simple-workflow hive whose only open pull request is a
// draft of its own nothing has moved for four days. live is what GitHub answers
// for it at dispatch.
func relayDraftServer(t *testing.T, live *gh.PullRequest) (*Server, *ContributeWSHub) {
	t.Helper()
	s, hub := hiveReworkTestServer(t, nil)
	simpleMode(s, true)
	old := time.Now().Add(-4 * 24 * time.Hour)
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	repo := status.Repos[0]
	repo.OpenPrs = []any{FrontendPR{PullRequest: ghpkg.PullRequest{Number: relayDraftPR, Title: "docs: install page", Author: hiveReworkBot, HeadSHA: "ddd",
		Draft: true, Labels: []string{"author/hive"}, CreatedAt: old, UpdatedAt: old}}}
	status.Repos[0] = repo
	s.UpdateStatus(status)
	s.laneSnapshots().invalidate()
	hub.fixPRReadHook = func(context.Context, string, int) (*gh.PullRequest, error) { return live, nil }
	return s, hub
}

func relayDraftLive(draft bool) *gh.PullRequest {
	return &gh.PullRequest{Number: gh.Ptr(relayDraftPR), State: gh.Ptr("open"), Draft: gh.Ptr(draft), Head: &gh.PullRequestBranch{SHA: gh.Ptr("ddd")}}
}

// An idle relay is handed the hive's own stale draft, which has no stage
// record, once: the turn is counted and restarts the draft's idle clock
// (hivecommons/hive#27329).
func TestRelayIsHandedTheHivesOwnStaleDraft(t *testing.T) {
	s, hub := relayDraftServer(t, relayDraftLive(true))
	msg, filtered := hub.selectLaneReworkTask(laneReworkScanner(hub, laneReworkAuthor), time.Now())
	if msg == nil || msg.Kind != taskKindFixPR || msg.Number != relayDraftPR {
		t.Fatalf("relay got %+v (filtered %v), want the draft", msg, filtered)
	}
	if len(msg.FixPRs) != 1 || len(msg.FixPRs[0].ReviewAsks) != 1 || msg.FixPRs[0].ReviewAsks[0] != finishDraftAsk || !strings.Contains(msg.Prompt, finishDraftAsk) {
		t.Fatalf("the task must say what the job is: %+v", msg.FixPRs)
	}
	turn, ok := s.ownDraftTurns().last(s.canonicalLaneRepo(oneFixerRepo), relayDraftPR, "ddd")
	if !ok || turn.Count != 1 {
		t.Fatalf("turn = %+v %v, want one booked", turn, ok)
	}
	s.laneSnapshots().invalidate()
	if msg, _ := hub.selectLaneReworkTask(laneReworkScanner(hub, laneReworkAuthor), time.Now()); msg != nil {
		t.Fatalf("a second relay was handed the same draft: %+v", msg)
	}
}

// A draft somebody marked ready since the lane listed it reaches no worker, so
// no turn is counted and the row rests before it is tried again.
func TestRelayDraftFinishedBeforeDispatchCountsNoTurn(t *testing.T) {
	s, hub := relayDraftServer(t, relayDraftLive(false))
	if msg, _ := hub.selectLaneReworkTask(laneReworkScanner(hub, laneReworkAuthor), time.Now()); msg != nil {
		t.Fatalf("handed out a finished draft: %+v", msg)
	}
	if hub.fixQueueHolds(fixqueue.Key(oneFixerRepo, relayDraftPR)) {
		t.Fatal("the finished draft stayed queued")
	}
	if turn, _ := s.ownDraftTurns().last(s.canonicalLaneRepo(oneFixerRepo), relayDraftPR, "ddd"); turn.Count != 0 || !turn.At.IsZero() {
		t.Fatalf("turn = %+v, want none counted and the idle clock untouched", turn)
	}
	s.laneSnapshots().invalidate()
	if msg, filtered := hub.selectLaneReworkTask(laneReworkScanner(hub, laneReworkAuthor), time.Now()); msg != nil || filtered[filterReworkCooldown] != 1 {
		t.Fatalf("msg %+v filtered %v, want the row resting", msg, filtered)
	}
}

// A lent key can push a branch but neither mark the draft ready nor close it.
func TestRelayDraftIsNotLentAKey(t *testing.T) {
	lp := newLentPushHub(t, config.FixLentPushAlways)
	it := fixqueue.Item{Repo: "org/r", Number: 7, HeadSHA: "abc", OpenedAt: time.Now().Add(-time.Hour)}
	if got := lp.hub.takeableFixes(lp.reader, []fixqueue.Item{it}); got[it.Key()] != fixTakeLent {
		t.Fatalf("ordinary fix = %v, want lent", got)
	}
	it.Cause.Signature = finishDraftReason
	if got := lp.hub.takeableFixes(lp.reader, []fixqueue.Item{it}); len(got) != 0 {
		t.Fatalf("draft = %v, want it kept for a relay that can finish it", got)
	}
}

// Detailed mode also offers the hive's own stale draft to an idle relay, and
// stops offering it when hub.pr_wait_own_draft_idle is off (hivecommons/hive#29304).
func TestDetailedModeRelayIsHandedTheHivesOwnStaleDraft(t *testing.T) {
	s, hub := relayDraftServer(t, relayDraftLive(true))
	simpleMode(s, false)
	s.deps.Config.Hub.PRWaitOwnDraftIdle = config.PRWaitOff
	if msg, _ := hub.selectLaneReworkTask(laneReworkScanner(hub, laneReworkAuthor), time.Now()); msg != nil {
		t.Fatalf("with hub.pr_wait_own_draft_idle=off, relay got %+v, want nil", msg)
	}

	s.deps.Config.Hub.PRWaitOwnDraftIdle = ""
	s.laneSnapshots().invalidate()
	msg, filtered := hub.selectLaneReworkTask(laneReworkScanner(hub, laneReworkAuthor), time.Now())
	if msg == nil || msg.Kind != taskKindFixPR || msg.Number != relayDraftPR {
		t.Fatalf("detailed mode relay got %+v (filtered %v), want the draft", msg, filtered)
	}
	if len(msg.FixPRs) != 1 || len(msg.FixPRs[0].ReviewAsks) != 1 || msg.FixPRs[0].ReviewAsks[0] != finishDraftAsk || !strings.Contains(msg.Prompt, finishDraftAsk) {
		t.Fatalf("the task must say what the job is: %+v", msg.FixPRs)
	}
	turn, ok := s.ownDraftTurns().last(s.canonicalLaneRepo(oneFixerRepo), relayDraftPR, "ddd")
	if !ok || turn.Count != 1 {
		t.Fatalf("turn = %+v %v, want one booked", turn, ok)
	}
}

// A REST lane claim of the hive's own stale draft in detailed mode also books
// an own-draft turn, restarting its idle clock so releasing without pushing
// does not immediately re-offer the same head (hivecommons/hive#29304).
func TestDetailedModeRESTClaimBooksOwnDraftTurn(t *testing.T) {
	s, _ := relayDraftServer(t, relayDraftLive(true))
	simpleMode(s, false)
	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, relayDraftPR); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("detailed mode REST claim = %d %v, want claimed", code, body)
	}
	turn, ok := s.ownDraftTurns().last(s.canonicalLaneRepo(oneFixerRepo), relayDraftPR, "ddd")
	if !ok || turn.Count != 1 || turn.At.IsZero() {
		t.Fatalf("turn = %+v %v, want one booked with timestamp", turn, ok)
	}
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/release", oneFixerFarm, map[string]any{
		"role": "scanner", "repo": oneFixerRepo, "number": relayDraftPR, "instance": oneFixerWorker,
		"outcome": "completed", "reason": clankerLaneReleaseNoHead,
	}); rec.Code != http.StatusOK {
		t.Fatalf("release = %d %s", rec.Code, rec.Body.String())
	}
	s.laneSnapshots().invalidate()
	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, relayDraftPR); code == http.StatusOK {
		t.Fatalf("re-offered immediately after REST claim release: %d %v", code, body)
	}
}
