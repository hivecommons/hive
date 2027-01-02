package dashboard

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/worksource"
)

// One issue, one worker, whichever way it was taken
// (hivecommons/hive#26157).
//
// A worker takes an ISSUE in one of two ways that kept separate books:
//
//   - a farm worker claims it on the role-work lane
//     (POST /api/contribute/role-work/claim, the clankerLaneClaimStore);
//   - a websocket relay is handed it by task selection (selectTaskPass), which
//     commits the relay's currentTask, its lease and its claims-ledger claim.
//
// Neither read the other. The lane claim checked only that the issue was in
// the role's lane; selection's hold check (issueHolds) never read the lane
// claim store; and the one-fixer rule of #25978 (fixer_exclusivity.go) covered
// pull requests only. Measured on 2026-12-22: four issues were each worked
// twice within 10 to 20 minutes, by a relay and by a second session of the
// same login, and three of them ended with two open pull requests.
//
// This file is the cross-check for issues. Each side asks the other side's own
// definition of live, at decision time:
//
//   - a lane claim is live while it is unexpired (the store prunes a lapsed
//     record before it answers). A lapsed claim holds nothing;
//   - a relay holds an issue while one of its connections carries it as its
//     current task, the definition issueHolds and the lane listing already
//     use. A relay that disconnected holds the issue only for as long as its
//     resumable lease lives, which the admission ladder reports as in flight;
//     once the lease is gone it holds nothing.
//
// The login is never consulted: a farm worker and a relay under one login are
// two workers.
//
// Lock order. Both decisions are made under the lock the one-fixer rule
// already uses, clankerLaneClaimStore.fixerExclusionMu, with the order that
// file documents. Selection adds one edge in front of it:
//
//	selectMu -> fixerExclusionMu -> { lane store mu -> ledger file lock }
//	            fixerExclusionMu -> { hub.mu.RLock -> connection mu }
//
// selectMu is never taken under fixerExclusionMu (the lane handler takes no
// hub selection lock, and the fix dispatch pass does not select issues), so
// the order cannot cycle. The mutex is held across in-memory reads and writes
// plus the lane ledger's own lock/refresh step; it is never held across a
// forge read. Selection takes it for the commit of the relay's current task
// only, after its live gate and before its lease and ledger claim.

const (
	// issueHoldLaneClaim starts the hold name of an issue a lane worker holds,
	// in the vocabulary issueHolds uses ("relay task held by ...").
	issueHoldLaneClaim = "lane claim held by "
	// issueHolderSourceRelayTask marks a holder record synthesized from a
	// relay's current task (relayIssueHolderRecord). It is never stored in the
	// ledger.
	issueHolderSourceRelayTask = "relay_task"
	// laneClaimLiveGateTimeout bounds each live forge read an issue-lane claim
	// makes. The reads run before the exclusion lock is taken.
	laneClaimLiveGateTimeout = 10 * time.Second
)

// laneIssueHoldName names a lane worker's hold on an issue. It carries no
// expiry, so a renewal does not change the name and re-log the skip.
func laneIssueHoldName(claim clankerLaneClaim) string {
	return issueHoldLaneClaim + claim.Holder + " (" + claim.Role + " lane)"
}

// laneIssueHolds returns every actionable issue a lane worker holds right
// now, keyed like issueHolds and named by its holder. It is selection's read
// of the lane: one ledger refresh for the pass, and no walk over the issues at
// all while nobody holds a lane claim. A claim on a pull request (rework, the
// CI queue) never matches: only actionable issues are walked, and an issue and
// a pull request never share a number in one repository.
func (h *ContributeWSHub) laneIssueHolds(repos []FrontendRepo) map[string]string {
	live := h.liveLaneFixClaims()
	if len(live) == 0 {
		return nil
	}
	byNumber := make(map[int][]clankerLaneClaim, len(live))
	for _, claim := range live {
		byNumber[claim.Number] = append(byNumber[claim.Number], claim)
	}
	holds := map[string]string{}
	for _, repo := range repos {
		if len(repo.ActionableIssues) == 0 {
			continue
		}
		forEachActionableIssue(nil, "", repo.Full, repo.ActionableIssues, func(_ map[string]any, ref worksource.Ref) {
			if ref.Number <= 0 {
				return
			}
			if claim, held := laneFixClaimOn(byNumber[ref.Number], repo.Full, ref.Number); held {
				holds[ref.Key()] = laneIssueHoldName(claim)
			}
		})
	}
	return holds
}

