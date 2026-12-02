package github

import (
	"context"
	"fmt"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/stageengine"
)

// The stage engine records a whose-turn label a person removed so it stays
// off until the item's state or head changes (hivecommons/hive#20979).
// Comparing label reads cannot tell a maintainer's removal from a bot's, so
// the reconciler asks this client who the item's timeline attributes the
// removal to: the actor of the newest `unlabeled` event for that label. The
// read uses the same client and permissions as the rest of the sweep (the
// timeline endpoint the hard-suppress reconcile already reads), so it widens
// no privilege. A failed or empty read is reported to the caller, which
// records the removal without an actor rather than failing the pass.

// stickyRemovalActor resolves the actor of the newest `unlabeled` timeline
// event for label on the item, marking `[bot]` identities (which includes
// the hive's own App login) as automation.
func (c *Client) stickyRemovalActor(ctx context.Context, ref stageengine.Ref, label string) (stageengine.RemovalActor, error) {
	if c == nil || c.client == nil {
		return stageengine.RemovalActor{}, nil
	}
	opts := &gh.ListOptions{PerPage: 100}
	var latest *gh.Timeline
	for {
		events, resp, err := c.client.Issues.ListIssueTimeline(ctx, ref.Owner, ref.Repo, ref.Number, opts)
		if err != nil {
			return stageengine.RemovalActor{}, fmt.Errorf("listing timeline for %s/%s#%d: %w", ref.Owner, ref.Repo, ref.Number, err)
		}
		for _, event := range events {
			if event == nil || !strings.EqualFold(event.GetEvent(), "unlabeled") {
				continue
			}
			if !strings.EqualFold(event.GetLabel().GetName(), label) {
				continue
			}
			if latest == nil {
				latest = event
				continue
			}
			if at, prev := event.GetCreatedAt(), latest.GetCreatedAt(); at != nil && (prev == nil || at.After(prev.Time)) {
				latest = event
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	if latest == nil {
		return stageengine.RemovalActor{}, nil
	}
	login := safeGetLogin(latest.GetActor())
	if login == "" {
		return stageengine.RemovalActor{}, nil
	}
	return stageengine.RemovalActor{Login: login, Bot: c.isAutomationLogin(login)}, nil
}

// isAutomationLogin reports whether login is a bot identity: a `[bot]`
// account (every GitHub App, including this client's own appBotLogin) or the
// configured reviewer bot.
func (c *Client) isAutomationLogin(login string) bool {
	login = strings.TrimSpace(login)
	if login == "" {
		return false
	}
	if strings.HasSuffix(strings.ToLower(login), "[bot]") {
		return true
	}
	if c.appBotLogin != "" && strings.EqualFold(login, c.appBotLogin) {
		return true
	}
	return c.isReviewerLogin(login)
}
