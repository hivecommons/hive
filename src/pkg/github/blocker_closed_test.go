package github

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// blockerClosedAt reads what the stage record of repo#number says, and drops
// the record when the test ends.
func blockerClosedAt(t *testing.T, repo string, number int) time.Time {
	t.Helper()
	key := stagelabels.Key(repo, number)
	t.Cleanup(func() { stagelabels.Shared().Forget(key) })
	rec, _ := stagelabels.Shared().Get(key)
	return rec.BlockerClosedAt
}

// Every way the hive lifts `blocked` because a blocker closed records when that
// blocker closed (hivecommons/hive#26805).
func TestLiftingABlockRecordsWhenTheBlockerClosed(t *testing.T) {
	closed := time.Date(2026, 12, 24, 13, 1, 37, 0, time.UTC)
	const at = `"closed_at":"2026-12-24T13:01:37Z"`
	check := func(t *testing.T, repo string, number int) {
		t.Helper()
		if got := blockerClosedAt(t, repo, number); !got.Equal(closed) {
			t.Errorf("%s#%d: BlockerClosedAt = %v, want %v", repo, number, got, closed)
		}
	}

	t.Run("blocked sweep, named blockers", func(t *testing.T) {
		f := newBlockedSuccessorFake()
		f.issues["o/r#9400"] = `{"number":9400,"state":"closed","state_reason":"completed",` + at + `}`
		f.issues["o/r#9401"] = `{"number":9401,"state":"closed","state_reason":"completed","closed_at":"2026-12-20T00:00:00Z"}`
		f.issues["o/r#9402"] = `{"number":9402,"state":"closed","pull_request":{},` + at + `}`
		f.pulls["o/r#9402"] = `{"number":9402,"state":"closed","merged":true}`
		c := testClient(t, f.server(t).URL)
		c.appBotLogin = testBot
		pr := blockedSuccessorRow(9302, "o/r#9402")
		pr.Reason = "blocked on o/r#9402"
		several := blockedSuccessorRow(9303, "o/r#9400")
		several.BlockedOn = []string{"issue o/r#9400", "issue o/r#9401"}
		rows := []RepoWorkIssue{blockedSuccessorRow(9301, "o/r#9400"), pr, several}
		res := ReconcileBlockedIssues(context.Background(), c, &ActionableResult{WorkDetailsByRepo: map[string]RepoWorkDetails{"o/r": {Issues: rows}}}, nil)
		if res.Unblocked != 3 || res.Errors != 0 {
			t.Fatalf("result = %+v, want Unblocked=3 Errors=0", res)
		}
		for _, n := range []int{9301, 9302, 9303} {
			check(t, "o/r", n)
		}
	})

	t.Run("blocked sweep, GitHub blocked by", func(t *testing.T) {
		if _, res := sweepNativeBlockers(t, 0, `[{"number":79,"state":"closed",`+at+`,`+nativeBlockerRepoURL+`}]`); res.Unblocked != 1 {
			t.Fatalf("result = %+v, want Unblocked=1", res)
		}
		check(t, "acme/widgets", 80)
	})
}
