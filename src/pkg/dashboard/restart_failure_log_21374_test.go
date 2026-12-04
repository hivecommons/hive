package dashboard

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

func TestLogRestartFailure_BusyPoolBelowWarn(t *testing.T) {
	cases := []struct {
		name string
		err  error
		warn bool
	}{
		{"busy pool", errors.New("acquire shared CLI session slot: shared session pool is busy: context deadline exceeded"), false},
		{"other", errors.New("tmux exploded"), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			s := &Server{logger: slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))}
			s.logRestartFailure("telemetry", tc.err)
			if got := strings.Contains(buf.String(), "level=WARN"); got != tc.warn {
				t.Errorf("warn logged = %v, want %v: %s", got, tc.warn, buf.String())
			}
		})
	}
}
