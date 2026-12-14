package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// The org-wide job thresholds (hivecommons/hive#22936) trip the level only
// under scope org, and never while unset.
func TestDecideCIPressureProbe_JobThresholds(t *testing.T) {
	base := config.GovernorConfig{}.CIPressure()
	org := base
	org.Scope = config.CIPressureScopeOrg
	org.RunningJobsBusy, org.RunningJobsSaturated = 50, 60
	org.QueuedJobsBusy, org.QueuedJobsSaturated = 20, 100
	for _, tc := range []struct {
		name string
		cfg  config.CIPressureConfig
		p    github.CIPressureProbe
		want string
	}{
		{"unset thresholds ignore jobs", func() config.CIPressureConfig { c := base; c.Scope = config.CIPressureScopeOrg; return c }(), github.CIPressureProbe{RunningJobs: 61, QueuedJobs: 258}, "normal"},
		{"repo scope ignores jobs", func() config.CIPressureConfig { c := org; c.Scope = config.CIPressureScopeRepo; return c }(), github.CIPressureProbe{RunningJobs: 61, QueuedJobs: 258}, "normal"},
		{"running busy", org, github.CIPressureProbe{RunningJobs: 55}, "busy"},
		{"running saturated", org, github.CIPressureProbe{RunningJobs: 61}, "saturated"},
		{"queued jobs busy", org, github.CIPressureProbe{QueuedJobs: 20}, "busy"},
		{"queued jobs saturated", org, github.CIPressureProbe{QueuedJobs: 258}, "saturated"},
		{"below every threshold", org, github.CIPressureProbe{RunningJobs: 10, QueuedJobs: 3}, "normal"},
	} {
		if d := decideCIPressureProbe(tc.cfg, tc.p); d.Level != tc.want {
			t.Errorf("%s: level %q (%s), want %q", tc.name, d.Level, d.Reason, tc.want)
		}
	}
}

func TestObserveCIPressureWithOrgJobs(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	repos := []string{"a", "b"}
	probe := func(context.Context, string, time.Time) (github.CIPressureProbe, error) {
		return github.CIPressureProbe{Queued: 1}, nil
	}
	orgCalls := 0
	orgJobs := func(context.Context, []string, time.Time) (github.CIPressureOrgJobs, error) {
		orgCalls++
		return github.CIPressureOrgJobs{RunningJobs: 61, QueuedJobs: 258}, nil
	}
	cfg := config.GovernorConfig{CIPressureSetting: config.CIPressureConfig{Scope: config.CIPressureScopeOrg, RunningJobsSaturated: 60}}.CIPressure()
	got := observeCIPressureWithOrgJobs(context.Background(), cfg, repos, probe, orgJobs, time.Now(), logger)
	if orgCalls != 1 {
		t.Fatalf("org jobs read %d times, want once per cycle", orgCalls)
	}
	if got["a"].Level != "saturated" || got["b"].RunningJobs != 61 || got["b"].QueuedJobs != 258 {
		t.Fatalf("org jobs must set every repo's level and counts: %+v", got)
	}

	// No jobs threshold: the org-wide probe is not called at all.
	orgCalls = 0
	plain := config.GovernorConfig{CIPressureSetting: config.CIPressureConfig{Scope: config.CIPressureScopeOrg}}.CIPressure()
	got = observeCIPressureWithOrgJobs(context.Background(), plain, repos, probe, orgJobs, time.Now(), logger)
	if orgCalls != 0 || got["a"].RunningJobs != 0 {
		t.Fatalf("without a jobs threshold the org probe must not run: calls %d, %+v", orgCalls, got["a"])
	}

	// A failed org read leaves the run-based level alone.
	failing := func(context.Context, []string, time.Time) (github.CIPressureOrgJobs, error) {
		return github.CIPressureOrgJobs{}, errors.New("boom")
	}
	got = observeCIPressureWithOrgJobs(context.Background(), cfg, repos, probe, failing, time.Now(), logger)
	if got["a"].Level != "normal" || got["a"].RunningJobs != 0 {
		t.Fatalf("a failed org read must not trip the level: %+v", got["a"])
	}
}
