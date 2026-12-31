package github

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/advisory"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/writeback"
)

// The Flow panel's Start a fix button (hivecommons/hive#28743): the click
// path beside the shared-CI sweep. EnsureSharedCIIssue is the sweep's
// per-cluster filing without the sweep's pacing, and OpenSharedCITracker
// reads back what the sweep (or a click) remembers, so the panel knows a
// fix is under way without a GitHub call.

// SharedCIIssueLane is the lane the tracking issue is routed to: CI is
// the ci-maintainer's work. The Flow panel's Start a fix button kicks
// the agent of this lane.
const SharedCIIssueLane = "ci-maintainer"

// sharedCIIssueLabels are applied to a new tracking issue, by the sweep or
// by a click.
var sharedCIIssueLabels = []string{config.AgentLaneLabel(SharedCIIssueLane), "kind/bug"}

// SharedCIIssueEnsureResult is what one EnsureSharedCIIssue call left: the
// tracking issue the cluster now has (0 when none), what the call did with
// it, and — when nothing was filed — why.
type SharedCIIssueEnsureResult struct {
	// Issue is the tracking issue after the call, 0 when none exists.
	Issue int
	// URL is that issue's page, "" when unknown.
	URL string
	// Action is "filed" (a new issue was created), "updated" (an issue this
	// sweep owns was brought up to date), "reused" (an open tracker was
	// found and needed no change, or another check's open tracker already
	// covers these pull requests) or "not-filed" (a gate refused).
	Action string
	// Note says why nothing was filed, when Action is "not-filed".
	Note string
}

// EnsureSharedCIIssue files or reuses the `[shared-ci]` tracking issue for
// one cluster, on a person's click from the Flow panel's Start a fix button
// (hivecommons/hive#28743). It is the sweep's per-cluster path without the
// sweep's pacing: a click is a person's deliberate ask, so the cluster needs
// no settling and no minimum of pull requests — a check red on the base
// branch is shared on the base's own evidence. Every gate the sweep keeps
// still holds: an open tracker is reused and updated rather than
// duplicated, an incident someone else opened is left alone, a check whose
// pull requests another check's open tracker already covers is folded into
// it, a recently closed incident is not re-filed, and the writeback gate is
// consulted. err is set only when a lookup failed and nothing could be
// decided.
func (c *Client) EnsureSharedCIIssue(ctx context.Context, cl SharedCICluster) (*SharedCIIssueEnsureResult, error) {
	if c == nil || c.client == nil {
		return nil, ErrNoGitHubClient
	}
	if strings.TrimSpace(cl.Check) == "" || strings.TrimSpace(cl.Repo) == "" {
		return nil, fmt.Errorf("shared-ci issue: a cluster needs a repository and a check")
	}
	ctx = WithRESTCaller(ctx, "hive:shared_ci_issues")
	owner, name := c.splitRepo(cl.Repo)
	open, err := c.openSharedCIIncidentIssues(ctx, owner, name)
	if err != nil {
		return nil, err
	}
	body := advisory.NeutralizeMentions(RenderSharedCIIssueBody(cl))
	if existing := open[strings.ToLower(cl.Check)]; existing != nil {
		ev, _, err := c.updateSharedCIIssue(ctx, cl, existing, body)
		if err != nil {
			return &SharedCIIssueEnsureResult{Issue: existing.GetNumber(), URL: existing.GetHTMLURL(), Action: "updated"}, err
		}
		// An incident someone else opened is theirs: never edited, never
		// duplicated.
		if !c.sharedCIIssueOwned(existing) {
			return &SharedCIIssueEnsureResult{Issue: existing.GetNumber(), URL: existing.GetHTMLURL(), Action: "reused",
				Note: "an incident someone else opened already tracks it, so the hive leaves it alone"}, nil
		}
		// Remember it as the sweep would, so the panel hides the button on
		// the next refresh instead of waiting for the sweep's next pass.
		c.rememberSharedCITracker(sharedCIOwnedTracker{repo: strings.ToLower(owner + "/" + name), check: strings.ToLower(cl.Check), issue: existing.GetNumber(), prs: sharedCIIssueListedPRs(existing.GetBody())})
		if ev != nil {
			return &SharedCIIssueEnsureResult{Issue: existing.GetNumber(), URL: existing.GetHTMLURL(), Action: ev.Action}, nil
		}
		return &SharedCIIssueEnsureResult{Issue: existing.GetNumber(), URL: existing.GetHTMLURL(), Action: "reused"}, nil
	}
	if n := sharedCIOverlappingIncident(open, cl); n != 0 {
		return &SharedCIIssueEnsureResult{Issue: n, Action: "reused",
			Note: "another check's open incident already lists these pull requests"}, nil
	}
	if recent, err := c.sharedCIIssueRecentlyClosed(ctx, owner, name, cl.Check, cl.Signature, time.Now()); err != nil {
		return nil, err
	} else if recent {
		return &SharedCIIssueEnsureResult{Action: "not-filed",
			Note: "an incident for this check was closed recently, so the hive does not file another"}, nil
	}
	title := SharedCIIssueTitle(cl.Check, owner+"/"+name)
	if d := c.WritebackAllowed(cl.Repo, writeback.Item{HiveAuthored: true}, writeback.KindIssueFile, title); !d.Allowed {
		return &SharedCIIssueEnsureResult{Action: "not-filed", Note: "the repository's settings refuse issue filing by the hive"}, nil
	}
	created, err := c.CreateIssue(ctx, CreateIssueRequest{Repo: owner + "/" + name, Title: title, Body: body, Labels: sharedCIIssueLabels, Origin: config.OriginSourceGovernor}) // writeback:gated, WritebackAllowed consulted above
	if err != nil {
		return nil, err
	}
	if created.AlreadyExisted || created.Consolidated || created.RejectedTwin {
		// An open twin already tracks it, or a maintainer rejected the same
		// finding: nothing new was filed.
		return &SharedCIIssueEnsureResult{Issue: created.Number, URL: created.URL, Action: "reused"}, nil
	}
	if cl.Main != nil {
		c.redMainTracker().SetTrackingIssue(c.redMainRepoKey(cl.Repo), cl.Main.Check, created.Number)
	}
	// Remember it as the sweep would, so the panel hides the button on the
	// next refresh instead of waiting for the sweep's next pass.
	prs := make(map[int]bool, len(cl.PRs))
	for _, n := range cl.PRs {
		prs[n] = true
	}
	c.rememberSharedCITracker(sharedCIOwnedTracker{repo: strings.ToLower(owner + "/" + name), check: strings.ToLower(cl.Check), issue: created.Number, prs: prs})
	c.logger.Info("shared-ci issues: tracking issue filed on a person's click", "repo", owner+"/"+name, "check", cl.Check, "issue", created.Number, "prs", len(cl.PRs))
	return &SharedCIIssueEnsureResult{Issue: created.Number, URL: created.URL, Action: "filed"}, nil
}

