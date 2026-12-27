package github

// Blocked remainder of a partially addressed issue (hivecommons/hive#22571).
//
// A hive/partially-addressed issue stays in the actionable pool for its
// remainder. When that remainder can only land after other open work, the
// issue is not workable either: projectbluefin/media-writer#325's merged PR
// said its remaining hunks "remain until the blocked stage 4 engine (#224)
// and dialog (#226) land", the hive's verification note said the same, and
// the issue still sat at stage/010-actionable, so contributor after
// contributor claimed it and reported nothing to do.
//
// The task-list sweep already reads that remainder (the merged PR's
// remainder section and, here, the newest trusted partial verification
// note). When a sentence of it says the remainder waits on named issues or
// pull requests ("until #224 lands", "once #226 merges", "depends on #N",
// "arrives with #N") and at least one of them is open, the sweep puts the
// existing `blocked` signal on the issue: the `blocked` label plus one comment
// carrying a `<!-- hive:blocked-on issue=… -->` (or `pr=…`) marker per open
// blocker. ReconcileBlockedIssues then holds it while any is open and lifts
// it, with the usual unblocked note, once all of them are settled.
//
// People win: once any comment on the issue names a blocker with a
// blocked-on marker (a person's or the hive's own earlier placement), the
// sweep places nothing more, so a person who removes the hive's `blocked`
// is not overruled on the next cycle.

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/writeback"
)

// partialRemainderBlockedMarker tags the comment this sweep posts when it
// blocks a partially addressed issue on its remainder's dependencies.
const partialRemainderBlockedMarker = "<!-- hive:partial-remainder-blocked -->"

// partialRemainderMaxLookups bounds the blocker lookups spent on one issue.
const partialRemainderMaxLookups = 6

// remainderDependsRE matches wording that says the remainder can only land
// after something else: "until #224 lands", "once #226 merges", "after #N",
// "depends on #N", "blocked on/by #N", "waits on/for #N", "arrives with #N".
var remainderDependsRE = regexp.MustCompile(`(?i)\b(?:until|once|after|depends?\s+on|dependent\s+on|blocked\s+(?:on|by)|wait(?:s|ing)?\s+(?:on|for)|arrives?\s+with)\b`)

// remainderSentenceSplitRE splits remainder prose into sentences and lines,
// so a dependency word only claims the references next to it.
var remainderSentenceSplitRE = regexp.MustCompile(`\n+|[.;!?](?:\s+|$)`)

// remainderCodeSpanRE strips inline code spans, which name paths and
// commands rather than dependencies.
var remainderCodeSpanRE = regexp.MustCompile("`[^`\n]*`")

// remainderBlockerRefs returns, in order and de-duplicated, the issue or PR
// references the remainder text says it waits on. A reference to the issue
// itself or to one of skip (the merged PRs that addressed it) is dropped.
func remainderBlockerRefs(text, repo string, number int, skip map[int]bool) []VerdictBlocker {
	text = remainderCodeSpanRE.ReplaceAllString(verificationMarkerRe.ReplaceAllString(text, ""), "")
	seen := map[string]bool{}
	var out []VerdictBlocker
	for _, sentence := range remainderSentenceSplitRE.Split(text, -1) {
		if !remainderDependsRE.MatchString(sentence) {
			continue
		}
		for _, m := range verdictBlockerRefRE.FindAllStringSubmatch(sentence, -1) {
			var ref VerdictBlocker
			var num string
			switch {
			case m[1] != "":
				ref.Repo, num = m[1], m[2]
			case m[3] != "":
				ref.Repo, num = m[3], m[4]
			default:
				ref.Repo, num = repo, m[5]
			}
			n, err := strconv.Atoi(num)
			if err != nil || n <= 0 {
				continue
			}
			ref.Number = n
			sameRepo := strings.EqualFold(ref.Repo, repo)
			if sameRepo && (n == number || skip[n]) {
				continue
			}
			key := strings.ToLower(ref.String())
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, ref)
		}
	}
	return out
}

