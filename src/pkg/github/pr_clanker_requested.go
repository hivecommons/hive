package github

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
)

// The clanker-requested policy (hivecommons/hive#10766) is the human-authored
// PR sibling of the #9665 reporter-trust hold. With
// project.issue_filter.reporter_trust.clanker_requested on, an open PR whose
// author the operator does not trust, and which did not come through the
// contributor relay, gets the configured label (a hold label, so the PR is
// parked out of review and merge automation) and a one-shot pointer to
// ClankeR. Only a person releases it: once anyone but the App removes the
// label, the App never applies it to that PR again.

// ClankerRequestedNoticeMarker marks the one-shot notice on a parked PR.
const ClankerRequestedNoticeMarker = "<!-- hive:clanker-requested -->"

// ClankerRequestedCloseNoticeMarker marks the one-shot notice on a closed PR.
// It is deliberately not a prefix of the park marker (nor the other way
// round) so each notice kind is recognisable on its own.
const ClankerRequestedCloseNoticeMarker = "<!-- hive:clanker-requested:close -->"

// clankerRelayDocURL is the contributor-relay quick start the notices link
// to. It is pinned to this release line's documentation branch: the plan's
// release-line lookup found no build-time branch source, so the constant
// moves with the release the code ships in (v6).
const clankerRelayDocURL = "https://github.com/hivecommons/hive/blob/v6/src/docs/contributor-relay.md#basic-setup"

// clankerRequestedPointer is the shared "what ClankeR is" paragraph used by
// the issue-side wait comment and the PR-side notice.
const clankerRequestedPointer = "This project takes AI-assisted contributions through **ClankeR**, the hive's contributor relay: " +
	"you run a small relay on your own machine with the AI CLI and model of your choice, and the hive hands it queued work " +
	"and coordinates the resulting PRs. To get started, follow [Basic setup](" + clankerRelayDocURL + ")."

// DefaultClankerRequestedMaxNotices caps new clanker-requested parkings per
// governor poll, for the same reason as DefaultReporterTrustWaitMaxNotices:
// switching the policy on must not label an entire PR backlog at once.
const DefaultClankerRequestedMaxNotices = DefaultReporterTrustWaitMaxNotices

func newClankerRequestedBudget() *reporterTrustWaitBudget {
	return &reporterTrustWaitBudget{remaining: DefaultClankerRequestedMaxNotices}
}

// SetRelayContributor installs the live relay-provenance predicate: true when
// login holds a live contributor claim, so its PRs came through the relay and
// are never parked. nil knows no relay contributors.
func (c *Client) SetRelayContributor(fn func(login string) bool) {
	if c == nil {
		return
	}
	c.reporterTrustMu.Lock()
	defer c.reporterTrustMu.Unlock()
	c.relayContributor = fn
}

func (c *Client) isRelayContributor(login string) bool {
	if c == nil {
		return false
	}
	c.reporterTrustMu.RLock()
	fn := c.relayContributor
	c.reporterTrustMu.RUnlock()
	if fn == nil {
		return false
	}
	return fn(login)
}

// SetParkTextContributor installs the contributor-provenance predicate the
// park re-check reads (issue_park_recheck.go parkText). The embedder decides
// which contributors count; the contract is that the answer is durable — a
// registry-backed lookup rather than the live relay claim alone, which
// expires with the relay task lease (claims.DefaultContributorTTL) while the
// re-check runs days after the park. nil knows no contributors.
func (c *Client) SetParkTextContributor(fn func(login string) bool) {
	if c == nil {
		return
	}
	c.reporterTrustMu.Lock()
	defer c.reporterTrustMu.Unlock()
	c.parkTextContributor = fn
}

func (c *Client) isParkTextContributor(login string) bool {
	if c == nil {
		return false
	}
	c.reporterTrustMu.RLock()
	fn := c.parkTextContributor
	c.reporterTrustMu.RUnlock()
	if fn == nil {
		return false
	}
	return fn(login)
}

