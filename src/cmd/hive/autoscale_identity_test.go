package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/review/autoscale"
)

type identityGuardRuntime struct {
	crux.Runtime
	missing bool
	pending bool
	started []string
}

func (m *identityGuardRuntime) ReplicaIdentityReady(name string) error {
	if m.missing && strings.HasSuffix(name, "-2") {
		return fmt.Errorf("%s: restart required", name)
	}
	return nil
}

func (m *identityGuardRuntime) ReplicaIdentityLaunchPending(name string) bool { return m.pending }
func (m *identityGuardRuntime) Start(_ context.Context, name string) error {
	m.started = append(m.started, name)
	m.pending = false
	return nil
}

func TestAutoscaleIdentityGuardAndRetry(t *testing.T) {
	for _, lane := range []string{"scanner", "reviewer"} {
		t.Run(lane, func(t *testing.T) {
			r := &laneAutoscaleRuntime{lane: autoscale.Lane{Name: lane}}
			mgr := &identityGuardRuntime{missing: true}
			band := config.ReviewerAutoscaleConfig{Enabled: true, Min: 1, Max: 2, TargetBacklogPerReviewer: 1, ScaleUpCycles: 1}
			obs := autoscale.Observation{Now: time.Now(), Reviewers: []autoscale.Reviewer{{Name: lane, Index: 1}}, WaitingKeys: []string{"one", "two"}, ProviderHeadroomPct: -1}
			active := 1
			changed := false
			setActive := func(int) error { changed = true; return nil }
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			r.apply(context.Background(), &config.Config{}, band, lane, true, obs, &active, setActive, mgr, nil, logger)
			st := r.Status()
			if changed || !st.RestartRequired || !strings.Contains(st.RestartReason, lane+"-2") || st.LastDecision == nil || st.LastDecision.Action != autoscale.ActionBlocked {
				t.Fatalf("changed=%v status=%+v", changed, st)
			}
			mgr.missing = false
			mgr.pending = true
			obs.Reviewers = append(obs.Reviewers, autoscale.Reviewer{Name: lane + "-2", Index: 2})
			obs.WaitingKeys = nil
			r.apply(context.Background(), &config.Config{}, band, lane, true, obs, &active, setActive, mgr, nil, logger)
			if len(mgr.started) != 1 || mgr.started[0] != lane+"-2" || r.Status().RestartRequired {
				t.Fatalf("started=%v status=%+v", mgr.started, r.Status())
			}
		})
	}
}
