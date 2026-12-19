package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/scheduler"
	"github.com/hivecommons/hive/pkg/worksource"
)

// freshnessGuardKey identifies one GitHub item to confirm, independent of the
// message that referenced it.
type freshnessGuardKey struct {
	repo   string
	number int
	isPR   bool
}

// freshRefusal reports whether err is a verdict the guard reached from the
// snapshot itself (a stale repo, a closed or merged item) or a deliberate
// budget back-off, rather than a read that did not complete.
func freshRefusal(err error) bool {
	return errors.Is(err, github.ErrAPIBudgetCritical) ||
		errors.Is(err, github.ErrRateLimitCaution) ||
		errors.Is(err, github.ErrItemNotOpen) ||
		errors.Is(err, github.ErrSnapshotStaleForDecision)
}

// confirmRef runs the guard for one ref, retrying an unexplained read error
// once. The guard's verdicts and budget refusals are deterministic and are
// returned as-is; a transport blip on the single confirming GET gets a second
// chance instead of being read as a freshness failure (#23871).
func confirmRef(ctx context.Context, guard github.IrreversibleGuard, k freshnessGuardKey) error {
	err := guard(ctx, k.repo, k.number, k.isPR)
	if err == nil || ctx.Err() != nil || freshRefusal(err) {
		return err
	}
	return guard(ctx, k.repo, k.number, k.isPR)
}

// logRefWithheld reports one ref dropped from a kick for a freshness refusal
// the guard reached from the snapshot.
func logRefWithheld(ctx context.Context, logger *slog.Logger, agent, raw, reason string, level slog.Level, err error) {
	if logger == nil {
		return
	}
	logger.Log(ctx, level, "kick ref withheld: snapshot not fresh enough to act on",
		slog.String("agent", agent), slog.String("ref", raw),
		slog.String("reason", reason), slog.Any("error", err))
}

// freshenKickMessages is the freshness bound in front of a kick (#13375).
// A kick hands an agent work the governor planned from its snapshot; when
// that snapshot is served from the state cache (or is a last-good copy) the
// item may be older than github.DecisionFreshnessBound. For every GitHub
// ref in a message the guard either accepts the cached copy (fresh enough),
// re-reads it once (one targeted GET) and keeps it only if still open, or
// refuses it because the repo's share of the snapshot is stale. Refs that
// fail are dropped from the message; a message whose refs all dropped is
// withheld, since kicking an agent at nothing it can act on only burns a
// turn. A ref the guard could not read is kept and its freshness recorded as
// unknown (#23871): an unanswered read is not a stale ref. Messages with no
// refs (housekeeping kicks) and refs that are not GitHub items pass through
// untouched. A nil guard returns the input.
func freshenKickMessages(ctx context.Context, guard github.IrreversibleGuard, actionable *github.ActionableResult, messages []scheduler.KickMessage, logger *slog.Logger) []scheduler.KickMessage {
	if guard == nil || len(messages) == 0 {
		return messages
	}
	allStale := actionable.AllStale()
	prRefs := prRefSet(actionable)
	// #23732: the guard's re-read is one targeted GitHub GET per stale ref.
	// Running those serially across every message put minutes between kick
	// assembly ("governor eval complete") and dispatch whenever the snapshot
	// was older than DecisionFreshnessBound. Check each unique GitHub ref
	// once, concurrently (bounded), then assemble in the original order so
	// the withholding decisions and logs below are unchanged apart from
	// confirmRef's single retry of an unexplained read error (#23871).
	keys := make(map[freshnessGuardKey]struct{})
	for _, msg := range messages {
		for _, raw := range msg.IssueRefs {
			ref, ok := worksource.ParseKey(raw)
			if !ok || !ref.IsGitHubIssue() {
				continue
			}
			_, isPR := prRefs[ref.Key()]
			keys[freshnessGuardKey{repo: ref.Repo, number: ref.Number, isPR: isPR}] = struct{}{}
		}
	}
	guardErrs := make(map[freshnessGuardKey]error, len(keys))
	if len(keys) > 0 {
		var mu sync.Mutex
		var wg sync.WaitGroup
		sem := make(chan struct{}, 4)
		for k := range keys {
			wg.Add(1)
			go func(k freshnessGuardKey) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				err := confirmRef(ctx, guard, k)
				mu.Lock()
				guardErrs[k] = err
				mu.Unlock()
			}(k)
		}
		wg.Wait()
	}
	out := make([]scheduler.KickMessage, 0, len(messages))
	for _, msg := range messages {
		if len(msg.IssueRefs) == 0 {
			out = append(out, msg)
			continue
		}
		kept := make([]string, 0, len(msg.IssueRefs))
		// Deferred, closed and stale-snapshot refusals are the guard working
		// as designed; a kick withheld only by those is summarised below WARN
		// too (#17518, #18470). An unexplained read error, by contrast, is a
		// read that did not complete, not a verdict: after confirmRef's one
		// retry it leaves the ref's freshness unknown, so the ref is kept and
		// the kick still goes out (#23871).
		var stale, closed, deferredReads int
		for _, raw := range msg.IssueRefs {
			ref, ok := worksource.ParseKey(raw)
			if !ok || !ref.IsGitHubIssue() {
				kept = append(kept, raw)
				continue
			}
			key := ref.Key()
			_, isPR := prRefs[key]
			err := guardErrs[freshnessGuardKey{repo: ref.Repo, number: ref.Number, isPR: isPR}]
			if err == nil {
				kept = append(kept, raw)
				continue
			}
			deferred := errors.Is(err, github.ErrAPIBudgetCritical) || errors.Is(err, github.ErrRateLimitCaution)
			switch {
			case deferred:
				// Budget and rate-limit refusals are retried next cycle.
				deferredReads++
				logRefWithheld(ctx, logger, msg.Agent, raw, "github read deferred", slog.LevelInfo, err)
			case errors.Is(err, github.ErrSnapshotStaleForDecision) && allStale:
				// A hive-wide enumeration refusal is not evidence that the
				// item closed. Let the agent re-check the last-good work.
				kept = append(kept, raw)
				if logger != nil {
					logger.Log(ctx, slog.LevelInfo, "kick ref allowed from last-good snapshot", "agent", msg.Agent, "ref", raw,
						"snapshot_age", time.Since(actionable.StaleSince).Round(time.Second).String())
				}
			case errors.Is(err, github.ErrSnapshotStaleForDecision):
				// The repo's share of the snapshot is last-good data: refusing
				// it is the guard's purpose, and the stale repo is already
				// logged at WARN once per pass where it is produced (forgestate
				// cache stale, last-good enumeration). Repeating it here at WARN
				// for every kick filed a kick_freshness_withheld self-report for
				// what is only the stale repo's downstream symptom (#18470).
				stale++
				logRefWithheld(ctx, logger, msg.Agent, raw, "stale snapshot", slog.LevelInfo, err)
			case errors.Is(err, github.ErrItemNotOpen):
				// The re-read found the item closed or merged: the guard doing
				// its job, not a fault. The snapshot keeps serving the stale copy
				// until the cache catches up, so this repeats every cycle; at
				// WARN the slog feed filed it as an unclassified repeated error
				// (#17518).
				closed++
				logRefWithheld(ctx, logger, msg.Agent, raw, "closed", slog.LevelInfo, err)
			default:
				// #23871: the read errored twice, so freshness is unknown, not
				// failed. Dropping the ref here is what turned a single read
				// error into "every ref failed the freshness check" and
				// withheld the kick. Keep it, name it, and let the agent act on
				// it; the next cycle re-reads it again.
				if logger != nil {
					logger.Log(ctx, slog.LevelWarn, "kick ref unreadable: freshness unknown, kick allowed",
						slog.String("agent", msg.Agent), slog.String("ref", raw),
						slog.String("reason", "read error"), slog.Any("error", err))
				}
				kept = append(kept, raw)
			}
		}
		if len(kept) == 0 {
			if logger != nil {
				// A ref is only dropped above for a refusal the guard reached
				// from the snapshot (deferred, stale, closed), so this summary
				// never stands in for a read that failed. It stays at INFO: the
				// WARN it used to raise filed kick_freshness_withheld for the
				// guard working as designed (#18470, #23871).
				logger.Log(ctx, slog.LevelInfo, "kick withheld: every ref failed the freshness check",
					slog.String("agent", msg.Agent), slog.Int("stale", stale),
					slog.Int("closed", closed), slog.Int("deferred", deferredReads))
			}
			continue
		}
		msg.IssueRefs = kept
		out = append(out, msg)
	}
	return out
}

