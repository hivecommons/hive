package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/agentaudit"
	"github.com/hivecommons/hive/pkg/celtrigger"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/hooks"
	"github.com/hivecommons/hive/pkg/mention"
	"github.com/hivecommons/hive/pkg/timeline"
	"github.com/hivecommons/hive/pkg/worksource"
)

// taskLease is the server-authoritative record of a task the hub issued to a
// contributor identity (hivecommons/hive C4). It binds the assignment to the
// {profile, task, repo, generation} tuple and an expiry so a reconnecting relay's
// task_progress can only RE-ADOPT a task the hub actually assigned to it, under the
// exact generation it was assigned, and only until the lease expires. It is minted
// by recordLease at assignment and cleared by revokeLease on every release path; a
// resume that does not match an unexpired lease here is rejected outright.
//
// The registry holds one lease PER TASK, keyed by leaseKey(identity, taskID)
// (hivecommons/hive#7774). It was keyed by identity alone when it was written, on
// the premise that an identity holds one task at a time — but the concurrency
// gate in selectTask lets an identity hold max_concurrent tasks across its live
// connections (2 for contributor, 5 for trusted/merger), so a second assignment
// silently evicted the first task's lease. A flap on the connection working the
// first task then found only the second's lease, the resume was rejected, and a
// healthy agent was revoked mid-turn and its issue requeued as failed. Every
// task the hub has issued and not released is now independently re-adoptable.
type taskLease struct {
	identity string
	taskID   string
	repo     string
	forge    string
	number   int
	// key is the canonical, source-aware work-item identity (worksource.Ref.Key —
	// the same spelling WSTaskAssign.identityKey produces). It is carried so the
	// double-assignment guard in selectTask can tell which ITEM a lease holds
	// without re-deriving it from repo/number, which is wrong for external work:
	// Linear and Jira items deliberately carry Number == 0 and put their identity
	// in Key (#4245), so every zero-numbered item in a repo would collide as
	// "repo#0" (#5120).
	key             string
	title           string
	tier            string
	stage           string
	gen             uint64
	triageVerdict   string
	triageRationale string
	workItem        worksource.WorkItemContext
	// restored marks a lease loadLeases read from disk at startup rather than one
	// recordLease minted in this process (#5681). It is deliberately NOT persisted:
	// it means "issued by the PREVIOUS process, whose holder has not reconnected
	// here yet", which is only ever true for the current boot. It used to gate the
	// double-assignment guard's hold on the item to a post-restart grace window;
	// since #7773 every unexpired lease is a hold (leasedIssueKeys), so this is
	// diagnostic — it says where a lease came from, not what it does.
	restored bool
	// assignedAt is when the hub issued this task to its holder — the
	// `now` recordLease was given, which selectTask and the standby
	// dispatcher pass as the assignment's own timestamp. It is the run
	// log's duration anchor for a task adopted on the resume path: the new
	// connection has no assignment of its own, and without this the
	// finished run's duration_s was simply dropped (see runStartedAt on
	// ContributorConnection). Persisted, so the anchor survives a restart;
	// zero for a lease written before it was recorded, or one minted
	// outside recordLease, which means "start unknown".
	assignedAt    time.Time
	expiresAt     time.Time
	mcpTokenID    string
	mcpTokenHash  string
	mcpTokenStage string
	// issuedAt is when the hub first issued this task to the identity. Kept
	// across re-records of the same task and persisted, so a resume after a
	// reconnect or hub restart still knows when the task began: a completion
	// PR created before it, and naming no issue, is not the task's work
	// (contribute_pr_relevance.go, #19985).
	issuedAt time.Time
	// pausedAt is when the relay first paused this task (task_pause_v1,
	// hivecommons/hive#24537). It lives on the lease, and is persisted, so a
	// reconnect or a hub restart cannot restart the hive's maximum hold;
	// task_resumed clears it. Zero when the task is not paused.
	pausedAt time.Time
	// claimedBy / claimExpiresAt / claimPosted record the issue claim the hub
	// asserted for this task (hivecommons/hive#8380): who, until when, and
	// whether the claim comment reached the forge or lives on this lease only
	// (a tier below the comment rung). Zero when claims are off.
	claimedBy      string
	claimExpiresAt time.Time
	claimPosted    bool
	// disconnectTurnAt is when this lease's disconnect release booked a
	// vanished-worker turn on its issue (contribute_flap.go). A resume of
	// this lease returns that turn (workflow_simple.go), so one relay that
	// drops, resumes and drops again is one turn, not two (the review of
	// hivecommons/hive#27027). Deliberately NOT persisted, like `restored`:
	// a hub restart between the drop and the resume loses the return, and
	// the next drop books again — the pre-fix behaviour, rare and harmless.
	disconnectTurnAt time.Time
	// stageRetries counts the retry generations retryLeaseStage has minted
	// for the CURRENT stage; an advance or reset starts the stage over at
	// zero. stageEscalatedAt, when set, is when the current generation spent
	// the last of runs.max_stage_retries: the hub executor will not relaunch
	// it, /api/runs shows it waiting on a human since then, and it waits for a
	// person to reset the stage or abandon the run. Both are persisted so a
	// restart neither refunds the budget nor relaunches an escalated stage
	// (#9143).
	stageRetries     int
	stageEscalatedAt time.Time
	// bundleKeys are the bundled children a bundle claim covers
	// (hivecommons/hive#22408): one lease on the root holds the whole family,
	// so leasedIssueKeys withholds each child exactly as it withholds key.
	// Persisted, so the hold survives a restart with the lease.
	bundleKeys []string
	// finishPR is the draft pull request the task was told to finish, 0 for
	// fresh work (WSTaskAssign.FinishPR). Persisted for the same reason.
	finishPR int
}

// leaseTTL is how long a hub-issued task lease remains re-adoptable after the last
// time the relay proved it was still working (hivecommons/hive C4). It is aligned
// with wsTaskTimeout (the wedged-task backstop) and, since #4260, is measured from
// the SAME event: recordLease stamps it at assignment and renewLease re-stamps it on
// every accepted task_progress, exactly where reclaimExpiredLeases re-stamps
// lastLeaseRenew. The two clocks therefore expire together, which is what makes the
// intended invariant true — a task past its re-adoption window is also one the
// wedged-task backstop has reclaimed, and a task the backstop considers alive is
// still re-adoptable.
//
// #4260: before that renewal existed, expiresAt was stamped once at assignment and
// never moved, so the alignment was only nominal. A perfectly healthy task that had
// been reporting progress for longer than leaseTTL was NEVER reclaimed (correctly —
// it was alive) yet its lease had silently expired, so the first socket drop after
// that point could not be resumed: lookupLease rejected the reconnecting relay,
// the hub sent task_revoke, and the same issue was re-assigned as a new task,
// typing a fresh prompt into a pane whose CLI was still mid-turn.
//
// A resume presented after this window is treated as a stale/forged claim and
// rejected; the relay simply asks for fresh work via "ready".
const leaseTTL = wsTaskTimeout

const (
	StageSpec      = "spec"
	StagePlan      = "plan"
	StageImplement = "implement"
)

var orderedLeaseStages = []string{StageSpec, StagePlan, StageImplement}

// leaseStageMutation selects which stage move mutateLeaseStage performs. The
// three moves share one locked read-validate-persist-audit-emit path and differ
// only in which target stages they accept.
type leaseStageMutation int

const (
	// leaseStageAdvance moves to exactly the next stage in orderedLeaseStages.
	leaseStageAdvance leaseStageMutation = iota
	// leaseStageRetry keeps the current stage and only re-mints the generation.
	leaseStageRetry
	// leaseStageReset moves to a strictly EARLIER stage (#8350). Owner-only:
	// it is reachable solely through handleRunReset and the reason it records
	// is the operator's, never a contributor's.
	leaseStageReset
)

// Sentinel lease errors let the owner-facing route (handleRunReset) map a
// refused move to the right status without parsing message text. They wrap
// the task-specific detail with %w so errors.Is still matches.
var (
	errLeaseNotFound     = errors.New("lease not found")
	errLeaseExpired      = errors.New("lease expired")
	errLeaseStageInvalid = errors.New("invalid lease stage transition")
	errLeaseResetReason  = errors.New("lease stage reset requires a reason")
	errLeaseGenStale     = errors.New("lease generation is stale")
)

func validStage(s string) bool {
	return leaseStageIndex(s) >= 0
}

// leaseStageIndex is a stage's position in orderedLeaseStages, or -1 when the
// name is not a stage. Ordering is what makes "earlier" and "next" checkable.
func leaseStageIndex(s string) int {
	for i, stage := range orderedLeaseStages {
		if s == stage {
			return i
		}
	}
	return -1
}

func nextLeaseStage(from string) string {
	for i, stage := range orderedLeaseStages {
		if stage == from && i+1 < len(orderedLeaseStages) {
			return orderedLeaseStages[i+1]
		}
	}
	return ""
}

// leaseKey is the registry key for one task held by one identity (#7774). The
// separator is a control character neither half can contain: identities are
// ContributorID or ContributorID#session (sanitized labels), task ids are
// hub-minted. Both halves are also stored on the lease itself, so nothing ever
// has to parse a key back apart.
func leaseKey(identity, taskID string) string {
	return identity + "\x1f" + taskID
}

// runKey is the canonical work-item identity a lease holds: the source-aware
// key when the assignment carried one, else the repo#number spelling. It is the
// key the runs API exposes and the one handleRunReset resolves back to a lease.
func (l *taskLease) runKey() string {
	if l.key != "" {
		return l.key
	}
	return worksource.Ref{Repo: l.repo, Number: l.number}.Key()
}

// leaseForLocked returns the lease this identity holds for taskID, or nil. It is
// the one place the composite key is looked up, so callers — and tests — never
// spell it themselves. The caller must hold leaseMu.
func (h *ContributeWSHub) leaseForLocked(identity, taskID string) *taskLease {
	if h.leases == nil {
		return nil
	}
	return h.leases[leaseKey(identity, taskID)]
}

// recordLease registers (or replaces) the server-authoritative lease for one
// task issued to an identity (hivecommons/hive C4). It stores the
// exact {task, repo, generation, tier} the hub issued plus an expiry, so a later
// reconnect can be validated against what the server actually handed out — never
// reconstructed from client-supplied fields. Called from selectTask under the new
// assignment's generation.
func (h *ContributeWSHub) recordLease(identity, taskID, repo string, number int, tier string, gen uint64, now time.Time) error {
	return h.recordLeaseForKey(identity, taskID, repo, number, "", tier, gen, now)
}

