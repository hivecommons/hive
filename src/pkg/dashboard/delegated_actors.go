package dashboard

import (
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/review"
)

// The "let hive decide" dialog answers "what would hive do next?". The operator
// also needs "who has already been on this?", because on a contributor PR most
// of the work lands under one shared contributor identity and the GitHub review
// authors do not name it (2026-12).
//
// The projection below reads the hive's OWN records, four of them, and merges
// them per contributor:
//
//  1. review perspectives: review.Artifact items' ReportReceipts, which record
//     the perspective, the reporting agent (the relay's login for a Clanker
//     submission, an agent name for a resident reviewer) and the head;
//  2. fix-pr runs: the rework run log's TaskRunRecord entries whose FixPRs name
//     this item, each carrying the contributor login;
//  3. the claim ledger's actor trail for the item, plus its live claim;
//  4. external verdicts: these land in the same review artifact as (1) with the
//     submitter's login as the agent, so they are read there rather than from
//     GitHub's review authors.
//
// A record that names no actor is skipped rather than shown as a blank face.

// delegatedActorAction is the one thing an actor was last seen doing. It is a
// closed set so the client can render a stable word without interpreting free
// text.
const (
	delegatedActionReviewed = "reviewed"
	delegatedActionFixed    = "fixed"
	delegatedActionClaimed  = "claimed"
)

// delegatedActor is one contributor the hive can prove touched an item, as the
// modal renders it. Newest activity wins: the face is per contributor, and the
// role, action and head in the hover are that contributor's LAST action, so
// five perspectives from one person do not read as five different people.
type delegatedActor struct {
	// Login is the actor string the record carried: a GitHub login for a
	// Clanker submission, or an agent name for a resident reviewer.
	Login string `json:"login,omitempty"`
	// ContributorID is the relay identity (c-<hex>) when the login resolves to
	// a registered contributor. It is what makes an avatar safe to draw; an
	// unresolved actor keeps initials instead.
	ContributorID string `json:"contributorId,omitempty"`
	// Initials is the fallback face: the first characters of the actor, so a
	// row never depends on an image loading.
	Initials string `json:"initials,omitempty"`
	// Role is the perspective (review) or pipeline role that acted.
	Role string `json:"role,omitempty"`
	// Action is delegatedActionReviewed / fixed / claimed.
	Action string `json:"action,omitempty"`
	// Head is the commit the last action was on, short-form, when known.
	Head string `json:"head,omitempty"`
	// At is when that last action happened, RFC3339, empty when unknown.
	At string `json:"at,omitempty"`
	// Count is how many actions this contributor has on the item, so one face
	// can still say "four perspectives" without listing them.
	Count int `json:"count,omitempty"`
}

// delegatedActorEvent is one raw touch, before per-contributor folding.
type delegatedActorEvent struct {
	Login  string
	Role   string
	Action string
	Head   string
	At     time.Time
}

// actorInitials is the fallback face: at most two characters, upper case. It
// reads an agent name as happily as a login because both appear here.
func actorInitials(s string) string {
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "@"))
	if s == "" {
		return ""
	}
	// Agent names are hyphenated ("code-reviewer-sol"): the useful initials are
	// the first letter of the first two segments, not "CO".
	parts := strings.FieldsFunc(s, func(r rune) bool { return r == '-' || r == '_' || r == '.' || r == ' ' })
	if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
		return strings.ToUpper(string([]rune(parts[0])[:1]) + string([]rune(parts[1])[:1]))
	}
	r := []rune(s)
	if len(r) >= 2 {
		return strings.ToUpper(string(r[:2]))
	}
	return strings.ToUpper(s)
}

