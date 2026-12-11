package main

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/github"
)

var forgeClaimComment = regexp.MustCompile(`(?i)^\s*(?:/claim\b|claimed\b)`)
var forgeUnclaimComment = regexp.MustCompile(`(?i)^\s*/unclaim\b`)

// contributeForgeClaimGate adds the dispatch and human-claim checks that need
// more than the issue's labels. Forgejo does not expose GitHub's actor
// associations in these reads, so ambiguous human signals count as claims.
func contributeForgeClaimGate(cfg *config.Config) func(context.Context, string, int, string, bool, bool) (string, error) {
	return func(ctx context.Context, repo string, number int, holder string, fresh, contributor bool) (string, error) {
		adapter, err := forgeListerForRepo(cfg, repo)
		if err != nil {
			return "", err
		}
		reader, ok := adapter.(forge.ReadAPI)
		if !ok {
			return "", fmt.Errorf("forge issue reader unavailable for %s", repo)
		}
		issue, err := reader.IssueView(ctx, repo, number)
		if err != nil {
			return "", err
		}
		if issue.Number != number || !strings.EqualFold(issue.State, "open") || issue.IsPull {
			return "", fmt.Errorf("forge issue %s#%d no longer open", repo, number)
		}
		if fresh {
			if !contributor && holder != "" {
				off, after := cfg.Project.EffectiveFiledForHelpRelease()
				if github.FiledForHelpRefusal(github.ParseFiledForHelpMarker(issue.Body), holder, off, after, issue.CreatedAt, time.Now()) != "" {
					return github.ClaimBlockReasonFiledForHelpPrefix + holder, nil
				}
			}
			prs, err := adapter.ListOpenChangeRequests(ctx, repo)
			if err != nil {
				return "", err
			}
			fullRepo := repo
			if !strings.Contains(fullRepo, "/") {
				fullRepo = cfg.Project.Org + "/" + fullRepo
			}
			for _, pr := range prs {
				if pr.Number <= 0 {
					return "", fmt.Errorf("invalid open pull request in %s", repo)
				}
				view, err := reader.PullView(ctx, repo, pr.Number)
				if err != nil {
					return "", err
				}
				if view.Number != pr.Number || (!strings.EqualFold(view.State, "open") && !strings.EqualFold(view.State, "closed")) {
					return "", fmt.Errorf("invalid pull request response for %s#%d", repo, pr.Number)
				}
				if !strings.EqualFold(view.State, "open") {
					continue
				}
				for _, linked := range github.ClosingIssueRefs(view.Title+"\n"+view.Body, fullRepo) {
					if linked == number {
						return fmt.Sprintf("%s%d", github.ClaimBlockReasonOpenPRPrefix, pr.Number), nil
					}
				}
			}
		}
		if !contributor {
			return "", nil
		}
		for _, label := range issue.Labels {
			if strings.EqualFold(strings.TrimSpace(label), claims.ClaimedByHumanLabel) {
				return claims.HumanClaimReason("human claim label", ""), nil
			}
		}
		// A per-contributor Forgejo user
		// (forgejo.integration.contributor_identities) names one person, so
		// their assignment or /claim is a real signal and counts (#21125).
		// The shared contributor_login is any contributor's, so it is still
		// ignored rather than allowed to block the issue for everyone.
		sharedLogin := ""
		if in := cfg.Forgejo.Integration; in != nil {
			sharedLogin = strings.TrimSpace(in.ContributorLogin)
		}
		isShared := func(login string) bool {
			login = strings.TrimSpace(login)
			return login != "" && sharedLogin != "" && strings.EqualFold(login, sharedLogin)
		}
		for _, assignee := range issue.Assignees {
			if !isShared(assignee) {
				return claims.HumanClaimReason("assignee", assignee), nil
			}
		}
		comments, err := reader.IssueComments(ctx, repo, number)
		if err != nil {
			return "", err
		}
		sort.SliceStable(comments, func(i, j int) bool {
			if comments[i].CreatedAt.Equal(comments[j].CreatedAt) {
				return comments[i].ID < comments[j].ID
			}
			return comments[i].CreatedAt.Before(comments[j].CreatedAt)
		})
		standing := make(map[string]string)
		for _, comment := range comments {
			if !forgeClaimComment.MatchString(comment.Body) && !forgeUnclaimComment.MatchString(comment.Body) {
				continue
			}
			author := strings.TrimSpace(comment.Author)
			if author == "" {
				return "", fmt.Errorf("claim comment has no author on %s#%d", repo, number)
			}
			if isShared(author) {
				continue
			}
			key := strings.ToLower(author)
			if forgeUnclaimComment.MatchString(comment.Body) {
				delete(standing, key)
			} else {
				standing[key] = author
			}
		}
		for _, author := range standing {
			return claims.HumanClaimReason("/claim comment", author), nil
		}
		return "", nil
	}
}
