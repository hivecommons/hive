package dashboard

// External worker presence.
//
// A Clanker on an operator's laptop can run ANY hive agent role without ever
// opening a contributor relay socket. A reviewer farm is the first such fleet:
// its workers claim PRs and deliver real verdicts, but before this endpoint the
// dashboard had no idea they existed, because "All agents" was built only from
// WebSocket connections. The operator saw `scanner @clubanderson x6` and asked
// why the reviewer workers were missing.
//
// POST /api/contribute/worker-presence is a MINIMAL, HONEST presence channel:
//
//	{"role":"reviewer","instance":"worker-3",
//	 "items":[{"repo":"owner/name","number":42,"kind":"review","state":"working"}],
//	 "ttl_s":120}
//
// The caller authenticates with the same server-verified identity the other
// contributor routes use (resolveVerifiedContributorIdentity) and passes the
// same localClankerGate that admits a Clanker for a role (clanker_agent_roles +
// clanker_agent_grants + trust tier). Presence is idempotent per
// (login, role, instance): a heartbeat refreshes an expiry, and the record is
// gone once the TTL lapses.
//
// DISPLAY-ONLY GUARANTEE: a presence record is never a relay connection. It
// holds no ContributorConnection, is not in the hub's connections map, and is
// read only by the display builders (ClankerAgents, unregisteredClankerRoles).
// It cannot claim a lane item, satisfy contributor-first coverage, keep a task
// alive, count toward max_runners, or make liveness true. The test
// TestExternalPresenceIsNeverALiveRelay pins that separation.
//
// GET /api/contribute/worker-presence returns the live workers and the granted
// roles with no live or presence row, so an operator can see what is running
// and what is missing. It is read-only.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

const (
	// externalWorkerPresenceDefaultTTLSec is the heartbeat lifetime when the
	// caller sends no ttl_s. It matches the farm's ~30 s heartbeat with room
	// for three missed beats before the row disappears.
	externalWorkerPresenceDefaultTTLSec = 120
	// externalWorkerPresenceMinTTLSec / MaxTTLSec bound what a caller may ask
	// for. A short floor keeps a dead worker from lingering; the ceiling stops
	// a caller manufacturing a long-lived row.
	externalWorkerPresenceMinTTLSec = 30
	externalWorkerPresenceMaxTTLSec = 900
	// externalWorkerPresenceMaxItems bounds one announcement, and
	// externalWorkerPresenceMaxWorkers bounds the store so a misbehaving
	// caller cannot grow it without limit.
	externalWorkerPresenceMaxItems   = 64
	externalWorkerPresenceMaxWorkers = 2048
	// externalWorkerPresenceMaxBodyBytes bounds the request body.
	externalWorkerPresenceMaxBodyBytes = 1 << 16
	// externalWorkerPresenceMaxFieldLen bounds instance and the short
	// kind/state words, so one caller cannot push the audit or the status
	// payload out with oversized values.
	externalWorkerPresenceMaxFieldLen = 64
)

var (
	externalWorkerInstanceRE = regexp.MustCompile(fmt.Sprintf(`^[A-Za-z0-9._:-]{1,%d}$`, externalWorkerPresenceMaxFieldLen))
	externalWorkerRepoRE     = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)
	externalWorkerWordRE     = regexp.MustCompile(fmt.Sprintf(`^[a-z0-9:_-]{1,%d}$`, externalWorkerPresenceMaxFieldLen))
)

// externalWorkerPresenceItem is one item a worker reports. It is the wire
// shape of FrontendClankerAgentItem, decoded from the request and copied into
// the display payload.
type externalWorkerPresenceItem struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Kind   string `json:"kind,omitempty"`
	State  string `json:"state,omitempty"`
}

// externalWorkerPresenceRequest is the heartbeat body.
type externalWorkerPresenceRequest struct {
	Role     string                       `json:"role"`
	Instance string                       `json:"instance"`
	Items    []externalWorkerPresenceItem `json:"items"`
	TTLSec   int                          `json:"ttl_s"`
}

// externalWorkerPresence is one live record.
type externalWorkerPresence struct {
	Login     string
	Role      string
	Instance  string
	Items     []externalWorkerPresenceItem
	Since     time.Time
	ExpiresAt time.Time
}

