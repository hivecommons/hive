package knowledge

import (
	"fmt"
	"log/slog"
	"runtime/debug"
)

// The knowledge package's background loops (bead synthesizer, promotion
// scheduler) run in the hive daemon's process, so a panic in one of them
// kills the whole daemon. This file mirrors the daemon-side guard from
// hivecommons/hive#26055 (spawnBackgroundLoop in src/cmd/hive) for the loops
// this package starts itself, so they die named instead of unattributed
// (hivecommons/hive#28086).

// spawnBackgroundLoop starts fn as a named, panic-attributed background loop
// on a new goroutine. It logs the loop's name when it starts — synchronously,
// on the spawner's goroutine and before fn can first run, so the start line
// is ordered with the spawner's own logging instead of racing the new
// goroutine's first write to the log sink.
func spawnBackgroundLoop(logger *slog.Logger, name string, fn func()) {
	orDefaultLogger(logger).Info("background loop started", "loop", name)
	go runBackgroundLoop(logger, name, fn)
}

// runBackgroundLoop is the goroutine body spawnBackgroundLoop starts: it runs
// fn under the panic guard that attributes a crash to the loop's name. When
// fn panics it logs an Error carrying the name, the panic value and the stack
// through the daemon's slog pipeline before re-panicking, so the process dies
// — the process-death policy is unchanged — with a structured trace of which
// loop died instead of only the Go runtime's raw stderr dump.
func runBackgroundLoop(logger *slog.Logger, name string, fn func()) {
	defer recoverBackgroundLoop(logger, name)
	fn()
}

// recoverBackgroundLoop is the deferred panic guard behind runBackgroundLoop.
func recoverBackgroundLoop(logger *slog.Logger, name string) {
	r := recover()
	if r == nil {
		return
	}
	orDefaultLogger(logger).Error("background loop panicked; re-panicking so the process-death policy is unchanged",
		"loop", name,
		"panic", fmt.Sprint(r),
		"stack", string(debug.Stack()))
	panic(r)
}

// orDefaultLogger falls back to the process default (which boot sets to the
// daemon's logger) so a nil logger never disables the trace.
func orDefaultLogger(logger *slog.Logger) *slog.Logger {
	if logger == nil {
		return slog.Default()
	}
	return logger
}
