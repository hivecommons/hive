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

// From is the reference as an issue of repo writes it: "#N" for its own
// repository.
func (r BlockedRef) From(repo string) string {
	if r.key(repo) == (BlockedRef{Repo: repo, Number: r.Number}).key(repo) {
		return "#" + strconv.Itoa(r.Number)
	}
	return r.String()
}

// key folds the spellings of one reference: a bare repository name is one of
// home's owner, and case does not matter.
func (r BlockedRef) key(home string) string {
	repo := strings.ToLower(strings.TrimSpace(r.Repo))
	home = strings.ToLower(strings.TrimSpace(home))
	if repo == "" {
		repo = home
	}
	if owner, _, ok := strings.Cut(home, "/"); ok && !strings.Contains(repo, "/") {
		repo = owner + "/" + repo
	}
	return repo + "#" + strconv.Itoa(r.Number)
}

// AddRef adds a blocker of an issue in home unless it is already listed, in
// any spelling.
func (w *BlockedWait) AddRef(home string, ref BlockedRef) {
	if !slices.ContainsFunc(w.Refs, func(have BlockedRef) bool { return have.key(home) == ref.key(home) }) {
		w.Refs = append(w.Refs, ref)
	}
}

// BlockedWait is what a blocked issue waits for. Refs are the issues and pull
// requests it names; Event is anything else, as a marker or a worker's report
// put it: an owner's step, a file, an outside event. All empty: nothing says.
type BlockedWait struct {
	Refs  []BlockedRef
	Event string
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
	blockedProseRefRE = regexp.MustCompile(`(?i)\b(?:blocked (?:on|by|until)|waits? (?:on|for)|waiting (?:on|for)|depends on)\s+(?:the\s+)?(?:issue\s+|pr\s+|pull request\s+)?\[?((?:[\w.-]+/[\w.-]+)?)#(\d+)\b`)
	markdownLinkRE    = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
)

// ReadBlockedWait reads what the issue waits for. Only a statement that is
// about the blocker counts: the newest comment carrying a blocked-on marker,
// else the body's markers, else the sentence the last worker gave as its
// blocker (report), else a sentence of the body that names an issue or pull
// request right after "blocked on", "waits for" and the like. Any other sentence with those
// words is text, not a blocker: hivecommons/forager#337 was held "until" its own
// instruction about not waiting for CI. comments are oldest first.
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
	return blockedProseRefs(repo, body)
}

// blockedProseRefs are the blockers a text names in a sentence.
func blockedProseRefs(repo, text string) BlockedWait {
	var w BlockedWait
	for _, m := range blockedProseRefRE.FindAllStringSubmatch(text, -1) {
		if n, err := strconv.Atoi(m[2]); err == nil && n > 0 {
			ref := BlockedRef{Repo: m[1], Number: n}
			if ref.Repo == "" {
				ref.Repo = repo
			}
			w.AddRef(repo, ref)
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
		return BlockedWait{Event: PlainOneLine(reason, blockedEventMaxRunes)}, true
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
