package agent

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/config"
)

func TestReplicaIdentityBlocksLaunchAndAuditsOnce(t *testing.T) {
	for _, name := range []string{"scanner-21682-missing-2", "reviewer-21682-missing-2"} {
		t.Run(name, func(t *testing.T) {
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			m := &Manager{logger: logger, uidMap: NewUIDMap(), agents: map[string]*AgentProcess{
				name: {Name: name, Config: config.AgentConfig{ReplicaIndex: 2}},
			}}
			sink := &fakeAuditSink{}
			m.SetAuditSink(sink)
			for range 2 {
				err := m.Start(context.Background(), name)
				if err == nil || !strings.Contains(err.Error(), "restart the hive") {
					t.Fatalf("Start = %v, want restart reason", err)
				}
			}
			if !m.ReplicaIdentityLaunchPending(name) || sink.count() != 1 {
				t.Fatalf("pending = %v, audit count = %d", m.ReplicaIdentityLaunchPending(name), sink.count())
			}
			if e := sink.find(AuditAgentStartFailed); e == nil || e.Agent != name || e.Fields["stage"] != "replica_identity" {
				t.Fatalf("audit = %+v", e)
			}
		})
	}
}

func TestReplicaIdentityBlocksRelaunch(t *testing.T) {
	tests := []struct {
		name string
		run  func(*Manager, string) error
	}{
		{"restart", func(m *Manager, name string) error { return m.Restart(context.Background(), name) }},
		{"bootstrap", func(m *Manager, name string) error {
			return m.RestartWithBootstrap(context.Background(), name, "prompt")
		}},
		{"missing session", func(m *Manager, name string) error {
			_, err := m.RestartMissingSessionWithReason(context.Background(), name, "test")
			return err
		}},
		{"resume", func(m *Manager, name string) error { return m.Resume(context.Background(), name, "test", "test") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			name := "scanner-21682-missing-2"
			agent := &AgentProcess{Name: name, Config: config.AgentConfig{ReplicaIndex: 2}, State: StatePaused, Paused: true}
			m := &Manager{logger: slog.New(slog.NewTextHandler(io.Discard, nil)), uidMap: NewUIDMap(), agents: map[string]*AgentProcess{name: agent}}
			if err := m.Start(context.Background(), name); err == nil {
				t.Fatal("Start accepted a missing identity")
			}
			if err := tt.run(m, name); err == nil || !strings.Contains(err.Error(), "restart the hive") {
				t.Fatalf("relaunch = %v, want restart reason", err)
			}
			if !m.ReplicaIdentityLaunchPending(name) || agent.State != StatePaused || !agent.Paused {
				t.Fatalf("blocked relaunch changed agent state: pending=%v state=%v paused=%v", m.ReplicaIdentityLaunchPending(name), agent.State, agent.Paused)
			}
		})
	}
}

func TestReplicaIdentityAllowsSharedUID(t *testing.T) {
	m := &Manager{}
	if err := m.ReplicaIdentityReady("scanner-2"); err != nil {
		t.Fatalf("shared UID should not require an OS account: %v", err)
	}
}

func TestReplicaIdentityAuditAfterSinkInstalled(t *testing.T) {
	m := &Manager{logger: slog.New(slog.NewTextHandler(io.Discard, nil)), uidMap: NewUIDMap()}
	name := "scanner-21682-missing-2"
	if err := m.ReplicaIdentityReady(name); err == nil {
		t.Fatal("missing identity was accepted")
	}
	sink := &fakeAuditSink{}
	m.SetAuditSink(sink)
	m.ReplicaIdentityReady(name)
	if sink.count() != 1 {
		t.Fatalf("audit count = %d, want one", sink.count())
	}
}

// #21602 provisions a missing identity inside Start, so Start's guard must not
// refuse a provisionable replica with "restart the hive" first. Paths that do
// not provision still fail closed.
func TestReplicaStartGuardDefersToRuntimeProvisioning(t *testing.T) {
	f := &identityFakes{}
	installIdentityFakes(t, f)
	name := "final-review-2"
	m, agent := identityTestManager(t, name, true)
	agent.Config.ReplicaIndex = 2
	agent.UID = 0

	if err := m.guardReplicaLaunchLocked(agent, name); err == nil || !strings.Contains(err.Error(), "restart the hive") {
		t.Fatalf("non-provisioning guard = %v, want restart reason", err)
	}
	if err := m.guardReplicaStartLocked(agent, name); err != nil {
		t.Fatalf("Start guard = %v, want deferral to runtime provisioning", err)
	}
	if agent.UID <= 0 || m.ReplicaIdentityLaunchPending(name) {
		t.Fatalf("uid = %d pending = %v", agent.UID, m.ReplicaIdentityLaunchPending(name))
	}
	if err := m.ensureAgentIdentityForStart(context.Background(), name, agent); err != nil || len(f.runs) != 1 {
		t.Fatalf("provisioning err = %v runs = %d", err, len(f.runs))
	}
}
