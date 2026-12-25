package dashboard

import (
	"context"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#26332: a worker cited the merged pull request for the code
// and said in the same sentence that the live validation was not done. The hive
// recorded the pull request as the fix for the whole issue and closed it.
func TestVerdictSettleGH_AReportThatNamesWorkLeftDoesNotSettle(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		settles      bool
	}{
		{name: "hive#26332", reason: "merged PR #41 (fb446e676 on v6) already ships the implementable code; what remains is live validation (not done; needs a NetworkPolicy-enforcing cluster,"},
		{name: "what is left", reason: "already implemented by merged PR #41; what's left is a release"},
		{name: "keep it open", reason: "merged PR #41 has the code, please leave the issue open"},
		{name: "all of it is done", reason: "merged PR #41 already covers all agent-doable work", settles: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx, ledger := &settleGHFixture{}, &settleFixture{}
			hub, s := settleGHHub(t, fx)
			s.deps.RecordIssueClaim = ledger.record
			hub.settleVerifier = func(context.Context, string, int, ghpkg.SettlingRef, time.Time) (ghpkg.SettleVerification, error) {
				return ghpkg.SettleVerification{Settled: true, Claim: ghpkg.IssueClaim{
					PRNumber: 41, PRRepo: "o/r", PRURL: "https://github.com/o/r/pull/41", PRAuthor: "dev",
					MergedPR: true, MergedAt: time.Now().Add(-time.Hour),
				}}, nil
			}

			got := hub.settleIssueFromVerdictWithEvidence("o/r", 7, tc.reason, "", nil, time.Now(), "kylerankin")
			fx.mu.Lock()
			defer fx.mu.Unlock()
			if tc.settles {
				if got != verdictDispositionAlreadyDoneClosed || len(ledger.recorded) != 1 || !fx.closed {
					t.Fatalf("disposition = %q, claims = %d, closed = %v, want the issue settled and closed", got, len(ledger.recorded), fx.closed)
				}
				return
			}
			if len(ledger.recorded) != 0 {
				t.Fatalf("claims recorded = %d, want 0: the report says work is left", len(ledger.recorded))
			}
			if got != verdictDispositionAlreadyDoneUnverified || fx.closed || len(fx.labelsAdded) != 0 {
				t.Fatalf("disposition = %q, closed = %v, labels added = %v, want an open issue with no done label", got, fx.closed, fx.labelsAdded)
			}
			if len(fx.comments) != 1 || !strings.Contains(fx.comments[0], "`o/r#41: the report itself says work is left`") {
				t.Fatalf("comments = %v, want one that says why the pull request was not accepted", fx.comments)
			}
		})
	}
}
