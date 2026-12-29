package dashboard

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// laneDraftServer is a lane server with issues #1 and #2, where draft pull
// request #202 is the never-merge claim on #1.
func laneDraftServer(t *testing.T, facts unfinishedDraftFacts) *Server {
	t.Helper()
	s, hub := oneWorkerServer(t, 1, 2)
	s.deps.IssueClaimed = func(_ string, number int) (ghpkg.IssueClaim, bool) {
		if number != 1 {
			return ghpkg.IssueClaim{}, false
		}
		return ghpkg.IssueClaim{Repo: oneWorkerRepo, Issue: 1, PRRepo: oneWorkerRepo, PRNumber: 202,
			PRURL: "https://github.com/myorg/repo1/pull/202", PRState: ghpkg.PRStateOpen,
			Closing: true, NeverMerges: true}, true
	}
	hub.unfinishedDraftHook = func(context.Context, string, int) (unfinishedDraftFacts, error) {
		return facts, nil
	}
	return s
}

// A lane claim carries no instruction to finish a draft, so it must not get an
// issue whose hive task draft is unfinished. Observed 2026-12-29 on
// hivecommons/forager#764 (hive v6): a lane worker got the issue 20 minutes
// after its draft last moved, reported blocked on that draft, and the hive
// parked the issue until the draft closes.
func TestUnfinishedDraft_LaneClaimIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		age  time.Duration
	}{
		{"fresh", 5 * time.Minute},
		{"quiet", 2 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := laneDraftServer(t, unfinishedDraftTestFacts(time.Now().Add(-tc.age)))
			code, body := oneWorkerLaneClaim(t, s, "farm-w1", 1)
			if code != http.StatusConflict {
				t.Fatalf("%s: a lane worker was granted an issue whose hive task draft is not finished", tc.name)
			}
			if body["status"] != "not_in_lane" || body["withheld_reason"] != withheldReasonLiveGate {
				t.Errorf("claim answer = %v, want not_in_lane live_gate", body)
			}
			if _, live := s.clankerLaneClaims().liveClaim("scanner", oneWorkerRepo, 1); live {
				t.Errorf("the refused claim was written to the ledger")
			}
			if code, body := oneWorkerLaneClaim(t, s, "farm-w2", 2); code != http.StatusOK || body["status"] != "claimed" {
				t.Errorf("claim on the issue with no draft = %d %v, want claimed", code, body)
			}
		})
	}
}

// The refusal must not be remembered against the issue: the relay that is
// meant to finish the draft is still handed it.
func TestUnfinishedDraft_RefusedLaneClaimLeavesTheDraftForTheRelay(t *testing.T) {
	s := laneDraftServer(t, unfinishedDraftTestFacts(time.Now().Add(-2*time.Hour)))
	if code, body := oneWorkerLaneClaim(t, s, "farm-w1", 1); code != http.StatusConflict {
		t.Fatalf("lane claim on the draft's issue = %d %v, want 409", code, body)
	}
	msg := s.contributeHub.selectTask(oneWorkerRelay(s.contributeHub, "myorg", "conn-owner"))
	if msg == nil || msg.Type != "task_assign" || msg.Number != 1 {
		t.Fatalf("relay was handed %+v, want #1", msg)
	}
	if !strings.Contains(msg.Prompt, "UNFINISHED DRAFT PULL REQUEST") {
		t.Fatalf("the relay was handed #1 without the unfinished-draft section")
	}
}

func TestUnfinishedDraft_LaneClaimRefusalHidesTheForgeError(t *testing.T) {
	s := laneDraftServer(t, unfinishedDraftFacts{})
	s.contributeHub.unfinishedDraftHook = func(context.Context, string, int) (unfinishedDraftFacts, error) {
		return unfinishedDraftFacts{}, errors.New("GET https://forge.example/pulls/202: 502")
	}
	code, body := oneWorkerLaneClaim(t, s, "farm-w1", 1)
	if code != http.StatusConflict || body["withheld_reason"] != withheldReasonLiveGate {
		t.Fatalf("claim with an unreadable draft = %d %v, want 409 live_gate", code, body)
	}
	reason, _ := body["reason"].(string)
	if !strings.Contains(reason, "could not be read") || strings.Contains(fmt.Sprint(body), "forge.example") {
		t.Fatalf("refusal = %v, want it to say the draft could not be read, without the forge error", body)
	}
}

