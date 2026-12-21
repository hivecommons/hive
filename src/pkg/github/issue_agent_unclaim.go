package github

import "regexp"

// IssueClaimRelease drops the live claim agent itself holds on an issue and
// reports whether it did. It must leave every other holder's claim alone: a
// person's, a contributor's, or another agent's (hivecommons/hive#25645).
type IssueClaimRelease func(repo string, number int, agent string) bool

// agentUnclaimLine matches a line of an agent's comment that is, or ends
// with, the `/unclaim` command. A quoted line ("> /unclaim") and a mention in
// the middle of a sentence or in backticks do not match. The optional
// backslash accepts text that was already escaped.
var agentUnclaimLine = regexp.MustCompile(`(?im)^(?:[^>\n][^\n]*\s)?\\?/unclaim[ \t]*\r?$`)

// SetIssueClaimRelease installs the ledger-backed release that a relayed
// agent comment carrying `/unclaim` runs. nil turns it off.
func (c *Client) SetIssueClaimRelease(fn IssueClaimRelease) {
	if c == nil {
		return
	}
	c.issueClaimRelease = fn
}
