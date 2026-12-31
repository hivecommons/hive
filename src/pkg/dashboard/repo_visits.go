package dashboard

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// The producer rotation flag (hivecommons/hive#28769): a managed repository
// no producer has visited within its expected rotation is flagged on its
// repo card. The launcher half of the issue made every managed repository
// covered in principle (#28852, #29073) and the coverage pill showed which
// roles cover a repository (#29104); this is the evidence over time — the
// incident the issue opened on was two repositories that were covered on
// paper and got no producer pass at all, with nothing reporting the
// difference.
//
// A producer visit is recorded where a producer turn already reports what it
// did: POST /api/contribute/role-turn carries the turn's focus repository
// and the issues and pull requests it opened (bin/producer-entrypoint.sh),
// and a cadence-lane produce turn names the issues it filed on release
// (noteLaneTurnIssues). Every repository those name — the focus and the
// owner/repo of each item — is a repository a producer turn touched, so the
// store needs no new worker-side report. A lane produce turn that files
// nothing names no repository, so it records no visit; a turn's purpose is
// what it files, and a repository whose producer passes never file anything
// is exactly the gap the flag asks about. A hive whose producers report
// nothing (in-pod agents the ledger never hears from, workers older than
// turn reports) records no visits and flags nothing: honest silence, never a
// false gap.
//
// The expected rotation is the producers' own arithmetic: a producer role
// covers N repositories at a cadence of I, so a full rotation takes I×N and
// a repository is expected back within that. The flag allows one extra
// rotation of grace (mode changes, cadence pauses and repo weighting all
// stretch a cycle legitimately) before it fires.

const (
	// repoVisitsFileName is the visit ledger, beside role-turns.json in the
	// contributors data directory.
	repoVisitsFileName = "repo-visits.json"
	// repoRotationGrace is how many expected rotations a repository may go
	// unvisited before the flag fires: one for the cycle itself, one for the
	// mode changes, pauses and repo weighting that stretch a cycle
	// legitimately.
	repoRotationGrace = 2
)

// repoVisitsPath overrides the visit ledger file in tests; "" means the
// contributors data directory.
var repoVisitsPath = ""

// repoVisitRecord is the last producer visit of one managed repository.
type repoVisitRecord struct {
	Repo string `json:"repo"`
	// LastAt is when the visit was recorded (a turn's start or finish
	// report, or a lane release naming an item on the repository).
	LastAt time.Time `json:"last_at"`
	// Role is the producer role whose turn visited, By the login it ran
	// under and TurnID the turn, for the card's tooltip.
	Role   string `json:"role,omitempty"`
	By     string `json:"by,omitempty"`
	TurnID string `json:"turn_id,omitempty"`
}

// repoVisitStore is the durable per-repository producer-visit record: one
// entry per managed repository, written whole and atomically on every visit,
// the same shape of store as the role turn ledger (role_cadence.go).
type repoVisitStore struct {
	mu     sync.Mutex
	path   string
	visits map[string]repoVisitRecord
}

// newRepoVisitStore loads the visit ledger at path. path "" keeps the store
// in memory. An unreadable ledger starts empty and says so in the log: the
// cost is one silent rotation, never a false gap.
func newRepoVisitStore(path string) *repoVisitStore {
	st := &repoVisitStore{path: path, visits: map[string]repoVisitRecord{}}
	if path == "" {
		return st
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			slog.Warn("repo visit ledger unreadable, starting empty", "path", path, "error", err)
		}
		return st
	}
	var records []repoVisitRecord
	if err := json.Unmarshal(data, &records); err != nil {
		slog.Warn("repo visit ledger corrupt, starting empty", "path", path, "error", err)
		return st
	}
	for _, rec := range records {
		if rec.Repo != "" && !rec.LastAt.IsZero() {
			st.visits[rec.Repo] = rec
		}
	}
	return st
}

// persistLocked writes the ledger. Caller holds st.mu.
func (st *repoVisitStore) persistLocked() {
	if st == nil || st.path == "" {
		return
	}
	records := make([]repoVisitRecord, 0, len(st.visits))
	for _, rec := range st.visits {
		records = append(records, rec)
	}
	sort.Slice(records, func(i, j int) bool { return records[i].Repo < records[j].Repo })
	data, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		slog.Error("repo visit ledger encode failed", "error", err)
		return
	}
	if err := writeFileAtomicUnique(st.path, data); err != nil {
		slog.Error("repo visit ledger write failed", "path", st.path, "error", err)
	}
}

