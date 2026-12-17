package commands

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/hivectl"
)

// relaySeams records which instance directory each verb read or stopped.
type relaySeams struct {
	statusDirs []string
	stopDirs   []string
	states     []string
}

func withRelaySeams(t *testing.T, states ...string) *relaySeams {
	t.Helper()
	s := &relaySeams{states: states}
	prevStatus, prevStop, prevInterval := relayInstanceStatus, relayInstanceStop, relayWatchInterval
	relayInstanceStatus = func(_ context.Context, name, hive string, instance *hivectl.ProfileStore) hivectl.RelayStatusV1 {
		s.statusDirs = append(s.statusDirs, filepath.Dir(instance.Path()))
		state := hivectl.RelayStateStopped
		if len(s.states) > 0 {
			state = s.states[0]
			if len(s.states) > 1 {
				s.states = s.states[1:]
			}
		}
		id, _ := hivectl.NormalizeHiveID(hive)
		return hivectl.RelayStatusV1{Schema: hivectl.RelayStatusSchemaV1, Name: name, Hive: id, State: state}
	}
	relayInstanceStop = func(_ context.Context, instance *hivectl.ProfileStore) (int, error) {
		s.stopDirs = append(s.stopDirs, filepath.Dir(instance.Path()))
		return 1, nil
	}
	relayWatchInterval = time.Millisecond
	t.Cleanup(func() {
		relayInstanceStatus, relayInstanceStop, relayWatchInterval = prevStatus, prevStop, prevInterval
	})
	return s
}

