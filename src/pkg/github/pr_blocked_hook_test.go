package github

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stageengine/stageenginetest"
)

// The hive tells the claims ledger which issues a refused pull request was
// for, so the escalation does not read the refusal as an idle claim.
func TestPRRequestWatcher_OverlapRefusalFiresPRBlockedHook(t *testing.T) {
	const appBot = "hivecommons-hive[bot]"
	run := func(t *testing.T, g *guardServer, body string) []string {
		t.Helper()
		srv := g.start(t)
		c := testClient(t, srv.URL)
		enableInProgress(c, "hive-a", time.Hour)
		c.SetAppBotLogin(appBot)
		c.SetStageFactSink(&stageenginetest.Recorder{})
		dir := t.TempDir()
		old := prRequestDirForTest
		prRequestDirForTest = dir
		t.Cleanup(func() { prRequestDirForTest = old })
		var calls []string
		c.SetPRBlockedHook(func(agent, repo string, blockingPR int, issues []int) {
			if blockingPR != 640 || !slices.Equal(issues, []int{638}) {
				t.Errorf("hook got blockingPR=%d issues=%v, want 640 and [638]", blockingPR, issues)
			}
			calls = append(calls, agent+" "+repo)
		})
		if _, err := WritePRRequest(dir, PRRequest{Repo: "o/r", Head: "scanner/fix-638", Title: "fix: one thing", Body: body, Agent: "scanner-4", IssueN: []int{638}}); err != nil {
			t.Fatal(err)
		}
		c.ProcessPRRequestsOnce(context.Background())
		return calls
	}

	t.Run("overlapping files", func(t *testing.T) {
		calls := run(t, &guardServer{
			open:      []guardPR{{Number: 640, Ref: "scanner/fix-639", User: appBot, Files: []string{"app.py"}}},
			headFiles: []string{"app.py", "tests/test_app.py"},
		}, "Refs #638")
		if !slices.Equal(calls, []string{"scanner-4 o/r"}) {
			t.Fatalf("hook calls = %v, want one from scanner-4 for o/r", calls)
		}
	})

	t.Run("another refusal does not fire it", func(t *testing.T) {
		calls := run(t, &guardServer{
			open: []guardPR{{Number: 641, Ref: "scanner/other-638", Body: "Fixes #638", User: appBot}},
		}, "Closes #638")
		if len(calls) != 0 {
			t.Fatalf("hook calls = %v, want none for a closes-issue refusal", calls)
		}
	})
}
