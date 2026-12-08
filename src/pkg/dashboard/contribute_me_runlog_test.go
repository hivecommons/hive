package dashboard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeRunLog writes records as JSON lines to the run log this Server reads.
func writeRunLog(t *testing.T, s *Server, recs ...TaskRunRecord) string {
	t.Helper()
	path := s.taskRunLogPathOrDefault()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, rec := range recs {
		data, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(data)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func runAgo(user string, ago time.Duration, verdict, signal, pr string) TaskRunRecord {
	return TaskRunRecord{
		TS:               time.Now().Add(-ago).UTC().Format(time.RFC3339),
		Username:         user,
		Outcome:          outcomeCompleted,
		Verdict:          verdict,
		CompletionSignal: signal,
		PRURL:            pr,
		PRVerified:       pr != "",
	}
}

// meRunLogFixture rolls up a ring that lost work (2 completions, 2 PRs booked)
// while the durable run log holds 4 credited completions and 3 verified PRs
// inside the trailing day.
func meRunLogFixture(t *testing.T, s *Server, oldestFirst TaskRunRecord) string {
	t.Helper()
	meWithPRRollups(t, s, "Danathar", 3, 1, 1)
	return writeRunLog(t, s,
		oldestFirst,
		runAgo("Danathar", 20*time.Hour, completionVerdictShipped, completionSignalVerdict, "https://github.com/o/r/pull/1"),
		runAgo("danathar", 10*time.Hour, completionVerdictShipped, completionSignalVerdict, "https://github.com/o/r/pull/2"),
		runAgo("Danathar", 2*time.Hour, completionVerdictShipped, completionSignalVerdict, "https://github.com/o/r/pull/3"),
		// no_work_needed earns completion credit but no PR.
		runAgo("Danathar", time.Hour, completionVerdictNoWorkNeeded, completionSignalVerdict, ""),
		// Evidence-less idle completion earns neither (#7862).
		runAgo("Danathar", time.Hour, completionVerdictIdle, completionSignalChromeIdle, ""),
		// Someone else's work and a failure never count.
		runAgo("other", time.Hour, completionVerdictShipped, completionSignalVerdict, "https://github.com/o/r/pull/4"),
		TaskRunRecord{TS: time.Now().UTC().Format(time.RFC3339), Username: "Danathar", Outcome: outcomeFailed},
	)
}

// TestContributeMeReconstructsLostBucketsFromRunLog is the #22187 backfill: the
// hourly rings lost a restart gap, but the durable run log covers the whole
// window, so /me reports the run log's verified counts rather than waiting for
// the undercounted window to age out.
func TestContributeMeReconstructsLostBucketsFromRunLog(t *testing.T) {
	s := meStatsServer(t)
	meRunLogFixture(t, s, runAgo("Danathar", 30*time.Hour, completionVerdictShipped, completionSignalVerdict, "https://github.com/o/r/pull/0"))

	var got mePRFields
	if err := json.Unmarshal(getAs(s, "/api/contribute/me", "Danathar").Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.PRs != 3 || got.PRCovered != recentWindowBuckets || !got.HavePRs {
		t.Fatalf("PRs (24h) = %d covered %d available %v, want 3/%d/true from the run log",
			got.PRs, got.PRCovered, got.HavePRs, recentWindowBuckets)
	}
	if got.Recent != 4 || got.Covered != recentWindowBuckets || !got.HaveHours {
		t.Fatalf("issues worked (24h) = %d covered %d available %v, want 4/%d/true from the run log",
			got.Recent, got.Covered, got.HaveHours, recentWindowBuckets)
	}
}

// TestContributeMeIgnoresRunLogThatMissesTheWindow proves a rotated log whose
// oldest record is inside the window is not presented as a full day: it can
// only under-count, so the ring's figures stand.
func TestContributeMeIgnoresRunLogThatMissesTheWindow(t *testing.T) {
	s := meStatsServer(t)
	path := meRunLogFixture(t, s, runAgo("Danathar", 22*time.Hour, completionVerdictShipped, completionSignalVerdict, "https://github.com/o/r/pull/0"))
	if err := os.WriteFile(path+".1", nil, 0o600); err != nil {
		t.Fatal(err)
	}

	var got mePRFields
	if err := json.Unmarshal(getAs(s, "/api/contribute/me", "Danathar").Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.PRs != 2 || got.PRCovered != 3 {
		t.Fatalf("PRs (24h) = %d covered %d, want the ring's 2/3", got.PRs, got.PRCovered)
	}
	if got.Recent != 2 || got.Covered != 3 {
		t.Fatalf("issues worked (24h) = %d covered %d, want the ring's 2/3", got.Recent, got.Covered)
	}
}
