package github

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	queueGateRulesQueueBuild     = `[{"type":"merge_queue","ruleset_id":2,"parameters":{"check_response_timeout_minutes":60,"grouping_strategy":"ALLGREEN","max_entries_to_build":5,"max_entries_to_merge":5,"merge_method":"SQUASH","min_entries_to_merge":1,"min_entries_to_merge_wait_minutes":5}},{"type":"required_status_checks","ruleset_id":1,"parameters":{"strict_required_status_checks_policy":false,"required_status_checks":[{"context":"build"}]}}]`
	queueGateRulesQueueBuildLint = `[{"type":"merge_queue","ruleset_id":2,"parameters":{"check_response_timeout_minutes":60,"grouping_strategy":"ALLGREEN","max_entries_to_build":5,"max_entries_to_merge":5,"merge_method":"SQUASH","min_entries_to_merge":1,"min_entries_to_merge_wait_minutes":5}},{"type":"required_status_checks","ruleset_id":1,"parameters":{"strict_required_status_checks_policy":false,"required_status_checks":[{"context":"build"},{"context":"lint"}]}}]`
	queueGateRulesNoQueue        = `[{"type":"required_status_checks","ruleset_id":1,"parameters":{"strict_required_status_checks_policy":true,"required_status_checks":[{"context":"build"}]}}]`
	queueGateMergeGroupRuns      = `{"total_count":2,"workflow_runs":[{"head_branch":"gh-readonly-queue/other/pr-9-aaa","head_sha":"0000000000000000000000000000000000000009","created_at":"2026-12-09T10:00:00Z"},{"head_branch":"gh-readonly-queue/main/pr-1-bbb","head_sha":"1111111111111111111111111111111111111111","created_at":"2026-12-09T09:00:00Z"}]}`
	queueGateMergeGroupChecks    = `{"total_count":1,"check_runs":[{"name":"build","started_at":"2026-12-09T09:00:00Z","completed_at":"2026-12-09T09:12:00Z"}]}`
)