// recordLeaseForKey is recordLease plus the assignment's canonical work-item key.
// selectTask calls this form with chosen.ref.Key() so an EXTERNAL item's lease
// carries its real identity; an empty key falls back to the repo#number spelling,
// which is exact for GitHub work and is what the plain recordLease form records.
//
// A new lease never touches the identity's OTHER leases (#7774): an identity
// holding task X on one connection and being assigned task Y on another keeps
// both, and each stays re-adoptable on its own. Re-recording the SAME task
// replaces that task's lease, as before.
//
// A lease that did not reach disk is NOT a lease (#8287). The registry file is
// what the next process boots from, so a grant that lives only in memory
// vanishes on restart and the contributor resumes against a hub with no record
// of it. When the persist fails the new entry is withdrawn again — the task's
// previous lease, if any, is put back — and the error is returned so the caller
// refuses the grant instead of reporting success for a record that does not
// exist. In-memory and on-disk state therefore never disagree about a grant.
func (h *ContributeWSHub) recordLeaseForKey(identity, taskID, repo string, number int, key, tier string, gen uint64, now time.Time) error {
	return h.recordLeaseForKeyStage(identity, taskID, repo, number, key, tier, "", gen, now)
}

func (h *ContributeWSHub) recordLeaseForKeyStage(identity, taskID, repo string, number int, key, tier, stage string, gen uint64, now time.Time, forge ...string) error {
	if identity == "" || taskID == "" {
		return nil
	}
	if stage != "" && !validStage(stage) {
		return fmt.Errorf("invalid lease stage %q", stage)
	}
	if key == "" {
		key = worksource.Ref{Repo: repo, Number: number}.Key()
	}
	h.leaseMu.Lock()
	defer h.leaseMu.Unlock()
	if h.leases == nil {
		h.leases = make(map[string]*taskLease)
	}
	k := leaseKey(identity, taskID)
	prev := h.leases[k]
	triageVerdict, triageRationale := "", ""
	var workItem worksource.WorkItemContext
	// The stage budget spent so far travels with the stage: a taker adopting a
	// placeholder must not refund the generations it already spent (#9143).
	stageRetries := 0
	removedAdmissions := map[string]*taskLease{}
	if stage != "" {
		runKey := runKeyOfLease(key, repo)
		if h.retiredRuns[runKey] == runRetiredAbandoned {
			return fmt.Errorf("run %s was abandoned", runKey)
		}
		for admissionKey, l := range h.leases {
			if l != nil && l.identity != identity && runKeyOfLease(leaseWorkKey(l), l.repo) == runKey && l.stage == stage && h.isStagePlaceholderIdentity(l.identity) {
				triageVerdict, triageRationale = l.triageVerdict, l.triageRationale
				workItem = l.workItem
				if l.stageRetries > stageRetries {
					stageRetries = l.stageRetries
				}
				copyLease := *l
				removedAdmissions[admissionKey] = &copyLease
				delete(h.leases, admissionKey)
			}
		}
	}
	forgeName := ""
	if len(forge) > 0 {
		forgeName = forge[0]
	}
	h.leases[k] = &taskLease{
		identity:        identity,
		taskID:          taskID,
		repo:            repo,
		forge:           forgeName,
		number:          number,
		key:             key,
		tier:            tier,
		stage:           stage,
		gen:             gen,
		triageVerdict:   triageVerdict,
		triageRationale: triageRationale,
		workItem:        workItem.Normalized(),
		assignedAt:      now,
		expiresAt:       now.Add(leaseTTL),
		stageRetries:    stageRetries,
		issuedAt:        now,
	}
	if prev != nil && !prev.issuedAt.IsZero() && prev.taskID == taskID {
		h.leases[k].issuedAt = prev.issuedAt
	}
	// A re-record of the same task keeps its pause clock (#24537).
	if prev != nil && prev.taskID == taskID {
		h.leases[k].pausedAt = prev.pausedAt
	}
	// #5681: a lease the hub issued must outlive the process that issued it.
	if h.server != nil {
		if err := h.server.integrationLease(key, repo, identity, gen, now.Add(leaseTTL), now, false); err != nil {
			if prev != nil {
				h.leases[k] = prev
			} else {
				delete(h.leases, k)
			}
			for admissionKey, l := range removedAdmissions {
				h.leases[admissionKey] = l
			}
			return err
		}
	}
	if err := h.saveLeasesLocked(); err != nil {
		if h.server != nil {
			h.server.integrationRelease(key, "contributor/"+identity, gen, "authoritative lease persistence failed")
		}
		if prev != nil {
			h.leases[k] = prev
		} else {
			delete(h.leases, k)
		}
		for admissionKey, l := range removedAdmissions {
			h.leases[admissionKey] = l
		}
		return fmt.Errorf("persisting lease for %s: %w", taskID, err)
	}
	return nil
}

func (h *ContributeWSHub) advanceLeaseStage(identity, taskID, to string, now time.Time) (taskLease, error) {
	return h.advanceLeaseStageAt(identity, taskID, to, now, time.Time{})
}

func (h *ContributeWSHub) advanceLeaseStageAt(identity, taskID, to string, now, transitionAt time.Time) (taskLease, error) {
	return h.mutateLeaseStage(identity, taskID, to, leaseStageAdvance, "", 0, now, transitionAt)
}

// advanceLeaseStageFromGen advances only while the lease still holds
// generation gen, so an approval of the generation a reviewer saw can never
// release a newer one minted in the meantime.
func (h *ContributeWSHub) advanceLeaseStageFromGen(identity, taskID, to string, gen uint64, now, transitionAt time.Time) (taskLease, error) {
	return h.mutateLeaseStage(identity, taskID, to, leaseStageAdvance, "", gen, now, transitionAt)
}

// retryLeaseStage mints the next generation of the lease's current stage. gen
// is the generation the caller is retrying: a lease that has already moved to
// another generation (advanced, reset, or retried by someone else) is refused
// with errLeaseStageInvalid rather than re-minted a second time.
func (h *ContributeWSHub) retryLeaseStage(identity, taskID string, gen uint64, now time.Time) (taskLease, error) {
	return h.mutateLeaseStage(identity, taskID, "", leaseStageRetry, "", gen, now, time.Time{})
}

// stageSettlement is what settleStageGeneration did with a spent generation.
type stageSettlement int

const (
	// stageSettleNone: the lease had already moved past the generation, or
	// that generation was already escalated; nothing changed.
	stageSettleNone stageSettlement = iota
	// stageSettleRetried: a retry generation of the same stage was minted.
	stageSettleRetried
	// stageSettleEscalated: the budget is spent; the generation is marked
	// escalated and stays leased so a person can act on it.
	stageSettleEscalated
)

// settleStageGeneration applies runs.max_stage_retries to generation gen of
// the lease, which ended without a final document (#9143). budget counts
// generations including the first: while fewer than budget generations of
// the stage have been spent a retry generation is minted; the generation that
// spends the last of the budget is marked escalated instead, so no generation
// past the budget is ever minted. attempts is the number of generations spent,
// gen included. The lease is never dropped: an escalated run stays in
// /api/runs, kept alive by keepPendingStageLeasesAlive, until it is reset or
// abandoned.
func (h *ContributeWSHub) settleStageGeneration(identity, taskID string, gen uint64, budget int, now time.Time) (outcome stageSettlement, lease taskLease, attempts int, err error) {
	h.leaseMu.Lock()
	l := h.leaseForLocked(identity, taskID)
	if l == nil {
		h.leaseMu.Unlock()
		return stageSettleNone, taskLease{}, 0, fmt.Errorf("%w for %s", errLeaseNotFound, taskID)
	}
	attempts = l.stageRetries + 1
	if l.gen != gen || !l.stageEscalatedAt.IsZero() {
		out := *l
		h.leaseMu.Unlock()
		return stageSettleNone, out, attempts, nil
	}
	if attempts < budget {
		h.leaseMu.Unlock()
		// retryLeaseStage re-checks gen under the lock, so a move made in
		// between is refused rather than retried twice.
		lease, err = h.retryLeaseStage(identity, taskID, gen, now)
		if err != nil {
			return stageSettleNone, taskLease{}, attempts, err
		}
		return stageSettleRetried, lease, attempts, nil
	}
	prevExpires := l.expiresAt
	l.stageEscalatedAt = now
	// The escalated lease is the parked run's only record; give it a fresh
	// window so a generation settled after a stall is not already expired
	// (saveLeasesLocked skips it, pruneExpiredLeases drops it). From here
	// keepPendingStageLeasesAlive keeps it.
	if exp := now.Add(leaseTTL); l.expiresAt.Before(exp) {
		l.expiresAt = exp
	}
	if err := h.saveLeasesLocked(); err != nil {
		l.stageEscalatedAt, l.expiresAt = time.Time{}, prevExpires
		h.leaseMu.Unlock()
		return stageSettleNone, taskLease{}, attempts, fmt.Errorf("persisting stage escalation for %s: %w", taskID, err)
	}
	out := *l
	h.leaseMu.Unlock()
	return stageSettleEscalated, out, attempts, nil
}

// stageLeaseEscalated reports whether the lease's current generation has
// exhausted its stage budget and waits for a person.
func (h *ContributeWSHub) stageLeaseEscalated(identity, taskID string) bool {
	if h == nil {
		return false
	}
	h.leaseMu.Lock()
	defer h.leaseMu.Unlock()
	l := h.leaseForLocked(identity, taskID)
	return l != nil && !l.stageEscalatedAt.IsZero()
}

// resetLeaseStage moves a run's lease BACK to an earlier stage (#8350): for
// example implement back to plan when the plan was rejected. It is the one
// sanctioned backwards move; advanceLeaseStage refuses both skipping and going
// back, and retryLeaseStage only re-mints the current stage.
//
// It is OWNER-ONLY by construction: nothing a contributor relay sends reaches
// it. The caller (handleRunReset) has already passed requireOwnerRole, and the
// reason is required so the record of WHY the run stepped back travels with
// the transition into the agent audit sink, the lifecycle timeline, and the
// hook payload, where the runs API surfaces it as stage history.
//
// Like every stage move it mints a new generation via the shared generator, so
// the relay that held the run under the previous generation can no longer
// resume it (lookupLease matches on the exact generation), renews the lease
// window from now, and persists before anything observes the change: a save
// failure rolls the in-memory record back and surfaces the error, so the
// registry on disk and in memory never disagree about which stage a run is in.
// `to` must be an earlier stage, or the current stage when escalated. An owner
// can restart an exhausted stage with a fresh budget; ordinary retries cannot.
func (h *ContributeWSHub) resetLeaseStage(identity, taskID, to, reason string, now time.Time) (taskLease, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return taskLease{}, errLeaseResetReason
	}
	return h.mutateLeaseStage(identity, taskID, to, leaseStageReset, reason, 0, now, time.Time{})
}