// mergeDelegatedActors folds raw touches into one entry per contributor, newest
// first. Ties break on the later action then the login, so the order is stable
// across builds and a page refresh never reshuffles the faces.
func mergeDelegatedActors(events []delegatedActorEvent) []delegatedActor {
	type folded struct {
		actor delegatedActor
		at    time.Time
	}
	byLogin := map[string]*folded{}
	order := []string{}
	for _, e := range events {
		login := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(e.Login), "@"))
		if login == "" {
			continue
		}
		key := strings.ToLower(login)
		f, ok := byLogin[key]
		if !ok {
			f = &folded{actor: delegatedActor{Login: login, Initials: actorInitials(login)}}
			byLogin[key] = f
			order = append(order, key)
		}
		f.actor.Count++
		// Newest wins. A zero time never displaces a known one, and among two
		// unknown times the first record read is kept (records arrive oldest
		// first from every source).
		newer := f.at.IsZero() && !e.At.IsZero()
		if !e.At.IsZero() && !f.at.IsZero() && e.At.After(f.at) {
			newer = true
		}
		if newer {
			f.at = e.At
			f.actor.Role = e.Role
			f.actor.Action = e.Action
			f.actor.Head = e.Head
		} else if f.actor.Action == "" {
			f.actor.Role = e.Role
			f.actor.Action = e.Action
			f.actor.Head = e.Head
		}
	}
	out := make([]delegatedActor, 0, len(order))
	for _, key := range order {
		f := byLogin[key]
		if !f.at.IsZero() {
			f.actor.At = f.at.UTC().Format(time.RFC3339)
		}
		out = append(out, f.actor)
	}
	sort.SliceStable(out, func(i, j int) bool {
		ti, tj := out[i].At, out[j].At
		if ti != tj {
			if ti == "" {
				return false
			}
			if tj == "" {
				return true
			}
			return ti > tj
		}
		if out[i].Login != out[j].Login {
			return strings.ToLower(out[i].Login) < strings.ToLower(out[j].Login)
		}
		return false
	})
	return out
}

// delegatedActorEvents gathers the four record sets for one item. Every source
// is optional: a hive with no review artifact, no rework log or no claim ledger
// simply contributes fewer events, never an error.
func (s *Server) delegatedActorEvents(repo string, number int, art review.Artifact) []delegatedActorEvent {
	repo = strings.TrimSpace(repo)
	if repo == "" || number <= 0 {
		return nil
	}
	var events []delegatedActorEvent

	// (1) + (4) review perspectives, including verdicts submitted through the
	// external route (same artifact, the submitter's login as the agent).
	for _, item := range art.Items {
		if !strings.EqualFold(item.Repo, repo) || item.Number != number {
			continue
		}
		for _, receipt := range item.ReportReceipts {
			if strings.TrimSpace(receipt.Agent) == "" {
				continue
			}
			events = append(events, delegatedActorEvent{
				Login:  receipt.Agent,
				Role:   string(receipt.Perspective),
				Action: delegatedActionReviewed,
				// item.HeadSHA is the commit; receipt.Head is the review-head
				// name (agents.<name>.review_heads), not a SHA.
				Head: shortHead(item.HeadSHA),
				At:   receipt.ReceivedAt,
			})
		}
	}

	// (2) fix-pr rework runs. The log is bounded by taskRunLogMaxBytes, and the
	// whole live log is read because a PR can be older than any fixed window.
	if s != nil {
		runPath := fixTaskRunLogPathBeside(s.taskRunLogPathOrDefault())
		if recs, err := readTaskRunRecordsSince(runPath, ""); err == nil {
			want := strings.ToLower(repo)
			for _, rec := range recs {
				if !isFixTaskRun(rec) {
					continue
				}
				at, _ := time.Parse(time.RFC3339, rec.TS)
				for _, ref := range rec.FixPRs {
					if !strings.EqualFold(fixPRRefRepo(ref), want) || fixPRRefNumber(ref) != number {
						continue
					}
					events = append(events, delegatedActorEvent{
						Login:  rec.Username,
						Role:   "",
						Action: delegatedActionFixed,
						Head:   "",
						At:     at,
					})
					break
				}
			}
		}
	}

	// (3) the claim ledger: its actor trail is the history, its live claim is
	// the current holder. A live claim is also usually in the trail; the merge
	// folds them into one face and counts both touches.
	if ledger := s.claimsLedger(); ledger != nil {
		for _, e := range ledger.Trail(repo, number) {
			if strings.TrimSpace(e.Actor) == "" {
				continue
			}
			events = append(events, delegatedActorEvent{
				Login:  e.Actor,
				Role:   firstNonEmpty(e.Role, e.Stage),
				Action: delegatedActionClaimed,
				At:     e.At,
			})
		}
		if c, ok := ledger.Lookup(repo, number); ok && strings.TrimSpace(c.Holder) != "" {
			events = append(events, delegatedActorEvent{
				Login:  c.Holder,
				Role:   "claim",
				Action: delegatedActionClaimed,
				At:     c.ClaimedAt,
			})
		}
	}
	return events
}

