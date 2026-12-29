package dashboard

import (
	"context"
	"net/http"
	"testing"
	"time"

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