// mutateLeaseStage is the one locked read-validate-persist-audit-emit path for
// stage moves. expectGen, when non-zero, makes the move a compare-and-swap on
// the lease generation: a caller acting on a snapshot never moves a lease
// someone else has already moved.
func (h *ContributeWSHub) mutateLeaseStage(identity, taskID, to string, mode leaseStageMutation, reason string, expectGen uint64, now, transitionAt time.Time) (taskLease, error) {
	if identity == "" || taskID == "" {
		return taskLease{}, fmt.Errorf("identity and taskID are required")
	}
	var out taskLease
	var auditAction, from string

	h.leaseMu.Lock()
	l := h.leaseForLocked(identity, taskID)
	if l == nil {
		h.leaseMu.Unlock()
		return taskLease{}, fmt.Errorf("%w for %s", errLeaseNotFound, taskID)
	}
	// An ADVANCE or RESET needs a live lease: a stage can only complete, or be
	// stepped back by an owner, while someone holds it. A RETRY is the reclaim
	// path (#8303): it exists precisely because the generation lapsed without
	// reaching final, so an expired lease is its expected input and gets a
	// fresh window under its new generation.
	if l.expiresAt.IsZero() || (mode != leaseStageRetry && now.After(l.expiresAt)) {
		h.leaseMu.Unlock()
		return taskLease{}, fmt.Errorf("%w for %s", errLeaseExpired, taskID)
	}
	if l.stage == "" {
		h.leaseMu.Unlock()
		return taskLease{}, fmt.Errorf("%w: lease for %s has no stage", errLeaseStageInvalid, taskID)
	}
	if expectGen != 0 && l.gen != expectGen {
		h.leaseMu.Unlock()
		return taskLease{}, fmt.Errorf("%w: %w for %s: have gen %d, want %d", errLeaseStageInvalid, errLeaseGenStale, taskID, l.gen, expectGen)
	}
	switch mode {
	case leaseStageRetry:
		to = l.stage
		auditAction = agentaudit.AuditLeaseStageRetried
	case leaseStageAdvance:
		if !validStage(to) {
			h.leaseMu.Unlock()
			return taskLease{}, fmt.Errorf("%w: unknown stage %q", errLeaseStageInvalid, to)
		}
		if want := nextLeaseStage(l.stage); to != want {
			h.leaseMu.Unlock()
			return taskLease{}, fmt.Errorf("%w: advance from %q to %q", errLeaseStageInvalid, l.stage, to)
		}
		auditAction = agentaudit.AuditLeaseStageAdvanced
	case leaseStageReset:
		if !validStage(to) {
			h.leaseMu.Unlock()
			return taskLease{}, fmt.Errorf("%w: unknown stage %q", errLeaseStageInvalid, to)
		}
		if leaseStageIndex(to) > leaseStageIndex(l.stage) || (to == l.stage && l.stageEscalatedAt.IsZero()) {
			h.leaseMu.Unlock()
			return taskLease{}, fmt.Errorf("%w: reset from %q to %q is not a move to an earlier stage", errLeaseStageInvalid, l.stage, to)
		}
		auditAction = agentaudit.AuditLeaseStageReset
	default:
		h.leaseMu.Unlock()
		return taskLease{}, fmt.Errorf("unknown lease stage mutation %d", mode)
	}

	prevStage, prevGen, prevExpires := l.stage, l.gen, l.expiresAt
	prevRetries, prevEscalatedAt := l.stageRetries, l.stageEscalatedAt
	from = prevStage
	l.stage = to
	l.gen = prevGen + 1
	h.advanceTaskGenAtLeast(l.gen)
	l.expiresAt = now.Add(leaseTTL)
	// A retry spends one generation of the current stage's budget; any other
	// move starts a stage afresh. Either way the new generation is not
	// escalated.
	if mode == leaseStageRetry {
		l.stageRetries++
	} else {
		l.stageRetries = 0
	}
	l.stageEscalatedAt = time.Time{}
	if err := h.saveLeasesLocked(); err != nil {
		l.stage, l.gen, l.expiresAt = prevStage, prevGen, prevExpires
		l.stageRetries, l.stageEscalatedAt = prevRetries, prevEscalatedAt
		h.leaseMu.Unlock()
		return taskLease{}, fmt.Errorf("persisting lease stage for %s: %w", taskID, err)
	}
	out = *l
	h.leaseMu.Unlock()

	h.recordLeaseStageAudit(auditAction, taskID, from, to, reason, out)
	h.emitLeaseStageTransitionAt(from, to, reason, mode == leaseStageReset, out, transitionAt)
	return out, nil
}

// recordLeaseStageAudit books a stage move on the agent audit sink. reason is
// only set for a reset; agentaudit.Fields drops empty strings, so advance and retry
// entries omit reason while still carrying the canonical run key.
func (h *ContributeWSHub) recordLeaseStageAudit(action, taskID, from, to, reason string, lease taskLease) {
	if h == nil || h.server == nil {
		return
	}
	leaseKey := leaseWorkKey(&lease)
	runKey := h.server.canonicalRunKey(lease.repo, lease.number, runKeyOfLease(leaseKey, lease.repo), leaseKey)
	h.server.AgentAuditSink().Record("system", action, taskID,
		agentaudit.Fields("run", runKey, "lease_key", leaseKey, "stage_from", from, "stage_to", to, "reason", reason, "gen", lease.gen))
}

// emitLeaseStageTransition records a persisted stage move on the lifecycle
// timeline and fires the stage_completed hook/CEL transition. A reset (#8350)
// rides the same transition rather than a new catalog entry: it carries
// `reason` and `attrs.reset = "true"` so a hook's `when:` can tell a step
// back from a hand-off (`t.attrs.reset == "true"`), and the runs API reads
// the reason back out of the timeline event as stage history.
func (h *ContributeWSHub) emitLeaseStageTransitionAt(from, to, reason string, reset bool, l taskLease, at time.Time) {
	if h == nil || h.server == nil {
		return
	}
	attrs := map[string]string{
		"stage_from": from,
		"stage_to":   to,
		"gen":        strconv.FormatUint(l.gen, 10),
	}
	if l.key != "" {
		attrs["issue_ref"] = l.key
	}
	if wi := l.workItem.Normalized(); wi.Repo != "" || wi.ExternalID != "" || wi.URL != "" {
		attrs["work_item_source"] = wi.SourceType
		attrs["work_item_external_id"] = wi.ExternalID
		attrs["work_item_url"] = wi.URL
	}
	attrs["waiting_on"] = "agent"
	if title := h.leaseTaskTitle(l); title != "" {
		// Scrubbed at the source so the timeline never retains a raw title
		// (#8349); the snapshot scrubs again before publishing.
		attrs["title"] = scrubRunTitle(title)
	}
	if reason != "" {
		attrs["reason"] = reason
	}
	if reset {
		attrs["reset"] = "true"
	}
	// A retry re-mints the same stage (from == to); mark it so consumers can
	// tell it from a real advance.
	retry := !reset && from == to
	if retry {
		attrs["retry"] = "true"
	}
	// Timeline stages merge attrs per (ref, kind), so a plain advance blanks
	// the reason/reset left by an earlier reset instead of inheriting them.
	timelineAttrs := make(map[string]string, len(attrs)+2)
	for k, v := range attrs {
		timelineAttrs[k] = v
	}
	if reason == "" {
		timelineAttrs["reason"] = ""
	}
	if !reset {
		timelineAttrs["reset"] = ""
	}
	if !retry {
		timelineAttrs["retry"] = ""
	}
	eventAt := int64(0)
	if !at.IsZero() {
		eventAt = at.UnixMilli()
	}
	h.server.LifecycleTimeline().Record(timeline.Event{
		IssueRef: l.runKey(),
		Kind:     timeline.KindStageCompleted,
		Agent:    l.identity,
		At:       eventAt,
		Attrs:    timelineAttrs,
	})
	payload := hooks.Payload{
		Transition: hooks.TransitionStageCompleted,
		Run:        l.taskID,
		StageFrom:  from,
		StageTo:    to,
		Gen:        l.gen,
		Repo:       l.repo,
		Agent:      l.identity,
		Reason:     reason,
		Attrs:      attrs,
	}
	if h.server.deps != nil {
		h.emitStageStatusComment(payload, l)
		if h.server.deps.HookFire != nil {
			h.server.deps.HookFire(context.Background(), payload)
		}
		if h.server.deps.CELTrigger != nil {
			h.server.deps.CELTrigger(context.Background(), celtrigger.NormalizedEvent{
				Kind:      celtrigger.KindStageCompleted,
				Repo:      l.repo,
				Number:    l.number,
				State:     "completed",
				Run:       l.taskID,
				StageFrom: from,
				StageTo:   to,
				Gen:       int64(l.gen),
			}, leaseStageTransitionSummary(from, to, reason, reset, l.taskID))
		}
	}
}

// leaseTaskTitle returns the assigned task title for the lease's live
// connection, or "" when the contributor is not connected.
func (h *ContributeWSHub) leaseTaskTitle(l taskLease) string {
	return h.currentTaskInfos()[leaseKey(l.identity, l.taskID)].title
}

func (h *ContributeWSHub) emitStageStatusComment(payload hooks.Payload, l taskLease) {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.MentionStore == nil {
		return
	}
	commenter := mention.StageCommenter{
		Store:  h.server.deps.MentionStore,
		GitHub: func() mention.GitHub { return h.server.deps.GHClient },
		Agents: h.server.actionsAgents,
		Audit: func(action, detail, agent string) {
			h.server.AuditLog("system", action, detail, agent)
		},
	}
	_ = commenter.Post(context.Background(), mention.StageTransition{
		Run:          payload.Run,
		Repo:         payload.Repo,
		IssueRef:     firstNonEmptyString(l.key, worksource.Ref{Repo: l.repo, Number: l.number}.Key()),
		Number:       l.number,
		Agent:        payload.Agent,
		From:         payload.StageFrom,
		To:           payload.StageTo,
		Gen:          payload.Gen,
		WaitingOn:    payload.Attrs["waiting_on"],
		DashboardURL: h.server.runDashboardURL(payload.Run),
	})
}

