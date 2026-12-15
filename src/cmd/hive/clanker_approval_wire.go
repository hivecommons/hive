package main

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/github"
)

// Wiring for the clanker-requested policy's approval sources and mode-entry
// state (hivecommons/hive#23935). cmd/hive assembles the "approved for this
// repository" predicate from three checks and injects it into the GitHub
// client, the way the reporter-trust predicates are wired. The
// trusted-reporter check itself is unchanged: approval for PRs is separate
// from reporter trust, which keeps issue admission and the reporter-trust
// merge hold exactly as they were.

// clankerApproval answers whether the PR author is approved for one
// repository, using the live contributor registry. See clankerApprovalWith
// for the rules.
func (b *boot) clankerApproval(repo, login string, id int64, association string) (github.ClankerApproval, error) {
	return clankerApprovalWith(b.cfg, dashboard.ContributorTierAndVerifiedByLogin, repo, login, id, association)
}

// clankerApprovalWith answers whether the PR author is approved for one
// repository: by the unchanged trusted-reporter check, by the approved
// account list (matched on the GitHub account ID, so a rename keeps the
// account approved), or by a contributor trust tier the repository approves
// (only when the profile has proven it owns the login, and never when the
// profile is revoked). Any single source approves. When none does, the
// fixed reason codes say why each source failed.
func clankerApprovalWith(cfg *config.Config, tierLookup func(login string) (tier string, verified, ok bool), repo, login string, id int64, association string) (github.ClankerApproval, error) {
	login = strings.TrimSpace(login)
	rt := cfg.Project.IssueFilter.ReporterTrust
	p := cfg.ClankerRequestedPolicyForRepo(repo)

	approved := false
	var reasons []github.ClankerReason

	// Source 1: repository association and trusted reporters, the check the
	// policy always used.
	if rt.Trusted(login, association) {
		approved = true
	} else {
		reasons = append(reasons, github.ClankerReasonNoAssociation)
	}

	// Source 2: the approved account list, matched on the account ID.
	if _, onList := p.ApprovedIDs[id]; onList {
		approved = true
	} else {
		reasons = append(reasons, github.ClankerReasonNotOnAccountList)
	}

	// Source 3: a contributor trust tier the repository approves. A tier
	// approves only a verified login; a revoked profile never approves.
	tier, verified, hasProfile := tierLookup(login)
	switch {
	case !hasProfile:
		reasons = append(reasons, github.ClankerReasonNoProfile)
	case strings.EqualFold(strings.TrimSpace(tier), dashboard.ContributorTierRevoked):
		reasons = append(reasons, github.ClankerReasonContributorRevoked)
	case !verified:
		reasons = append(reasons, github.ClankerReasonLoginUnverified)
	case !clankerTierApproved(p.ApprovedTiers, tier):
		reasons = append(reasons, github.ClankerReasonTierNotApproved)
	default:
		approved = true
	}

	if approved {
		return github.ClankerApproval{Approved: true}, nil
	}
	return github.ClankerApproval{Reasons: reasons}, nil
}

func clankerTierApproved(tiers []string, tier string) bool {
	for _, t := range tiers {
		if strings.EqualFold(strings.TrimSpace(t), strings.TrimSpace(tier)) {
			return true
		}
	}
	return false
}

// lazyClankerModeEntries resolves the dashboard server's mode-entry state
// per call: the client is configured before the server exists, and a hive
// whose dashboard never came up still runs (with no entry times, which makes
// close mode park rather than close).
type lazyClankerModeEntries struct{ b *boot }

func (l lazyClankerModeEntries) resolve() github.ClankerModeEntries {
	if l.b == nil || l.b.dashSrv == nil {
		return nil
	}
	if entries := l.b.dashSrv.ClankerModeEntries(); entries != nil {
		return entries
	}
	return nil
}

