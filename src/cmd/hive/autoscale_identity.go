package main

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/review/autoscale"
)

// Replicas whose OS identity is not provisioned (#21682).
//
// Scanner and reviewer autoscale can be switched on at runtime (#21297,
// #21375). The entrypoint now provisions both lanes at boot whether or not
// autoscale is on, and Start provisions a missing identity at runtime
// (#21602). If both fail, Start refuses the replica so it never runs unable
// to read its token. The scaler then skips that replica: it logs and audits
// the reason once per replica name and names the replica in the lane's
// status, so /api/status and the admin MCP say a restart is needed.

// auditReplicaIdentityUnprovisioned is the audit action of a skipped replica.
const auditReplicaIdentityUnprovisioned = "replica_identity_unprovisioned"

// replicaIdentityRestartReason is the status reason while a replica is skipped.
const replicaIdentityRestartReason = "replica_identity_unprovisioned: restart the hive container so the entrypoint provisions "

// startReplica starts one replica the lane added. Caller holds r.mu.
func (r *laneAutoscaleRuntime) startReplica(ctx context.Context, agentMgr crux.Runtime, logger *slog.Logger, name string) {
	err := agentMgr.Start(ctx, name)
	if err == nil {
		delete(r.unprovisioned, name)
		return
	}
	lane := r.lane.Label()
	if !crux.IsAgentIdentityUnprovisioned(err) {
		logger.Warn(lane+" autoscale: failed to start replica", "agent", name, "error", err)
		return
	}
	if r.unprovisioned[name] {
		return
	}
	if r.unprovisioned == nil {
		r.unprovisioned = make(map[string]bool)
	}
	r.unprovisioned[name] = true
	logger.Warn(lane+" autoscale: skipping replica, its OS identity is not provisioned; restart the hive container",
		"reason", auditReplicaIdentityUnprovisioned, "agent", name, "error", err)
	agentMgr.RecordAudit(auditReplicaIdentityUnprovisioned, name, crux.Fields(
		"lane", lane,
		"outcome", "skipped",
		"error", err.Error(),
	))
}

// withIdentityReason adds the skipped replicas to an enabled lane's status.
// Caller holds r.mu.
func (r *laneAutoscaleRuntime) withIdentityReason(st autoscale.Status) autoscale.Status {
	if !st.Enabled || len(r.unprovisioned) == 0 {
		return st
	}
	names := make([]string, 0, len(r.unprovisioned))
	for name := range r.unprovisioned {
		names = append(names, name)
	}
	slices.Sort(names)
	st.IdentityUnprovisioned = names
	st.Reason = replicaIdentityRestartReason + strings.Join(names, ", ")
	return st
}
