package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// The stale gate-proposal sweep (#24267) is default-off: without
// decisions.gate_proposal.stale_after set it must not touch GitHub at all,
// and with it set it rides the hard-suppress reconcile cadence like the
// park re-check.
func TestRunGateProposalStaleSweepDefaultOff(t *testing.T) {
	var listings atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/org/repo/issues" {
			listings.Add(1)
		}
		w.WriteHeader(http.StatusTeapot)
	}))
	defer srv.Close()
	c := github.NewClientForTest(srv.URL, "org", []string{"org/repo"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	gate := &hardSuppressReconcileGate{now: time.Now}

	runGateProposalStaleSweepWith(context.Background(), &config.Config{}, c, logger, gate)
	runGateProposalStaleSweepWith(context.Background(), nil, c, logger, gate)
	runGateProposalStaleSweepWith(context.Background(), &config.Config{}, nil, logger, gate)
	if listings.Load() != 0 {
		t.Fatalf("default-off sweep listed issues %d times", listings.Load())
	}

	// An unparsable or non-positive value keeps it off too.
	for _, raw := range []string{"", "0", "-1h", "bogus"} {
		cfg := &config.Config{}
		cfg.Decisions.GateProposal.StaleAfter = raw
		runGateProposalStaleSweepWith(context.Background(), cfg, c, logger, gate)
	}
	if listings.Load() != 0 {
		t.Fatalf("non-positive stale_after listed issues %d times", listings.Load())
	}

	// A positive value runs the pass; the throttle then holds it back.
	cfg := &config.Config{}
	cfg.Decisions.GateProposal.StaleAfter = "168h"
	runGateProposalStaleSweepWith(context.Background(), cfg, c, logger, gate)
	if got := listings.Load(); got != 1 {
		t.Fatalf("enabled sweep listed issues %d times, want 1", got)
	}
	runGateProposalStaleSweepWith(context.Background(), cfg, c, logger, gate)
	if got := listings.Load(); got != 1 {
		t.Fatalf("throttled sweep listed issues again: %d", got)
	}
}
