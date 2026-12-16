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

// The filed-for-help close-release sweep (#24307) is default-off: without
// decisions.filed_for_help.release_on_close set it must not touch GitHub at
// all, and with it set it rides the hard-suppress reconcile cadence like
// the park re-check and the stale gate-proposal sweep.
func TestRunFiledForHelpCloseReleaseSweepDefaultOff(t *testing.T) {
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

	runFiledForHelpCloseReleaseSweepWith(context.Background(), &config.Config{}, c, logger, gate)
	runFiledForHelpCloseReleaseSweepWith(context.Background(), nil, c, logger, gate)
	runFiledForHelpCloseReleaseSweepWith(context.Background(), &config.Config{}, nil, logger, gate)
	if listings.Load() != 0 {
		t.Fatalf("default-off sweep listed issues %d times", listings.Load())
	}

	// A positive value runs the pass; the throttle then holds it back.
	cfg := &config.Config{}
	cfg.Decisions.FiledForHelp.ReleaseOnClose = true
	runFiledForHelpCloseReleaseSweepWith(context.Background(), cfg, c, logger, gate)
	if got := listings.Load(); got != 1 {
		t.Fatalf("enabled sweep listed issues %d times, want 1", got)
	}
	runFiledForHelpCloseReleaseSweepWith(context.Background(), cfg, c, logger, gate)
	if got := listings.Load(); got != 1 {
		t.Fatalf("throttled sweep listed issues again: %d", got)
	}
}