// addLaneIssueHolds merges the lane workers' holds into a hold map built by
// issueHolds. A hold already named there keeps its name.
func (h *ContributeWSHub) addLaneIssueHolds(holds map[string]string, repos []FrontendRepo) {
	for key, name := range h.laneIssueHolds(repos) {
		if _, held := holds[key]; !held {
			holds[key] = name
		}
	}
}

// relayIssueHolderRecord renders a relay's current task in the lane's claim
// record shape, so a refused lane claim answers with the existing `held`
// fields and a lane row can name the holder through claimed_by. The holder is
// the relay's login plus its session, or its connection when it has none
// ("alice#conn-7"), the login#instance form a lane holder uses. The expiry is
// when the task's hub-owned lease lapses unless the relay renews it.
// The caller holds conn.mu.
func relayIssueHolderRecord(connID string, conn *ContributorConnection, task *WSTaskAssign) clankerLaneClaim {
	login := accountOf(conn)
	if conn.profile != nil && strings.TrimSpace(conn.profile.GitHubUsername) != "" {
		login = conn.profile.GitHubUsername
	}
	instance := strings.TrimSpace(conn.session)
	if instance == "" {
		instance = connID
	}
	rec := clankerLaneClaim{
		Repo:      normalizeClankerLaneRepo(task.Repo),
		Number:    task.Number,
		Source:    issueHolderSourceRelayTask,
		Holder:    laneClaimHolder(login, instance),
		ClaimedAt: conn.taskAssignedAt,
	}
	if !conn.lastLeaseRenew.IsZero() {
		rec.ExpiresAt = conn.lastLeaseRenew.Add(wsTaskTimeout)
	}
	return rec
}

// relayIssueHolders returns the relay working each held work item right now,
// keyed like issueHolds (bundled children included). It is the lane's read of
// the relays: the same connections, the same current tasks and the same keys
// issueHolds reads, so the lane and selection cannot disagree about whether a
// relay is on an issue.
func (h *ContributeWSHub) relayIssueHolders() map[string]clankerLaneClaim {
	if h == nil {
		return nil
	}
	out := map[string]clankerLaneClaim{}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for connID, conn := range h.connections {
		conn.mu.Lock()
		if task := conn.currentTask; task != nil {
			rec := relayIssueHolderRecord(connID, conn, task)
			for _, key := range task.heldKeys() {
				if _, seen := out[key]; !seen {
					out[key] = rec
				}
			}
		}
		conn.mu.Unlock()
	}
	return out
}

// relayIssueHolder returns the relay working repo#number now, or ok=false.
func (h *ContributeWSHub) relayIssueHolder(repo string, number int) (clankerLaneClaim, bool) {
	if h == nil || number <= 0 || strings.TrimSpace(repo) == "" {
		return clankerLaneClaim{}, false
	}
	// The key is resolved before the hub lock: canonicalRepoKey reads the
	// status snapshot under its own lock.
	key := claims.Key(h.canonicalRepoKey(repo), number)
	rec, ok := h.relayIssueHolders()[key]
	return rec, ok
}

