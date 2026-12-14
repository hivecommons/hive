package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/github"
)

// contributeIssueGate routes the read by repository before selecting a client;
// a same-named GitHub repository must never answer for a Forgejo issue. The
// GitHub client is resolved per call, because App setup can finish after boot
// and adoptGitHubClient swaps the client at runtime.
func contributeIssueGate(cfg *config.Config, client func() *github.Client) func(context.Context, string, int) (github.IssueAssignGate, error) {
	return func(ctx context.Context, repo string, number int) (github.IssueAssignGate, error) {
		if cfg.ForgeKindForRepo(repo) == config.ForgeGitHub {
			var gh *github.Client
			if client != nil {
				gh = client()
			}
			if gh == nil {
				return github.IssueAssignGate{}, fmt.Errorf("GitHub live issue gate unavailable for %s: %w", repo, github.ErrNoGitHubClient)
			}
			return gh.IssueAssignBlockReason(ctx, repo, number)
		}
		if cfg.ForgeKindForRepo(repo) != config.ForgeForgejo {
			return github.IssueAssignGate{}, fmt.Errorf("live issue gate unavailable for forge %s", cfg.ForgeKindForRepo(repo))
		}
		adapter, err := forgeListerForRepo(cfg, repo)
		if err != nil {
			return github.IssueAssignGate{}, err
		}
		reader, ok := adapter.(forge.ReadAPI)
		if !ok {
			return github.IssueAssignGate{}, fmt.Errorf("forge issue reader unavailable for %s", repo)
		}
		issue, err := reader.IssueView(ctx, repo, number)
		if err != nil {
			return github.IssueAssignGate{}, err
		}
		if issue.Number != number || (!strings.EqualFold(issue.State, "open") && !strings.EqualFold(issue.State, "closed")) {
			return github.IssueAssignGate{}, fmt.Errorf("invalid forge issue response for %s#%d", repo, number)
		}
		out := github.IssueAssignLabelGate(issue.Labels, issue.Body, holdLabelsForConfig(cfg), cfg.Governor.Claims.EffectiveNeverClaimLabels(), cfg.Project.IssueFilter.NeedsDecisionLabel())
		out.Closed = strings.EqualFold(issue.State, "closed")
		if issue.IsPull {
			out.Reason = github.ClaimBlockReasonPullRequest
		} else if out.Reason == "" && out.Closed {
			out.Reason = github.ClaimBlockReasonIssueClosed
		}
		switch reason := newForgeIssueGate(cfg).classifyIssue(issue.Author, issue.Labels); reason {
		case forgeGateHold:
			out.Held = true
			if out.Reason == "" {
				out.Reason = github.ClaimBlockReasonHold
			}
		case forgeGateReporterTriage:
			out.AwaitingTriage = true
			if out.Reason == "" {
				out.Reason = reason
			}
		case "":
		default:
			if out.Reason == "" {
				out.Reason = reason
			}
		}
		return out, nil
	}
}

// forgejoHiveLogin resolves the hive's own Forgejo user for repo through the
// forgejo.login binding (#20059): GET /user with the hive's token, with
// forgejo.login used only when Forgejo refuses that read. A Forgejo
// contributor credential acting as this user is refused before it is handed
// out, so contributor work never passes as hive-authored.
func forgejoHiveLogin(ctx context.Context, cfg *config.Config, repo string) (string, error) {
	api, err := forgejoSweepAPIForRepo(cfg, repo)
	if err != nil {
		return "", err
	}
	return api.Self(ctx)
}

// verifyForgejoContributorCredential is the dashboard's Forgejo contributor
// credential check: identity against the hive's login and a permission read
// of every other repository (forge.VerifyForgejoContributorCredential).
func verifyForgejoContributorCredential(ctx context.Context, c dashboard.ForgejoContributorCredentialCheck) error {
	_, err := forge.VerifyForgejoContributorCredential(ctx, forge.ForgejoContributorCheck{
		BaseURL:          c.BaseURL,
		Token:            c.Token,
		Repo:             c.Repo,
		HiveLogin:        c.HiveLogin,
		ContributorLogin: c.ContributorLogin,
		ProbeRepos:       c.ProbeRepos,
	})
	return err
}
