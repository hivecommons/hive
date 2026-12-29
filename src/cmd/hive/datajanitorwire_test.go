package main

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/datajanitor"
)

func TestWireDataJanitorWithoutStartOnlyWiresStatus(t *testing.T) {
	cfg := &config.Config{}
	cfg.Agents = map[string]config.AgentConfig{"scanner": {}, "fixer": {}}
	b, _ := newDepsTestBoot(t, cfg)
	b.dashSrv = dashboard.NewServer(0, b.logger)

	b.wireDataJanitor(nil)

	if b.dataJanitor == nil {
		t.Fatal("janitor not built")
	}
	cfg.RemovedAgents = []string{"guide"}
	known, removed := b.agentNamesForJanitor()
	if !reflect.DeepEqual(known, []string{"fixer", "scanner"}) || !reflect.DeepEqual(removed, []string{"guide"}) {
		t.Fatalf("agent names = %v / %v", known, removed)
	}
	// Never measured yet: the heartbeat reports unknown, not zero.
	if b.dataVolumeForHeartbeat() != nil {
		t.Fatal("unmeasured volume reported to the hub")
	}
}

func TestDataVolumeReportCarriesUsageAndLastRun(t *testing.T) {
	if dataVolumeReport(datajanitor.Status{}) != nil {
		t.Fatal("no usage must mean no report")
	}
	finished := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	st := datajanitor.Status{
		DryRun: true,
		Usage:  &datajanitor.Usage{Bytes: 100, Files: 5, CapacityBytes: 200, Percent: 50, MeasuredAt: finished},
		SizeGuard: datajanitor.GuardStatus{
			ThresholdPercent: 40, Tripped: true, Stuck: true,
			TopDirs: []datajanitor.DirCount{{Path: "/data/cache", Files: 5, Rule: "caches", Partial: true}},
		},
		LastRun: &datajanitor.Report{FreedBytes: 7, FreedFiles: 2, FinishedAt: finished},
	}
	r := dataVolumeReport(st)
	if r == nil || r.Bytes != 100 || r.Files != 5 || r.CapacityBytes != 200 || r.Percent != 50 ||
		r.GuardPercent != 40 || !r.GuardTripped || !r.DryRun || r.LastRunFreedBytes != 7 ||
		r.LastRunFreedFiles != 2 || r.LastRunAt != "2026-12-01T10:00:00Z" || r.MeasuredAt != "2026-12-01T10:00:00Z" {
		t.Fatalf("report = %+v", r)
	}
	if !r.GuardStuck || len(r.GuardTopDirs) != 1 || r.GuardTopDirs[0].Path != "/data/cache" ||
		r.GuardTopDirs[0].Files != 5 || r.GuardTopDirs[0].Rule != "caches" || !r.GuardTopDirs[0].Partial {
		t.Fatalf("guard details = %+v", r)
	}
	// false must be sent explicitly: absent means an older spoke to the hub.
	if r.RelabelApplies == nil || *r.RelabelApplies {
		t.Fatalf("relabel_applies = %v, want explicit false", r.RelabelApplies)
	}
	st.Usage.RelabelApplies = true
	if r = dataVolumeReport(st); r.RelabelApplies == nil || !*r.RelabelApplies {
		t.Fatalf("relabel_applies = %v, want true", r.RelabelApplies)
	}
}

// TestWireDataJanitorDisabledNamesSessionPruneLoop pins that the standalone
// session-prune loop a disabled janitor falls back to spawns through the
// named panic guard (#28086) instead of a bare goroutine. The prunes
// themselves are disabled (no copilot sessions dir), so the loop parks on
// its ticker until b.ctx is cancelled at cleanup.
func TestWireDataJanitorDisabledNamesSessionPruneLoop(t *testing.T) {
	cfg := &config.Config{}
	disabled := false
	cfg.Data.Janitor = &config.DataJanitorConfig{Enabled: &disabled}
	b, log := newDepsTestBoot(t, cfg)

	b.wireDataJanitor(func(context.Context, *datajanitor.Janitor) {
		t.Fatal("start must not run with the janitor disabled")
	})

	if out := log.String(); !strings.Contains(out, "background loop started") || !strings.Contains(out, "session-prune") {
		t.Fatalf("the disabled-janitor session prunes must run under the named panic guard:\n%s", out)
	}
}

func TestRunSessionPrunesHonoursDisable(t *testing.T) {
	cfg := &config.Config{}
	cfg.Data.CopilotSessionsDir = t.TempDir()
	zero := 0
	cfg.Data.SessionRetentionDays = &zero
	b, _ := newDepsTestBoot(t, cfg)
	// Retention 0 disables the prunes; this must return without reaching
	// the fixed /data roots.
	b.runSessionPrunes()
}