// note records a producer visit of repo at now, keeping the newest visit
// when several producer roles cover the same repository.
func (st *repoVisitStore) note(repo, role, by, turnID string, now time.Time) {
	if st == nil || repo == "" || now.IsZero() {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if prev, ok := st.visits[repo]; ok && prev.LastAt.After(now) {
		return
	}
	st.visits[repo] = repoVisitRecord{Repo: repo, LastAt: now, Role: role, By: by, TurnID: turnID}
	st.persistLocked()
}

// get returns the last recorded visit of repo.
func (st *repoVisitStore) get(repo string) (repoVisitRecord, bool) {
	if st == nil {
		return repoVisitRecord{}, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	rec, ok := st.visits[repo]
	return rec, ok
}

// list returns every recorded visit, by repository.
func (st *repoVisitStore) list() []repoVisitRecord {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make([]repoVisitRecord, 0, len(st.visits))
	for _, rec := range st.visits {
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Repo < out[j].Repo })
	return out
}

// repoVisitsLedgerPath resolves the visit ledger's file, the same rule as
// the role turn ledger's: the test override when set, else the contributors
// data directory when it exists, else "" (the store stays in memory).
func repoVisitsLedgerPath() string {
	if repoVisitsPath != "" {
		return repoVisitsPath
	}
	dir := getContributorsDir()
	if dir == "" {
		return ""
	}
	if _, err := os.Stat(dir); err != nil {
		return ""
	}
	return filepath.Join(dir, repoVisitsFileName)
}

// repoVisits is the server's visit ledger, loaded on first use.
func (s *Server) repoVisits() *repoVisitStore {
	if s == nil {
		return nil
	}
	s.repoVisitOnce.Do(func() { s.repoVisitStore = newRepoVisitStore(repoVisitsLedgerPath()) })
	return s.repoVisitStore
}

// noteProducerVisits records the repositories a producer role's turn
// touched, from what the turn already reports: its focus repository and the
// owner/repo of every issue and pull request it named. Only a role whose
// queue-effect class is "produces" records visits — the flag asks when a
// PRODUCER last passed, not when any role worked — and only well-formed
// owner/repo names do, the same validation noteDetail applies. A turn that
// names nothing records nothing.
func (s *Server) noteProducerVisits(role, by, turnID string, d roleTurnDetail, now time.Time) {
	if s == nil {
		return
	}
	cfg := s.laneConfig()
	if cfg == nil || cfg.AgentQueueEffect(role) != config.QueueEffectProduces {
		return
	}
	repos := map[string]bool{}
	if repo := strings.TrimSpace(d.Repo); repo != "" && len(repo) <= externalWorkerPresenceMaxRepoLen && externalWorkerRepoRE.MatchString(repo) {
		repos[repo] = true
	}
	for _, refs := range [][]string{d.Issues, d.Pulls} {
		for _, ref := range refs {
			if repo, _, ok := splitRoleTurnRef(ref); ok {
				repos[repo] = true
			}
		}
	}
	if len(repos) == 0 {
		return
	}
	names := make([]string, 0, len(repos))
	for repo := range repos {
		names = append(names, repo)
	}
	sort.Strings(names)
	for _, repo := range names {
		s.repoVisits().note(repo, role, by, turnID, now)
	}
}

// producerRotation is the per-status-build answer to "is this managed
// repository getting its producer passes" (#28769): the expected rotation
// window of every managed repository (the widest of the producer roles that
// cover it) and the last recorded producer visit of each, resolved once so
// every repo card answers against the same arithmetic.
type producerRotation struct {
	// windows maps a managed repository to its expected rotation window
	// (a producer cadence interval times the repositories that role
	// covers). Absent means no expectation: no running producer role with
	// a live interval cadence covers the repository, so a missing visit is
	// the coverage pill's question, not this flag's.
	windows map[string]time.Duration
	// last maps a repository to its last recorded producer visit.
	last map[string]time.Time
	// oldest is the oldest recorded visit across the hive: the lower bound
	// on how long the producers have been rotating, from which a
	// never-visited repository's wait is measured.
	oldest time.Time
}

// buildProducerRotation resolves the rotation expectation for every managed
// repository from the config (which producer roles run, what cadence the
// governor gives each in mode, how many repositories each covers) and the
// visit ledger. mode is the governor mode the cadence is resolved in, "" for
// the idle fallback — the same chain roleCadenceDecision reads.
func buildProducerRotation(cfg *config.Config, mode string, st *repoVisitStore, now time.Time) producerRotation {
	out := producerRotation{windows: map[string]time.Duration{}, last: map[string]time.Time{}}
	if cfg == nil {
		return out
	}
	for _, rec := range st.list() {
		out.last[rec.Repo] = rec.LastAt
		if out.oldest.IsZero() || rec.LastAt.Before(out.oldest) {
			out.oldest = rec.LastAt
		}
	}
	for role, agent := range cfg.Agents {
		if !agent.Enabled || agent.Paused {
			continue
		}
		if cfg.AgentQueueEffect(role) != config.QueueEffectProduces {
			continue
		}
		rc := cfg.RoleCadenceForMode(role, mode)
		// No mode names a cadence (the governor does not pace the role, so
		// its turns run as often as its scheduler ticks — a window would be
		// a guess), a paused one expects no producer pass anywhere, an
		// invalid one runs no turns at all, and a continuous one has no
		// interval to scale by: none of them contributes a window. Their
		// visits still count.
		if !rc.Set() || rc.Paused() || rc.Cadence.Validate() != nil || rc.Cadence.IsContinuous() {
			continue
		}
		interval, ok := rc.Cadence.Period(now)
		if !ok || interval <= 0 {
			continue
		}
		repos := cfg.ReposForAgent(role)
		if len(repos) == 0 {
			continue
		}
		// One repository per turn, so a full rotation of the role's list
		// takes interval × repositories (bin/producer-entrypoint.sh's
		// rotation, the same arithmetic the entry point itself uses).
		window := interval * time.Duration(len(repos))
		for _, repo := range repos {
			full := config.QualifyRepo(cfg.Project.Org, repo)
			if strings.TrimSpace(full) == "" {
				continue
			}
			if prev, ok := out.windows[full]; !ok || window > prev {
				out.windows[full] = window
			}
		}
	}
	return out
}

// flag reports whether the repo card should flag full as a managed
// repository no producer has visited within its expected rotation. paused
// repositories are never flagged (the paused pill already says no agent work
// runs there); a repository with no window is not this flag's question; and
// a hive that has recorded no producer visit at all stays silent — nothing
// is known, and a false gap is the dishonesty #28769 opened on.
func (p producerRotation) flag(full string, paused bool, now time.Time) bool {
	if paused {
		return false
	}
	window, ok := p.windows[full]
	if !ok || window <= 0 {
		return false
	}
	if len(p.last) == 0 {
		return false
	}
	last, visited := p.last[full]
	if !visited {
		// Never visited: measured from the oldest visit anywhere — the
		// producers have been rotating at least that long, so a repository
		// still unvisited has been skipped through a full grace period.
		last = p.oldest
	}
	return now.Sub(last) > repoRotationGrace*window
}

// attachProducerRotation stamps the rotation flag onto every repo row: the
// last producer visit, the expected rotation window and whether the
// repository has gone past it. Rows keep their card whether visited or not;
// an unflagged row simply carries what the tooltip needs when a visit is
// known.
func attachProducerRotation(rows []FrontendRepo, rotation producerRotation, now time.Time) {
	for i := range rows {
		full := rows[i].Full
		if full == "" {
			full = rows[i].Name
		}
		if rec, ok := rotation.last[full]; ok && !rec.IsZero() {
			rows[i].LastProducerVisit = rec.UTC().Format(time.RFC3339)
		}
		if window, ok := rotation.windows[full]; ok && window > 0 {
			rows[i].ProducerRotationSeconds = int64(window / time.Second)
		}
		rows[i].ProducerRotationOverdue = rotation.flag(full, rows[i].Paused, now)
	}
}
