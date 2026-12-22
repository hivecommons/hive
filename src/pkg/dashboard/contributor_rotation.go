package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/atomicfile"
)

// ── contributor round-robin (hivecommons/hive#26265) ───────────────────────
//
// New work used to go to whichever worker asked first, so the contributor
// (GitHub login) with the most workers took nearly all of it: measured live
// (2026-12-22), one login ran 50 scanner workers while a second login's 2
// relay scanners sat idle for hours. Both hand-out paths were pull-based with
// no notion of whose turn it is — the websocket relay's selectTaskPass and
// the REST lane's POST /api/contribute/role-work/claim.
//
// This file is the shared WHO-gets-it state both paths now consult:
//
//   - Rotation: per login, a monotone count of items GIVEN and the time of
//     the last one. The contributor whose turn it is, among the logins with
//     at least one connected idle worker, is the least-recently-given one —
//     a login that never took work is first in line; a login with 50 workers
//     and a login with 2 each get the next item in turn. A login whose turn
//     was offered (a refusal named it) and went untaken past the turn-pass
//     bound is bumped to the back, so a contributor with no idle eligible
//     worker never blocks the rotation.
//   - Continuity: per work item, the login that last worked it. Rework on a
//     pull request goes first to that login, or to the PR's author, for the
//     rework window — a preference with a time limit, never a lock.
//
// The state is durable (one small JSON ledger in the contributors data
// directory, atomic-rename writes) so the rotation survives a hive restart.
// Unlike the lane claim ledger it takes no cross-process flock: this is
// fairness state, not exclusion state — a lost update costs one misplaced
// turn and the next grant re-establishes the order, so the simpler
// refresh-on-change + atomic write is enough. Which item is next is NOT this
// file's question: the shared unclaimed order (#26224) still decides that;
// the rotation only decides who receives it.

// contributorRotationFileName is the durable rotation ledger's name under the
// contributors data directory.
const contributorRotationFileName = "contributor-rotation.json"

// contributorRotationPath overrides the ledger file in tests; "" means the
// contributors data directory.
var contributorRotationPath = ""

// contributorRotationLedgerVersion is the persisted schema version.
const contributorRotationLedgerVersion = 1

// contributorRotationAskWindow is how recently a login must have asked on the
// REST lane to still count as a waiting participant. Scanner workers poll
// every minute or two, so ten minutes covers several missed polls without
// keeping a login in the rotation that stopped asking. In memory only: a
// restart forgets the asks, and the first poll after it re-registers.
const contributorRotationAskWindow = 10 * time.Minute

// contributorRotationWorkedRetention bounds the per-item "last worked"
// records: the continuity window is minutes, so a day of history is far more
// than the preference ever needs, and the ledger cannot grow without bound.
const contributorRotationWorkedRetention = 24 * time.Hour

// contributorRotationGrant is one login's rotation record.
type contributorRotationGrant struct {
	// Given counts the items of new work this login has been handed since
	// the ledger began. Monotone; surfaced on the fleet status payload.
	Given int `json:"given"`
	// LastGivenAt is when this login last received new work. The
	// least-recently-given login is whose turn it is; the zero value (a
	// login that never took work) sorts as longest-waiting.
	LastGivenAt time.Time `json:"last_given_at,omitzero"`
	// TurnOfferedAt is when a refusal first named this login's turn. It is
	// the anchor the turn-pass bound counts from: offered and untaken past
	// hub.contributor_rotation_turn_pass_s, the turn passes on. Never
	// extended by later refusals — the bound runs from the FIRST offer —
	// and cleared by any grant.
	TurnOfferedAt time.Time `json:"turn_offered_at,omitzero"`
}

// contributorRotationWork records who last worked one work item.
type contributorRotationWork struct {
	Login string    `json:"login"`
	At    time.Time `json:"at"`
}

// contributorRotationLedgerFile is the durable ledger's on-disk shape.
type contributorRotationLedgerFile struct {
	Version int                                 `json:"version"`
	Grants  map[string]contributorRotationGrant `json:"grants,omitempty"`
	Worked  map[string]contributorRotationWork  `json:"worked,omitempty"`
}