func (s *Server) runDashboardURL(run string) string {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return ""
	}
	base := strings.TrimRight(s.deps.Config.Dashboard.PublicURL, "/")
	if base == "" {
		return ""
	}
	return base + "/runs/" + url.PathEscape(strings.TrimSpace(run))
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func (h *ContributeWSHub) completeImplementStage(identity, taskID string, now time.Time) bool {
	if h == nil || identity == "" || taskID == "" {
		return false
	}
	if now.IsZero() {
		now = time.Now()
	}
	h.leaseMu.Lock()
	l := h.leaseForLocked(identity, taskID)
	if l == nil || l.stage != StageImplement || l.expiresAt.IsZero() || now.After(l.expiresAt) {
		h.leaseMu.Unlock()
		return false
	}
	completed := *l
	delete(h.leases, leaseKey(identity, taskID))
	if err := h.saveLeasesLocked(); err != nil {
		h.logger.Warn("[contribute-ws] completed implement lease revoked in memory but not persisted",
			"identity", identity, "task", taskID, "error", err)
	}
	h.leaseMu.Unlock()

	h.recordLeaseStageAudit(agentaudit.AuditLeaseStageAdvanced, taskID, StageImplement, "completed", "", completed)
	h.emitLeaseStageTransitionAt(StageImplement, "completed", "", false, completed, now)
	if err := removeRunStageWorktree(completed.identity, leaseWorkKey(&completed), completed.stage, completed.gen); err != nil {
		h.logger.Warn("[contribute-ws] completed run-stage worktree cleanup failed",
			"identity", completed.identity, "task", taskID, "error", err)
	}
	return true
}

// releaseImplementStageUnverified is the task_complete path for an implement
// lease whose reported PR did NOT verify (#10090): the lease is revoked so the
// relay cannot re-adopt it and the per-stage worktree is removed because nothing
// owns it any more, but no stage_completed event fires — the run stays open for
// a later generation to finish it properly. reason is the release reason the
// claim ledger posts (completionReleaseReason), so a normal PR-less completion
// is not recorded as a revocation (hivecommons/hive#22741).
func (h *ContributeWSHub) releaseImplementStageUnverified(identity, taskID, reason string) {
	if h == nil || identity == "" || taskID == "" {
		return
	}
	h.leaseMu.Lock()
	var released *taskLease
	if l := h.leaseForLocked(identity, taskID); l != nil {
		copied := *l
		released = &copied
	}
	h.leaseMu.Unlock()
	h.revokeLeaseWithReason(identity, taskID, reason)
	if released == nil || released.stage == "" {
		return
	}
	if err := removeRunStageWorktree(released.identity, leaseWorkKey(released), released.stage, released.gen); err != nil {
		h.logger.Warn("[contribute-ws] unverified run-stage worktree cleanup failed",
			"identity", identity, "task", taskID, "stage", released.stage, "error", err)
	}
}

func (h *ContributeWSHub) postCompletionPRComment(ctx context.Context, task *WSTaskAssign, item worksource.WorkItemContext, prURL string) {
	prURL = strings.TrimSpace(prURL)
	if h == nil || h.server == nil || task == nil || task.Stage != StageImplement || task.SourceType != worksource.SourceTypeRun || prURL == "" {
		return
	}
	runKey := runKeyOfLease(task.identityKey(), task.Repo)
	item = item.Normalized()
	if item.Repo == "" || item.ExternalID == "" && item.Number <= 0 {
		return
	}
	ref := item.Ref()
	commenter, err := h.server.workItemCommenter(item)
	if err != nil {
		h.logger.Warn("[contribute-ws] work item completion comment unavailable", "run", runKey, "error", err)
		return
	}
	body := "Hive completed the Spektacular implement stage.\n\nPull request: " + prURL
	if _, epic := h.server.findRunEpic(runKey); epic != nil {
		ctx = designWritebackContext(ctx, epic)
	}
	if err := commenter.AddComment(ctx, ref, body); err != nil {
		h.logger.Warn("[contribute-ws] work item completion comment failed", "run", runKey, "error", err)
	}
}

func (h *ContributeWSHub) completeWavefrontTask(task *WSTaskAssign, labels []string, startedAt time.Time) {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.WavefrontComplete == nil || task == nil {
		return
	}
	if task.Stage != StageImplement || task.SourceType != worksource.SourceTypeRun || strings.TrimSpace(task.ExternalID) == "" {
		return
	}
	revision, ok := wavefrontRevisionFromLabels(labels)
	if !ok {
		return
	}
	if err := h.server.deps.WavefrontComplete(context.Background(), task.identityKey(), task.ExternalID, revision, startedAt); err != nil {
		h.logger.Warn("[contribute-ws] wavefront completion failed",
			"task", task.TaskID, "key", task.identityKey(), "error", err)
	}
}

func wavefrontRevisionFromLabels(labels []string) (string, bool) {
	const prefix = "graph-rev/"
	for _, label := range labels {
		if rev, ok := strings.CutPrefix(label, prefix); ok && strings.TrimSpace(rev) != "" {
			return strings.TrimSpace(rev), true
		}
	}
	return "", false
}

// leaseStageTransitionSummary is the one-line CEL trigger description of a
// stage move; a reset names itself and carries the owner's reason.
func leaseStageTransitionSummary(from, to, reason string, reset bool, taskID string) string {
	if reset {
		return fmt.Sprintf("stage_reset %s→%s for %s: %s", from, to, taskID, reason)
	}
	return fmt.Sprintf("stage_completed %s→%s for %s", from, to, taskID)
}

// runLeaseHolder resolves a run key (taskLease.runKey) to a copy of the live,
// staged lease that holds it, so the owner-facing runs routes can address a run
// by the key the runs API exposes rather than by {identity, task}. Expired and
// unstaged leases are ignored, matching activeRunLeaseSnapshots; if more than
// one live lease names the same item the highest generation wins, because that
// is the one lookupLease would honor.
func (h *ContributeWSHub) runLeaseHolder(key string, now time.Time) (taskLease, bool) {
	if h == nil || key == "" {
		return taskLease{}, false
	}
	h.leaseMu.Lock()
	defer h.leaseMu.Unlock()
	var best *taskLease
	for _, l := range h.leases {
		if l == nil || l.stage == "" || l.expiresAt.IsZero() || now.After(l.expiresAt) {
			continue
		}
		leaseKey := leaseWorkKey(l)
		canonicalKey := ""
		if h.server != nil {
			canonicalKey = h.server.canonicalRunKey(l.repo, l.number, runKeyOfLease(leaseKey, l.repo), leaseKey)
		}
		if l.runKey() != key && leaseKey != key && canonicalKey != key {
			continue
		}
		if best == nil || l.gen > best.gen {
			best = l
		}
	}
	if best == nil {
		return taskLease{}, false
	}
	return *best, true
}

// renewLease extends an identity's server-issued lease window when the relay proves
// it is still working the task (kubestellar/hive#4260). It is the lease-registry half
// of the lastLeaseRenew stamp that reclaimExpiredLeases reads: both are driven by the
// same accepted task_progress, so "still alive" and "still re-adoptable" cannot drift
// apart and a long-running task does not lose the ability to survive a reconnect
// simply because it has been working for longer than leaseTTL.
//
// It grants NOTHING a caller did not already have. The lease is only touched when
// this identity holds one for this exact taskID, so a connection can neither renew
// another identity's lease nor extend a lease for a task it does not hold; a revoked
// lease is absent and stays absent. Only expiresAt moves — the {task, repo, number,
// tier, generation} tuple lookupLease matches on is never rewritten, so the C4
// exact-match contract and the #2568 generation fence are untouched.
//
// A persist failure is returned, not acted on (#8287): the extended window stays
// in memory regardless, because a failed renew persist must never revoke a live
// task — the relay is provably still working it. The caller logs; the next
// successful save (a later renew, any release) carries the window to disk.
func (h *ContributeWSHub) renewLease(identity, taskID string, now time.Time) error {
	if identity == "" || taskID == "" {
		return nil
	}
	h.leaseMu.Lock()
	var renewed *taskLease
	var saveErr error
	if l := h.leaseForLocked(identity, taskID); l != nil {
		// A paused lease (#24537) runs to its pause deadline; progress may
		// lengthen it, never cut it short.
		if exp := now.Add(leaseTTL); l.pausedAt.IsZero() || exp.After(l.expiresAt) {
			l.expiresAt = exp
		}
		copyLease := *l
		renewed = &copyLease
		// #5681: persist the EXTENDED window. Without this a restart would restore
		// the window as it stood at assignment, so a task that had been progressing
		// for longer than leaseTTL — the exact case #4260 fixed in memory — would
		// come back already expired and could not be resumed.
		if err := h.saveLeasesLocked(); err != nil {
			saveErr = fmt.Errorf("persisting renewed lease for %s: %w", taskID, err)
		}
	}
	h.leaseMu.Unlock()
	if renewed != nil && h.server != nil {
		if err := h.server.integrationLease(renewed.key, renewed.repo, identity, renewed.gen, renewed.expiresAt, now, true); err != nil {
			h.logger.Warn("integration reservation renewal failed; existing lease retained", "task", taskID, "error", err)
		}
	}
	// #8380: the worker claim travels with the lease — renew it too, outside
	// leaseMu, so a task that outlives the 15m claim TTL stays visibly held.
	if renewed != nil && renewed.number > 0 {
		h.renewClaimForLease(identity, renewed.repo, renewed.number)
	}
	return saveErr
}

// revokeLeaseForKey revokes whichever lease the identity holds on the given
// item key, if any — the takeover path for a relay whose socket is down and
// therefore has no connection to yank (#8380). Returns whether one was found.
func (h *ContributeWSHub) revokeLeaseForKey(identity, key string) bool {
	return h.revokeLeaseForKeyWithReason(identity, key, leaseRevokedReason)
}

// revokeLeaseForKeyWithReason is revokeLeaseForKey with the release reason the
// claim ledger and integration store record. The rework call (claims_rework.go)
// uses it so an expired call's task ends under the same reason as its claim.
func (h *ContributeWSHub) revokeLeaseForKeyWithReason(identity, key, reason string) bool {
	if identity == "" || key == "" {
		return false
	}
	h.leaseMu.Lock()
	taskID := ""
	for _, l := range h.leases {
		if l != nil && l.identity == identity && leaseClaimKey(l) == key {
			taskID = l.taskID
			break
		}
	}
	h.leaseMu.Unlock()
	if taskID == "" {
		return false
	}
	h.revokeLeaseWithReason(identity, taskID, reason)
	return true
}

// revokeLease removes the server-authoritative lease for one task an identity holds,
// on any release path (hivecommons/hive C4): disconnect, ready-abandon,
// task_complete, task_failed, operator requeue, and lease-TTL expiry. Once revoked,
// a reconnecting relay's task_progress for that task no longer matches any lease and
// cannot re-adopt it — closing the window in which a released task could be
// resurrected from client fields. Only that task's entry goes; the identity's other
// leases are untouched (#7774). An empty taskID revokes every lease the identity
// holds — no production path passes one today, but the meaning is kept explicit.
// The claim ledger records the release as leaseRevokedReason; task_complete
// passes its own reason through revokeLeaseWithReason.
func (h *ContributeWSHub) revokeLease(identity, taskID string) {
	h.revokeLeaseWithReason(identity, taskID, leaseRevokedReason)
}

