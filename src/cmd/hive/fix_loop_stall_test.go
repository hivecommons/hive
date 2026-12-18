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
	running := red
	running.CIChecksRunning = true
	snap.PRs.Items[0] = running
	runFixLoopStallDetector(cfg, snap, sink, tracker, t0.Add(time.Hour), logger)
	if len(sink.alerts) != 0 {
		t.Fatalf("alert raised inside the window: %v", sink.alerts)
	}

	snap.PRs.Items[0] = red
	runFixLoopStallDetector(cfg, snap, sink, tracker, t0.Add(2*time.Hour), logger)
	if _, ok := sink.alerts[id]; !ok {
		t.Fatalf("rerun without a push reset the stall clock: %v", sink.alerts)
	}
	runFixLoopStallDetector(cfg, snap, sink, tracker, t0.Add(3*time.Hour), logger)
	if len(sink.alerts) != 1 || !strings.Contains(sink.alerts[id], "org/repo#7") {
		t.Fatalf("want one stall alert for org/repo#7, got %v", sink.alerts)
	}
	if len(sink.audits) != 1 || !strings.HasPrefix(sink.audits[0], fixLoopStallAuditAction+" pr=org/repo#7") {
		t.Fatalf("want one audit event per stalled head, got %v", sink.audits)
	}

	// Running checks clear the alert, but must not write another audit on the same SHA.
	snap.PRs.Items[0] = running
	runFixLoopStallDetector(cfg, snap, sink, tracker, t0.Add(4*time.Hour), logger)
	if len(sink.alerts) != 0 {
		t.Fatalf("alert survived a CI rerun: %v", sink.alerts)
	}
	snap.PRs.Items[0] = red
	runFixLoopStallDetector(cfg, snap, sink, tracker, t0.Add(5*time.Hour), logger)
	if _, ok := sink.alerts[id]; !ok || len(sink.audits) != 1 {
		t.Fatalf("want restored alert with no duplicate audit, got alerts=%v audits=%v", sink.alerts, sink.audits)
	}

	// A head push resets the clock, even if it is first seen with CI pending.
	pushed := running
	pushed.HeadSHA = "dddddddddd"
	snap.PRs.Items[0] = pushed
	runFixLoopStallDetector(cfg, snap, sink, tracker, t0.Add(6*time.Hour), logger)
	pushed.CIChecksRunning = false
	snap.PRs.Items[0] = pushed
	runFixLoopStallDetector(cfg, snap, sink, tracker, t0.Add(7*time.Hour), logger)
	if len(sink.alerts) != 0 || len(sink.audits) != 1 {
		t.Fatalf("new head stalled before its window elapsed: alerts=%v audits=%v", sink.alerts, sink.audits)
	}
	runFixLoopStallDetector(cfg, snap, sink, tracker, t0.Add(8*time.Hour), logger)
	if !strings.Contains(sink.alerts[id], "ddddddd") || len(sink.audits) != 2 {
		t.Fatalf("want a new stall alert and audit at the new head's threshold, got alerts=%v audits=%v", sink.alerts, sink.audits)
	}
}

func TestFixLoopStallCandidateSkipsDeferredReds(t *testing.T) {
	base := github.PullRequest{Repo: "org/repo", Number: 1, HiveAttributed: true, CIStatus: "failure", HeadSHA: "abc"}
	if !fixLoopStallTrackable(base) || !fixLoopStallSettledRed(base) {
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
		if fixLoopStallTrackable(pr) && fixLoopStallSettledRed(pr) {
			t.Errorf("%s: should not be a candidate", name)
		}
	}
}

type stallKicker struct{ kicks []string }

func (k *stallKicker) Kick(agent, _ string) error {
	k.kicks = append(k.kicks, agent)
	return nil
}

// decisions.fix_loop.redispatch kicks the stalled PR's agent once per head,
// and only when opted in (#24842).
func TestFixLoopStallRedispatch(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	red := github.PullRequest{Repo: "org/repo", Number: 7, AppAuthored: true, CIStatus: "failure", HeadSHA: "aaaaaaaaaa", HiveAgent: "lane-a"}
	snap := &github.ActionableResult{PRs: github.PRResult{Items: []github.PullRequest{red}}}
	t0 := time.Date(2026, 12, 17, 3, 0, 0, 0, time.UTC)
	run := func(cfg *config.Config, tr *fixLoopStallTracker, k *stallKicker, now time.Time) {
		sink := &fakeFixLoopStallSink{alerts: map[string]string{}}
		runFixLoopStallDetectorWith(cfg, snap, sink, tr, k, now, logger)
	}

	cfg := &config.Config{}
	cfg.Decisions.FixLoop.StallAfter = "2h"
	tr := &fixLoopStallTracker{heads: map[string]fixLoopHead{}}
	k := &stallKicker{}
	run(cfg, tr, k, t0)
	run(cfg, tr, k, t0.Add(3*time.Hour))
	if len(k.kicks) != 0 {
		t.Fatalf("kicked without redispatch opt-in: %v", k.kicks)
	}

	cfg.Decisions.FixLoop.Redispatch = true
	tr = &fixLoopStallTracker{heads: map[string]fixLoopHead{}}
	run(cfg, tr, k, t0)
	run(cfg, tr, k, t0.Add(time.Hour))
	if len(k.kicks) != 0 {
		t.Fatalf("kicked inside the window: %v", k.kicks)
	}
	run(cfg, tr, k, t0.Add(3*time.Hour))
	run(cfg, tr, k, t0.Add(4*time.Hour))
	if len(k.kicks) != 1 || k.kicks[0] != "lane-a" {
		t.Fatalf("want exactly one kick of lane-a, got %v", k.kicks)
	}
}
