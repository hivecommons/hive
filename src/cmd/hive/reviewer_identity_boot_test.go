package main

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// warnCounter is a slog handler that keeps every WARN message.
type warnCounter struct {
	mu    sync.Mutex
	warns []string
}

func (h *warnCounter) Enabled(context.Context, slog.Level) bool { return true }
func (h *warnCounter) Handle(_ context.Context, r slog.Record) error {
	if r.Level == slog.LevelWarn {
		h.mu.Lock()
		h.warns = append(h.warns, r.Message)
		h.mu.Unlock()
	}
	return nil
}
func (h *warnCounter) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *warnCounter) WithGroup(string) slog.Handler      { return h }

func reviewerBootConfig(keyFile string, withReviewer bool) *config.Config {
	cfg := &config.Config{}
	cfg.Project.Org = "owner"
	cfg.Project.Repos = []string{"repo"}
	cfg.GitHub.AppID = 1001
	cfg.GitHub.InstallationID = 2002
	cfg.GitHub.AppSlug = "author-app"
	if withReviewer {
		cfg.GitHub.Identities = &config.GitHubIdentities{Reviewer: &config.GitHubAppIdentity{
			AppID:          3003,
			InstallationID: 4004,
			KeyFile:        keyFile,
			AppSlug:        "reviewer-app",
		}}
	}
	return cfg
}

func stageReviewerIsolation(t *testing.T, active bool) {
	t.Helper()
	prev := reviewerIdentityIsolationActive
	reviewerIdentityIsolationActive = func() bool { return active }
	t.Cleanup(func() { reviewerIdentityIsolationActive = prev })
	github.ClearReviewerIdentityFallback()
	t.Cleanup(github.ClearReviewerIdentityFallback)
}

func TestStartReviewerIdentityMissingKeyFallsBackToAuthor(t *testing.T) {
	stageReviewerIsolation(t, true)
	h := &warnCounter{}
	logger := slog.New(h)
	cfg := reviewerBootConfig(filepath.Join(t.TempDir(), "missing-reviewer-key.pem"), true)
	client := github.NewClient("author-token", "owner", []string{"repo"}, slog.New(slog.NewTextHandler(io.Discard, nil)), "")

	startReviewerIdentity(context.Background(), cfg, client, logger)

	if client.HasReviewerIdentity() {
		t.Fatal("reviewer client installed with a missing key, want fallback to the author App")
	}
	if len(h.warns) != 1 {
		t.Fatalf("warnings = %d (%q), want exactly one", len(h.warns), h.warns)
	}
	if !strings.Contains(h.warns[0], "fall back to the author App") {
		t.Fatalf("warning = %q, want the author-App fallback message", h.warns[0])
	}
	reason, ok := github.ReviewerIdentityFallback()
	if !ok || !strings.Contains(reason, "key") {
		t.Fatalf("ReviewerIdentityFallback() = (%q, %v), want a recorded key fallback for the health check", reason, ok)
	}
}

func TestStartReviewerIdentitySharedUIDSkipsReviewer(t *testing.T) {
	stageReviewerIsolation(t, false)
	h := &warnCounter{}
	cfg := reviewerBootConfig(filepath.Join(t.TempDir(), "missing-reviewer-key.pem"), true)
	client := github.NewClient("author-token", "owner", []string{"repo"}, slog.New(slog.NewTextHandler(io.Discard, nil)), "")

	startReviewerIdentity(context.Background(), cfg, client, slog.New(h))

	if client.HasReviewerIdentity() {
		t.Fatal("reviewer client installed in shared-UID mode, want it skipped")
	}
	if len(h.warns) != 1 {
		t.Fatalf("warnings = %d (%q), want exactly one", len(h.warns), h.warns)
	}
	if _, ok := github.ReviewerIdentityFallback(); !ok {
		t.Fatal("ReviewerIdentityFallback() ok = false in shared-UID mode, want the fallback recorded")
	}
}

func TestStartReviewerIdentityAbsentIsNoop(t *testing.T) {
	stageReviewerIsolation(t, true)
	h := &warnCounter{}
	cfg := reviewerBootConfig("", false)
	client := github.NewClient("author-token", "owner", []string{"repo"}, slog.New(slog.NewTextHandler(io.Discard, nil)), "")

	startReviewerIdentity(context.Background(), cfg, client, slog.New(h))

	if client.HasReviewerIdentity() {
		t.Fatal("reviewer client installed without github.identities, want none")
	}
	if len(h.warns) != 0 {
		t.Fatalf("warnings = %q, want none when identities are absent", h.warns)
	}
	if _, ok := github.ReviewerIdentityFallback(); ok {
		t.Fatal("ReviewerIdentityFallback() ok = true without identities, want false")
	}
}
