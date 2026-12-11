package github

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

// PRFiledForHelpTarget finds a work target that the PR's agent filed for
// someone else. Read live bodies: removing the marker is the maintainer's
// release.
func PRFiledForHelpTarget(ctx context.Context, client *gh.Client, fullRepo, text string, agent func() string, origins ...int) (target, filer string, err error) {
	refs := append(ParseClaimedIssues(text, fullRepo), ParseReferencedIssues(stripMarkdownCode(text), fullRepo)...)
	for _, n := range origins {
		refs = append(refs, ClaimedRef{Repo: fullRepo, Issue: n})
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
		if issue.IsPullRequest() {
			continue
		}
		if by := ParseFiledForHelpMarker(issue.GetBody()); by != "" && filedForHelpBlockReason(by, agent()) != "" {
			return fmt.Sprintf("%s#%d", ref.Repo, ref.Issue), by, nil
		}
	}
	return "", "", nil
}
