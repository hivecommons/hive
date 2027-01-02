package telemetry

import (
	"fmt"
	"log/slog"
	"strings"
)

// LogLevelEnvVar names the environment knob every crux process's stderr
// logger filters at: the crux binary (cli/loglevel.go, where --log-level
// overrides it), the crux-session host (cmd/crux-session) and the crux-tmux
// server (agent/tmuxcompat). Unset, the level is warn, the behaviour crux
// shipped before the knob existed (hivecommons/crux#258).
const LogLevelEnvVar = "CRUX_LOG_LEVEL"

// ParseLogLevel normalises s (case-insensitive, surrounding space ignored) to
// the slog level a stderr handler filters at. Empty is LevelWarn. It is the
// one parser of LogLevelEnvVar: each binary calls it rather than carrying a
// copy, so the processes cannot read one knob differently (crux#692). It
// lives here because all three already import this package for SlogHandler,
// so none takes on a new dependency to share it.
func ParseLogLevel(s string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "warn":
		return slog.LevelWarn, nil
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("unknown log level %q (want debug, info, warn or error)", s)
	}
}
