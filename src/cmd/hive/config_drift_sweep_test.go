package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/configdrift"
	"gopkg.in/yaml.v3"
)

// overlayBaseLine returns the dashboard overlay's first line anchoring it to
// the given primary content — "# hive-overlay-base: sha256:<hex>", the header
// saveDashboardOverlay writes so the next load can tell a config-file edit
// from a boot-time copy of the same content (pkg/config overlayBaseHeader;
// hand-rolled here because that helper is unexported). An overlay carrying a
// header that matches the primary is the shape the live load path adopts
// (overlayReconciledWith) and the reconcile counts as persisted intent.
func overlayBaseLine(primary string) string {
	sum := sha256.Sum256([]byte(primary))
	return fmt.Sprintf("# hive-overlay-base: sha256:%x\n", sum)
}

// configDriftSweepFixture points the persisted-layer paths at a temp dir and
// returns the live config the sweep would be handed (a published snapshot
// shape: parsed from the same YAML, with SourcePath set).
func configDriftSweepFixture(t *testing.T, runtime, overlay, liveYAML string) *config.Config {
	t.Helper()
	dir := t.TempDir()
	origRuntime, origOverlay := config.RuntimeConfigFile, config.DashboardOverlayFile
	config.RuntimeConfigFile = filepath.Join(dir, "hive.yaml.runtime")
	config.DashboardOverlayFile = filepath.Join(dir, "hive.yaml.dashboard")
	t.Cleanup(func() {
		config.RuntimeConfigFile, config.DashboardOverlayFile = origRuntime, origOverlay
	})
	if runtime != "" {
		if err := os.WriteFile(config.RuntimeConfigFile, []byte(runtime), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if overlay != "" {
		if err := os.WriteFile(config.DashboardOverlayFile, []byte(overlay), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { configdrift.Replace(configdrift.Snapshot{}) })
	var cfg config.Config
	if err := yaml.Unmarshal([]byte(liveYAML), &cfg); err != nil {
		t.Fatal(err)
	}
	cfg.SourcePath = filepath.Join(dir, "hive.yaml")
	return &cfg
}

func TestRunConfigDriftReconcileSweepRecordsDrift(t *testing.T) {
	// The incident shape (hivecommons/hive#29523 section 3): live max=1,
	// both persisted layers say 5. The overlay carries a header reconciled
	// with the runtime content, the shape a dashboard save leaves and the
	// live load path adopts.
	runtime := "project:\n  org: example\nreview:\n  reviewers:\n    autoscale:\n      enabled: true\n      max: 5\n"
	cfg := configDriftSweepFixture(t, runtime,
		overlayBaseLine(runtime)+"project:\n  org: example\nagents:\n  scanner: {}\nreview:\n  reviewers:\n    autoscale:\n      enabled: true\n      max: 5\n",
		"project:\n  org: example\nreview:\n  reviewers:\n    autoscale:\n      enabled: true\n      max: 1\n")
	var buf bytes.Buffer
	runConfigDriftReconcileSweep(cfg, slog.New(slog.NewTextHandler(&buf, nil)))
	snap := configdrift.Findings()
	if !snap.HasDrift() {
		t.Fatalf("expected drift, got %+v (log: %s)", snap, buf.String())
	}
	found := false
	for _, d := range snap.Drifts {
		if d.Field == "review.reviewers.autoscale.max" {
			found = true
			if d.Live != "1" || d.Persisted != "5" {
				t.Fatalf("live/persisted = %q/%q", d.Live, d.Persisted)
			}
			if d.Layer != "dashboard-overlay" {
				t.Fatalf("layer = %q", d.Layer)
			}
		}
	}
	if !found {
		t.Fatalf("max drift missing from %+v", snap.Drifts)
	}
	if !bytes.Contains(buf.Bytes(), []byte("config drift")) {
		t.Fatalf("expected a warn log line naming the drift, got: %s", buf.String())
	}
}

func TestRunConfigDriftReconcileSweepCleanClearsSnapshot(t *testing.T) {
	// A pass that finds nothing must clear an earlier finding, so a fixed
	// layer does not stay on the board until the next restart.
	cfg := configDriftSweepFixture(t,
		"project:\n  org: example\nreview:\n  reviewers:\n    autoscale:\n      max: 5\n",
		"",
		"project:\n  org: example\nreview:\n  reviewers:\n    autoscale:\n      max: 5\n")
	configdrift.Replace(configdrift.Snapshot{Drifts: []configdrift.Drift{{Field: "stale", Live: "1", Persisted: "2"}}})
	runConfigDriftReconcileSweep(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if snap := configdrift.Findings(); snap.HasDrift() {
		t.Fatalf("snapshot must be clean, got %+v", snap)
	}
}

func TestRunConfigDriftReconcileSweepOverlayTurnedKeyOffIsClean(t *testing.T) {
	// The #29596 review finding, end to end: the persisted config carries
	// enabled: true, the dashboard overlay explicitly turns the band off,
	// and the live config (booted from that merge) runs false. Resolving the
	// winner by value would let the primary's true masquerade as the
	// persisted intent and warn every 15 minutes; resolving by key presence
	// reads the overlay as the off switch it is. The overlay is reconciled
	// with the runtime content, so the live load path adopts it.
	runtime := "project:\n  org: example\nreview:\n  reviewers:\n    autoscale:\n      enabled: true\n      max: 5\n"
	cfg := configDriftSweepFixture(t, runtime,
		overlayBaseLine(runtime)+"project:\n  org: example\nagents:\n  scanner: {}\nreview:\n  reviewers:\n    autoscale:\n      enabled: false\n",
		"project:\n  org: example\nreview:\n  reviewers:\n    autoscale:\n      enabled: false\n      max: 5\n")
	runConfigDriftReconcileSweep(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if snap := configdrift.Findings(); snap.HasDrift() || snap.Unknown {
		t.Fatalf("an overlay that turned a key off must read clean, got %+v", snap)
	}
}

func TestRunConfigDriftReconcileSweepImplausibleOverlayIgnored(t *testing.T) {
	// The boot path's plausibility gate, mirrored: an overlay a restart would
	// discard (here: no project.org, the truncation canary) is not persisted
	// intent, so its max=1 produces no drift against a live config running
	// the primary's 5 — and the sweep says why it ignored the file.
	cfg := configDriftSweepFixture(t,
		"project:\n  org: example\nreview:\n  reviewers:\n    autoscale:\n      max: 5\n",
		"review:\n  reviewers:\n    autoscale:\n      max: 1\n",
		"project:\n  org: example\nreview:\n  reviewers:\n    autoscale:\n      max: 5\n")
	var buf bytes.Buffer
	runConfigDriftReconcileSweep(cfg, slog.New(slog.NewTextHandler(&buf, nil)))
	if snap := configdrift.Findings(); snap.HasDrift() || snap.Unknown {
		t.Fatalf("an ignored overlay must not drift, got %+v (log: %s)", snap, buf.String())
	}
	if !bytes.Contains(buf.Bytes(), []byte("dashboard overlay ignored")) {
		t.Fatalf("expected the ignore to be logged, got: %s", buf.String())
	}
}

func TestRunConfigDriftReconcileSweepStaleOverlayIgnored(t *testing.T) {
	// The #29596 review's blocker, end to end: the hand-edited-primary
	// scenario the feature itself targets. An operator hand-edits the
	// runtime config to max=5; the watcher reload keeps the edit (the
	// overlay is no longer reconciled with the config file, #29504 gap 3)
	// and a restart of an established hive boots from the runtime config
	// alone — so the still-plausible overlay carrying the pre-edit max=1
	// must not be named the persisted winner: no "live 5, persisted 1
	// (dashboard-overlay)" warn every 15 minutes, and the sweep logs why it
	// ignored the file.
	runtime := "project:\n  org: example\nreview:\n  reviewers:\n    autoscale:\n      max: 5\n"
	preEdit := "project:\n  org: example\nreview:\n  reviewers:\n    autoscale:\n      max: 1\n"
	cfg := configDriftSweepFixture(t, runtime,
		overlayBaseLine(preEdit)+"project:\n  org: example\nagents:\n  scanner: {}\nreview:\n  reviewers:\n    autoscale:\n      max: 1\n",
		"project:\n  org: example\nreview:\n  reviewers:\n    autoscale:\n      max: 5\n")
	var buf bytes.Buffer
	runConfigDriftReconcileSweep(cfg, slog.New(slog.NewTextHandler(&buf, nil)))
	if snap := configdrift.Findings(); snap.HasDrift() || snap.Unknown {
		t.Fatalf("a stale overlay must not drift, got %+v (log: %s)", snap, buf.String())
	}
	if !bytes.Contains(buf.Bytes(), []byte("dashboard overlay ignored")) {
		t.Fatalf("expected the ignore to be logged, got: %s", buf.String())
	}
}

func TestRunConfigDriftReconcileSweepUnknownWhenUnreadable(t *testing.T) {
	// Nothing can be read: unknown, never clean.
	cfg := configDriftSweepFixture(t, "", "", "project:\n  org: example\n")
	runConfigDriftReconcileSweep(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	snap := configdrift.Findings()
	if !snap.Unknown {
		t.Fatalf("expected unknown, got %+v", snap)
	}
}

func TestRunConfigDriftReconcileSweepNilSafe(t *testing.T) {
	// A nil config or logger (no published snapshot yet) is a no-op, not a
	// panic and not an unknown snapshot.
	runConfigDriftReconcileSweep(nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	runConfigDriftReconcileSweep(&config.Config{}, nil)
	if snap := configdrift.Findings(); snap.Unknown || snap.HasDrift() {
		t.Fatalf("nil inputs must leave the snapshot alone, got %+v", snap)
	}
}
