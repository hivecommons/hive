package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"gopkg.in/yaml.v3"
)

// Tests for runIssueUnparkSweepIfDue: the eval-cycle gate in front of the
// un-park sweep (hivecommons/hive#9879). The sweep reads comments on parked
// issues, so the contract pinned here is the throttle: at most one pass per
// issueUnparkSweepInterval however often the eval loop calls it, and no calls
// at all without a GitHub client.

type unparkGateServer struct {
	*httptest.Server
	mu       sync.Mutex
	requests int
}

func newUnparkGateServer(t *testing.T) *unparkGateServer {
	t.Helper()
	s := &unparkGateServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.requests++
		s.mu.Unlock()
		_ = json.NewEncoder(w).Encode([]map[string]any{})
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *unparkGateServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests
}

func TestIssueUnparkSweepGate_NoClientNoCalls(t *testing.T) {
	var lastRun time.Time

	runIssueUnparkSweepIfDue(context.Background(), nil, nil, nil, nil, &lastRun, sweepQuietLogger())

	if !lastRun.IsZero() {
		t.Fatal("a sweep that did not run must not consume the throttle clock")
	}
}

func TestIssueUnparkSweepGate_ThrottledToOnePassPerInterval(t *testing.T) {
	srv := newUnparkGateServer(t)
	client := github.NewClientForTest(srv.URL, "o", []string{"o/r"}, sweepQuietLogger())
	var lastRun time.Time

	runIssueUnparkSweepIfDue(context.Background(), client, nil, nil, nil, &lastRun, sweepQuietLogger())
	first := srv.count()
	if first == 0 {
		t.Fatal("first pass made no API calls, want at least the issue listing")
	}
	if lastRun.IsZero() {
		t.Fatal("first pass did not stamp the throttle clock")
	}

	runIssueUnparkSweepIfDue(context.Background(), client, nil, nil, nil, &lastRun, sweepQuietLogger())
	if srv.count() != first {
		t.Fatalf("second pass inside the interval made %d calls, want %d", srv.count(), first)
	}

	lastRun = time.Now().Add(-2 * issueUnparkSweepInterval)
	runIssueUnparkSweepIfDue(context.Background(), client, nil, nil, nil, &lastRun, sweepQuietLogger())
	if srv.count() <= first {
		t.Fatal("a pass after the interval elapsed should have run")
	}
}

func TestIssueUnparkLabelDrivenReflectsConfig(t *testing.T) {
	var cfg config.Config
	raw := []byte(`
project:
  org: projectbluefin
  repos: [common, other]
  repo_policies:
    - repo: common
      label_driven: true
`)
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	fn := issueUnparkLabelDriven(&cfg)
	if fn == nil {
		t.Fatal("LabelDriven func is nil")
	}
	if !fn("common") {
		t.Error("label_driven repo reported as not label-driven")
	}
	if fn("other") {
		t.Error("repo without label_driven reported as label-driven")
	}
	if issueUnparkLabelDriven(nil)("common") {
		t.Error("nil config must leave repos on the default path")
	}
}

// An `issues` label webhook lets the sweep run ahead of its interval
// (hivecommons/hive#11313), but never more often than the webhook floor.
func TestIssueUnparkSweepGate_WebhookDirtyIssueRunsEarly(t *testing.T) {
	srv := newUnparkGateServer(t)
	client := github.NewClientForTest(srv.URL, "o", []string{"o/r"}, sweepQuietLogger())
	t.Cleanup(func() { github.TakeDirtyIssueCount() })

	lastRun := time.Now().Add(-2 * issueUnparkSweepWebhookInterval)
	runIssueUnparkSweepIfDue(context.Background(), client, nil, nil, nil, &lastRun, sweepQuietLogger())
	if srv.count() != 0 {
		t.Fatal("inside the interval with no dirty issue, the sweep must not run")
	}

	if _, err := client.HandleWebhookEvent("issues", []byte(`{"action":"labeled","issue":{"number":4},"repository":{"full_name":"o/r"}}`)); err != nil {
		t.Fatal(err)
	}
	lastRun = time.Now().Add(-2 * issueUnparkSweepWebhookInterval)
	runIssueUnparkSweepIfDue(context.Background(), client, nil, nil, nil, &lastRun, sweepQuietLogger())
	if srv.count() == 0 {
		t.Fatal("a dirty issue should have run the sweep early")
	}

	if _, err := client.HandleWebhookEvent("issues", []byte(`{"action":"labeled","issue":{"number":5},"repository":{"full_name":"o/r"}}`)); err != nil {
		t.Fatal(err)
	}
	before := srv.count()
	runIssueUnparkSweepIfDue(context.Background(), client, nil, nil, nil, &lastRun, sweepQuietLogger())
	if srv.count() != before {
		t.Fatal("the webhook floor must still throttle back-to-back sweeps")
	}
	if github.TakeDirtyIssueCount() != 1 {
		t.Fatal("a throttled dirty mark must survive for the next due pass")
	}
}
