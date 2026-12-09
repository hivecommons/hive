package github

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/writeback"
)

// handleLandedStacks applies on_stack_merged to the constituents of every
// stack PR that was open last pass and is gone now. A stack closed without
// merging needs nothing: its constituents are simply no longer carried and
// return to the ordinary lanes this pass. A merged stack's constituents that
// are still open at the head it carried get the "Landed via #N" note and
// label, and are closed when the action is "close".
func (c *Client) handleLandedStacks(ctx context.Context, owner, name string, prev *stackRepoState, openHeads map[int]string, action string) {
	if c.client == nil {
		return
	}
	repo := owner + "/" + name
	stacks := make([]int, 0, len(prev.carries))
	for s := range prev.carries {
		if _, open := openHeads[s]; !open {
			stacks = append(stacks, s)
		}
	}
	sort.Ints(stacks)
	for _, s := range stacks {
		stackPR, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:stacked_prs"), owner, name, s)
		if err != nil {
			if c.logger != nil {
				c.logger.Warn("stacked PRs: could not read a stack PR that left the open list", slog.String("repo", repo), slog.Int("stack", s), slog.String("error", err.Error()))
			}
			continue
		}
		if !stackPR.GetMerged() {
			continue
		}
		for _, n := range prev.carries[s] {
			head, open := openHeads[n]
			if !open || !strings.EqualFold(head, prev.carried[n].HeadSHA) {
				// Closed already, or pushed since: the stack did not land
				// this head, so a person decides.
				continue
			}
			c.markLandedViaStack(ctx, owner, name, n, s, action)
		}
	}
}

func (c *Client) markLandedViaStack(ctx context.Context, owner, name string, number, stack int, action string) {
	repo := owner + "/" + name
	ctx = WithRESTCaller(ctx, "hive:stacked_prs")
	pr, _, err := c.client.PullRequests.Get(ctx, owner, name, number)
	if err != nil || pr == nil || !strings.EqualFold(pr.GetState(), "open") {
		return
	}
	item := c.sentinelWritebackItem(pr)
	body := fmt.Sprintf("%s#%d -->\nLanded via #%d: the stack PR that carried this PR's head (%s) merged.", stackLandedMarkerPrefix, stack, stack, shortHeadSHA(pr))
	if action == config.StackMergedClose {
		body += " Closing it, since its code is on the base now."
	}
	if d := c.WritebackAllowed(repo, item, writeback.KindSupersessionNotice, body); !d.Allowed {
		return
	}
	if err := c.EnsureIssueLabel(ctx, repo, StackLandedLabel, stackLandedLabelColor, stackLandedLabelDescription); err != nil && c.logger != nil {
		c.logger.Warn("stacked PRs: could not ensure label", slog.String("repo", repo), slog.String("error", err.Error()))
	}
	if !c.hasLandedViaStackComment(ctx, owner, name, number, stack) {
		if _, _, err := c.client.Issues.CreateComment(ctx, owner, name, number, &gh.IssueComment{Body: &body}); err != nil { // writeback:gated — WritebackAllowed(KindSupersessionNotice) consulted above
			if c.logger != nil {
				c.logger.Warn("stacked PRs: landed note failed", slog.String("repo", repo), slog.Int("pr", number), slog.String("error", err.Error()))
			}
			return
		}
	}
	if _, _, err := c.client.Issues.AddLabelsToIssue(ctx, owner, name, number, []string{StackLandedLabel}); err != nil && c.logger != nil { // writeback:gated — WritebackAllowed(KindSupersessionNotice) consulted above
		c.logger.Warn("stacked PRs: landed label failed", slog.String("repo", repo), slog.Int("pr", number), slog.String("error", err.Error()))
	}
	if action != config.StackMergedClose {
		return
	}
	if d := c.WritebackAllowed(repo, item, writeback.KindSupersessionClose, "close PR landed via stack"); !d.Allowed {
		return
	}
	closed := "closed"
	if _, _, err := c.client.Issues.Edit(ctx, owner, name, number, &gh.IssueRequest{State: &closed}); err != nil && c.logger != nil { // writeback:gated — WritebackAllowed(KindSupersessionClose) consulted above
		c.logger.Warn("stacked PRs: close failed", slog.String("repo", repo), slog.Int("pr", number), slog.String("error", err.Error()))
	}
}

func (c *Client) hasLandedViaStackComment(ctx context.Context, owner, name string, number, stack int) bool {
	marker := fmt.Sprintf("%s#%d -->", stackLandedMarkerPrefix, stack)
	comments, _, err := c.client.Issues.ListComments(ctx, owner, name, number, &gh.IssueListCommentsOptions{ListOptions: gh.ListOptions{PerPage: 100}})
	if err != nil {
		return false
	}
	for _, cm := range comments {
		if strings.Contains(cm.GetBody(), marker) {
			return true
		}
	}
	return false
}
