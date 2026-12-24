package github

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// What a `blocked` issue says it waits for, read for a person who asked the
// hive to decide it ("Let hive decide"). The blocked sweep acts on the
// markers alone; many issues name their blocker in a sentence instead, and
// nothing ever read those.

// BlockedRef is one issue or pull request a blocked issue waits on.
type BlockedRef struct {
	Repo   string
	Number int
}

// String is owner/repo#N.
func (r BlockedRef) String() string { return r.Repo + "#" + strconv.Itoa(r.Number) }

// In spells the reference in full for an issue of home: a bare repository name,
// or none, is one of home's owner.
func (r BlockedRef) In(home string) BlockedRef {
	if r.Repo = strings.TrimSpace(r.Repo); r.Repo == "" {
		r.Repo = home
	}
	if owner, _, ok := strings.Cut(home, "/"); ok && !strings.Contains(r.Repo, "/") {
		r.Repo = owner + "/" + r.Repo
	}
	return r
}

// From is the reference as an issue of home writes it: "#N" in its own
// repository.
func (r BlockedRef) From(home string) string {
	if r = r.In(home); strings.EqualFold(r.Repo, home) {
		return "#" + strconv.Itoa(r.Number)
	}
	return r.String()
}

// AddRef adds a blocker of an issue in home, in full spelling, unless it is
// already listed.
func (w *BlockedWait) AddRef(home string, ref BlockedRef) {
	ref = ref.In(home)
	if !slices.ContainsFunc(w.Refs, func(have BlockedRef) bool {
		return have.Number == ref.Number && strings.EqualFold(have.In(home).Repo, ref.Repo)
	}) {
		w.Refs = append(w.Refs, ref)
	}
}

// BlockedWait is what a blocked issue waits for. Refs are the issues and pull
// requests it names; Event is anything else, as a marker or a worker's report
// put it: an owner's step, a file, an outside event. All empty: nothing says.
type BlockedWait struct {
	Refs  []BlockedRef
	Event string
	// Owner marks an Event that is a person's step, Until a date the issue
	// waits for, and Chain Refs that each wait on the one before.
	Owner bool
	Until time.Time
	Chain bool
}

// BlockedRefState is where a blocker stands.
type BlockedRefState string

const (
	BlockedRefOpen BlockedRefState = "open"
	// BlockedRefDone is a closed issue or a merged pull request.
	BlockedRefDone BlockedRefState = "done"
	// BlockedRefUnmerged is a pull request closed without merging: the work
	// it stood for did not land.
	BlockedRefUnmerged BlockedRefState = "unmerged"
)

// blockedEventMaxRunes bounds the sentence shown on a row and in a comment.
const blockedEventMaxRunes = 160

var (
	// blockedProseRefRE matches a sentence naming its blocker right after
	// the waiting words: "blocked until #202 lands", "waits on PR #7".
	blockedProseRefRE = regexp.MustCompile(`(?i)\b(?:blocked (?:on|by|until)|waits? (?:on|for)|waiting (?:on|for)|depends on|must not (?:be )?start(?:ed)? before)\s+(?:the\s+)?(?:issue\s+|pr\s+|pull request\s+)?\[?((?:[\w.-]+/[\w.-]+)?)#(\d+)\b`)
	// blockedSelfRE matches a sentence that says the issue itself is blocked:
	// "This stays blocked until the vendor publishes the schema."
	blockedSelfRE     = regexp.MustCompile(`(?i)^\W*(?:this|the)(?: (?:issue|work|change))?(?: is| stays| remains) blocked (?:on|by|until)\b`)
	blockedSentenceRE = regexp.MustCompile(`[^.\n]+(?:\.[^\s.\n][^.\n]*)*`)
	markdownLinkRE    = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
)

