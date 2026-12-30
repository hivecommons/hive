package dashboard

// The live Clanker roster (hivecommons/hive#26140).
//
// "All agents" lists every Clanker instance and what it holds. The rows were
// already built from live connection and heartbeat state when a status
// payload was served, but they reached the page only inside /api/status (and
// the frames derived from it), so the panel was exactly as current as the
// last status answer the browser got: a slow or failing status read left the
// last rows on screen with nothing saying how old they were. And an external
// worker's item was whatever its own heartbeat last said, never checked
// against the lane claim ledger, so a worker whose claim had lapsed kept
// showing the item and a worker that had just claimed showed idle until its
// next beat.
//
// GET /api/clankers/roster is the roster on its own, built at read time from
// three live records and nothing else:
//
//   - the websocket hub's connections and the tasks dispatched to each
//     (relay rows; a closed socket is gone from the next read);
//   - the presence table (external rows; a sign-off removes the row at once,
//     a missing worker lapses with its heartbeat lifetime);
//   - the lane claim ledger, which decides what an external instance holds
//     NOW. Where the heartbeat and the ledger disagree the ledger's item is
//     shown and the row says so.
//
// It never takes the status lock, never reads the status snapshot, never
// builds the stage tracker and never calls a forge, so it answers in
// milliseconds while /api/status is slow. The status payload's clankerAgents
// goes through the same builder, so the two can not disagree about a row.

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/dashboard/scalehist"
)

// The one-word row states. A relay's come from its dispatch record, an
// external worker's from its heartbeat phase and the items the ledger pass
// left on the row.
const (
	clankerStateIdle       = "idle"
	clankerStateWorking    = "working"
	clankerStateReviewing  = "reviewing"
	clankerStateClaiming   = "claiming"
	clankerStateDelivering = "delivering"
	clankerStateConnecting = "connecting"
	clankerPhaseStarting   = "starting"
	clankerItemKindReview  = "review"
	clankerItemKindIssue   = "issue"
	// clankerItemKindTurn is a cadence-lane claim (clanker_cadence_lane.go):
	// the item is the role's due turn, not a pull request or an issue.
	clankerItemKindTurn     = "turn"
	clankerClaimStateLive   = "live"
	clankerClaimStateNone   = "none"
	clankerTransportExtName = "external"
)

// Where a roster item came from.
const (
	clankerItemSourceDispatch = "dispatch"
	clankerItemSourcePresence = "presence"
	clankerItemSourceLedger   = "ledger"
)

// clankerRosterTime renders a roster timestamp; a zero time is omitted.
func clankerRosterTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// clankerItemState is the state word one held item gives its row.
func clankerItemState(item FrontendClankerAgentItem) string {
	if item.Kind == clankerItemKindTurn {
		return clankerStateProducing
	}
	if strings.EqualFold(strings.TrimSpace(item.State), codeStateRemediating) || item.Kind == taskKindFixPR {
		return codeStateRemediating
	}
	if item.Kind == clankerItemKindReview {
		return clankerStateReviewing
	}
	return clankerStateWorking
}

// clankerRelayRowState is a relay row's state: what its dispatch record says
// it holds, connecting while the hub is still withholding work from a socket
// that has not reported a model, idle otherwise. A remediation outranks the
// primary task, the same order the item list uses.
func clankerRelayRowState(items []FrontendClankerAgentItem, modelPending bool) string {
	if len(items) == 0 {
		if modelPending {
			return clankerStateConnecting
		}
		return clankerStateIdle
	}
	state := clankerItemState(items[0])
	for _, item := range items[1:] {
		if clankerItemState(item) == codeStateRemediating {
			state = codeStateRemediating
		}
	}
	return state
}

