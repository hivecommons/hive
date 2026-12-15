package github

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// A person's recorded direction keeps a review-backlog item open
// (hivecommons/hive#23655). When the PR an item waits on merges, the block
// sweep closes the item as completed if the PR's re-review reported it fixed
// at the merged head (reviewBacklogCloseReportedFixed) or the finding's file
// or symbol is gone from the base (reviewBacklogSelfVerify). Neither reads
// what a person told the hive on that PR: on Danathar/goodreads-mcp#540 the
// re-review reported #542 fixed from the unbraced forms it checked, while the
// owner had written in a `/hive decision` on the PR that the braced forms
// still pass and #542 must stay open, and the merge closed it anyway.
//
// So before either path closes an item, the hive reads the `/hive decision`
// (or `Decision:`) comments on the PR the item waits on and on every PR that
// raised it. One from a person with write access that names the item keeps
// it open: the block is lifted instead, with a note quoting the decision. A
// decision that names the item to say it is done keeps it open too: closing
// it is then one click for that person, while a wrong close silently drops
// tracked work. A comment or permission lookup that fails closes nothing; the
// item stays blocked and the next sweep tries again.

// reviewBacklogOwnerDecision is a person's recorded decision on a PR that
// names a review-backlog item.
type reviewBacklogOwnerDecision struct {
	PR    int
	Actor string
	URL   string
	Text  string
}

// reviewBacklogDecisionPRs are the PRs whose decisions can keep rec open: the
// one it waits on, then every PR that raised it, each once.
func reviewBacklogDecisionPRs(rec reviewBacklogFingerprintRecord) []int {
	seen := map[int]bool{}
	var prs []int
	add := func(n int) {
		if n > 0 && !seen[n] {
			seen[n] = true
			prs = append(prs, n)
		}
	}
	add(rec.BlockedOnPR)
	rest := append([]int(nil), rec.PRs...)
	sort.Ints(rest)
	for _, n := range rest {
		add(n)
	}
	return prs
}

// reviewBacklogOwnerKeepsOpen returns the newest decision, on a PR of
// reviewBacklogDecisionPRs, that a person with write access to repo recorded
// and that names rec's item; nil when there is none. An error means the PRs
// could not all be read, and the caller must not close the item.
func (c *Client) reviewBacklogOwnerKeepsOpen(ctx context.Context, repo string, rec reviewBacklogFingerprintRecord) (*reviewBacklogOwnerDecision, error) {
	names := reviewBacklogItemRefPattern(repo, rec)
	if names == nil || c == nil || c.client == nil {
		return nil, nil
	}
	owner, name := c.splitRepo(repo)
	for _, pr := range reviewBacklogDecisionPRs(rec) {
		comments, err := c.listIssueComments(ctx, owner, name, pr)
		if err != nil {
			return nil, err
		}
		for i := len(comments) - 1; i >= 0; i-- {
			cm := comments[i]
			text, ok := reviewBacklogDecisionText(cm.GetBody())
			if !ok || !names.MatchString(text) {
				continue
			}
			actor := safeGetLogin(cm.GetUser())
			if actor == "" || c.isBotLogin(actor) {
				continue
			}
			trusted, err := c.isMaintainerLogin(ctx, owner, name, actor)
			if err != nil {
				return nil, err
			}
			if trusted {
				return &reviewBacklogOwnerDecision{PR: pr, Actor: actor, URL: cm.GetHTMLURL(), Text: text}, nil
			}
		}
	}
	return nil, nil
}

// reviewBacklogDecisionText is the whole decision a comment records, as a
// `/hive decision <text>` command or a `Decision: <text>` first line.
func reviewBacklogDecisionText(body string) (string, bool) {
	cmd, ok := parseUnparkCommand(body)
	if !ok || cmd.Kind != unparkCommandDecision {
		cmd, ok = parseUnparkProseDecision(body)
	}
	if !ok || cmd.Kind != unparkCommandDecision {
		return "", false
	}
	return cmd.Text, true
}

// reviewBacklogItemRefPattern matches the ways a comment on repo's PR names
// rec's item: `#N`, `owner/repo#N` or its URL for a GitHub issue, its key
// (e.g. `ENG-12`) for another destination. nil when the item has neither.
func reviewBacklogItemRefPattern(repo string, rec reviewBacklogFingerprintRecord) *regexp.Regexp {
	var alts []string
	if rec.ItemNumber > 0 {
		n := strconv.Itoa(rec.ItemNumber)
		alts = append(alts, `(?:^|[^\w/.-])#`+n+`\b`)
		if r := strings.TrimSpace(repo); r != "" {
			q := regexp.QuoteMeta(r)
			alts = append(alts, `\b`+q+`#`+n+`\b`, `github\.com/`+q+`/(?:issues|pull)/`+n+`\b`)
		}
	} else if key := strings.TrimSpace(rec.ItemKey); key != "" {
		alts = append(alts, `(?:^|[^\w-])`+regexp.QuoteMeta(key)+`(?:[^\w-]|$)`)
	}
	if u := strings.TrimSpace(rec.ItemURL); u != "" {
		alts = append(alts, regexp.QuoteMeta(u)+`(?:[^\w]|$)`)
	}
	if len(alts) == 0 {
		return nil
	}
	return regexp.MustCompile(`(?i)(?:` + strings.Join(alts, "|") + `)`)
}

// reviewBacklogKeptOpenNote is the note on an item whose PR merged while a
// person's recorded decision on a PR names it: the block is lifted and the
// item stays open. fixedAtHead is the head a re-review reported it fixed at,
// "" when none did; admission is unblockAdmission's sentence.
func reviewBacklogKeptOpenNote(repo string, pr int, d reviewBacklogOwnerDecision, fixedAtHead, admission string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\nUnblocked, not closed: %s#%d merged", blockedUnblockedMarker, repo, pr)
	if head := strings.TrimSpace(fixedAtHead); head != "" {
		fmt.Fprintf(&b, " and its review at %s reported this finding fixed", reviewBacklogShortHead(head))
	}
	where := fmt.Sprintf("%s#%d", repo, d.PR)
	if d.URL != "" {
		where = fmt.Sprintf("[%s](%s)", where, d.URL)
	}
	fmt.Fprintf(&b, ", but @%s's recorded decision on %s names this item, so the hive leaves it open.", d.Actor, where)
	if quote := reviewBacklogFixedQuote(d.Text); quote != "" {
		fmt.Fprintf(&b, "\n\n> %s", quote)
	}
	if admission != "" {
		fmt.Fprintf(&b, "\n\nWaiting for a maintainer to admit it: %s", admission)
	}
	b.WriteString("\n\nCheck the finding against that decision; close this item by hand if it is done.")
	return b.String()
}
