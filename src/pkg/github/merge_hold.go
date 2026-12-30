package github

import (
	"fmt"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

// A hold stops every merge (hivecommons/hive#28402).
//
// Each lane reads the labels when it evaluates a pull request, and the
// merge-request relay read none: hivecommons/hivecommons.github.io#652 was
// merged five minutes after somebody put `do-not-merge/hold` on it, on a
// request written before that. The labels are therefore read once more from
// GitHub as the last thing before a merge call, on every path.

// MergeHoldError refuses a merge because of a hold label.
type MergeHoldError struct {
	Label  string
	Number int
}

func (e *MergeHoldError) Error() string {
	return fmt.Sprintf("#%d is on hold: it carries the `%s` label, and nothing merges it until that label is taken off", e.Number, e.Label)
}

// IsDoNotMergeLabel reports `do-not-merge` and every `do-not-merge/<why>`.
func IsDoNotMergeLabel(label string) bool {
	l := strings.ToLower(strings.TrimSpace(label))
	return l == "do-not-merge" || strings.HasPrefix(l, "do-not-merge/")
}

// MergeHoldLabel returns the first of labels that holds a merge: a hold, the
// do-not-merge family, this hive's own hive-pause label or one of its gate
// labels. "" when none does. byPerson leaves the gate labels out: they wait for
// a person to look, and that person is the one merging. The sentinel and
// reporter-trust labels have gates of their own.
func (c *Client) MergeHoldLabel(labels []string, byPerson bool) string {
	var pauses []string
	if c != nil {
		c.holdLabelsMu.RLock()
		for _, l := range c.holdLabels {
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(l)), HiveHoldLabelPrefix) {
				pauses = append(pauses, l)
			}
		}
		c.holdLabelsMu.RUnlock()
	}
	for _, l := range labels {
		if IsHiveGateLabel(l) {
			if byPerson {
				continue
			}
			return strings.TrimSpace(l)
		}
		if IsDoNotMergeLabel(l) || HasHoldLabelWith([]string{l}, pauses) {
			return strings.TrimSpace(l)
		}
	}
	return ""
}

// MergeHoldRefusal is the *MergeHoldError for pr as GitHub has it, nil when
// nothing holds it.
func (c *Client) MergeHoldRefusal(pr *gh.PullRequest, byPerson bool) error {
	if label := c.MergeHoldLabel(ExtractPRLabels(pr.Labels), byPerson); label != "" {
		return &MergeHoldError{Label: label, Number: pr.GetNumber()}
	}
	return nil
}
