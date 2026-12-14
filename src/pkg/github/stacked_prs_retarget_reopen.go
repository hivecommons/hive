package github

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/writeback"
)

// The CI re-trigger of a re-targeted stack layer (hivecommons/hive#22847,
// follow-up to stacked_prs_retarget.go).
//
// Changing a PR's base fires only `pull_request: edited`, which the default
// workflow triggers do not include, so a re-targeted layer can wait for CI
// at its new base forever. When no check run has started on the layer's
// head since the base change stackRetargetKickAfter after it, the hive
// closes the PR and reopens it at once, once per re-target: `reopened` is a
// default pull_request type, so most workflows run against the new base.
//
// The close is the risky half, so:
//   - the hive's re-target note is marked `reopen=pending` BEFORE the close
//     (no mark, no close), which also makes it at most once per re-target;
//   - nothing is closed that might not reopen: a draft or locked PR, or one
//     whose head or base branch cannot be read, is left alone;
//   - the reopen is tried three times at once, then on every pass (logged
//     as an error) until it succeeds, and it is never gated: it only undoes
//     the close the gate admitted. After a restart the repo's recently
//     closed, labelled hive layers are checked once for a pending mark.
// Once reopened, the note's marker becomes `reopen=done` and one sentence
// is added to it; no new comment is posted.

// stackRetargetKickAfter is how long a re-targeted layer may go without any
// check run at its new base before the hive closes and reopens it.
const stackRetargetKickAfter = 10 * time.Minute

// stackRetargetNow is the clock of the re-trigger (tests set it).
var stackRetargetNow = time.Now

var stackRetargetReopenRE = regexp.MustCompile(`(<!-- hive:stack-retarget [^>]*?) reopen=(\w+)`)

// retargetReopenState is the marker's reopen token: "", "pending" or "done".
func retargetReopenState(body string) string {
	if m := stackRetargetReopenRE.FindStringSubmatch(body); m != nil {
		return m[2]
	}
	return ""
}

// withRetargetReopenState sets the marker's reopen token; ok is false when
// body has no marker.
func withRetargetReopenState(body, state string) (string, bool) {
	body = stackRetargetReopenRE.ReplaceAllString(body, "$1")
	i := strings.Index(body, stackRetargetMarkerPrefix)
	if i < 0 {
		return body, false
	}
	end := strings.Index(body[i:], " -->")
	if end < 0 {
		return body, false
	}
	end += i
	return body[:end] + " reopen=" + state + body[end:], true
}

func (c *Client) retargetKey(owner, name string, number int) string {
	return fmt.Sprintf("%s#%d", c.stackRepoKey(owner+"/"+name), number)
}

// kickRetargetedLayerCI closes and reopens pr once to start CI at its new
// base. The caller has seen no check run at the new base for
// stackRetargetKickAfter.
func (c *Client) kickRetargetedLayerCI(ctx context.Context, owner, name string, pr *gh.PullRequest) {
	repo := owner + "/" + name
	number := pr.GetNumber()
	key := c.retargetKey(owner, name, number)
	c.stacked.mu.Lock()
	spent := c.stacked.retargetKicked[key]
	c.stacked.mu.Unlock()
	if spent || pr.GetDraft() || pr.GetLocked() || !strings.EqualFold(pr.GetState(), "open") {
		return
	}
	comment, found, err := c.findOwnMarkerComment(ctx, owner, name, number, stackRetargetMarkerPrefix)
	if err != nil || !found {
		// Without the note there is nowhere to record the re-trigger, so
		// it could not be kept to once: do nothing.
		return
	}
	switch retargetReopenState(comment.GetBody()) {
	case "done":
		c.markRetargetKicked(key)
		return
	case "pending":
		// The PR is open: the reopen happened, or the close never did.
		c.markRetargetKicked(key)
		c.finishRetargetReopen(ctx, owner, name, pr, comment, false)
		return
	}
	item := c.stackRetargetWritebackItem(owner, name, pr)
	if d := c.WritebackAllowed(repo, item, writeback.KindStackRetarget, fmt.Sprintf("close and reopen #%d to start CI at its new base", number)); !d.Allowed {
		return
	}
	// Both branches must be there for GitHub to reopen the PR.
	for _, ref := range []string{prBaseRef(pr), pr.GetHead().GetRef()} {
		if ref == "" {
			return
		}
		if _, _, err := c.client.Repositories.GetBranch(ctx, owner, name, ref, 1); err != nil {
			if c.logger != nil {
				c.logger.Warn("stack re-target: branch unreadable; not closing the layer to re-run CI", slog.String("repo", repo), slog.Int("pr", number), slog.String("branch", ref), slog.String("error", err.Error()))
			}
			return
		}
	}
	pending, ok := withRetargetReopenState(comment.GetBody(), "pending")
	if !ok {
		return
	}
	if _, _, err := c.client.Issues.EditComment(ctx, owner, name, comment.GetID(), &gh.IssueComment{Body: gh.Ptr(pending)}); err != nil { // writeback:gated: WritebackAllowed(KindStackRetarget) consulted above
		if c.logger != nil {
			c.logger.Warn("stack re-target: could not record the CI re-trigger; not closing", slog.String("repo", repo), slog.Int("pr", number), slog.String("error", err.Error()))
		}
		return
	}
	c.markRetargetKicked(key)
	if _, _, err := c.client.PullRequests.Edit(ctx, owner, name, number, &gh.PullRequest{State: gh.Ptr("closed")}); err != nil { // writeback:gated: WritebackAllowed(KindStackRetarget) consulted above
		// Still open; the next pass finds the pending mark on an open PR
		// and settles it.
		if c.logger != nil {
			c.logger.Warn("stack re-target: close for the CI re-trigger failed", slog.String("repo", repo), slog.Int("pr", number), slog.String("error", err.Error()))
		}
		return
	}
	c.stacked.mu.Lock()
	if c.stacked.reopenPending == nil {
		c.stacked.reopenPending = map[string]int{}
	}
	c.stacked.reopenPending[key] = number
	c.stacked.mu.Unlock()
	c.reopenLayer(ctx, owner, name, pr, 3)
}

