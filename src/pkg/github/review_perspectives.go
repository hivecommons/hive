package github

import (
	"github.com/hivecommons/hive/pkg/review"
)

// The relay's perspective state: which review perspectives a verdict may name,
// hive-wide and per repository. These methods live in their own file because
// client.go is pinned by the file-size ratchet and may not grow (#29117,
// hivecommons/hive#28661).

// SetPerspectives tells the relay which review perspectives this hive defines,
// so a verdict claiming anything else is refused.
//
// The relay is where an agent-supplied verdict crosses into hive state, so it
// must judge names against what this hive actually reviews with rather than a
// compiled-in list — otherwise a hive that adds its own perspective would have
// every verdict for it rejected as unknown, and a hive that removed one would
// still accept verdicts nothing asked for.
func (c *Client) SetPerspectives(set review.PerspectiveSet) {
	if c == nil {
		return
	}
	c.perspectives = set
}

// SetPerspectivesFor tells the relay which review perspectives each
// repository's workflow defines, falling back to SetPerspectives when unset.
func (c *Client) SetPerspectivesFor(fn func(repo string) review.PerspectiveSet) {
	if c == nil {
		return
	}
	c.perspectivesFor = fn
}

// perspectivesForRepo resolves the set one repository's verdicts are judged
// against: the per-repository hook when wired, otherwise the hive-wide set.
func (c *Client) perspectivesForRepo(repo string) review.PerspectiveSet {
	if c != nil && c.perspectivesFor != nil {
		return c.perspectivesFor(repo)
	}
	if c != nil {
		return c.perspectives
	}
	return review.PerspectiveSet{}
}
