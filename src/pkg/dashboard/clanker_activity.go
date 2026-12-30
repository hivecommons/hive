package dashboard

// What a Clanker is doing, from the hive's own records.
//
// The roster (clanker_roster.go) lists relay sockets and presence heartbeats,
// so work done by anything else had no row and no word: a scheduled one-shot
// producer turn opens no socket and sends no heartbeat, and a lane claim whose
// holder no row could be matched to was dropped. The role then read "idle"
// while the hive's own ledgers said it was working. This file closes that gap
// from the two ledgers that know:
//
//   - the role turn ledger (role_cadence.go): an open one-shot turn is listed
//     as a row of its own for as long as the turn is open;
//   - the lane claim ledger: a live claim no listed row shows is listed under
//     the claim's own instance name.
//
// The long-lived worker beside it keeps its own state. It has nothing to
// report, and saying it runs the turn would be a guess.

import (
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

const (
	// clankerStateProducing is the row state of a producer's own turn.
	clankerStateProducing = "producing"
	// clankerItemSourceTurn marks an item read from the role turn ledger.
	clankerItemSourceTurn = "turn"
	// clankerScheduledRunInstance names a scheduled run that did not say which
	// worker it is (an entry point older than the instance field).
	clankerScheduledRunInstance = "scheduled run"

	// roleTurnRunningFor is how long a turn with no finish report is still
	// shown as running. It is the producer job's own deadline
	// (PRODUCER_DEADLINE_SECONDS in bin/clanker-worker-k8s.sh), after which
	// the run is dead whether or not it reported.
	roleTurnRunningFor = 50 * time.Minute
	// roleTurnUnconfirmedFor is the same for a turn the hive allowed and the
	// worker never confirmed. An entry point that reports turns confirms the
	// start once its setup is done; one that has not by now either cannot
	// report or never got that far.
	roleTurnUnconfirmedFor = 10 * time.Minute

	// clankerWorkerInstanceMark separates the host from the worker id in a
	// lane claim instance (lane_claims_instance, bin/lib/lane-claims.sh).
	clankerWorkerInstanceMark = "-worker-"
	// clankerClaimRenewalsMissed divides a claim's lifetime into the time its
	// holder may stay silent (clankerClaimRenewed).
	clankerClaimRenewalsMissed = 2
)

// roleTurnOpen reports whether the hive has a turn of the role running now.
func roleTurnOpen(rec roleTurnRecord, now time.Time) bool {
	if rec.TurnID == "" || rec.StartedAt.IsZero() || !rec.FinishedAt.IsZero() {
		return false
	}
	limit := roleTurnRunningFor
	if !rec.Reported {
		limit = roleTurnUnconfirmedFor
	}
	return now.Sub(rec.StartedAt) < limit
}

// noteInstance records which worker runs turnID, once it says so.
func (st *roleTurnStore) noteInstance(role, turnID, instance string) {
	if st == nil || instance == "" {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	rec, ok := st.records[role]
	if !ok || rec.TurnID != turnID || rec.Instance == instance {
		return
	}
	rec.Instance = instance
	st.records[role] = rec
	st.persistLocked()
}

// lastFinished returns the role's newest finished turn, which stays known
// while a newer turn runs. The turn ledger keeps one record per role, so after
// a restart it is known only when the recorded turn is itself finished.
func (st *roleTurnStore) lastFinished(role string) (roleTurnRecord, bool) {
	if st == nil {
		return roleTurnRecord{}, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	rec, ok := st.finished[role]
	return rec, ok
}

// lastFinishedTurnView is the role's newest finished turn as the payload
// carries it. A turn that was a cadence-lane claim also has the reason its
// worker gave at the release, read from the claim ledger's release log.
func (s *Server) lastFinishedTurnView(role string) *roleTurnView {
	rec, ok := s.roleTurns().lastFinished(role)
	if !ok {
		return nil
	}
	view := roleTurnViewOf(rec)
	if view == nil || rec.Transport != roleTurnTransportLane {
		return view
	}
	for _, rel := range s.clankerLaneClaims().Releases() {
		// The release that ended this turn: a later one belongs to a turn
		// after it, whose worker may have vanished without finishing it.
		if normalizeAgentRole(rel.Role) == role && clankerCadenceTurnIs(rel.Repo, rel.Number) &&
			!rel.At.Before(rec.StartedAt) && !rel.At.After(rec.FinishedAt) {
			view.Reason = strings.TrimSpace(rel.Reason)
		}
	}
	return view
}

// openScheduledTurns returns the one-shot turns running now, by role. A lane
// turn is a claim and a relay turn a task on its socket: both are already on
// a row.
func (s *Server) openScheduledTurns(now time.Time) []roleTurnRecord {
	var out []roleTurnRecord
	for _, rec := range s.roleTurns().list() {
		if rec.Transport == roleTurnTransportOneShot && rec.By != "" && roleTurnOpen(rec, now) {
			out = append(out, rec)
		}
	}
	return out
}

// clankerClaimNamesLaneWorker reports whether claimInstance is the claim name
// of the lane worker announced as rowInstance. That worker
// (bin/scanner-worker.sh) announces as "<role>-<id>" and claims as
// "<host>-worker-<id>" with the id cut to fit the name limit, so the tail rule
// of clankerClaimNamesInstance never matches it. A cut id is accepted only
// when the host is the id's own start (a pod, whose name is both).
func clankerClaimNamesLaneWorker(claimInstance, role, rowInstance string) bool {
	id, ok := strings.CutPrefix(rowInstance, role+"-")
	if !ok || id == "" {
		return false
	}
	// A host or an id may itself contain the mark, so every split is tried.
	for at := 0; ; {
		next := strings.Index(claimInstance[at:], clankerWorkerInstanceMark)
		if next < 0 {
			return false
		}
		host := claimInstance[:at+next]
		claimed := claimInstance[at+next+len(clankerWorkerInstanceMark):]
		if claimed != "" && (claimed == id || (host != "" && strings.HasPrefix(id, claimed) && strings.HasPrefix(id, host))) {
			return true
		}
		at += next + 1
	}
}

// clankerClaimRepairsPR reports whether a lane claim is repair work on a pull
// request: the CI lane, or an issue-lane claim that carries a head (HeadSHA is
// empty for an issue).
func clankerClaimRepairsPR(claim clankerLaneClaim) bool {
	return claim.Source == string(clankerLaneCIQueue) ||
		(claim.Source == clankerLaneSourceIssue && claim.HeadSHA != "")
}

// clankerClaimRenewed reports whether the claim's holder still renews it. A
// holder renews at a third of the claim's lifetime, so one that has not for
// half of it has stopped, whatever is left before the claim lapses.
func clankerClaimRenewed(claim clankerLaneClaim, now time.Time) bool {
	last := lastActivity(claim)
	return now.Sub(last) < claim.ExpiresAt.Sub(last)/clankerClaimRenewalsMissed
}

// clankerClaimsNotListed returns the claims a worker is still renewing that no
// row of the same login and role shows.
func clankerClaimsNotListed(rows []FrontendClankerAgent, claims []clankerLaneClaim, now time.Time) []clankerLaneClaim {
	var out []clankerLaneClaim
	for _, claim := range claims {
		role, listed := normalizeAgentRole(claim.Role), !clankerClaimRenewed(claim, now)
		for _, row := range rows {
			if row.Role == role && holderBelongsToLogin(claim.Holder, row.Login) && clankerRowReports(row, claim.Repo, claim.Number) {
				listed = true
				break
			}
		}
		if !listed {
			out = append(out, claim)
		}
	}
	return out
}

// clankerRowsWithActivity completes the reconciled roster with the work the
// hive's ledgers know and no row shows, and words and links every external
// row's items. rows is freshly built, so it is changed in place.
func (s *Server) clankerRowsWithActivity(rows []FrontendClankerAgent, claims []clankerLaneClaim, now time.Time) []FrontendClankerAgent {
	var extra []FrontendClankerAgent
	for _, claim := range clankerClaimsNotListed(rows, claims, now) {
		login, instance := splitLaneClaimHolder(claim.Holder)
		role := normalizeAgentRole(claim.Role)
		if login == "" || role == "" {
			continue
		}
		// The claim is the row's only evidence, so the reconcile pass builds
		// its item exactly as it does for a row that has a heartbeat.
		row := clankerReconcileExternalRow(FrontendClankerAgent{
			Login: login, Role: role, Transport: clankerTransportExtName, Instance: instance,
			Phase: clankerStateClaiming, Since: clankerRosterTime(claim.ClaimedAt), LastSeen: clankerRosterTime(lastActivity(claim)),
		}, []clankerLaneClaim{claim}, []int{0})
		row.Phase = ""
		extra = append(extra, row)
	}
	for _, turn := range s.openScheduledTurns(now) {
		instance := turn.Instance
		if instance == "" {
			instance = clankerScheduledRunInstance
		}
		since := clankerRosterTime(turn.StartedAt)
		extra = append(extra, FrontendClankerAgent{
			Login: turn.By, Role: turn.Role, Transport: clankerTransportExtName, Instance: instance, Since: since,
			State: clankerStateProducing,
			Items: []FrontendClankerAgentItem{{Kind: clankerItemKindTurn, State: clankerStateProducing, Since: since, Source: clankerItemSourceTurn}},
		})
	}
	if len(extra) > 0 {
		for i := range extra {
			allowed, reason, _ := s.localClankerGate(extra[i].Login, extra[i].Role)
			extra[i].NotAuthorized, extra[i].AuthorizationReason = !allowed, reason
		}
		s.stampClankerRoleCadence(extra, now)
		rows = append(rows, extra...)
		sort.SliceStable(rows, func(i, j int) bool {
			if rows[i].Role != rows[j].Role {
				return rows[i].Role < rows[j].Role
			}
			return strings.ToLower(rows[i].Login) < strings.ToLower(rows[j].Login)
		})
	}
	cfg := s.laneConfig()
	for i := range rows {
		if rows[i].Transport != clankerTransportExtName {
			continue
		}
		// A role that produces nothing (dedupe's repository-wide sweep) is
		// working through its turn, not producing.
		produces := cfg == nil || string(agentQueueEffect(cfg, rows[i].Role)) == config.QueueEffectProduces
		if rows[i].State == clankerStateProducing && !produces {
			rows[i].State = clankerStateWorking
		}
		for j := range rows[i].Items {
			item := &rows[i].Items[j]
			if item.Kind == clankerItemKindTurn {
				item.State = rows[i].State
			} else if item.URL == "" {
				item.URL = clankerLaneItemURL(cfg, *item)
			}
		}
	}
	return rows
}

// clankerLaneItemURL links an item a heartbeat or a claim names by repository
// and number only. A repository with no owner, or on a forge whose address is
// not configured, gets no link.
func clankerLaneItemURL(cfg *config.Config, item FrontendClankerAgentItem) string {
	if cfg == nil || item.Number <= 0 || !externalWorkerRepoRE.MatchString(item.Repo) {
		return ""
	}
	isPR := item.State == codeStateRemediating
	switch item.Kind {
	case clankerItemKindReview, taskKindFixPR, "ci", "adjudication":
		isPR = true
	}
	if cfg.RepoOnGitHub(item.Repo) {
		kind := clankerItemKindIssue
		if isPR {
			kind = "pr"
		}
		return overviewItemURL("", item.Repo, item.Number, kind, "https://"+cfg.GitHub.Forge())
	}
	return clankerFallbackItemURL(&WSTaskAssign{
		Repo: item.Repo, Number: item.Number,
		Forge: cfg.ForgeKindForRepo(item.Repo), ForgeURL: cfg.ForgeURLForRepo(item.Repo),
	}, isPR)
}