// prRefSet is the set of "repo#N" keys the snapshot classified as PRs, so a
// kick ref can be confirmed through the PR endpoint rather than the issue
// one (which would miss a merge).
func prRefSet(actionable *github.ActionableResult) map[string]struct{} {
	if actionable == nil {
		return nil
	}
	set := make(map[string]struct{}, len(actionable.PRs.Items)+len(actionable.PRs.Attributed))
	add := func(prs []github.PullRequest) {
		for _, pr := range prs {
			set[worksource.Ref{Repo: pr.Repo, Number: pr.Number}.Key()] = struct{}{}
		}
	}
	add(actionable.PRs.Items)
	add(actionable.PRs.Attributed)
	return set
}

// Consecutive cycles with no deliverable kick are surfaced on the dashboard.
var kickFreshnessBlackoutCycles atomic.Uint32

// kickFreshnessBlackoutThreshold is how many consecutive withheld cycles count
// as a blackout. One withheld cycle is routine (a transient enumeration
// failure heals on the next pass); two in a row means the outage outlived a
// retry and an operator should hear about it.
const kickFreshnessBlackoutThreshold = 2

func observeKickFreshnessBlackout(dash *dashboard.Server, snapshot *github.ActionableResult, withheld bool) {
	const alertID = "kick-freshness-blackout"
	if !withheld {
		kickFreshnessBlackoutCycles.Store(0)
		if dash != nil {
			dash.ClearSystemAlert(alertID)
		}
		return
	}
	if cycles := kickFreshnessBlackoutCycles.Add(1); cycles >= kickFreshnessBlackoutThreshold && dash != nil {
		staleCount, lastGood := 0, "unknown"
		if snapshot != nil {
			staleCount = len(snapshot.StaleRepos)
			at := snapshot.StaleSince
			if at.IsZero() {
				at = snapshot.GeneratedAt
			}
			if !at.IsZero() {
				lastGood = at.UTC().Format(time.RFC3339)
			}
		}
		dash.AddSystemAlert(alertID, "warning", fmt.Sprintf("All kicks withheld by freshness checks (or enumeration failing with no last-good snapshot) for %d cycles; stale repositories: %d; last good enumeration: %s", cycles, staleCount, lastGood))
	}
}