func (l lazyClankerModeEntries) EnteredAt(repo string, action config.ClankerAction) (time.Time, bool) {
	if e := l.resolve(); e != nil {
		return e.EnteredAt(repo, action)
	}
	return time.Time{}, false
}

func (l lazyClankerModeEntries) MarkSeenApproved(repo string, number int, at time.Time) {
	if e := l.resolve(); e != nil {
		e.MarkSeenApproved(repo, number, at)
	}
}

func (l lazyClankerModeEntries) SeenApproved(repo string, number int) bool {
	if e := l.resolve(); e != nil {
		return e.SeenApproved(repo, number)
	}
	return false
}

func (l lazyClankerModeEntries) MarkReportedWouldClose(repo string, number int, at time.Time) {
	if e := l.resolve(); e != nil {
		e.MarkReportedWouldClose(repo, number, at)
	}
}

func (l lazyClankerModeEntries) ReportedWouldClose(repo string, number int) bool {
	if e := l.resolve(); e != nil {
		return e.ReportedWouldClose(repo, number)
	}
	return false
}

func (l lazyClankerModeEntries) PrunePR(repo string, number int) {
	if e := l.resolve(); e != nil {
		e.PrunePR(repo, number)
	}
}

// installClankerRequestedPolicy wires the policy's predicates into the
// GitHub client: the per-repository policy resolver, the approval check,
// the durable relay provenance and the mode-entry state. It also seeds the
// hourly safety limit from the audit log so a restart within the hour keeps
// the count.
func (b *boot) installClankerRequestedPolicy(client *github.Client) {
	if client == nil || b.cfg == nil {
		return
	}
	client.SetClankerPolicy(func(repo string) config.ClankerPolicy {
		return b.cfg.ClankerRequestedPolicyForRepo(repo)
	})
	client.SetClankerApproval(b.clankerApproval)
	client.SetRelayPR(func(repo string, number int, login string) bool {
		// The live claim covers the window before task completion, when the
		// ledger is written; the ledger covers everything after.
		if b.relayContributor(login) {
			return true
		}
		return b.dashSrv != nil && b.dashSrv.ClankerLedgerHasPR(repo, number)
	})
	client.SetClankerModeEntries(lazyClankerModeEntries{b: b})
	// Review dispatch and verdict refresh consult the client's close-mode
	// review hold, so an unapproved author's PR gets no review work before
	// the policy decides (hivecommons/hive#23935).
	reviewClankerBlocked = func(repo string, number int, labels []string) bool {
		return client.ClankerRequestedBlocksReview(repo, number, labels)
	}
	b.reconcileClankerModeEntries()
	b.seedClankerSafetyLimit(client)
}

// reconcileClankerModeEntries records new mode entries whenever a
// repository's effective action changed, through whatever setting: the
// repository's own, the hive-wide action or the hive-wide switch. Called at
// boot, after every settings save that touches the policy, and on config
// reload.
func (b *boot) reconcileClankerModeEntries() {
	if b.cfg == nil || b.dashSrv == nil {
		return
	}
	entries := b.dashSrv.ClankerModeEntries()
	if entries == nil {
		return
	}
	effective := make(map[string]config.ClankerAction, len(b.cfg.Project.Repos))
	for _, repo := range b.cfg.Project.Repos {
		qualified := config.QualifyRepo(b.cfg.Project.Org, repo)
		effective[qualified] = b.cfg.ClankerRequestedPolicyForRepo(qualified).Action
	}
	entries.Reconcile(effective, time.Now())
}

// seedClankerSafetyLimit replays the last hour's automatic closes into the
// per-repository hourly limit.
func (b *boot) seedClankerSafetyLimit(client *github.Client) {
	if b.dashSrv == nil {
		return
	}
	closes := b.dashSrv.ClankerRequestedCloseTimes(time.Now().Add(-time.Hour))
	for repo, at := range closes {
		client.SeedClankerRequestedCloses(repo, at)
	}
}
