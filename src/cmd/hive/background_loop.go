package main

import (
	"fmt"
	"log/slog"
	"runtime/debug"
)

// runBackgroundLoop runs fn as a named, panic-attributed background loop
// (hivecommons/hive#26055). It logs the loop's name when it starts, and when
// fn panics it logs an Error carrying the name, the panic value and the stack
// through the daemon's slog pipeline before re-panicking, so the process dies
// — the process-death policy is unchanged — with a structured trace of which
// loop died instead of only the Go runtime's raw stderr dump.
func runBackgroundLoop(logger *slog.Logger, name string, fn func()) {
	logger = orDefaultLogger(logger)
	logger.Info("background loop started", "loop", name)
	defer recoverBackgroundLoop(logger, name)
	fn()
}

// recoverBackgroundLoop is the deferred panic guard behind runBackgroundLoop;
// it can also be deferred directly around a synchronous phase (the governor
// run loop) so a panic there is attributed the same way.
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
