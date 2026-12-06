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

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/cruxtest"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/review/autoscale"
)

// #21682: a replica whose OS identity is not provisioned is not launched; the
// scaler audits it once per replica name and the lane status says why.
func TestAutoscaleSkipsReplicaWithUnprovisionedIdentity(t *testing.T) {
	for _, tc := range []struct {
		name     string
		startErr error
		skipped  bool
	}{
		{"wrapped sentinel", fmt.Errorf("agent scanner-2 cannot launch: %w", crux.ErrAgentIdentityUnprovisioned), true},
		{"sidecar message", errors.New("agent scanner-2 cannot launch: " + crux.ErrAgentIdentityUnprovisioned.Error()), true},
		{"other start failure", errors.New("tmux: no server"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			cfg := &config.Config{}
			cfg.Agents = map[string]config.AgentConfig{
				"scanner":   {Role: "scanner", Enabled: true},
				"scanner-2": {Role: "scanner", Enabled: true, ReplicaIndex: 2},
			}
			rec := cruxtest.NewRecorder()
			rec.Procs["scanner-2"] = &crux.Process{Name: "scanner-2"}
			rec.Reconciled = []string{"scanner-2"}
			rec.Err = tc.startErr
			r := &laneAutoscaleRuntime{lane: scannerLane, status: autoscale.Status{Enabled: true}}
			active := 2
			for range 2 {
				r.reconcile(context.Background(), cfg, rec, nil, logger, &active)
			}

			if rec.Procs["scanner-2"].State == crux.StateRunning {
				t.Fatal("scanner-2 is running, want it not launched")
			}
			audits := 0
			for _, c := range rec.Calls() {
				if c.Method == "RecordAudit" && len(c.Args) > 1 && c.Args[0] == auditReplicaIdentityUnprovisioned && c.Args[1] == "scanner-2" {
					audits++
				}
			}
			st := r.Status()
			if !tc.skipped {
				if audits != 0 || st.Reason != "" || len(st.IdentityUnprovisioned) != 0 {
					t.Fatalf("other failure: audits=%d status=%+v, want no identity audit or reason", audits, st)
				}
				return
			}
			if audits != 1 {
				t.Fatalf("%s audit rows = %d, want exactly 1", auditReplicaIdentityUnprovisioned, audits)
			}
			if !reflect.DeepEqual(st.IdentityUnprovisioned, []string{"scanner-2"}) {
				t.Fatalf("status IdentityUnprovisioned = %v, want [scanner-2]", st.IdentityUnprovisioned)
			}
			if !strings.Contains(st.Reason, "restart the hive container") || !strings.Contains(st.Reason, "scanner-2") {
				t.Fatalf("status Reason = %q, want it to name scanner-2 and say to restart", st.Reason)
			}

			// Once the replica starts, the reason clears.
			rec.Err = nil
			r.reconcile(context.Background(), cfg, rec, nil, logger, &active)
			if st := r.Status(); st.Reason != "" || len(st.IdentityUnprovisioned) != 0 {
				t.Fatalf("status after a successful start = %+v, want no identity reason", st)
			}
		})
	}
}
