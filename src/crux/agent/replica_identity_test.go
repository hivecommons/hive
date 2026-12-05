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
