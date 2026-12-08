package dashboard

import (
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/evidence"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// Per-person clanker counts for the activity monitor
// (hivecommons/hive#22383). The monitor's rows name people in two places -
// an item's author and its claimant - and the owner wants the clanker's
// tally (issues filed, PRs opened, PRs merged, claims) available on demand
// without adding a single always-on counter to the row. The payload
// therefore carries one StageTrackerPerson per login the current feed
// names, and the SPA reveals it in a hover popover on the person's
// avatar/name plus an optional group-by-contributor view whose headers
// carry one muted count chip.
//
// The counts fold aggregates the dashboard already keeps, so the build
// costs no GitHub call:
//
//   - issues filed: the durable issue-activity rollup
//     (issue_activity_rollup.go), which the metrics collector already
//     maintains for every author;
//   - PRs opened / merged: the review-evidence bundles
//     (loadEvidenceBundles, memoised per file), whose per-PR fold carries
//     the author login, the attribution markers' backend / model and the
//     merge event;
//   - claims: the clanker-resolution ledger's per-user records and pending
//     grabs (a clanker's relay history, durable); a person's claims are the
//     worker-claim ledger's live entries - the hive keeps no per-person
//     claim history, so a person's all-time count is what it holds now.
//
// "All-time" therefore means "over what the spoke's own ledgers retain",
// not a GitHub-wide total: the rollup prunes issues closed past
// issueActivityRetention, the evidence tree holds the PRs this hive
// reviewed, and the clanker ledger caps itself at clankerMaxRecords. The
// popover says counts, not certainties, and every source degrades to zero
// rather than failing the build.
//
// A person without a registered clanker (no contributor-hub profile) gets
// the same tallies under their own login - their plain human counts - with
// no clanker marker and no agent identity.

// stageTrackerPersonWeek is the trailing window behind every *_week count.
const stageTrackerPersonWeek = 7 * 24 * time.Hour

// StageTrackerPerson is one login's tallies for the hover popover. Login is
// the GitHub login as the feed spelled it; every count is over the sources
// listed in the file comment, all-time and over the trailing week.
type StageTrackerPerson struct {
	Login string `json:"login"`
	// Clanker is true when the login has a contributor-hub profile on this
	// hive, so its connected clanker did the work. Backend and Model are
	// that clanker's agent identity: the profile's registered CLI backend
	// and model, else the attribution markers the evidence bundles carry.
	Clanker bool   `json:"clanker,omitempty"`
	Backend string `json:"backend,omitempty"`
	Model   string `json:"model,omitempty"`
	// IssuesFiled counts issues the rollup attributes to the login.
	IssuesFiled     int `json:"issues_filed"`
	IssuesFiledWeek int `json:"issues_filed_week"`
	// PROpened counts PRs the evidence fold attributes to the login.
	PROpened     int `json:"prs_opened"`
	PROpenedWeek int `json:"prs_opened_week"`
	// PRMerged counts those PRs a merge event resolved.
	PRMerged     int `json:"prs_merged"`
	PRMergedWeek int `json:"prs_merged_week"`
	// Claims counts the login's recorded grabs (a clanker's relay history)
	// or, for a person, the claim ledger's live entries.
	Claims     int `json:"claims"`
	ClaimsWeek int `json:"claims_week"`
}

// clankerGrabCount is one clanker's grab tally: records total and the share
// grabbed within the week window.
type clankerGrabCount struct {
	total int
	week  int
}

// clankerGrabCounts counts, per lowercased username, the ledger's PR
// records - each began as a relay grab - plus its still-pending grabs
// (LinkPR consumes a grab when it writes the record, so no grab counts
// twice), and how many of those grabs began within window of now.
// Caller-facing counts only; the rows the contributors API serves stay
// clankerRows.
func (l *clankerLedger) clankerGrabCounts(now time.Time, window time.Duration) map[string]clankerGrabCount {
	out := map[string]clankerGrabCount{}
	if l == nil {
		return out
	}
	count := func(u string, at time.Time) {
		if u == "" {
			return
		}
		c := out[u]
		c.total++
		if !at.IsZero() && !at.After(now) && now.Sub(at) <= window {
			c.week++
		}
		out[u] = c
	}
	l.mu.Lock()
	for _, rec := range l.prs {
		count(strings.ToLower(strings.TrimSpace(rec.Username)), rec.GrabbedAt)
	}
	for k, at := range l.grabs {
		user, _, ok := strings.Cut(k, "|")
		if !ok {
			continue
		}
		count(user, at)
	}
	l.mu.Unlock()
	return out
}

// stageTrackerPersonLogins gathers the logins the feed names: every item's
// author and linked-PR authors of the person / clanker kinds, plus every
// person or clanker claimant. Hive agents and outside bots are skipped -
// the popover is a per-person surface.
func stageTrackerPersonLogins(items []StageTrackerItem) []string {
	seen := map[string]bool{}
	add := func(login, kind string) {
		login = strings.TrimSpace(login)
		if login == "" {
			return
		}
		switch kind {
		case authorKindHuman, authorKindClanker:
		default:
			return
		}
		// An external automation account can arrive typed clanker (the
		// registry rule never ran, the label guessed): the suffix is the
		// codebase's bot marker, and no bot is a person.
		if strings.HasSuffix(strings.ToLower(login), botLoginSuffix) {
			return
		}
		seen[strings.ToLower(login)] = true
	}
	for _, it := range items {
		add(it.Author, it.AuthorKind)
		for _, lp := range it.LinkedPRs {
			add(lp.Author, lp.AuthorKind)
		}
		if c := it.Claimant; c != nil {
			switch c.Kind {
			case claimantKindClanker:
				add(c.Login, authorKindClanker)
			case claimantKindPerson:
				add(c.Login, authorKindHuman)
			}
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// stageTrackerPeople builds the per-person tallies for the logins the feed
// names. Every source is optional: a missing rollup, an unreadable evidence
// tree or an off claim ledger just leaves the matching counts at zero, so
// the tracker never fails to build over the popover's data.
func (s *Server) stageTrackerPeople(items []StageTrackerItem, now time.Time) []StageTrackerPerson {
	logins := stageTrackerPersonLogins(items)
	if len(logins) == 0 {
		return nil
	}
	byLogin := make(map[string]*StageTrackerPerson, len(logins))
	out := make([]StageTrackerPerson, 0, len(logins))
	for _, login := range logins {
		p := &StageTrackerPerson{Login: login}
		byLogin[login] = p
		out = append(out, *p)
	}
	// The registry first, so the counts below can fill around it: a profile
	// marks the clanker and carries its registered agent identity.
	// findContributor is a bounded disk read per distinct login.
	for _, login := range logins {
		p := byLogin[login]
		if profile := findContributor(login); profile != nil {
			p.Clanker = true
			p.Backend = strings.TrimSpace(profile.CLIBackend)
			p.Model = strings.TrimSpace(profile.Model)
		}
	}
	// Issues filed, from the durable rollup the metrics collector keeps.
	for _, a := range loadIssueActivityRollup(issueActivityPath).Issues {
		login := strings.ToLower(strings.TrimSpace(a.Author))
		p := byLogin[login]
		if p == nil || a.CreatedAt.IsZero() || a.CreatedAt.After(now) {
			continue
		}
		p.IssuesFiled++
		if now.Sub(a.CreatedAt) <= stageTrackerPersonWeek {
			p.IssuesFiledWeek++
		}
	}
	// PRs opened / merged, from the evidence bundles' per-PR fold. The
	// attribution markers on an agent-authored PR fill the agent identity
	// the registry left empty - a clanker whose profile never recorded a
	// backend or model, or an agent author with no profile at all.
	if verifier, err := s.reviewEvidenceVerifier(); err == nil {
		if bundles, _, err := loadEvidenceBundles(ghpkg.ReviewEvidenceRoot, verifier); err == nil {
			for _, pr := range evidence.FoldPRs(bundles, "", "") {
				if pr == nil || pr.Bundle == nil {
					continue
				}
				login := strings.ToLower(strings.TrimSpace(pr.Bundle.Author.Login))
				p := byLogin[login]
				if p == nil {
					continue
				}
				opened := pr.OpenedAt
				if !opened.IsZero() && !opened.After(now) {
					p.PROpened++
					if now.Sub(opened) <= stageTrackerPersonWeek {
						p.PROpenedWeek++
					}
				}
				if pr.Merge != nil && !pr.Merge.At.IsZero() && !pr.Merge.At.After(now) {
					p.PRMerged++
					if now.Sub(pr.Merge.At) <= stageTrackerPersonWeek {
						p.PRMergedWeek++
					}
				}
				if pr.Bundle.Author.Kind == evidence.AuthorAgent {
					if p.Backend == "" {
						p.Backend = strings.TrimSpace(pr.Bundle.Author.Backend)
					}
					if p.Model == "" {
						p.Model = strings.TrimSpace(pr.Bundle.Author.Model)
					}
				}
			}
		}
	}
	// Claims: a clanker's are the relay's grab history (records plus pending
	// grabs); a person's are the live claim ledger - the hive keeps no
	// per-person claim history - so a contributor's live claim is already
	// inside its grab count and is not counted again here.
	for login, c := range s.clankerLedger().clankerGrabCounts(now, stageTrackerPersonWeek) {
		if p := byLogin[login]; p != nil {
			p.Claims += c.total
			p.ClaimsWeek += c.week
		}
	}
	if l := s.claimsLedger(); l != nil {
		for _, c := range l.List() {
			if c.Kind != claims.KindHuman {
				continue
			}
			p := byLogin[strings.ToLower(strings.TrimSpace(c.Holder))]
			if p == nil {
				continue
			}
			p.Claims++
			if !c.ClaimedAt.IsZero() && !c.ClaimedAt.After(now) && now.Sub(c.ClaimedAt) <= stageTrackerPersonWeek {
				p.ClaimsWeek++
			}
		}
	}
	for i := range out {
		out[i] = *byLogin[out[i].Login]
	}
	return out
}
