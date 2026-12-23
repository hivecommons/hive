package github

import (
	"context"

	"github.com/hivecommons/hive/pkg/stageengine"
)

// NeedsHumanAppliedByHive reports whether the newest `needs-human` on
// repo#number was applied by one of the hive's own accounts, read from the
// item's label events with the rule the `/hive approve` release uses
// (needsHumanOutcome). actor is the login that applied it, when one was found.
// A person's label, and a timeline that could not be read, both answer false:
// a caller that lifts only the hive's own hold must not lift what it cannot
// attribute (hivecommons/hive#26216).
func (c *Client) NeedsHumanAppliedByHive(ctx context.Context, repo string, number int) (byHive bool, actor string, err error) {
	if c == nil || c.client == nil {
		return false, "", ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	out := c.needsHumanOutcome(WithRESTCaller(ctx, "hive:adjudication_verdict"), owner, name, number, nil)
	return out.applier == stageengine.NeedsHumanApplierHive, out.actor, nil
}
