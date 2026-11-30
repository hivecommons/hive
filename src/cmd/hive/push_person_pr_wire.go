package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/proxy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/github"
)

// The push relays' person's-PR rule (#20631). The egress proxy refuses a
// lane push onto the head branch of a PR a person opened (#19545); the
// control-plane push relays push with a hive-minted token and never pass
// through it, so each applies the same rule itself, through the proxy's
// shared decision (proxy.PersonPRBranchRefusal / PersonPRHeadRefusal) and
// the same ownership inputs: the App bot login and the audit trail of PRs
// the relay opened.

// githubPersonPRHeadCheck is the GitHub push watcher's check for client.
// The logins are read per call, since the App bot login is learned after
// boot and cfg reloads.
func (b *boot) githubPersonPRHeadCheck(client *github.Client) github.PersonPRHeadCheck {
	owners := &reviewThreadOwners{
		org: func() string { return b.cfg.Project.Org },
		load: func(org string, since time.Time) map[string]string {
			return auditPRAgentsOpened(org, since, "")
		},
		now: time.Now,
	}
	own := proxy.PRHeadOwnership{
		HiveLogins: func() ([]string, error) {
			return []string{client.AppBotLogin(), b.cfg.GitHub.BotLogin()}, nil
		},
		OwnPR: func(repo string, number int) (bool, error) {
			_, ok := owners.owner(repo, number)
			return ok, nil
		},
	}
	return func(get func(string) ([]byte, error), apiBase, repo, branch string) (string, error) {
		return proxy.PersonPRBranchRefusal(get, apiBase, "push", repo, branch, own)
	}
}

// forgeRepoOpenChangeRequests lists repo's open PRs on its forge. It is a
// variable so tests can substitute a fake.
var forgeRepoOpenChangeRequests = func(ctx context.Context, cfg *config.Config, repo string) ([]forge.ChangeRequest, error) {
	l, err := forgeListerForRepo(cfg, repo)
	if err != nil {
		return nil, err
	}
	return l.ListOpenChangeRequests(ctx, repo)
}

// forgePersonPRHeadRefusal is the forge push relay's check. The forge
// adapters list open PRs only, with author, labels and source branch, so
// this is the fail-closed form of the rule: a push is refused when any open
// PR whose source branch is branch, or whose source branch the forge did not
// report, was not opened by the hive (the configured forge user or App bot)
// and lacks merge-method/merge. A source branch of the same name from a fork
// is refused too. A listing that fails is an error (the caller retries).
func forgePersonPRHeadRefusal(ctx context.Context, cfg *config.Config, repo, branch string) (string, error) {
	crs, err := forgeRepoOpenChangeRequests(ctx, cfg, repo)
	if err != nil {
		return "", fmt.Errorf("listing open PRs: %w", err)
	}
	var heads []proxy.PRHead
	for _, cr := range crs {
		if src := strings.TrimSpace(cr.SourceBranch); src != "" && src != branch {
			continue
		}
		if cr.Number <= 0 || strings.TrimSpace(cr.Author) == "" {
			return "", fmt.Errorf("the forge listed an open PR without a number or author")
		}
		heads = append(heads, proxy.PRHead{Repo: repo, Number: cr.Number, Author: cr.Author, Labels: cr.Labels})
	}
	own := proxy.PRHeadOwnership{
		HiveLogins: func() ([]string, error) { return forgeHiveCommitIdentities(cfg).Logins, nil },
	}
	return proxy.PersonPRHeadRefusal(heads, "push", branch, own)
}