// latestPartialVerificationNote returns the newest trusted comment carrying a
// `<!-- hive:verification verdict=partial … -->` marker, or "".
func (c *Client) latestPartialVerificationNote(comments []*gh.IssueComment) string {
	var body string
	var at int64
	for _, cm := range comments {
		if cm == nil || !c.markerAuthorTrusted(cm.GetUser()) {
			continue
		}
		partial := false
		for _, v := range parseVerificationMarkers(cm.GetBody()) {
			if v.Verdict == VerificationVerdictPartial {
				partial = true
			}
		}
		if !partial {
			continue
		}
		if ts := cm.GetCreatedAt().Unix(); body == "" || ts >= at {
			body, at = cm.GetBody(), ts
		}
	}
	return body
}

// commentsCarryBlockedOnMarker reports whether any comment already carries a
// blocked-on marker of any form.
func commentsCarryBlockedOnMarker(comments []*gh.IssueComment) bool {
	for _, cm := range comments {
		if cm != nil && strings.Contains(cm.GetBody(), "hive:blocked-on") {
			return true
		}
	}
	return false
}

// openRemainderBlocker is one open issue or pull request a remainder waits on.
type openRemainderBlocker struct {
	ref  VerdictBlocker
	isPR bool
}

func (b openRemainderBlocker) marker() string {
	if b.isPR {
		return BlockedOnMarker(b.ref.Repo, b.ref.Number)
	}
	return blockedOnIssueMarker(b.ref.Repo, b.ref.Number)
}

// renderPartialRemainderBlockedComment is the comment that carries one
// blocked-on marker per open blocker.
func renderPartialRemainderBlockedComment(blockers []openRemainderBlocker) string {
	var b strings.Builder
	b.WriteString(partialRemainderBlockedMarker + "\n")
	names := make([]string, 0, len(blockers))
	for _, bl := range blockers {
		b.WriteString(bl.marker() + "\n")
		names = append(names, bl.ref.String())
	}
	verb, lift := "are", "all of them merge or close"
	if len(names) == 1 {
		verb, lift = "is", "it merges or closes"
	}
	fmt.Fprintf(&b, "\nThe rest of this partially addressed issue can only land after %s, which %s still open, so there is no workable remainder yet. Hive marked it `%s` so it is not offered as work; the label is lifted once %s.\n",
		strings.Join(names, ", "), verb, BlockedLabel, lift)
	return b.String()
}

// remainderBlockerWaitsOn reports that blocker, an open issue of owner/name,
// is itself blocked on repo#number. Blocking repo#number on it as well would
// make each wait for the other, and neither block could ever lift. The newest
// blocked-on comment decides, as in ReconcileBlockedIssues; a marker in the
// issue's text counts when no comment has one.
func (c *Client) remainderBlockerWaitsOn(ctx context.Context, owner, name string, blocker *gh.Issue, repo string, number int) (bool, error) {
	if !labelPresent(issueLabelNames(blocker.Labels), BlockedLabel) {
		return false, nil
	}
	scan, err := c.blockedSweepComments(ctx, owner+"/"+name, blocker.GetNumber(), time.Time{})
	if err != nil {
		return false, err
	}
	refs := scan.refs
	switch {
	case len(refs) > 0:
	case scan.ok:
		refs = []blockedOnRef{{repo: scan.prRepo, number: scan.pr}}
	case !scan.owner && !scan.outside && scan.artifact == "":
		refs = parseBlockedOnRefs(blocker.GetBody())
	}
	for _, r := range refs {
		if r.number == number && strings.EqualFold(r.repo, repo) {
			return true, nil
		}
	}
	return false, nil
}

