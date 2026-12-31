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
// A worker that is stopping signs off with the same POST and "leaving":true:
//
//	{"role":"reviewer","instance":"worker-3","leaving":true}
//
// A heartbeat may also say where the worker is in its turn and which lane
// claim holder it claims as, so the roster can pair the row with the claim
// ledger exactly (clanker_roster.go, hivecommons/hive#26140):
//
//	{"role":"reviewer","instance":"worker-3","phase":"reviewing",
//	 "claim_instance":"pod-a-worker-3",
//	 "items":[{"repo":"owner/name","number":42,"kind":"review",
//	           "state":"working","head_sha":"0a1b2c3"}]}
//
// All three are optional and display only: a worker that sends none of them
// is listed exactly as before.
//
// which removes that one (login, role, instance) row at once instead of
// leaving it listed, with the item it held, until the TTL lapses. The TTL is
// the backstop for a worker that could not sign off (a hard kill, a lost
// node), so a client keeps it to a few missed heartbeats.
//
// A stored record is never evidence that the grant still exists. The display
// path re-runs the live localClankerGate for every row on every read, the same
// gate the heartbeat used and the one clankerAgentStillAllowed applies to a
// relay connection, so a revoked role, grant or trust downgrade removes the
// worker (and its items) from the roster at once instead of at TTL expiry.
//
// A heartbeat the gate refuses is still answered 403 and still announces
// nothing, but the worker is running: its row is listed as not authorized with
// the refusal as the reason, the state a relay with a refused role claim
// already shows. Refused rows are kept apart from the admitted ones (see
// externalWorkerPresenceStore.refused) and carry no items.
//
// DISPLAY-ONLY GUARANTEE: a presence record is never a relay connection. It
// holds no ContributorConnection, is not in the hub's connections map, and is
// read only by the display builders (ClankerAgents, unregisteredClankerRoles).
// It cannot claim a lane item, satisfy contributor-first coverage, keep a fix
// task alive, count toward max_runners, or make a relay's liveness true. The
// test TestExternalPresenceIsNeverALiveRelay pins that separation.
//
// ONE EXCEPTION (hivecommons/hive#25724): laneHolderLive
// (api_clanker_role_work.go) reads these rows as the liveness of a role-work
// lane claim's holder once the claim's last renewal is older than the
// presence window. A row can only keep the announcer's OWN claim in flight
// (rows are keyed on the verified login), which renewing the claim already
// does, so no trust boundary moves.
//
// GET /api/contribute/worker-presence returns the live workers and the granted
// roles with no live or presence row, so an operator can see what is running
// and what is missing. It is read-only, and it requires the same
// server-verified identity as the POST: the payload names worker logins and
// the PRs they hold, which is not anonymous data.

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
	externalWorkerPresenceMaxItems   = 16
	externalWorkerPresenceMaxWorkers = 2048
	// externalWorkerPresenceMaxRefused bounds the refused rows across every
	// login, and externalWorkerPresenceMaxRefusedPerLogin those of one login,
	// so a caller with no permission can neither grow the store nor fill the
	// roster. A new refused row over either bound is not recorded.
	externalWorkerPresenceMaxRefused         = 256
	externalWorkerPresenceMaxRefusedPerLogin = 32
	// externalWorkerPresenceMaxRepoLen bounds one item's owner/name, so the
	// per-item strings stay small even inside the request body limit.
	externalWorkerPresenceMaxRepoLen = 140
	// externalWorkerPresenceMaxRenderedItems bounds the items a single roster
	// payload carries across every worker. Without it the store's shape
	// (max workers x max items) would let the status payload reach several
	// megabytes; the roster is a display summary, so it truncates rather than
	// growing without a named ceiling. At ~200 bytes an item this keeps the
	// worst-case item payload near 400 KiB.
	externalWorkerPresenceMaxRenderedItems = 2048
	// externalWorkerPresenceMaxBodyBytes bounds the request body.
	externalWorkerPresenceMaxBodyBytes = 1 << 16
	// externalWorkerPresenceMaxFieldLen bounds instance and the short
	// kind/state words, so one caller cannot push the audit or the status
	// payload out with oversized values.
	externalWorkerPresenceMaxFieldLen = 64
	// externalWorkerPresenceMinHeadLen / MaxHeadLen bound an item's head_sha:
	// an abbreviated or full hex object name, nothing else.
	externalWorkerPresenceMinHeadLen = 7
	externalWorkerPresenceMaxHeadLen = 64
)

