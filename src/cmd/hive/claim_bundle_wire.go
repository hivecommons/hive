package main

import (
	"context"
	"strings"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// issueClaimBundle is the claim-time correlation gate the GitHub client runs
// for a `claim` request (github.Client.SetIssueClaimBundle,
// hivecommons/hive#22416). The scheduler decides whether the claimed issue's
// work bundle is formable from its last actionable snapshot; the issue-claim
// ledger decides which members are free: an issue claimed by, or listed in a
// live kick to, anyone other than the claiming agent is not. Work already
// under way is never re-shaped: a claim the target already carries is a
// renewal (or will be refused), and a root the agent already holds means it
// is the bundle's holder claiming a child of its own package. A child held
// for another holder's bundle is refused (ClaimBundle.HeldFor). Both are
// resolved per call, since the client is configured before either exists.
func issueClaimBundle(sched func() *scheduler.Scheduler, ledger func() *claims.Ledger, org string) github.IssueClaimBundle {
	return func(_ context.Context, repo string, number int, agent string) (github.ClaimBundle, bool) {
		s := sched()
		agent = strings.TrimSpace(agent)
		if s == nil || number <= 0 || agent == "" {
			return github.ClaimBundle{}, false
		}
		var l *claims.Ledger
		if ledger != nil {
			l = ledger()
		}
		if _, held := ledgerClaimHolder(l, org, repo, number); held {
			return github.ClaimBundle{}, false
		}
		available := func(issue github.Issue) bool {
			holder, held := ledgerClaimHolder(l, org, issue.Repo, issue.Number)
			if !held {
				holder, held = ledgerListingHolder(l, org, issue.Repo, issue.Number)
			}
			return !held || strings.EqualFold(holder, agent)
		}
		bundle, ok := s.ClaimWorkPackage(agent, repo, number, available)
		if !ok {
			return github.ClaimBundle{}, false
		}
		if bundle.HeldFor != "" {
			return bundle, true
		}
		if bundle.Root != number {
			if _, held := ledgerClaimHolder(l, org, repo, bundle.Root); held {
				return github.ClaimBundle{}, false
			}
		}
		return bundle, true
	}
}

// ledgerClaimHolder is the live claim on repo#number: the holding agent (or
// the holder's display name for a non-agent claim).
func ledgerClaimHolder(l *claims.Ledger, org, repo string, number int) (string, bool) {
	if l == nil || number <= 0 {
		return "", false
	}
	c, ok := l.Lookup(repo, number)
	if !ok && org != "" && !strings.Contains(repo, "/") {
		c, ok = l.Lookup(qualifyClaimRepo(org, repo), number)
	}
	if !ok {
		return "", false
	}
	if c.HolderID != "" {
		return c.HolderID, true
	}
	return c.Holder, true
}

// ledgerListingHolder is the agent a live kick listed repo#number to.
func ledgerListingHolder(l *claims.Ledger, org, repo string, number int) (string, bool) {
	if l == nil || number <= 0 {
		return "", false
	}
	li, ok := l.Listed(repo, number)
	if !ok && org != "" && !strings.Contains(repo, "/") {
		li, ok = l.Listed(qualifyClaimRepo(org, repo), number)
	}
	if !ok {
		return "", false
	}
	return li.Holder, true
}

// claimBundleScheduler is the scheduler the claim-time correlation gate
// reads, resolved per call: the GitHub client is configured before it is
// built.
func (b *boot) claimBundleScheduler() *scheduler.Scheduler {
	return b.sched
}
