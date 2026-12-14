package github

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

// Stale `conflicts-with-open-pr` labels (hivecommons/hive#21222). The overlap
// workflow recomputes the label only when the labelled PR itself is pushed,
// so a green PR could sit parked behind a sibling that later closed, merged
// or turned DIRTY. The event triggers (push, sibling close/merge, scheduled
// pass) close most of that gap; this sweep is the runtime's backstop: it
// re-reads only the PRs already carrying the label, looks at every sibling
// the marker comment names, and clears the label when no sibling can land.
// The decision is pure so the #21136 shape — green PR, DIRTY sibling, label
// must not persist — is pinned by a test.

const (
	// OverlapConflictLabel is the label the overlap workflow puts on a PR
	// whose changed files conflict with another open PR.
	OverlapConflictLabel = "conflicts-with-open-pr"
	// OverlapLabelSweepAuditPrefix prefixes the dashboard audit action for
	// every label the sweep clears.
	OverlapLabelSweepAuditPrefix = "overlap-label-"
	// OverlapLabelActionCleared: the label was removed because no referenced
	// sibling can land.
	OverlapLabelActionCleared = "cleared"
	// OverlapLabelActionKept: the label stays; a referenced sibling can still
	// land.
	OverlapLabelActionKept = "kept"

	// DefaultOverlapLabelSweepMaxActions bounds label removals per sweep.
	DefaultOverlapLabelSweepMaxActions = 10

	// overlapCommentMarker tags the workflow's one overlap comment.
	overlapCommentMarker = "<!-- hive-pr-overlap -->"
)

// overlapRowRe matches one sibling row in the overlap table ("| #123 | ..."),
// the only place the workflow names a PR the label refers to.
var overlapRowRe = regexp.MustCompile(`(?m)^\|\s*#(\d+)\s*\|`)

// OverlapSiblingState is what the sweep measured about one referenced PR.
type OverlapSiblingState string

const (
	OverlapSiblingOpen    OverlapSiblingState = "open"
	OverlapSiblingDirty   OverlapSiblingState = "dirty"
	OverlapSiblingClosed  OverlapSiblingState = "closed"
	OverlapSiblingMerged  OverlapSiblingState = "merged"
	OverlapSiblingUnknown OverlapSiblingState = "unknown"
)

// CanLand reports whether a sibling still needs to be waited for. Unknown is
// treated as able to land: the label is cleared only on positive evidence
// that every referenced sibling is closed, merged or unmergeable.
func (s OverlapSiblingState) CanLand() bool {
	return s == OverlapSiblingOpen || s == OverlapSiblingUnknown
}

// OverlapSibling is one PR named in the overlap comment.
type OverlapSibling struct {
	Number int
	State  OverlapSiblingState
}

// OverlapLabelFacts is everything DecideOverlapLabel needs.
type OverlapLabelFacts struct {
	// Labeled: the PR currently carries OverlapConflictLabel.
	Labeled bool
	// Siblings: the PRs the overlap comment names.
	Siblings []OverlapSibling
}

// OverlapLabelDecision is DecideOverlapLabel's outcome.
type OverlapLabelDecision struct {
	// Clear: remove OverlapConflictLabel.
	Clear bool
	// Reason names the blocking sibling and its state, or why the label is
	// being cleared ("siblings-cannot-land:#21195(dirty)").
	Reason string
	// Blocker is the first sibling examined; its state is BlockerState.
	Blocker      int
	BlockerState OverlapSiblingState
}

