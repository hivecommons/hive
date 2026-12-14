package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/scheduler"
	"github.com/hivecommons/hive/pkg/worksource"
)

// freshenKickMessages is the freshness bound in front of a kick (#13375).
// A kick hands an agent work the governor planned from its snapshot; when
// that snapshot is served from the state cache (or is a last-good copy) the
// item may be older than github.DecisionFreshnessBound. For every GitHub
// ref in a message the guard either accepts the cached copy (fresh enough),
// re-reads it once (one targeted GET) and keeps it only if still open, or
// refuses it because the repo's share of the snapshot is stale. Refs that
// fail are dropped from the message; a message whose refs all dropped is
// withheld, since kicking an agent at nothing it can act on only burns a
// turn. Messages with no refs (housekeeping kicks) and refs that are not
// GitHub items pass through untouched. A nil guard returns the input.
func freshenKickMessages(ctx context.Context, guard github.IrreversibleGuard, actionable *github.ActionableResult, messages []scheduler.KickMessage, logger *slog.Logger) []scheduler.KickMessage {
	if guard == nil || len(messages) == 0 {
		return messages
	}
	prRefs := prRefSet(actionable)
	// #23732: the guard's re-read is one targeted GitHub GET per stale ref.
	// Running those serially across every message put minutes between kick
	// assembly ("governor eval complete") and dispatch whenever the snapshot
	// was older than DecisionFreshnessBound. Check each unique GitHub ref
	// once, concurrently (bounded), then assemble in the original order so
	// the withholding decisions and logs below are unchanged.
	type guardKey struct {
		repo   string
		number int
		isPR   bool
	}
	keys := make(map[guardKey]struct{})
	for _, msg := range messages {
		for _, raw := range msg.IssueRefs {
			ref, ok := worksource.ParseKey(raw)
			if !ok || !ref.IsGitHubIssue() {
				continue
			}
			_, isPR := prRefs[ref.Key()]
			keys[guardKey{repo: ref.Repo, number: ref.Number, isPR: isPR}] = struct{}{}
		}
	}
	guardErrs := make(map[guardKey]error, len(keys))
	if len(keys) > 0 {
		var mu sync.Mutex
		var wg sync.WaitGroup
		sem := make(chan struct{}, 4)
		for k := range keys {
			wg.Add(1)
			go func(k guardKey) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				err := guard(ctx, k.repo, k.number, k.isPR)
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
		// too (#17518, #18470). Only an unexplained read error raises it.
		allExpected := true
		var stale, closed, deferredReads, readErrors int
		for _, raw := range msg.IssueRefs {
			ref, ok := worksource.ParseKey(raw)
			if !ok || !ref.IsGitHubIssue() {
				kept = append(kept, raw)
				continue
			}
			key := ref.Key()
			_, isPR := prRefs[key]
			if err := guardErrs[guardKey{repo: ref.Repo, number: ref.Number, isPR: isPR}]; err != nil {
				deferred := errors.Is(err, github.ErrAPIBudgetCritical) || errors.Is(err, github.ErrRateLimitCaution)
				expected := deferred || errors.Is(err, github.ErrItemNotOpen) || errors.Is(err, github.ErrSnapshotStaleForDecision)
				if !expected {
					allExpected = false
				}
				if logger != nil {
					reason := "re-read"
					level := slog.LevelWarn
					switch {
					case deferred:
						// Budget and rate-limit refusals are retried next cycle.
						reason = "github read deferred"
						level = slog.LevelInfo
						deferredReads++
					case errors.Is(err, github.ErrSnapshotStaleForDecision):
						// The repo's share of the snapshot is last-good data:
						// refusing it is the guard's purpose, and the stale
						// repo is already logged at WARN once per pass where it
						// is produced (forgestate cache stale, last-good
						// enumeration). Repeating it here at WARN for every kick
						// filed a kick_freshness_withheld self-report for what is
						// only the stale repo's downstream symptom (#18470).
						reason = "stale snapshot"
						level = slog.LevelInfo
						stale++
					case errors.Is(err, github.ErrItemNotOpen):
						// The re-read found the item closed or merged: the guard
						// doing its job, not a fault. The snapshot keeps serving the
						// stale copy until the cache catches up, so this repeats
						// every cycle; at WARN the slog feed filed it as an
						// unclassified repeated error (#17518). The withheld-kick
						// summary below still counts it as closed.
						reason = "closed"
						level = slog.LevelInfo
						closed++
					default:
						readErrors++
					}
					logger.Log(ctx, level, "kick ref withheld: snapshot not fresh enough to act on",
						slog.String("agent", msg.Agent), slog.String("ref", raw),
						slog.String("reason", reason), slog.Any("error", err))
				}
				continue
			}
			kept = append(kept, raw)
		}
		if len(kept) == 0 {
			if logger != nil {
				level := slog.LevelWarn
				if allExpected {
					level = slog.LevelInfo
				}
				logger.Log(ctx, level, "kick withheld: every ref failed the freshness check",
					slog.String("agent", msg.Agent), slog.Int("stale", stale),
					slog.Int("closed", closed), slog.Int("deferred", deferredReads),
					slog.Int("read_error", readErrors))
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
