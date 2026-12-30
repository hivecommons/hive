package github

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/delegatedecision"
)

// unparkPRRefRE reads a same-repository PR reference ("#642") out of an
// option's summary.
var unparkPRRefRE = regexp.MustCompile(`#([0-9]+)`)

// unparkClosedPRMaxRefs caps how many referenced PRs one notice reads, so an
// option summary stuffed with numbers cannot turn the notice into an API
// hammer.
const unparkClosedPRMaxRefs = 3

// closedPRRefsInText lists the same-repository PRs text names that are
// closed. A number that names an issue rather than a PR, or one that cannot
// be read, says nothing: the caution names only directions that are
// certainly gone.
func (c *Client) closedPRRefsInText(ctx context.Context, owner, repo, text string) []int {
	if c == nil || c.client == nil || strings.TrimSpace(text) == "" {
		return nil
	}
	var closed []int
	for _, m := range unparkPRRefRE.FindAllStringSubmatch(text, unparkClosedPRMaxRefs) {
		n, err := strconv.Atoi(m[1])
		if err != nil || n <= 0 {
			continue
		}
		pr, _, err := c.client.PullRequests.Get(ctx, owner, repo, n)
		if err != nil || pr == nil {
			continue
		}
		// GetMergedAt returns a value Timestamp in go-github v72, so the
		// merged check is IsZero, not a nil compare.
		if !pr.GetMergedAt().IsZero() {
			// A merged PR is a direction that was followed, not one that is
			// gone; cautioning it would tell the owner to distrust a merge
			// that happened (the hivecommons/hive#26664 review).
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(pr.GetState()), "open") {
			closed = append(closed, n)
		}
	}
	return closed
}

// unparkClosedPRNote is the caution naming the closed PRs the menu's
// recommended option relies on (hivecommons/hive#26502): approving that
// option would follow a direction that is already gone. "" when there is no
// recommended option or it names no closed PR. Lettered, numbered and
// worker-sourced parks alike: the recommended option's summary comes from
// optionText, its numbered twin or the worker's, so the caution reaches the
// notice on the utah#920 shape too, not only the delegated preview.
func (c *Client) unparkClosedPRNote(ctx context.Context, owner, repo string, m unparkMenu) string {
	recommended := m.parkRecommended()
	if recommended == "" {
		return ""
	}
	summary := m.optionText[recommended]
	if summary == "" {
		summary = m.numberedOptionText[recommended]
	}
	if len(m.workerOptions) > 0 {
		// The worker fallback supplied the options, so the recommendation
		// names the worker's label space: take the summary from its texts
		// outright, not as a fill-if-empty fallback — a park that names one
		// lettered option shares its letters with the worker's list, and
		// the caution must quote the option the decision actually offers.
		summary = m.workerOptionText[recommended]
	}
	return closedPRNoteForRefs(c.closedPRRefsInText(ctx, owner, repo, summary))
}

// IssueDecisionClosedPRRefs lists the same-repository PRs the recommended
// option's summary names that are closed (hivecommons/hive#26502), so the
// "Let hive decide" preview can say the direction it points at is gone.
// nil when there is no recommended option or it names no closed PR.
func (c *Client) IssueDecisionClosedPRRefs(ctx context.Context, owner, repo string, options []delegatedecision.Option, recommended string) []int {
	if recommended == "" {
		return nil
	}
	for _, o := range options {
		if o.Label == recommended {
			return c.closedPRRefsInText(ctx, owner, repo, o.Summary)
		}
	}
	return nil
}

// closedPRNoteForRefs words the caution for a list of closed PR numbers.
func closedPRNoteForRefs(closed []int) string {
	if len(closed) == 0 {
		return ""
	}
	refs := make([]string, len(closed))
	for i, n := range closed {
		refs[i] = "#" + strconv.Itoa(n)
	}
	verb := "is"
	if len(closed) > 1 {
		verb = "are"
	}
	return fmt.Sprintf("the recommended option names PR %s, which %s closed; the direction it points at may be gone", strings.Join(refs, ", "), verb)
}
