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
		if err != nil {
			// A read GitHub will not reconsider — not just a missing item,
			// but a refusal like 403 no-access, as the successor path reads
			// it (blockedSuccessorRefused) — cannot become a wait: the
			// command would retry for ever and the maintainer's hold never
			// land. It takes the plain-hold path with the hint instead.
			// A rate limit or a 5xx may pass, so it stays an error.
			if blockedSuccessorRefused(err) {
				return nil, "Hive cannot read " + r.From(self.Repo), nil
			}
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
	if why, cycle := c.holdUntilCycle(ctx, self, refs); cycle {
		return nil, why, nil
	}
	return blockers, "", nil
}

// holdUntilCycleMaxHops bounds the walk holdUntilCycle makes, as the successor
// chain's three-replacement cap does: a longer wait-of-waits than this is read
// as no cycle, and the command proceeds.
const holdUntilCycleMaxHops = 5

// holdUntilCycle reports whether the refs a `/hive hold until` names already
// wait, through the hive's own hold-until replies standing on them, for the
// held item itself: `/hive hold until #B` on A while B holds until #A leaves
// both carrying `blocked` on an item that is open by construction, so neither
// hold could ever lift, each under a reply that promises the opposite. The
// command refuses such a condition like the others it cannot follow. A reply
// the hive already lifted (an unblocked note postdates it) names nothing, a
// read that fails ends that branch of the walk, and only a reply the hive
// itself wrote is followed, as everywhere else the marker is read.
func (c *Client) holdUntilCycle(ctx context.Context, self BlockedRef, refs []BlockedRef) (string, bool) {
	seen := map[string]bool{}
	queue := refs
	for hop := 0; hop < holdUntilCycleMaxHops && len(queue) > 0; hop++ {
		var next []BlockedRef
		for _, r := range queue {
			if r.Number == self.Number && strings.EqualFold(r.Repo, self.Repo) {
				return "a hold there already waits for this item, so neither could ever lift", true
			}
			key := strings.ToLower(r.Repo) + "#" + strconv.Itoa(r.Number)
			if seen[key] {
				continue
			}
			seen[key] = true
			owner, name := c.splitRepo(r.Repo)
			comments, err := c.listIssueComments(ctx, owner, name, r.Number)
			if err != nil {
				continue
			}
			if i := c.holdUntilReply(comments); i >= 0 && !c.holdUntilEnded(comments, i) {
				for _, b := range parseBlockedOnRefs(comments[i].GetBody()) {
					next = append(next, BlockedRef{Repo: b.repo, Number: b.number})
				}
			}
		}
		queue = next
	}
	return "", false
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
	// Fresh: a `blocked` this hive put on and took off before is written
	// again. Not through the stage-label write-back gate, though: that gate
	// governs writes the hive initiates itself, and its PR rules ask one
	// level more than the verdict label that carried the command — on a
	// repository at that level `blocked` would never land and the hold
	// label never come off, under a reply that says the hive lifts it: the
	// stale hold of #29024 again. The plain-hold add that opened this
	// command (holdIssueByCommand) is ungated for the same reason.
	if err := c.holdUntilAddLabel(ctx, full, number, BlockedLabel); err != nil { // writeback:solicited follows a maintainer's `/hive hold until` command
		return fmt.Errorf("applying `%s` for /hive hold on %s#%d: %w", BlockedLabel, full, number, err)
	}
	// The hold label has other sources; one that was already there before
	// this command may be theirs and stays — the prefixed hive-pause label
	// too, which a person can apply by hand in the GitHub UI. The hive's own
	// write does not count as already there — it is what an earlier,
	// half-failed attempt of this same command, or the dashboard hold that
	// opened it, left behind — and neither the plain label (no hive id
	// configured, no prefix to tell the two apart) nor the prefix alone says
	// whose it is, so the item's label events are read back.
	kept := labelPresent(labels, label)
	if kept {
		hiveApplied, err := c.holdLabelHiveApplied(ctx, owner, repo, number, label)
		if err != nil {
			return err
		}
		kept = !hiveApplied
	}
	if !kept {
		if err := c.holdUntilRemoveLabel(ctx, full, number, label); err != nil { // writeback:solicited follows a maintainer's `/hive hold until` command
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
// hive wrote that it has not since lifted (holdUntilEnded). A later hold's
// condition replaces an earlier one's, and an ended hold lists nothing.
func (c *Client) blockedPRHoldTargets(comments []*gh.IssueComment) []blockedPRTarget {
	if i := c.holdUntilReply(comments); i >= 0 && !c.holdUntilEnded(comments, i) {
		return blockedPRMarkedTargets(comments[i : i+1])
	}
	return nil
}

// holdUntilReply returns the index of the newest comment carrying
// holdUntilMarker that the hive itself wrote, or -1 when there is none. Only
// the hive's own reply counts: the marker pasted by any other account names
// nothing (the issue-side sweep reads it the same way, blockedSweepComments).
func (c *Client) holdUntilReply(comments []*gh.IssueComment) int {
	for i := len(comments) - 1; i >= 0; i-- {
		if strings.Contains(comments[i].GetBody(), holdUntilMarker) && c.isHiveAccount(comments[i].GetUser()) {
			return i
		}
	}
	return -1
}

// holdUntilEnded reports whether the hold the hive's hold-until reply at
// comments[i] recorded has since been lifted: an unblocked note the hive
// itself posted after that reply. The reply stays on the item for ever —
// nothing retires it — so a reader that narrowed the item's comments to it
// (blockedSweepComments) must stop once the hold is over, or a later block a
// relay or a person's marker carries would lose to the ended hold's
// already-settled blockers and be lifted again on every pass. Only the hive's
// own note counts, like the reply itself: one pasted by any other account
// ends nothing.
func (c *Client) holdUntilEnded(comments []*gh.IssueComment, i int) bool {
	for _, cm := range comments[i+1:] {
		if cm != nil && strings.Contains(cm.GetBody(), blockedUnblockedMarker) && c.isHiveAccount(cm.GetUser()) {
			return true
		}
	}
	return false
}

// holdUntilAddLabel adds label to repo#number unless a fresh read already
// carries it, and holdUntilRemoveLabel removes it unless the read already
// lacks it. Both journal the write against that read, so a label this hive
// put on and took off before is written again, and neither goes through the
// stage-label write-back gate: they answer a maintainer's command, like the
// plain-hold add in holdIssueByCommand (see holdIssueUntil).
func (c *Client) holdUntilAddLabel(ctx context.Context, repo string, number int, label string) error {
	fresh, observed, err := c.holdUntilLabelState(ctx, repo, number)
	if err != nil {
		return err
	}
	if issueHasLabel(fresh, label) {
		return nil
	}
	return c.addLabelsObserved(ctx, repo, number, []string{label}, observed)
}

func (c *Client) holdUntilRemoveLabel(ctx context.Context, repo string, number int, label string) error {
	fresh, observed, err := c.holdUntilLabelState(ctx, repo, number)
	if err != nil {
		return err
	}
	if !issueHasLabel(fresh, label) {
		return nil
	}
	return c.removeLabelObserved(ctx, repo, number, label, observed)
}

// holdUntilLabelState re-reads one item's labels and the updated_at its
// writes are journaled against (see addLabelsObserved).
func (c *Client) holdUntilLabelState(ctx context.Context, repo string, number int) ([]string, string, error) {
	if c == nil || c.client == nil {
		return nil, "", ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	issue, _, err := c.client.Issues.Get(ctx, owner, name, number)
	if err != nil {
		return nil, "", err
	}
	return extractLabels(issue.Labels), observedState(issue.GetUpdatedAt().Time), nil
}

// holdLabelHiveApplied reports whether the newest labeled/unlabeled event of
// label on repo#number is a labeled event by one of the hive's own accounts.
// A plain `hold` the hive applied — answering this very command on an
// earlier, half-failed pass — is not one that "was already there": left on,
// it would keep the item held after the wait ends, and in the no-hive-id
// configuration, where the hive's hold label is the plain `hold`, no prefix
// tells the two apart. The prefixed hive-pause label is decided the same
// way: it is normally the hive's, but a person can apply it by hand in the
// GitHub UI, and only its label event says whose it is. An unlabel, a
// person's or another bot's label, or no event at all leaves the question
// open, and the caller keeps the label; an events list that is not there
// (the item gone, its events unreadable) is no event at all, not a failure
// to retry — a read that merely failed stays an error.
func (c *Client) holdLabelHiveApplied(ctx context.Context, owner, repo string, number int, label string) (bool, error) {
	opts := &gh.ListOptions{PerPage: 100}
	var latest *gh.IssueEvent
	for {
		events, resp, err := c.client.Issues.ListIssueEvents(ctx, owner, repo, number, opts)
		if err != nil {
			if githubStatusError(err, http.StatusNotFound) || githubStatusError(err, http.StatusGone) {
				return false, nil
			}
			return false, fmt.Errorf("listing issue events for %s/%s#%d: %w", owner, repo, number, err)
		}
		for _, ev := range events {
			if ev == nil || (ev.GetEvent() != "labeled" && ev.GetEvent() != "unlabeled") {
				continue
			}
			if !strings.EqualFold(strings.TrimSpace(ev.GetLabel().GetName()), label) {
				continue
			}
			if latest == nil || ev.GetCreatedAt().After(latest.GetCreatedAt().Time) {
				latest = ev
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return latest != nil && latest.GetEvent() == "labeled" && c.IsOwnAccountLogin(safeGetLogin(latest.GetActor())), nil
}