// leaseRevokedReason is the release reason for a lease the hub withdrew: the
// TTL backstop, a refused resume, a failure, a disconnect or an operator
// requeue.
const leaseRevokedReason = "lease revoked"

// completionReleaseReason is the release reason for a lease that ended because
// the relay reported task_complete without a PR that kept the claim
// (hivecommons/hive#22741). verdict is the normalized completion verdict; a bare
// return to idle has no verdict worth naming.
func completionReleaseReason(verdict string) string {
	verdict = strings.TrimSpace(verdict)
	if verdict == "" || verdict == completionVerdictIdle {
		return "task completed without a PR"
	}
	return "task completed: " + verdict
}

// completionKeepsClaim reports whether a completion reason must leave the claim
// standing instead of releasing it. A no_work_needed verdict is the relay's
// GUESS that nothing remains; releasing on it dropped a live claim four
// minutes into the work (hivecommons/hive#24200, reason=
// task_completed:_no_work_needed), so the claim now runs to an explicit
// /unclaim, the issue closing, or its TTL (hivecommons/hive#24247).
func completionKeepsClaim(reason string) bool {
	return strings.TrimSpace(reason) == completionReleaseReason(completionVerdictNoWorkNeeded)
}

// revokeLeaseWithReason is revokeLease with the release reason the integration
// store and the claim ledger record. An empty reason means leaseRevokedReason.
func (h *ContributeWSHub) revokeLeaseWithReason(identity, taskID, reason string) {
	if strings.TrimSpace(reason) == "" {
		reason = leaseRevokedReason
	}
	if identity == "" {
		return
	}
	h.leaseMu.Lock()
	revoked := false
	// #8380: remember which items went so their worker claims go with them.
	var releasedKeys []string
	var releasedLeases []taskLease
	if taskID != "" {
		if l, ok := h.leases[leaseKey(identity, taskID)]; ok {
			if l != nil {
				releasedKeys = append(releasedKeys, leaseClaimKey(l))
				releasedLeases = append(releasedLeases, *l)
			}
			delete(h.leases, leaseKey(identity, taskID))
			revoked = true
		}
	} else {
		for k, l := range h.leases {
			if l != nil && l.identity == identity {
				releasedKeys = append(releasedKeys, leaseClaimKey(l))
				releasedLeases = append(releasedLeases, *l)
				delete(h.leases, k)
				revoked = true
			}
		}
	}
	if revoked {
		// #5681: a revoke that did not reach disk would be undone by the next
		// restart, resurrecting a released task. Persist it with the same urgency
		// as the in-memory delete. A persist failure is logged and the revoke
		// stands (#8287): revocation must never be blocked by disk state, because
		// leaving a stale grant live is the worse outcome — the in-memory delete
		// is what fences a released task right now, and the next successful
		// save carries it to disk.
		if err := h.saveLeasesLocked(); err != nil {
			h.logger.Warn("[contribute-ws] lease revoked in memory but not persisted",
				"identity", identity, "task", taskID, "error", err)
		}
	}
	h.leaseMu.Unlock()
	for _, l := range releasedLeases {
		if h.server != nil {
			h.server.integrationRelease(leaseClaimKey(&l), "contributor/"+identity, l.gen, reason)
		}
	}
	for _, key := range releasedKeys {
		h.releaseClaimForLease(identity, key, reason)
	}
}

// leaseClaimKey is the ledger key for the item a lease holds: the canonical
// worksource key when recorded (#5681), else the legacy repo#number spelling.
func leaseClaimKey(l *taskLease) string {
	if l.key != "" {
		return l.key
	}
	return fmt.Sprintf("%s#%d", l.repo, l.number)
}

// lookupLease returns the active, unexpired server-issued lease for an identity that
// EXACTLY matches the resume claim (hivecommons/hive C4): same task_id, same
// canonical repo, same number, and same assignment generation. Any mismatch — no
// lease, wrong task, wrong repo/number, wrong (or zero) generation, or an expired
// lease — returns nil, so a reconnecting relay may only re-adopt the precise task the
// hub assigned it, under the generation it was assigned, and only within the lease
// window. It never reconstructs ownership from the client's own fields.
//
// clientGen == 0 (an unversioned relay) is deliberately NOT honored here: re-adoption
// requires proving possession of the server-issued generation token, which an
// unversioned relay cannot present. Such a relay is asked to re-`ready` for fresh
// work instead of resurrecting a lease it cannot authenticate.
func (h *ContributeWSHub) lookupLease(identity, taskID, repo string, number int, clientGen uint64, now time.Time) *taskLease {
	if identity == "" || taskID == "" || clientGen == 0 {
		return nil
	}
	h.leaseMu.Lock()
	defer h.leaseMu.Unlock()
	// Keyed by {identity, task} (#7774): a lease for a DIFFERENT task the same
	// identity holds is simply not this one, rather than a mismatch that rejects
	// the resume — which is what revoked healthy work whenever an identity held
	// more than one task.
	l := h.leaseForLocked(identity, taskID)
	if l == nil {
		return nil
	}
	if now.After(l.expiresAt) {
		// Expired: drop it so it can never be re-adopted, and treat as no lease.
		// The in-memory drop is what refuses the resume; a persist failure only
		// means loadLeases must skip the expired record itself, which it does.
		delete(h.leases, leaseKey(identity, taskID))
		if err := h.saveLeasesLocked(); err != nil {
			h.logger.Warn("[contribute-ws] expired lease dropped in memory but not persisted",
				"identity", identity, "task", taskID, "error", err)
		}
		return nil
	}
	if l.gen != clientGen {
		return nil
	}
	if repo != "" && l.repo != repo {
		return nil
	}
	if number != 0 && l.number != number {
		return nil
	}
	return l
}

func (h *ContributeWSHub) leaseStageForDecision(identity, taskID string) string {
	if h == nil || identity == "" || taskID == "" {
		return ""
	}
	h.leaseMu.Lock()
	defer h.leaseMu.Unlock()
	if l := h.leaseForLocked(identity, taskID); l != nil {
		return l.stage
	}
	return ""
}

// persistedLease is the on-disk form of a taskLease (#5681).
//
// It carries the lease and nothing else. There is no credential in it: the scoped
// GitHub token is minted per assignment and delivered separately (#2537), never
// stored here. Restoring a lease therefore grants exactly one thing — the ability
// to RE-ADOPT a task the hub already issued to that identity — and never the
// ability to obtain a fresh credential without passing selectTask's gates.
type persistedLease struct {
	Identity        string                     `json:"identity"`
	TaskID          string                     `json:"task_id"`
	Repo            string                     `json:"repo"`
	Forge           string                     `json:"forge,omitempty"`
	Number          int                        `json:"number"`
	Key             string                     `json:"key,omitempty"`
	Title           string                     `json:"title,omitempty"`
	Tier            string                     `json:"tier"`
	Stage           string                     `json:"stage,omitempty"`
	Gen             uint64                     `json:"gen"`
	TriageVerdict   string                     `json:"triage_verdict,omitempty"`
	TriageRationale string                     `json:"triage_rationale,omitempty"`
	WorkItem        worksource.WorkItemContext `json:"work_item,omitempty"`
	ExpiresAt       time.Time                  `json:"expires_at"`
	IssuedAt        time.Time                  `json:"issued_at,omitzero"`
	MCPTokenID      string                     `json:"mcp_token_id,omitempty"`
	MCPTokenHash    string                     `json:"mcp_token_hash,omitempty"`
	MCPTokenStage   string                     `json:"mcp_token_stage,omitempty"`
	// Claim fields (#8380); all omitempty so a registry written with claims
	// off is byte-for-byte what it was.
	ClaimedBy      string     `json:"claimed_by,omitempty"`
	ClaimExpiresAt *time.Time `json:"claim_expires_at,omitempty"`
	ClaimPosted    bool       `json:"claim_posted,omitempty"`
	// Stage retry budget (#9143); omitempty keeps an unretried lease's
	// record unchanged.
	StageRetries     int        `json:"stage_retries,omitempty"`
	StageEscalatedAt *time.Time `json:"stage_escalated_at,omitempty"`
	// AssignedAt is the task's original assignment time, the run log's
	// duration anchor after a resume. omitempty and a pointer, so a lease
	// written before it existed loads with the start unknown.
	AssignedAt *time.Time `json:"assigned_at,omitempty"`
	// PausedAt (#24537); omitempty keeps an unpaused lease's record unchanged.
	PausedAt *time.Time `json:"paused_at,omitempty"`
	// Retirement tombstones share the atomic lease ledger, but never expire.
	RetiredReason string `json:"retired_reason,omitempty"`
	// BundleKeys (#22408); omitempty keeps a single-issue lease's record
	// unchanged.
	BundleKeys []string `json:"bundle_keys,omitempty"`
	// FinishPR; omitempty keeps a fresh-work lease's record unchanged.
	FinishPR int `json:"finish_pr,omitempty"`
}

// setLeaseClaim records an issue claim on an existing lease (#8380). A lease
// that is not there (already released, or never persisted) is left alone —
// the claim has nothing to attach to. The persist failure policy matches
// renewLease: the in-memory record keeps the claim and the error is logged,
// because the claim's source of truth is the forge, not this file.
func (h *ContributeWSHub) setLeaseClaim(identity, taskID string, claim ghpkg.IssueClaimMark, posted bool) {
	if h == nil || identity == "" || taskID == "" {
		return
	}
	h.leaseMu.Lock()
	defer h.leaseMu.Unlock()
	l := h.leases[leaseKey(identity, taskID)]
	if l == nil {
		return
	}
	l.claimedBy = claim.Identity
	l.claimExpiresAt = claim.ExpiresAt
	l.claimPosted = posted
	if err := h.saveLeasesLocked(); err != nil {
		h.logger.Warn("[contribute-ws] lease claim not persisted", "task", taskID, "error", err)
	}
}

// clearLeaseClaim drops the lease's mirror of an issue claim the hub has
// released while the lease itself stays resumable (a disconnect release,
// hivecommons/hive#13579), so the runs API stops showing a claim the ledger
// no longer holds. A lease that is not there is left alone.
func (h *ContributeWSHub) clearLeaseClaim(identity, taskID string) {
	if h == nil || identity == "" || taskID == "" {
		return
	}
	h.leaseMu.Lock()
	defer h.leaseMu.Unlock()
	l := h.leases[leaseKey(identity, taskID)]
	if l == nil || (l.claimedBy == "" && l.claimExpiresAt.IsZero()) {
		return
	}
	l.claimedBy = ""
	l.claimExpiresAt = time.Time{}
	l.claimPosted = false
	if err := h.saveLeasesLocked(); err != nil {
		h.logger.Warn("[contribute-ws] lease claim clear not persisted", "task", taskID, "error", err)
	}
}