// lockIssueForRelay is selection's half of the rule, and the ONE place a relay
// assignment decides it: every path that commits an issue as a relay's current
// task takes it first. It takes fixerExclusionMu and reports the lane worker
// that holds repo#number, or nil when the relay may take it. The caller keeps
// the mutex until the relay's current task is written and then calls unlock
// (safe to call more than once), so no lane claim can be granted in between;
// on a refusal it calls unlock at once and commits nothing.
//
// An item with no issue number (external work) and a hub with no server have
// no lane to collide with: unlock is a no-op and the holder is nil.
func (h *ContributeWSHub) lockIssueForRelay(repo string, number int) (unlock func(), holder *clankerLaneClaim) {
	if h == nil || h.server == nil || number <= 0 {
		return func() {}, nil
	}
	store := h.server.clankerLaneClaims()
	store.fixerExclusionMu.Lock()
	var once sync.Once
	unlock = func() { once.Do(store.fixerExclusionMu.Unlock) }
	if claim, held := laneFixClaimOn(store.liveFixClaims(), repo, number); held {
		return unlock, &claim
	}
	return unlock, nil
}

// issueLaneHeldAtCommit answers a selection whose chosen issue a lane worker
// claimed between the candidate scan and the commit. Nothing was committed, so
// nothing is rolled back. The issue is remembered for the rest of this ready
// and the scan runs again, so the same ready hands out the next candidate
// (the rescan #23609 added for a claim refused at commit); when the rescans
// are spent the relay is told there is no matching work, counted as in flight.
func (h *ContributeWSHub) issueLaneHeldAtCommit(c *ContributorConnection, pass *selectPassState, repoFull string, number int, key string, holder clankerLaneClaim) *WSMessage {
	hold := laneIssueHoldName(holder)
	if h.logger != nil {
		h.logger.Info("[contribute-ws] skip: a lane worker claimed the issue before the assignment was committed",
			"username", decisionUsername(c), "repo", repoFull, "number", number, "hold", hold)
	}
	if pass != nil && len(pass.refusedAtCommit) < maxRefusedAtCommitRetries {
		if pass.refusedAtCommit == nil {
			pass.refusedAtCommit = map[string]string{}
		}
		pass.refusedAtCommit[key] = hold
		pass.retry = true
		return nil
	}
	msg := h.taskUnavailable(taskUnavailableNoMatchingWork)
	msg.Filtered = map[string]int{filterInFlight: 1}
	return msg
}

// issueLaneClaimRefusal is what the issue lane answers a claim it will not
// grant before the claim store is asked: the ladder's withheld row, or the
// relay that is working the issue.
type issueLaneClaimRefusal struct {
	withheld *AdmissionWithheldItem
	relay    *clankerLaneClaim
}