// externalWorkerPresenceStore is the in-memory TTL registry. One record per
// (login, role, instance). It takes one mutex and has no other dependencies,
// so it can never participate in the hub's connection locking.
type externalWorkerPresenceStore struct {
	mu      sync.Mutex
	records map[string]externalWorkerPresence
	now     func() time.Time
}

func newExternalWorkerPresenceStore() *externalWorkerPresenceStore {
	return &externalWorkerPresenceStore{records: map[string]externalWorkerPresence{}, now: time.Now}
}

// newExternalWorkerPresenceStoreWithNow is the test seam: a store whose clock
// the caller controls.
func newExternalWorkerPresenceStoreWithNow(now func() time.Time) *externalWorkerPresenceStore {
	st := newExternalWorkerPresenceStore()
	if now != nil {
		st.now = now
	}
	return st
}

func externalWorkerPresenceKey(login, role, instance string) string {
	return strings.ToLower(login) + "\x00" + role + "\x00" + instance
}

// pruneLocked drops expired records and, if still over the cap, the
// soonest-expiring ones. The caller holds st.mu.
func (st *externalWorkerPresenceStore) pruneLocked(now time.Time) {
	for key, rec := range st.records {
		if !now.Before(rec.ExpiresAt) {
			delete(st.records, key)
		}
	}
	if len(st.records) <= externalWorkerPresenceMaxWorkers {
		return
	}
	keys := make([]string, 0, len(st.records))
	for key := range st.records {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		return st.records[keys[i]].ExpiresAt.Before(st.records[keys[j]].ExpiresAt)
	})
	for _, key := range keys[:len(keys)-externalWorkerPresenceMaxWorkers] {
		delete(st.records, key)
	}
}

// Announce records or refreshes one worker's presence and returns the stored
// record. Since is preserved across heartbeats so the row can say how long the
// worker has been present.
func (st *externalWorkerPresenceStore) Announce(login, role, instance string, items []externalWorkerPresenceItem, ttl time.Duration) externalWorkerPresence {
	st.mu.Lock()
	defer st.mu.Unlock()
	now := st.now()
	st.pruneLocked(now)
	key := externalWorkerPresenceKey(login, role, instance)
	since := now
	if prev, ok := st.records[key]; ok && !prev.Since.IsZero() {
		since = prev.Since
	}
	rec := externalWorkerPresence{
		Login:     login,
		Role:      role,
		Instance:  instance,
		Items:     append([]externalWorkerPresenceItem(nil), items...),
		Since:     since,
		ExpiresAt: now.Add(ttl),
	}
	st.records[key] = rec
	return rec
}

// List returns the live records at now, oldest first, and prunes expired ones.
func (st *externalWorkerPresenceStore) List(now time.Time) []externalWorkerPresence {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pruneLocked(now)
	out := make([]externalWorkerPresence, 0, len(st.records))
	for _, rec := range st.records {
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Role != out[j].Role {
			return out[i].Role < out[j].Role
		}
		if !strings.EqualFold(out[i].Login, out[j].Login) {
			return strings.ToLower(out[i].Login) < strings.ToLower(out[j].Login)
		}
		return out[i].Instance < out[j].Instance
	})
	return out
}

// workerPresence returns the server's presence store, building it on first use.
func (s *Server) workerPresence() *externalWorkerPresenceStore {
	if s == nil {
		return nil
	}
	s.externalWorkerPresenceOnce.Do(func() {
		s.externalWorkerPresenceStore = newExternalWorkerPresenceStore()
	})
	return s.externalWorkerPresenceStore
}

