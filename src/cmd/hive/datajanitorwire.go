package main

import (
	"context"
	"path/filepath"
	"sort"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/sandbox"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/datajanitor"
	"github.com/hivecommons/hive/pkg/hub/spoke"
	"github.com/hivecommons/hive/pkg/sessionprune"
)

// wireDataJanitor starts the /data janitor (hivecommons/hive#20927). It also
// runs the older session-state and agent-home prunes on the janitor's
// schedule.
//
// Those prunes used to have their own loop, which closed its stop channel as
// soon as the wiring function returned: the startup pass ran and the
// periodic passes never did. Running them from the janitor loop, which stops
// on b.ctx, fixes that.
//
// start launches the loop; nil wires the janitor for /api/status without
// starting it (tests never sweep the machine's real /data).
func (b *boot) wireDataJanitor(start func(ctx context.Context, j *datajanitor.Janitor)) {
	s := datajanitor.FromConfig(b.cfg.Data, datajanitor.DefaultDataRoot, datajanitor.Getenv)
	// The shared sandbox venv cache is configured under agent_sandbox (the
	// executor owns it); the janitor only needs to know where it is and how
	// big it may get (hivecommons/hive#21499).
	venvEnabled, venvDir, venvMaxEntries, venvMaxBytes := b.cfg.AgentSandbox.SandboxVenvCache()
	if venvEnabled {
		s.VenvCacheDir = sandbox.VenvCacheRoot(venvDir, filepath.Join(datajanitor.DefaultDataRoot, "agents"))
		s.VenvCacheMaxEntries = venvMaxEntries
		s.VenvCacheMaxBytes = venvMaxBytes
	} else {
		s.VenvCacheDir = ""
		s.VenvCacheMaxEntries = 0
		s.VenvCacheMaxBytes = 0
	}
	// Never prune governor log backups sooner than the governor's own
	// max_age_days keeps them; the logs rule shares its directory.
	if govDays := datajanitor.Days(b.cfg.Governor.Logging.MaxAgeDays); s.LogRetention > 0 && govDays > s.LogRetention {
		s.LogRetention = govDays
	}
	j := datajanitor.New(s, b.logger,
		datajanitor.WithRemover(dashboard.RemoveTree),
		datajanitor.WithAgents(b.agentNamesForJanitor),
		datajanitor.WithAgentBusy(b.agentBusyForJanitor),
		datajanitor.WithExtra(func(context.Context) { b.runSessionPrunes() }),
	)
	b.dataJanitor = j
	if b.dashSrv != nil {
		b.dashSrv.SetDataJanitor(j)
	}
	if start == nil {
		return
	}
	if !s.Enabled {
		// The session prunes predate the janitor and stay on even when it
		// is off, so turning the janitor off never re-opens that leak.
		b.logger.Info("data janitor disabled; running session prunes on their own schedule")
		spawnBackgroundLoop(b.logger, "session-prune", func() { b.sessionPruneLoop(s.Interval) })
		return
	}
	start(b.ctx, j)
}

// sessionPruneLoop runs the session prunes alone, for a hive with the
// janitor turned off.
func (b *boot) sessionPruneLoop(interval time.Duration) {
	if interval <= 0 {
		interval = datajanitor.DefaultInterval
	}
	b.runSessionPrunes()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-b.ctx.Done():
			return
		case <-t.C:
			b.runSessionPrunes()
		}
	}
}

// runSessionPrunes is one pass of the CLI session-state and agent-home
// prunes, with the retention from data.session_retention_days.
func (b *boot) runSessionPrunes() {
	retentionDays := sessionprune.DefaultRetentionDays
	if b.cfg.Data.SessionRetentionDays != nil {
		retentionDays = *b.cfg.Data.SessionRetentionDays
	}
	dir := b.cfg.Data.CopilotSessionsDir
	// An explicit 0 (or negative) in config disables these prunes.
	if dir == "" || retentionDays <= 0 {
		return
	}
	maxAge := datajanitor.Days(retentionDays)
	homeMaxAge := datajanitor.Days(sessionprune.DefaultHomeRetentionDays)
	runSessionPrune(b.logger, dir, maxAge)
	runAgentSessionTreePrune(b.logger, agentSessionTreesRoot, maxAge)
	runAgentHomePrune(b.logger, agentHomesRoot, homeMaxAge)
	runClaudeTmpPrune(b.logger, claudeTmpRoot, time.Duration(sessionprune.DefaultTmpRetentionHours)*time.Hour)
}