// issueLaneClaimAdmission decides a claim on an ISSUE of the issue lane by the
// ONE admission ladder the lane's listing uses (classifyCandidate: the
// repository gates, an operator hold, umbrella and owner-only issues, a
// tracker, cooldowns, a live hold, an open pull request that covers the issue,
// and the rest), run now, on current state, not on the listing's snapshot. A
// worker must not be able to claim an issue its own listing would show as
// withheld. It then asks the forge whether an open pull request already closes
// the issue (issueLaneCoverRefusal), the same question a relay's assignment
// asks through its ledger claim, and last whether an unfinished draft holds the
// issue (issueLaneDraftRefusal): up to two forge reads.
//
// nil means the claim may go on. What it leaves alone:
//   - the caller's own live claim: re-claiming is the holder's renewal, and
//     the open pull request that covers the issue by then is its own;
//   - an item that is not an actionable issue (an author-owned rework pull
//     request): the one-fixer rule decides those.
//
// An issue a relay is working is reported as the relay, not as a withheld
// row, so the handler answers `held` by name; lockLaneFixClaim repeats that
// read under the exclusion lock, which is what decides a same-instant race.
func (s *Server) issueLaneClaimAdmission(ctx context.Context, role, repo string, number int, holder string) *issueLaneClaimRefusal {
	if s == nil {
		return nil
	}
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if status == nil {
		return nil
	}
	if own, ok := s.clankerLaneClaims().liveClaim(role, repo, number); ok && strings.EqualFold(own.Holder, holder) {
		return nil
	}
	hub := s.laneAdmissionHub()
	var (
		found    bool
		repoFull string
		outcome  admissionOutcome
		cand     withheldCandidate
		ladder   *admissionLadder
	)
	// repo is the canonical spelling the claim resolved (the snapshot's Full),
	// so it is matched exactly: two repositories that share a short name in
	// two organisations must not be judged by each other's issues. A bare
	// name matches by name, as the claim's own lane lookup does.
	want := normalizeClankerLaneRepo(repo)
	for _, r := range status.Repos {
		if found {
			break
		}
		if normalizeClankerLaneRepo(r.Full) != want && (strings.Contains(want, "/") || normalizeClankerLaneRepo(r.Name) != want) {
			continue
		}
		forEachActionableIssue(nil, "", r.Full, r.ActionableIssues, func(issue map[string]any, ref worksource.Ref) {
			if found || ref.Number != number {
				return
			}
			if ladder == nil {
				ladder = hub.newAdmissionLadder(time.Now(), status.Repos)
			}
			found, repoFull = true, r.Full
			cand = withheldCandidateFrom(r.Full, ref, issue)
			outcome = ladder.issueOffer(r, issue, ref, nil)
		})
	}
	if !found {
		return nil
	}
	if outcome.heldItem != nil {
		w := newWithheldItem(cand, filterOperatorHold)
		return &issueLaneClaimRefusal{withheld: &w}
	}
	if w := outcome.withheld; w != nil {
		if w.Reason == withheldReasonInFlight {
			if rec, ok := hub.relayIssueHolder(repoFull, number); ok {
				return &issueLaneClaimRefusal{relay: &rec}
			}
		}
		return &issueLaneClaimRefusal{withheld: w}
	}
	if outcome.offered != nil && outcome.offered.requiresClose {
		login, _, _ := strings.Cut(holder, "#")
		if allowed, _ := hub.contributorCanCloseIssue(hub.standalonePermissionCtx(), repoFull, login); !allowed {
			w := newWithheldItem(cand, withheldReasonClosePermission)
			return &issueLaneClaimRefusal{withheld: &w}
		}
	}
	if reason := s.issueLaneCoverRefusal(ctx, hub, repoFull, number, cand.ref.Key()); reason != "" {
		code := withheldReasonLiveGate
		if strings.HasPrefix(reason, ghpkg.ClaimBlockReasonOpenPRPrefix) {
			code = contributorAdmissionReasonOpenPRLinked
		}
		w := newWithheldItem(cand, code)
		w.Detail = withheldReasonLabel(code) + ": " + reason
		return &issueLaneClaimRefusal{withheld: &w}
	}
	if reason := s.issueLaneDraftRefusal(ctx, hub, repoFull, number); reason != "" {
		w := newWithheldItem(cand, withheldReasonLiveGate)
		w.Detail = withheldReasonLabel(withheldReasonLiveGate) + ": " + reason
		return &issueLaneClaimRefusal{withheld: &w}
	}
	return nil
}

// issueLaneDraftRefusal is the relay hand-out's unfinished-draft rule
// (unfinishedDraftFor, hivecommons/hive#26549) for a lane claim. A lane claim
// carries no instruction to finish a draft, so any verdict but "none" refuses
// it, and so does a draft that cannot be read. "" admits. A repository on
// another forge has no read to make.
//
// The refusal is not remembered with markAssignBlocked: that would keep the
// issue from the relay that is meant to finish the draft.
func (s *Server) issueLaneDraftRefusal(ctx context.Context, hub *ContributeWSHub, repoFull string, number int) string {
	if s.deps != nil && s.deps.Config != nil && !s.deps.Config.RepoOnGitHub(repoFull) {
		return ""
	}
	readCtx, cancel := context.WithTimeout(ctx, laneClaimLiveGateTimeout)
	defer cancel()
	// No username: a lane claim is refused whether or not its worker can push.
	draft, verdict, err := hub.unfinishedDraftFor(readCtx, repoFull, number, "", "", time.Now())
	if err != nil {
		// The forge's own error stays in the log, not in the worker's answer.
		if s.logger != nil {
			s.logger.Warn("[role-work] unfinished draft read failed before a lane claim; refusing the claim",
				"repo", repoFull, "number", number, "error", err)
		}
		return "the draft pull request that covers the issue could not be read"
	}
	switch verdict {
	case unfinishedDraftNone:
		return ""
	case unfinishedDraftFresh:
		return unfinishedDraftFreshReason(*draft)
	case unfinishedDraftHeld:
		return unfinishedDraftHeldReason(*draft)
	case unfinishedDraftTakeover:
		return unfinishedDraftTakeoverReason(*draft)
	default:
		// A quiet task draft: unfinishedDraftCannotPush, with no username
		// (which also means unfinishedDraftAdopt is never answered).
		return fmt.Sprintf("unfinished draft pull request #%d from an ended hive task covers the issue; a relay is handed it to finish, a lane claim is not", draft.Number)
	}
}