// contributorRotationStore is the in-memory rotation state behind both
// hand-out paths, optionally backed by the durable ledger. All methods are
// safe for concurrent use; the mutex is never taken while holding the hub's
// or a connection's lock.
type contributorRotationStore struct {
	mu     sync.Mutex
	grants map[string]contributorRotationGrant
	worked map[string]contributorRotationWork
	// asks is the in-memory recency of each login's REST-lane asks (see
	// contributorRotationAskWindow). Not persisted.
	asks map[string]time.Time
	// path is the durable ledger's file; "" means in memory only.
	path string
	// loadedModTime / loadedSize remember the last on-disk state read, so a
	// read re-reads the file only when another process changed it.
	loadedModTime time.Time
	loadedSize    int64
	now           func() time.Time
}

func newContributorRotationStore(path string) *contributorRotationStore {
	st := &contributorRotationStore{
		grants: map[string]contributorRotationGrant{},
		worked: map[string]contributorRotationWork{},
		asks:   map[string]time.Time{},
		path:   path,
		now:    time.Now,
	}
	if path != "" {
		st.mu.Lock()
		st.refreshLocked()
		st.mu.Unlock()
	}
	return st
}

// contributorRotationStatePath resolves the durable ledger's file: the test
// override when set, else the contributors data directory when it exists,
// else "" (in memory, the pre-rotation behaviour).
func contributorRotationStatePath() string {
	if contributorRotationPath != "" {
		return contributorRotationPath
	}
	dir := getContributorsDir()
	if dir == "" {
		return ""
	}
	if _, err := os.Stat(dir); err != nil {
		return ""
	}
	return filepath.Join(dir, contributorRotationFileName)
}

// refreshLocked re-reads the durable ledger. A missing file is an empty
// ledger; an unreadable or unparseable one leaves the in-memory state exactly
// as it was, so a torn write can never silently drop the rotation order.
// Callers hold st.mu.
func (st *contributorRotationStore) refreshLocked() {
	if st == nil || st.path == "" {
		return
	}
	fi, err := os.Stat(st.path)
	if err != nil {
		st.loadedModTime = time.Time{}
		st.loadedSize = -1
		return
	}
	if st.loadedSize >= 0 && fi.Size() == st.loadedSize && fi.ModTime().Equal(st.loadedModTime) {
		return
	}
	st.loadedModTime = fi.ModTime()
	st.loadedSize = fi.Size()
	data, err := os.ReadFile(st.path)
	if err != nil {
		return
	}
	var file contributorRotationLedgerFile
	if err := json.Unmarshal(data, &file); err != nil {
		return
	}
	if file.Grants != nil {
		st.grants = file.Grants
	}
	if file.Worked != nil {
		st.worked = file.Worked
	}
}

// persistLocked writes the ledger atomically (temp file in the same
// directory, rename over the old one). Best-effort, like the server's other
// durable state: a failed write leaves the in-memory state authoritative for
// this process. Callers hold st.mu.
func (st *contributorRotationStore) persistLocked() {
	if st == nil || st.path == "" {
		return
	}
	grants := make(map[string]contributorRotationGrant, len(st.grants))
	for k, v := range st.grants {
		grants[k] = v
	}
	worked := make(map[string]contributorRotationWork, len(st.worked))
	cutoff := st.now().Add(-contributorRotationWorkedRetention)
	for k, v := range st.worked {
		if v.At.After(cutoff) {
			worked[k] = v
		}
	}
	data, err := json.MarshalIndent(contributorRotationLedgerFile{
		Version: contributorRotationLedgerVersion,
		Grants:  grants,
		Worked:  worked,
	}, "", "  ")
	if err != nil {
		slog.Error("contributor rotation ledger marshal failed", "error", err)
		return
	}
	if err := os.MkdirAll(filepath.Dir(st.path), 0o755); err != nil {
		slog.Error("contributor rotation ledger write failed", "path", st.path, "error", err)
		return
	}
	if err := atomicfile.WriteFile(st.path, data, 0o600); err != nil {
		slog.Error("contributor rotation ledger write failed", "path", st.path, "error", err)
	}
}