func (c *Client) markRetargetKicked(key string) {
	c.stacked.mu.Lock()
	defer c.stacked.mu.Unlock()
	if c.stacked.retargetKicked == nil || len(c.stacked.retargetKicked) > stackCacheMax {
		c.stacked.retargetKicked = map[string]bool{}
	}
	c.stacked.retargetKicked[key] = true
}

// reopenLayer reopens a layer the re-trigger closed, up to tries times.
func (c *Client) reopenLayer(ctx context.Context, owner, name string, pr *gh.PullRequest, tries int) bool {
	repo := owner + "/" + name
	number := pr.GetNumber()
	var err error
	for i := 0; i < tries; i++ {
		// Not gated: it undoes the close the gate admitted, and a refusal
		// would leave the hive's own PR closed.
		if _, _, err = c.client.PullRequests.Edit(ctx, owner, name, number, &gh.PullRequest{State: gh.Ptr("open")}); err == nil { // writeback:gated: restores the close WritebackAllowed(KindStackRetarget) admitted
			break
		}
	}
	if err != nil {
		if c.logger != nil {
			c.logger.Error("stack re-target: PR CLOSED to re-run CI and the reopen FAILED; retrying every pass",
				slog.String("repo", repo), slog.Int("pr", number), slog.String("error", err.Error()))
		}
		return false
	}
	c.stacked.mu.Lock()
	delete(c.stacked.reopenPending, c.retargetKey(owner, name, number))
	c.stacked.mu.Unlock()
	if c.logger != nil {
		c.logger.Info("stack re-target: closed and reopened the layer to start CI at its new base", slog.String("repo", repo), slog.Int("pr", number))
	}
	if comment, found, ferr := c.findOwnMarkerComment(ctx, owner, name, number, stackRetargetMarkerPrefix); ferr == nil && found {
		c.finishRetargetReopen(ctx, owner, name, pr, comment, true)
	}
	return true
}

// finishRetargetReopen marks the note `reopen=done` and, when the hive knows
// it closed and reopened the PR, says so. A pending mark on a PR found open
// without that knowledge (the close may have failed) only becomes done. The
// write-back item is built from the fetched pr, so HiveAuthored is derived
// from its real author (or the relay ownership record, #22911) instead of
// assumed.
func (c *Client) finishRetargetReopen(ctx context.Context, owner, name string, pr *gh.PullRequest, comment *gh.IssueComment, reopened bool) {
	body, ok := withRetargetReopenState(comment.GetBody(), "done")
	if !ok {
		return
	}
	if reopened {
		body += fmt.Sprintf("\n\nNo check had started at the new base %s after the re-target, so the hive closed and reopened this PR once (%s) to start CI: most workflows run on `reopened`.",
			stackRetargetKickAfter, stackRetargetNow().UTC().Format(time.RFC3339))
	}
	repo := owner + "/" + name
	number := pr.GetNumber()
	item := c.stackRetargetWritebackItem(owner, name, pr)
	if d := c.WritebackAllowed(repo, item, writeback.KindStackRetarget, "note the CI re-trigger"); !d.Allowed {
		return
	}
	if _, _, err := c.client.Issues.EditComment(ctx, owner, name, comment.GetID(), &gh.IssueComment{Body: gh.Ptr(body)}); err != nil && c.logger != nil { // writeback:gated: WritebackAllowed(KindStackRetarget) consulted above
		c.logger.Warn("stack re-target: could not update the note after the CI re-trigger", slog.String("repo", repo), slog.Int("pr", number), slog.String("error", err.Error()))
	}
}

