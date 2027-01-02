package config

import (
	"os"
	"path/filepath"
	"testing"
)

// driftReconcileFixture points the persisted-layer paths at a temp dir with
// the given file contents and returns a cleanup restoring production paths.
func driftReconcileFixture(t *testing.T, runtime, overlay string) (sourcePath string) {
	t.Helper()
	dir := t.TempDir()
	origRuntime, origOverlay := RuntimeConfigFile, DashboardOverlayFile
	RuntimeConfigFile = filepath.Join(dir, "hive.yaml.runtime")
	DashboardOverlayFile = filepath.Join(dir, "hive.yaml.dashboard")
	t.Cleanup(func() {
		RuntimeConfigFile, DashboardOverlayFile = origRuntime, origOverlay
	})
	sourcePath = filepath.Join(dir, "hive.yaml")
	if runtime != "" {
		if err := os.WriteFile(RuntimeConfigFile, []byte(runtime), 0o600); err != nil {
			t.Fatal(err)
		}
		// PersistedConfigPath prefers the runtime file; the source path only
		// needs to exist for the fallback case, not this one.
	}
	if overlay != "" {
		if err := os.WriteFile(DashboardOverlayFile, []byte(overlay), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return sourcePath
}

func TestLoadIntendedForReconcileReadsBothLayers(t *testing.T) {
	sourcePath := driftReconcileFixture(t,
		"project:\n  org: example\nreview:\n  reviewers:\n    autoscale:\n      max: 5\n",
		"project:\n  org: example\nscanner:\n  autoscale:\n    max: 3\n")
	got, err := LoadIntendedForReconcile(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	if got.Primary == nil || got.PrimaryPath != RuntimeConfigFile {
		t.Fatalf("primary = %+v (%q)", got.Primary, got.PrimaryPath)
	}
	if got.Primary.Review.Reviewers.Autoscale.Max != 5 {
		t.Fatalf("primary max = %d", got.Primary.Review.Reviewers.Autoscale.Max)
	}
	if got.Overlay == nil || got.OverlayPath != DashboardOverlayFile {
		t.Fatalf("overlay = %+v (%q)", got.Overlay, got.OverlayPath)
	}
	if got.Overlay.Scanner.Autoscale.Max != 3 {
		t.Fatalf("overlay scanner max = %d", got.Overlay.Scanner.Autoscale.Max)
	}
	if got.OverlayRejectReason != "" {
		t.Fatalf("unexpected reject reason %q", got.OverlayRejectReason)
	}
}

func TestLoadIntendedForReconcileWithoutOverlay(t *testing.T) {
	// No overlay file — the common shape outside Kubernetes. The overlay is
	// nil, not an error, exactly as at boot.
	sourcePath := driftReconcileFixture(t, "project:\n  org: example\nmax_agent_replicas: 6\n", "")
	got, err := LoadIntendedForReconcile(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	if got.Overlay != nil || got.OverlayPath != "" || got.OverlayRejectReason != "" {
		t.Fatalf("overlay = %+v/%q/%q", got.Overlay, got.OverlayPath, got.OverlayRejectReason)
	}
	if got.Primary.MaxAgentReplicas != 6 {
		t.Fatalf("replica cap = %d", got.Primary.MaxAgentReplicas)
	}
}

func TestLoadIntendedForReconcileUnparsableOverlay(t *testing.T) {
	// A malformed overlay is drift-irrelevant the way it is boot-irrelevant:
	// the primary reconciles alone, with the reason recorded.
	sourcePath := driftReconcileFixture(t, "project:\n  org: example\n", "review: [broken\n")
	got, err := LoadIntendedForReconcile(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	if got.Overlay != nil {
		t.Fatalf("overlay should be nil, got %+v", got.Overlay)
	}
	if got.OverlayRejectReason == "" {
		t.Fatalf("expected a reject reason")
	}
	if got.Primary == nil {
		t.Fatalf("primary must still load")
	}
}

func TestLoadIntendedForReconcileFallsBackToSourcePath(t *testing.T) {
	// No runtime file (a bare binary on a host): PersistedConfigPath falls
	// back to the resolved source path, so the reconcile reads that.
	dir := t.TempDir()
	origRuntime, origOverlay := RuntimeConfigFile, DashboardOverlayFile
	RuntimeConfigFile = filepath.Join(dir, "absent.runtime")
	DashboardOverlayFile = filepath.Join(dir, "absent.dashboard")
	t.Cleanup(func() {
		RuntimeConfigFile, DashboardOverlayFile = origRuntime, origOverlay
	})
	sourcePath := filepath.Join(dir, "hive.yaml")
	if err := os.WriteFile(sourcePath, []byte("project:\n  org: example\nmax_agent_replicas: 4\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := LoadIntendedForReconcile(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	if got.PrimaryPath != sourcePath || got.Primary.MaxAgentReplicas != 4 {
		t.Fatalf("primary = %q %+v", got.PrimaryPath, got.Primary)
	}
}

func TestLoadIntendedForReconcileUnreadablePrimaryIsAnError(t *testing.T) {
	dir := t.TempDir()
	origRuntime, origOverlay := RuntimeConfigFile, DashboardOverlayFile
	RuntimeConfigFile = filepath.Join(dir, "absent.runtime")
	DashboardOverlayFile = filepath.Join(dir, "absent.dashboard")
	t.Cleanup(func() {
		RuntimeConfigFile, DashboardOverlayFile = origRuntime, origOverlay
	})
	if _, err := LoadIntendedForReconcile(filepath.Join(dir, "no-such-hive.yaml")); err == nil {
		t.Fatal("expected an error when nothing can be read")
	}
}

func TestLoadIntendedForReconcileExpandsEnvVars(t *testing.T) {
	// A value written as ${VAR} reads the same on both sides of the
	// reconcile: the layer parses with env expansion, like the load path.
	t.Setenv("HIVE_TEST_DRIFT_MAX", "7")
	sourcePath := driftReconcileFixture(t,
		"project:\n  org: example\nreview:\n  reviewers:\n    autoscale:\n      max: ${HIVE_TEST_DRIFT_MAX}\n", "")
	got, err := LoadIntendedForReconcile(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	if got.Primary.Review.Reviewers.Autoscale.Max != 7 {
		t.Fatalf("max = %d, want 7", got.Primary.Review.Reviewers.Autoscale.Max)
	}
}
