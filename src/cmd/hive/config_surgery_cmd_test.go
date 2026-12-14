package main

import (
	"bytes"
	"context"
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

// fakeWatchScaler drives `config-surgery watch` without a cluster. It carries
// the restore-target annotations the same way K8sScaler does.
type fakeWatchScaler struct {
	replicas int32
	anns     map[string]string
	scaled   []int32
}

func (f *fakeWatchScaler) Replicas(context.Context) (int32, error) { return f.replicas, nil }
func (f *fakeWatchScaler) Scale(_ context.Context, n int32) error {
	f.scaled = append(f.scaled, n)
	f.replicas = n
	return nil
}
func (f *fakeWatchScaler) Annotations(context.Context) (map[string]string, error) {
	out := map[string]string{}
	for k, v := range f.anns {
		out[k] = v
	}
	return out, nil
}
func (f *fakeWatchScaler) PatchAnnotations(_ context.Context, set map[string]string, remove []string) error {
	for k, v := range set {
		f.anns[k] = v
	}
	for _, k := range remove {
		delete(f.anns, k)
	}
	return nil
}

func withWatchScaler(t *testing.T, s *fakeWatchScaler) {
	t.Helper()
	old := newWatchdog
	t.Cleanup(func() { newWatchdog = old })
	newWatchdog = func(*surgeryFlags) (*surgery.Watchdog, error) {
		opts := surgery.DefaultOptions()
		opts.Deployment = surgery.DefaultDeployment
		opts.Namespace = "hive-hosted-test"
		return surgery.NewWatchdog(s, nil, opts), nil
	}
}

func TestConfigSurgeryWatchAlertsOnZeroWithNoTarget(t *testing.T) {
	withWatchScaler(t, &fakeWatchScaler{replicas: 0})
	out, errOut, code := dispatchSurgery(t, "watch", "-once")
	if code != surgeryAlertExitCode {
		t.Fatalf("exit code = %d, want %d; stdout=%q stderr=%q", code, surgeryAlertExitCode, out, errOut)
	}
	if !strings.Contains(errOut, "ALERT") {
		t.Fatalf("stderr = %q, want the alert", errOut)
	}
}

func TestConfigSurgeryWatchRestoresADrainedHive(t *testing.T) {
	s := &fakeWatchScaler{
		replicas: 0,
		anns: map[string]string{
			surgery.AnnotationPriorReplicas: "2",
			surgery.AnnotationWindowEnd:     time.Now().Add(-time.Minute).UTC().Format(time.RFC3339),
		},
	}
	withWatchScaler(t, s)
	out, errOut, code := dispatchSurgery(t, "watch", "-once")
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stdout=%q stderr=%q", code, out, errOut)
	}
	if !strings.Contains(out, "action=restored") {
		t.Fatalf("stdout = %q, want the restored action", out)
	}
	if len(s.scaled) != 1 || s.scaled[0] != 2 {
		t.Fatalf("scaled = %v, want [2]", s.scaled)
	}
}

func TestConfigSurgeryWatchRejectsNonPositiveInterval(t *testing.T) {
	_, errOut, code := dispatchSurgery(t, "watch", "-interval", "0s")
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if !strings.Contains(errOut, "must be positive") {
		t.Fatalf("stderr = %q", errOut)
	}
}