// clearLeaseClaimsForKey is clearLeaseClaim for a caller that holds only the
// contributor identity and the item key: the claim liveness reaper has no
// connection and therefore no task id. Every lease the identity still holds on
// key keeps its resumable window but loses the claim mirror, exactly as the
// disconnect release does, so the runs API stops showing a claim the ledger no
// longer holds.
func (h *ContributeWSHub) clearLeaseClaimsForKey(identity, key string) {
	if h == nil || identity == "" || key == "" {
		return
	}
	h.leaseMu.Lock()
	defer h.leaseMu.Unlock()
	cleared := false
	for _, l := range h.leases {
		if l == nil || l.identity != identity || leaseClaimKey(l) != key {
			continue
		}
		if l.claimedBy == "" && l.claimExpiresAt.IsZero() {
			continue
		}
		l.claimedBy = ""
		l.claimExpiresAt = time.Time{}
		l.claimPosted = false
		cleared = true
	}
	if !cleared {
		return
	}
	if err := h.saveLeasesLocked(); err != nil {
		h.logger.Warn("[contribute-ws] lease claim clear not persisted", "holder_id", identity, "key", key, "error", err)
	}
}

// noteLeaseDisconnectTurn records that this lease's disconnect release booked
// a vanished-worker turn at at (contribute_flap.go), so a lease-bound resume
// can return it. A lease that is not there is left alone, exactly as
// clearLeaseClaim: with no lease there is no resume either. Not persisted,
// like the field itself.
func (h *ContributeWSHub) noteLeaseDisconnectTurn(identity, taskID string, at time.Time) {
	if h == nil || identity == "" || taskID == "" || at.IsZero() {
		return
	}
	h.leaseMu.Lock()
	defer h.leaseMu.Unlock()
	if l := h.leases[leaseKey(identity, taskID)]; l != nil {
		l.disconnectTurnAt = at
	}
}

// takeLeaseDisconnectTurn reads and clears the turn noteLeaseDisconnectTurn
// recorded, returning the item key it was booked on and when. A zero time
// means none was recorded, or the lease is already gone.
func (h *ContributeWSHub) takeLeaseDisconnectTurn(identity, taskID string) (string, time.Time) {
	if h == nil || identity == "" || taskID == "" {
		return "", time.Time{}
	}
	h.leaseMu.Lock()
	defer h.leaseMu.Unlock()
	l := h.leases[leaseKey(identity, taskID)]
	if l == nil || l.disconnectTurnAt.IsZero() {
		return "", time.Time{}
	}
	at := l.disconnectTurnAt
	l.disconnectTurnAt = time.Time{}
	return l.key, at
}

func (h *ContributeWSHub) taskLeasesPath() string {
	if h != nil && h.taskLeasesFile != "" {
		return h.taskLeasesFile
	}
	return taskLeasesFile
}

