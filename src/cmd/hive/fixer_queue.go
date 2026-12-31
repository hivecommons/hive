package main

import (
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// reviewFixKickQueue maps delivery outcomes back to PRs. Review and routine
// governor kicks must not create or clear a PR's deferred-fixer hint.
type reviewFixKickQueue struct {
	governor *governor.Governor
	org      string
	kicks    map[string]review.DispatchKick
}

func (q reviewFixKickQueue) Deferred(msg scheduler.KickMessage) {
	if k, ok := q.kicks[reviewKickKey(msg)]; ok && k.Kind == "fix" {
		q.governor.RecordFixKickDeferred(fixerQueueKey(q.org, k), time.Now())
	}
}

func (q reviewFixKickQueue) Delivered(msg scheduler.KickMessage) {
	if k, ok := q.kicks[reviewKickKey(msg)]; ok && k.Kind == "fix" {
		q.governor.RecordFixKickDelivered(fixerQueueKey(q.org, k))
	}
}

// fixerQueueKey is the governor's identity for a fix kick's PR. Dispatch plans
// carry pr.Repo as configured (often the bare "repo"), while the enumeration
// reconcile and /api/review/queue key by github.ReviewQueueKey("org/repo", N).
// Every writer and reader must agree on the qualified form, or a bare-repo
// entry is evicted on the next reconcile and the dashboard never finds it.
func fixerQueueKey(org string, k review.DispatchKick) string {
	repo, number := k.Repo, k.Number
	if repo == "" || number == 0 {
		// Older callers (and tests) only populate PRRef.
		ref := strings.TrimSpace(k.PRRef)
		if i := strings.LastIndex(ref, "#"); i > 0 {
			repo = ref[:i]
			if n, err := strconv.Atoi(ref[i+1:]); err == nil {
				number = n
			}
		}
	}
	return github.ReviewQueueKey(github.ReviewQueueFullRepo(repo, org), number)
}

// errFixKickYielded is the send result of a fix kick that was not sent
// because a scanner worker (or another hive agent) took the PR after the plan
// was made. Nothing reached the agent and nothing is wrong with it: its lane
// goes on to the next message, and the next cycle plans the PR again.
var errFixKickYielded = errors.New("fix kick yielded: another worker holds the pull request")

// reserveFixFunc is dashboard.Server.ReserveResidentFix.
type reserveFixFunc func(repo string, number int, head, agent string) (done func(sent bool), holder string, ok bool)

// fixKickReservingSender wraps send so a fix kick goes out only while the
// hive's fixer holds its PR (hivecommons/hive#26253). The hold is taken here,
// at the send, because the plan's own look at who holds the PR is minutes old
// by now. Every other message passes straight through. kickID is the id minted
// for this kick attempt (hivecommons/hive#28931) and passes through untouched.
func fixKickReservingSender(kicks map[string]review.DispatchKick, reserve reserveFixFunc, send func(agent, message, kickID string) error, logger *slog.Logger) func(agent, message, kickID string) error {
	return func(agent, message, kickID string) error {
		k, ok := kicks[reviewKickKey(scheduler.KickMessage{Agent: agent, Message: message})]
		if !ok || k.Kind != "fix" || reserve == nil {
			return send(agent, message, kickID)
		}
		done, holder, ok := reserve(k.Repo, k.Number, k.HeadSHA, agent)
		if !ok {
			logger.Info("review fix kick not sent: another worker took the PR since the plan",
				"agent", agent, "repo", k.Repo, "pr", k.Number, "head", k.HeadSHA, "held_by", holder)
			return errFixKickYielded
		}
		sent := false
		defer func() { done(sent) }()
		err := send(agent, message, kickID)
		sent = err == nil
		return err
	}
}

func reconcileDeferredFixQueue(gov *governor.Governor, org string, actionable *github.ActionableResult) {
	if actionable == nil {
		return // no new enumeration is not evidence that a PR closed
	}
	open := map[string]bool{}
	for _, prs := range [][]github.PullRequest{actionable.PRs.Items, actionable.PRs.Held, actionable.PRs.StaleDrafts, actionable.PRs.Attributed} {
		for _, pr := range prs {
			if strings.EqualFold(pr.State, "closed") || !pr.ClosedAt.IsZero() || !pr.MergedAt.IsZero() {
				continue
			}
			repo := github.ReviewQueueFullRepo(pr.Repo, org)
			open[github.ReviewQueueKey(repo, pr.Number)] = true
		}
	}
	gov.ReconcileFixerQueue(open)
}

// reconcilePlannedFixQueue drops deferred fixes the current plan no longer
// kicks (new head, review passed, lane reassigned away) for PRs that stay
// open; otherwise they would sit in the queue and inflate every "ahead".
func reconcilePlannedFixQueue(gov *governor.Governor, org string, actionable *github.ActionableResult, fixKicks []review.DispatchKick) {
	if actionable == nil {
		return // no plan was built, so nothing says the fix is no longer needed
	}
	planned := map[string]bool{}
	for _, k := range fixKicks {
		planned[fixerQueueKey(org, k)] = true
	}
	gov.ReconcileFixerQueue(planned)
}
