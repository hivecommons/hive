package dashboard

import (
	"strings"
	"time"
)

// Per-person clanker counts for the Activity monitor's hover popover and
// its group-by-contributor headers (hivecommons/hive#22383).
//
// The block is built once per tracker payload from what the build already
// holds — the open items, their live claims and the PR attribution
// trailers, plus the durable merged ledger — so it costs no GitHub call.
// "All on record" therefore means everything this spoke holds: every open
// issue and PR, every live claim, and the merged ledger's retention
// (mergedLedgerRetention). "This week" is the trailing seven days.

// stageTrackerPeopleWeek is the "this week" window of the person counts.
const stageTrackerPeopleWeek = 7 * 24 * time.Hour

// StageTrackerPersonCounts is one window of a person's counts.
type StageTrackerPersonCounts struct {
	// IssuesFiled counts open issues the person filed.
	IssuesFiled int `json:"issues_filed"`
	// PRsOpened counts pull requests the person opened: open ones, plus
	// (all on record only) the merged ledger's PRs they authored.
	PRsOpened int `json:"prs_opened"`
	// PRsMerged counts the merged ledger's PRs the person authored.
	PRsMerged int `json:"prs_merged"`
	// Claims counts the open items whose live claim the person holds
	// (their own, or their clanker's).
	Claims int `json:"claims"`
}

// StageTrackerPerson is one person's entry in StageTrackerResponse.People.
type StageTrackerPerson struct {
	Login string `json:"login"`
	// Kind is the author kind the person's items carry (clanker, human,
	// hive; "" unknown).
	Kind string `json:"kind,omitempty"`
	// Clanker is true when the person has a registered clanker: a
	// contributor-hub registration, or a clanker author / claim kind on
	// one of their items. False means the counts are their plain human
	// counts.
	Clanker bool `json:"clanker,omitempty"`
	// Agent, Backend and Model are the clanker identity from the newest of
	// the person's open PRs that carries a `— hive:` attribution trailer
	// (agent=… backend=… model=…); empty when none does.
	Agent   string `json:"agent,omitempty"`
	Backend string `json:"backend,omitempty"`
	Model   string `json:"model,omitempty"`
	// Week and AllTime are the trailing-seven-day and all-on-record counts.
	Week    StageTrackerPersonCounts `json:"week"`
	AllTime StageTrackerPersonCounts `json:"all_time"`
}

// stageTrackerPeopleKey is the People map key for a login ("" = none).
func stageTrackerPeopleKey(login string) string {
	return strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(login), "@")))
}

// stageTrackerPeople builds the People block from the payload's items, the
// merged ledger's entries and the clanker registry. Pure: isClankerOwner
// may be nil (no registry), merged may be empty.
func stageTrackerPeople(items []StageTrackerItem, merged []MergedLedgerEntry, isClankerOwner func(string) bool, now time.Time) map[string]StageTrackerPerson {
	out := map[string]StageTrackerPerson{}
	weekStart := now.Add(-stageTrackerPeopleWeek)
	inWeek := func(t *time.Time) bool { return t != nil && !t.Before(weekStart) && !t.After(now.Add(time.Minute)) }
	attrAt := map[string]time.Time{}
	get := func(login string) (string, StageTrackerPerson) {
		key := stageTrackerPeopleKey(login)
		if key == "" {
			return "", StageTrackerPerson{}
		}
		p, ok := out[key]
		if !ok {
			p = StageTrackerPerson{Login: strings.TrimPrefix(strings.TrimSpace(login), "@")}
		}
		return key, p
	}
	for i := range items {
		it := &items[i]
		if key, p := get(it.Author); key != "" {
			if p.Kind == "" || it.AuthorKind == authorKindClanker {
				p.Kind = it.AuthorKind
			}
			if it.AuthorKind == authorKindClanker {
				p.Clanker = true
			}
			switch it.Kind {
			case "pr":
				p.AllTime.PRsOpened++
				if inWeek(it.CreatedAt) {
					p.Week.PRsOpened++
				}
				if it.attrBackend != "" || it.attrModel != "" || it.attrAgent != "" {
					at := time.Time{}
					if it.CreatedAt != nil {
						at = *it.CreatedAt
					}
					if prev, seen := attrAt[key]; !seen || at.After(prev) {
						attrAt[key] = at
						p.Agent, p.Backend, p.Model = it.attrAgent, it.attrBackend, it.attrModel
					}
				}
			default:
				p.AllTime.IssuesFiled++
				if inWeek(it.CreatedAt) {
					p.Week.IssuesFiled++
				}
			}
			out[key] = p
		}
		// A claim read off the PR's own author is that authorship, already
		// counted above, not a separate claim.
		if c := it.Claimant; c != nil && c.Source != claimantSourceAuthor {
			if key, p := get(c.Login); key != "" {
				if c.Kind == claimantKindClanker {
					p.Clanker = true
				}
				p.AllTime.Claims++
				if inWeek(c.Since) {
					p.Week.Claims++
				}
				out[key] = p
			}
		}
	}
	for _, e := range merged {
		key, p := get(e.Author)
		if key == "" {
			continue
		}
		p.AllTime.PRsMerged++
		p.AllTime.PRsOpened++
		at := e.MergedAt
		if inWeek(&at) {
			p.Week.PRsMerged++
		}
		out[key] = p
	}
	for key, p := range out {
		if !p.Clanker && isClankerOwner != nil && isClankerOwner(p.Login) {
			p.Clanker = true
		}
		if p.Clanker && p.Kind == "" {
			p.Kind = authorKindClanker
		}
		out[key] = p
	}
	return out
}
