package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/review/autoscale"
)

// identityRefusingRuntime adds every replica on each reconcile and refuses
// to start the ones in refuse, the way Start does when a replica's OS
// identity is missing (hivecommons/hive#21682).
type identityRefusingRuntime struct {
	crux.Runtime
	add    []string
	refuse map[string]error
	starts []string
}

func (f *identityRefusingRuntime) ReconcileAgents(map[string]config.AgentConfig) []string {
	return f.add
}

func (f *identityRefusingRuntime) Start(_ context.Context, name string) error {
	f.starts = append(f.starts, name)
	return f.refuse[name]
}

type auditRow struct{ actor, action, detail, agent string }

func identityTestConfig() *config.Config {
	cfg := &config.Config{}
	cfg.Agents = map[string]config.AgentConfig{
		"scanner":   {Role: "scanner", Enabled: true},
		"scanner-2": {Role: "scanner", Enabled: true, ReplicaIndex: 2},
		"scanner-3": {Role: "scanner", Enabled: true, ReplicaIndex: 3},
	}
	return cfg
}

func TestLaneAutoscaleSkipsReplicaWithUnprovisionedIdentity(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := identityTestConfig()
	refusal := fmt.Errorf("agent scanner-2 cannot launch: restart the hive container: %w", crux.ErrAgentIdentityUnprovisioned)
	mgr := &identityRefusingRuntime{
		add:    []string{"scanner-2", "scanner-3"},
		refuse: map[string]error{"scanner-2": refusal},
	}
	var rows []auditRow
	r := &scannerAutoscaleRuntime{lane: autoscale.Lane{Name: "scanner"}}
	r.audit = func(actor, action, detail, agent string) {
		rows = append(rows, auditRow{actor, action, detail, agent})
	}
	active := 3
	// Two cycles: the refused replica is audited once, not once per cycle.
	r.reconcile(context.Background(), cfg, mgr, nil, logger, &active)
	r.reconcile(context.Background(), cfg, mgr, nil, logger, &active)

	if len(rows) != 1 {
		t.Fatalf("audit rows = %+v, want exactly one", rows)
	}
	if rows[0].action != "replica_identity_unprovisioned" || rows[0].agent != "scanner-2" {
		t.Fatalf("audit row = %+v, want replica_identity_unprovisioned for scanner-2", rows[0])
	}
	if want := "agent=scanner-2 "; !strings.HasPrefix(rows[0].detail, want) {
		t.Fatalf("audit detail = %q, want it to start with %q", rows[0].detail, want)
	}

	st := r.withIdentityStatus(autoscale.Status{Enabled: true}, cfg)
	if !reflect.DeepEqual(st.Unprovisioned, []string{"scanner-2"}) {
		t.Fatalf("status unprovisioned = %v, want [scanner-2]", st.Unprovisioned)
	}
	if st.RestartReason == "" {
		t.Fatal("status carries no restart reason for an unprovisioned replica")
	}

	// A later successful start (after a restart provisioned it) clears it.
	mgr.refuse = nil
	r.reconcile(context.Background(), cfg, mgr, nil, logger, &active)
	if st := r.withIdentityStatus(autoscale.Status{Enabled: true}, cfg); len(st.Unprovisioned) != 0 || st.RestartReason != "" {
		t.Fatalf("status after a successful start = %+v, want no unprovisioned replicas", st)
	}
}

func TestLaneAutoscaleStatusCarriesUnprovisionedReplicas(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := identityTestConfig()
	r := &scannerAutoscaleRuntime{lane: autoscale.Lane{Name: "scanner"}}
	r.noteReplicaStart("scanner", "scanner-3", crux.ErrAgentIdentityUnprovisioned, logger)
	// A replica no longer configured (retired) drops out of the status.
	r.noteReplicaStart("scanner", "scanner-9", crux.ErrAgentIdentityUnprovisioned, logger)
	active := 0
	obs := autoscale.Observation{
		Now:                 time.Now(),
		Reviewers:           []autoscale.Reviewer{{Name: "scanner", Index: 1}},
		ProviderHeadroomPct: -1,
	}
	r.apply(context.Background(), cfg, scannerTestBand(3), "scanner", true, obs, &active,
		func(int) error { return nil }, nil, nil, logger)
	st := r.Status()
	if !reflect.DeepEqual(st.Unprovisioned, []string{"scanner-3"}) || st.RestartReason == "" {
		t.Fatalf("status = %+v, want scanner-3 unprovisioned with a restart reason", st)
	}
}

func TestReplicaIdentityUnprovisionedMatchesSentinelAndText(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"other start failure", errors.New("tmux: no server"), false},
		{"wrapped sentinel", fmt.Errorf("start: %w", crux.ErrAgentIdentityUnprovisioned), true},
		{"sidecar text only", errors.New("crux serve: agent x: " + crux.ErrAgentIdentityUnprovisioned.Error()), true},
	} {
		if got := replicaIdentityUnprovisioned(tc.err); got != tc.want {
			t.Errorf("%s: replicaIdentityUnprovisioned = %v, want %v", tc.name, got, tc.want)
		}
	}
}