// clankerExternalRowState is an external row's state. With an item it is the
// item's word, except that a worker which says it is delivering is shown
// delivering. With none it is the worker's own phase when that names a state
// the roster knows (claiming, or connecting for a worker still starting), and
// idle otherwise: an unknown phase word never invents work.
func clankerExternalRowState(phase string, items []FrontendClankerAgentItem) string {
	phase = strings.ToLower(strings.TrimSpace(phase))
	live := items[:0:0]
	for _, item := range items {
		if !externalWorkerPresenceTerminalStates[strings.ToLower(strings.TrimSpace(item.State))] {
			live = append(live, item)
		}
	}
	if len(live) > 0 {
		if phase == clankerStateDelivering {
			return clankerStateDelivering
		}
		return clankerItemState(live[0])
	}
	switch phase {
	case clankerStateClaiming:
		return clankerStateClaiming
	case clankerStateConnecting, clankerPhaseStarting:
		return clankerStateConnecting
	}
	return clankerStateIdle
}

// liveClaims returns every live claim in the ledger, across roles and
// holders, as a snapshot: one lock and at most one ledger read for a whole
// roster. Like its neighbours it refreshes from the ledger and prunes lapsed
// records first, so an expired claim is never returned.
func (st *clankerLaneClaimStore) liveClaims() []clankerLaneClaim {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshIfChangedLocked()
	st.pruneLocked(st.now())
	out := make([]clankerLaneClaim, 0, len(st.claims))
	for _, claim := range st.claims {
		out = append(out, claim)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ClaimKey < out[j].ClaimKey })
	return out
}

// clankerClaimKindForSource names the item kind a ledger claim stands for
// when no heartbeat item says: a review-lane claim is a review, an issue-lane
// claim an issue, and every other lane hands out pull request fix work.
func clankerClaimKindForSource(source string) string {
	switch source {
	case string(clankerLaneReviewQueue):
		return clankerItemKindReview
	case clankerLaneSourceIssue:
		return clankerItemKindIssue
	case string(clankerLaneCadence):
		return clankerItemKindTurn
	}
	return taskKindFixPR
}

// clankerClaimNamesInstance reports whether a claim holder's instance is the
// one a presence row belongs to. A heartbeat that names its claim instance is
// matched exactly. One that does not (a worker older than the field) is
// matched by the farm's own naming: it claims as "<host>-worker-<id>" and
// announces as "worker-<id>", so the presence instance is the claim
// instance's tail. Anything else is not a match here; the item pass below
// may still pair it.
func clankerClaimNamesInstance(claimInstance, rowClaimInstance, rowInstance string) bool {
	if claimInstance == "" {
		return false
	}
	if rowClaimInstance != "" {
		return claimInstance == rowClaimInstance
	}
	if rowInstance == "" {
		return false
	}
	return claimInstance == rowInstance || strings.HasSuffix(claimInstance, "-"+rowInstance)
}

// clankerRosterRef is the short name of an item in a mismatch sentence.
func clankerRosterRef(repo string, number int) string {
	return fmt.Sprintf("%s#%d", repo, number)
}

