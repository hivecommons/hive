package main

import (
	"log/slog"
	"strings"
	"testing"
	"time"
)

// TestSpawnBackgroundLoopRunsFnAndLogsName pins the observability half of
// hivecommons/hive#26055: a loop started through spawnBackgroundLoop logs its
// name, so a hung or dead loop is attributable from the daemon's structured
// log. The start line is written synchronously before the goroutine starts,
// so it is already in the log when the spawned fn first runs.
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

// TestRunBackgroundLoopPanicLogsAndRepanics pins the panic half of #26055: the
// panic is logged with the loop's name, panic value and stack through slog,
// then re-panicked so the process-death policy is unchanged — the daemon dies
// as it always did, but with a structured trace of which loop died.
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

// TestDefaultBootLaunchDepsSpawnNamesLoop pins that the production spawn uses
// the name it is handed (it used to discard it, #26055): the spawned loop
// carries the name into the start log and runs asynchronously.
func TestDefaultBootLaunchDepsSpawnNamesLoop(t *testing.T) {
	var sb strings.Builder
	deps := defaultBootLaunchDeps(slog.New(slog.NewTextHandler(&sb, nil)))

	done := make(chan struct{})
	deps.spawn("probe-loop", func() { close(done) })

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("spawned loop did not run")
	}
	if out := sb.String(); !strings.Contains(out, "background loop started") || !strings.Contains(out, "probe-loop") {
		t.Fatalf("spawn must log the loop's name instead of discarding it:\n%s", out)
	}
}