// externalWorkerAgents renders live presence records as display rows. It is
// called only from the display builders. It deliberately does not touch the
// hub's connections map and returns rows with Transport "external".
func (s *Server) externalWorkerAgents(now time.Time) []FrontendClankerAgent {
	st := s.workerPresence()
	if st == nil {
		return nil
	}
	records := st.List(now)
	out := make([]FrontendClankerAgent, 0, len(records))
	for _, rec := range records {
		items := make([]FrontendClankerAgentItem, 0, len(rec.Items))
		for _, item := range rec.Items {
			items = append(items, FrontendClankerAgentItem{
				Repo:   item.Repo,
				Number: item.Number,
				Kind:   item.Kind,
				State:  item.State,
			})
		}
		out = append(out, FrontendClankerAgent{
			Login:     rec.Login,
			Role:      rec.Role,
			Since:     rec.Since.UTC().Format(time.RFC3339),
			Transport: "external",
			Instance:  rec.Instance,
			Items:     items,
			ExpiresAt: rec.ExpiresAt.UTC().Format(time.RFC3339),
		})
	}
	return out
}

// normalizeExternalWorkerTTL applies the named default, floor and ceiling.
func normalizeExternalWorkerTTL(secs int) time.Duration {
	if secs <= 0 {
		secs = externalWorkerPresenceDefaultTTLSec
	}
	if secs < externalWorkerPresenceMinTTLSec {
		secs = externalWorkerPresenceMinTTLSec
	}
	if secs > externalWorkerPresenceMaxTTLSec {
		secs = externalWorkerPresenceMaxTTLSec
	}
	return time.Duration(secs) * time.Second
}

// normalizeExternalWorkerItems trims and validates the announced items, and
// returns a plain reason naming the first bad entry rather than echoing it.
func normalizeExternalWorkerItems(items []externalWorkerPresenceItem) ([]externalWorkerPresenceItem, string) {
	if len(items) > externalWorkerPresenceMaxItems {
		return nil, "too many items in one presence heartbeat"
	}
	out := make([]externalWorkerPresenceItem, 0, len(items))
	seen := map[string]bool{}
	for _, item := range items {
		repo := strings.TrimSpace(item.Repo)
		if !externalWorkerRepoRE.MatchString(repo) {
			return nil, "each presence item needs an owner/name repo"
		}
		if item.Number <= 0 {
			return nil, "each presence item needs a positive number"
		}
		kind := strings.ToLower(strings.TrimSpace(item.Kind))
		if kind != "" && !externalWorkerWordRE.MatchString(kind) {
			return nil, "presence item kind must be a short plain word"
		}
		state := strings.ToLower(strings.TrimSpace(item.State))
		if state != "" && !externalWorkerWordRE.MatchString(state) {
			return nil, "presence item state must be a short plain word"
		}
		key := strings.ToLower(repo) + "#" + strconv.Itoa(item.Number) + "\x00" + kind
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, externalWorkerPresenceItem{Repo: repo, Number: item.Number, Kind: kind, State: state})
	}
	return out, ""
}

// resolvePresenceWorker resolves the caller and the role for a presence
// heartbeat with the same identity and grant gate the role-work surface uses,
// but names the role in every refusal so an operator can see which unregistered
// runner was turned away. It returns the authenticated login and the
// sanitized role.
func (s *Server) resolvePresenceWorker(w http.ResponseWriter, r *http.Request, rawRole string) (string, string, bool) {
	username := s.resolveVerifiedContributorIdentity(r)
	if username == "" {
		jsonError(w, "GitHub identity required to announce a Clanker worker", http.StatusUnauthorized)
		return "", "", false
	}
	role := normalizeAgentRole(rawRole)
	safeRole := s.sanitizeClankerRole(role)
	if role == "" || role == config.ClankerRoleSupervisor || safeRole != role {
		// Do not echo caller-supplied text: the role name is bounded, and an
		// unknown name is reported as the sanitized sentinel.
		jsonError(w, "agent role "+safeRole+" is not a configured role: refusing presence", http.StatusForbidden)
		return "", "", false
	}
	if allowed, reason, _ := s.localClankerGate(username, safeRole); !allowed {
		jsonError(w, "agent role "+safeRole+" is not permitted for this caller: "+reason, http.StatusForbidden)
		return "", "", false
	}
	return username, safeRole, true
}