// issueLaneCoverRefusal is the last-moment forge read of an issue-lane claim:
// the dispatch gate a relay's fresh ledger claim runs
// (ghpkg.Client.IssueDispatchBlockReason, #14799), which refuses an issue an
// OPEN pull request already links with a closing keyword, a held issue and an
// untriaged one. The status snapshot the ladder read can be behind the forge
// by an enumeration cycle; this read is not. "" admits.
//
// A refusal is remembered like selection's own live refusal (markAssignBlocked),
// so the listing withholds the issue as live_gate for assignGateBlockedTTL and
// the fleet does not repeat the read on every claim.
//
// A failed read admits, with a warning: the ladder above already judged the
// issue on the hive's own state, the worker checks cover again before it opens
// a pull request, and a forge outage must not stop every lane claim. A hive
// with no GitHub client, and a repository on another forge, have no read to
// make.
func (s *Server) issueLaneCoverRefusal(ctx context.Context, hub *ContributeWSHub, repoFull string, number int, key string) string {
	gate := s.clankerLaneClaims().issueDispatchGate
	if gate == nil {
		if s.deps == nil || s.deps.GHClient == nil {
			return ""
		}
		if s.deps.Config != nil && !s.deps.Config.RepoOnGitHub(repoFull) {
			return ""
		}
		gate = s.deps.GHClient.IssueDispatchBlockReason
	}
	gateCtx, cancel := context.WithTimeout(ctx, laneClaimLiveGateTimeout)
	defer cancel()
	reason, err := gate(gateCtx, repoFull, number)
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("[role-work] live issue read failed before a lane claim; claiming on the hive's own state",
				"repo", repoFull, "number", number, "error", err)
		}
		return ""
	}
	if reason != "" {
		hub.markAssignBlocked(key, time.Now(), assignGateBlockedTTL, reason)
	}
	return reason
}

// writeIssueLaneClaimRefusal answers a claim issueLaneClaimAdmission refused.
// A withheld issue answers `not_in_lane` with the listing's own withheld row
// (the shape the reviewer lane's refusal already has, so a worker skips the
// item instead of retrying the claim); an issue a relay is working answers
// `held`, naming the relay.
func writeIssueLaneClaimRefusal(w http.ResponseWriter, role, repo string, number int, refusal *issueLaneClaimRefusal) {
	extra := map[string]any{"role": role, "repo": repo, "number": number}
	if refusal.relay != nil {
		extra["reason"] = relayIssueHeldReason(*refusal.relay)
		writeClaimResult(w, "held", clankerLaneClaim{}, refusal.relay, extra)
		return
	}
	row := clankerWithheldRow(*refusal.withheld)
	extra["withheld_reason"] = row.Reason
	extra["withheld"] = row
	detail := row.Detail
	if detail == "" {
		detail = withheldReasonLabel(row.Reason)
	}
	extra["reason"] = "item is withheld from the " + role + " lane: " + detail
	writeClaimResult(w, "not_in_lane", clankerLaneClaim{}, nil, extra)
}