// rotationKey normalizes a login for the rotation maps: GitHub logins are
// case-insensitive, and the ledger keys on the lower-cased spelling.
func rotationKey(login string) string {
	return strings.ToLower(strings.TrimSpace(login))
}

// RecordGrant records that login was handed one item of new work at `at`:
// the count rises, the login goes to the back of the rotation, and any
// pending turn offer is cleared (the turn was taken).
func (st *contributorRotationStore) RecordGrant(login string, at time.Time) {
	login = rotationKey(login)
	if st == nil || login == "" || at.IsZero() {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshLocked()
	rec := st.grants[login]
	rec.Given++
	rec.LastGivenAt = at
	rec.TurnOfferedAt = time.Time{}
	st.grants[login] = rec
	st.persistLocked()
}

// NoteAsk records that login's workers asked for work on the REST lane at
// `at`, keeping the login a live rotation participant for
// contributorRotationAskWindow. In memory only; never persisted.
func (st *contributorRotationStore) NoteAsk(login string, at time.Time) {
	login = rotationKey(login)
	if st == nil || login == "" || at.IsZero() {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	cutoff := at.Add(-contributorRotationAskWindow)
	for l, t := range st.asks {
		if t.Before(cutoff) {
			delete(st.asks, l)
		}
	}
	st.asks[login] = at
}

// recentAsks returns the logins whose workers asked on the REST lane inside
// the ask window, lower-cased and sorted.
func (st *contributorRotationStore) recentAsks() []string {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	now := st.now()
	out := make([]string, 0, len(st.asks))
	for l, t := range st.asks {
		if now.Sub(t) <= contributorRotationAskWindow {
			out = append(out, l)
		}
	}
	sort.Strings(out)
	return out
}

// NoteWorked records that login last worked the item itemKey at `at`, the
// continuity signal for that item's later rework.
func (st *contributorRotationStore) NoteWorked(itemKey, login string, at time.Time) {
	login = rotationKey(login)
	if st == nil || login == "" || itemKey == "" || at.IsZero() {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshLocked()
	if st.worked == nil {
		st.worked = map[string]contributorRotationWork{}
	}
	st.worked[itemKey] = contributorRotationWork{Login: login, At: at}
	st.persistLocked()
}

// ContinuityHolder returns the login rework on the item should go to first:
// the login that last worked it inside the window, else the item's author.
// "" when neither is known. The preference is never a lock: a preferred
// login whose workers do not claim is also bounded by the turn-pass bound,
// which passes an untaken turn on to the next contributor.
func (st *contributorRotationStore) ContinuityHolder(itemKey, author string, window, now time.Time) string {
	if st == nil {
		return rotationKey(author)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshLocked()
	if w, ok := st.worked[itemKey]; ok && !w.At.IsZero() && now.Sub(w.At) <= window {
		return w.Login
	}
	return rotationKey(author)
}

// NoteTurnOffered records that a refusal named login's turn at `at`. Only the
// FIRST offer is kept — a later refusal must not extend the bound — and any
// grant clears it. It returns the effective offer time (the recorded one when
// it already existed), so the refusal can name when the turn passes.
func (st *contributorRotationStore) NoteTurnOffered(login string, at time.Time) time.Time {
	login = rotationKey(login)
	if st == nil || login == "" || at.IsZero() {
		return at
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshLocked()
	rec := st.grants[login]
	if rec.TurnOfferedAt.IsZero() {
		rec.TurnOfferedAt = at
		st.grants[login] = rec
		st.persistLocked()
		return at
	}
	return rec.TurnOfferedAt
}

// Entitled returns the participant whose turn it is: the
// least-recently-given login (never-given first; ties broken by login for
// determinism). The turn-pass bound is applied: a participant whose recorded
// turn offer waited past turnPass without a grant is bumped to the back —
// exactly as a grant would, without counting it — and the next participant
// is considered, so an absent contributor never blocks the rotation. ""
// when there are no participants.
func (st *contributorRotationStore) Entitled(participants []string, turnPass time.Duration, now time.Time) string {
	if st == nil || len(participants) == 0 {
		return ""
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshLocked()
	order := st.orderLocked(participants)
	changed := false
	for i, login := range order {
		if i == len(order)-1 {
			// The last candidate: passing it would cycle the turn back to
			// the front, so the turn lands here however stale its offer.
			return login
		}
		rec := st.grants[login]
		if rec.TurnOfferedAt.IsZero() || now.Sub(rec.TurnOfferedAt) < turnPass {
			return login
		}
		rec.LastGivenAt = now
		rec.TurnOfferedAt = time.Time{}
		st.grants[login] = rec
		changed = true
	}
	if changed {
		st.persistLocked()
	}
	return ""
}

// EntitledReadOnly is Entitled without the bumping: the turn-pass bound is
// reported (the stale offer would pass) but no state changes, for the status
// payload's read-only "whose turn" projection.
func (st *contributorRotationStore) EntitledReadOnly(participants []string, turnPass time.Duration, now time.Time) string {
	if st == nil || len(participants) == 0 {
		return ""
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshLocked()
	order := st.orderLocked(participants)
	for i, login := range order {
		if i == len(order)-1 {
			return login
		}
		rec := st.grants[login]
		if rec.TurnOfferedAt.IsZero() || now.Sub(rec.TurnOfferedAt) < turnPass {
			return login
		}
	}
	return ""
}

// orderLocked returns the participants sorted least-recently-given first. A
// participant with no record (or a zero LastGivenAt) sorts as
// longest-waiting; ties break on the login so the order is deterministic.
// Callers hold st.mu.
func (st *contributorRotationStore) orderLocked(participants []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(participants))
	for _, p := range participants {
		p = rotationKey(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		gi, gj := st.grants[out[i]], st.grants[out[j]]
		if !gi.LastGivenAt.Equal(gj.LastGivenAt) {
			return gi.LastGivenAt.Before(gj.LastGivenAt)
		}
		return out[i] < out[j]
	})
	return out
}

// RotationRecords returns a copy of every login's rotation record, for the
// fleet status payload.
func (st *contributorRotationStore) RotationRecords() map[string]contributorRotationGrant {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshLocked()
	out := make(map[string]contributorRotationGrant, len(st.grants))
	for k, v := range st.grants {
		out[k] = v
	}
	return out
}

// contributorRotation is the server's rotation store, built lazily and
// backed by the durable ledger whenever the contributors data directory
// exists.
func (s *Server) contributorRotation() *contributorRotationStore {
	if s == nil {
		return nil
	}
	s.contributorRotationOnce.Do(func() {
		s.contributorRotationStore = newContributorRotationStore(contributorRotationStatePath())
	})
	return s.contributorRotationStore
}

// rotationLoginOf is the rotation key of a connection's contributor: the
// GitHub login the REST lane's callers are verified as, lower-cased. A
// connection without a profile cannot be keyed and never takes part.
func rotationLoginOf(c *ContributorConnection) string {
	if c == nil || c.profile == nil {
		return ""
	}
	return rotationKey(c.profile.GitHubUsername)
}

// rotationIdleWorker reports whether the connection is an idle worker: live
// (its last pong is inside the heartbeat window — a dead socket is not a
// connected worker), no primary task, no fix dispatch, no other hive's task,
// not standby and not waiting on a model the hive refuses. Callers hold c.mu.
func rotationIdleWorkerLocked(c *ContributorConnection) bool {
	return c.currentTask == nil && len(c.fixTasks) == 0 && !c.busyElsewhere &&
		!c.standbyDeclared && !c.modelHeldLocked() &&
		time.Since(c.lastPong) <= wsHeartbeatTimeout
}

// rotationParticipants is the set of logins with at least one connected idle
// scanner worker on the websocket relay, plus the logins whose workers asked
// on the REST lane inside the ask window. Both hand-out paths consult the
// same set, so a login waiting on either channel is in the rotation for both.
// Sorted, lower-cased, deduplicated.
func (h *ContributeWSHub) rotationParticipants(st *contributorRotationStore) []string {
	logins := map[string]bool{}
	if h != nil {
		h.mu.RLock()
		for _, conn := range h.connections {
			if conn == nil {
				continue
			}
			conn.mu.Lock()
			login := rotationLoginOf(conn)
			idle := rotationIdleWorkerLocked(conn)
			conn.mu.Unlock()
			if login != "" && idle {
				logins[login] = true
			}
		}
		h.mu.RUnlock()
	}
	if st != nil {
		for _, login := range st.recentAsks() {
			if login != "" {
				logins[login] = true
			}
		}
	}
	out := make([]string, 0, len(logins))
	for l := range logins {
		out = append(out, l)
	}
	sort.Strings(out)
	return out
}

// rotationParticipants is the hub's participant set when the server wired a
// contribute hub, else the REST-lane askers alone.
func (s *Server) rotationParticipants(st *contributorRotationStore) []string {
	if s != nil && s.contributeHub != nil {
		return s.contributeHub.rotationParticipants(st)
	}
	if st == nil {
		return nil
	}
	return st.recentAsks()
}

// rotationTurnGate is the websocket path's half of the round-robin
// (hivecommons/hive#26265). It runs inside selectTaskPass under selectMu,
// after a candidate survived every admission rule and before anything is
// committed, so it decides only WHO receives the item the shared order
// already chose. It returns nil (and marks the turn taken on the pass) when
// the asking connection's login may be handed the item, or a task_unavailable
// naming the contributor whose turn it is.
//
// Fix-pr rework is deliberately not gated here: the fix queue already serves
// a contributor's own PRs to that contributor first (#12436), which IS the
// continuity preference, and a queued fix for another author's PR reaches
// the rotation through the REST lane's claim endpoint.
func (h *ContributeWSHub) rotationTurnGate(c *ContributorConnection, pass *selectPassState) *WSMessage {
	if h == nil || h.server == nil || c == nil || pass == nil {
		return nil
	}
	cfg := h.server.deps.Config
	if cfg == nil || !cfg.Hub.IsContributorRotationEnabled() {
		return nil
	}
	login := rotationLoginOf(c)
	if login == "" {
		return nil
	}
	st := h.server.contributorRotation()
	if st == nil {
		return nil
	}
	participants := h.rotationParticipants(st)
	if len(participants) <= 1 {
		// Nobody else is waiting: handing the item to the asker cannot
		// starve anyone, so the rotation is a no-op.
		pass.rotationTaken = true
		return nil
	}
	now := time.Now()
	entitled := st.Entitled(participants, cfg.Hub.ContributorRotationTurnPass(), now)
	if entitled == "" || entitled == login {
		pass.rotationTaken = true
		return nil
	}
	offeredAt := st.NoteTurnOffered(entitled, now)
	h.logger.Info("[contribute-ws] deferring task: another contributor's turn in the round-robin",
		"username", identityOf(c), "turn_holder", entitled,
		"turn_offered_at", offeredAt.UTC().Format(time.RFC3339),
		"turn_passes_after", cfg.Hub.ContributorRotationTurnPass().String())
	h.recordDecision(decisionUsername(c), decisionRefused, "", "", 0,
		"not this contributor's turn: "+entitled+" is next for new work (round-robin)")
	msg := h.taskUnavailable(taskUnavailableRotationTurn)
	msg.Message = "new work is shared round-robin across contributors: " + entitled +
		"'s scanners are next; your turn returns after theirs (an untaken turn passes after " +
		cfg.Hub.ContributorRotationTurnPass().String() + ")"
	return msg
}

// rotationRecordGrant stamps the asking login's rotation record at the point
// the websocket claim is committed (the same place the tier rate windows are
// stamped): the turn is consumed by a grant that reached the commit, and a
// later rollback (a failed mint, a lost socket) does not give the slot back —
// the login was picked, and the next item is the next login's turn.
func (h *ContributeWSHub) rotationRecordGrant(c *ContributorConnection, at time.Time) {
	if h == nil || h.server == nil {
		return
	}
	login := rotationLoginOf(c)
	if login == "" {
		return
	}
	if st := h.server.contributorRotation(); st != nil {
		st.RecordGrant(login, at)
	}
}

// rotationClaimStatusNotYourTurn is the REST claim endpoint's refusal status
// for a claim that arrived out of turn. It answers HTTP 429, the shape a
// retrying client already understands for "try again later" (the lane client
// classifies it beside at_cap), and the body names whose turn it is and when
// the turn passes.
const rotationClaimStatusNotYourTurn = "not_your_turn"

// rotationItemKey is the rotation's identity of one work item: the same
// normalized repo#number the lane claim keys use.
func rotationItemKey(repo string, number int) string {
	return normalizeClankerLaneRepo(repo) + "#" + fmt.Sprintf("%d", number)
}

// rotationClaimGate is the REST role-work claim endpoint's half of the
// round-robin (hivecommons/hive#26265). The REST lane has no server-side
// "who is next" of its own — the listing is the same for every caller — so
// the claim endpoint grants or withholds by contributor turn, with a visible
// reason. It returns nil when the caller may be granted the item, or the
// extra fields of the refusal (the handler writes them with status
// rotationClaimStatusNotYourTurn).
//
// Skipped entirely for: a hive with the rotation off; the reviewer lane (a
// review grant is per-verdict and reviewer farms are sized by their own
// grants, not by the new-work queue); a caller renewing its own live claim
// (a renewal is not new work); and a caller alone in the rotation. A
// continuity holder — the login that last worked the item inside the rework
// window, or the PR's author — is granted without the turn, which is the
// "rework goes first to who opened or last worked it" preference.
func (s *Server) rotationClaimGate(ctx context.Context, laneKind clankerLaneKind, role, repo string, number int, username string) map[string]any {
	if s == nil || username == "" {
		return nil
	}
	cfg := s.laneConfig()
	if cfg == nil || !cfg.Hub.IsContributorRotationEnabled() {
		return nil
	}
	if laneKind == clankerLaneReviewQueue {
		return nil
	}
	st := s.contributorRotation()
	if st == nil {
		return nil
	}
	login := rotationKey(username)
	now := time.Now()
	// The ask itself makes the caller's login a participant for the ask
	// window, whatever the answer: a fleet whose claims are all refused
	// still counts as waiting.
	st.NoteAsk(login, now)
	// A renewal of the caller's own claim is not new work: the item never
	// left the caller, so the rotation has nothing to say about it.
	if rec, ok := s.clankerLaneClaims().claimRecord(role, repo, number); ok && holderBelongsToLogin(rec.Holder, username) {
		return nil
	}
	participants := s.rotationParticipants(st)
	if len(participants) <= 1 {
		return nil
	}
	turnPass := cfg.Hub.ContributorRotationTurnPass()
	itemKey := rotationItemKey(repo, number)
	preferred := st.ContinuityHolder(itemKey, s.laneItemAuthor(ctx, laneKind, repo, number),
		cfg.Hub.ContributorRotationReworkWindow(), now)
	if preferred != "" && preferred == login {
		return nil
	}
	entitled := st.Entitled(participants, turnPass, now)
	if entitled == "" || entitled == login {
		return nil
	}
	offeredAt := st.NoteTurnOffered(entitled, now)
	passesAt := offeredAt.Add(turnPass)
	slog.Info("[role-work] claim deferred: another contributor's turn in the round-robin",
		"username", username, "turn_holder", entitled, "repo", repo, "number", number,
		"turn_passes_at", passesAt.UTC().Format(time.RFC3339))
	return map[string]any{
		"role": role, "repo": repo, "number": number,
		"turn_holder":    entitled,
		"turn_passes_at": passesAt.UTC().Format(time.RFC3339),
		"reason": fmt.Sprintf("new work is shared round-robin across contributors: %s's scanners are next for this item; the turn passes at %s, so retry then",
			entitled, passesAt.UTC().Format(time.RFC3339)),
	}
}

// rotationRecordClaimGrant stamps the caller's rotation record when the REST
// claim endpoint grants a NEW claim (a renewal adds nothing), and records the
// caller as the item's last worker for later continuity.
func (s *Server) rotationRecordClaimGrant(repo string, number int, username string) {
	if s == nil || username == "" {
		return
	}
	st := s.contributorRotation()
	if st == nil {
		return
	}
	login := rotationKey(username)
	now := time.Now()
	st.RecordGrant(login, now)
	st.NoteWorked(rotationItemKey(repo, number), login, now)
}

// laneItemAuthor resolves the author of a PR work item on a lane, the
// "login that opened it" half of the continuity preference. "" when the
// author is not known (an issue item has a reporter, not a worker, and no
// continuity holder of its own). Best-effort: a miss only means the
// preference falls back to the item's last recorded worker.
func (s *Server) laneItemAuthor(ctx context.Context, laneKind clankerLaneKind, repo string, number int) string {
	want := normalizeClankerLaneRepo(repo)
	switch laneKind {
	case clankerLaneCIQueue:
		for _, c := range s.clankerCIQueueCandidates() {
			if c.pr.Number == number && laneRepoMatches(c.repo, want) {
				return c.pr.Author
			}
		}
	case clankerLaneIssues:
		if hub := s.contributeHub; hub != nil {
			for _, it := range hub.fixQueue().Queued("") {
				if it.Number == number && laneRepoMatches(it.Repo, want) {
					return it.Author
				}
			}
		}
		// Author-owned rework the fix queue never carried: the tracker
		// item's author is the owner the PR was returned to.
		if items, ok := s.contributeTrackerItems(ctx); ok {
			for _, it := range items {
				if it.Kind == "pr" && it.Number == number && laneRepoMatches(it.Repo, want) {
					return it.Author
				}
			}
		}
	}
	return ""
}

// rotationFleetTally is one login's live-worker tally, collected under the
// connection lock while FleetSnapshot iterates the hub.
type rotationFleetTally struct {
	workers  int
	inFlight int
	idle     int
}

// rotationContributorRows builds the "All agents" per-contributor
// round-robin readout (hivecommons/hive#26265): the live-worker tallies
// joined with the rotation store's grant records, plus the REST-lane
// participants no websocket carries. Whose turn is the read-only projection
// (EntitledReadOnly), so a status poll never passes a turn. Callers may hold
// the hub's read lock: this takes no hub lock, only the store's.
func (h *ContributeWSHub) rotationContributorRows(tallies map[string]*rotationFleetTally) []FleetContributor {
	if h == nil || h.server == nil {
		return nil
	}
	st := h.server.contributorRotation()
	if st == nil {
		return nil
	}
	cfg := h.server.deps.Config
	rotationOn := cfg != nil && cfg.Hub.IsContributorRotationEnabled()
	now := time.Now()
	records := st.RotationRecords()

	// Participants: logins with an idle websocket worker, plus the REST
	// lane's recent askers — the same set the gates consult, minus the
	// busy-only logins a gate would skip anyway.
	inRotation := map[string]bool{}
	for login, t := range tallies {
		if t.idle > 0 {
			inRotation[login] = true
		}
	}
	asks := st.recentAsks()
	for _, login := range asks {
		inRotation[login] = true
	}
	participants := make([]string, 0, len(inRotation))
	for login := range inRotation {
		participants = append(participants, login)
	}
	sort.Strings(participants)
	var entitled string
	if rotationOn && len(participants) > 0 {
		entitled = st.EntitledReadOnly(participants, cfg.Hub.ContributorRotationTurnPass(), now)
	}

	rows := make([]FleetContributor, 0, len(tallies)+len(records)+len(asks))
	seen := map[string]bool{}
	addRow := func(login string, t *rotationFleetTally) {
		if login == "" || seen[login] {
			return
		}
		seen[login] = true
		rec := records[login]
		row := FleetContributor{Login: login, Given: rec.Given}
		if !rec.LastGivenAt.IsZero() {
			row.LastGivenAt = rec.LastGivenAt.UTC().Format(time.RFC3339)
		}
		if t != nil {
			row.Workers = t.workers
			row.InFlight = t.inFlight
			row.IdleWorkers = t.idle
		}
		row.WhoseTurn = rotationOn && login == entitled
		rows = append(rows, row)
	}
	for _, login := range participants {
		addRow(login, tallies[login])
	}
	// Logins with no live worker and no recent ask still appear when the
	// rotation ledger knows them, so an operator sees a contributor's
	// history after its fleet went home.
	logins := make([]string, 0, len(records))
	for login := range records {
		logins = append(logins, login)
	}
	sort.Strings(logins)
	for _, login := range logins {
		addRow(login, tallies[login])
	}
	if len(rows) == 0 {
		return nil
	}
	return rows
}
