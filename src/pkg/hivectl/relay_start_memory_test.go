package hivectl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The limit given to `relay start --memory` wins over the environment.
func TestStartSupervisorProcessPassesTheMemoryLimit(t *testing.T) {
	t.Setenv("HIVE_CONTAINER_MEMORY", "6g")
	dir := t.TempDir()
	exe := filepath.Join(dir, "hivectl")
	script := "#!/bin/sh\necho \"memory=$HIVE_CONTAINER_MEMORY\"\n"
	if err := os.WriteFile(exe, []byte(script), 0o700); err != nil { // #nosec G306 -- test stand-in must be executable
		t.Fatal(err)
	}
	for limit, want := range map[string]string{"3g": "memory=3g", "": "memory=6g"} {
		instance := NewProfileStore(filepath.Join(dir, "instances", "acme"+limit))
		exited, err := startSupervisorProcess(RelayStartOptions{Name: "acme", Instance: instance, Executable: exe, Memory: limit})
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
			t.Errorf("with --memory %q the launcher saw %q, want %q", limit, got, want)
		}
	}
}