// A Forgejo repository can pass the admission ladder, so the draft gate itself
// must not read GitHub for it.
func TestUnfinishedDraft_LaneDraftGateReadsNothingOnAnotherForge(t *testing.T) {
	s := laneDraftServer(t, unfinishedDraftTestFacts(time.Now().Add(-5*time.Minute)))
	s.deps.Config.Project.RepoPolicies = []config.RepoPolicy{{Repo: oneWorkerRepo, Forge: config.ForgeForgejo}}
	s.contributeHub.unfinishedDraftHook = func(context.Context, string, int) (unfinishedDraftFacts, error) {
		t.Errorf("a draft was read from GitHub for a repository on another forge")
		return unfinishedDraftFacts{}, errors.New("not on GitHub")
	}
	if reason := s.issueLaneDraftRefusal(context.Background(), s.contributeHub, oneWorkerRepo, 1); reason != "" {
		t.Fatalf("draft gate on another forge refused with %q, want it to admit", reason)
	}
}

// A person's own draft withholds nothing (#25907). This test passes before and
// after the fix.
func TestUnfinishedDraft_LaneClaimStillTakesAnIssueWithAPersonsDraft(t *testing.T) {
	facts := unfinishedDraftTestFacts(time.Now().Add(-5 * time.Minute))
	facts.Body = "Fixes #1. My own work in progress."
	s := laneDraftServer(t, facts)
	if code, body := oneWorkerLaneClaim(t, s, "farm-w1", 1); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("claim on an issue with a person's draft = %d %v, want claimed", code, body)
	}
}

// A claimed-stage issue whose claim lapsed is claimed through the stale-claim
// rows, not the actionable band, and the draft rule holds there too (#27863).
func TestUnfinishedDraft_StaleClaimIsRefused(t *testing.T) {
	s := fixingLaneTestServer(t)
	hub := NewContributeWSHub(s.logger, s)
	t.Cleanup(hub.Close)
	s.contributeHub = hub
	installFixingBoard(t, s, claimedBoardRow(395, trackerNumberClaimed, "dana", authorKindClanker))
	s.deps.IssueClaimed = func(_ string, number int) (ghpkg.IssueClaim, bool) {
		if number != 395 {
			return ghpkg.IssueClaim{}, false
		}
		return ghpkg.IssueClaim{Repo: oneWorkerRepo, Issue: 395, PRRepo: oneWorkerRepo, PRNumber: 202,
			PRURL: "https://github.com/myorg/repo1/pull/202", PRState: ghpkg.PRStateOpen,
			Closing: true, NeverMerges: true}, true
	}
	facts := unfinishedDraftTestFacts(time.Now().Add(-5 * time.Minute))
	hub.unfinishedDraftHook = func(context.Context, string, int) (unfinishedDraftFacts, error) {
		return facts, nil
	}
	claim := map[string]any{"role": "scanner", "repo": oneWorkerRepo, "number": 395}

	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice", claim)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "not_in_lane") {
		t.Fatalf("stale claim over an unfinished draft = %d %s, want 409 not_in_lane", rec.Code, rec.Body.String())
	}
	if _, live := s.clankerLaneClaims().liveClaim("scanner", oneWorkerRepo, 395); live {
		t.Errorf("the refused claim was written to the ledger")
	}

	facts.Body = "Fixes #395. My own work in progress."
	rec = roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice", claim)
	if !strings.Contains(rec.Body.String(), `"claimed"`) {
		t.Fatalf("stale claim with a person's draft = %d %s, want claimed", rec.Code, rec.Body.String())
	}
}
