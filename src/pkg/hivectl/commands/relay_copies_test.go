package commands

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/hivectl"
)

// fakeRelays is a set of running relays keyed by instance name. It stands in
// for the start, status, stop, drain and resume calls, so no container runs.
type fakeRelays struct {
	dir     string
	running map[string]*hivectl.RelayStatusV1
}

func newFakeRelays(t *testing.T, dir string) *fakeRelays {
	t.Helper()
	withRelaySeams(t)
	withRelayStart(t, true, nil)
	t.Setenv("HIVE_CONTAINER_MEMORY", "none")
	f := &fakeRelays{dir: dir, running: map[string]*hivectl.RelayStatusV1{}}
	nameOf := func(instance *hivectl.ProfileStore) string { return filepath.Base(filepath.Dir(instance.Path())) }
	relayInstanceStatus = func(_ context.Context, name, _ string, instance *hivectl.ProfileStore) hivectl.RelayStatusV1 {
		if s := f.running[nameOf(instance)]; s != nil {
			return *s
		}
		return hivectl.RelayStatusV1{Schema: hivectl.RelayStatusSchemaV1, Name: name, State: hivectl.RelayStateStopped}
	}
	relayInstanceStart = func(_ context.Context, opts hivectl.RelayStartOptions) (hivectl.RelayStatusV1, bool, error) {
		f.add(t, opts.Name, false)
		return *f.running[opts.Name], true, nil
	}
	relayInstanceStop = func(_ context.Context, instance *hivectl.ProfileStore) (int, error) {
		if f.running[nameOf(instance)] == nil {
			return 0, nil
		}
		delete(f.running, nameOf(instance))
		return 1, nil
	}
	relayInstanceDrain = func(_ context.Context, instance *hivectl.ProfileStore) (bool, error) {
		s := f.running[nameOf(instance)]
		if s == nil {
			return false, hivectl.ErrRelayNotRunning
		}
		s.Reason = "drained"
		if s.Task != nil {
			s.State, s.Reason = hivectl.RelayStateDraining, "drain_requested"
		}
		return true, nil
	}
	relayInstanceResume = func(_ context.Context, instance *hivectl.ProfileStore) (bool, error) {
		s := f.running[nameOf(instance)]
		s.Reason = ""
		if s.Task != nil {
			s.State = hivectl.RelayStateWorking
		}
		return true, nil
	}
	return f
}

// add makes a relay run, with a task when busy, and creates its directory.
func (f *fakeRelays) add(t *testing.T, name string, busy bool) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(f.dir, "instances", name), 0o700); err != nil {
		t.Fatal(err)
	}
	s := &hivectl.RelayStatusV1{Schema: hivectl.RelayStatusSchemaV1, Name: name, State: hivectl.RelayStateIdle}
	if busy {
		s.State, s.Task = hivectl.RelayStateWorking, &hivectl.RelayTaskV1{ID: "task-1"}
	}
	f.running[name] = s
}

func (f *fakeRelays) wantRunning(t *testing.T, want ...string) {
	t.Helper()
	var got []string
	for name := range f.running {
		got = append(got, name)
	}
	sort.Strings(got)
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("running relays = %v, want %v", got, want)
	}
}

func TestRelayStartCountStartsSeparateCopies(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	f := newFakeRelays(t, h.dir)

	if err := h.run(t, "", "relay", "start", "acme-opus", "--count", "3"); err != nil {
		t.Fatalf("relay start --count 3: %v", err)
	}
	f.wantRunning(t, "acme-opus", "acme-opus.2", "acme-opus.3")
	if !strings.Contains(h.out.String(), "acme-opus: 3 of 3 copies running") {
		t.Fatalf("stdout = %q, want the summary line", h.out.String())
	}

	// A copy that died is replaced; the others are left alone.
	delete(f.running, "acme-opus.2")
	if err := h.run(t, "", "relay", "start", "acme-opus", "--count", "3"); err != nil {
		t.Fatalf("second relay start --count 3: %v", err)
	}
	f.wantRunning(t, "acme-opus", "acme-opus.2", "acme-opus.3")
}

