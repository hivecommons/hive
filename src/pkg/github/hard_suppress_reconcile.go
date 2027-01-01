package github

import (
	"context"
	"fmt"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// The SHA-hold sweep parks issues with `hold`, which drops them out of every
// lane, and before hivecommons/hive#12002 nothing in hive lifted it once the
// reason lapsed: #11732 kept its SHA `hold` after its fix PR merged.
// (`blocked` is not lifted here: blockedNow and the blocked sweep answer it.)
//
// ReconcileHiveHardSuppress is the reconcile: for each open issue carrying the
// label it lifts it only when BOTH
//
//   - hive provably applied it: the newest labeled/unlabeled event for the
//     label is a `labeled` by the App bot, and an App-authored SHA-hold notice
//     (<!-- hive:sha-hold -->) was posted with it, so a hold another subsystem
//     applied through the same App on an operator's behalf is not mistaken for
//     the SHA sweep's; and
//   - the reason lapsed: a cross-referencing hive-authored PR in a configured
//     repo merged after the label was applied.
//
// A label a human applied (or re-applied) is never touched. A merged PR by
// anyone else never counts on a cross-reference alone: a person's PR that
// listed issues in passing (projectbluefin/common#1367 linked ~65 issues in
// an intake table) once lifted `blocked` from issues parked on unrelated
// outside dependencies.

// DefaultHardSuppressReconcileLabels are the hard-suppress labels the
// reconcile considers.
var DefaultHardSuppressReconcileLabels = []string{"hold"}

// hardSuppressLiftedMarker tags the one-line note the reconcile leaves.
const hardSuppressLiftedMarker = "<!-- hive:hard-suppress-lifted -->"

// hardSuppressReconcileMaxPages bounds the open-issue listing per label.
const hardSuppressReconcileMaxPages = 3

// HardSuppressReconcileConfig scopes one reconcile pass.
type HardSuppressReconcileConfig struct {
	// Repos are the repositories to sweep and to accept cross-references from.
	// A named blocker may live in a different repository.
	Repos []string
	// AIAuthor is the configured AI author (Config.EffectiveAIAuthor); a
	// cross-reference counts only when it or the App bot authored the PR.
	AIAuthor string
	// Labels overrides DefaultHardSuppressReconcileLabels. The default is
	// `hold` only: `blocked` is not lifted here, because blockedNow and the
	// blocked sweep answer it (hivecommons/hive#29179). A caller that lists
	// `blocked` anyway gets this reconcile's label-only rules with none of
	// blockedNow's awareness of what an issue names.
	Labels []string
}

// HardSuppressReconcileResult reports one reconcile pass.
type HardSuppressReconcileResult struct {
	Lifted  int      `json:"lifted"`
	Skipped int      `json:"skipped"`
	Items   []string `json:"items,omitempty"`
}

// ReconcileHiveHardSuppress lifts hive-applied hard-suppress labels whose
// reason has lapsed. See the file comment for the evidence it requires.
func (c *Client) ReconcileHiveHardSuppress(ctx context.Context, cfg HardSuppressReconcileConfig) (*HardSuppressReconcileResult, error) {
	if c == nil {
		return nil, ErrNoGitHubClient
	}
	result := &HardSuppressReconcileResult{}
	if strings.TrimSpace(c.appBotLogin) == "" {
		return result, nil
	}
	labels := cfg.Labels
	if len(labels) == 0 {
		labels = DefaultHardSuppressReconcileLabels
	}
	scope := c.hardSuppressScope(cfg)
	var firstErr error
	for _, repoRef := range cfg.Repos {
		owner, repo := c.splitRepo(repoRef)
		if owner == "" || repo == "" {
			continue
		}
		for _, label := range labels {
			label = strings.TrimSpace(label)
			if label == "" {
				continue
			}
			issues, err := c.listOpenIssuesWithLabel(ctx, owner, repo, label)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			for _, issue := range issues {
				if issue == nil || issue.IsPullRequest() {
					continue
				}
				c.reconcileHardSuppressIssue(ctx, owner, repo, issue, label, scope, result)
			}
		}
	}
	return result, firstErr
}

func (c *Client) listOpenIssuesWithLabel(ctx context.Context, owner, repo, label string) ([]*gh.Issue, error) {
	opts := &gh.IssueListByRepoOptions{
		State:       "open",
		Labels:      []string{label},
		ListOptions: gh.ListOptions{PerPage: 100},
	}
	var out []*gh.Issue
	for page := 0; page < hardSuppressReconcileMaxPages; page++ {
		issues, resp, err := c.client.Issues.ListByRepo(ctx, owner, repo, opts)
		if err != nil {
			return out, fmt.Errorf("listing open %q issues for %s/%s: %w", label, owner, repo, err)
		}
		out = append(out, issues...)
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.ListOptions.Page = resp.NextPage
	}
	return out, nil
}

// hardSuppressPRScope is the repo and author allowlist a merged PR must
// satisfy to count as the reason lapsing.
type hardSuppressPRScope struct {
	repos   map[string]bool
	authors map[string]bool
}

func (c *Client) hardSuppressScope(cfg HardSuppressReconcileConfig) hardSuppressPRScope {
	scope := hardSuppressPRScope{repos: map[string]bool{}, authors: map[string]bool{}}
	for _, repoRef := range cfg.Repos {
		if owner, repo := c.splitRepo(repoRef); owner != "" && repo != "" {
			scope.repos[strings.ToLower(owner+"/"+repo)] = true
		}
	}
	for _, author := range []string{c.appBotLogin, cfg.AIAuthor} {
		if author = strings.TrimSpace(author); author != "" {
			scope.authors[strings.ToLower(author)] = true
		}
	}
	return scope
}

// allows reports whether a PR in repoFullName by author counts; a source
// with no repo or author data fails closed.
func (s hardSuppressPRScope) allows(repoFullName, author string) bool {
	return s.repos[strings.ToLower(strings.TrimSpace(repoFullName))] &&
		s.authors[strings.ToLower(strings.TrimSpace(author))]
}

func (c *Client) reconcileHardSuppressIssue(ctx context.Context, owner, repo string, issue *gh.Issue, label string, scope hardSuppressPRScope, result *HardSuppressReconcileResult) {
	number := issue.GetNumber()
	byApp, labeledAt, err := c.latestLabelEventByApp(ctx, owner, repo, number, label)
	if err != nil {
		c.logger.Warn("hard-suppress reconcile: could not read label events", "repo", repo, "issue", number, "label", label, "error", err)
		result.Skipped++
		return
	}
	if !byApp {
		result.Skipped++
		return
	}
	if strings.EqualFold(label, "hold") {
		own, err := c.shaHoldIsOwn(ctx, owner, repo, number)
		if err != nil || !own {
			result.Skipped++
			return
		}
	}
	mergedPR, err := c.prMergedSinceForIssue(ctx, owner, repo, number, labeledAt.Time, scope)
	if err != nil {
		c.logger.Warn("hard-suppress reconcile: could not verify lift reason", "repo", repo, "issue", number, "label", label, "error", err)
		result.Skipped++
		return
	}
	if mergedPR == "" {
		result.Skipped++
		return
	}
	reason := mergedPR + " merged since"
	if _, err := c.client.Issues.RemoveLabelForIssue(ctx, owner, repo, number, label); err != nil {
		c.logger.Warn("hard-suppress reconcile: could not remove label", "repo", repo, "issue", number, "label", label, "error", err)
		result.Skipped++
		return
	}
	note := hardSuppressLiftedNote(label, labeledAt.Time, reason)
	if _, _, err := c.client.Issues.CreateComment(ctx, owner, repo, number, &gh.IssueComment{Body: gh.Ptr(note)}); err != nil {
		c.logger.Warn("hard-suppress reconcile: could not post note", "repo", repo, "issue", number, "label", label, "error", err)
	}
	result.Lifted++
	result.Items = append(result.Items, fmt.Sprintf("%s/%s#%d:%s", owner, repo, number, label))
	c.logger.Info("HARD-SUPPRESS-LIFT", "repo", repo, "issue", number, "label", label, "reason", reason)
}

// namedBlockers returns the newest marker-bearing comment's blockers, or
// those in the body if no comment names a wait. A non-forge marker still
// counts as marked: a cross-reference cannot settle it.
func (scan blockedSweepScan) namedBlockers(body string) ([]blockedOnRef, bool) {
	switch {
	case scan.owner || scan.outside || scan.artifact != "":
		return nil, true
	case len(scan.refs) > 0:
		return scan.refs, true
	case scan.ok:
		return []blockedOnRef{{repo: scan.prRepo, number: scan.pr, issue: scan.issue}}, true
	}
	refs := parseBlockedOnRefs(body)
	return refs, len(refs) > 0 || blockedOwnerMarkerRE.MatchString(body) || blockedArtifactMarkerRE.MatchString(body) || blockedOutsideMarkerRE.MatchString(body)
}

// prMergedSinceForIssue returns the first pull request cross-referencing the
// issue that scope allows and that merged after since ("owner/repo#N"), or ""
// when none did.
func (c *Client) prMergedSinceForIssue(ctx context.Context, owner, repo string, number int, since time.Time, scope hardSuppressPRScope) (string, error) {
	opts := &gh.ListOptions{PerPage: 100}
	for {
		events, resp, err := c.client.Issues.ListIssueTimeline(ctx, owner, repo, number, opts)
		if err != nil {
			return "", fmt.Errorf("listing timeline for %s/%s#%d: %w", owner, repo, number, err)
		}
		for _, event := range events {
			if event == nil || !strings.EqualFold(event.GetEvent(), "cross-referenced") {
				continue
			}
			src := event.GetSource()
			if src == nil || src.Issue == nil || !src.Issue.IsPullRequest() {
				continue
			}
			mergedAt := src.Issue.GetPullRequestLinks().GetMergedAt()
			if mergedAt.IsZero() || !mergedAt.After(since) {
				continue
			}
			if !scope.allows(src.Issue.GetRepository().GetFullName(), src.Issue.GetUser().GetLogin()) {
				continue
			}
			ref := fmt.Sprintf("#%d", src.Issue.GetNumber())
			if full := src.Issue.GetRepository().GetFullName(); full != "" && !strings.EqualFold(full, owner+"/"+repo) {
				ref = full + ref
			}
			return ref, nil
		}
		if resp == nil || resp.NextPage == 0 {
			return "", nil
		}
		opts.Page = resp.NextPage
	}
}

// hardSuppressLiftedNote renders the one-line note; reason is a clause such
// as "#12 merged since".
func hardSuppressLiftedNote(label string, labeledAt time.Time, reason string) string {
	return fmt.Sprintf("%s\nHive lifted the `%s` label it applied on %s: %s, so the reason for the park no longer holds and the issue is back in the normal flow. Labels applied by a human are never lifted by this sweep (hivecommons/hive#12002).",
		hardSuppressLiftedMarker, label, labeledAt.UTC().Format(time.RFC3339), reason)
}
