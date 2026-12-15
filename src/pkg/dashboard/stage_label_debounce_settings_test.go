package dashboard

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

func TestHandleGovernorLabels_DebounceRoundTrip(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.96.0.1")
	srv, deps := apiServer(t)
	dir := t.TempDir()
	deps.Config.SourcePath = filepath.Join(dir, "hive.yaml")
	oldOverlay, oldRuntime := config.DashboardOverlayFile, config.RuntimeConfigFile
	config.DashboardOverlayFile = filepath.Join(dir, "hive.yaml.dashboard")
	config.RuntimeConfigFile = filepath.Join(dir, "hive.yaml.runtime")
	t.Cleanup(func() { config.DashboardOverlayFile, config.RuntimeConfigFile = oldOverlay, oldRuntime })

	const path = "/api/config/governor/labels"
	put := func(body map[string]any, want int) {
		t.Helper()
		if rec := doPut(srv, path, body); rec.Code != want {
			t.Fatalf("PUT %v: status = %d, want %d (%s)", body, rec.Code, want, rec.Body.String())
		}
	}
	check := func(want string, effective time.Duration, enabled bool) {
		t.Helper()
		got := decodeGovernorConfigGet(t, srv)
		if got["stageLabelsDebounce"] != want || got["stageLabelsEnabled"] != enabled {
			t.Fatalf("GET debounce = %q, stage enabled = %v; want %q, %v", got["stageLabelsDebounce"], got["stageLabelsEnabled"], want, enabled)
		}
		if got := deps.Config.Governor.Labels.Stage.StageLabelDebounce(); got != effective {
			t.Fatalf("effective debounce = %v, want %v", got, effective)
		}
	}

	check("", 0, true)
	put(map[string]any{"stage_labels_debounce": " 60m "}, http.StatusOK)
	check("60m", time.Hour, true)

	// Keep a copy of the original seed; hosted reload must take the dashboard
	// value from the overlay, even when the newer value explicitly turns it off.
	seedPath := filepath.Join(dir, "seed.yaml")
	seed, err := os.ReadFile(deps.Config.SourcePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(seedPath, seed, 0o600); err != nil {
		t.Fatal(err)
	}
	checkReload := func(want string) {
		t.Helper()
		cfg, err := config.LoadWithDashboardOverlay(seedPath)
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.Governor.Labels.Stage.Debounce; got != want {
			t.Fatalf("reloaded debounce = %q, want %q", got, want)
		}
	}

	put(map[string]any{"stage_labels_debounce": "15m"}, http.StatusOK)
	checkReload("15m")
	put(map[string]any{"stage_enabled": false}, http.StatusOK)
	check("15m", 15*time.Minute, false)

	for _, bad := range []any{"soon", "-1ns", "1h1ns", 15} {
		put(map[string]any{"stage_labels_debounce": bad, "stage_enabled": true}, http.StatusBadRequest)
		check("15m", 15*time.Minute, false)
	}
	checkReload("15m")

	for _, off := range []string{" 0s ", ""} {
		put(map[string]any{"stage_labels_debounce": "15m"}, http.StatusOK)
		put(map[string]any{"stage_labels_debounce": off}, http.StatusOK)
		check("", 0, false)
		checkReload("")
	}
}