// queueGateServer serves the reads readQueueGate makes for o/r#main and
// counts the branch-rules reads.
func queueGateServer(t *testing.T, rules string) (*Client, *int32) {
	t.Helper()
	var rulesReads int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/o/r/branches/main/protection/required_status_checks":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(classicNotProtected))
		case "/repos/o/r/rules/branches/main":
			atomic.AddInt32(&rulesReads, 1)
			_, _ = w.Write([]byte(rules))
		case "/repos/o/r/actions/runs":
			if r.URL.Query().Get("event") != "merge_group" {
				t.Errorf("runs read without event=merge_group: %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(queueGateMergeGroupRuns))
		case "/repos/o/r/commits/1111111111111111111111111111111111111111/check-runs":
			_, _ = w.Write([]byte(queueGateMergeGroupChecks))
		case "/repos/o/r/commits/1111111111111111111111111111111111111111/status":
			_, _ = w.Write([]byte(`{"state":"success","statuses":[]}`))
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(api.Close)
	return NewClientForTest(api.URL, "o", []string{"r"}, slog.New(slog.NewTextHandler(io.Discard, nil))), &rulesReads
}

// The probe finds the queue rule from the branch rules alone, with no
// refused merge, and caches the answer per base.
func TestQueueGateProbeGatedFromRulesAndCached(t *testing.T) {
	c, reads := queueGateServer(t, queueGateRulesQueueBuild)
	g, err := c.QueueGate(context.Background(), "o/r", "main")
	if err != nil {
		t.Fatalf("QueueGate: %v", err)
	}
	if !g.QueueRule || !g.MergeGroupChecks || !g.Gated || g.RunnerMinutes != 12 {
		t.Fatalf("gate = %+v, want gated with 12 runner minutes", g)
	}
	if _, err := c.QueueGate(context.Background(), "O/R", "main"); err != nil {
		t.Fatalf("QueueGate (cached): %v", err)
	}
	if got := atomic.LoadInt32(reads); got != 1 {
		t.Fatalf("branch rules read %d times, want 1 (cached per base)", got)
	}
}

func TestQueueGateProbeUngatedWithoutQueueRule(t *testing.T) {
	c, _ := queueGateServer(t, queueGateRulesNoQueue)
	g, err := c.QueueGate(context.Background(), "o/r", "main")
	if err != nil {
		t.Fatalf("QueueGate: %v", err)
	}
	if g.QueueRule || g.Gated {
		t.Fatalf("gate = %+v, want ungated", g)
	}
}

// A required check that does not run on merge_group means fresh heads are
// still needed: the base is not gated.
func TestQueueGateProbeMissingMergeGroupCheck(t *testing.T) {
	c, _ := queueGateServer(t, queueGateRulesQueueBuildLint)
	g, err := c.QueueGate(context.Background(), "o/r", "main")
	if err != nil {
		t.Fatalf("QueueGate: %v", err)
	}
	if !g.QueueRule || g.Gated || g.MergeGroupChecks || !reflect.DeepEqual(g.MissingOnMergeGroup, []string{"lint"}) {
		t.Fatalf("gate = %+v, want queue rule, not gated, lint missing", g)
	}
}

func TestEvaluateQueueGate(t *testing.T) {
	req := map[string]bool{"build": true}
	for name, tc := range map[string]struct {
		queue, known, observed bool
		required, seen         map[string]bool
		want                   bool
	}{
		"gated":               {true, true, true, req, map[string]bool{"build": true, "extra": true}, true},
		"no queue rule":       {false, true, true, req, req, false},
		"required unknown":    {true, false, true, req, req, false},
		"no required checks":  {true, true, true, map[string]bool{}, req, false},
		"no merge group seen": {true, true, false, req, nil, false},
		"missing on mergegrp": {true, true, true, map[string]bool{"build": true, "e2e": true}, req, false},
		"observed but empty":  {true, true, true, req, map[string]bool{}, false},
	} {
		t.Run(name, func(t *testing.T) {
			g := evaluateQueueGate("o/r", "main", tc.queue, tc.required, tc.known, tc.seen, tc.observed)
			if g.Gated != tc.want || g.Reason == "" {
				t.Fatalf("gate = %+v, want gated=%v with a reason", g, tc.want)
			}
		})
	}
}

// fakeQueueGateProbe returns a probe whose reader answers gated and counts
// reads, on a clock the test moves.
func fakeQueueGateProbe(mode string, gated bool) (*QueueGateProbe, *int, *time.Time) {
	reads := 0
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	p := &QueueGateProbe{
		now: func() time.Time { return now },
		log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		read: func(_ context.Context, repo, base string) (QueueGate, error) {
			reads++
			return QueueGate{QueueRule: true, MergeGroupChecks: gated, Gated: gated, RunnerMinutes: 7, Reason: "fake"}, nil
		},
	}
	p.configure(mode, 10*time.Minute)
	return p, &reads, &now
}

func TestQueueGateProbeCacheExpiry(t *testing.T) {
	p, reads, now := fakeQueueGateProbe(QueueAwareBaseSyncShadow, true)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if _, err := p.Probe(ctx, "o/r", "main"); err != nil {
			t.Fatal(err)
		}
	}
	if *reads != 1 {
		t.Fatalf("reads = %d within TTL, want 1", *reads)
	}
	if _, err := p.Probe(ctx, "o/r", "v6"); err != nil {
		t.Fatal(err)
	}
	if *reads != 2 {
		t.Fatalf("reads = %d, want a separate entry per base", *reads)
	}
	*now = now.Add(10 * time.Minute)
	if _, err := p.Probe(ctx, "o/r", "main"); err != nil {
		t.Fatal(err)
	}
	if *reads != 3 {
		t.Fatalf("reads = %d after TTL, want the expired entry re-read", *reads)
	}
}

// A failed read is not cached, so the next call asks again.
func TestQueueGateProbeErrorNotCached(t *testing.T) {
	reads := 0
	p := &QueueGateProbe{read: func(context.Context, string, string) (QueueGate, error) {
		reads++
		return QueueGate{}, errors.New("boom")
	}}
	for i := 0; i < 2; i++ {
		if g, err := p.Probe(context.Background(), "o/r", "main"); err == nil || g.Gated {
			t.Fatalf("Probe = %+v, %v; want an ungated error", g, err)
		}
	}
	if reads != 2 {
		t.Fatalf("reads = %d, want 2", reads)
	}
}

func TestShouldSkipBaseSyncModes(t *testing.T) {
	behind := BaseSyncCandidate{Repo: "o/r", Base: "main", Number: 1, MergeState: "BEHIND"}
	ctx := context.Background()

	off, offReads, _ := fakeQueueGateProbe(QueueAwareBaseSyncOff, true)
	if d := off.Decide(ctx, behind); d.Skip || d.WouldSkip || *offReads != 0 {
		t.Fatalf("off: %+v reads=%d, want no probe and no skip", d, *offReads)
	}

	shadow, _, _ := fakeQueueGateProbe("", true)
	d := shadow.Decide(ctx, behind)
	if d.Mode != QueueAwareBaseSyncShadow || d.Skip || !d.WouldSkip {
		t.Fatalf("shadow: %+v, want would-skip without skip", d)
	}
	if s := shadow.Stats(); s.WouldSkip != 1 || s.Skipped != 0 || s.RunnerMinutes != 7 {
		t.Fatalf("shadow stats = %+v", s)
	}

	enforce, _, _ := fakeQueueGateProbe(QueueAwareBaseSyncEnforce, true)
	if d := enforce.Decide(ctx, behind); !d.Skip || !d.WouldSkip {
		t.Fatalf("enforce: %+v, want skip", d)
	}
	if s := enforce.Stats(); s.Skipped != 1 || s.WouldSkip != 0 {
		t.Fatalf("enforce stats = %+v", s)
	}

	ungated, _, _ := fakeQueueGateProbe(QueueAwareBaseSyncEnforce, false)
	if d := ungated.Decide(ctx, behind); d.Skip || d.WouldSkip {
		t.Fatalf("ungated enforce: %+v, want no skip", d)
	}
}

func TestShouldSkipBaseSyncPRConditions(t *testing.T) {
	ctx := context.Background()
	for name, pr := range map[string]BaseSyncCandidate{
		"dirty":                 {Repo: "o/r", Base: "main", MergeState: "DIRTY"},
		"clean":                 {Repo: "o/r", Base: "main", MergeState: "clean"},
		"base-caused failure":   {Repo: "o/r", Base: "main", MergeState: "behind", BaseCausedFailure: true},
		"required check absent": {Repo: "o/r", Base: "main", MergeState: "behind", MissingRequiredChecks: []string{"build"}},
	} {
		t.Run(name, func(t *testing.T) {
			p, reads, _ := fakeQueueGateProbe(QueueAwareBaseSyncEnforce, true)
			d := p.Decide(ctx, pr)
			if d.Skip || d.WouldSkip || *reads != 0 || d.Reason == "" {
				t.Fatalf("%+v reads=%d, want no skip, no probe and a reason", d, *reads)
			}
		})
	}
	p, _, _ := fakeQueueGateProbe(QueueAwareBaseSyncEnforce, true)
	if d := p.Decide(ctx, BaseSyncCandidate{Repo: "o/r", Base: "main", MergeState: "behind"}); !d.Skip || !strings.Contains(d.Reason, "skipped") {
		t.Fatalf("lower-case behind: %+v, want skip", d)
	}
}