// saveLeasesLocked writes the server-issued lease registry to disk (#5681).
//
// THE CALLER MUST HOLD leaseMu. The snapshot and the write happen under the same
// lock deliberately: if the snapshot were taken under the lock and the rename done
// outside it, two concurrent mutations could land their renames in the opposite
// order and leave the file describing an OLDER registry than the one in memory —
// and the whole point of the file is that it is what the next process boots from.
// The cost is negligible: the file holds one record per held task (bounded by
// contribute.max_relay_connections times the tier's max_concurrent) and every mutation site is
// low-frequency —
// assignment, release, and one task_progress per relay per PROGRESS_REPORT_INTERVAL_MS.
//
// Leases already past their expiry are skipped rather than written: a lease that
// can no longer be re-adopted must not be able to come back from disk.
//
// Every failure — marshal, mkdir, temp-file create, chmod, write, fsync, close,
// rename, directory fsync — is logged AND returned (#8287). It used to be logged
// and swallowed, so a caller that had just handed out a lease had no way to know
// the grant was not durable and reported success for a record that would be gone
// on the next restart. Callers decide what a failure means for them: a grant is
// refused (recordLeaseForKey), a renew keeps its in-memory window (renewLease),
// and a revoke stands regardless (revokeLease). The file is left describing the
// last registry that was successfully committed; a failed attempt never leaves a
// partial file or a stray temp file behind.
func (h *ContributeWSHub) saveLeasesLocked() error {
	if h == nil || !h.persistTaskLedgers {
		return nil
	}
	now := time.Now()
	records := make([]persistedLease, 0, len(h.leases)+len(h.retiredRuns))
	for key, reason := range h.retiredRuns {
		records = append(records, persistedLease{Key: key, RetiredReason: reason})
	}
	for _, l := range h.leases {
		if l == nil || l.expiresAt.IsZero() || now.After(l.expiresAt) {
			continue
		}
		rec := persistedLease{
			Identity:        l.identity,
			TaskID:          l.taskID,
			Repo:            l.repo,
			Forge:           l.forge,
			Number:          l.number,
			Key:             l.key,
			Title:           l.title,
			Tier:            l.tier,
			Stage:           l.stage,
			Gen:             l.gen,
			TriageVerdict:   l.triageVerdict,
			TriageRationale: l.triageRationale,
			WorkItem:        l.workItem.Normalized(),
			ExpiresAt:       l.expiresAt,
			MCPTokenID:      l.mcpTokenID,
			MCPTokenHash:    l.mcpTokenHash,
			MCPTokenStage:   l.mcpTokenStage,
			IssuedAt:        l.issuedAt,
			ClaimedBy:       l.claimedBy,
			ClaimPosted:     l.claimPosted,
			StageRetries:    l.stageRetries,
			BundleKeys:      l.bundleKeys,
			FinishPR:        l.finishPR,
		}
		if !l.claimExpiresAt.IsZero() {
			exp := l.claimExpiresAt
			rec.ClaimExpiresAt = &exp
		}
		if !l.stageEscalatedAt.IsZero() {
			at := l.stageEscalatedAt
			rec.StageEscalatedAt = &at
		}
		if !l.assignedAt.IsZero() {
			at := l.assignedAt
			rec.AssignedAt = &at
		}
		if !l.pausedAt.IsZero() {
			at := l.pausedAt
			rec.PausedAt = &at
		}
		records = append(records, rec)
	}
	data, err := json.Marshal(records)
	if err != nil {
		h.logger.Warn("[contribute-ws] task leases marshal failed", "error", err)
		return fmt.Errorf("task leases marshal: %w", err)
	}
	path := h.taskLeasesPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		h.logger.Warn("[contribute-ws] task leases directory creation failed", "error", err)
		return fmt.Errorf("task leases directory creation: %w", err)
	}
	// Crash-safe persist per the #5625 idiom: a UNIQUE temp name (a fixed name
	// lets a non-cooperating process clobber a commit in flight), fsync of the
	// bytes before the rename (the whole point of this file is that the next
	// process boots from it, so the record must be durable, not just renamed),
	// and an fsync of the directory so the rename itself survives a crash.
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		h.logger.Warn("[contribute-ws] task leases temp creation failed", "error", err)
		return fmt.Errorf("task leases temp creation: %w", err)
	}
	tmpPath := tmp.Name()
	keep := false
	defer func() {
		_ = tmp.Close()
		if !keep {
			_ = os.Remove(tmpPath)
		}
	}()
	// 0600, unlike the sibling ledgers: this file is the C4 authorization record
	// that lookupLease matches a resume against, so it is owner-only on both sides
	// — nothing else on the host has any business reading which contributor holds
	// which work item, and nothing else has any business writing it. CreateTemp
	// already makes 0600; the explicit chmod pins the invariant rather than
	// inheriting it.
	if err := tmp.Chmod(0o600); err != nil {
		h.logger.Warn("[contribute-ws] task leases chmod failed", "error", err)
		return fmt.Errorf("task leases chmod: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		h.logger.Warn("[contribute-ws] task leases write failed", "error", err)
		return fmt.Errorf("task leases write: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		h.logger.Warn("[contribute-ws] task leases sync failed", "error", err)
		return fmt.Errorf("task leases sync: %w", err)
	}
	if err := tmp.Close(); err != nil {
		h.logger.Warn("[contribute-ws] task leases close failed", "error", err)
		return fmt.Errorf("task leases close: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		h.logger.Warn("[contribute-ws] task leases rename failed", "error", err)
		return fmt.Errorf("task leases rename: %w", err)
	}
	keep = true
	directory, err := os.Open(dir)
	if err != nil {
		h.logger.Warn("[contribute-ws] task leases directory open failed", "error", err)
		return fmt.Errorf("task leases directory open: %w", err)
	}
	defer func() { _ = directory.Close() }()
	if err := directory.Sync(); err != nil {
		h.logger.Warn("[contribute-ws] task leases directory sync failed", "error", err)
		return fmt.Errorf("task leases directory sync: %w", err)
	}
	return nil
}

// loadLeases restores the server-issued lease registry at hub startup (#5681).
//
// Leases lived only in process memory. A hub restart — which self-upgrade rolls
// (#5391) make routine rather than rare — erased every record of what the hub had
// assigned, while the relays carried on working: they hold one task at a time and
// re-assert it on reconnect (#4260). With the registry empty, EVERY in-flight
// resume failed lookupLease, was answered "no active lease for this task", and had
// its agent interrupted mid-turn — then was handed the identical issue back seconds
// later. Ownership was never in question; only the record of it.
//
// This does not weaken C4. The restored record is still one the SERVER issued and
// wrote itself; a resume still has to match it exactly on
// {identity, task_id, repo, number, generation} and still has to be inside the
// window. Nothing is reconstructed from client-supplied fields, and a lease whose
// expiry has passed is dropped rather than loaded — so a stale file cannot
// resurrect a task that is no longer re-adoptable.
func (h *ContributeWSHub) loadLeases() {
	if h == nil || !h.persistTaskLedgers {
		return
	}
	data, err := os.ReadFile(h.taskLeasesPath())
	if err != nil {
		return
	}
	var records []persistedLease
	if json.Unmarshal(data, &records) != nil {
		h.logger.Warn("[contribute-ws] task leases file unreadable; starting with an empty registry")
		return
	}
	now := time.Now()
	var maxGen uint64
	restored := 0

	h.leaseMu.Lock()
	if h.leases == nil {
		h.leases = make(map[string]*taskLease)
	}
	for _, rec := range records {
		if rec.Key != "" && rec.RetiredReason != "" {
			if h.retiredRuns == nil {
				h.retiredRuns = make(map[string]string)
			}
			h.retiredRuns[rec.Key] = rec.RetiredReason
			continue
		}
		// gen == 0 could never be matched by lookupLease (it refuses clientGen 0),
		// so such a record is unusable; drop it rather than hold an issue hostage.
		if rec.Identity == "" || rec.TaskID == "" || rec.Gen == 0 {
			continue
		}
		expiresAt := rec.ExpiresAt
		if expiresAt.IsZero() || now.After(expiresAt) {
			// A pending stage lease outlived by a long outage is the run's only
			// record; re-arm it rather than lose the run (see
			// keepPendingStageLeasesAlive). Relay leases still drop.
			if rec.Stage == "" || !h.isPendingStageIdentity(rec.Identity) {
				continue
			}
			expiresAt = now.Add(leaseTTL)
		}
		key := rec.Key
		if key == "" {
			key = worksource.Ref{Repo: rec.Repo, Number: rec.Number}.Key()
		}
		// One record per task (#7774). A file written before that held at most
		// one record per identity and loads unchanged; a file written after may
		// hold several for one identity, each of which must come back.
		l := &taskLease{
			identity:        rec.Identity,
			taskID:          rec.TaskID,
			repo:            rec.Repo,
			forge:           rec.Forge,
			number:          rec.Number,
			key:             key,
			title:           rec.Title,
			tier:            rec.Tier,
			stage:           rec.Stage,
			gen:             rec.Gen,
			triageVerdict:   rec.TriageVerdict,
			triageRationale: rec.TriageRationale,
			workItem:        rec.WorkItem.Normalized(),
			restored:        true,
			expiresAt:       expiresAt,
			mcpTokenID:      rec.MCPTokenID,
			mcpTokenHash:    rec.MCPTokenHash,
			mcpTokenStage:   rec.MCPTokenStage,
			issuedAt:        rec.IssuedAt,
			claimedBy:       rec.ClaimedBy,
			claimPosted:     rec.ClaimPosted,
			stageRetries:    rec.StageRetries,
			bundleKeys:      rec.BundleKeys,
			finishPR:        rec.FinishPR,
		}
		if rec.ClaimExpiresAt != nil {
			l.claimExpiresAt = *rec.ClaimExpiresAt
		}
		if rec.StageEscalatedAt != nil {
			l.stageEscalatedAt = *rec.StageEscalatedAt
		}
		if rec.AssignedAt != nil {
			l.assignedAt = *rec.AssignedAt
		}
		if rec.PausedAt != nil {
			l.pausedAt = *rec.PausedAt
		}
		h.leases[leaseKey(rec.Identity, rec.TaskID)] = l
		if rec.Gen > maxGen {
			maxGen = rec.Gen
		}
		restored++
	}
	h.leaseMu.Unlock()

	// #2568: taskGen is an in-memory counter that restarts at zero, so without this
	// a post-restart assignment would mint generations that ALIAS the ones just
	// restored — and the Gate (generationAccepted) would then accept a pre-restart
	// straggler against a brand-new task that happened to draw the same number.
	// Advancing the counter past every restored generation keeps what the hub
	// issues strictly ahead of what it has already issued.
	h.advanceTaskGenAtLeast(maxGen)

	if restored > 0 {
		h.logger.Info("[contribute-ws] restored task leases across restart",
			"count", restored, "max_gen", maxGen)
	}

}

func (h *ContributeWSHub) advanceTaskGenAtLeast(maxGen uint64) {
	for {
		cur := h.taskGen.Load()
		if cur >= maxGen || h.taskGen.CompareAndSwap(cur, maxGen) {
			return
		}
	}
}

// pendingStageLeaseRenewBefore is how much of a pending stage lease's window
// may remain before keepPendingStageLeasesAlive extends it. Extending only
// when the window is half spent keeps the ledger file from being rewritten on
// every cleanup tick while still leaving ample margin over the tick cadence.
const pendingStageLeaseRenewBefore = leaseTTL / 2

// isPendingStageIdentity reports whether identity is one of the server-side
// holders of a run stage that is waiting for an executor or relay to pick it
// up: the admission (triage) identity, the wave fan-out identity, and the
// hub executor. A relay's own lease never qualifies — those must age out so
// the stage returns to the offer pool when the relay vanishes.
func (h *ContributeWSHub) isPendingStageIdentity(identity string) bool {
	if identity == "" {
		return false
	}
	if identity == runAdmissionIdentity || identity == runFanoutIdentity {
		return true
	}
	if h != nil && h.server != nil && h.server.deps != nil && h.server.deps.Config != nil {
		return identity == h.server.deps.Config.Runs.Spektacular.HubExecutor.IdentityOrDefault()
	}
	return identity == config.DefaultSpektacularHubExecutorIdentity
}

// isStagePlaceholderIdentity reports whether identity holds a run stage only
// as a PLACEHOLDER awaiting a taker — the admission (triage) identity, or the
// hub executor once it has advanced a run to a stage it does not itself run
// (implement). When a relay adopts the stage, the placeholder is what it
// replaces; leaving it behind showed the run twice in /api/runs and, since
// keepPendingStageLeasesAlive never lets a placeholder age out, forever. The
// fan-out identity is deliberately excluded: its leases share key+stage
// across waves and are distinguished by gen, so one relay adopting one wave
// must not clear the others.
func (h *ContributeWSHub) isStagePlaceholderIdentity(identity string) bool {
	return identity != "" && identity != runFanoutIdentity && h.isPendingStageIdentity(identity)
}

// keepPendingStageLeasesAlive extends every run-stage lease held by a pending
// (server-side) identity so it never ages out of the registry. A stage lease
// is the run's only record of where it stands: the admission lease minted
// when a spec run is started, or the lease the hub executor advances to
// `implement` after plan approval. leaseTTL is sized for a relay working a
// task, not for a stage waiting on a taker — before this, a run whose
// implement stage found no ready contributor within 15 minutes was pruned
// with its lease, silently vanishing from /api/runs and the offer pool while
// its approved plan epic lived on. Returns how many leases were extended.
//
// Because these leases never lapse, lease expiry cannot be what spends a
// stage's retry budget: the hub executor settles each spent generation itself
// (settleStageGeneration, #9143), and an escalated generation stays leased —
// kept alive here — so a person can still reset or abandon the run.
func (h *ContributeWSHub) keepPendingStageLeasesAlive(now time.Time) int {
	if h == nil {
		return 0
	}
	extended := 0
	h.leaseMu.Lock()
	defer h.leaseMu.Unlock()
	for _, l := range h.leases {
		if l == nil || l.stage == "" || l.expiresAt.IsZero() || now.After(l.expiresAt) {
			continue
		}
		if !h.isPendingStageIdentity(l.identity) {
			continue
		}
		if l.expiresAt.Sub(now) > pendingStageLeaseRenewBefore {
			continue
		}
		l.expiresAt = now.Add(leaseTTL)
		extended++
	}
	if extended > 0 {
		if err := h.saveLeasesLocked(); err != nil {
			h.logger.Warn("[contribute-ws] pending stage leases extended in memory but not persisted",
				"extended", extended, "error", err)
		}
	}
	return extended
}

// pruneExpiredLeases drops leases that have aged out of their re-adoption window and
// rewrites the file when anything changed (#5681). lookupLease already drops an
// expired lease it happens to read, but a lease whose relay never comes back is
// never looked up: without this it would sit in the registry — and in the
// double-assignment guard below — until the process ended. Called from cleanupLoop
// alongside the other stale-state reaping. Returns how many were dropped.
func (h *ContributeWSHub) pruneExpiredLeases(now time.Time) int {
	dropped := 0
	var unknown, expired []taskLease
	var orphaned []taskLease
	h.leaseMu.Lock()
	for k, l := range h.leases {
		if l == nil || l.expiresAt.IsZero() || now.After(l.expiresAt) {
			if l != nil && l.restored && l.stage == StageImplement {
				unknown = append(unknown, *l)
			}
			if l != nil && l.stage != "" && !h.isPendingStageIdentity(l.identity) {
				orphaned = append(orphaned, *l)
			}
			if l != nil {
				expired = append(expired, *l)
			}
			delete(h.leases, k)
			dropped++
		}
	}
	for _, l := range orphaned {
		h.reofferOrphanedStageLocked(l, now)
	}
	if dropped > 0 {
		// Log and continue (#8287): the in-memory drop is what matters, and
		// loadLeases skips expired records on its own if the file is stale.
		if err := h.saveLeasesLocked(); err != nil {
			h.logger.Warn("[contribute-ws] expired leases pruned in memory but not persisted",
				"dropped", dropped, "error", err)
		}
	}
	h.leaseMu.Unlock()
	for _, l := range unknown {
		h.recordWavefrontUnknown(l, now)
	}
	// A lease nobody resumed takes its issue claim with it
	// (hivecommons/hive#13579): the relay is not coming back inside the
	// re-adoption window, so nothing should keep hive agents off the issue.
	for _, l := range expired {
		if l.identity != "" && l.key != "" && h.releaseClaimForLeaseRevision(l.identity, l.key, claims.ReasonLeaseExpired, nil) > 0 {
			h.simpleBookVanishedTurn(l.key, now)
		}
	}
	return dropped
}

// reofferOrphanedStageLocked returns a run stage to the offer pool after the
// relay holding it aged out. Adopting a stage evicts its placeholder lease
// (recordLeaseForKeyStage), so a relay that then vanishes — laptop closed,
// process killed — would otherwise take the run's only record with it and the
// run would silently disappear from /api/runs. Re-minting the admission
// placeholder, at the same stage and generation and carrying the triage
// verdict, makes the stage offerable again exactly as it was before the relay
// took it. Nothing is minted when another lease still covers key+stage (a
// fan-out wave, or a second relay that already adopted it). Caller holds leaseMu.
func (h *ContributeWSHub) reofferOrphanedStageLocked(l taskLease, now time.Time) {
	runKey := runKeyOfLease(leaseWorkKey(&l), l.repo)
	for _, other := range h.leases {
		if other != nil && runKeyOfLease(leaseWorkKey(other), other.repo) == runKey && other.stage == l.stage && !now.After(other.expiresAt) {
			return
		}
	}
	taskID := runAdmissionTaskPrefix + sanitizeReceiptSegment(runKey)
	h.leases[leaseKey(runAdmissionIdentity, taskID)] = &taskLease{
		identity:        runAdmissionIdentity,
		taskID:          taskID,
		repo:            l.repo,
		number:          l.number,
		key:             l.key,
		title:           l.title,
		tier:            l.tier,
		stage:           l.stage,
		gen:             l.gen,
		triageVerdict:   l.triageVerdict,
		triageRationale: l.triageRationale,
		workItem:        l.workItem,
		expiresAt:       now.Add(leaseTTL),
		mcpTokenID:      l.mcpTokenID,
		mcpTokenHash:    l.mcpTokenHash,
		stageRetries:    l.stageRetries,
	}
	h.logger.Info("[contribute-ws] run stage returned to offer pool after relay lease expired",
		"key", l.key, "stage", l.stage, "gen", l.gen, "identity", l.identity)
}

func (h *ContributeWSHub) recordWavefrontUnknown(l taskLease, now time.Time) {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.WavefrontUnknown == nil {
		return
	}
	ref, ok := worksource.ParseKey(l.key)
	if !ok || ref.ExternalID == "" {
		return
	}
	externalID := ref.ExternalID
	if i := strings.LastIndex(externalID, ":"); i > 0 && externalID[i+1:] == StageImplement {
		externalID = externalID[:i]
	}
	started := l.expiresAt.Add(-leaseTTL)
	if started.IsZero() || started.After(now) {
		started = now
	}
	if err := h.server.deps.WavefrontUnknown(context.Background(), externalID, "stale in-flight lease after restart", started); err != nil {
		h.logger.Warn("[contribute-ws] wavefront unknown transition failed",
			"task", l.taskID, "key", l.key, "error", err)
	}
}

// leasedIssueKeys returns the canonical work-item keys that an unexpired lease is
// holding for some identity OTHER than exceptIdentity. selectTask adds them to its
// in-flight exclusions, so an item that is still RE-ADOPTABLE is never OFFERABLE
// (hivecommons/hive#7773).
//
// Those two windows used to be allowed to overlap. A dropped socket keeps its lease
// so the relay can resume (#4260), and the item was left merely cooling down under
// #2356's release hedge — ten minutes — while the lease stayed re-adoptable for
// leaseTTL, thirty. Nothing covered the gap: between ten and thirty minutes after a
// disconnected relay's last progress report the item was out of the live-connection
// scan, out of cooldown, and still resumable. A second contributor asking for work
// in that window was offered it; when the first relay came back — a laptop waking,
// a VPN reconnecting — lookupLease matched, resumeTaskToken minted it a fresh
// credential, and two contributors held the same issue with valid tokens. The
// design note for #5322 was right that the hedge "comfortably outlasts the
// reconnect backoff"; it did not outlast a medium-length outage.
//
// A lease that can still be resumed IS a hold, and is treated as one for exactly as
// long as it can be resumed: the moment it is released (task_complete, task_failed,
// ready-abandon, operator requeue, the wedged-task backstop) revokeLease removes
// it, and the moment it expires pruneExpiredLeases drops it. The cost #5681
// weighed — a park for the length of the lease on every disconnect — is real for a
// relay that never comes back, and it is the price of the invariant: the same
// item cannot be offerable to one contributor and resumable by another. #5681's
// two-minute post-restart grace was this rule applied to restored leases only; it
// is now the rule for every lease, so the restored flag no longer gates anything.
//
// A lease belonging to the REQUESTER is deliberately never an exclusion: asking for
// work is itself the statement that it is not holding that task any more. An
// identity that runs several connections and loses one mid-task can therefore be
// re-offered that task on its other connection while the first could still resume
// it — a duplicate within one account, in a configuration the docs discourage —
// which is narrower than the cross-contributor duplicate this closes.
func (h *ContributeWSHub) leasedIssueKeys(exceptIdentity string, now time.Time) map[string]bool {
	keys := make(map[string]bool)
	if h == nil {
		return keys
	}
	h.leaseMu.Lock()
	defer h.leaseMu.Unlock()
	for _, l := range h.leases {
		if l == nil || l.identity == exceptIdentity {
			continue
		}
		if l.expiresAt.IsZero() || now.After(l.expiresAt) {
			continue
		}
		if l.identity == runAdmissionIdentity {
			continue
		}
		if l.key != "" {
			keys[l.key] = true
		}
		for _, child := range l.bundleKeys {
			keys[child] = true
		}
	}
	return keys
}

// attachLeaseBundle extends the task's lease to cover a bundle claim's
// children (hivecommons/hive#22408) and persists it. A bundle hold that did
// not reach disk is withdrawn and the error returned, so the caller refuses
// the grant rather than hand out a package the next process would not know
// it holds (the #8287 rule for the lease itself).
func (h *ContributeWSHub) attachLeaseBundle(identity, taskID string, childKeys []string) error {
	if h == nil || identity == "" || taskID == "" || len(childKeys) == 0 {
		return nil
	}
	h.leaseMu.Lock()
	defer h.leaseMu.Unlock()
	l := h.leases[leaseKey(identity, taskID)]
	if l == nil {
		return fmt.Errorf("no lease for %s to attach the bundle to", taskID)
	}
	prev := l.bundleKeys
	l.bundleKeys = append([]string(nil), childKeys...)
	if err := h.saveLeasesLocked(); err != nil {
		l.bundleKeys = prev
		return fmt.Errorf("persisting bundle lease for %s: %w", taskID, err)
	}
	return nil
}

// leaseItemKey is the canonical repo#number key: lower-cased, with a bare
// repository name qualified by the project org so leases (recorded under
// org/repo) match rows enumerated from bare names in the config.
func leaseItemKey(org, repo string, number int) string {
	repo = strings.ToLower(strings.TrimSpace(repo))
	if org = strings.ToLower(strings.TrimSpace(org)); org != "" && !strings.Contains(repo, "/") {
		repo = org + "/" + repo
	}
	return repo + "#" + strconv.Itoa(number)
}

// leasedWorkItems is the set of repo#number items with an unexpired task
// lease, for the your-turn safety net. It reads the in-memory registry only.
func (h *ContributeWSHub) leasedWorkItems(now time.Time, org string) map[string]bool {
	items := make(map[string]bool)
	if h == nil {
		return items
	}
	h.leaseMu.Lock()
	defer h.leaseMu.Unlock()
	for _, l := range h.leases {
		if l == nil || l.number <= 0 || l.expiresAt.IsZero() || now.After(l.expiresAt) || l.identity == runAdmissionIdentity {
			continue
		}
		items[leaseItemKey(org, l.repo, l.number)] = true
	}
	return items
}

// taskLeasesFile is the durable home of the server-issued task-lease registry
// (#5681). It sits beside the other contributor ledgers, but is written 0600: it is
// the C4 authorization record a resume is matched against, not a report.
var taskLeasesFile = "/data/contributors/task-leases.json"

// reclaimExpiredLeases is the hub-owned LEASE-TTL backstop (kubestellar/hive#2568,
// option 4). A connection that is still HELD by its socket (heartbeat alive) but has
// not renewed its task lease within wsTaskTimeout is presumed wedged — connected but
// no longer progressing — and its task is auto-released. It reuses EXACTLY the manual
// requeue machinery: it books the same short failure cooldown (so the released issue
// is not instantly re-admissible and can't recreate the #2492 dup-assign race), bumps
// the assignment generation (the Gate — so the wedged worker, if it later wakes, is
// fenced), and pushes task_revoke with an auto-expiry reason so a still-listening
// relay stops cleanly. It is deliberately CONSERVATIVE: a task that keeps reporting
// task_progress renews lastLeaseRenew every report and is therefore NEVER reclaimed,
// so "working slowly but alive" is not confused with "wedged". `now` is injected so
// tests can drive expiry deterministically.
func (h *ContributeWSHub) reclaimExpiredLeases(now time.Time) int {
	type expiredTarget struct {
		conn         *ContributorConnection
		task         WSTaskAssign
		lastProgress time.Time
	}
	var targets []expiredTarget
	h.mu.RLock()
	for _, c := range h.connections {
		c.mu.Lock()
		// Only a connection actively holding a task with a started lease clock can
		// expire; a zero lastLeaseRenew means no active lease (idle or just released).
		// A paused task (task_pause_v1) is not wedged: sweepPausedTasks
		// holds it to the hive's maximum pause instead (#24537).
		expired := c.currentTask != nil && !c.lastLeaseRenew.IsZero() &&
			now.Sub(c.lastLeaseRenew) > wsTaskTimeout && !c.pausedLocked()
		if expired {
			released := *c.currentTask
			lastProgress := c.lastLeaseRenew
			c.currentTask = nil
			c.currentPrompt = ""
			c.currentLabels = nil
			c.tokenMintedAt = time.Time{}
			// #2675: clear credential state so a stale pendingToken cannot leak to the
			// now-idle connection (mirrors RequeueContributorTask cleanup).
			c.pendingToken = ""
			c.credentialDelivered = false
			c.currentTaskGen = h.nextTaskGen()
			c.lastLeaseRenew = time.Time{}
			targets = append(targets, expiredTarget{conn: c, task: released, lastProgress: lastProgress})
		}
		c.mu.Unlock()
	}
	h.mu.RUnlock()

	for _, tgt := range targets {
		// C4: the lease-TTL backstop released this task — revoke its server-issued
		// lease so the wedged worker cannot re-adopt it via a later task_progress.
		h.revokeLease(identityOf(tgt.conn), tgt.task.TaskID)
		if tgt.task.Number > 0 {
			h.recordTaskFailureForTask(&tgt.task, false)
			h.bookReclaimCooldown(identityOf(tgt.conn), tgt.task.identityKey())
		}
		username := ""
		if tgt.conn.profile != nil {
			username = tgt.conn.profile.GitHubUsername
		}
		h.logger.Warn("[contribute-ws] task lease expired, auto-released",
			"username", username,
			"task", tgt.task.TaskID,
			"repo", tgt.task.Repo,
			"number", tgt.task.Number,
			"lease_ttl", wsTaskTimeout.String(),
		)
		h.recordTaskDecision(username, decisionLeaseExpired, &tgt.task,
			"lease went unrenewed for "+wsTaskTimeout.String()+"; task auto-released and revoked")
		h.addActivity(username, "lease expired: auto-released", tgt.conn.role, tgt.conn.cliBackend, tgt.conn.model, tgt.conn.reasoningEffort, tgt.conn.reasoningEffortSource, tgt.task.TaskID, tgt.conn.modelSourceInfo())
		h.auditRelay(tgt.conn, agentaudit.AuditRelayTaskAbandoned, &tgt.task,
			"last_progress_at", tgt.lastProgress.UTC().Format(time.RFC3339))
		if tgt.conn.ws != nil {
			_ = tgt.conn.send(WSMessage{
				Type:   "task_revoke",
				Seq:    h.nextSeq(),
				TaskID: tgt.task.TaskID,
				Reason: leaseExpiredReason,
			})
		}
	}
	return len(targets)
}