var (
	externalWorkerInstanceRE = regexp.MustCompile(fmt.Sprintf(`^[A-Za-z0-9._:-]{1,%d}$`, externalWorkerPresenceMaxFieldLen))
	externalWorkerRepoRE     = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)
	externalWorkerWordRE     = regexp.MustCompile(fmt.Sprintf(`^[a-z0-9:_-]{1,%d}$`, externalWorkerPresenceMaxFieldLen))
	externalWorkerHeadRE     = regexp.MustCompile(fmt.Sprintf(`^[0-9a-f]{%d,%d}$`, externalWorkerPresenceMinHeadLen, externalWorkerPresenceMaxHeadLen))
)

// externalWorkerPresenceItem is one item a worker reports. It is the wire
// shape of FrontendClankerAgentItem, decoded from the request and copied into
// the display payload.
//
// HeadSHA is the head the worker is working at, when it knows one (a review
// is of one head). Since is stamped by the store, never by the caller: when
// the worker first reported this item, kept across heartbeats that name it
// again, so the roster can say how long the worker has been on it.
type externalWorkerPresenceItem struct {
	Repo    string    `json:"repo"`
	Number  int       `json:"number"`
	Kind    string    `json:"kind,omitempty"`
	State   string    `json:"state,omitempty"`
	HeadSHA string    `json:"head_sha,omitempty"`
	Since   time.Time `json:"-"`
}

// externalWorkerPresenceItemKey identifies one reported item within a record.
func externalWorkerPresenceItemKey(item externalWorkerPresenceItem) string {
	return strings.ToLower(item.Repo) + "#" + strconv.Itoa(item.Number) + "\x00" + item.Kind
}

// externalWorkerPresenceRequest is the heartbeat body. Items is a pointer so
// the handler can tell an OMITTED items list (leave the worker's reported work
// alone, so a heartbeat from another tool cannot wipe the item a farm just
// claimed) from an explicit empty array (clear it).
//
// Leaving is the sign-off: the worker is stopping, and its row is removed
// instead of refreshed. Items and TTLSec are ignored on a sign-off.
//
// Phase is the worker's own word for where it is in its turn (claiming,
// reviewing, delivering, idle), so the row is right between the claim and the
// finish. ClaimInstance is the instance the worker sends on its lane claims
// (the claim holder is login#claim_instance), which is not always the presence
// instance: the reviewer farm claims as "<host>-worker-<id>" and announces as
// "worker-<id>". Both are optional and display only.
type externalWorkerPresenceRequest struct {
	Role          string                        `json:"role"`
	Instance      string                        `json:"instance"`
	Items         *[]externalWorkerPresenceItem `json:"items"`
	TTLSec        int                           `json:"ttl_s"`
	Leaving       bool                          `json:"leaving"`
	Phase         string                        `json:"phase"`
	ClaimInstance string                        `json:"claim_instance"`
}

// externalWorkerPresenceDetail is the optional part of a heartbeat: the
// worker's phase and the instance it claims lane items as.
type externalWorkerPresenceDetail struct {
	Phase         string
	ClaimInstance string
}

// externalWorkerPresence is one live record.
type externalWorkerPresence struct {
	Login     string
	Role      string
	Instance  string
	Items     []externalWorkerPresenceItem
	Since     time.Time
	ExpiresAt time.Time
	// LastSeen is when the newest heartbeat arrived: the row's "last heard
	// from", which ExpiresAt alone cannot give because the lifetime a worker
	// asks for varies.
	LastSeen time.Time
	// Phase and ClaimInstance are the heartbeat's optional detail (see
	// externalWorkerPresenceRequest). Empty for a worker that sends neither.
	Phase         string
	ClaimInstance string
}

// externalWorkerPresenceStore is the in-memory TTL registry. One record per
// (login, role, instance). It takes one mutex and has no other dependencies,
// so it can never participate in the hub's connection locking.
type externalWorkerPresenceStore struct {
	mu      sync.Mutex
	records map[string]externalWorkerPresence
	// refused holds the workers whose heartbeat the role gate refused. It is a
	// separate map, never merged into records, because the readers of records
	// treat a row as evidence (laneHolderLive keeps a claim in flight on one);
	// a refused worker is evidence of nothing but that it is running.
	refused map[string]externalWorkerPresence
	now     func() time.Time
}