func TestRelayStatusJSONIsVersioned(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	s := withRelaySeams(t, hivectl.RelayStateIdle)

	if err := h.run(t, "", "relay", "status", "ACME-OPUS", "-o", "json"); err != nil {
		t.Fatalf("relay status: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(h.out.Bytes(), &got); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, h.out.String())
	}
	if got["schema"] != "hive.relay.status/v1" || got["name"] != "acme-opus" || got["state"] != "idle" || got["hive"] != "https://acme.example" {
		t.Fatalf("status = %v", got)
	}
	// The relay is read from its own instance directory, not the base config.
	if want := filepath.Join(h.dir, "instances", "acme-opus"); len(s.statusDirs) != 1 || s.statusDirs[0] != want {
		t.Errorf("read %v, want the instance dir %s", s.statusDirs, want)
	}
	if strings.Contains(h.out.String(), "tok-acme") {
		t.Fatal("status printed a registration token")
	}
}

func TestRelayStatusAcceptsAProfileName(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	withRelaySeams(t, hivectl.RelayStateWorking)

	if err := h.run(t, "", "relay", "status", "other"); err != nil {
		t.Fatalf("relay status: %v", err)
	}
	if out := h.out.String(); !strings.Contains(out, "other: working") || !strings.Contains(out, "https://other.example") {
		t.Fatalf("table output = %q", out)
	}
}

func TestRelayStatusUnknownNameIsAUsageError(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	withRelaySeams(t)

	err := h.run(t, "", "relay", "status", "nope")
	if err == nil || ExitCode(err) != ExitUsage {
		t.Fatalf("err = %v (exit %d), want a usage error", err, ExitCode(err))
	}
}

func TestRelayStatusWatchStreamsOneObjectPerChange(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	withRelaySeams(t, "idle", "idle", "working", "working", "stopped")

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	root := NewRootCommand(strings.NewReader(""), h.out, h.errs)
	root.SetArgs([]string{"relay", "status", "acme-opus", "--watch", "-o", "json"})
	if err := root.ExecuteContext(ctx); err != nil {
		t.Fatalf("relay status --watch: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(h.out.String()), "\n")
	var states []string
	for _, line := range lines {
		var got hivectl.RelayStatusV1
		if err := json.Unmarshal([]byte(line), &got); err != nil {
			t.Fatalf("line %q is not one JSON object: %v", line, err)
		}
		states = append(states, got.State)
	}
	if strings.Join(states, ",") != "idle,working,stopped" {
		t.Fatalf("streamed states = %v, want one line per change", states)
	}
}

func TestRelayStopStopsTheInstanceAndReportsStopped(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	s := withRelaySeams(t, hivectl.RelayStateStopped)

	if err := h.run(t, "", "relay", "stop", "acme-opus", "-o", "json"); err != nil {
		t.Fatalf("relay stop: %v", err)
	}
	if len(s.stopDirs) != 1 || s.stopDirs[0] != filepath.Join(h.dir, "instances", "acme-opus") {
		t.Fatalf("stopped %v", s.stopDirs)
	}
	var got hivectl.RelayStatusV1
	if err := json.Unmarshal(h.out.Bytes(), &got); err != nil || got.State != "stopped" || got.Schema != hivectl.RelayStatusSchemaV1 {
		t.Fatalf("stop output = %s (%v)", h.out.String(), err)
	}
}

func TestRelayStatusLineSummarisesTaskAndIsolation(t *testing.T) {
	n := 42
	got := relayStatusLine(hivectl.RelayStatusV1{
		Name:      "acme-opus",
		State:     "working",
		Reason:    "draining",
		Hive:      "https://acme.example",
		Task:      &hivectl.RelayTaskV1{ID: "t-1", Repo: "acme/app", Number: &n},
		Isolation: &hivectl.RelayIsolationV1{Runtime: "podman", Mode: "krun"},
	})
	want := "acme-opus: working (draining) · task acme/app#42 [t-1] · podman/krun · https://acme.example"
	if got != want {
		t.Fatalf("relayStatusLine = %q, want %q", got, want)
	}
	if got := relayStatusLine(hivectl.RelayStatusV1{Name: "x", State: "idle", Task: &hivectl.RelayTaskV1{}, Isolation: &hivectl.RelayIsolationV1{Runtime: "native"}}); got != "x: idle · task · native" {
		t.Fatalf("bare relayStatusLine = %q", got)
	}
}

func TestRelayStatusRejectsAnInvalidOutput(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	withRelaySeams(t)

	err := h.run(t, "", "relay", "status", "acme-opus", "-o", "xml")
	if err == nil || ExitCode(err) != ExitUsage {
		t.Fatalf("err = %v (exit %d), want a usage error", err, ExitCode(err))
	}
}

func TestRelayStatusWatchTablePrintsOneLinePerChange(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	withRelaySeams(t, "idle", "working")

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	root := NewRootCommand(strings.NewReader(""), h.out, h.errs)
	root.SetArgs([]string{"relay", "status", "acme-opus", "--watch"})
	if err := root.ExecuteContext(ctx); err != nil {
		t.Fatalf("relay status --watch: %v", err)
	}
	if out := h.out.String(); !strings.Contains(out, "acme-opus: idle") || !strings.Contains(out, "acme-opus: working") {
		t.Fatalf("watch table output = %q", out)
	}
}

func TestRelayStopReportsTheStopError(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	withRelaySeams(t)
	relayInstanceStop = func(context.Context, *hivectl.ProfileStore) (int, error) {
		return 0, errors.New("runtime gone")
	}

	err := h.run(t, "", "relay", "stop", "acme-opus")
	if err == nil || !strings.Contains(err.Error(), "stop relay acme-opus: runtime gone") {
		t.Fatalf("err = %v, want the wrapped stop error", err)
	}
}

func TestRelayStopUnknownNameIsAUsageError(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	s := withRelaySeams(t)

	err := h.run(t, "", "relay", "stop", "nope")
	if err == nil || ExitCode(err) != ExitUsage {
		t.Fatalf("err = %v (exit %d), want a usage error", err, ExitCode(err))
	}
	if len(s.stopDirs) != 0 {
		t.Fatalf("stopped %v for an unknown name", s.stopDirs)
	}
}
