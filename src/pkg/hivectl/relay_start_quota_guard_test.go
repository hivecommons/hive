package hivectl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The mode given to `relay start --quota-guard` wins over the environment.
func TestStartSupervisorProcessPassesTheQuotaGuard(t *testing.T) {
	t.Setenv("HIVE_CONTRIBUTOR_QUOTA_GUARD", "pause")
	dir := t.TempDir()
	exe := filepath.Join(dir, "hivectl")
	script := "#!/bin/sh\necho \"guard=$HIVE_CONTRIBUTOR_QUOTA_GUARD\"\n"
	if err := os.WriteFile(exe, []byte(script), 0o700); err != nil { // #nosec G306 -- test stand-in must be executable
		t.Fatal(err)
	}
	for guard, want := range map[string]string{"off": "guard=off", "": "guard=pause"} {
		instance := NewProfileStore(filepath.Join(dir, "instances", "acme"+guard))
		exited, err := startSupervisorProcess(RelayStartOptions{Name: "acme", Instance: instance, Executable: exe, QuotaGuard: guard})
		if err != nil {
			t.Fatalf("start = %v", err)
		}
		select {
		case err := <-exited:
			if err != nil {
				t.Fatalf("supervisor exit = %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the supervisor never exited")
		}
		data, err := os.ReadFile(instance.RelayLaunchLogPath())
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(string(data)); got != want {
			t.Errorf("with --quota-guard %q the launcher saw %q, want %q", guard, got, want)
		}
	}
}
