package github

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

// A hold with a condition the hive can check (hivecommons/hive#29024).
//
// `/hive hold <note>` puts the hive's hold label on, and only a person takes it
// off. Many such notes said when they end ("the hold comes off when #12
// merges"), and nothing read that: the item stayed held after #12 merged.
//
// `/hive hold until #12` is that condition in a form the hive reads. It is not a
// second kind of wait: it becomes the `blocked` label with a blocked-on marker,
// exactly what a worker's blocked report leaves, so the blocked sweeps
// (issue_blocked.go for issues, pr_blocked_depends_on.go for pull requests)
// stay the only place that decides whether a blocker still holds, follows one
// that was replaced, and lifts the block.

// holdUntilMarker sits beside the blocked-on markers of such a hold. On a pull
// request the sweep otherwise keeps a marker only while the description lists
// the same pull request under `Depends-on:`; this one stands by itself.
const holdUntilMarker = "<!-- hive:hold-until -->"

const holdUntilRefPattern = `(?:(?:issue|pr|pull request|change request)\s+)?(?:[a-z0-9_.-]+/[a-z0-9_.-]+)?#[1-9][0-9]*`

var (
	// holdUntilRE reads a condition at the very start of the note: "until",
	// "waits for" and the like, the items, and at most a word for "is done".
	// The condition must end there: "until #12 merges and legal agrees" says
	// more than the hive can check, so it does not match and stays a person's.
	holdUntilRE = regexp.MustCompile(`(?i)^(?:until|(?:wait|waits|waiting)\s+(?:for|on|until))\s+(` +
		holdUntilRefPattern + `(?:(?:\s*,\s*(?:and\s+)?|\s+and\s+)` + holdUntilRefPattern + `)*)` +
		`(?:\s+to\s+(?:merge|land|close|be\s+(?:merged|closed|done))|\s+(?:(?:is|are|has|have)\s+)?(?:merges?|merged|lands?|landed|closes?|closed|done))?` +
		`(?:\s*[.;:]\s*|\s+-\s+|,?\s+then\s+|\s*$)`)
	holdUntilRefRE = regexp.MustCompile(`(?i)([a-z0-9_.-]+/[a-z0-9_.-]+)?#([1-9][0-9]*)`)
)

// parseHoldUntil returns the items a hold note waits for, in order; nil when the
// note states no condition the hive can check.
func parseHoldUntil(repo, note string) []BlockedRef {
	m := holdUntilRE.FindStringSubmatch(strings.TrimSpace(note))
	if m == nil {
		return nil
	}
	var w BlockedWait
	for _, r := range holdUntilRefRE.FindAllStringSubmatch(m[1], -1) {
		n, err := strconv.Atoi(r[2])
		if err != nil {
			return nil
		}
		w.AddRef(repo, BlockedRef{Repo: r[1], Number: n})
	}
	return w.Refs
}

// holdUntilTargets resolves refs to blockers the blocked sweeps can follow.
// why says, for the reply, why the hold cannot lift itself; err is a read that
// may work on the next pass.
func (c *Client) holdUntilTargets(ctx context.Context, self BlockedRef, onPR bool, refs []BlockedRef) (blockers []blockedOnRef, why string, err error) {
	for _, r := range refs {
		if r.Number == self.Number && strings.EqualFold(r.Repo, self.Repo) {
			return nil, "it names this item itself", nil
		}
		owner, name := c.splitRepo(r.Repo)
		item, _, err := c.client.Issues.Get(ctx, owner, name, r.Number)
		if githubStatusError(err, http.StatusNotFound) || githubStatusError(err, http.StatusGone) {
			return nil, "Hive cannot read " + r.From(self.Repo), nil
		}
		if err != nil {
			return nil, "", fmt.Errorf("reading %s for /hive hold on %s: %w", r, self, err)
		}
		if onPR && !item.IsPullRequest() {
			return nil, r.From(self.Repo) + " is an issue, and a pull request can only wait for pull requests", nil
		}
		if item.IsPullRequest() && !onPR {
			// A held issue holds back the pull request that closes it, so this
			// hold would wait for something it prevents itself.
			own, err := c.PullRequestFixesIssue(ctx, r.Repo, r.Number, self.Repo, self.Number)
			if err != nil {
				return nil, "", fmt.Errorf("reading what %s closes for /hive hold on %s: %w", r, self, err)
			}
			if own {
				return nil, r.From(self.Repo) + " closes this issue, and it cannot merge while the issue is on hold. Remove the hold to let it merge", nil
			}
		}
		blockers = append(blockers, blockedOnRef{repo: r.Repo, number: r.Number, issue: !item.IsPullRequest()})
	}
	return blockers, "", nil
}

