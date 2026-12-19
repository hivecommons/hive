package config

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Deterministic tests for branches that other tests only reached by timing
// (hivecommons/hive#25276): the package sat on the 90% coverage floor and the
// gate flapped depending on whether these blocks happened to run.

// On Kubernetes, Start adds the dashboard overlay to the watched files, and a
// layer directory that cannot be watched is logged and skipped while the
// config file's own directory is still watched.
func TestWatcher_StartOnKubernetesWatchesOverlayAndSkipsMissingLayerDir(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hive.yaml")
	if err := os.WriteFile(path, []byte(minimalValidYAML("org", "ghp_tok")), 0o600); err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(dir, "missing-dir", "hive.yaml.dashboard")
	origOverlay := DashboardOverlayFile
	DashboardOverlayFile = overlay
	t.Cleanup(func() { DashboardOverlayFile = origOverlay })
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	w := NewWatcher(path, func(*Config) {}, logger)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Start(ctx)
	}()
	select {
	case <-w.ready:
	case <-time.After(10 * time.Second):
		t.Fatal("watcher never became ready")
	}
	if files := w.watchedFiles(); !slices.Contains(files, filepath.Clean(overlay)) {
		t.Errorf("watched files %v do not include the dashboard overlay %s", files, overlay)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("watcher did not stop after cancel")
	}
	if got := logs.String(); !strings.Contains(got, "failed to watch config layer directory") {
		t.Errorf("missing layer directory was not reported; logs:\n%s", got)
	}
}

// An overlay agent the config file does not define has no lower-layer entry
// to carry fields from; it is still adopted from the overlay.
func TestLoadWithDashboardOverlay_OverlayOnlyAgentIsAdopted(t *testing.T) {
	seedPath := writeConverseFixture(t, `  scanner:
    backend: claude
    mode: ADVISORY
`)
	merged, err := LoadWithDashboardOverlay(seedPath)
	if err != nil {
		t.Fatalf("LoadWithDashboardOverlay: %v", err)
	}
	sc, ok := merged.Agents["scanner"]
	if !ok {
		t.Fatalf("overlay-only agent scanner missing; agents: %v", merged.Agents)
	}
	if sc.Converse != nil || sc.HeadlessTurns != nil || sc.MaxContextTokens != 0 || sc.AutoCompactWindowTokens != 0 {
		t.Errorf("overlay-only agent gained carried fields: converse=%v headless=%v max=%d compact=%d",
			sc.Converse, sc.HeadlessTurns, sc.MaxContextTokens, sc.AutoCompactWindowTokens)
	}
	if rv := merged.Agents["reviewer"]; rv.Converse == nil || !*rv.Converse {
		t.Errorf("reviewer converse = %v, want carried true", rv.Converse)
	}
}
