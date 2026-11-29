package knowledge

import (
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"
)

// stubGitSourceNow pins the sync failure clock; callers stay non-parallel
// because gitSourceNow is package-global.
func stubGitSourceNow(t *testing.T, now *time.Time) {
	t.Helper()
	orig := gitSourceNow
	gitSourceNow = func() time.Time { return *now }
	t.Cleanup(func() { gitSourceNow = orig })
}

func newSyncHealthTestAPI(t *testing.T) (*KnowledgeAPI, *GitSource) {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	// Built directly: NewKnowledgeAPI also reloads documents and may reach Context7.
	k := &KnowledgeAPI{logger: logger}
	gs := NewGitSource(GitSourceConfig{Name: "team-docs", URL: "https://example.com/org/docs.git"}, t.TempDir(), logger)
	k.mu.Lock()
	k.gitSources = append(k.gitSources, gs)
	k.mu.Unlock()
	return k, gs
}

func TestGitSourceSyncFailures_RaisedOnlyAfterAnHourOfFailures(t *testing.T) {
	start := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	now := start
	stubGitSourceNow(t, &now)
	k, gs := newSyncHealthTestAPI(t)
	syncErr := errors.New("pull failed")

	gs.recordSyncResult(syncErr)
	if got := k.GitSourceSyncFailures(now); len(got) != 0 {
		t.Fatalf("a single failure must not warn, got %+v", got)
	}

	// Later failures keep the original start time rather than restarting it.
	now = start.Add(30 * time.Minute)
	gs.recordSyncResult(syncErr)
	if got := k.GitSourceSyncFailures(start.Add(GitSourceSyncWarnAfter - time.Second)); len(got) != 0 {
		t.Fatalf("failures under an hour must not warn, got %+v", got)
	}

	got := k.GitSourceSyncFailures(start.Add(GitSourceSyncWarnAfter))
	if len(got) != 1 {
		t.Fatalf("an hour of failures must warn once, got %+v", got)
	}
	if got[0].Name != "team-docs" || got[0].ID != gitSourceID(gs) || !got[0].FailingSince.Equal(start) {
		t.Fatalf("failure = %+v, want team-docs failing since %s", got[0], start)
	}
}

func TestGitSourceSyncFailures_ClearedOnRecovery(t *testing.T) {
	start := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	now := start
	stubGitSourceNow(t, &now)
	k, gs := newSyncHealthTestAPI(t)

	gs.recordSyncResult(errors.New("pull failed"))
	if got := k.GitSourceSyncFailures(start.Add(2 * time.Hour)); len(got) != 1 {
		t.Fatalf("expected a warning before recovery, got %+v", got)
	}

	gs.recordSyncResult(nil)
	if got := k.GitSourceSyncFailures(start.Add(2 * time.Hour)); len(got) != 0 {
		t.Fatalf("a successful sync must clear the warning, got %+v", got)
	}

	// A fresh failure after recovery starts a new hour.
	now = start.Add(3 * time.Hour)
	gs.recordSyncResult(errors.New("pull failed"))
	if got := k.GitSourceSyncFailures(now.Add(time.Minute)); len(got) != 0 {
		t.Fatalf("a new failure run must wait another hour, got %+v", got)
	}
}

func TestGitSourceSyncFailures_ClearedOnDisconnect(t *testing.T) {
	start := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	now := start
	stubGitSourceNow(t, &now)
	k, gs := newSyncHealthTestAPI(t)

	gs.recordSyncResult(errors.New("pull failed"))
	if got := k.GitSourceSyncFailures(start.Add(2 * time.Hour)); len(got) != 1 {
		t.Fatalf("expected a warning before disconnect, got %+v", got)
	}

	if err := k.DisconnectGitSource(gs.Config().URL, gs.Config().Subpath); err != nil {
		t.Fatalf("DisconnectGitSource: %v", err)
	}
	if got := k.GitSourceSyncFailures(start.Add(2 * time.Hour)); len(got) != 0 {
		t.Fatalf("a disconnected source must not warn, got %+v", got)
	}
}
