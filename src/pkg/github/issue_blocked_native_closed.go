package github

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

// liftBlockedNativeClosed lifts a marker-less `blocked` the hive applied when
// what the issue waited on was its native GitHub "blocked by" links and they
// have all closed. RecordVerdictBlocker writes such a link, and no marker, for
// a blocked verdict that names an open issue. The live blocked read
// (blockedNow) already works the issue the moment every link closes; this
// sweep, running every few minutes, takes the hive's label off, and used to
// ask a maintainer first (hivecommons/hive#26779).
//
// At least one blocker must have closed after the label went on. A block put on
// while every link was already closed is about something else, and lifting it
// would only have the next agent re-apply it (projectbluefin/utah#771).
//
// It reports whether the block is settled for this pass: lifted, or kept
// because a blocker is still open or could not be read. False leaves a block
// that names nothing the hive can check, which blocks nothing
// (hivecommons/hive#29179).
func liftBlockedNativeClosed(ctx context.Context, client *Client, t blockedIssueTarget, res *BlockedIssueResult, logger *slog.Logger) bool {
	if t.openBlockedBy > 0 {
		return false
	}
	owner, name := client.splitRepo(t.repo)
	blockers, err := client.fetchBlockedBy(ctx, owner, name, t.number)
	if err != nil {
		var ghErr *gh.ErrorResponse
		if errors.As(err, &ghErr) && ghErr.Response != nil && ghErr.Response.StatusCode == http.StatusNotFound {
			return false // a GitHub server without issue dependencies
		}
		res.Errors++
		logger.Warn("blocked sweep: native blocker lookup failed; block kept", "repo", t.repo, "issue", t.number, "error", err)
		return true
	}
	if len(blockers) == 0 {
		return false
	}
	applied, found, err := client.blockedLabelApplied(ctx, t.repo, t.number)
	if err != nil {
		res.Errors++
		logger.Warn("blocked sweep: timeline lookup failed; block kept", "repo", t.repo, "issue", t.number, "error", err)
		return true
	}
	if !found || (!client.isOwnBotLogin(applied.Actor) && !client.IsHiveAuthorLogin(applied.Actor)) {
		return false
	}
	closedSince := false
	refs := make([]string, 0, len(blockers))
	for _, b := range blockers {
		if b.State != "closed" {
			stripBlockedHelpWanted(ctx, client, t, res, logger)
			return true
		}
		if b.ClosedAt.After(applied.At) {
			closedSince = true
		}
		refs = append(refs, b.Owner+"/"+b.Repo+"#"+strconv.Itoa(b.Number))
	}
	if !closedSince {
		return false
	}
	for _, b := range blockers {
		client.noteBlockerClosedAt(t.repo, t.number, b.ClosedAt)
	}
	if err := client.unblockIssue(ctx, t.repo, t.number); err != nil {
		res.Errors++
		logger.Warn("blocked sweep: unblock failed", "repo", t.repo, "issue", t.number, "error", err)
		return true
	}
	forgetBlockedRepairHeld(client, t)
	list := strings.Join(refs, ", ")
	client.postUnblockedNote(ctx, t.repo, t.number, blockedUnblockedMarker+"\nUnblocked: everything this issue was \"blocked by\" on GitHub is closed ("+list+"); re-triaging.", logger)
	res.Unblocked++
	logger.Info("blocked sweep: issue unblocked; every native blocker closed", "repo", t.repo, "issue", t.number, "blockers", list)
	return true
}
