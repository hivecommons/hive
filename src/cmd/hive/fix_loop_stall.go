package main

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

const (
	// fixLoopStallAlertPrefix namespaces the per-PR dashboard alerts the
	// fix-loop stall detector raises (hivecommons/hive#24842).
	fixLoopStallAlertPrefix = "fix-loop-stall:"
	// fixLoopStallAuditAction is recorded once per stalled head.
	fixLoopStallAuditAction = "fix_loop_stalled"
)

// fixLoopStallSink is the dashboard surface the detector writes to;
// *dashboard.Server satisfies it.
type fixLoopStallSink interface {
	AddSystemAlert(id, severity, message string)
	ClearSystemAlertsExcept(prefix string, keep map[string]struct{})
	AuditLog(user, action, detail, agent string)
}

type fixLoopHead struct {
	sha     string
	since   time.Time
	audited bool
}

// fixLoopStallTracker remembers, across eval cycles, when this process first
// saw each red hive PR's current head. The snapshot carries no head push
// time, and the PR's updatedAt moves with every comment (the hive's own CI
// triage notes kept dead loops looking busy, #24842), so the first-seen time
// of the head SHA is the stall clock. A restart resets it, which only delays
// an alert by up to one stall window.
type fixLoopStallTracker struct {
	mu    sync.Mutex
	heads map[string]fixLoopHead
}

var fixLoopStalls = &fixLoopStallTracker{heads: map[string]fixLoopHead{}}

// fixLoopStallCandidate reports whether pr is a hive PR whose red CI is the
// fix loop's to repair: settled red, pushable, and not deferred to a shared
// incident, external CI or an infrastructure triage.
func fixLoopStallCandidate(pr github.PullRequest) bool {
	if !pr.AppAuthored && !pr.HiveAttributed {
		return false
	}
	if pr.Draft || pr.FromFork || pr.HeadSHA == "" {
		return false
	}
	if pr.CIStatus != "failure" || pr.CIChecksRunning {
		return false
	}
	return pr.SharedCIIncident == 0 && !pr.ExternalCIDeferred && !pr.TransientCITriaged
}

// runFixLoopStallDetector raises one dashboard alert per red hive PR whose
// head has not moved for decisions.fix_loop.stall_after, records one audit
// event per stalled head, and clears the alerts of PRs that recovered. It is
// default-off and makes no GitHub calls.
func runFixLoopStallDetector(cfg *config.Config, actionable *github.ActionableResult, sink fixLoopStallSink, tracker *fixLoopStallTracker, now time.Time, logger *slog.Logger) {
	if cfg == nil || actionable == nil || sink == nil || tracker == nil {
		return
	}
	stallAfter := cfg.Decisions.FixLoop.StallAfterDuration()
	keep := map[string]struct{}{}
	defer sink.ClearSystemAlertsExcept(fixLoopStallAlertPrefix, keep)
	if stallAfter <= 0 {
		return
	}
	if logger == nil {
		logger = slog.Default()
	}

	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	seen := map[string]struct{}{}
	for _, pr := range actionable.PRs.Items {
		if !fixLoopStallCandidate(pr) {
			continue
		}
		key := fmt.Sprintf("%s#%d", pr.Repo, pr.Number)
		seen[key] = struct{}{}
		h, ok := tracker.heads[key]
		if !ok || h.sha != pr.HeadSHA {
			h = fixLoopHead{sha: pr.HeadSHA, since: now}
		}
		stalled := now.Sub(h.since)
		if stalled >= stallAfter {
			id := fixLoopStallAlertPrefix + key
			keep[id] = struct{}{}
			sink.AddSystemAlert(id, "warning", fmt.Sprintf(
				"Fix loop stalled: %s is red and its head %s has not moved for %s (decisions.fix_loop.stall_after %s). The lane's agent may have died; re-dispatch or release it.",
				key, shortFixLoopSHA(pr.HeadSHA), stalled.Truncate(time.Minute), stallAfter))
			if !h.audited {
				h.audited = true
				sink.AuditLog("system", fixLoopStallAuditAction, fmt.Sprintf(
					"pr=%s head=%s red_since=%s stall_after=%s",
					key, pr.HeadSHA, h.since.UTC().Format(time.RFC3339), stallAfter), pr.HiveAgent)
				logger.Warn("fix loop stalled on red PR", "pr", key, "head", pr.HeadSHA, "since", h.since, "agent", pr.HiveAgent)
			}
		}
		tracker.heads[key] = h
	}
	for key := range tracker.heads {
		if _, ok := seen[key]; !ok {
			delete(tracker.heads, key)
		}
	}
}

func shortFixLoopSHA(sha string) string {
	sha = strings.TrimSpace(sha)
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
