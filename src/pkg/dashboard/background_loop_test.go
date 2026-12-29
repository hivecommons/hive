package dashboard

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
)

// TestSpawnBackgroundLoopRunsFnAndLogsName pins the observability half of
// the package's loop guard (hivecommons/hive#28086, mirroring the
// daemon-side guard from #26055): a loop started through
// spawnBackgroundLoop logs its name, so a hung or dead loop is attributable
// from the daemon's structured log.
func TestSpawnBackgroundLoopRunsFnAndLogsName(t *testing.T) {
	var sb strings.Builder
	done := make(chan struct{})
	spawnBackgroundLoop(slog.New(slog.NewTextHandler(&sb, nil)), "test-loop", func() { close(done) })

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("spawned loop did not run")
	}
	if out := sb.String(); !strings.Contains(out, "background loop started") || !strings.Contains(out, "test-loop") {
		t.Fatalf("missing start log naming the loop:\n%s", out)
	}
}

// TestRunBackgroundLoopPanicLogsAndRepanics pins the panic half of the
// guard: the panic is logged with the loop's name, panic value and stack
// through slog, then re-panicked so the process-death policy is unchanged —
// the daemon dies as it always did, but with a structured trace of which
// loop died.
func TestRunBackgroundLoopPanicLogsAndRepanics(t *testing.T) {
	var sb strings.Builder
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("runBackgroundLoop must re-panic so the process-death policy is unchanged")
		}
		if r != "boom" {
			t.Fatalf("re-panic value = %v, want the original panic value", r)
		}
		out := sb.String()
		for _, want := range []string{"background loop panicked", "boom-loop", "boom", "stack"} {
			if !strings.Contains(out, want) {
				t.Fatalf("missing %q in panic log:\n%s", want, out)
			}
		}
	}()
	runBackgroundLoop(slog.New(slog.NewTextHandler(&sb, nil)), "boom-loop", func() { panic("boom") })
}

// TestRunBackgroundLoopNilLoggerFallsBackToDefault covers the nil-logger
// fallback: a nil logger must not turn the guard into a second panic.
func TestRunBackgroundLoopNilLoggerFallsBackToDefault(t *testing.T) {
	ran := false
	runBackgroundLoop(nil, "nil-logger-loop", func() { ran = true })
	if !ran {
		t.Fatal("fn did not run with a nil logger")
	}
}

// TestContributeWSHubStartNamesLoops pins that every loop the contribute hub
// starts runs under the named guard (#28086): the hub's maintenance loops
// run in the daemon process, and a panic in one of them must be attributed
// to the loop's name instead of killing the daemon with only the runtime's
// raw dump. The two top-level loops are named synchronously by start(); the
// loops cleanupLoop spawns name themselves as it runs, so the test polls.
func TestContributeWSHubStartNamesLoops(t *testing.T) {
	t.Setenv("HIVE_CONTRIBUTORS_DIR", t.TempDir())
	logs := &lockedBuffer{}
	hub := newContributeWSHub(slog.New(slog.NewTextHandler(logs, nil)), nil)
	hub.start()
	defer hub.Close()

	want := []string{
		"contribute-ws-standby-reconcile",
		"contribute-ws-cleanup",
		"contribute-ws-blocked-claims",
		"contribute-ws-rework-offer",
		"contribute-ws-author-reply-release",
		"contribute-ws-unverified-already-done",
		"contribute-ws-held-task-reconcile",
		"contribute-ws-stage-runner",
	}
	missing := func() []string {
		out := logs.String()
		var miss []string
		for _, w := range want {
			if !strings.Contains(out, w) {
				miss = append(miss, w)
			}
		}
		return miss
	}
	// Wait on the observable (every name logged) instead of a fixed sleep;
	// describe runs only at the deadline, so the failure diagnostic names the
	// loops still missing then rather than at t=0.
	testutil.EventuallyEveryFunc(t, 5*time.Second, 10*time.Millisecond, func() bool {
		return len(missing()) == 0
	}, func() string {
		return fmt.Sprintf("hub.start must name every loop it starts; missing %v in:\n%s", missing(), logs.String())
	})
}

// TestStartNousGateWatchNamesLoop pins that the nous gate watch runs under
// the named guard (#28086). The start line is written synchronously, so it
// is already in the log when StartNousGateWatch returns.
func TestStartNousGateWatchNamesLoop(t *testing.T) {
	store := &fakeGateStore{}
	_, deps, _ := gateTestServer(t, store)
	logs := &lockedBuffer{}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	StartNousGateWatch(ctx, deps.Nous, time.Millisecond, slog.New(slog.NewTextHandler(logs, nil)))

	if out := logs.String(); !strings.Contains(out, "background loop started") || !strings.Contains(out, "nous-gate-watch") {
		t.Fatalf("StartNousGateWatch must name the loop it starts:\n%s", out)
	}
}

// TestStartContributeMetricsNamesLoop pins that the contribute metrics
// rollup runs under the named guard (#28086).
func TestStartContributeMetricsNamesLoop(t *testing.T) {
	t.Setenv("HIVE_METRICS_FILE", filepath.Join(t.TempDir(), "metrics.json"))
	t.Setenv("HIVE_CONTRIBUTORS_DIR", t.TempDir())
	logs := &lockedBuffer{}
	s := NewServer(0, slog.New(slog.NewTextHandler(logs, nil)))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartContributeMetrics(ctx)

	if out := logs.String(); !strings.Contains(out, "background loop started") || !strings.Contains(out, "contribute-metrics") {
		t.Fatalf("StartContributeMetrics must name the loop it starts:\n%s", out)
	}
}

// TestStartSessionSweeperNamesLoop pins that the session sweeper runs under
// the named guard (#28086).
func TestStartSessionSweeperNamesLoop(t *testing.T) {
	e := newSessionTestEnv(t, true)
	logs := &lockedBuffer{}
	e.s.logger = slog.New(slog.NewTextHandler(logs, nil))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.s.StartSessionSweeper(ctx)

	if out := logs.String(); !strings.Contains(out, "background loop started") || !strings.Contains(out, "session-sweeper") {
		t.Fatalf("StartSessionSweeper must name the loop it starts:\n%s", out)
	}
}

// TestStartCompliancePostureNamesLoop pins that the compliance posture loop
// runs under the named guard (#28086).
func TestStartCompliancePostureNamesLoop(t *testing.T) {
	isolatePosture(t)
	logs := &lockedBuffer{}
	s := complianceTestServer()
	s.logger = slog.New(slog.NewTextHandler(logs, nil))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartCompliancePosture(ctx)

	if out := logs.String(); !strings.Contains(out, "background loop started") || !strings.Contains(out, "compliance-posture") {
		t.Fatalf("StartCompliancePosture must name the loop it starts:\n%s", out)
	}
}
