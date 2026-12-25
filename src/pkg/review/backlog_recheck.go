package review

import (
	"fmt"
	"strings"
)

// BacklogItem is an open review-backlog item blocked on the PR under review
// (`<!-- hive:blocked-on pr=... -->` plus its `Fingerprint:`): a finding an
// earlier review of this PR filed out of its scope. A re-review re-checks it
// at the new head the way it re-checks the PR's own earlier findings
// (hivecommons/hive#23071).
type BacklogItem struct {
	// Number is the GitHub issue number; 0 for other destinations, which
	// carry Key (e.g. a Linear identifier) instead.
	Number      int
	Key         string
	Fingerprint string
	File        string
	Title       string
}

// Ref is how the prompt names the item: "#N" for an issue, else its key.
func (i BacklogItem) Ref() string {
	if i.Number > 0 {
		return fmt.Sprintf("#%d", i.Number)
	}
	return strings.TrimSpace(i.Key)
}

// Backlog re-check statuses a reviewer may report.
const (
	BacklogRecheckFixed        = "fixed"
	BacklogRecheckStillPresent = "still_present"
)

// BacklogRecheck is a reviewer's call on one BacklogItem at the reviewed
// head. The relay closes an item reported fixed once the PR merges, even
// when the finding's file is still on the base; anything else leaves the
// item to the merge-time self-check as before.
type BacklogRecheck struct {
	Fingerprint string `json:"fingerprint"`
	Item        int    `json:"item,omitempty"`
	Status      string `json:"status"`
	// Note is the reviewer's one line on what it read, quoted on the item.
	Note string `json:"note,omitempty"`
}

// backlogRecheckSection lists the backlog items blocked on this PR and asks
// the reviewer to report each one fixed or still present at this head.
func backlogRecheckSection(pr PullRequest) string {
	if len(pr.BlockedBacklog) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nBACKLOG ITEMS BLOCKED ON THIS PR. An earlier review of this PR filed these out-of-scope findings as backlog items, and they wait on this PR. Re-check each one at this head, the same way you re-check earlier findings:\n")
	for _, it := range pr.BlockedBacklog {
		fp := strings.TrimSpace(it.Fingerprint)
		if fp == "" {
			continue
		}
		loc := strings.TrimSpace(it.File)
		if loc == "" {
			loc = "no file recorded"
		}
		title := strings.TrimSpace(it.Title)
		if ref := it.Ref(); ref != "" {
			fmt.Fprintf(&b, "  - %s fingerprint %s (%s): %s\n", ref, fp, loc, title)
		} else {
			fmt.Fprintf(&b, "  - fingerprint %s (%s): %s\n", fp, loc, title)
		}
	}
	fmt.Fprintf(&b, "Add \"backlog_rechecks\" to your JSON report (once, on one report object when you return several): one object per item above, {\"fingerprint\": \"<fingerprint, verbatim>\", \"item\": <issue number, if any>, \"status\": \"%s|%s\", \"note\": \"<one line citing the code you read at this head>\"}. Say %s only when you read the code at this head and the finding no longer holds; when unsure, say %s or leave the item out. Always give the fingerprint: a %s call with only an item number is ignored when several findings share that item. These items are not findings of this review: do not list them under findings.\n", BacklogRecheckFixed, BacklogRecheckStillPresent, BacklogRecheckFixed, BacklogRecheckStillPresent, BacklogRecheckFixed)
	return b.String()
}