func newExternalWorkerPresenceStore() *externalWorkerPresenceStore {
	return &externalWorkerPresenceStore{
		records: map[string]externalWorkerPresence{},
		refused: map[string]externalWorkerPresence{},
		now:     time.Now,
	}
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
	for key, rec := range st.refused {
		if !now.Before(rec.ExpiresAt) {
			delete(st.refused, key)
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
// worker has been present. replaceItems says whether items replaces the
// record's current list: false leaves an existing record's items untouched, so
// a heartbeat that only refreshes the TTL (another tool announcing under the
// same instance) cannot wipe the work the worker reported.
func (st *externalWorkerPresenceStore) Announce(login, role, instance string, items []externalWorkerPresenceItem, replaceItems bool, ttl time.Duration) externalWorkerPresence {
	return st.AnnounceDetail(login, role, instance, items, replaceItems, ttl, externalWorkerPresenceDetail{})
}

// AnnounceDetail is Announce carrying the heartbeat's optional detail. The
// phase follows the items: a heartbeat that replaces the item list, or names
// a phase, sets it (so a worker's own beat can clear it), while a lease-only
// refresh from another tool leaves the worker's phase alone. A claim instance
// is kept until a heartbeat names another one. Every item keeps the time it
// was first reported for as long as consecutive heartbeats name it.
func (st *externalWorkerPresenceStore) AnnounceDetail(login, role, instance string, items []externalWorkerPresenceItem, replaceItems bool, ttl time.Duration, detail externalWorkerPresenceDetail) externalWorkerPresence {
	st.mu.Lock()
	defer st.mu.Unlock()
	now := st.now()
	st.pruneLocked(now)
	key := externalWorkerPresenceKey(login, role, instance)
	prev, exists := st.records[key]
	since := now
	if exists && !prev.Since.IsZero() {
		since = prev.Since
	}
	stored := append([]externalWorkerPresenceItem(nil), items...)
	if !replaceItems {
		stored = nil
		if exists {
			stored = append(stored, prev.Items...)
		}
	} else {
		firstSeen := make(map[string]time.Time, len(prev.Items))
		for _, item := range prev.Items {
			firstSeen[externalWorkerPresenceItemKey(item)] = item.Since
		}
		for i := range stored {
			stored[i].Since = now
			if at, ok := firstSeen[externalWorkerPresenceItemKey(stored[i])]; ok && !at.IsZero() {
				stored[i].Since = at
			}
		}
	}
	phase := detail.Phase
	if !replaceItems && phase == "" && exists {
		phase = prev.Phase
	}
	claimInstance := detail.ClaimInstance
	if claimInstance == "" && exists {
		claimInstance = prev.ClaimInstance
	}
	rec := externalWorkerPresence{
		Login:         login,
		Role:          role,
		Instance:      instance,
		Items:         stored,
		Since:         since,
		ExpiresAt:     now.Add(ttl),
		LastSeen:      now,
		Phase:         phase,
		ClaimInstance: claimInstance,
	}
	st.records[key] = rec
	delete(st.refused, key)
	return rec
}

// NoteRefused records or refreshes a worker whose heartbeat the role gate
// refused, so the roster can show it as not authorized. It takes no items: a
// refused worker holds no work the hive recognises.
func (st *externalWorkerPresenceStore) NoteRefused(login, role, instance string, ttl time.Duration) {
	st.mu.Lock()
	defer st.mu.Unlock()
	now := st.now()
	st.pruneLocked(now)
	key := externalWorkerPresenceKey(login, role, instance)
	since := now
	if prev, exists := st.refused[key]; exists {
		since = prev.Since
	} else {
		if len(st.refused) >= externalWorkerPresenceMaxRefused {
			return
		}
		held := 0
		for _, rec := range st.refused {
			if strings.EqualFold(rec.Login, login) {
				held++
			}
		}
		if held >= externalWorkerPresenceMaxRefusedPerLogin {
			return
		}
	}
	st.refused[key] = externalWorkerPresence{
		Login:     login,
		Role:      role,
		Instance:  instance,
		Since:     since,
		ExpiresAt: now.Add(ttl),
	}
}

// ForgetRefused drops one refused row: the refused worker signed off.
func (st *externalWorkerPresenceStore) ForgetRefused(login, role, instance string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	delete(st.refused, externalWorkerPresenceKey(login, role, instance))
}

// ListRefused returns the live refused rows at now, leaving out a worker that
// still has an admitted record (a grant revoked inside its TTL): that record is
// the row, so one worker is never listed twice.
func (st *externalWorkerPresenceStore) ListRefused(now time.Time) []externalWorkerPresence {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pruneLocked(now)
	out := make([]externalWorkerPresence, 0, len(st.refused))
	for key, rec := range st.refused {
		if _, admitted := st.records[key]; !admitted {
			out = append(out, rec)
		}
	}
	sortExternalWorkerPresence(out)
	return out
}

// Remove deletes one worker's presence record and reports whether a live one
// was there. It is the sign-off: only the exact (login, role, instance) row
// goes, so a worker can never end another instance's or another login's row.
func (st *externalWorkerPresenceStore) Remove(login, role, instance string) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pruneLocked(st.now())
	key := externalWorkerPresenceKey(login, role, instance)
	if _, exists := st.records[key]; !exists {
		return false
	}
	delete(st.records, key)
	return true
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
	sortExternalWorkerPresence(out)
	return out
}

// sortExternalWorkerPresence orders rows by role, login and instance.
func sortExternalWorkerPresence(out []externalWorkerPresence) {
	sort.Slice(out, func(i, j int) bool {
		if out[i].Role != out[j].Role {
			return out[i].Role < out[j].Role
		}
		if !strings.EqualFold(out[i].Login, out[j].Login) {
			return strings.ToLower(out[i].Login) < strings.ToLower(out[j].Login)
		}
		return out[i].Instance < out[j].Instance
	})
}

// externalWorkerPresenceTerminalStates are the item states that mean the work
// is over. The reviewer farm clears its item list when a turn ends, but any
// runner may name a finished item explicitly instead, and a finished item is
// not a live claim. Unknown words stay live: the field is free-form, and an
// unrecognised word must not silently drop a worker's claim.
var externalWorkerPresenceTerminalStates = map[string]bool{
	"done":      true,
	"finished":  true,
	"complete":  true,
	"completed": true,
	"idle":      true,
	"released":  true,
	"failed":    true,
	"stopped":   true,
}

// reviewClaims returns the live presence records whose reported work is an
// active review of one PR (kind "review", state not terminal), across every
// role and instance. repo may be short or qualified; a farm's items name
// owner/name, so the match reuses the lane claim's rule (laneRepoMatches).
// It is the external ClankeR reviewer's claim path as the stage tracker reads
// it: a heartbeat that says a worker is on the PR is the record that a review
// is in flight before any verdict lands. Authorization is the caller's: the
// store has no configuration, so reviewClaimOn re-applies the live gate.
func (st *externalWorkerPresenceStore) reviewClaims(repo string, number int) []externalWorkerPresence {
	now := time.Now()
	if st != nil {
		now = st.now()
	}
	records := st.List(now)
	var out []externalWorkerPresence
	for _, rec := range records {
		for _, item := range rec.Items {
			if item.Number != number || !strings.EqualFold(strings.TrimSpace(item.Kind), "review") {
				continue
			}
			if externalWorkerPresenceTerminalStates[strings.ToLower(strings.TrimSpace(item.State))] {
				continue
			}
			if laneRepoMatches(item.Repo, repo) {
				out = append(out, rec)
				break
			}
		}
	}
	return out
}

// holderFor returns the live presence record (and the item entry) that
// reports repo#number, across every role, kind and instance, or ok=false
// when no live record names it. It is the presence endpoint's own evidence
// read for the stage tracker (hivecommons/hive#25460): a scanner's
// `state: working` heartbeat is a live holder even though it is not a
// review. Expired records are pruned by List and terminal states
// ("done", "released", …) are not holders. repo may be short or qualified,
// the same latitude laneRepoMatches gives the claim endpoint. When several
// records name the item the most recently refreshed one wins.
func (st *externalWorkerPresenceStore) holderFor(repo string, number int) (externalWorkerPresence, externalWorkerPresenceItem, bool) {
	var out externalWorkerPresence
	var outItem externalWorkerPresenceItem
	found := false
	if st == nil || number <= 0 {
		return out, outItem, false
	}
	// laneRepoMatches normalizes only its first argument; normalize want
	// here too so a mixed-case repo agrees with the claim and roster reads.
	repo = normalizeClankerLaneRepo(repo)
	for _, rec := range st.List(st.now()) {
		for _, item := range rec.Items {
			if item.Number != number || !laneRepoMatches(item.Repo, repo) || onlyReads(item.Kind) {
				continue
			}
			if externalWorkerPresenceTerminalStates[strings.ToLower(strings.TrimSpace(item.State))] {
				continue
			}
			if !found || rec.ExpiresAt.After(out.ExpiresAt) {
				out, outItem, found = rec, item, true
			}
		}
	}
	return out, outItem, found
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
//
// Every record is re-validated against the LIVE role, grant and trust tier
// before it is rendered, with the same gate the heartbeat used. A stored
// record only proves the worker was admitted once; the TTL is a liveness
// lease, not a permission lease. A record that no longer passes is not
// silently dropped: the worker is still heartbeating, so its row stays with
// NotAuthorized set and the hub's own refusal as the reason — "connected but
// will be refused" is a state the operator must see, not one the roster
// hides. Such a row never covers its role in unregisteredClankerRoles.
//
// A worker that was refused from its first heartbeat is listed the same way
// (ListRefused). Without that, a deployed worker for a role the hive does not
// permit yet had no row at all, and the owner could not tell "refused" from
// "not running".
func (s *Server) externalWorkerAgents(now time.Time) []FrontendClankerAgent {
	st := s.workerPresence()
	if st == nil {
		return nil
	}
	records := append(st.List(now), st.ListRefused(now)...)
	out := make([]FrontendClankerAgent, 0, len(records))
	rendered := 0
	for _, rec := range records {
		allowed, reason, _ := s.localClankerGate(rec.Login, rec.Role)
		items := make([]FrontendClankerAgentItem, 0, len(rec.Items))
		for _, item := range rec.Items {
			if rendered >= externalWorkerPresenceMaxRenderedItems {
				break
			}
			items = append(items, FrontendClankerAgentItem{
				Repo:    item.Repo,
				Number:  item.Number,
				Kind:    item.Kind,
				State:   item.State,
				HeadSHA: item.HeadSHA,
				Since:   clankerRosterTime(item.Since),
				Source:  clankerItemSourcePresence,
			})
			rendered++
		}
		out = append(out, FrontendClankerAgent{
			Login:         rec.Login,
			Role:          rec.Role,
			Since:         rec.Since.UTC().Format(time.RFC3339),
			Transport:     "external",
			Instance:      rec.Instance,
			Items:         items,
			ExpiresAt:     rec.ExpiresAt.UTC().Format(time.RFC3339),
			LastSeen:      clankerRosterTime(rec.LastSeen),
			Phase:         rec.Phase,
			ClaimInstance: rec.ClaimInstance,
			State:         clankerExternalRowState(rec.Phase, items),

			NotAuthorized:       !allowed,
			AuthorizationReason: reason,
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
		// The cadence lane's turn item is addressed by a reserved repo
		// spelling that is not an owner/name repository name (a colon cannot
		// appear in one, which is why the spelling is reserved); a worker
		// holding that item announces it in presence like any other claim, so
		// exactly that spelling is accepted beside the owner/name shape. No
		// other colon-bearing repo is: nothing else a worker can claim has one.
		if repo != clankerCadenceTurnRepo && (len(repo) > externalWorkerPresenceMaxRepoLen || !externalWorkerRepoRE.MatchString(repo)) {
			return nil, "each presence item needs an owner/name repo (at most " +
				strconv.Itoa(externalWorkerPresenceMaxRepoLen) + " characters)"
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
		head := strings.ToLower(strings.TrimSpace(item.HeadSHA))
		if head != "" && !externalWorkerHeadRE.MatchString(head) {
			return nil, "presence item head_sha must be a hex object name of " +
				strconv.Itoa(externalWorkerPresenceMinHeadLen) + " to " + strconv.Itoa(externalWorkerPresenceMaxHeadLen) + " characters"
		}
		normalized := externalWorkerPresenceItem{Repo: repo, Number: item.Number, Kind: kind, State: state, HeadSHA: head}
		key := externalWorkerPresenceItemKey(normalized)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, normalized)
	}
	return out, ""
}

// resolvePresenceWorker resolves the caller and the role for a presence
// heartbeat with the same identity and grant gate the role-work surface uses,
// but names the role in every refusal so an operator can see which unregistered
// runner was turned away. It returns the authenticated login and the
// sanitized role. A worker the role gate refuses is still running, so it is
// noted for the roster before the 403.
func (s *Server) resolvePresenceWorker(w http.ResponseWriter, r *http.Request, req externalWorkerPresenceRequest, instance string) (string, string, bool) {
	username, failure := s.resolveVerifiedContributorIdentityDetail(r)
	if username == "" {
		// A check GitHub could not answer says nothing about the credential:
		// 429 or 503 with Retry-After, never the 401 that reads as "rejected".
		if !refuseWorkerRouteIdentity(w, r, failure, "GitHub identity required to announce a Clanker worker") {
			jsonError(w, "GitHub identity required to announce a Clanker worker", http.StatusUnauthorized)
		}
		return "", "", false
	}
	noteWorkerRouteLogin(r, username)
	role := normalizeAgentRole(req.Role)
	safeRole := s.sanitizeClankerRole(role)
	if role == "" || role == config.ClankerRoleSupervisor || safeRole != role {
		// Do not echo caller-supplied text: the role name is bounded, and an
		// unknown name is reported as the sanitized sentinel.
		jsonError(w, "agent role "+safeRole+" is not a configured role: refusing presence", http.StatusForbidden)
		return "", "", false
	}
	if allowed, reason, profile := s.localClankerGate(username, safeRole); !allowed {
		s.noteRefusedPresence(username, safeRole, instance, req, profile)
		jsonError(w, "agent role "+safeRole+" is not permitted for this caller: "+reason, http.StatusForbidden)
		return "", "", false
	}
	return username, safeRole, true
}

// noteRefusedPresence lists a refused worker as not authorized, or drops its
// refused row when it is signing off. Only a login with a contributor profile
// is listed, as for a relay: any GitHub account can reach this route, and one
// the hive has never registered must not be able to write into the roster.
func (s *Server) noteRefusedPresence(login, role, instance string, req externalWorkerPresenceRequest, profile *ContributorProfile) {
	if profile == nil || !externalWorkerInstanceRE.MatchString(instance) {
		return
	}
	st := s.workerPresence()
	if st == nil {
		return
	}
	if req.Leaving {
		st.ForgetRefused(login, role, instance)
		return
	}
	st.NoteRefused(login, role, instance, normalizeExternalWorkerTTL(req.TTLSec))
}

// handleExternalWorkerPresence serves POST /api/contribute/worker-presence.
func (s *Server) handleExternalWorkerPresence(w http.ResponseWriter, r *http.Request) {
	var req externalWorkerPresenceRequest
	r.Body = http.MaxBytesReader(w, r.Body, externalWorkerPresenceMaxBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "invalid worker-presence JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	instance := strings.TrimSpace(req.Instance)
	noteWorkerRouteInstance(r, instance)
	login, role, ok := s.resolvePresenceWorker(w, r, req, instance)
	if !ok {
		return
	}
	if !externalWorkerInstanceRE.MatchString(instance) {
		jsonError(w, "worker presence needs a plain instance name (letters, digits, . _ : -; at most "+
			strconv.Itoa(externalWorkerPresenceMaxFieldLen)+" characters)", http.StatusBadRequest)
		return
	}
	// A sign-off removes the caller's own row for this role and instance. It
	// passed the same identity and gate checks as a heartbeat, and the key is
	// built from the server-verified login, so it reaches no other row. A
	// sign-off for a row that is already gone still answers ok: the caller's
	// goal, no row, holds either way.
	if req.Leaving {
		removed := s.workerPresence().Remove(login, role, instance)
		writeJSONStatus(w, http.StatusOK, map[string]any{
			"ok":           true,
			"display_only": true,
			"login":        login,
			"role":         role,
			"instance":     instance,
			"left":         true,
			"removed":      removed,
		})
		return
	}
	// An omitted items list only refreshes the lease. An explicit (possibly
	// empty) list replaces what the worker reports, so [] still clears work.
	var items []externalWorkerPresenceItem
	replaceItems := req.Items != nil
	if replaceItems {
		var reason string
		items, reason = normalizeExternalWorkerItems(*req.Items)
		if reason != "" {
			jsonError(w, reason, http.StatusBadRequest)
			return
		}
	}
	// The optional detail is validated like the item words: a short plain
	// phase, and a claim instance in the lane claim's own alphabet, so neither
	// can carry arbitrary text into the roster.
	phase := strings.ToLower(strings.TrimSpace(req.Phase))
	if phase != "" && !externalWorkerWordRE.MatchString(phase) {
		jsonError(w, "presence phase must be a short plain word", http.StatusBadRequest)
		return
	}
	claimInstance := strings.TrimSpace(req.ClaimInstance)
	if claimInstance != "" && !clankerLaneInstanceRE.MatchString(claimInstance) {
		jsonError(w, "presence claim_instance must be the instance sent on lane claims (letters, digits, . _ -; at most "+
			strconv.Itoa(externalWorkerPresenceMaxFieldLen)+" characters)", http.StatusBadRequest)
		return
	}
	ttl := normalizeExternalWorkerTTL(req.TTLSec)
	rec := s.workerPresence().AnnounceDetail(login, role, instance, items, replaceItems, ttl,
		externalWorkerPresenceDetail{Phase: phase, ClaimInstance: claimInstance})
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
		// The lane claims this heartbeat kept alive (see
		// renewClaimsFromHeartbeat). Presence still grants nothing.
		"claims_renewed": s.renewClaimsFromHeartbeat(role, login, heartbeatClaimInstance(instance, claimInstance), items),
		"phase":          rec.Phase,
	})
}

// heartbeatClaimInstance is the instance a heartbeat's lane claims are held
// under: the claim_instance the worker says it sends on lane claims when it
// sent one, else its presence instance. The farm's presence instance
// (worker-<id>) is not its claim instance (<host>-worker-<id>), so composing
// the holder from the presence instance alone never matched a farm claim and
// the #26188 renewal backstop renewed nothing for farm workers. The holder is
// still the verified login's, so a heartbeat can only renew a claim that
// login could renew itself.
func heartbeatClaimInstance(instance, claimInstance string) string {
	if claimInstance = strings.TrimSpace(claimInstance); claimInstance != "" {
		return claimInstance
	}
	return instance
}

// renewClaimsFromHeartbeat renews the lane claims the heartbeating worker
// instance already holds on the items it reports working, and returns how
// many it renewed. A heartbeat is proof the worker is alive on that item, so
// a claim must not lapse under it because the renew call itself was lost: on
// a loaded hive a lost renewal handed the head to a second worker and the
// first worker's finished review was refused as a stale holder
// (hivecommons/hive#26188). Only a claim whose holder is this exact
// login#instance is touched, which is the renewal that instance could ask
// for itself; a heartbeat takes no claim, and one that names an item held by
// anyone else, or by nobody, changes nothing.
func (s *Server) renewClaimsFromHeartbeat(role, login, instance string, items []externalWorkerPresenceItem) int {
	claims := s.clankerLaneClaims()
	if claims == nil || len(items) == 0 {
		return 0
	}
	holder := laneClaimHolder(login, instance)
	renewed := 0
	for _, item := range items {
		if item.Number <= 0 || strings.TrimSpace(item.Repo) == "" {
			continue
		}
		if _, status, _ := claims.Renew(role, s.canonicalLaneRepo(item.Repo), item.Number, holder); status == "renewed" {
			renewed++
		}
	}
	return renewed
}

// unregisteredClankerRoles lists every role some contributor holds a Clanker
// grant for when neither a live relay connection nor a fresh presence record
// covers it AND the role has a reason to want a runner: runnable work in its
// lane, a configured replica floor, or a grant that caps max_runners (a cap
// only makes sense when runners are expected). A granted role whose lane is
// empty and whose runners the autoscaler deliberately keeps at zero is quiet
// — the warning means "this role SHOULD be running and is not", not "this
// grant is unoccupied". It never grants anything and reads no connection
// state beyond the display roster.
func (s *Server) unregisteredClankerRoles(now time.Time) []FrontendUnregisteredClankerRole {
	cfg := s.laneConfig()
	if cfg == nil {
		return nil
	}
	granted := map[string][]string{}
	capped := map[string]bool{}
	for _, grant := range cfg.HubView().ClankerAgentGrants {
		role := normalizeAgentRole(grant.Role)
		if role == "" {
			continue
		}
		granted[role] = append(granted[role], strings.TrimSpace(grant.Login))
		// An explicit max_runners is an operator saying runners are expected
		// for this grant; without one, an uncapped grant alone expects
		// nothing (it is permission, not a reservation).
		if grant.MaxRunners > 0 {
			capped[role] = true
		}
	}
	if len(granted) == 0 {
		return nil
	}
	// A role with at least one live AUTHORIZED runner is covered, whatever
	// transport carried it: an admitted granted-agent relay, an ordinary
	// relay role claim, or an external presence heartbeat. A runner the hub
	// would refuse (NotAuthorized) does not cover its role — its own row
	// carries the lock pill instead. Counting only admitted runners
	// duplicated every granted role next to its own live "scanner @login xN"
	// row — the placeholder said "no runner registered" while eight runners
	// were listed right above it.
	covered := map[string]bool{}
	for _, agent := range s.contributeHub.ClankerAgents(now) {
		if agent.Role != "" && !agent.NotAuthorized {
			covered[agent.Role] = true
		}
	}
	// A role whose scheduled turn is running has its own row while it runs.
	for _, turn := range s.openScheduledTurns(now) {
		covered[turn.Role] = true
	}
	out := make([]FrontendUnregisteredClankerRole, 0, len(granted))
	for role, logins := range granted {
		if covered[role] {
			continue
		}
		demand := s.clankerRoleLaneDemand(role)
		floor := s.clankerRoleRunnerFloor(role)
		if demand == 0 && floor == 0 && !capped[role] {
			continue
		}
		sort.Slice(logins, func(i, j int) bool {
			return strings.ToLower(logins[i]) < strings.ToLower(logins[j])
		})
		reason := "granted to a contributor but no live relay and no presence heartbeat is registered for this role"
		switch {
		case demand > 0:
			reason += fmt.Sprintf("; %d item(s) are waiting in its lane", demand)
		case floor > 0:
			reason += fmt.Sprintf("; the role is configured to run %d replica(s)", floor)
		default:
			reason += "; the grant caps its runners, so at least one is expected"
		}
		out = append(out, FrontendUnregisteredClankerRole{
			Role:          role,
			GrantedLogins: logins,
			Reason:        reason,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Role < out[j].Role })
	return out
}

// handleExternalWorkerPresenceList serves GET /api/contribute/worker-presence:
// the live external workers and the granted roles with no runner. Read-only,
// display-only, and authenticated: the payload names worker logins and the PRs
// they hold, so it uses the same server-verified identity the POST requires
// rather than being readable anonymously.
func (s *Server) handleExternalWorkerPresenceList(w http.ResponseWriter, r *http.Request) {
	if username, failure := s.resolveVerifiedContributorIdentityDetail(r); username == "" {
		if !refuseWorkerRouteIdentity(w, r, failure, "GitHub identity required to list Clanker worker presence") {
			jsonError(w, "GitHub identity required to list Clanker worker presence", http.StatusUnauthorized)
		}
		return
	}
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
//
// Title, URL and TaskID are set only for a relay row, where the hub holds the
// task; an external announcement carries none of them.
//
// Since is when the runner took the item up (the dispatch time for a relay,
// the first heartbeat naming it for an external worker, the claim time for an
// item the claim ledger supplied). HeadSHA is the head an external worker
// reported. Source says which record the item came from (dispatch, presence
// or ledger). ClaimState, ClaimedAt, ClaimExpiresAt and ClaimHolder are set by
// the roster's ledger pass for an external row (clanker_roster.go): "live"
// with the ledger's own times when a live lane claim backs the item, "none"
// when no live claim of this worker does (ClaimHolder then names whoever the
// ledger says holds it, if anyone).
type FrontendClankerAgentItem struct {
	Repo           string `json:"repo"`
	Number         int    `json:"number"`
	Kind           string `json:"kind,omitempty"`
	State          string `json:"state,omitempty"`
	Title          string `json:"title,omitempty"`
	URL            string `json:"url,omitempty"`
	TaskID         string `json:"taskId,omitempty"`
	Since          string `json:"since,omitempty"`
	HeadSHA        string `json:"headSha,omitempty"`
	Source         string `json:"source,omitempty"`
	ClaimState     string `json:"claimState,omitempty"`
	ClaimedAt      string `json:"claimedAt,omitempty"`
	ClaimExpiresAt string `json:"claimExpiresAt,omitempty"`
	ClaimHolder    string `json:"claimHolder,omitempty"`
}