// reopenPendingLayers retries the reopen of every layer of this repository
// the re-trigger closed and could not reopen. Once per process it first looks
// for such a layer left by an earlier process: a closed hive PR that carries
// the re-target label and a `reopen=pending` note. It runs whatever the
// stacking mode, because a restart must never leave the hive's own PR closed:
// with `mode: off` the re-trigger never runs, but a layer a previous process
// closed still has to be reopened.
func (c *Client) reopenPendingLayers(ctx context.Context, owner, name string) {
	repoKey := c.stackRepoKey(owner + "/" + name)
	ctx = WithRESTCaller(ctx, "hive:stacked_prs")
	c.stacked.mu.Lock()
	recovered := c.stacked.reopenRecovered[repoKey]
	c.stacked.mu.Unlock()
	if !recovered {
		c.recoverPendingReopens(ctx, owner, name, repoKey)
	}
	c.stacked.mu.Lock()
	var numbers []int
	for key, n := range c.stacked.reopenPending {
		if strings.HasPrefix(key, repoKey+"#") {
			numbers = append(numbers, n)
		}
	}
	c.stacked.mu.Unlock()
	for _, n := range numbers {
		pr, _, err := c.client.PullRequests.Get(ctx, owner, name, n)
		if err != nil {
			if c.logger != nil {
				c.logger.Error("stack re-target: cannot read a layer closed to re-run CI; retrying its reopen next pass", slog.String("repo", owner+"/"+name), slog.Int("pr", n), slog.String("error", err.Error()))
			}
			continue
		}
		if pr.GetMerged() || strings.EqualFold(pr.GetState(), "open") {
			c.stacked.mu.Lock()
			delete(c.stacked.reopenPending, c.retargetKey(owner, name, n))
			c.stacked.mu.Unlock()
			if !pr.GetMerged() {
				if comment, found, ferr := c.findOwnMarkerComment(ctx, owner, name, n, stackRetargetMarkerPrefix); ferr == nil && found && retargetReopenState(comment.GetBody()) == "pending" {
					c.finishRetargetReopen(ctx, owner, name, pr, comment, true)
				}
			}
			continue
		}
		c.reopenLayer(ctx, owner, name, pr, 1)
	}
}

// stackRetargetRecoverWindow bounds the restart recovery sweep: a layer the
// re-trigger closed more than this long ago is no longer looked for, so a
// person must reopen it. It keeps the closed-issue listing small; the bound
// is documented in src/docs/stacked-prs.md.
const stackRetargetRecoverWindow = 24 * time.Hour

func (c *Client) recoverPendingReopens(ctx context.Context, owner, name, repoKey string) {
	issues, _, err := c.client.Issues.ListByRepo(ctx, owner, name, &gh.IssueListByRepoOptions{
		State:       "closed",
		Labels:      []string{StackRetargetedLabel},
		Since:       stackRetargetNow().Add(-stackRetargetRecoverWindow),
		ListOptions: gh.ListOptions{PerPage: 100},
	})
	if err != nil {
		if c.logger != nil {
			c.logger.Warn("stack re-target: could not list closed re-targeted layers; retrying next pass", slog.String("repo", owner+"/"+name), slog.String("error", err.Error()))
		}
		return
	}
	for _, is := range issues {
		if !is.IsPullRequest() || !c.stackPRHiveOwned(owner+"/"+name, is.GetNumber(), safeGetLogin(is.GetUser())) {
			continue
		}
		comment, found, err := c.findOwnMarkerComment(ctx, owner, name, is.GetNumber(), stackRetargetMarkerPrefix)
		if err != nil {
			return
		}
		if !found || retargetReopenState(comment.GetBody()) != "pending" {
			continue
		}
		c.stacked.mu.Lock()
		if c.stacked.reopenPending == nil {
			c.stacked.reopenPending = map[string]int{}
		}
		c.stacked.reopenPending[c.retargetKey(owner, name, is.GetNumber())] = is.GetNumber()
		c.stacked.mu.Unlock()
	}
	c.stacked.mu.Lock()
	if c.stacked.reopenRecovered == nil {
		c.stacked.reopenRecovered = map[string]bool{}
	}
	c.stacked.reopenRecovered[repoKey] = true
	c.stacked.mu.Unlock()
}
