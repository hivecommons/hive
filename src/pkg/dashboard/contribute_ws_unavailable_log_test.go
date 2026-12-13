package dashboard

import (
	"log/slog"
	"strings"
	"testing"
)

// hivecommons/hive#23616: a no_matching_work answer for a queue that listed
// work must say in the hive's own log which filters dropped it. The line
// used to carry only the reason, so nobody could tell why listed work was
// not offered.
func TestTaskUnavailableLogNamesFilteredCounts(t *testing.T) {
	hub, s, _, sess, read := noWorkRelay(t)
	logs := &lockedBuffer{}
	hub.logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	s.statusMu.Lock()
	s.status = &StatusPayload{Repos: []FrontendRepo{{
		Name: "repo1",
		Full: "myorg/repo1",
		ActionableIssues: []any{map[string]any{
			"number": float64(7),
			"title":  "Fix the bug",
			"url":    "https://github.com/myorg/repo1/issues/7",
			"author": "someone",
		}},
	}}}
	s.statusMu.Unlock()
	// The only listed issue is in its completion cooldown.
	hub.markTaskCompleted("myorg/repo1", 7, "https://github.com/myorg/repo1/pull/9")

	f := sendReady(t, sess, read)
	if f["type"] != "task_unavailable" || f["reason"] != taskUnavailableNoMatchingWork {
		t.Fatalf("setup: expected task_unavailable/%s, got %v", taskUnavailableNoMatchingWork, f)
	}
	var line string
	for _, l := range strings.Split(logs.String(), "\n") {
		if strings.Contains(l, "[contribute-ws] task unavailable") {
			line = l
		}
	}
	if line == "" {
		t.Fatalf("no task unavailable log line in:\n%s", logs.String())
	}
	if !strings.Contains(line, "filtered=map[cooldown:1]") {
		t.Fatalf("task unavailable log line does not name the filter counts: %s", line)
	}
}
