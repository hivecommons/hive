package agent

import (
	"fmt"
	"os/user"
	"slices"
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
// The caller holds m.mu. Paths that cannot provision an identity themselves
// fail here when it is missing.
func (m *Manager) guardReplicaLaunchLocked(agent *AgentProcess, name string) error {
	return m.guardReplicaLaunchModeLocked(agent, name, false)
}

// guardReplicaStartLocked is Start's guard. A replica whose identity is missing
// but can be provisioned at runtime is let through configured, so
// ensureAgentIdentityForStart (#21602) provisions it outside m.mu and fails
// closed if that does not work.
func (m *Manager) guardReplicaStartLocked(agent *AgentProcess, name string) error {
	return m.guardReplicaLaunchModeLocked(agent, name, true)
}

func (m *Manager) guardReplicaLaunchModeLocked(agent *AgentProcess, name string, deferToProvisioning bool) error {
	if agent.Config.ReplicaIndex <= 1 {
		return nil
	}
	if deferToProvisioning && m.replicaIdentityProvisionableLocked(agent, name) {
		m.configureReplicaLocked(agent, name)
		m.replicaIdentityPending.Delete(name)
		return nil
	}
	if err := m.replicaIdentityReadyLocked(name); err != nil {
		m.replicaIdentityPending.Store(name, struct{}{})
		return err
	}
	m.configureReplicaLocked(agent, name)
	m.replicaIdentityPending.Delete(name)
	return nil
}

func (m *Manager) configureReplicaLocked(agent *AgentProcess, name string) {
	if m.uidMap != nil {
		agent.UID = m.uidMap.LookupByName(name)
		agent.tmuxSocket = "hive-" + name
	}
}

// replicaIdentityProvisionableLocked reports a replica whose OS identity is
// missing but which Start can provision at runtime. It has no side effects.
func (m *Manager) replicaIdentityProvisionableLocked(agent *AgentProcess, name string) bool {
	if m.uidMap == nil || replicaIdentityPresent(m.uidMap.LookupByName(name), name) {
		return false
	}
	// A fresh value, not a copy of *agent: AgentProcess holds a sync.RWMutex.
	// agentIdentityRequired reads only Name and UID.
	probe := &AgentProcess{Name: agent.Name, UID: m.uidMap.LookupByName(name)}
	return m.agentIdentityRequired(probe) &&
		agentIdentityNameRe.MatchString(name) &&
		!slices.Contains(agentIdentityReservedNames, name)
}

// markReplicaIdentityPending records that a replica's runtime identity
// provisioning failed, so ReplicaIdentityLaunchPending stays accurate.
func (m *Manager) markReplicaIdentityPending(name string, agent *AgentProcess) {
	if agent.Config.ReplicaIndex > 1 {
		m.replicaIdentityPending.Store(name, struct{}{})
	}
}

func replicaIdentityPresent(uid int, name string) bool {
	account, err := user.Lookup("hive-" + name)
	return err == nil && uid > 0 && account.Uid == strconv.Itoa(uid)
}

func (m *Manager) replicaIdentityReadyLocked(name string) error {
	if m.uidMap == nil {
		return nil
	}
	uid := m.uidMap.LookupByName(name)
	if replicaIdentityPresent(uid, name) {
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
