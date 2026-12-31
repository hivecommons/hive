package main

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/github"
)

// staleRedSyncActionable ages a red PR whose head branch is headRef past
// RedPRStaleAfter, so the reaper sees it as stuck, on a branch the fix lane
// must refuse (hivecommons/hive#29094).
func staleRedSyncActionable(t *testing.T, cfg *config.Config, clock *time.Time, headRef string) *github.ActionableResult {
	t.Helper()
	pr := redPR("widgets", 7, "hive-agent", "abc")
	pr.HeadRef = headRef
	actionable := actionableWith(pr)
	recordRedStaleness(cfg, actionable)
	*clock = clock.Add(escalation.RedPRStaleAfter + time.Minute)
	return actionable
}

// TestReapStuckRedPRsRefusesForwardMergeSyncHead pins that a stuck red PR on
// a forward-merge sync branch earns no repair kick and spends no
// re-engagement budget: its workflow and a maintainer carry it, and the
// kick's checkout-and-push instructions would have the fixer sign off other
// people's commits (hivecommons/hive#29094). An ordinary agent head on the
// same stale PR still earns its kick, so the branch shape is what refuses.
func TestReapStuckRedPRsRefusesForwardMergeSyncHead(t *testing.T) {
	for _, head := range []string{
		"sync/v5-to-v6",
		"scanner/sync-v5-to-v6-9919",
		"topup/v6-into-v7-weekly",
	} {
		t.Run(head, func(t *testing.T) {
			store, clock := newTestEscalationStore(t)
			cfg := escalationTestConfig()
			fix := staleRedSyncActionable(t, cfg, clock, head)
			kicker := &fakeKicker{}

			reapStuckRedPRs(cfg, fix, map[string]bool{}, kicker, nil, discardLogger())

			if len(kicker.kicks) != 0 {
				t.Fatalf("sync head %q got %d kicks, want 0", head, len(kicker.kicks))
			}
			if got := store.ReEngagements("acme/widgets", 7); got != 0 {
				t.Fatalf("sync head %q charged %d re-engagements, want 0", head, got)
			}
		})
	}

	store, clock := newTestEscalationStore(t)
	cfg := escalationTestConfig()
	fix := staleRedSyncActionable(t, cfg, clock, "scanner/fix-29094")
	kicker := &fakeKicker{}
	reapStuckRedPRs(cfg, fix, map[string]bool{}, kicker, nil, discardLogger())
	if len(kicker.kicks) != 1 {
		t.Fatalf("ordinary head got %d kicks, want the one targeted repair", len(kicker.kicks))
	}
	if got := store.ReEngagements("acme/widgets", 7); got != 1 {
		t.Fatalf("ordinary head charged %d re-engagements, want the one its kick earned", got)
	}
}

// TestMergeReEngageHookRefusesForwardMergeSyncHead pins the merge watcher's
// re-engagement path: the hook knows only the PR, so it reads the head branch
// the ledger last observed red and refuses a forward-merge sync branch rather
// than kicking a fixer at it (hivecommons/hive#29094).
func TestMergeReEngageHookRefusesForwardMergeSyncHead(t *testing.T) {
	_, clock := newTestEscalationStore(t)
	cfg := escalationTestConfig()
	recordRedStaleness(cfg, actionableWith(func() github.PullRequest {
		pr := redPR("widgets", 7, "hive-agent", "abc")
		pr.HeadRef = "sync/v5-to-v6"
		return pr
	}()))
	*clock = clock.Add(escalation.RedPRStaleAfter + time.Minute)

	kicker := &fakeKicker{}
	hook := mergeReEngageHook(cfg, kicker, nil, discardLogger())
	if hook("widgets", 7) {
		t.Fatal("re-engagement hook reported delivery for a forward-merge sync head, want refusal")
	}
	if len(kicker.kicks) != 0 {
		t.Fatalf("sync head got %d kicks through the merge watcher, want 0", len(kicker.kicks))
	}
}

// TestDeliverDiagnosedFixRefusesForwardMergeSyncHead pins the one extra fix
// dispatch an escalated PR earns from a fix-naming diagnosis: on a
// forward-merge sync branch it is refused and the grant stays unspent
// (hivecommons/hive#29094).
func TestDeliverDiagnosedFixRefusesForwardMergeSyncHead(t *testing.T) {
	store, clock := newTestEscalationStore(t)
	cfg := escalationTestConfig()
	repo := "acme/widgets"
	store.ObserveRed([]escalation.Observation{{
		Repo:          repo,
		Number:        826,
		HeadSHA:       "7a21d23",
		HeadRef:       "scanner/sync-v5-to-v6-9919",
		Red:           true,
		FailingChecks: []string{"test"},
	}})
	*clock = clock.Add(escalation.RedPRStaleAfter + time.Minute)
	store.MarkEscalated(repo, 826)
	store.RecordAgentNote(repo, 826, "quality", fixDiffDiagnosis)

	kicker := &fakeKicker{}
	deliverDiagnosedFix(cfg, store, escalation.Observation{
		Repo:    repo,
		Number:  826,
		HeadSHA: "7a21d23",
		HeadRef: "scanner/sync-v5-to-v6-9919",
		Agent:   "quality",
	}, kicker, nil, discardLogger())

	if len(kicker.kicks) != 0 {
		t.Fatalf("sync head got %d diagnosed-fix kicks, want 0", len(kicker.kicks))
	}
	if _, owed := store.DiagnosedFixDue(repo, 826); !owed {
		t.Fatal("a refused diagnosed fix spent its grant; it must stay owed")
	}
}