// reconcileClankerRosterWithLedger makes the claim ledger the authority for
// what each EXTERNAL row holds. rows is the roster as the hub and the
// presence table give it; claims is a liveClaims snapshot.
//
// A relay row is left alone: its items are the hub's own dispatch record,
// which is the live record of what that socket holds.
//
// For an external row the live claims its instance holds become its items,
// with the ledger's claim time and expiry. Pairing a claim with a row goes
// from the most exact evidence to the least: the claim instance the
// heartbeat names, then the farm's instance naming, then (for a worker that
// names no claim instance) a claim of the same login and role on the very
// item the heartbeat reports. A claim is paired with one row only.
//
// What the heartbeat reports and the ledger does not back is handled by what
// the row is known to be:
//
//   - the row holds other live claims: the ledger's items are shown, the
//     reported one is dropped, and the row is flagged;
//   - the ledger says another holder has the item: the item stays (it is what
//     the worker says it is doing) marked claimState "none" with that holder
//     named, and the row is flagged;
//   - the row names a claim instance, so it is a lane worker whose claim is
//     gone (lapsed or released): the item stays marked "none", flagged;
//   - otherwise the worker may never have used the lane at all, so the item
//     stays marked "none" and nothing is flagged.
//
// A paired claim the heartbeat does not report is shown too (a worker between
// its claim and its next beat) and flagged unless the worker says it is
// claiming. The returned rows are new values; rows is not modified.
func reconcileClankerRosterWithLedger(rows []FrontendClankerAgent, claims []clankerLaneClaim) []FrontendClankerAgent {
	out := make([]FrontendClankerAgent, len(rows))
	copy(out, rows)
	if len(out) == 0 {
		return out
	}
	paired := make([]int, len(claims))
	for i := range paired {
		paired[i] = -1
	}
	byRow := make(map[int][]int, len(out))
	external := func(row FrontendClankerAgent) bool { return row.Transport == clankerTransportExtName }
	pair := func(ci, ri int) {
		paired[ci] = ri
		byRow[ri] = append(byRow[ri], ci)
	}
	// Pass 1: by instance.
	for ci, claim := range claims {
		login, instance := splitLaneClaimHolder(claim.Holder)
		role := normalizeAgentRole(claim.Role)
		for ri, row := range out {
			if !external(row) || row.Role != role || !strings.EqualFold(row.Login, login) {
				continue
			}
			if clankerClaimNamesInstance(instance, row.ClaimInstance, row.Instance) ||
				(row.ClaimInstance == "" && clankerClaimNamesLaneWorker(instance, role, row.Instance)) {
				pair(ci, ri)
				break
			}
		}
	}
	// Pass 2: by reported item, for rows that name no claim instance.
	for ci, claim := range claims {
		if paired[ci] >= 0 {
			continue
		}
		role := normalizeAgentRole(claim.Role)
		for ri, row := range out {
			if !external(row) || row.ClaimInstance != "" || row.Role != role || !holderBelongsToLogin(claim.Holder, row.Login) {
				continue
			}
			if clankerRowReports(row, claim.Repo, claim.Number) {
				pair(ci, ri)
				break
			}
		}
	}
	for ri, row := range out {
		if !external(row) {
			continue
		}
		out[ri] = clankerReconcileExternalRow(row, claims, byRow[ri])
	}
	return out
}

// clankerRowReports reports whether a row's heartbeat names repo#number.
func clankerRowReports(row FrontendClankerAgent, repo string, number int) bool {
	for _, item := range row.Items {
		if item.Number == number && sameLaneRepo(item.Repo, repo) {
			return true
		}
	}
	return false
}

// clankerReconcileExternalRow rewrites one external row's items from the
// claims paired with it (indexes into claims) and sets its mismatch and
// state; see reconcileClankerRosterWithLedger for the rules.
func clankerReconcileExternalRow(row FrontendClankerAgent, claims []clankerLaneClaim, own []int) FrontendClankerAgent {
	reported := row.Items
	items := make([]FrontendClankerAgentItem, 0, len(own)+len(reported))
	backed := make([]bool, len(reported))
	var notes []string
	for _, ci := range own {
		claim := claims[ci]
		item := FrontendClankerAgentItem{
			Repo: claim.Repo, Number: claim.Number,
			Kind:  clankerClaimKindForSource(claim.Source),
			State: clankerStateWorking,
		}
		if clankerClaimRepairsPR(claim) {
			item.Kind = taskKindFixPR
		}
		matched := false
		for i, rep := range reported {
			if rep.Number == claim.Number && sameLaneRepo(rep.Repo, claim.Repo) {
				// The worker's own spelling, kind, state and head ride along;
				// the holding, its start and its expiry are the ledger's.
				item = rep
				backed[i] = true
				matched = true
				break
			}
		}
		if clankerClaimRepairsPR(claim) {
			// A lane worker reports every item as "working"; the claim says
			// it is a repair.
			item.State = codeStateRemediating
		}
		item.Source = clankerItemSourceLedger
		item.ClaimState = clankerClaimStateLive
		item.ClaimHolder = claim.Holder
		item.ClaimedAt = clankerRosterTime(claim.ClaimedAt)
		item.ClaimExpiresAt = clankerRosterTime(claim.ExpiresAt)
		if since := clankerRosterTime(claim.ClaimedAt); since != "" {
			item.Since = since
		}
		items = append(items, item)
		if !matched && strings.ToLower(strings.TrimSpace(row.Phase)) != clankerStateClaiming {
			notes = append(notes, "the claim ledger says this instance holds "+clankerRosterRef(claim.Repo, claim.Number)+
				", which its heartbeat does not report")
		}
	}
	for i, rep := range reported {
		if backed[i] {
			continue
		}
		if externalWorkerPresenceTerminalStates[strings.ToLower(strings.TrimSpace(rep.State))] {
			// A finished item the worker still names is history, not a
			// holding: keep it as reported and compare nothing.
			items = append(items, rep)
			continue
		}
		ref := clankerRosterRef(rep.Repo, rep.Number)
		if len(own) > 0 {
			notes = append(notes, "the heartbeat reports "+ref+", but the claim ledger says this instance holds something else; showing the ledger's item")
			continue
		}
		rep.ClaimState = clankerClaimStateNone
		other := ""
		for _, claim := range claims {
			if claim.Number == rep.Number && normalizeAgentRole(claim.Role) == row.Role && sameLaneRepo(claim.Repo, rep.Repo) {
				other = claim.Holder
				break
			}
		}
		switch {
		case other != "":
			rep.ClaimHolder = other
			notes = append(notes, "the heartbeat reports "+ref+", but the claim ledger says "+other+" holds it")
		case row.ClaimInstance != "":
			notes = append(notes, "the heartbeat reports "+ref+", but this instance holds no live claim on it (lapsed or released)")
		}
		items = append(items, rep)
	}
	row.Items = items
	if len(items) == 0 {
		row.Items = nil
	}
	row.Mismatch = strings.Join(notes, "; ")
	row.State = clankerExternalRowState(row.Phase, row.Items)
	return row
}

