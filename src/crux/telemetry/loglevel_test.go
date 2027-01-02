package telemetry

import (
	"log/slog"
	"strings"
	"testing"
)

// TestParseLogLevel pins the one CRUX_LOG_LEVEL parser the crux binary, the
// crux-session host and the crux-tmux server all call (crux#692).
func TestParseLogLevel(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want slog.Level
	}{
		{"", slog.LevelWarn},
		{"warn", slog.LevelWarn},
		{" warn ", slog.LevelWarn},
		{"WARN", slog.LevelWarn},
		{" info ", slog.LevelInfo},
		{"Info", slog.LevelInfo},
		{"debug", slog.LevelDebug},
		{"error", slog.LevelError},
	} {
		got, err := ParseLogLevel(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("ParseLogLevel(%q) = %v, %v; want %v", tc.in, got, err, tc.want)
		}
	}
	for _, bad := range []string{"verbose", "loud"} {
		if _, err := ParseLogLevel(bad); err == nil || !strings.Contains(err.Error(), "unknown log level") {
			t.Fatalf("%s: err = %v", bad, err)
		}
	}
}