// ReadBlockedWait reads what the issue waits for. Only a statement about the
// blocker counts, the first of these: the newest comment carrying a blocked-on
// marker; the body's markers; the sentence the last worker gave as its blocker
// (report); a sentence of the body that names an issue or pull request right
// after "blocked on" and the like, or that says the issue itself is blocked.
// Any other sentence with such words is text: hivecommons/forager#337 was held
// "until" its own instruction about not waiting for CI. comments are oldest
// first.
func ReadBlockedWait(repo, body string, comments []string, report string) BlockedWait {
	for i := len(comments) - 1; i >= 0; i-- {
		if w, ok := blockedWaitMarker(comments[i]); ok {
			return w
		}
	}
	if w, ok := blockedWaitMarker(body); ok {
		return w
	}
	if report = strings.TrimSpace(report); report != "" {
		if w := blockedProseRefs(repo, report); len(w.Refs) > 0 {
			return w
		}
		return BlockedWait{Event: PlainOneLine(report, blockedEventMaxRunes)}
	}
	w := blockedProseRefs(repo, body)
	for _, sentence := range blockedSentenceRE.FindAllString(stripMarkerComments(body), -1) {
		if blockedSelfRE.MatchString(sentence) && !blockedProseRefRE.MatchString(sentence) {
			w.Event = PlainOneLine(sentence, blockedEventMaxRunes)
			break
		}
	}
	return w
}

// blockedProseRefs are the blockers a text names in a sentence.
func blockedProseRefs(repo, text string) BlockedWait {
	var w BlockedWait
	for _, m := range blockedProseRefRE.FindAllStringSubmatch(text, -1) {
		if n, err := strconv.Atoi(m[2]); err == nil && n > 0 {
			w.AddRef(repo, BlockedRef{Repo: m[1], Number: n})
		}
	}
	return w
}

func blockedWaitMarker(text string) (BlockedWait, bool) {
	if refs := parseBlockedOnRefs(text); len(refs) > 0 {
		var w BlockedWait
		for _, r := range refs {
			w.Refs = append(w.Refs, BlockedRef{Repo: r.repo, Number: r.number})
		}
		return w, true
	}
	if reason, ok := ParseBlockedOwnerMarker(text); ok {
		return BlockedWait{Event: PlainOneLine(reason, blockedEventMaxRunes), Owner: true}, true
	}
	if reason, recheck, ok := ParseBlockedOutsideEventMarker(text); ok {
		event := PlainOneLine(reason, blockedEventMaxRunes)
		if event == "" {
			event = "an outside event"
		}
		if !recheck.IsZero() {
			event += " (the hive checks again on " + recheck.UTC().Format(time.DateOnly) + ")"
		}
		return BlockedWait{Event: event}, true
	}
	if name, ok := ParseBlockedArtifactMarker(text); ok {
		return BlockedWait{Event: "the file " + PlainOneLine(name, blockedEventMaxRunes) + " is attached"}, true
	}
	return BlockedWait{}, false
}

// PlainOneLine folds markdown into one line safe to repeat in a comment: no
// links, no emphasis, no @mentions, no long dashes, cut at a word past max.
func PlainOneLine(text string, max int) string {
	text = defangMentions(markdownLinkRE.ReplaceAllString(stripMarkerComments(text), "$1"))
	text = strings.NewReplacer("**", "", "`", "", "\u2014", "-", "\u2013", "-").Replace(text)
	text = strings.Trim(strings.Join(strings.Fields(text), " "), " .-*#>")
	if r := []rune(text); max > 0 && len(r) > max {
		text = string(r[:max])
		if i := strings.LastIndex(text, " "); i > 0 {
			text = text[:i]
		}
		text = strings.TrimRight(text, " ,;:-") + "..."
	}
	return text
}

// BlockedRefStateOf reads where a blocker stands from GitHub. The issues
// endpoint answers for pull requests too, so a marker of either form works.
func (c *Client) BlockedRefStateOf(ctx context.Context, ref BlockedRef) (BlockedRefState, error) {
	if c == nil || c.client == nil {
		return "", ErrNoGitHubClient
	}
	owner, name := c.splitRepo(ref.Repo)
	issue, _, err := c.client.Issues.Get(ctx, owner, name, ref.Number)
	if err != nil {
		return "", fmt.Errorf("reading blocker %s: %w", ref, err)
	}
	switch {
	case !strings.EqualFold(issue.GetState(), "closed"):
		return BlockedRefOpen, nil
	case issue.IsPullRequest() && issue.GetPullRequestLinks().GetMergedAt().IsZero():
		return BlockedRefUnmerged, nil
	}
	return BlockedRefDone, nil
}

// LiftBlocked takes `blocked` off an issue whose blockers are done, the way
// the blocked sweep does.
func (c *Client) LiftBlocked(ctx context.Context, repo string, number int) error {
	return c.unblockIssue(ctx, repo, number)
}