func TestRelayStartCountScalesDownWithoutKillingWork(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	f := newFakeRelays(t, h.dir)
	f.add(t, "acme-opus", false)
	f.add(t, "acme-opus.2", true)
	f.add(t, "acme-opus.3", true)

	// The idle relay stops first, although it has the lowest number.
	if err := h.run(t, "", "relay", "start", "acme-opus", "--count", "2"); err != nil {
		t.Fatalf("relay start --count 2: %v", err)
	}
	f.wantRunning(t, "acme-opus.2", "acme-opus.3")

	// Both are busy: one is told to finish and is not stopped.
	if err := h.run(t, "", "relay", "start", "acme-opus", "--count", "1"); err != nil {
		t.Fatalf("relay start --count 1: %v", err)
	}
	f.wantRunning(t, "acme-opus.2", "acme-opus.3")
	if got := f.running["acme-opus.3"].Reason; got != "drain_requested" {
		t.Fatalf("acme-opus.3 reason = %q, want drain_requested", got)
	}
	if !strings.Contains(h.errs.String(), "acme-opus.3 is finishing its task") {
		t.Fatalf("stderr = %q, want the finishing note", h.errs.String())
	}

	// Its task ended: the same command now stops it.
	f.running["acme-opus.3"].Task = nil
	if err := h.run(t, "", "relay", "start", "acme-opus", "--count", "1"); err != nil {
		t.Fatalf("second relay start --count 1: %v", err)
	}
	f.wantRunning(t, "acme-opus.2")
}

func TestRelayStartCountResumesACopyThatWasLeaving(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	f := newFakeRelays(t, h.dir)
	f.add(t, "acme-opus", false)
	f.add(t, "acme-opus.2", true)
	f.running["acme-opus.2"].State, f.running["acme-opus.2"].Reason = hivectl.RelayStateDraining, "drain_requested"

	if err := h.run(t, "", "relay", "start", "acme-opus", "--count", "2"); err != nil {
		t.Fatalf("relay start --count 2: %v", err)
	}
	f.wantRunning(t, "acme-opus", "acme-opus.2")
	if got := f.running["acme-opus.2"].State; got != hivectl.RelayStateWorking {
		t.Fatalf("acme-opus.2 state = %q, want working", got)
	}
}

func TestRelayStartCountStopsAtTheFreeMemory(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("free memory is read from /proc/meminfo")
	}
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	f := newFakeRelays(t, h.dir)
	t.Setenv("HIVE_CONTAINER_MEMORY", "900000g")

	err := h.run(t, "", "relay", "start", "acme-opus", "--count", "2")
	if err == nil || !strings.Contains(err.Error(), "not enough free memory") {
		t.Fatalf("err = %v, want not enough free memory", err)
	}
	f.wantRunning(t)

	if err := h.run(t, "", "relay", "start", "acme-opus", "--count", "2", "--ignore-memory"); err != nil {
		t.Fatalf("relay start --count 2 --ignore-memory: %v", err)
	}
	f.wantRunning(t, "acme-opus", "acme-opus.2")
}

func TestRelayStartCountRefusesUnsafeCopies(t *testing.T) {
	h := newHivesHarness(t)
	set := twoHivesWithRelay()
	set.Profiles[0].Relays = append(set.Profiles[0].Relays,
		hivectl.Relay{Name: "acme-opus.3", Backend: "claude", Model: "claude-opus-4-6"},
		hivectl.Relay{Name: "a-relay-with-a-name-of-32-letters", Backend: "claude", Model: "claude-opus-4-6"})
	h.seed(t, set)
	f := newFakeRelays(t, h.dir)

	for _, tc := range []struct{ name, count, want string }{
		{"acme-opus", "0", "--count must be from 1 to 32"},
		{"acme-opus", "33", "--count must be from 1 to 32"},
		{"acme-opus", "3", "already a saved hive or relay"},
		{"acme-opus.2", "2", "is a copy of one"},
		{"a-relay-with-a-name-of-32-letters", "2", "use a shorter relay name"},
	} {
		err := h.run(t, "", "relay", "start", tc.name, "--count", tc.count)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("relay start %s --count %s: err = %v, want %q", tc.name, tc.count, err, tc.want)
		}
	}
	f.wantRunning(t)
}

func TestRelayStopStopsEveryCopy(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	f := newFakeRelays(t, h.dir)
	f.add(t, "acme-opus", false)
	f.add(t, "acme-opus.2", false)
	f.add(t, "acme-opus.3", false)
	credentials := filepath.Join(h.dir, "instances", "acme-opus.3", "contributor.env")
	if err := os.WriteFile(credentials, []byte("X=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := h.run(t, "", "relay", "stop", "acme-opus.2"); err != nil {
		t.Fatalf("relay stop acme-opus.2: %v", err)
	}
	f.wantRunning(t, "acme-opus", "acme-opus.3")
	if err := h.run(t, "", "relay", "stop", "acme-opus"); err != nil {
		t.Fatalf("relay stop acme-opus: %v", err)
	}
	f.wantRunning(t)
	if _, err := os.Stat(credentials); !os.IsNotExist(err) {
		t.Fatalf("the stopped copy kept its credential file: %v", err)
	}
}