// DecideOverlapLabel is the pure rule: the label may stay only while at least
// one referenced sibling can still land. No referenced sibling at all is a
// stale label too — nothing it describes remains.
func DecideOverlapLabel(f OverlapLabelFacts) OverlapLabelDecision {
	d := OverlapLabelDecision{Reason: "not-labeled"}
	if !f.Labeled {
		return d
	}
	if len(f.Siblings) == 0 {
		d.Clear = true
		d.Reason = "labeled-without-referenced-siblings"
		return d
	}
	for _, s := range f.Siblings {
		if s.State.CanLand() {
			d.Blocker = s.Number
			d.BlockerState = s.State
			d.Reason = fmt.Sprintf("blocked-by:#%d(%s)", s.Number, s.State)
			return d
		}
	}
	d.Clear = true
	d.Blocker = f.Siblings[0].Number
	d.BlockerState = f.Siblings[0].State
	d.Reason = "siblings-cannot-land:" + formatOverlapSiblings(f.Siblings)
	return d
}

// formatOverlapSiblings names up to three siblings with their states, so a
// sweep note can say exactly which PR the label waited for and why it no
// longer does.
func formatOverlapSiblings(siblings []OverlapSibling) string {
	const maxNamed = 3
	parts := make([]string, 0, maxNamed+1)
	for i, s := range siblings {
		if i == maxNamed {
			parts = append(parts, "+more")
			break
		}
		parts = append(parts, fmt.Sprintf("#%d(%s)", s.Number, s.State))
	}
	return strings.Join(parts, ",")
}

// OverlapLabelEvent is one decision the sweep recorded.
type OverlapLabelEvent struct {
	Repo   string
	Number int
	Action string
	Reason string
}

// OverlapLabelSweepOptions configures SweepOverlapLabels.
type OverlapLabelSweepOptions struct {
	MaxActions int
	Audit      func(OverlapLabelEvent)
}

// OverlapLabelSweepResult summarises one sweep.
type OverlapLabelSweepResult struct {
	// Scanned is the number of labelled open PRs examined.
	Scanned int
	Cleared []OverlapLabelEvent
	// Kept counts labelled PRs whose blocker can still land.
	Kept int
}

// Actions counts the writes the sweep took.
func (r *OverlapLabelSweepResult) Actions() int {
	if r == nil {
		return 0
	}
	return len(r.Cleared)
}

// SweepOverlapLabels walks each configured repo's open PRs and clears a stale
// overlap label. Only PRs already carrying the label are read further, so a
// pass over a large queue costs one listing plus one comment and one sibling
// GET per labelled PR.
func (c *Client) SweepOverlapLabels(ctx context.Context, opts OverlapLabelSweepOptions) (*OverlapLabelSweepResult, error) {
	if c == nil {
		return nil, ErrNoGitHubClient
	}
	maxActions := opts.MaxActions
	if maxActions <= 0 {
		maxActions = DefaultOverlapLabelSweepMaxActions
	}
	result := &OverlapLabelSweepResult{}
	for _, repo := range c.getRepos() {
		if result.Actions() >= maxActions {
			break
		}
		idx, err := c.openPRIndexFor(ctx, repo)
		if err != nil {
			return result, err
		}
		prs := make([]*gh.PullRequest, 0, len(idx.prs))
		for _, pr := range idx.prs {
			if pr != nil {
				prs = append(prs, pr)
			}
		}
		sort.Slice(prs, func(i, j int) bool { return prs[i].GetNumber() < prs[j].GetNumber() })
		for _, pr := range prs {
			if result.Actions() >= maxActions {
				break
			}
			labels := labelNames(pr.Labels)
			if !overlapHasLabel(labels, OverlapConflictLabel) {
				continue
			}
			// An operator's hold or exemption is an instruction to leave the
			// PR alone, as every other sweep honours it.
			if c.isHeld(labels) || c.isExempt(labels) {
				continue
			}
			result.Scanned++
			siblings, err := c.overlapSiblings(ctx, repo, pr.GetNumber())
			if err != nil {
				return result, err
			}
			decision := DecideOverlapLabel(OverlapLabelFacts{Labeled: true, Siblings: siblings})
			event := OverlapLabelEvent{
				Repo:   repo,
				Number: pr.GetNumber(),
				Action: OverlapLabelActionKept,
				Reason: decision.Reason,
			}
			if decision.Clear {
				if err := c.RemoveLabelAsOf(ctx, repo, pr.GetNumber(), OverlapConflictLabel, pr.GetUpdatedAt().Time); err != nil {
					return result, fmt.Errorf("removing %s from %s#%d: %w", OverlapConflictLabel, repo, pr.GetNumber(), err)
				}
				event.Action = OverlapLabelActionCleared
				result.Cleared = append(result.Cleared, event)
				c.logger.Info("overlap-label sweep: cleared stale conflicts-with-open-pr",
					slog.String("repo", repo), slog.Int("pr", pr.GetNumber()), slog.String("reason", decision.Reason))
				if opts.Audit != nil {
					opts.Audit(event)
				}
				continue
			}
			result.Kept++
			c.logger.Debug("overlap-label sweep: label retained",
				slog.String("repo", repo), slog.Int("pr", pr.GetNumber()), slog.String("reason", decision.Reason))
		}
		if result.Actions() > 0 {
			c.InvalidateOpenPRLinks(repo)
		}
	}
	return result, nil
}