// delegatedActorsFor is the modal payload's projection: the contributors the
// hive can prove touched this item, newest first, with the contributor id that
// makes each face safe to draw. Contributor profiles are read once: the exact
// filename lookup first, and the directory listed at most once for every
// actor the fast path missed, instead of one full scan per actor.
func (s *Server) delegatedActorsFor(repo string, number int, art review.Artifact) []delegatedActor {
	actors := mergeDelegatedActors(s.delegatedActorEvents(repo, number, art))
	resolve := delegatedContributorResolver()
	for i := range actors {
		if p := resolve(actors[i].Login); p != nil {
			actors[i].ContributorID = p.ContributorID
			if strings.TrimSpace(p.GitHubUsername) != "" {
				actors[i].Login = p.GitHubUsername
				actors[i].Initials = actorInitials(p.GitHubUsername)
			}
		}
	}
	return actors
}

// delegatedContributorResolver is findContributor with the slow path's
// profile listing shared across calls: the first miss lists the directory,
// every later miss searches the same slice.
func delegatedContributorResolver() func(login string) *ContributorProfile {
	var profiles []ContributorProfile
	listed := false
	return func(login string) *ContributorProfile {
		if login == "" || strings.ContainsAny(login, "/\\") || strings.Contains(login, "..") {
			return nil
		}
		if p, err := loadContributorProfile(login); err == nil {
			return p
		}
		if !listed {
			profiles = listContributorProfiles()
			listed = true
		}
		for i := range profiles {
			if profiles[i].ContributorID == login || strings.EqualFold(profiles[i].GitHubUsername, login) {
				return &profiles[i]
			}
		}
		return nil
	}
}

const (
	// delegatedActorsCacheTTL bounds how stale the "who has been on this"
	// faces can be. The projection parses the review artifact and the whole
	// rework run log (taskRunLogMaxBytes under taskRunMu) and reads
	// contributor profiles, so the prefetch fired when a row's decision
	// options open and the click that follows must share one answer; a
	// handful of seconds still shows a review that landed moments ago.
	delegatedActorsCacheTTL = 5 * time.Second
	// delegatedActorsCacheMax caps the entries kept; the oldest goes first.
	delegatedActorsCacheMax = 256
)

type delegatedActorsCacheEntry struct {
	actors []delegatedActor
	at     time.Time
}

// delegatedActorsCache is the bounded, short-TTL cache of actor projections
// keyed by item. Recording a decision drops the item's entry.
type delegatedActorsCache struct {
	mu      sync.Mutex
	entries map[string]delegatedActorsCacheEntry
}

func (c *delegatedActorsCache) get(key string, now time.Time) ([]delegatedActor, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	if now.Sub(e.at) >= delegatedActorsCacheTTL {
		delete(c.entries, key)
		return nil, false
	}
	return e.actors, true
}

func (c *delegatedActorsCache) put(key string, actors []delegatedActor, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]delegatedActorsCacheEntry)
	}
	for k, e := range c.entries {
		if now.Sub(e.at) >= delegatedActorsCacheTTL {
			delete(c.entries, k)
		}
	}
	for len(c.entries) >= delegatedActorsCacheMax {
		oldest, at := "", now
		for k, e := range c.entries {
			if oldest == "" || e.at.Before(at) {
				oldest, at = k, e.at
			}
		}
		delete(c.entries, oldest)
	}
	c.entries[key] = delegatedActorsCacheEntry{actors: actors, at: now}
}

// forget drops the cached projection of repo#number.
func (c *delegatedActorsCache) forget(repo string, number int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, delegatedJobKey(repo, number))
}

// delegatedActorsCached is delegatedActorsFor behind the per-item cache: the
// review artifact is loaded and the projection built only on a miss. The
// cached slice is handed out as is and must be treated as read-only; the
// plan handler copies the plan it attaches it to.
func (s *Server) delegatedActorsCached(repo string, number int, now time.Time) []delegatedActor {
	key := delegatedJobKey(repo, number)
	if actors, ok := s.delegatedJobs.actors.get(key, now); ok {
		return actors
	}
	art, err := review.LoadArtifact("")
	if err != nil {
		art = review.Artifact{}
	}
	actors := s.delegatedActorsFor(repo, number, art)
	s.delegatedJobs.actors.put(key, actors, now)
	return actors
}

// fixPRRefRepo / fixPRRefNumber split the "owner/repo#N" reference the rework
// log stores. A malformed reference yields "" / 0 and therefore matches nothing.
func fixPRRefRepo(ref string) string {
	i := strings.LastIndex(ref, "#")
	if i <= 0 {
		return ""
	}
	return ref[:i]
}

func fixPRRefNumber(ref string) int {
	i := strings.LastIndex(ref, "#")
	if i <= 0 || i+1 >= len(ref) {
		return 0
	}
	n := 0
	for _, r := range ref[i+1:] {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
	}
	return n
}
