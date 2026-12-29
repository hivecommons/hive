package commands

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/hivectl"
)

// relaySeams records which instance directory each verb read or stopped.
type relaySeams struct {
	statusDirs  []string
	stopDirs    []string
	drainDirs   []string
	resumeDirs  []string
	pauseDirs   []string
	handDirs    []string
	states      []string
	controlDone bool
}

func withRelaySeams(t *testing.T, states ...string) *relaySeams {
	t.Helper()
	s := &relaySeams{states: states}
	prevStatus, prevStop, prevInterval := relayInstanceStatus, relayInstanceStop, relayWatchInterval
	prevDrain, prevResume := relayInstanceDrain, relayInstanceResume
	prevDrainCount := relayInstanceDrainCount
	prevPause, prevHandBack := relayInstancePause, relayInstanceHandBack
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
	// drain and resume report a change the first time only, as the real
	// ones do for a repeated request.
	relayInstanceDrain = func(_ context.Context, instance *hivectl.ProfileStore) (bool, error) {
		s.drainDirs = append(s.drainDirs, filepath.Dir(instance.Path()))
		changed := !s.controlDone
		s.controlDone = true
		return changed, nil
	}
	relayInstanceResume = func(_ context.Context, instance *hivectl.ProfileStore) (bool, error) {
		s.resumeDirs = append(s.resumeDirs, filepath.Dir(instance.Path()))
		changed := s.controlDone
		s.controlDone = false
		return changed, nil
	}
	// The count's drain records the count as the asker, as the real one does.
	relayInstanceDrainCount = func(_ context.Context, instance *hivectl.ProfileStore) (bool, error) {
		s.drainDirs = append(s.drainDirs, filepath.Dir(instance.Path()))
		changed := !s.controlDone
		s.controlDone = true
		return changed, nil
	}
	relayInstancePause = func(_ context.Context, instance *hivectl.ProfileStore) (bool, error) {
		s.pauseDirs = append(s.pauseDirs, filepath.Dir(instance.Path()))
		changed := !s.controlDone
		s.controlDone = true
		return changed, nil
	}
	relayInstanceHandBack = func(_ context.Context, instance *hivectl.ProfileStore) (bool, error) {
		s.handDirs = append(s.handDirs, filepath.Dir(instance.Path()))
		changed := !s.controlDone
		s.controlDone = true
		return changed, nil
	}
	relayWatchInterval = time.Millisecond
	t.Cleanup(func() {
		relayInstanceStatus, relayInstanceStop, relayWatchInterval = prevStatus, prevStop, prevInterval
		relayInstanceDrain, relayInstanceResume = prevDrain, prevResume
		relayInstanceDrainCount = prevDrainCount
		relayInstancePause, relayInstanceHandBack = prevPause, prevHandBack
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
	res := decodeOneResult(t, h.out.String())
	if !res.OK || !res.Changed || res.Command != "relay stop" || res.Target != "acme-opus" {
		t.Fatalf("stop result = %+v", res)
	}
	data, _ := res.Data.(map[string]any)
	if data["schema"] != hivectl.RelayStatusSchemaV1 || data["state"] != "stopped" {
		t.Fatalf("stop result data = %v, want the relay status", res.Data)
	}
	if !strings.Contains(h.errs.String(), "acme-opus: stopped") {
		t.Fatalf("stderr = %q, want the human status line", h.errs.String())
	}
}

func TestRelayStopOfAStoppedRelayReportsNoChange(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	withRelaySeams(t, hivectl.RelayStateStopped)
	relayInstanceStop = func(context.Context, *hivectl.ProfileStore) (int, error) { return 0, nil }

	if err := h.run(t, "", "relay", "stop", "acme-opus", "-o", "json"); err != nil {
		t.Fatalf("relay stop: %v", err)
	}
	if res := decodeOneResult(t, h.out.String()); !res.OK || res.Changed {
		t.Fatalf("stop result = %+v, want ok and unchanged", res)
	}
}

func TestRelayDrainAndResumeAreIdempotentResults(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	s := withRelaySeams(t, hivectl.RelayStateIdle)

	for i, want := range []bool{true, false} {
		if err := h.run(t, "", "relay", "drain", "acme-opus", "-o", "json"); err != nil {
			t.Fatalf("relay drain #%d: %v", i+1, err)
		}
		res := decodeOneResult(t, h.out.String())
		if !res.OK || res.Changed != want || res.Command != "relay drain" || res.Target != "acme-opus" {
			t.Fatalf("drain #%d result = %+v, want changed=%t", i+1, res, want)
		}
		if data, _ := res.Data.(map[string]any); data["schema"] != hivectl.RelayStatusSchemaV1 {
			t.Fatalf("drain #%d data = %v, want the relay status", i+1, res.Data)
		}
	}
	for i, want := range []bool{true, false} {
		if err := h.run(t, "", "relay", "resume", "acme-opus", "-o", "json"); err != nil {
			t.Fatalf("relay resume #%d: %v", i+1, err)
		}
		if res := decodeOneResult(t, h.out.String()); !res.OK || res.Changed != want || res.Command != "relay resume" {
			t.Fatalf("resume #%d result = %+v, want changed=%t", i+1, res, want)
		}
	}
	want := filepath.Join(h.dir, "instances", "acme-opus")
	if len(s.drainDirs) != 2 || s.drainDirs[0] != want || len(s.resumeDirs) != 2 || s.resumeDirs[0] != want {
		t.Fatalf("drained %v, resumed %v; want the instance dir %s", s.drainDirs, s.resumeDirs, want)
	}
}

func TestRelayPauseAndHandBackAreIdempotentResults(t *testing.T) {
	for _, verb := range []struct{ args, command string }{
		{"pause", "relay pause"},
		{"hand-back", "relay hand-back"},
	} {
		t.Run(verb.args, func(t *testing.T) {
			h := newHivesHarness(t)
			h.seed(t, twoHivesWithRelay())
			s := withRelaySeams(t, hivectl.RelayStatePaused)
			for i, want := range []bool{true, false} {
				if err := h.run(t, "", "relay", verb.args, "acme-opus", "-o", "json"); err != nil {
					t.Fatalf("relay %s #%d: %v", verb.args, i+1, err)
				}
				res := decodeOneResult(t, h.out.String())
				if !res.OK || res.Changed != want || res.Command != verb.command || res.Target != "acme-opus" {
					t.Fatalf("%s #%d result = %+v, want changed=%t", verb.args, i+1, res, want)
				}
				if data, _ := res.Data.(map[string]any); data["schema"] != hivectl.RelayStatusSchemaV1 {
					t.Fatalf("%s #%d data = %v, want the relay status", verb.args, i+1, res.Data)
				}
			}
			want := filepath.Join(h.dir, "instances", "acme-opus")
			dirs := s.pauseDirs
			if verb.args == "hand-back" {
				dirs = s.handDirs
			}
			if len(dirs) != 2 || dirs[0] != want {
				t.Fatalf("%s reached %v; want the instance dir %s twice", verb.args, dirs, want)
			}
		})
	}
}

func TestRelayTaskVerbsPassTheTaskIDAndAction(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	withRelaySeams(t, hivectl.RelayStateIdle)
	prev := relayInstanceTask
	t.Cleanup(func() { relayInstanceTask = prev })
	var got []string
	relayInstanceTask = func(_ context.Context, _ *hivectl.ProfileStore, taskID, action string) (bool, error) {
		got = append(got, taskID+" "+action)
		return true, nil
	}
	for _, verb := range []string{"pause", "resume", "hand-back", "park", "unpark"} {
		if err := h.run(t, "", "relay", "task", verb, "acme-opus", "t-9", "-o", "json"); err != nil {
			t.Fatalf("relay task %s: %v", verb, err)
		}
		res := decodeOneResult(t, h.out.String())
		if !res.OK || !res.Changed || res.Command != "relay task "+verb {
			t.Fatalf("relay task %s result = %+v", verb, res)
		}
		h.out.Reset()
	}
	if want := "t-9 pause,t-9 resume,t-9 hand_back,t-9 park,t-9 unpark"; strings.Join(got, ",") != want {
		t.Fatalf("calls = %v, want %s", got, want)
	}

	relayInstanceTask = func(context.Context, *hivectl.ProfileStore, string, string) (bool, error) {
		return false, hivectl.ErrRelayTaskNotFound
	}
	if err := h.run(t, "", "relay", "task", "pause", "acme-opus", "nope"); err == nil || ExitCode(err) != ExitFailure {
		t.Fatalf("an unknown task = %v (exit %d), want a failure", err, ExitCode(err))
	}
}

func TestRelayDrainOfAStoppedRelayFails(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	withRelaySeams(t)
	relayInstanceDrain = func(context.Context, *hivectl.ProfileStore) (bool, error) {
		return false, hivectl.ErrRelayNotRunning
	}

	err := h.run(t, "", "relay", "drain", "acme-opus", "-o", "json")
	if err == nil || ExitCode(err) != ExitFailure {
		t.Fatalf("err = %v (exit %d), want a failure", err, ExitCode(err))
	}
	res := decodeOneResult(t, h.out.String())
	if res.OK || res.Error == nil || res.Error.Code != "failure" || !strings.Contains(res.Error.Message, "not running") {
		t.Fatalf("drain result = %+v", res)
	}
}

func TestRelayDrainUnknownNameIsAUsageResult(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	s := withRelaySeams(t)

	err := h.run(t, "", "relay", "drain", "nope", "-o", "json")
	if err == nil || ExitCode(err) != ExitUsage {
		t.Fatalf("err = %v (exit %d), want a usage error", err, ExitCode(err))
	}
	if res := decodeOneResult(t, h.out.String()); res.OK || res.Error == nil || res.Error.Code != "usage" {
		t.Fatalf("drain result = %+v", res)
	}
	if len(s.drainDirs) != 0 {
		t.Fatalf("drained %v for an unknown name", s.drainDirs)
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

// withRelayStart fakes the start seams and a hive checkout's Justfile, and
// records what start was asked to launch.
func withRelayStart(t *testing.T, started bool, err error) *hivectl.RelayStartOptions {
	t.Helper()
	justfile := filepath.Join(t.TempDir(), "Justfile")
	if werr := os.WriteFile(justfile, []byte("x:\n\ncontribute-hive-instance profile:\n    true\n"), 0o600); werr != nil {
		t.Fatal(werr)
	}
	t.Setenv(hivectl.RelayLauncherEnv, justfile)
	got := &hivectl.RelayStartOptions{}
	prevStart, prevExe, prevLook := relayInstanceStart, relayExecutable, relayLookPath
	relayInstanceStart = func(_ context.Context, opts hivectl.RelayStartOptions) (hivectl.RelayStatusV1, bool, error) {
		*got = opts
		id, _ := hivectl.NormalizeHiveID(opts.Hive)
		return hivectl.RelayStatusV1{Schema: hivectl.RelayStatusSchemaV1, Name: opts.Name, Hive: id, State: hivectl.RelayStateIdle}, started, err
	}
	relayExecutable = func() (string, error) { return "/usr/local/bin/hivectl", nil }
	relayLookPath = func(string) (string, error) { return "/usr/bin/just", nil }
	t.Cleanup(func() { relayInstanceStart, relayExecutable, relayLookPath = prevStart, prevExe, prevLook })
	return got
}

func TestRelayStartReportsTheFirstStatus(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	got := withRelayStart(t, true, nil)

	if err := h.run(t, "", "relay", "start", "acme-opus", "--quota-reserve", "25", "-o", "json"); err != nil {
		t.Fatalf("relay start: %v", err)
	}
	if got.Name != "acme-opus" || got.QuotaReserve != "25" || got.Executable != "/usr/local/bin/hivectl" ||
		got.Instance == nil || filepath.Dir(got.Instance.Path()) != filepath.Join(h.dir, "instances", "acme-opus") {
		t.Fatalf("started %+v", got)
	}
	res := decodeOneResult(t, h.out.String())
	if !res.OK || !res.Changed || res.Command != "relay start" || res.Target != "acme-opus" {
		t.Fatalf("start result = %+v", res)
	}
	if data, _ := res.Data.(map[string]any); data["schema"] != hivectl.RelayStatusSchemaV1 || data["state"] != hivectl.RelayStateIdle {
		t.Fatalf("start result data = %v, want the relay status", res.Data)
	}
}

func TestRelayStartOfARunningRelayReportsNoChange(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	withRelayStart(t, false, nil)

	if err := h.run(t, "", "relay", "start", "acme-opus", "-o", "json"); err != nil {
		t.Fatalf("relay start: %v", err)
	}
	if res := decodeOneResult(t, h.out.String()); !res.OK || res.Changed {
		t.Fatalf("start result = %+v, want ok and unchanged", res)
	}
}

func TestRelayStartRejectsAnInvalidQuotaReserve(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	got := withRelayStart(t, true, nil)

	err := h.run(t, "", "relay", "start", "acme-opus", "--quota-reserve", "101", "-o", "json")
	if err == nil || ExitCode(err) != ExitUsage {
		t.Fatalf("err = %v (exit %d), want a usage error", err, ExitCode(err))
	}
	if res := decodeOneResult(t, h.out.String()); res.OK || res.Error == nil || res.Error.Code != "usage" {
		t.Fatalf("start result = %+v", res)
	}
	if got.Name != "" {
		t.Fatalf("started %+v despite the invalid reserve", got)
	}
}

func TestRelayStartFailureCarriesTheLaunchLog(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	withRelayStart(t, true, &hivectl.RelayStartError{Reason: "the relay supervisor exited", Log: "/x/relay-launch.log", Tail: "Not set up yet"})

	err := h.run(t, "", "relay", "start", "acme-opus", "-o", "json")
	if err == nil || ExitCode(err) != ExitFailure {
		t.Fatalf("err = %v (exit %d), want a failure", err, ExitCode(err))
	}
	res := decodeOneResult(t, h.out.String())
	if res.OK || res.Error == nil || !strings.Contains(res.Error.Message, "relay-launch.log") || !strings.Contains(res.Error.Message, "Not set up yet") {
		t.Fatalf("start result = %+v", res)
	}
}

func TestRelayStartPreflightFailures(t *testing.T) {
	for _, tt := range []struct {
		name  string
		relay string
		setup func(*testing.T)
		want  string
	}{
		{
			name:  "unknown relay",
			relay: "missing",
			setup: func(*testing.T) {},
			want:  `no saved hive or relay named "missing"`,
		},
		{
			name:  "missing executable",
			relay: "acme-opus",
			setup: func(*testing.T) {
				relayExecutable = func() (string, error) { return "", os.ErrNotExist }
			},
			want: "locate hivectl",
		},
		{
			name:  "missing Justfile",
			relay: "acme-opus",
			setup: func(t *testing.T) {
				t.Setenv(hivectl.RelayLauncherEnv, filepath.Join(t.TempDir(), "missing"))
			},
			want: "no relay launcher found",
		},
		{
			name:  "missing just",
			relay: "acme-opus",
			setup: func(*testing.T) {
				relayLookPath = func(string) (string, error) { return "", os.ErrNotExist }
			},
			want: "the relay launcher needs just on PATH",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHivesHarness(t)
			h.seed(t, twoHivesWithRelay())
			got := withRelayStart(t, false, nil)
			tt.setup(t)

			err := h.run(t, "", "relay", "start", tt.relay, "-o", "json")
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("start error = %v, want %q", err, tt.want)
			}
			if got.Name != "" {
				t.Fatalf("started %+v despite preflight failure", got)
			}
		})
	}
}

func TestRelaySuperviseRunsTheSavedRelaysLauncher(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())

	bin := t.TempDir()
	justfile := filepath.Join(t.TempDir(), "Justfile")
	if err := os.WriteFile(justfile, []byte("\ncontribute-hive-instance profile:\n    true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(hivectl.RelayLauncherEnv, justfile)
	t.Setenv("PATH", bin)
	t.Setenv("HIVECTL_RELAY_SUPERVISOR_LOCK_FD", "")

	instance := h.store.InstanceStore("acme-opus")
	for _, tt := range []struct {
		name string
		exit string
	}{
		{name: "launcher succeeds", exit: "0"},
		{name: "launcher fails", exit: "7"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			script := "#!/bin/sh\nprintf '%s\\n' \"$@\"\nexit " + tt.exit + "\n"
			if err := os.WriteFile(filepath.Join(bin, "just"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}

			err := h.run(t, "", "relay", "supervise", "ACME-OPUS")
			if tt.exit == "0" {
				if err != nil {
					t.Fatalf("relay supervise: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "relay acme-opus: exit status "+tt.exit) {
				t.Fatalf("supervise error = %v, want launcher exit status %s", err, tt.exit)
			}
			want := strings.Join([]string{"--justfile", justfile, "--working-directory", filepath.Dir(justfile), "contribute-hive-instance", "acme-opus", ""}, "\n")
			if got := h.out.String(); got != want {
				t.Fatalf("launcher arguments = %q, want %q", got, want)
			}
			if _, err := os.Stat(instance.RelaySupervisorPath()); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("supervisor record still present or unreadable after exit: %v", err)
			}
		})
	}
}

func TestRelaySuperviseRejectsInvalidTargetsAndLaunchers(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	t.Setenv(hivectl.RelayLauncherEnv, filepath.Join(t.TempDir(), "missing"))

	err := h.run(t, "", "relay", "supervise", "missing")
	if err == nil || ExitCode(err) != ExitUsage {
		t.Fatalf("supervise unknown relay error = %v, want a usage error", err)
	}

	err = h.run(t, "", "relay", "supervise", "acme-opus")
	if !errors.Is(err, hivectl.ErrRelayLauncherMissing) {
		t.Fatalf("supervise error = %v, want %v", err, hivectl.ErrRelayLauncherMissing)
	}
}

// ── the built-in checkout-free launcher (#24866) ────────────────────────────

// TestRelayStartWithoutACheckoutUsesTheBuiltinLauncher pins the checkout-free
// path: with no Justfile above the working directory and no just on PATH,
// start still launches, through the supervisor, with no launcher at all.
func TestRelayStartWithoutACheckoutUsesTheBuiltinLauncher(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	got := withRelayStart(t, true, nil)
	// withRelayStart pins a fake checkout's Justfile; clear it, so the
	// resolution walks up from an empty working directory and finds nothing.
	t.Setenv(hivectl.RelayLauncherEnv, "")
	relayLookPath = func(string) (string, error) { return "", os.ErrNotExist }
	t.Chdir(t.TempDir())

	if err := h.run(t, "", "relay", "start", "acme-opus", "-o", "json"); err != nil {
		t.Fatalf("relay start: %v", err)
	}
	if got.Launcher != "" {
		t.Fatalf("launcher = %q, want the built-in one", got.Launcher)
	}
	if got.Name != "acme-opus" {
		t.Fatalf("started %+v", got)
	}
	if res := decodeOneResult(t, h.out.String()); !res.OK || !res.Changed {
		t.Fatalf("start result = %+v", res)
	}
	if !strings.Contains(h.errs.String(), "Relay launcher: builtin") {
		t.Errorf("start did not say which launcher it chose:\n%s", h.errs.String())
	}
}

// TestRelaySuperviseRunsTheBuiltinLauncher pins the supervisor's self-exec:
// with the builtin launcher chosen, supervise runs `hivectl relay launch
// <name>` as its launcher child, not a Justfile.
func TestRelaySuperviseRunsTheBuiltinLauncher(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())

	bin := t.TempDir()
	exe := filepath.Join(bin, "hivectl")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	prevExe := relayExecutable
	relayExecutable = func() (string, error) { return exe, nil }
	t.Setenv(hivectl.RelayLauncherBuiltinEnv, "builtin")
	t.Setenv("HIVECTL_RELAY_SUPERVISOR_LOCK_FD", "")
	t.Cleanup(func() { relayExecutable = prevExe })

	instance := h.store.InstanceStore("acme-opus")
	if err := h.run(t, "", "relay", "supervise", "ACME-OPUS"); err != nil {
		t.Fatalf("relay supervise: %v", err)
	}
	if got, want := h.out.String(), strings.Join([]string{"relay", "launch", "acme-opus", ""}, "\n"); got != want {
		t.Fatalf("launcher arguments = %q, want %q", got, want)
	}
	if _, err := os.Stat(instance.RelaySupervisorPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("supervisor record still present after exit: %v", err)
	}
}

// TestRelaySuperviseFallsBackToTheBuiltinLauncher: run by hand with no
// Justfile anywhere above, supervise still launches (no error, no just).
func TestRelaySuperviseFallsBackToTheBuiltinLauncher(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())

	bin := t.TempDir()
	exe := filepath.Join(bin, "hivectl")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	prevExe := relayExecutable
	relayExecutable = func() (string, error) { return exe, nil }
	t.Setenv(hivectl.RelayLauncherEnv, "")
	t.Setenv("HIVECTL_RELAY_SUPERVISOR_LOCK_FD", "")
	t.Chdir(t.TempDir())
	t.Cleanup(func() { relayExecutable = prevExe })

	if err := h.run(t, "", "relay", "supervise", "acme-opus"); err != nil {
		t.Fatalf("relay supervise: %v", err)
	}
	if got, want := h.out.String(), strings.Join([]string{"relay", "launch", "acme-opus", ""}, "\n"); got != want {
		t.Fatalf("launcher arguments = %q, want %q", got, want)
	}
}

// TestRelayLaunchRunsTheCheckoutFreeLauncher pins the hidden verb's wiring:
// the saved relay's name, the root store (for the projection) and the
// instance directory all reach LaunchRelayContainer.
func TestRelayLaunchRunsTheCheckoutFreeLauncher(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())

	type launchCall struct {
		name     string
		root     string
		instance string
	}
	calls := make(chan launchCall, 4)
	prev := relayInstanceLaunch
	relayInstanceLaunch = func(ctx context.Context, cfg hivectl.RelayLaunchConfig) error {
		calls <- launchCall{cfg.Name, filepath.Dir(cfg.Root.Path()), filepath.Dir(cfg.Instance.Path())}
		return nil
	}
	t.Cleanup(func() { relayInstanceLaunch = prev })

	if err := h.run(t, "", "relay", "launch", "acme-opus"); err != nil {
		t.Fatalf("relay launch: %v", err)
	}
	select {
	case call := <-calls:
		if call.name != "acme-opus" || call.root != h.dir || call.instance != filepath.Join(h.dir, "instances", "acme-opus") {
			t.Fatalf("launch config = %+v", call)
		}
	default:
		t.Fatal("the checkout-free launcher never ran")
	}

	// A launcher failure is reported, a signalled stop is not a failure of
	// the launch itself.
	relayInstanceLaunch = func(ctx context.Context, cfg hivectl.RelayLaunchConfig) error {
		return hivectl.ErrRelayLaunchSignalled
	}
	if err := h.run(t, "", "relay", "launch", "acme-opus"); err == nil || !errors.Is(err, hivectl.ErrRelayLaunchSignalled) {
		t.Fatalf("signalled err = %v, want the signalled stop verbatim", err)
	}
	relayInstanceLaunch = func(ctx context.Context, cfg hivectl.RelayLaunchConfig) error {
		return errors.New("the container exited during startup")
	}
	err := h.run(t, "", "relay", "launch", "acme-opus")
	if err == nil || !strings.Contains(err.Error(), "launch relay acme-opus") {
		t.Fatalf("err = %v, want the failure wrapped with the relay's name", err)
	}
}

func TestRelayStatusLineShowsHeldTasks(t *testing.T) {
	n := 28128
	got := relayStatusLine(hivectl.RelayStatusV1{
		Name: "r", State: "draining", Reason: "drain_requested",
		Tasks: []hivectl.RelayHeldTaskV1{
			{ID: "pr-review-1", Role: "review_round", State: "running"},
			{ID: "fix-1", Role: "parallel_fix", Repo: "hivecommons/hive", Number: &n, State: "running"},
		},
	})
	want := "r: draining (drain_requested) · review round running · parallel fix hivecommons/hive#28128 running"
	if got != want {
		t.Fatalf("relayStatusLine = %q, want %q", got, want)
	}
}
