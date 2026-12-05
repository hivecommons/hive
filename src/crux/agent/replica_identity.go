package agent

import (
	"fmt"
	"os/user"
	"strconv"
)

// ReplicaIdentityReady checks the identity the per-UID launcher will use.
// A shared-UID deployment has no per-agent OS accounts to provision.
func (m *Manager) ReplicaIdentityReady(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.replicaIdentityReadyLocked(name)
}

// ReplicaIdentityLaunchPending reports a launch withheld by the identity guard.
func (m *Manager) ReplicaIdentityLaunchPending(name string) bool {
	_, ok := m.replicaIdentityPending.Load(name)
	return ok
}

// guardReplicaLaunchLocked validates and configures a replica before launch.
// The caller holds m.mu.
func (m *Manager) guardReplicaLaunchLocked(agent *AgentProcess, name string) error {
	if agent.Config.ReplicaIndex <= 1 {
		return nil
	}
	if err := m.replicaIdentityReadyLocked(name); err != nil {
		m.replicaIdentityPending.Store(name, struct{}{})
		return err
	}
	if m.uidMap != nil {
		agent.UID = m.uidMap.LookupByName(name)
		agent.tmuxSocket = "hive-" + name
	}
	m.replicaIdentityPending.Delete(name)
	return nil
}

func (m *Manager) replicaIdentityReadyLocked(name string) error {
	if m.uidMap == nil {
		return nil
	}
	uid := m.uidMap.LookupByName(name)
	account, err := user.Lookup("hive-" + name)
	if err == nil && uid > 0 && account.Uid == strconv.Itoa(uid) {
		return nil
	}
	reason := fmt.Sprintf("replica %s has no provisioned matching OS identity; restart the hive to provision it", name)
	if _, loaded := m.replicaIdentityWarned.LoadOrStore(name, struct{}{}); !loaded {
		m.logger.Warn(reason, "agent", name, "uid", uid)
	}
	m.replicaIdentityEvents.Store(name, reason)
	m.auditReplicaIdentity(name, reason)
	return fmt.Errorf("%s", reason)
}

func (m *Manager) auditReplicaIdentity(name, reason string) {
	if sink := m.auditSink.Load(); sink != nil && *sink != nil {
		if _, loaded := m.replicaIdentityAudited.LoadOrStore(name, struct{}{}); !loaded {
			m.audit(AuditAgentStartFailed, name, auditFields("outcome", "failure", "stage", "replica_identity", "error", reason))
		}
	}
}
