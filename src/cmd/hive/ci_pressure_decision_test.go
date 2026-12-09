package main

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

func TestDecideCIPressureLevels(t *testing.T) {
	cfg := config.GovernorConfig{}.CIPressure()
	for _, tc := range []struct {
		name   string
		queued int
		oldest time.Duration
		want   string
	}{
		{"idle", 0, 0, "normal"},
		{"below busy", 4, 9 * time.Minute, "normal"},
		{"busy by count", 5, 0, "busy"},
		{"busy by age", 1, 10 * time.Minute, "busy"},
		{"saturated by count", 20, 0, "saturated"},
		{"saturated by age", 1, 30 * time.Minute, "saturated"},
		{"saturated beats busy", 6, 45 * time.Minute, "saturated"},
	} {
		d := decideCIPressure(cfg, tc.queued, tc.oldest)
		if d.Level != tc.want || d.Defer {
			t.Errorf("%s: level %q defer %v, want %q and no deferral", tc.name, d.Level, d.Defer, tc.want)
		}
	}
	enforce := cfg
	enforce.Mode = "enforce"
	if d := decideCIPressure(enforce, 99, time.Hour); d.Defer {
		t.Error("nothing is deferred in this slice, even in enforce")
	}
}

func TestObserveCIPressureProbeCostAndModes(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	repos := []string{"a", "b", "c"}
	var calls int
	probe := func(context.Context, string, time.Time) (github.CIPressureProbe, error) {
		calls++
		return github.CIPressureProbe{Queued: 6, InProgress: 2, OldestQueued: time.Minute}, nil
	}
	cfg := config.GovernorConfig{}.CIPressure()
	got := observeCIPressure(context.Background(), cfg, repos, probe, time.Now(), logger)
	if calls != len(repos) || len(got) != len(repos) || got["a"].Level != "busy" || got["a"].Queued != 6 {
		t.Fatalf("calls %d, got %+v", calls, got)
	}
	cfg.Mode = "off"
	calls = 0
	if observeCIPressure(context.Background(), cfg, repos, probe, time.Now(), logger) != nil || calls != 0 {
		t.Fatal("mode off must not probe")
	}
	cfg.Mode, cfg.Scope = "observe", "org"
	got = observeCIPressure(context.Background(), cfg, repos, probe, time.Now(), logger)
	if got["b"].Queued != 18 || got["b"].Level != "busy" {
		t.Fatalf("org scope sums queues: %+v", got["b"])
	}
}