// SetRelayPR installs the durable relay-provenance predicate for the
// clanker-requested policy: true when this PR came through the contributor
// relay, either because a live contributor claim covers its author or because
// the relay ledger recorded the PR itself. The ledger half survives the relay
// task's lease, so a relay PR is never parked (or closed) after its task ends
// (hivecommons/hive#23935). nil knows no relay PRs; the live-claim predicate
// installed through SetRelayContributor keeps working on its own.
// The predicate always receives the repository as "owner/name".
func (c *Client) SetRelayPR(fn func(repo string, number int, login string) bool) {
	if c == nil {
		return
	}
	c.reporterTrustMu.Lock()
	defer c.reporterTrustMu.Unlock()
	c.relayPR = fn
}

func (c *Client) isRelayPR(repo string, number int, login string) bool {
	if c == nil {
		return false
	}
	c.reporterTrustMu.RLock()
	fn := c.relayPR
	c.reporterTrustMu.RUnlock()
	// The relay ledger stores a PR under "owner/name" (it reads that from
	// the PR's URL). The poll passes the repository as the hive lists it,
	// which is usually the bare name, so qualify it before asking
	// (hivecommons/hive#26564).
	if fn != nil && fn(c.clankerRepoKey(repo), number, login) {
		return true
	}
	// The live-claim predicate alone still answers when no combined
	// predicate was installed, so a client wired the pre-#23935 way keeps
	// its behaviour.
	return c.isRelayContributor(login)
}

func clankerRequestedAddendum(cc ReporterTrustClankerConfig) string {
	if addendum := strings.TrimSpace(cc.ReporterTrustClankerRequestedAddendum()); addendum != "" {
		return "\n\n" + addendum
	}
	return ""
}

// clankerRequestedNotice is the one-shot comment on a parked PR, rendered
// from the legacy hive-wide settings.
func clankerRequestedNotice(label string, cc ReporterTrustClankerConfig) string {
	return clankerParkNotice(config.ClankerPolicy{Label: label, Addendum: clankerRequestedAddendumTrimmed(cc)}, nil)
}

func clankerRequestedAddendumTrimmed(cc ReporterTrustClankerConfig) string {
	return strings.TrimSpace(cc.ReporterTrustClankerRequestedAddendum())
}

// IsClankerRequestedNotice reports whether a PR comment is the parking notice.
func IsClankerRequestedNotice(body string) bool {
	return strings.Contains(body, ClankerRequestedNoticeMarker)
}

func hasClankerRequestedNotice(comments []*gh.IssueComment, appBotLogin string) bool {
	for _, comment := range comments {
		if comment == nil {
			continue
		}
		if strings.TrimSpace(appBotLogin) != "" && !strings.EqualFold(safeGetLogin(comment.GetUser()), appBotLogin) {
			continue
		}
		if IsClankerRequestedNotice(comment.GetBody()) {
			return true
		}
	}
	return false
}

// clankerRequestedLabelRemovedByHuman reports whether anyone other than the
// App has ever removed label from the PR — the permanent release.
func (c *Client) clankerRequestedLabelRemovedByHuman(ctx context.Context, owner, repo string, number int, label string) (bool, error) {
	opts := &gh.ListOptions{PerPage: 100}
	for {
		events, resp, err := c.client.Issues.ListIssueEvents(ctx, owner, repo, number, opts)
		if err != nil {
			return false, fmt.Errorf("listing issue events for %s/%s#%d: %w", owner, repo, number, err)
		}
		for _, event := range events {
			if event == nil || event.GetEvent() != "unlabeled" || !strings.EqualFold(strings.TrimSpace(event.GetLabel().GetName()), label) {
				continue
			}
			actor := safeGetLogin(event.GetActor())
			if strings.TrimSpace(c.appBotLogin) == "" || !strings.EqualFold(actor, c.appBotLogin) {
				return true, nil
			}
		}
		if resp == nil || resp.NextPage == 0 {
			return false, nil
		}
		opts.Page = resp.NextPage
	}
}

func (c *Client) warnClankerRequested(msg, repo string, number int, err error) {
	if c == nil || c.logger == nil || err == nil {
		return
	}
	c.logger.Warn("clanker-requested "+msg, slog.String("repo", repo), slog.Int("number", number), slog.String("error", err.Error()))
}
