package dashboard

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// A Compose upgrade can run for up to standaloneUpgradeTimeout, so an
// owner-approved one must return to the heartbeat loop before the helper
// finishes, refuse a second while it runs, and record a later failure.
func TestOwnerComposeUpgradeRunsOffTheCallerGoroutine(t *testing.T) {
	clearDeploymentEnv(t)
	oldStatePath := dashboardUpgradeStatePath
	dashboardUpgradeStatePath = filepath.Join(t.TempDir(), "upgrade-state.json")
	t.Cleanup(func() { dashboardUpgradeStatePath = oldStatePath })

	dir := t.TempDir()
	release := filepath.Join(dir, "release")
	argsPath := filepath.Join(dir, "args")
	helper := filepath.Join(dir, "helper.sh")
	script := "#!/bin/sh\nprintf '%s' \"$*\" > " + shellQuote(argsPath) + "\n" +
		"while [ ! -e " + shellQuote(release) + " ]; do sleep 0.01; done\n" +
		"echo 'pull failed' >&2\nexit 3\n"
	if err := os.WriteFile(helper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	oldRun := runOwnerUpgradeInBackground
	runOwnerUpgradeInBackground = func(f func()) {
		go func() {
			defer close(done)
			f()
		}()
	}
	t.Cleanup(func() { runOwnerUpgradeInBackground = oldRun })

	srv := NewServer(0, slog.Default())
	srv.deps = &Dependencies{Config: &config.Config{
		Deployment: config.DeploymentConfig{Runtime: "docker-compose", UpgradeHelper: helper},
	}, Logger: slog.Default()}

	returned := make(chan error, 1)
	go func() {
		returned <- srv.RunOwnerLifecycleAction("upgrade", map[string]string{"target": "abcdef1234"}, "owner-action:alice")
	}()
	select {
	case err := <-returned:
		if err != nil {
			t.Fatalf("RunOwnerLifecycleAction: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("RunOwnerLifecycleAction waited for the upgrade helper")
	}
	if st := readDashboardUpgradeState(); st == nil || st.State != dashboardUpgradeStateStarted || st.Target != "ghcr.io/hivecommons/hive:abcdef1" {
		t.Fatalf("state after accept = %+v", st)
	}
	if err := srv.RunOwnerLifecycleAction("switch_channel", map[string]string{"channel": "edge"}, "owner-action:alice"); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("second upgrade while the first runs: err = %v", err)
	}

	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("background upgrade did not finish")
	}
	if st := readDashboardUpgradeState(); st == nil || st.State != dashboardUpgradeStateFailed || !strings.Contains(st.Reason, "pull failed") {
		t.Fatalf("state after helper failure = %+v", st)
	}
	if got, _ := os.ReadFile(argsPath); string(got) != "upgrade --runtime docker-compose --ref ghcr.io/hivecommons/hive:abcdef1" {
		t.Fatalf("helper args = %q", got)
	}
	if ownerUpgradeInFlight.Load() {
		t.Fatal("in-flight guard still held after the upgrade finished")
	}
}

func TestOwnerComposeUpgradeMissingHelperFailsInline(t *testing.T) {
	clearDeploymentEnv(t)
	srv := NewServer(0, slog.Default())
	srv.deps = &Dependencies{Config: &config.Config{
		Deployment: config.DeploymentConfig{Runtime: "docker-compose", UpgradeHelper: filepath.Join(t.TempDir(), "missing")},
	}, Logger: slog.Default()}
	oldRun := runOwnerUpgradeInBackground
	runOwnerUpgradeInBackground = func(func()) { t.Fatal("upgrade started without a helper") }
	t.Cleanup(func() { runOwnerUpgradeInBackground = oldRun })
	if err := srv.RunOwnerLifecycleAction("upgrade", map[string]string{"channel": "stable"}, "owner-action:alice"); err == nil {
		t.Fatal("expected an error without an upgrade helper")
	}
}