// agentNamesForJanitor returns every configured agent (enabled or not: a
// disabled agent's directories are still its own) and the tombstoned
// removed_agents. The dashboard's agent editors change cfg.Agents in place
// under agentConfigMu, so the snapshot is taken under that lock.
func (b *boot) agentNamesForJanitor() (known, removed []string) {
	if b.cfg == nil {
		return nil, nil
	}
	snap := func() {
		known = make([]string, 0, len(b.cfg.Agents))
		for name := range b.cfg.Agents {
			known = append(known, name)
		}
		removed = append(removed, b.cfg.RemovedAgents...)
	}
	if b.dashSrv != nil {
		b.dashSrv.WithAgentConfigLock(snap)
	} else {
		snap()
	}
	sort.Strings(known)
	sort.Strings(removed)
	return known, removed
}

// agentBusyForJanitor reports whether an agent is live for the
// agent_node_modules rule (hivecommons/hive#22446): its process is running (so
// its tmux session is up) or a kick is in flight. Anything unknown, including
// a nil runtime, answers true, so the janitor keeps a dependency tree it
// cannot prove idle. GetStatusFast avoids the pane capture the status paths
// do.
func (b *boot) agentBusyForJanitor(name string) bool {
	mgr := b.agentMgr
	if mgr == nil {
		return true
	}
	p, err := mgr.GetStatusFast(name)
	if err != nil || p == nil {
		return true
	}
	if p.State == crux.StateRunning || p.TurnInFlight() {
		return true
	}
	if d, ok := mgr.KickDispatchState(name); ok && d.Pending() {
		return true
	}
	return false
}

// dataVolumeForHeartbeat reports /data's size and the janitor's last run to
// the hub. Nil until the janitor has measured the volume once.
func (b *boot) dataVolumeForHeartbeat() *spoke.DataVolumeReport {
	if b.dataJanitor == nil {
		return nil
	}
	return dataVolumeReport(b.dataJanitor.Status())
}

func dataVolumeReport(st datajanitor.Status) *spoke.DataVolumeReport {
	if st.Usage == nil {
		return nil
	}
	relabel := st.Usage.RelabelApplies
	r := &spoke.DataVolumeReport{
		Bytes:         st.Usage.Bytes,
		Files:         st.Usage.Files,
		CapacityBytes: st.Usage.CapacityBytes,
		Percent:       st.Usage.Percent,
		GuardPercent:  st.SizeGuard.ThresholdPercent,
		GuardTripped:  st.SizeGuard.Tripped,
		GuardFiles:    st.SizeGuard.ThresholdFiles,
		GuardReason:   st.SizeGuard.Reason,
		GuardStuck:    st.SizeGuard.Stuck,
		DryRun:        st.DryRun,
		MeasuredAt:    st.Usage.MeasuredAt.UTC().Format(time.RFC3339),
		Source:        st.Usage.Source,
		// Always set, so the hub can tell false from an older spoke.
		RelabelApplies: &relabel,
	}
	if len(st.SizeGuard.TopDirs) > 0 {
		r.GuardTopDirs = make([]spoke.DataVolumeTopDir, len(st.SizeGuard.TopDirs))
		for i, dir := range st.SizeGuard.TopDirs {
			r.GuardTopDirs[i] = spoke.DataVolumeTopDir{
				Path: dir.Path, Files: dir.Files, Rule: dir.Rule, Partial: dir.Partial,
			}
		}
	}
	if st.LastRun != nil {
		r.LastRunFreedBytes = st.LastRun.FreedBytes
		r.LastRunFreedFiles = st.LastRun.FreedFiles
		r.LastRunAt = st.LastRun.FinishedAt.UTC().Format(time.RFC3339)
	}
	return r
}
