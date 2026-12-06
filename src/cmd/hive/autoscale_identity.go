package main

import (
	"errors"
	"log/slog"
	"sort"
	"strings"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/review/autoscale"
)

// Replica identity gate for the lane autoscalers (hivecommons/hive#21682).
//
// The entrypoint provisions each autoscale replica's hive-<name> user, private
// group and dev:hive-<name> 0640 token cache at container start. Start checks
// that identity before launch and provisions it at runtime when it can
// (#21602); when it cannot, Start refuses with
// crux.ErrAgentIdentityUnprovisioned rather than launch a replica whose every
// gh call would fail with token_cache_unavailable. The lane runtime turns that
// refusal into one audit row per replica name and a restart hint in Status.

// auditReplicaIdentityUnprovisioned is the audit action for a replica the
// autoscaler did not launch because its OS identity is missing.
const auditReplicaIdentityUnprovisioned = "replica_identity_unprovisioned"

// replicaIdentityRestartReason is the operator-facing hint in Status.
const replicaIdentityRestartReason = "restart the hive container to provision the OS identity of the listed replicas; they were not launched"

// laneAuditFunc matches dashboard.Server.AuditLog.
type laneAuditFunc func(actor, action, detail, agent string)

// replicaIdentity is the identity-refusal state a lane runtime embeds. Its
// fields are guarded by the embedding runtime's mu.
type replicaIdentity struct {
	// audit records lane events in the dashboard audit trail; nil in tests
	// and before the dashboard exists.
	audit laneAuditFunc
	// unprovisioned holds replicas whose launch was refused for a missing OS
	// identity (#21682), so each is audited once and shown in Status.
	unprovisioned map[string]bool
}

// setAudit wires the dashboard audit trail. Called with the runtime's mu held.
func (r *replicaIdentity) setAudit(dashSrv *dashboard.Server) {
	if dashSrv != nil {
		r.audit = dashSrv.AuditLog
	} else {
		r.audit = nil
	}
}

// withAudit wires the dashboard audit trail for this cycle and returns r so
// the eval loop can chain the Run call.
func (r *reviewerAutoscaleRuntime) withAudit(dashSrv *dashboard.Server) *reviewerAutoscaleRuntime {
	if r == nil {
		return r
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.setAudit(dashSrv)
	return r
}

// withAudit is the scanner lane's counterpart of the reviewer withAudit.
func (r *scannerAutoscaleRuntime) withAudit(dashSrv *dashboard.Server) *scannerAutoscaleRuntime {
	if r == nil {
		return r
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.setAudit(dashSrv)
	return r
}

// replicaIdentityUnprovisioned reports whether a Start error is the identity
// refusal. A sidecar runtime returns only the text, so the message is
// matched too.
func replicaIdentityUnprovisioned(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, crux.ErrAgentIdentityUnprovisioned) ||
		strings.Contains(err.Error(), crux.ErrAgentIdentityUnprovisioned.Error())
}

// noteReplicaStart records the outcome of starting a replica. It returns true
// when the start was refused for a missing OS identity; the replica is then
// skipped, logged and audited once per name, and listed in Status until a
// later start succeeds. Called with r.mu held.
func (r *replicaIdentity) noteReplicaStart(lane, name string, err error, logger *slog.Logger) bool {
	if err == nil {
		delete(r.unprovisioned, name)
		return false
	}
	if !replicaIdentityUnprovisioned(err) {
		return false
	}
	if r.unprovisioned[name] {
		return true
	}
	if r.unprovisioned == nil {
		r.unprovisioned = make(map[string]bool)
	}
	r.unprovisioned[name] = true
	logger.Warn(lane+" autoscale: replica not launched, OS identity unprovisioned; restart the hive container",
		"agent", name, "reason", auditReplicaIdentityUnprovisioned, "error", err)
	if r.audit != nil {
		r.audit("system", auditReplicaIdentityUnprovisioned,
			"agent="+name+" lane="+lane+" "+replicaIdentityRestartReason, name)
	}
	return true
}

// withIdentityStatus adds the replicas still configured whose launch was
// refused for a missing identity, and the restart hint, to st. Called with
// r.mu held.
func (r *replicaIdentity) withIdentityStatus(st autoscale.Status, cfg *config.Config) autoscale.Status {
	var names []string
	for name := range r.unprovisioned {
		if cfg == nil {
			names = append(names, name)
			continue
		}
		if _, ok := cfg.Agents[name]; ok {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return st
	}
	sort.Strings(names)
	st.Unprovisioned = names
	st.RestartReason = replicaIdentityRestartReason
	return st
}
