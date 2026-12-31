package dashboard

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#28677: the adjudicator's part in "your turn" reads the
// repository's own level, not the hive's. A needs-human hive PR in a
// repository held below the adjudicator's minimum level is a person's — the
// lane is dormant there — while a repository at the hive's level keeps the
// adjudicator wait.
func TestOwnershipAdjudicatorFollowsRepoLevel28677(t *testing.T) {
	env := ownershipEnv11565(6)
	env.repoLevel = func(repo string) int {
		if repo == "o/held" {
			return 3
		}
		return 6
	}

	// At the hive's level: within the adjudicator wait, not anybody's turn
	// yet (the same answer ownershipEnv11565(6) always gave).
	checkOwnership11565(t, decidePROwnership(hivePR11565("needs-human"), false, env), notYours11565)

	// Held below the adjudicator's minimum level: the PR is a person's.
	held := hivePR11565("needs-human")
	held.Repo = "o/held"
	checkOwnership11565(t, decidePROwnership(held, false, env), want11565{OwnershipVerbReview, OwnershipReasonHivePRNeedsHuman})

	// Held at exactly the adjudicator's minimum level: the wait runs there.
	atFive := hivePR11565("needs-human")
	atFive.Repo = "o/held"
	env.repoLevel = func(repo string) int {
		if repo == "o/held" {
			return 5
		}
		return 6
	}
	checkOwnership11565(t, decidePROwnership(atFive, false, env), notYours11565)
}

// hivecommons/hive#28677: the escalation first-seen record is written only
// for repositories at or above the adjudicator's minimum level — the
// adjudicator wait never runs below it, and a recorded time there would pin a
// stale timestamp if the repository is later raised.
func TestRecordEscalationFirstSeenSkipsReposBelowAdjudicatorLevel28677(t *testing.T) {
	dir := t.TempDir()
	oldState, oldLedger := ownershipStatePath, ownershipEscalationLedgerPath
	ownershipStatePath = filepath.Join(dir, "ownership-state.json")
	ownershipEscalationLedgerPath = filepath.Join(dir, "missing-ledger.json")
	t.Cleanup(func() { ownershipStatePath, ownershipEscalationLedgerPath = oldState, oldLedger })

	repos := func() []FrontendRepo {
		pr := func(repo string, number int) any {
			return FrontendPR{PullRequest: github.PullRequest{Repo: repo, Number: number, HiveAgent: "scanner", Labels: []string{"needs-human"}}}
		}
		return []FrontendRepo{
			{Name: "held", Full: "o/held", OpenPrs: []any{pr("o/held", 8)}},
			{Name: "open", Full: "o/open", OpenPrs: []any{pr("o/open", 9)}},
		}
	}
	levelFor := func(repo string) int {
		if repo == "o/held" {
			return 3
		}
		return 6
	}
	now := ownershipNow11565
	lookup := recordEscalationFirstSeen(repos(), now, levelFor)
	if got := lookup("o/open", 9); !got.Equal(now) {
		t.Fatalf("escalation time for the L6 repository = %v, want %v", got, now)
	}
	if got := lookup("o/held", 8); !got.IsZero() {
		t.Fatalf("escalation time for the repository held at L3 = %v, want zero (not recorded)", got)
	}
	// A nil levelFor (the legacy call) records every repository, as before.
	legacy := recordEscalationFirstSeen(repos(), now.Add(time.Hour))
	if got := legacy("o/held", 8); !got.Equal(now.Add(time.Hour)) {
		t.Fatalf("legacy escalation time for the held repository = %v, want %v", got, now.Add(time.Hour))
	}
}
