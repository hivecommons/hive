package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// A rework run that pushed nothing counts against its model only when the next
// rework run of the same PR pushed a fix within a day. Otherwise nothing shows
// that a fix was needed.
func TestRankingsChargeOnlyReworkRunsThatMissedAFix(t *testing.T) {
	s := covApiServer(t)
	dir := t.TempDir()
	s.SetContributorsDir(dir)
	if s.contributeHub != nil {
		s.contributeHub.taskRunLogFile = filepath.Join(dir, taskRunLogFileName)
	}
	now := time.Now().UTC()
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{PRs: ghpkg.PRResult{Attributed: []ghpkg.PullRequest{{
		Repo: "org/repo", Number: 90, HiveAttributed: true, HiveModel: "rework-model", HiveBackend: "claude",
		CreatedAt: now.Add(-2 * time.Hour), MergedAt: now.Add(-time.Hour), Rework: ghpkg.PRReworkStats{FirstPass: true},
	}}}}}
	var log []byte
	run := func(hoursAgo int, user, pr, push string) {
		line, err := json.Marshal(TaskRunRecord{
			TS: now.Add(-time.Duration(hoursAgo) * time.Hour).Format(time.RFC3339), Kind: taskKindFixPR,
			Username: user, Backend: "claude", Model: "rework-model", Outcome: outcomeCompleted,
			FixPush: push, FixPushChecked: true, FixPRs: []string{pr},
		})
		if err != nil {
			t.Fatal(err)
		}
		log = append(append(log, line...), '\n')
	}
	// No later run: nothing shows that a fix was needed.
	run(10, "alice", "org/repo#1", fixPushNone)
	// Somebody else's next run pushed the fix: a miss.
	run(9, "alice", "org/repo#2", fixPushNone)
	run(8, "bob", "org/repo#2", fixPushPushed)
	// Only the run just before the fix is a miss, not the whole series.
	run(7, "alice", "org/repo#3", fixPushNone)
	run(6, "alice", "org/repo#3", fixPushNone)
	run(5, "alice", "Org/Repo#3", fixPushPushed)
	// The next push came more than a day later, for something new.
	run(40, "alice", "org/repo#4", fixPushNone)
	run(4, "alice", "org/repo#4", fixPushPushed)
	if err := os.WriteFile(filepath.Join(dir, fixTaskRunLogFileName), log, 0o600); err != nil {
		t.Fatal(err)
	}

	for path, handle := range map[string]http.HandlerFunc{
		"/api/contribute/effective-models?window=30d&min_merged_prs=1": s.handleContributeEffectiveModels,
		"/api/governor/pr-models?window=30d&min_merged_prs=1":          s.handleGovernorPRModels,
	} {
		rec := httptest.NewRecorder()
		handle(rec, httptest.NewRequest(http.MethodGet, path, nil))
		body := rec.Body.String()
		for _, want := range []string{`"rework_runs":8`, `"rework_pushed_runs":3`, `"rework_no_push_runs":2`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s does not have %s: %s", path, want, body)
			}
		}
	}
}
