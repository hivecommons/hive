package dashboard

import (
	"context"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/worksource"
)

// reportOnDraft has a worker answer no_work_needed on myorg/repo1#101 naming
// pull request #202, runs the settle step over that answer, and returns the hub.
func reportOnDraft(t *testing.T, facts unfinishedDraftFacts, neverMerges bool) *ContributeWSHub {
	t.Helper()
	hub, _ := unfinishedDraftTestHub(t, facts)
	simpleMode(hub.server, true)
	fx := &settleFixture{}
	hub.server.deps.RecordIssueClaim = fx.record
	hub.issuePRClaimMarker = func(context.Context, string, int, ghpkg.IssueClaim) error { return nil }
	hub.settleVerifier = fx.verifier(map[string]ghpkg.SettleVerification{
		"myorg/repo1#202": {Settled: true, Claim: ghpkg.IssueClaim{PRNumber: 202, PRRepo: "myorg/repo1",
			PRURL: "https://github.com/myorg/repo1/pull/202", PRAuthor: "alice", PRState: ghpkg.PRStateOpen,
			Reference: true, ExternalAuthor: true, NeverMerges: neverMerges}},
	}, nil)
	const reason = "open draft PR https://github.com/myorg/repo1/pull/202 carries the change"
	hub.markTaskCompletedVerdict("myorg/repo1", 101, "", completionVerdictNoWorkNeeded, "myorg", reason)
	hub.settleIssueFromVerdict("myorg/repo1", 101, reason, time.Now(), "myorg")
	if len(fx.recorded) != 1 {
		t.Fatalf("the settle step recorded %d claims, want 1 (checked %v)", len(fx.recorded), fx.checked)
	}
	return hub
}

// A person's draft does not withhold its issue (#25907), but once a worker has
// answered that the draft carries the change, the issue must not go straight
// out again. Observed 2026-12-29 on hivecommons/hive#27866 (hive v6): it was
// handed out again five seconds after that answer and got the same one.
func TestVerdictSettleDraftKeepsTheReportOnAPersonsDraft(t *testing.T) {
	facts := unfinishedDraftTestFacts(time.Now().Add(-5 * time.Minute))
	facts.Body = "Fixes #101. My own work in progress."
	hub := reportOnDraft(t, facts, true)
	msg := hub.selectTask(unfinishedDraftTestRelay("myorg", "c-ud-owner"))
	if got := unfinishedDraftTestType(msg); got != "task_unavailable" {
		t.Fatalf("a worker answered that a person's draft carries issue 101 and it was handed out again: got %s, want task_unavailable", got)
	}
}

// A hive task's own draft is still handed out to be finished (#26549, #26640),
// and an open pull request that can merge still answers the report by itself
// (#8876). This test passes before and after the fix.
func TestVerdictSettleDraftLiftsTheReportWhereItShould(t *testing.T) {
	t.Run("hive task draft", func(t *testing.T) {
		hub := reportOnDraft(t, unfinishedDraftTestFacts(time.Now().Add(-2*time.Hour)), true)
		msg := hub.selectTask(unfinishedDraftTestRelay("myorg", "c-ud-owner"))
		if got := unfinishedDraftTestType(msg); got != "task_assign" {
			t.Fatalf("a hive task's draft must still be handed out to be finished: got %s, want task_assign", got)
		}
		if !strings.Contains(msg.Prompt, "UNFINISHED DRAFT PULL REQUEST") {
			t.Fatalf("issue 101 was handed out without the unfinished-draft section")
		}
	})
	t.Run("pull request that can merge", func(t *testing.T) {
		facts := unfinishedDraftTestFacts(time.Now().Add(-2 * time.Hour))
		facts.Body = "Fixes #101. My own work."
		hub := reportOnDraft(t, facts, false)
		if _, held := hub.noWorkVerdictRecordKey(worksource.Ref{Repo: "myorg/repo1", Number: 101}.Key()); held {
			t.Fatalf("the report on an open pull request that can merge must still be lifted")
		}
	})
}