// rememberSharedCITracker upserts one open tracker into the client's memory
// (see rememberSharedCITrackers for the shape). The sweep replaces the whole
// memory each pass; this keeps one a person's click just filed or updated
// readable until then, so the Flow panel knows a fix is under way at once.
func (c *Client) rememberSharedCITracker(t sharedCIOwnedTracker) {
	c.sharedCITrackersMu.Lock()
	defer c.sharedCITrackersMu.Unlock()
	for i, prev := range c.sharedCITrackers {
		if prev.repo == t.repo && prev.check == t.check {
			c.sharedCITrackers[i] = t
			return
		}
	}
	c.sharedCITrackers = append(c.sharedCITrackers, t)
}

// OpenSharedCITracker reports the open `[shared-ci]` tracking issue this
// sweep remembers for repo's check ("owner/repo", matched without case),
// 0 when none is open or nothing was read yet. The Flow panel reads it to
// know a fix is already under way before the red-main breaker trips
// (hivecommons/hive#28743); it makes no GitHub call.
func (c *Client) OpenSharedCITracker(repo, check string) int {
	if c == nil {
		return 0
	}
	key := strings.ToLower(strings.TrimSpace(repo))
	owner, name := c.splitRepo(key)
	if owner != "" {
		key = owner + "/" + name
	}
	check = strings.ToLower(strings.TrimSpace(check))
	c.sharedCITrackersMu.RLock()
	defer c.sharedCITrackersMu.RUnlock()
	for _, t := range c.sharedCITrackers {
		if t.repo == key && t.check == check {
			return t.issue
		}
	}
	return 0
}
