package main

import (
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

type fakeFixLoopStallSink struct {
	alerts map[string]string
	audits []string
}

func (f *fakeFixLoopStallSink) AddSystemAlert(id, _, message string) {
	f.alerts[id] = message
}

func (f *fakeFixLoopStallSink) ClearSystemAlertsExcept(prefix string, keep map[string]struct{}) {
	for id := range f.alerts {
		if _, ok := keep[id]; strings.HasPrefix(id, prefix) && !ok {
			delete(f.alerts, id)
		}
	}
}

func (f *fakeFixLoopStallSink) AuditLog(_, action, detail, _ string) {
	f.audits = append(f.audits, action+" "+detail)
}

// A red hive PR whose head stops moving past decisions.fix_loop.stall_after
// is surfaced (#24842); a new push resets the clock and clears the alert.
func TestFixLoopStallDetector(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	sink := &fakeFixLoopStallSink{alerts: map[string]string{}}
	tracker := &fixLoopStallTracker{heads: map[string]fixLoopHead{}}
	red := github.PullRequest{Repo: "org/repo", Number: 7, AppAuthored: true, CIStatus: "failure", HeadSHA: "aaaaaaaaaa"}
	green := github.PullRequest{Repo: "org/repo", Number: 8, AppAuthored: true, CIStatus: "success", HeadSHA: "bbbbbbbbbb"}
	human := github.PullRequest{Repo: "org/repo", Number: 9, CIStatus: "failure", HeadSHA: "cccccccccc"}
	snap := &github.ActionableResult{PRs: github.PRResult{Items: []github.PullRequest{red, green, human}}}
	t0 := time.Date(2026, 12, 17, 3, 0, 0, 0, time.UTC)
	const id = fixLoopStallAlertPrefix + "org/repo#7"

	// Default off: nothing is raised however long the head sits.
	off := &config.Config{}
	runFixLoopStallDetector(off, snap, sink, tracker, t0, logger)
	runFixLoopStallDetector(off, snap, sink, tracker, t0.Add(24*time.Hour), logger)
	if len(sink.alerts) != 0 || len(sink.audits) != 0 {
		t.Fatalf("default-off detector raised alerts=%v audits=%v", sink.alerts, sink.audits)
	}

	cfg := &config.Config{}
	cfg.Decisions.FixLoop.StallAfter = "2h"
	runFixLoopStallDetector(cfg, snap, sink, tracker, t0, logger)
	runFixLoopStallDetector(cfg, snap, sink, tracker, t0.Add(time.Hour), logger)
	if len(sink.alerts) != 0 {
		t.Fatalf("alert raised inside the window: %v", sink.alerts)
	}

	runFixLoopStallDetector(cfg, snap, sink, tracker, t0.Add(2*time.Hour), logger)
	runFixLoopStallDetector(cfg, snap, sink, tracker, t0.Add(3*time.Hour), logger)
	if len(sink.alerts) != 1 || !strings.Contains(sink.alerts[id], "org/repo#7") {
		t.Fatalf("want one stall alert for org/repo#7, got %v", sink.alerts)
	}
	if len(sink.audits) != 1 || !strings.HasPrefix(sink.audits[0], fixLoopStallAuditAction+" pr=org/repo#7") {
		t.Fatalf("want one audit event per stalled head, got %v", sink.audits)
	}

	// A head push restarts the clock and clears the alert.
	pushed := red
	pushed.HeadSHA = "dddddddddd"
	snap.PRs.Items = []github.PullRequest{pushed, green, human}
	runFixLoopStallDetector(cfg, snap, sink, tracker, t0.Add(4*time.Hour), logger)
	if len(sink.alerts) != 0 {
		t.Fatalf("alert survived a head push: %v", sink.alerts)
	}
}

func TestFixLoopStallCandidateSkipsDeferredReds(t *testing.T) {
	base := github.PullRequest{Repo: "org/repo", Number: 1, HiveAttributed: true, CIStatus: "failure", HeadSHA: "abc"}
	if !fixLoopStallCandidate(base) {
		t.Fatal("red hive PR should be a candidate")
	}
	for name, mut := range map[string]func(*github.PullRequest){
		"running":   func(p *github.PullRequest) { p.CIChecksRunning = true },
		"fork":      func(p *github.PullRequest) { p.FromFork = true },
		"shared":    func(p *github.PullRequest) { p.SharedCIIncident = 3 },
		"external":  func(p *github.PullRequest) { p.ExternalCIDeferred = true },
		"transient": func(p *github.PullRequest) { p.TransientCITriaged = true },
		"pending":   func(p *github.PullRequest) { p.CIStatus = "pending" },
	} {
		pr := base
		mut(&pr)
		if fixLoopStallCandidate(pr) {
			t.Errorf("%s: should not be a candidate", name)
		}
	}
}
