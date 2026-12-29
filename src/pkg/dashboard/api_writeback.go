package dashboard

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/writeback"
)

// Write-back containment surfaces: the gate's status block on /api/status,
// the suppressed-write drill-down, and the sentinel findings the gate kept
// off GitHub (plus the ones it let through) on /api/sentinel.

// SetWritebackGate installs the process gate so /api/status and the
// drill-down read live state; nil removes it.
func (s *Server) SetWritebackGate(g *writeback.Gate) {
	if s == nil {
		return
	}
	s.writebackMu.Lock()
	s.writebackGate = g
	s.writebackMu.Unlock()
}

func (s *Server) writebackGateRef() *writeback.Gate {
	if s == nil {
		return nil
	}
	s.writebackMu.RLock()
	defer s.writebackMu.RUnlock()
	return s.writebackGate
}

// WritebackStatus returns the live write-back view for the current repository cards.
func (s *Server) WritebackStatus() *writeback.Status {
	if s == nil {
		return nil
	}
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if status == nil {
		return s.writebackStatus(nil)
	}
	return s.writebackStatus(status.Repos)
}

func (s *Server) writebackStatus(repos []FrontendRepo) *writeback.Status {
	g := s.writebackGateRef()
	if g == nil {
		return nil
	}
	names := make([]string, 0, len(repos))
	for _, repo := range repos {
		name := repo.Full
		if name == "" {
			name = repo.Name
		}
		names = append(names, name)
	}
	st := g.SnapshotForRepos(names)
	return &st
}

type statusWithWriteback struct {
	*StatusPayload
	Writeback *writeback.Status `json:"writeback,omitempty"`
}

// clankerStatusRows are the live Clanker rows a served status carries.
type clankerStatusRows struct {
	agents       []FrontendClankerAgent
	taskAgents   []FrontendClankerAgent
	unregistered []FrontendUnregisteredClankerRole
	doctors      []FrontendDoctor
	// rotation is the contributor round-robin block. It is read here, before
	// statusMu, like the rows: its lock is held across a state-file write.
	rotation *FrontendContributorRotation
	cadences []roleCadenceInfo
}

// clankerStatusRows reads the live Clanker rows for statusForDashboard. Call
// it BEFORE taking statusMu: counting a lane's waiting work takes statusMu's
// read lock itself, and Go's RWMutex deadlocks on a second read lock once a
// writer is queued (and at once under the write lock). That froze every status
// read and the liveness probe with it.
func (s *Server) clankerStatusRows(now time.Time) clankerStatusRows {
	// Both lists from one read of the hub, so a connection is in exactly one.
	agents, taskAgents := s.clankerRosterBoth(now)
	return clankerStatusRows{
		agents:       agents,
		taskAgents:   taskAgents,
		unregistered: s.unregisteredClankerRoles(now),
		doctors:      s.contributeHub.ClankerDoctors(now),
		rotation:     s.contributorRotationStatus(now, agents),
		cadences:     s.clankerRoleCadences(agents, now),
	}
}

// statusForDashboard includes live write-back data in status polls and SSE
// frames. Callers hold statusMu, so it must not take it; rows comes from
// clankerStatusRows, read before the lock.
func (s *Server) statusForDashboard(status *StatusPayload, now time.Time, rows clankerStatusRows) statusWithWriteback {
	served := s.statusWithOverviewBands(status, now)
	// Live Clanker runs are connection state, not enumeration state, so they
	// are stamped on this response copy at serve time, the same place
	// statusWithOverviewBands stamps StageEngine and the autoscalers. Serving
	// them from the cached snapshot instead would leave the rows as old as the
	// last eval cycle, and the previous home of these rows (the fast
	// agent-status SSE frame) can be suppressed for long stretches on a busy
	// hive (BroadcastAgentStatus's 5s full-broadcast skip), which is exactly
	// how live Clanker rows disappeared from the sidebar.
	served.ClankerAgents = rows.agents
	served.ClankerTaskAgents = rows.taskAgents
	served.ContributorRotation = rows.rotation
	served.UnregisteredClankerRoles = rows.unregistered
	served.ClankerRoleCadences = rows.cadences
	served.Doctors = rows.doctors
	return statusWithWriteback{
		StatusPayload: served,
		Writeback:     s.writebackStatus(status.Repos),
	}
}