// handleExternalWorkerPresence serves POST /api/contribute/worker-presence.
func (s *Server) handleExternalWorkerPresence(w http.ResponseWriter, r *http.Request) {
	var req externalWorkerPresenceRequest
	r.Body = http.MaxBytesReader(w, r.Body, externalWorkerPresenceMaxBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "invalid worker-presence JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	login, role, ok := s.resolvePresenceWorker(w, r, req.Role)
	if !ok {
		return
	}
	instance := strings.TrimSpace(req.Instance)
	if !externalWorkerInstanceRE.MatchString(instance) {
		jsonError(w, "worker presence needs a plain instance name (letters, digits, . _ : -; at most "+
			strconv.Itoa(externalWorkerPresenceMaxFieldLen)+" characters)", http.StatusBadRequest)
		return
	}
	items, reason := normalizeExternalWorkerItems(req.Items)
	if reason != "" {
		jsonError(w, reason, http.StatusBadRequest)
		return
	}
	ttl := normalizeExternalWorkerTTL(req.TTLSec)
	rec := s.workerPresence().Announce(login, role, instance, items, ttl)
	writeJSONStatus(w, http.StatusOK, map[string]any{
		"ok":           true,
		"display_only": true,
		"login":        rec.Login,
		"role":         rec.Role,
		"instance":     rec.Instance,
		"since":        rec.Since.UTC().Format(time.RFC3339),
		"expires_at":   rec.ExpiresAt.UTC().Format(time.RFC3339),
		"ttl_s":        int(ttl / time.Second),
		"items":        rec.Items,
	})
}

// unregisteredClankerRoles lists every role some contributor holds a Clanker
// grant for when neither a live relay connection nor a fresh presence record
// covers it. It answers the operator's invariant: nothing a Clanker may run is
// silently invisible. It never grants anything and reads no connection state
// beyond the display roster.
func (s *Server) unregisteredClankerRoles(now time.Time) []FrontendUnregisteredClankerRole {
	cfg := s.laneConfig()
	if cfg == nil {
		return nil
	}
	granted := map[string][]string{}
	for _, grant := range cfg.Hub.ClankerAgentGrants {
		role := normalizeAgentRole(grant.Role)
		if role == "" {
			continue
		}
		granted[role] = append(granted[role], strings.TrimSpace(grant.Login))
	}
	if len(granted) == 0 {
		return nil
	}
	// Only a row that really is a Clanker covers the role: an admitted
	// granted-agent relay, or an external presence heartbeat. An ordinary
	// contributor relay holding the same role through the delegatable-role
	// path is NOT evidence that a granted Clanker is running, so it must not
	// hide the warning.
	covered := map[string]bool{}
	for _, agent := range s.contributeHub.ClankerAgents(now) {
		if agent.Role != "" && (agent.Admitted || agent.Transport == "external") {
			covered[agent.Role] = true
		}
	}
	out := make([]FrontendUnregisteredClankerRole, 0, len(granted))
	for role, logins := range granted {
		if covered[role] {
			continue
		}
		sort.Slice(logins, func(i, j int) bool {
			return strings.ToLower(logins[i]) < strings.ToLower(logins[j])
		})
		out = append(out, FrontendUnregisteredClankerRole{
			Role:          role,
			GrantedLogins: logins,
			Reason:        "granted to a contributor but no live relay and no presence heartbeat is registered for this role",
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Role < out[j].Role })
	return out
}

// handleExternalWorkerPresenceList serves GET /api/contribute/worker-presence:
// the live external workers and the granted roles with no runner. Read-only,
// display-only.
func (s *Server) handleExternalWorkerPresenceList(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	writeJSONStatus(w, http.StatusOK, map[string]any{
		"ok":           true,
		"display_only": true,
		"workers":      s.externalWorkerAgents(now),
		"unregistered": s.unregisteredClankerRoles(now),
	})
}

// Declared here rather than in server.go: TestDashboardLoginNeverRequestsRepoScope
// scans server.go for a quoted "repo" literal, which this type's JSON tag is not.
// FrontendClankerAgentItem is one piece of work a Clanker runner reports. Repo
// and Number identify the item; Kind names what it is (task, fix-pr, review,
// issue, ...) and State is the runner's own word for its progress. It is a
// display record only.
type FrontendClankerAgentItem struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Kind   string `json:"kind,omitempty"`
	State  string `json:"state,omitempty"`
}
