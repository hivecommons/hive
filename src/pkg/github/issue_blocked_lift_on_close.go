package github

import (
	"context"
	"strings"
	"sync"
)

// A block ends when its pull request does, not at the next sweep
// (hivecommons/hive#27827 still wore `blocked` minutes after #27822 merged).
//
// The sweep that lifts `blocked` runs every few minutes. It remembers which
// issue waits on which item, and the webhook that says a pull request merged or
// closed puts exactly those issues through the same pass at once.

// blockedWaits maps a blocked issue to the item it waits on, as the last sweep
// read it.
var blockedWaits = struct {
	sync.Mutex
	m map[string]blockedWaitEdge
}{m: map[string]blockedWaitEdge{}}

type blockedWaitEdge struct {
	repo   string
	number int
	on     string
}

func noteBlockedWait(t blockedIssueTarget, onRepo string, onNumber int, waits bool) {
	key := blockedOnSeenKey(t.repo, t.number)
	blockedWaits.Lock()
	defer blockedWaits.Unlock()
	if !waits || onNumber <= 0 {
		delete(blockedWaits.m, key)
		return
	}
	blockedWaits.m[key] = blockedWaitEdge{repo: t.repo, number: t.number, on: blockedOnSeenKey(onRepo, onNumber)}
}

func blockedWaitersOn(repo string, number int) []blockedWaitEdge {
	on := blockedOnSeenKey(repo, number)
	blockedWaits.Lock()
	defer blockedWaits.Unlock()
	var out []blockedWaitEdge
	for _, edge := range blockedWaits.m {
		if edge.on == on {
			out = append(out, edge)
		}
	}
	return out
}

// ReconcileBlockedOn puts every issue known to wait on repo#number, which just
// merged or closed, through the blocked sweep's own pass. An issue the sweep
// has not read yet is left to its next run.
func (c *Client) ReconcileBlockedOn(ctx context.Context, repo string, number int) BlockedIssueResult {
	if c == nil || c.client == nil {
		return BlockedIssueResult{}
	}
	owner, name := c.splitRepo(repo)
	waiters := blockedWaitersOn(owner+"/"+name, number)
	if len(waiters) == 0 {
		return BlockedIssueResult{}
	}
	var targets []blockedIssueTarget
	failed := 0
	for _, w := range waiters {
		wOwner, wName := c.splitRepo(w.repo)
		issue, _, err := c.client.Issues.Get(ctx, wOwner, wName, w.number)
		if err != nil {
			failed++
			continue
		}
		labels := issueLabelNames(issue.Labels)
		if !strings.EqualFold(issue.GetState(), "open") || !hasBlockedLabel(labels) {
			continue
		}
		// GitHub's own "blocked by" links count too: an issue with one still
		// open is not lifted.
		links, err := c.fetchBlockedBy(ctx, wOwner, wName, w.number)
		if err != nil {
			failed++
			continue
		}
		open := 0
		for _, link := range links {
			if strings.EqualFold(link.State, "open") {
				open++
			}
		}
		targets = append(targets, blockedTargetOf(w.repo, issue, labels, open))
	}
	res := c.reconcileBlockedTargets(ctx, targets, c.logger)
	res.Errors += failed
	return res
}