// clankerRosterAgents is the live roster: the hub's connections and the
// presence table as they are right now, with the claim ledger deciding what
// each external instance holds. It is what every surface that lists Clanker
// instances serves (the roster endpoint, the status payload, the fast
// agent-status frame), so they can not disagree about a row.
func (s *Server) clankerRosterAgents(now time.Time) []FrontendClankerAgent {
	if s == nil {
		return nil
	}
	return s.clankerReconciledRows(s.contributeHub.ClankerAgents(now), now)
}

// clankerReconciledRows settles rows against the claim ledger and adds the
// work the hive's ledgers know and no row shows (clanker_activity.go).
func (s *Server) clankerReconciledRows(rows []FrontendClankerAgent, now time.Time) []FrontendClankerAgent {
	claims := s.clankerLaneClaims().liveClaims()
	return s.clankerRowsWithActivity(reconcileClankerRosterWithLedger(rows, claims), claims, now)
}

// ClankerRosterGroup is one "role @login xN" header of the panel: the number
// of instance rows the payload carries for that role and login.
type ClankerRosterGroup struct {
	Role  string `json:"role"`
	Login string `json:"login"`
	Count int    `json:"count"`
}

// ClankerRosterResponse is GET /api/clankers/roster.
type ClankerRosterResponse struct {
	OK bool `json:"ok"`
	// GeneratedAt is when this answer was built; the rows are read at that
	// moment, not copied from an older snapshot.
	GeneratedAt string `json:"generated_at"`
	// Count is the number of instance rows, and Groups their per role and
	// login counts: both are counted from Agents, so a header can never name
	// more instances than the rows under it.
	Count  int                    `json:"count"`
	Groups []ClankerRosterGroup   `json:"groups"`
	Agents []FrontendClankerAgent `json:"agents"`
	// Mismatches counts the rows whose heartbeat and ledger disagree.
	Mismatches int `json:"mismatches"`
	// TaskAgents are the live task-driven sessions: connections that
	// declared no role (ContributeWSHub.ClankerTaskAgents). They are listed
	// apart from Agents, so Count and Groups keep meaning what they meant.
	// TaskCount is counted from TaskAgents.
	TaskCount  int                    `json:"task_count"`
	TaskAgents []FrontendClankerAgent `json:"task_agents"`
}

