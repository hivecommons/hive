// Package cipressure holds the saturated-mode admission rules of the CI
// pressure governor (hivecommons/hive#22651, part of #22640).
//
// When governor.ci_pressure.mode is enforce and a repo's level is saturated,
// the hive stops feeding its runner queue indiscriminately: fix-pr dispatch
// (pkg/fixqueue) and agent pushes (pkg/github push-branch watcher) are
// admitted in order of closeness to merge, everything else is parked (kept,
// never dropped) until the level drops, and new-PR kicks are withheld.
//
// Closeness tiers, closest first:
//
//  1. approved with exactly one red check;
//  2. the front of the merge queue;
//  3. a fix for a red default branch (fix-main);
//  4. the rest.
//
// A carried PR never counts as close to merge (#22615). An age boost
// promotes waiting work one tier per AgeBoost of waiting, so nothing parked
// starves while the level stays saturated.
//
// The package only decides; the level itself comes from the pressure signal
// (#22649) through SetLevels, and the closeness facts from the facts the eval
// cycle already holds, published through Book.
package cipressure

import (
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Pressure levels, as the pressure signal derives them.
const (
	LevelNormal    = "normal"
	LevelBusy      = "busy"
	LevelSaturated = "saturated"
)

// Tier is a closeness-to-merge rank; lower is closer.
type Tier int

const (
	TierApprovedOneRed Tier = iota
	TierQueueFront
	TierFixMain
	TierRest
)

func (t Tier) String() string {
	switch t {
	case TierApprovedOneRed:
		return "approved-one-red"
	case TierQueueFront:
		return "queue-front"
	case TierFixMain:
		return "fix-main"
	}
	return "rest"
}

// DefaultAgeBoost is how long a piece of work waits before it is promoted
// one tier.
const DefaultAgeBoost = 30 * time.Minute

// Closeness is what the caller knows about how close the work's PR is to
// merging. The zero value is the rest tier.
type Closeness struct {
	// Approved is true when the PR has an approving review and no
	// outstanding changes request.
	Approved bool
	// RedChecks is the number of failing required checks on the PR head.
	RedChecks int
	// QueueFront is true when the PR is at the front of the merge queue.
	QueueFront bool
	// FixMain is true when the work fixes a red default branch.
	FixMain bool
	// Carried is true for a PR carried from another author; it never counts
	// as close to merge (#22615).
	Carried bool
}

// Tier is c's closeness tier before any age boost.
func (c Closeness) Tier() Tier {
	switch {
	case c.Carried:
		return TierRest
	case c.Approved && c.RedChecks == 1:
		return TierApprovedOneRed
	case c.QueueFront:
		return TierQueueFront
	case c.FixMain:
		return TierFixMain
	}
	return TierRest
}

// Effective is c's tier after the age boost: one tier closer per full boost
// of waiting, never past the closest tier. boost <= 0 means DefaultAgeBoost.
func Effective(c Closeness, waited, boost time.Duration) Tier {
	if boost <= 0 {
		boost = DefaultAgeBoost
	}
	t := c.Tier()
	if waited > 0 {
		steps := waited / boost
		if steps >= time.Duration(t) {
			return TierApprovedOneRed
		}
		t -= Tier(steps)
	}
	return t
}

// Admitted reports whether work with closeness c that has waited this long
// may go ahead under saturation. Work in the rest tier is parked until the
// age boost lifts it.
func Admitted(c Closeness, waited, boost time.Duration) bool {
	return Effective(c, waited, boost) < TierRest
}

// Candidate is one piece of work competing for admission.
type Candidate struct {
	Key       string
	Closeness Closeness
	// Since is when the work started waiting.
	Since time.Time
}

// Order sorts cands for admission under saturation: effective tier first,
// then the longest waiting, then Key. It returns the admitted and the
// parked candidates, each in admission order.
func Order(cands []Candidate, now time.Time, boost time.Duration) (admitted, parked []Candidate) {
	sorted := append([]Candidate(nil), cands...)
	sort.SliceStable(sorted, func(i, j int) bool {
		ti := Effective(sorted[i].Closeness, now.Sub(sorted[i].Since), boost)
		tj := Effective(sorted[j].Closeness, now.Sub(sorted[j].Since), boost)
		if ti != tj {
			return ti < tj
		}
		if !sorted[i].Since.Equal(sorted[j].Since) {
			return sorted[i].Since.Before(sorted[j].Since)
		}
		return sorted[i].Key < sorted[j].Key
	})
	for _, c := range sorted {
		if Admitted(c.Closeness, now.Sub(c.Since), boost) {
			admitted = append(admitted, c)
		} else {
			parked = append(parked, c)
		}
	}
	return admitted, parked
}

// Gate holds the latest pressure level per repo and whether it is enforced.
// Safe for concurrent use; the zero value enforces nothing.
type Gate struct {
	mu       sync.RWMutex
	enforced map[string]string // repo -> level, only for repos in enforce mode
	boost    time.Duration
}

// SetLevel records repo's level. Only enforce mode makes a saturated level
// gate anything; observe and off clear the repo.
func (g *Gate) SetLevel(repo, level string, enforce bool) {
	key := normRepo(repo)
	if key == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !enforce {
		delete(g.enforced, key)
		return
	}
	if g.enforced == nil {
		g.enforced = map[string]string{}
	}
	g.enforced[key] = level
}

// SetLevels replaces the enforced level of every repo with levels, the
// per-cycle form of SetLevel. Only enforce mode gates anything: observe and
// off clear every repo. A repo absent from levels is cleared, so a probe that
// failed this cycle or a repo dropped from the config stops gating at once
// instead of holding last cycle's level.
func (g *Gate) SetLevels(levels map[string]string, enforce bool) {
	next := map[string]string(nil)
	if enforce {
		next = make(map[string]string, len(levels))
		for repo, level := range levels {
			if key := normRepo(repo); key != "" {
				next[key] = level
			}
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.enforced = next
}

// SetAgeBoost sets the boost Order and the callers use; d <= 0 restores the
// default.
func (g *Gate) SetAgeBoost(d time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.boost = d
}

// AgeBoost is the configured boost, DefaultAgeBoost when unset.
func (g *Gate) AgeBoost() time.Duration {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if g.boost <= 0 {
		return DefaultAgeBoost
	}
	return g.boost
}

// Saturated reports whether repo is saturated in enforce mode. repo may be
// "owner/name" or a bare name; an empty repo (work not tied to one repo)
// is saturated when any enforced repo is.
func (g *Gate) Saturated(repo string) bool {
	key := normRepo(repo)
	g.mu.RLock()
	defer g.mu.RUnlock()
	for r, level := range g.enforced {
		if level != LevelSaturated {
			continue
		}
		if key == "" || r == key || (!strings.Contains(key, "/") && strings.HasSuffix(r, "/"+key)) {
			return true
		}
	}
	return false
}

func normRepo(repo string) string { return strings.ToLower(strings.TrimSpace(repo)) }

// Default is the process-wide gate the eval cycle feeds and the fix queue,
// push watcher and kick gate read.
var Default = &Gate{}

// Entry is one open PR's published closeness facts. Branch is the PR's head
// branch, so a push request names the same record as its PR number.
type Entry struct {
	Repo   string
	Number int
	Branch string
	Closeness
}

// Book holds the closeness facts the eval cycle last published per open PR.
// The fix queue reads it at enqueue and the push watcher through
// SetPushCloseness, so both rank saturated work by the same facts. Safe for
// concurrent use; the zero value remembers nothing (every PR reads as the
// rest tier).
type Book struct {
	mu    sync.RWMutex
	byKey map[string]Closeness // repo#number
	byRef map[string]Closeness // repo#branch
	repos []string             // canonical repo names seen, for a bare lookup
}

// Replace swaps the whole snapshot for entries. One snapshot per cycle is
// what drops the PRs that closed or left the enumeration.
func (b *Book) Replace(entries []Entry) {
	byKey := make(map[string]Closeness, len(entries))
	byRef := make(map[string]Closeness, len(entries))
	repos := make([]string, 0, len(entries))
	seen := make(map[string]bool, len(entries))
	for _, e := range entries {
		repo := normRepo(e.Repo)
		if repo == "" || e.Number <= 0 {
			continue
		}
		byKey[repoNumberKey(repo, e.Number)] = e.Closeness
		if branch := strings.TrimSpace(e.Branch); branch != "" {
			byRef[repoRefKey(repo, branch)] = e.Closeness
		}
		if !seen[repo] {
			seen[repo] = true
			repos = append(repos, repo)
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.byKey, b.byRef, b.repos = byKey, byRef, repos
}

// Get returns repo#number's published closeness; the zero value when the
// cycle published none. repo may be "owner/name" or a bare name, matched the
// way Gate.Saturated matches them.
func (b *Book) Get(repo string, number int) Closeness {
	repo = normRepo(repo)
	if repo == "" || number <= 0 {
		return Closeness{}
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	if c, ok := b.byKey[repoNumberKey(repo, number)]; ok {
		return c
	}
	for _, full := range b.matchingReposLocked(repo) {
		if c, ok := b.byKey[repoNumberKey(full, number)]; ok {
			return c
		}
	}
	return Closeness{}
}

// ForBranch returns the closeness of repo's branch head, the lookup the push
// watcher installs through SetPushCloseness.
func (b *Book) ForBranch(repo, branch string) Closeness {
	repo, branch = normRepo(repo), strings.TrimSpace(branch)
	if repo == "" || branch == "" {
		return Closeness{}
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	if c, ok := b.byRef[repoRefKey(repo, branch)]; ok {
		return c
	}
	for _, full := range b.matchingReposLocked(repo) {
		if c, ok := b.byRef[repoRefKey(full, branch)]; ok {
			return c
		}
	}
	return Closeness{}
}

// matchingReposLocked names the published repos repo may stand for under the
// other spelling: a bare name matches any owner/name ending in it, and an
// owner/name matches the bare configured name.
func (b *Book) matchingReposLocked(repo string) []string {
	if !strings.Contains(repo, "/") {
		var out []string
		for _, full := range b.repos {
			if strings.HasSuffix(full, "/"+repo) {
				out = append(out, full)
			}
		}
		return out
	}
	bare := repo[strings.LastIndex(repo, "/")+1:]
	for _, full := range b.repos {
		if full == bare {
			return []string{bare}
		}
	}
	return nil
}

// DefaultBook is the process-wide closeness snapshot the eval cycle publishes.
var DefaultBook = &Book{}

func repoNumberKey(repo string, number int) string { return repo + "#" + strconv.Itoa(number) }

func repoRefKey(repo, branch string) string { return repo + "#" + branch }
