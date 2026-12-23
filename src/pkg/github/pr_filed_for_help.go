package github

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/claims"
)

// PRFiledForHelpTarget finds a work target that the PR's agent filed for
// someone else. Read live bodies: removing the marker is the maintainer's
// release. released, when set, is project.filed_for_help_release_after
// (FiledForHelpReleased): an issue it hands back to its filer is no target.
// Neither is a closed issue: the marker asks outside help to take the work,
// and once the issue is closed (for any reason) nobody is taking it, so the
// filer's PR is neither refused at open nor parked at merge on it
// (hivecommons/hive#24307). Only an explicit "closed" state releases; an
// unknown state keeps the marker binding.
func PRFiledForHelpTarget(ctx context.Context, client *gh.Client, fullRepo, text string, agent func() string, released func(createdAt time.Time) bool, origins ...int) (target, filer string, err error) {
	refs := append(ParseClaimedIssues(text, fullRepo), ParseReferencedIssues(stripMarkdownCode(text), fullRepo)...)
	for _, n := range origins {
		refs = append(refs, ClaimedRef{Repo: fullRepo, Issue: n})
	}
	// hivecommons/hive#25833: a PR that names no issue by a closing or
	// reference keyword and has no origin can still be the filer's PR for an
	// issue it filed for help, written as "Issue: o/r#N"
	// (Danathar/zfs-kinoite-complex#752). Then every plain mention of an issue
	// in this repository counts. A PR that names an issue by keyword keeps
	// ignoring plain mentions ("See #N for context").
	if len(refs) == 0 {
		mentions := parseRefs(issueRefPattern, htmlNumericEntityPattern.ReplaceAllString(stripMarkdownCode(text), " "), fullRepo)
		for _, ref := range mentions {
			if strings.EqualFold(ref.Repo, fullRepo) {
				refs = append(refs, ref)
			}
		}
	}
	seen := make(map[ClaimedRef]bool)
	for _, ref := range refs {
		key := ClaimedRef{Repo: strings.ToLower(ref.Repo), Issue: ref.Issue}
		if seen[key] {
			continue
		}
		seen[key] = true
		owner, repo, _ := strings.Cut(ref.Repo, "/")
		issue, _, err := client.Issues.Get(ctx, owner, repo, ref.Issue)
		if err != nil {
			// A missing reference has no marker. The separate closing
			// reference validator still rejects a missing closing target.
			if githubStatusError(err, http.StatusNotFound) || githubStatusError(err, http.StatusGone) {
				continue
			}
			return "", "", fmt.Errorf("checking filed-for-help marker on %s#%d: %w", ref.Repo, ref.Issue, err)
		}
		if issue.IsPullRequest() || strings.EqualFold(issue.GetState(), "closed") {
			continue
		}
		// agent() can read the relay audit log: only ask once a marker is seen.
		by := ParseFiledForHelpMarker(issue.GetBody())
		if by != "" && FiledForHelpRefusal(by, agent(), false, 0, time.Time{}, time.Time{}) != "" && (released == nil || !released(issue.GetCreatedAt().Time)) {
			return fmt.Sprintf("%s#%d", ref.Repo, ref.Issue), by, nil
		}
	}
	return "", "", nil
}

// prFiledForHelpHeldOverlap finds an open issue that agent's lane filed for
// outside help, that someone else holds now (the hive/claimed-by-human
// label), and that cites a file the head branch changes against base
// (#26434). PRFiledForHelpTarget only sees issues the PR text names, so a
// filer's PR for the same fix that names no issue went through it
// (projectbluefin/testsuite#1678). It returns the issue as owner/repo#N, the
// filer named by the marker and the first shared file, or three empty
// strings. A failed read lets the PR open and is logged: this is an extra
// guard on top of the claim gates, and it must not hold up every PR when
// GitHub cannot be read.
func (c *Client) prFiledForHelpHeldOverlap(ctx context.Context, owner, repo, base, head, agent string, released func(createdAt time.Time) bool) (target, filer, file string) {
	agent = strings.TrimSpace(agent)
	if c == nil || c.client == nil || agent == "" {
		return "", "", ""
	}
	laneLabel := agentLaneLabelPrefix + strings.ToLower(claims.ReplicaBase(agent))
	issues, _, err := c.client.Issues.ListByRepo(ctx, owner, repo, &gh.IssueListByRepoOptions{
		State:       "open",
		Labels:      []string{laneLabel, claims.ClaimedByHumanLabel},
		ListOptions: gh.ListOptions{PerPage: 50},
	})
	if err != nil {
		c.logger.Warn("filed-for-help overlap check: could not list held issues, letting the PR open",
			slog.String("repo", owner+"/"+repo), slog.String("error", err.Error()))
		return "", "", ""
	}
	type heldIssue struct {
		number int
		filer  string
		files  map[string]bool
	}
	var held []heldIssue
	for _, is := range issues {
		if is == nil || is.IsPullRequest() {
			continue
		}
		by := ParseFiledForHelpMarker(is.GetBody())
		if by == "" || FiledForHelpRefusal(by, agent, false, 0, time.Time{}, time.Time{}) == "" {
			continue
		}
		if released != nil && released(is.GetCreatedAt().Time) {
			continue
		}
		files := issueFileRefSet(is.GetTitle() + "\n" + is.GetBody())
		if len(files) == 0 {
			continue
		}
		held = append(held, heldIssue{number: is.GetNumber(), filer: by, files: files})
	}
	if len(held) == 0 {
		return "", "", ""
	}
	base = strings.TrimSpace(base)
	if base == "" {
		resolved, err := c.DefaultBranch(ctx, owner, repo)
		if err != nil {
			c.logger.Warn("filed-for-help overlap check: could not resolve the default branch, letting the PR open",
				slog.String("repo", owner+"/"+repo), slog.String("error", err.Error()))
			return "", "", ""
		}
		base = resolved
	}
	cmp, _, err := c.client.Repositories.CompareCommits(ctx, owner, repo, base, strings.TrimSpace(head), &gh.ListOptions{PerPage: githubCompareFileLimit})
	if err != nil {
		c.logger.Warn("filed-for-help overlap check: could not compare the branch, letting the PR open",
			slog.String("repo", owner+"/"+repo), slog.String("head", head), slog.String("error", err.Error()))
		return "", "", ""
	}
	if cmp == nil {
		return "", "", ""
	}
	var names []string
	for _, f := range cmp.Files {
		if f != nil {
			names = append(names, f.GetFilename())
		}
	}
	// The same extractor on both sides, so both use the same path spelling.
	var changed []string
	for p := range issueFileRefSet(strings.Join(names, "\n")) {
		changed = append(changed, p)
	}
	sort.Strings(changed)
	for _, h := range held {
		for _, p := range changed {
			if h.files[p] {
				return fmt.Sprintf("%s/%s#%d", owner, repo, h.number), h.filer, p
			}
		}
	}
	return "", "", ""
}
