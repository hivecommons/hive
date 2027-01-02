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
		"project:\n  org: example\nagents:\n  scanner: {}\nscanner:\n  autoscale:\n    max: 3\n")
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
	// Presence rides along from the same documents: the primary carries the
	// reviewer max, the overlay the scanner max, and neither carries the
	// other's key.
	if !got.PrimaryPresence.Has("review.reviewers.autoscale.max") {
		t.Fatal("primary presence must carry review.reviewers.autoscale.max")
	}
	if got.PrimaryPresence.Has("scanner.autoscale.max") {
		t.Fatal("primary presence must not carry scanner.autoscale.max")
	}
	if !got.OverlayPresence.Has("scanner.autoscale.max") {
		t.Fatal("overlay presence must carry scanner.autoscale.max")
	}
}

func TestLoadIntendedForReconcileRecordsZeroValuePresence(t *testing.T) {
	// Key presence is the fact a parsed Config cannot express (#29596
	// review finding on the reconcile): enabled: false and max: 0 parse to
	// the zero value — indistinguishable from absent — while the boot merge
	// copies the higher layer wholesale and lets the explicit zero win. The
	// reconcile must see those keys as carried or it resolves the winner
	// wrong.
	sourcePath := driftReconcileFixture(t,
		"project:\n  org: example\nreview:\n  reviewers:\n    autoscale:\n      enabled: false\n      max: 0\n",
		"project:\n  org: example\nagents:\n  scanner: {}\nmax_agent_replicas: 0\n")
	got, err := LoadIntendedForReconcile(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"review.reviewers.autoscale.enabled", "review.reviewers.autoscale.max"} {
		if !got.PrimaryPresence.Has(field) {
			t.Errorf("primary must carry %q despite the zero value", field)
		}
	}
	if !got.OverlayPresence.Has("max_agent_replicas") {
		t.Error("overlay must carry max_agent_replicas despite the zero value")
	}
	if got.Primary.Review.Reviewers.Autoscale.Enabled || got.Primary.Review.Reviewers.Autoscale.Max != 0 {
		t.Error("the parsed values are the zero values; only presence distinguishes them")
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
	if got.OverlayPresence != nil {
		t.Fatalf("overlay presence must be nil without an overlay, got %+v", got.OverlayPresence)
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

func TestLoadIntendedForReconcileImplausibleOverlay(t *testing.T) {
	// A parseable but implausible overlay — no project.org, the truncation
	// canary — is discarded at boot (mergeLayers falls back rather than merge
	// it), so the reconcile must not count it as persisted intent either: the
	// overlay is nil with the reason recorded, and the primary speaks alone.
	sourcePath := driftReconcileFixture(t,
		"project:\n  org: example\nreview:\n  reviewers:\n    autoscale:\n      max: 5\n",
		"review:\n  reviewers:\n    autoscale:\n      max: 1\n")
	got, err := LoadIntendedForReconcile(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	if got.Overlay != nil {
		t.Fatalf("an implausible overlay must be nil, got %+v", got.Overlay)
	}
	if got.OverlayPath != "" || got.OverlayPresence != nil {
		t.Fatalf("overlay path/presence = %q/%v, want empty/nil", got.OverlayPath, got.OverlayPresence)
	}
	if got.OverlayRejectReason == "" {
		t.Fatal("expected a reject reason naming the plausibility failure")
	}
	if got.Primary == nil || got.Primary.Review.Reviewers.Autoscale.Max != 5 {
		t.Fatalf("primary must still load, got %+v", got.Primary)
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
	// Presence parses the same expanded document, so a ${VAR} value does not
	// hide its key.
	if !got.PrimaryPresence.Has("review.reviewers.autoscale.max") {
		t.Fatal("primary presence must carry the env-expanded max key")
	}
}