// tryBlockPartialRemainder blocks a hive/partially-addressed issue whose
// remainder waits on open issues or pull requests (see the file comment).
// refs are the merged PRs that addressed it; comments are the issue's.
func (c *Client) tryBlockPartialRemainder(ctx context.Context, owner, repo string, number int, labels []string, refs []mergedPRRef, comments []*gh.IssueComment) error {
	if !labelPresent(labels, PartiallyAddressedLabel) || commentsCarryBlockedOnMarker(comments) {
		return nil
	}
	fullRepo := owner + "/" + repo
	skip := make(map[int]bool, len(refs))
	texts := make([]string, 0, len(refs)+1)
	for _, ref := range refs {
		skip[ref.Number] = true
		texts = append(texts, ref.Remainder)
	}
	texts = append(texts, c.latestPartialVerificationNote(comments))
	candidates := remainderBlockerRefs(strings.Join(texts, "\n"), fullRepo, number, skip)
	if len(candidates) == 0 {
		return nil
	}
	if len(candidates) > partialRemainderMaxLookups {
		candidates = candidates[:partialRemainderMaxLookups]
	}
	var open []openRemainderBlocker
	for _, ref := range candidates {
		bOwner, bRepo := c.splitRepo(ref.Repo)
		issue, _, err := c.client.Issues.Get(ctx, bOwner, bRepo, ref.Number)
		if err != nil {
			if githubStatusError(err, http.StatusNotFound) || githubStatusError(err, http.StatusGone) {
				continue
			}
			return fmt.Errorf("reading remainder blocker %s for %s#%d: %w", ref, fullRepo, number, err)
		}
		if issue == nil || issue.GetState() != "open" {
			continue
		}
		waits, err := c.remainderBlockerWaitsOn(ctx, bOwner, bRepo, issue, fullRepo, number)
		if err != nil {
			return fmt.Errorf("reading what remainder blocker %s of %s#%d waits on: %w", ref, fullRepo, number, err)
		}
		if waits {
			if c.logger != nil {
				c.logger.Info("task-list sweep: named blocker already waits on this issue; not blocking it", "repo", fullRepo, "issue", number, "blocker", ref.String())
			}
			continue
		}
		open = append(open, openRemainderBlocker{ref: ref, isPR: issue.IsPullRequest()})
	}
	if len(open) == 0 {
		return nil
	}
	body := renderPartialRemainderBlockedComment(open)
	// The label and its blocked-on comment are unsolicited: they go through
	// the write-back gate as one decision. A refusal leaves the issue as it
	// was (no marker posted), so a later sweep asks again.
	item, err := c.WritebackItemForNumber(ctx, fullRepo, number)
	if err != nil {
		return err
	}
	if d := c.WritebackAllowed(fullRepo, item, writeback.KindGateComment, body); !d.Allowed {
		if c.logger != nil {
			c.logger.Debug("task-list sweep: remainder block held by writeback gate", "repo", fullRepo, "issue", number, "reason", d.Reason, "detail", d.Detail)
		}
		return nil
	}
	if !labelPresent(labels, BlockedLabel) {
		if _, _, err := c.client.Issues.AddLabelsToIssue(ctx, owner, repo, number, []string{BlockedLabel}); err != nil { // writeback:gated
			return fmt.Errorf("adding %s label to %s#%d: %w", BlockedLabel, fullRepo, number, err)
		}
	}
	if _, _, err := c.client.Issues.CreateComment(ctx, owner, repo, number, &gh.IssueComment{Body: gh.Ptr(body)}); err != nil { // writeback:gated
		return fmt.Errorf("posting remainder blocked-on comment on %s#%d: %w", fullRepo, number, err)
	}
	if c.logger != nil {
		names := make([]string, 0, len(open))
		for _, b := range open {
			names = append(names, b.ref.String())
		}
		c.logger.Info("task-list sweep: partially addressed issue blocked on its remainder's dependencies", "repo", fullRepo, "issue", number, "blockers", names)
	}
	return nil
}