// handleWritebackSuppressed serves GET /api/writeback/suppressed?repo=&kind=&limit=:
// the gate's suppressed writes of the last 24h, newest first, with what
// each would have written and where.
func (s *Server) handleWritebackSuppressed(w http.ResponseWriter, r *http.Request) {
	g := s.writebackGateRef()
	repo := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("repo")))
	kind := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("kind")))
	limit := 200
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 || n > 2000 {
			jsonError(w, "limit must be 1 to 2000", http.StatusBadRequest)
			return
		}
		limit = n
	}
	items := []writeback.Suppressed{}
	if g != nil {
		for _, it := range g.Recent() {
			if repo != "" && strings.ToLower(it.Repo) != repo {
				continue
			}
			if kind != "" && string(it.Kind) != kind {
				continue
			}
			items = append(items, it)
			if len(items) >= limit {
				break
			}
		}
	}
	resp := map[string]interface{}{"enabled": g != nil, "items": items, "total_24h": 0, "status": s.WritebackStatus()}
	if g != nil {
		resp["total_24h"] = len(g.Recent())
	}
	jsonResponse(w, resp)
}

// SentinelFinding is one sentinel evaluation the dashboard keeps for the
// Security tab and /api/sentinel, whether or not it reached GitHub.
type SentinelFinding struct {
	At      time.Time `json:"at"`
	Repo    string    `json:"repo"`
	Number  int       `json:"number"`
	Author  string    `json:"author"`
	Title   string    `json:"title,omitempty"`
	HeadSHA string    `json:"head_sha,omitempty"`
	Rules   []string  `json:"rules"`
	// Findings names each rule's flagged paths (bounded per finding), so
	// the Security tab and the decision dialog can say which files.
	Findings         []SentinelDetail `json:"findings,omitempty"`
	Blocked          bool             `json:"blocked"`
	TrustedReason    string           `json:"trusted_reason,omitempty"`
	Suppressed       bool             `json:"suppressed"`
	SuppressedReason string           `json:"suppressed_reason,omitempty"`
}

const maxSentinelFindings = 1000

// sentinelFindings is the in-memory ring behind /api/sentinel.
type sentinelFindings struct {
	mu    sync.Mutex
	items []SentinelFinding
}

func (f *sentinelFindings) record(ev github.SentinelSweepEvent, now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	item := SentinelFinding{At: now.UTC(), Repo: ev.Repo, Number: ev.Number, Author: ev.Author, Title: ev.Title, HeadSHA: ev.HeadSHA,
		Rules: ev.Rules(), Findings: sentinelDetailsFromSweep(ev), Blocked: ev.Blocked, TrustedReason: ev.TrustedReason, Suppressed: ev.Suppressed, SuppressedReason: ev.SuppressedReason}
	// One row per repo#number@head: a re-evaluation of the same head
	// replaces the earlier row rather than stacking.
	for i := range f.items {
		if f.items[i].Repo == item.Repo && f.items[i].Number == item.Number && f.items[i].HeadSHA == item.HeadSHA {
			f.items[i] = item
			return
		}
	}
	f.items = append(f.items, item)
	if len(f.items) > maxSentinelFindings {
		f.items = append([]SentinelFinding(nil), f.items[len(f.items)-maxSentinelFindings:]...)
	}
}

func (f *sentinelFindings) list() []SentinelFinding {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]SentinelFinding, len(f.items))
	copy(out, f.items)
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
	return out
}

// detailsFor returns the findings recorded for repo#number at head, or nil.
func (f *sentinelFindings) detailsFor(repo string, number int, head string) []SentinelDetail {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.items {
		it := &f.items[i]
		if it.Number == number && strings.EqualFold(it.Repo, repo) && strings.EqualFold(it.HeadSHA, head) {
			return append([]SentinelDetail(nil), it.Findings...)
		}
	}
	return nil
}

// RecordSentinelFinding is the sentinel sweep's Audit hook target: every
// finding, written or suppressed, lands here for the Security tab.
func (s *Server) RecordSentinelFinding(ev github.SentinelSweepEvent) {
	if s == nil {
		return
	}
	s.sentinelFindings.record(ev, time.Now())
}

// handleSentinel serves GET /api/sentinel?repo=&suppressed=true|false:
// the sentinel findings the hive holds, including those the write-back
// gate kept off GitHub.
func (s *Server) handleSentinel(w http.ResponseWriter, r *http.Request) {
	repo := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("repo")))
	var wantSuppressed *bool
	if raw := strings.TrimSpace(r.URL.Query().Get("suppressed")); raw != "" {
		b, err := strconv.ParseBool(raw)
		if err != nil {
			jsonError(w, "suppressed must be true or false", http.StatusBadRequest)
			return
		}
		wantSuppressed = &b
	}
	items := []SentinelFinding{}
	suppressed := 0
	for _, it := range s.sentinelFindings.list() {
		if it.Suppressed {
			suppressed++
		}
		if repo != "" && strings.ToLower(it.Repo) != repo {
			continue
		}
		if wantSuppressed != nil && it.Suppressed != *wantSuppressed {
			continue
		}
		items = append(items, it)
	}
	jsonResponse(w, map[string]interface{}{
		"findings":   items,
		"total":      len(s.sentinelFindings.list()),
		"suppressed": suppressed,
		"writeback":  s.WritebackStatus(),
	})
}