// holdIssueUntil turns a hold that is already on (label) into a wait for
// blockers. The hold label comes off only after `blocked` is on, so an attempt
// that fails half-way leaves the item held and the command unanswered, and the
// next pass repeats it. With mayUnpark a parked issue's question ends too, by the
// rules `/hive note` follows but without recording a direction: otherwise the
// hive would ask it again once the wait is over.
func (c *Client) holdIssueUntil(ctx context.Context, owner, repo string, issue *gh.Issue, candidate *gh.IssueComment, label, note string, blockers []blockedOnRef, mayUnpark bool) error {
	full, number := owner+"/"+repo, issue.GetNumber()
	actor := safeGetLogin(candidate.GetUser())
	labels := issueLabelNames(issue.Labels)
	parked := slices.ContainsFunc(c.parkingLabelsPresent(labels), func(l string) bool { return !strings.EqualFold(l, BlockedLabel) })
	if mayUnpark && parked {
		lift := c.hasNeedsHumanLabel(labels) && c.needsHumanOutcome(ctx, owner, repo, number, nil).lift
		if _, err := c.clearParkingLabels(ctx, owner, repo, number, labels, actor, lift, false); err != nil {
			return err
		}
	}
	if err := c.EnsureIssueLabel(ctx, full, BlockedLabel, BlockedLabelColor, BlockedLabelDescription); err != nil && c.logger != nil {
		c.logger.Warn("unpark: could not ensure the blocked label before /hive hold until", "repo", full, "issue", number, "error", err)
	}
	// Fresh: a `blocked` this hive put on and took off before is written again.
	if err := c.AddLabelsFresh(ctx, full, number, BlockedLabel); err != nil { // writeback:solicited follows a maintainer's `/hive hold until` command
		return fmt.Errorf("applying `%s` for /hive hold on %s#%d: %w", BlockedLabel, full, number, err)
	}
	// The plain `hold` label has other sources; one that was already there
	// before this command may be theirs and stays.
	kept := labelPresent(labels, label) && !strings.HasPrefix(label, HiveHoldLabelPrefix)
	if !kept {
		if err := c.RemoveLabelsFresh(ctx, full, number, label); err != nil { // writeback:solicited follows a maintainer's `/hive hold until` command
			return fmt.Errorf("replacing `%s` for /hive hold on %s#%d: %w", label, full, number, err)
		}
	}
	return c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), renderHoldUntilReply(full, actor, note, label, kept, blockers))
}

// renderHoldUntilReply records the hold. The markers in it are what the blocked
// sweeps read.
func renderHoldUntilReply(repo, actor, note, label string, kept bool, blockers []blockedOnRef) string {
	var b strings.Builder
	b.WriteString(holdUntilMarker + "\n")
	names := make([]string, 0, len(blockers))
	for _, r := range blockers {
		b.WriteString(r.marker() + "\n")
		names = append(names, BlockedRef{Repo: r.repo, Number: r.number}.From(repo))
	}
	// The note must not add a marker of its own under the hive's name.
	fmt.Fprintf(&b, "Held: @%s put this on hold - %s\n\nHive lifts this hold by itself once %s merged or closed. One that is closed in favour of another is followed to that one. Until then `%s` keeps agents off; removing it releases the item sooner.",
		actor, strings.ReplaceAll(note, "<", "&lt;"), holdUntilNames(names), BlockedLabel)
	if kept {
		fmt.Fprintf(&b, " `%s` was already here and stays until a person removes it.", label)
	}
	return b.String()
}

func holdUntilNames(names []string) string {
	if len(names) == 1 {
		return names[0] + " is"
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1] + " are all"
}

// holdUntilHint is added to the reply to a hold that names an item but that the
// hive cannot lift: how to write it so that it can. why is empty when the note
// is not in that form.
func holdUntilHint(note, why string) string {
	const form = "`/hive hold until #N` (or `until #N and owner/repo#M`) is a hold Hive lifts by itself once those are merged or closed."
	if why != "" {
		return " Hive cannot check this condition: " + why + ". " + form
	}
	if holdUntilRefRE.MatchString(note) {
		return " " + form
	}
	return ""
}

// blockedPRHoldTargets returns the pull requests a `/hive hold until` on this
// pull request waits for: the blocked-on markers of the newest such reply the
// hive wrote. A later hold's condition replaces an earlier one's.
func (c *Client) blockedPRHoldTargets(comments []*gh.IssueComment) []blockedPRTarget {
	for i := len(comments) - 1; i >= 0; i-- {
		if strings.Contains(comments[i].GetBody(), holdUntilMarker) && c.isHiveAccount(comments[i].GetUser()) {
			return blockedPRMarkedTargets(comments[i : i+1])
		}
	}
	return nil
}