// relayIssueHeldReason is the sentence a `held` answer carries when the holder
// is a relay working the issue from task selection.
func relayIssueHeldReason(holder clankerLaneClaim) string {
	reason := "a relay is already working this issue from task selection: held by " + holder.Holder
	if !holder.ExpiresAt.IsZero() {
		reason += " until " + holder.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return reason
}

// markRelayIssueHolders names the relay working a listed issue, through the
// row's existing claimed_by / claim_expires_at fields, whichever way the row
// is listed: an item the snapshot still offers (the relay took it after the
// snapshot was built) and a row the ladder withheld as in flight. The lane
// listing and the claim must not disagree about who holds an issue. An item
// the ledger already names a live holder for is left as it is.
func (s *Server) markRelayIssueHolders(items []clankerRoleWorkItem, withheld []clankerRoleWorkWithheld) {
	if s == nil || s.contributeHub == nil || len(items)+len(withheld) == 0 {
		return
	}
	hub := s.contributeHub
	holders := hub.relayIssueHolders()
	if len(holders) == 0 {
		return
	}
	now := time.Now()
	for i := range items {
		if items[i].Source != clankerLaneSourceIssue {
			continue
		}
		if items[i].ClaimedBy != "" && items[i].ClaimExpiresAt.After(now) {
			continue
		}
		if rec, ok := holders[claims.Key(hub.canonicalRepoKey(items[i].Repo), items[i].Number)]; ok {
			items[i].ClaimedBy = rec.Holder
			items[i].ClaimExpiresAt = rec.ExpiresAt
		}
	}
	for i := range withheld {
		if withheld[i].Reason != withheldReasonInFlight || withheld[i].ClaimedBy != "" {
			continue
		}
		if rec, ok := holders[claims.Key(hub.canonicalRepoKey(withheld[i].Repo), withheld[i].Number)]; ok {
			withheld[i].ClaimedBy = rec.Holder
		}
	}
}

// LaneIssueHolder names the lane worker that holds a live fix claim on
// repo#number, for the claim paths outside this package (the agent claim
// gate).
func (s *Server) LaneIssueHolder(repo string, number int) (string, bool) {
	if s == nil || number <= 0 {
		return "", false
	}
	claim, held := laneFixClaimOn(s.clankerLaneClaims().liveFixClaims(), repo, number)
	if !held {
		return "", false
	}
	return laneIssueHoldName(claim), true
}

// filterCloseIncapableRoleWork compacts items in place and appends withheld rows.
func filterCloseIncapableRoleWork(h *ContributeWSHub, username string, items []clankerRoleWorkItem, withheld []clankerRoleWorkWithheld) ([]clankerRoleWorkItem, []clankerRoleWorkWithheld) {
	if username == "" {
		return items, withheld
	}
	kept := items[:0]
	for _, item := range items {
		if !h.closeCapabilityRequired(item.priorityLabels, item.OwnerDirection,
			h.standingDirectionAt(item.Repo, item.Number)) {
			kept = append(kept, item)
			continue
		}
		allowed := false
		if h != nil {
			allowed, _ = h.contributorCanCloseIssue(h.standalonePermissionCtx(), item.Repo, username)
		}
		if !allowed {
			w := AdmissionWithheldItem{
				Repo: item.Repo, Number: item.Number, Title: item.Title, URL: item.URL,
				Reason: withheldReasonClosePermission, Detail: withheldReasonLabel(withheldReasonClosePermission),
			}
			withheld = append(withheld, clankerWithheldRow(w))
			continue
		}
		kept = append(kept, item)
	}
	return kept, withheld
}

func closeCapableRoleWorkPage(s *Server, username string, snap *clankerLaneSnapshot, role string, limit int) ([]clankerRoleWorkItem, []clankerRoleWorkWithheld) {
	items, withheld := s.issueLanePage(snap, role, limit)
	return filterCloseIncapableRoleWork(s.contributeHub, username, items, withheld)
}

func closeCapableRoleWorkTotal(h *ContributeWSHub, username string, snap *clankerLaneSnapshot) int {
	items, _ := filterCloseIncapableRoleWork(h, username, append([]clankerRoleWorkItem(nil), snap.items...), nil)
	return len(items)
}
