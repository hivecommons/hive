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
	// ContributorID is the relay identity (c-<hex>) when the profile store
	// knows this login. It is an identity, never a login, and never a source
	// for an avatar URL; the hover shows it so a face can be tied to its relay.
	ContributorID string `json:"contributor_id,omitempty"`
	// Tier is the contributor trust tier the profile records ("trusted",
	// "contributor", "newcomer"). Empty when the login has no profile.
	Tier string `json:"tier,omitempty"`
	// Working is the items this person is working on right now: the live
	// claims held on the payload's open items (the same set Claims counts),
	// so it is a current load, not a historical total. Never omitted: every
	// person in the block has a counted load, so a zero is a sourced zero and
	// the hover shows it ("0 working") rather than dropping the stat.
	Working int `json:"working"`
	// Role is the agent role the person's live Clanker reports, and Admitted
	// says the hive admitted it through the grant gate. Role may also come
	// from an external presence row (a worker the dashboard can only see by
	// heartbeat); Admitted is set only by a relay connection the hub admitted,
	// so a display-only worker never reads as admitted. A login with no live
	// role keeps them empty/false rather than guessing one from the
	// contribution history.
	Role     string `json:"role,omitempty"`
	Admitted bool   `json:"admitted,omitempty"`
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

// stageTrackerProfileIndex maps each profile by its lowercased GitHub login
// and by its contributor id (c-<hex>), the two matches findContributor's slow
// path accepts, so a login that arrives as a relay identity resolves too.
// The login key is stageTrackerPeopleKey, so a lookup by that key never
// collides with an id (ids carry the "c-" prefix; logins are indexed bare).
func stageTrackerProfileIndex(profiles []ContributorProfile) map[string]*ContributorProfile {
	index := make(map[string]*ContributorProfile, 2*len(profiles))
	for i := range profiles {
		if key := stageTrackerPeopleKey(profiles[i].GitHubUsername); key != "" {
			// First listed wins on a case clash, as in findContributor.
			if _, dup := index[key]; !dup {
				index[key] = &profiles[i]
			}
		}
		if id := strings.TrimSpace(profiles[i].ContributorID); id != "" {
			if _, dup := index[id]; !dup {
				index[id] = &profiles[i]
			}
		}
	}
	return index
}

// stageTrackerProfileLookup resolves one person's login against the index:
// by case-insensitive login first, then as a contributor id.
func stageTrackerProfileLookup(index map[string]*ContributorProfile, login string) *ContributorProfile {
	if p := index[stageTrackerPeopleKey(login)]; p != nil {
		return p
	}
	return index[strings.TrimSpace(login)]
}

// enrichStageTrackerPeople fills the identity facts the item pass cannot know:
// the relay contributor id and trust tier from the profile store, the current
// load from the live claims already counted, and the role a live Clanker is
// admitted for. Every field is left at its zero value when the hive has no
// source for it, so the hover built from this block never invents one.
//
// It runs once per tracker build, not per hover: the whole point is that a
// hover is a map lookup on the client.
func (s *Server) enrichStageTrackerPeople(people map[string]StageTrackerPerson) {
	if s == nil || len(people) == 0 {
		return
	}
	var roles map[string]FrontendClankerAgent
	if s.contributeHub != nil {
		roles = map[string]FrontendClankerAgent{}
		for _, run := range s.contributeHub.ClankerAgents(time.Now()) {
			key := stageTrackerPeopleKey(run.Login)
			// A runner the hub refuses is not running that role for anyone.
			if key == "" || run.NotAuthorized {
				continue
			}
			// A login can have both a relay row and an external presence row.
			// The relay row carries the admission signal, so it wins: reading
			// the external row instead would clear Admitted for a contributor
			// whose relay really was admitted.
			if prev, ok := roles[key]; !ok || (run.Transport == "relay" && prev.Transport != "relay") {
				roles[key] = run
			}
		}
	}
	// One directory walk per build, not one per person: findContributor falls
	// back to a full profile scan on every miss, and most tracked logins never
	// registered, so resolving each person through it would be O(people x
	// profiles) disk reads on every build.
	profiles := stageTrackerProfileIndex(listContributorProfiles())
	for key, p := range people {
		if profile := stageTrackerProfileLookup(profiles, p.Login); profile != nil {
			p.ContributorID = strings.TrimSpace(profile.ContributorID)
			p.Tier = strings.TrimSpace(profile.TrustTier)
		}
		p.Working = p.AllTime.Claims
		if run, ok := roles[key]; ok {
			p.Role = run.Role
			// Admitted is the relay admission signal only. An external
			// presence row is display-only and carries no admission, so it
			// must not make a presence-only worker read as admitted.
			p.Admitted = run.Admitted
		}
		people[key] = p
	}
}
