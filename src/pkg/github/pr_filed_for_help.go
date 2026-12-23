package github

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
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

// prFiledForHelpHeldOverlap is a stub. Step 3 of the issue replaces it.
func (c *Client) prFiledForHelpHeldOverlap(ctx context.Context, owner, repo, base, head, agent string, released func(createdAt time.Time) bool) (target, filer, file string) {
	return "", "", ""
}
