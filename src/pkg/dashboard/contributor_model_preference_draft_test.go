package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// staleDraftIssue is the issue the hive's own stale draft #26990 covers.
const staleDraftIssue = 26980

// staleDraftLaneClaim is a role-work worker that sends no model claiming that
// draft, while a relay with no role waits on a preferred model. offered says
// whether the issue is on offer; access is what the relay may push.
func staleDraftLaneClaim(t *testing.T, offered bool, access fixAccess) map[string]any {
	t.Helper()
	s, hub := relayDraftServer(t, relayDraftLive(true))
	s.deps.Config.Hub.ContributeModelPreference = []string{"claude-opus-5*"}
	s.deps.IssueClaimed = func(_ string, number int) (ghpkg.IssueClaim, bool) {
		return ghpkg.IssueClaim{Repo: oneFixerRepo, Issue: staleDraftIssue, PRRepo: oneFixerRepo, PRNumber: relayDraftPR,
			PRState: ghpkg.PRStateOpen, Closing: true, NeverMerges: true}, number == staleDraftIssue
	}
	if offered {
		s.statusMu.Lock()
		s.status.Repos[0].ActionableIssues = []any{map[string]any{
			"number": float64(staleDraftIssue), "title": "docs: no install page", "author": "bob",
			"url": "https://github.com/hivecommons/hive/issues/26980", "labels": []any{"stage/010-actionable"},
		}}
		s.statusMu.Unlock()
	}
	hub.fixPushAccessHook = fixAccessByLogin(map[string]fixAccess{laneReworkOther: access}, fixAccessAllowed)
	preferred := laneReworkScanner(hub, laneReworkOther)
	preferred.role, preferred.clankerAgent, preferred.model = "", false, preferredModelForTest
	s.contributorRotationStore().Ask(rotationAsk{Worker: relayRotationWorker(preferred), Login: laneReworkOther, Model: preferredModelForTest}, time.Now())
	_, body := oneFixerLaneClaim(t, s, oneFixerWorker, relayDraftPR)
	return body
}

// A draft an ended hive task left is offered twice: to a role's lane as the
// pull request, and to a relay with no role as its issue. Observed 2026-12-28
// on hivecommons/hive#27716 (hive v6): a scanner worker that sent no model took
// it five seconds after it went on offer, past idle relays on Claude Opus.
func TestModelPreferenceStaleDraft(t *testing.T) {
	t.Run("kept for the relay with no role", func(t *testing.T) {
		body := staleDraftLaneClaim(t, true, fixAccessAllowed)
		if body["status"] == "claimed" {
			t.Fatal("the stale draft went to a worker with no model past an idle preferred relay that can take its issue")
		}
		if body["status"] != laneClaimStatusWithheld || body["withheld_reason"] != preferenceReason {
			t.Fatalf("claim = %v, want the draft kept for the preferred model", body)
		}
	})
	// The relay can only use that wait if the issue is not still refused as
	// too fresh when the relay asks.
	t.Run("the too-fresh refusal ends when the draft is quiet", func(t *testing.T) {
		updated := time.Now().Add(20*time.Second - unfinishedDraftQuietFor)
		hub, _ := unfinishedDraftTestHub(t, unfinishedDraftTestFacts(updated))
		if got := unfinishedDraftTestType(hub.selectTask(unfinishedDraftTestRelay("myorg", "c-ud-owner"))); got != "task_unavailable" {
			t.Fatalf("setup: a draft that is not quiet yet was handed out: %s", got)
		}
		_, until, blocked := hub.assignBlockedRefusal(fixqueue.Key("myorg/repo1", 101), time.Now())
		if !blocked {
			t.Fatal("setup: the refusal was not remembered")
		}
		if quiet := updated.Add(unfinishedDraftQuietFor); until.After(quiet.Add(time.Second)) {
			t.Fatal("the issue stays refused as too fresh after its draft went quiet")
		}
	})
}

// Nothing is kept for a relay that could not take the draft. Each case is a
// subtest: two servers in one test share a claim ledger, and the second claim
// is then answered "renewed".
func TestModelPreferenceStaleDraftIsNotKeptInVain(t *testing.T) {
	t.Run("the issue is not on offer", func(t *testing.T) {
		if body := staleDraftLaneClaim(t, false, fixAccessAllowed); body["status"] != "claimed" {
			t.Fatalf("claim = %v, want claimed", body["status"])
		}
	})
	t.Run("the relay cannot push the draft", func(t *testing.T) {
		if body := staleDraftLaneClaim(t, true, fixAccessDenied); body["status"] != "claimed" {
			t.Fatalf("claim = %v, want claimed", body["status"])
		}
	})
}