// clankerRoster builds the roster answer at now.
func (s *Server) clankerRoster(now time.Time) ClankerRosterResponse {
	agents, taskAgents := s.clankerRosterBoth(now)
	if agents == nil {
		agents = []FrontendClankerAgent{}
	}
	if taskAgents == nil {
		taskAgents = []FrontendClankerAgent{}
	}
	resp := ClankerRosterResponse{
		OK:          true,
		GeneratedAt: now.UTC().Format(time.RFC3339Nano),
		Count:       len(agents),
		Groups:      []ClankerRosterGroup{},
		Agents:      agents,
		TaskCount:   len(taskAgents),
		TaskAgents:  taskAgents,
	}
	index := map[string]int{}
	for _, a := range agents {
		key := a.Role + "\x00" + strings.ToLower(a.Login)
		at, ok := index[key]
		if !ok {
			at = len(resp.Groups)
			index[key] = at
			resp.Groups = append(resp.Groups, ClankerRosterGroup{Role: a.Role, Login: a.Login})
		}
		resp.Groups[at].Count++
		if a.Mismatch != "" {
			resp.Mismatches++
		}
	}
	return resp
}

// handleClankerRoster serves GET /api/clankers/roster. It is a dashboard
// read behind the same authentication as /api/status, whose clankerAgents
// carries the same rows; it is never cached, because its whole point is that
// the rows are as of this read.
func (s *Server) handleClankerRoster(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSONStatus(w, http.StatusOK, s.clankerRoster(time.Now()))
}

// ── Scale sparklines: the roster extractor and handler ──────────────────────
//
// The per-group 24-hour scale series behind the "All agents" sparklines
// (hivecommons/hive#28700) lives in pkg/dashboard/scalehist, wired into the
// dashboard through the small extractor type below — the shape
// shape_admission_test.go prescribes (#28368): the Server monolith itself
// gains no field, method or file for the feature. The daemon's boot holds
// the store (Dependencies.ClankerScaleHistory), starts the sampler loop
// (scalehist.Run) and passes it the extractor (NewClankerScaleRoster).

// clankerScaleRowBusy reports whether a roster row state counts as work. The
// six busy words (clanker_roster.go, clanker_activity.go) are the shaded part
// of the sparkline; idle and connecting are not work.
func clankerScaleRowBusy(state string) bool {
	switch state {
	case clankerStateWorking, clankerStateReviewing, clankerStateClaiming,
		clankerStateDelivering, clankerStateProducing, codeStateRemediating:
		return true
	}
	return false
}

// clankerScaleRoster adapts the roster reads into the per-group sample the
// scale-history series keys on: one entry per person+role group (a
// task-driven session declares no role, so its key is the empty role),
// carrying the live instance count and how many of them were busy.
type clankerScaleRoster struct{ s *Server }

// ScaleGroups implements scalehist.Groups over the same roster read the
// endpoint serves, so a sparkline can never disagree with its row.
func (r clankerScaleRoster) ScaleGroups(now time.Time) map[string]scalehist.Point {
	if r.s == nil {
		return nil
	}
	agents, taskAgents := r.s.clankerRosterBoth(now)
	count := func(rows []FrontendClankerAgent, out map[string]scalehist.Point) {
		for _, a := range rows {
			key := scalehist.Key(a.Role, a.Login)
			p := out[key]
			p.N++
			if clankerScaleRowBusy(a.State) {
				p.B++
			}
			out[key] = p
		}
	}
	out := make(map[string]scalehist.Point)
	count(agents, out)
	count(taskAgents, out)
	return out
}

// NewClankerScaleRoster returns the roster extractor the daemon's sampler
// loop counts through (scalehist.Run): the scale-history counterpart of the
// roster read, kept narrow so Server's own shape stays flat.
func NewClankerScaleRoster(s *Server) scalehist.Groups { return clankerScaleRoster{s} }

// clankerScaleHistoryHandler serves GET /api/clankers/scale-history: the
// per-group 24-hour scale history behind the left menu's sparklines. A
// dashboard read behind the same authentication as the roster, never cached,
// read-only (the series is written only by the sampler loop). The store is
// read from the Dependencies at request time because core routes register
// before the dependencies attach; a server built without one serves an
// honest empty window.
func clankerScaleHistoryHandler(roster clankerScaleRoster) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var store *scalehist.Store
		if roster.s != nil && roster.s.deps != nil {
			store = roster.s.deps.ClankerScaleHistory
		}
		now := time.Now()
		writeJSONStatus(w, http.StatusOK, store.Response(now, roster.ScaleGroups(now)))
	}
}
