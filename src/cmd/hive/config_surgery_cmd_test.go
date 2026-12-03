package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/surgery"
)

func dispatchSurgery(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	var out, errOut bytes.Buffer
	handled, code := dispatchSubcommand(append([]string{configSurgerySubcommand}, args...), &out, &errOut)
	if !handled {
		t.Fatalf("config-surgery was not dispatched")
	}
	return out.String(), errOut.String(), code
}

func TestConfigSurgeryStatusWithNoMarker(t *testing.T) {
	out, _, code := dispatchSurgery(t, "status", "-data", t.TempDir())
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if !strings.Contains(out, "no pending config surgery") {
		t.Fatalf("output = %q, want the no-surgery message", out)
	}
}

func TestConfigSurgeryStatusPrintsPendingMarker(t *testing.T) {
	dir := t.TempDir()
	store := surgery.NewFileStore(dir)
	m := &surgery.Marker{
		Version:       surgery.MarkerVersion,
		ID:            "abc123",
		Deployment:    surgery.DefaultDeployment,
		Namespace:     "hive-hosted-test",
		PriorReplicas: 2,
		StartedAt:     time.Now().UTC(),
		WindowEnd:     time.Now().UTC().Add(time.Hour),
		Phase:         surgery.PhaseEditing,
	}
	if err := store.Save(m); err != nil {
		t.Fatalf("Save: %v", err)
	}
	out, _, code := dispatchSurgery(t, "status", "-data", dir)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if !strings.Contains(out, `"prior_replicas": 2`) || !strings.Contains(out, `"id": "abc123"`) {
		t.Fatalf("output = %q, want the marker JSON", out)
	}
}

func TestConfigSurgeryRestoreWithoutMarkerIsANoop(t *testing.T) {
	out, _, code := dispatchSurgery(t, "restore", "-data", t.TempDir(), "-namespace", "hive-hosted-test")
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (a missing marker is not an error): %s", code, out)
	}
	if !strings.Contains(out, "nothing to restore") {
		t.Fatalf("output = %q, want the no-op message", out)
	}
}

func TestConfigSurgeryUnknownSubcommand(t *testing.T) {
	_, errOut, code := dispatchSurgery(t, "explode")
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if !strings.Contains(errOut, "unknown subcommand") {
		t.Fatalf("stderr = %q", errOut)
	}
}

func TestConfigSurgeryRunRequiresACommand(t *testing.T) {
	_, errOut, code := dispatchSurgery(t, "run", "-data", t.TempDir(), "-namespace", "hive-hosted-test")
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if !strings.Contains(errOut, "a command is required") {
		t.Fatalf("stderr = %q", errOut)
	}
}
