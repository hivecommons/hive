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
	// fixLoopRedispatchAuditAction is recorded when the opt-in re-dispatch
	// kicks the stalled PR's agent.
	fixLoopRedispatchAuditAction = "fix_loop_redispatched"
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
	kicked  bool
}

// fixLoopStallKicker nudges a lane's agent; agentKicker satisfies it.
type fixLoopStallKicker interface {
	Kick(agent, message string) error
}

// fixLoopStallTracker remembers when this process first saw each tracked PR's
// current head, regardless of CI status. The snapshot carries no head push
// time, and comments move updatedAt, so the head's first-seen time is the
// stall clock. A restart resets it.
type fixLoopStallTracker struct {
	mu    sync.Mutex
	heads map[string]fixLoopHead
}

var fixLoopStalls = &fixLoopStallTracker{heads: map[string]fixLoopHead{}}

func fixLoopStallTrackable(pr github.PullRequest) bool {
	return (pr.AppAuthored || pr.HiveAttributed) && !pr.Draft && !pr.FromFork && pr.HeadSHA != ""
}

// fixLoopStallSettledRed reports whether CI is red and the fix loop's to
// repair, rather than still running or deferred to another triage path.
func fixLoopStallSettledRed(pr github.PullRequest) bool {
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
	runFixLoopStallDetectorWith(cfg, actionable, sink, tracker, nil, now, logger)
}

// runFixLoopStallDetectorWith is runFixLoopStallDetector plus the opt-in
// re-dispatch: with decisions.fix_loop.redispatch set and a kicker, the
// stalled PR's agent gets one kick per stalled head.
func runFixLoopStallDetectorWith(cfg *config.Config, actionable *github.ActionableResult, sink fixLoopStallSink, tracker *fixLoopStallTracker, kicker fixLoopStallKicker, now time.Time, logger *slog.Logger) {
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
		if !fixLoopStallTrackable(pr) {
			continue
		}
		key := fmt.Sprintf("%s#%d", pr.Repo, pr.Number)
		seen[key] = struct{}{}
		h, ok := tracker.heads[key]
		if !ok || h.sha != pr.HeadSHA {
			h = fixLoopHead{sha: pr.HeadSHA, since: now}
		}
		stalled := now.Sub(h.since)
		if stalled >= stallAfter && fixLoopStallSettledRed(pr) {
			id := fixLoopStallAlertPrefix + key
			keep[id] = struct{}{}
			sink.AddSystemAlert(id, "warning", fmt.Sprintf(
				"Fix loop stalled: %s is red and its head %s has not moved for %s (decisions.fix_loop.stall_after %s). The lane's agent may have died; re-dispatch or release it.",
				key, shortFixLoopSHA(pr.HeadSHA), stalled.Truncate(time.Minute), stallAfter))
			if !h.audited {
				h.audited = true
				sink.AuditLog("system", fixLoopStallAuditAction, fmt.Sprintf(
					"pr=%s head=%s head_first_seen=%s stall_after=%s",
					key, pr.HeadSHA, h.since.UTC().Format(time.RFC3339), stallAfter), pr.HiveAgent)
				logger.Warn("fix loop stalled on red PR", "pr", key, "head", pr.HeadSHA, "since", h.since, "agent", pr.HiveAgent)
			}
		}
		if stalled >= stallAfter && fixLoopStallSettledRed(pr) && !h.kicked &&
			cfg.Decisions.FixLoop.Redispatch && kicker != nil && pr.HiveAgent != "" {
			// Mark before sending: a failed kick is not retried every cycle,
			// the dashboard alert stays up for the operator.
			h.kicked = true
			msg := fmt.Sprintf("Your PR %s has been red with head %s unchanged for %s. Resume the fix loop: pull the failing checks, fix them, and push.",
				key, shortFixLoopSHA(pr.HeadSHA), stalled.Truncate(time.Minute))
			if err := kicker.Kick(pr.HiveAgent, msg); err != nil {
				logger.Warn("fix loop re-dispatch kick failed", "pr", key, "agent", pr.HiveAgent, "err", err)
			} else {
				sink.AuditLog("system", fixLoopRedispatchAuditAction, fmt.Sprintf("pr=%s head=%s", key, pr.HeadSHA), pr.HiveAgent)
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
