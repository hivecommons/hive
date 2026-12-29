package main

import (
	"context"
	"time"

	"github.com/hivecommons/hive/pkg/dashboard"
)

// runAgentStatusLoop refreshes the agent states the dashboard serves, on the
// dashboard.agent_poll_interval_s tick and on agent activity
// (hivecommons/hive#22386), until ctx ends. It is not part of the governor
// loop's select: a cycle blocks that loop for minutes, and what is running
// must not wait for it (hivecommons/hive#27873).
func (b *boot) runAgentStatusLoop(ctx context.Context, tick <-chan time.Time) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick:
			b.broadcastAgentStatus(false)
		case <-b.agentActivityCh:
			b.broadcastAgentStatus(true)
		}
	}
}

// broadcastAgentStatus publishes what the agent manager reports now. immediate
// bypasses the skip after a full status frame.
//
// With the config lock free the rows are built from the live config. A
// governor cycle holds that lock for its whole length, and the live config may
// not be read beside it, so during a cycle the rows are built from the copy
// published for the sweeps and only their runtime fields are used: a setting
// saved while the cycle runs is not in that copy and must not be reverted.
func (b *boot) broadcastAgentStatus(immediate bool) {
	// Read before the lock is taken: an agent launch can hold the manager,
	// and the governor must not wait for the config lock behind it.
	statuses := b.agentMgr.AllStatuses()
	govState := b.gov.GetState()
	if b.cfgReloadMu.TryLock() {
		b.applyPendingReloadLocked()
		payload := dashboard.BuildAgentOnlyStatus(govState, statuses, b.cfg)
		b.unlockCfg()
		if immediate {
			b.dashSrv.BroadcastAgentStatusNow(payload)
			return
		}
		b.dashSrv.BroadcastAgentStatus(payload)
		return
	}
	cfg := b.sweepConfig.Load()
	if cfg == nil {
		return
	}
	b.dashSrv.BroadcastAgentRuntime(dashboard.BuildAgentOnlyStatus(govState, statuses, cfg), immediate)
}

// refreshAgentSnapshot puts the agent manager's current states into the served
// status without a broadcast. Boot calls it, before the governor loop starts.
func (b *boot) refreshAgentSnapshot() {
	if b.gov == nil || b.agentMgr == nil || b.dashSrv == nil {
		return
	}
	b.dashSrv.RefreshAgentSnapshot(dashboard.BuildAgentOnlyStatus(b.gov.GetState(), b.agentMgr.AllStatuses(), b.cfg))
}