// overlapSiblings reads the PR's overlap marker comment and measures every
// PR it names. A comment that cannot be read is an error the caller retries
// next pass; a sibling that cannot be read is Unknown (it keeps the label).
func (c *Client) overlapSiblings(ctx context.Context, repo string, number int) ([]OverlapSibling, error) {
	owner, repoName := c.splitRepo(repo)
	ctx = WithRESTCaller(ctx, "hive:overlap_label")
	opts := &gh.IssueListCommentsOptions{ListOptions: gh.ListOptions{PerPage: 100}}
	var body strings.Builder
	for {
		comments, resp, err := c.client.Issues.ListComments(ctx, owner, repoName, number, opts)
		if err != nil {
			return nil, fmt.Errorf("listing comments on %s#%d: %w", repo, number, err)
		}
		for _, cm := range comments {
			if strings.Contains(cm.GetBody(), overlapCommentMarker) {
				body.WriteString(cm.GetBody())
				body.WriteString("\n")
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	seen := map[int]bool{}
	var siblings []OverlapSibling
	for _, m := range overlapRowRe.FindAllStringSubmatch(body.String(), -1) {
		var n int
		if _, err := fmt.Sscanf(m[1], "%d", &n); err != nil || n <= 0 || n == number || seen[n] {
			continue
		}
		seen[n] = true
		state, err := c.overlapSiblingState(ctx, owner, repoName, n)
		if err != nil {
			c.logger.Warn("overlap-label sweep: sibling state unreadable, keeping label",
				slog.String("repo", repo), slog.Int("pr", number), slog.Int("sibling", n), slog.String("error", err.Error()))
			state = OverlapSiblingUnknown
		}
		siblings = append(siblings, OverlapSibling{Number: n, State: state})
	}
	return siblings, nil
}

// overlapSiblingState reads one sibling PR's merge state. The list endpoint
// never populates mergeable, so this is a per-PR GET.
func (c *Client) overlapSiblingState(ctx context.Context, owner, repo string, number int) (OverlapSiblingState, error) {
	pr, _, err := c.client.PullRequests.Get(ctx, owner, repo, number)
	if err != nil {
		return OverlapSiblingUnknown, err
	}
	if pr.GetMerged() {
		return OverlapSiblingMerged, nil
	}
	if strings.EqualFold(pr.GetState(), "closed") {
		return OverlapSiblingClosed, nil
	}
	if strings.EqualFold(pr.GetMergeableState(), "dirty") {
		return OverlapSiblingDirty, nil
	}
	if pr.Mergeable != nil && !*pr.Mergeable {
		return OverlapSiblingDirty, nil
	}
	return OverlapSiblingOpen, nil
}

func overlapHasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), want) {
			return true
		}
	}
	return false
}
