package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hivecommons/hive/pkg/adjudication"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/worksource"
)

// The generic Clanker role-work surface (hivecommons/hive#25060).
//
// Before this, only the reviewer had a queue a Clanker could reach
// (GET /api/contribute/review-queue), and it was a bespoke route: a scanner
// Clanker had no work source at all (and the scanner role matched every issue
// in the websocket selector, so it took ordinary issues instead), and the
// remaining roles had none.
//
// This file is ONE surface, parameterised by role, over ONE claim record shape:
//
//   GET  /api/contribute/role-work?role=NAME&limit=N
//        the items the role's lane currently offers, each with its claim state.
//        A role with no lane is refused (409) with the table's reason.
//   POST /api/contribute/role-work/claim   {role, repo, number, instance?}
//   POST /api/contribute/role-work/renew   {role, repo, number, instance?}
//   POST /api/contribute/role-work/release {role, repo, number, instance?, outcome}
//
// Grants are unchanged: every call resolves the caller with
// resolveVerifiedContributorIdentity and passes localClankerGate, which is the
// pre-existing hub.clanker_agent_roles + hub.clanker_agent_grants + trust-tier
// gate. This surface decides WHAT WORK EXISTS, never who may take it.
//
// Completion is not a second result store. For the reviewer lane the result
// path is POST /api/contribute/review-verdict, which records into the hive's
// existing review verdict artifact; release reports that. For the CI lane
// (clanker_ci_queue.go) the result is the fix itself: a commit the claimant
// pushes to the PR's head with their own login, whose checks go green on the
// forge. For an issue lane the hive already records the result where it
// records every contributor result: on the forge, through the contributor
// identity's PR and the issue's own state.
//
// The claim lifecycle here (claimed / renewed / released) is claim
// bookkeeping, not a result store. It is backed by a small durable ledger
// (clanker-lane-claims.json in the contributors data directory, loaded at
// build and re-read under a file lock on every claim, renew and release), so
// a claim survives a hive restart and every process sharing that directory
// refuses the same holders (hivecommons/hive#25906). A lane row carries the
// record whenever one exists: claimed_by with a claim_expires_at in the
// future is a real holder, a past expiry is a stale record the next claim
// takes over — a worker can tell the two apart without attempting a claim. A
// caller that runs several workers behind one login sends its worker id as
// `instance` on every claim, renew and release: the holder becomes
// login#instance, so the registry serializes the fleet's workers, not just
// its logins.

const (
	// clankerLaneClaimTTL is the fallback claim lifetime, used when the hive
	// config does not set hub.clanker_lane_claim_ttl_s (and by tests that
	// build a store directly). It is the reviewer farm's historical default;
	// a running hive resolves the live value through
	// clankerLaneClaimTTLFromConfig, which defaults to
	// config.DefaultClankerLaneClaimTTLS.
	clankerLaneClaimTTL = 30 * time.Minute
	// clankerLaneWorkDefaultLimit / MaxLimit bound one page, like the review
	// queue's own limits.
	clankerLaneWorkDefaultLimit = 50
	clankerLaneWorkMaxLimit     = 200
	// clankerLaneMaxClaims bounds the in-memory claim map so a misbehaving
	// caller cannot grow it without limit. Least-recently renewed claims are
	// dropped first.
	clankerLaneMaxClaims = 4096
	// clankerLaneReleaseLogMax bounds the release audit the lane keeps so a
	// release reason is recorded (and readable) instead of vanishing with the
	// claim record. Only the newest records are kept.
	clankerLaneReleaseLogMax = 256
	// clankerLaneSettleWindow is how long an item released AFTER A PUSH stays
	// out of the lane. CI and review own the item from that push until the
	// next failure or verdict, so re-offering it to the same holder on the
	// very next poll would put the relay back on work it just handed off. The
	// window is a backstop: a head that moves (a real new CI failure) clears
	// the settlement immediately, and the window only matters when no head
	// moves at all.
	clankerLaneSettleWindow = 15 * time.Minute
)

// Lane item sources. An issue lane offers all three classes of the unclaimed
// set (see unclaimed_order.go), tagged so an operator can tell them apart.
const (
	// clankerLaneSourceIssue is an actionable issue in the role's lane.
	clankerLaneSourceIssue = string(clankerLaneIssues)
	// clankerLaneSourceFixCI is a PR that failed CI (fixqueue).
	clankerLaneSourceFixCI = "fix_ci"
	// clankerLaneSourceFixReview is a PR whose reviewer asked for changes.
	clankerLaneSourceFixReview = "fix_review"
	// clankerLaneSourceRework is an author-owned PR returned to a contributor
	// at stage/072 that the fix queue never carried
	// (contribute_author_owned_lane.go).
	clankerLaneSourceRework = "rework_author_owned"
)

// Release outcomes/reasons the lane records. They are the relay's own words
// about how a task ended; the hive does not re-derive a result from them.
const (
	// clankerLaneReleaseHeadPushed is a release after the agent pushed a head:
	// the item goes to CI/review and is settled until its head moves.
	clankerLaneReleaseHeadPushed = "head_pushed"
	// clankerLaneReleaseNoHead is a release of a task that finished without a
	// head: it is recorded and the item is offered again, never held.
	clankerLaneReleaseNoHead = "no_head"
	// clankerLaneReleaseHeadUnknown is the end-of-turn case where the forge
	// could not be read: the claim is released anyway, the reason is recorded,
	// and there is no retry loop.
	clankerLaneReleaseHeadUnknown = "head_unknown"
	// clankerLaneReleaseHolderAbsent is a claim the sweep gave up because its
	// holder has no live presence: neither a relay heartbeat nor an unexpired
	// worker-presence row. The item was not being worked, so it goes back on
	// offer instead of withholding the lane until the claim TTL lapses
	// (hivecommons/hive#25724).
	clankerLaneReleaseHolderAbsent = "holder_not_live"
)

// clankerLaneSettlement is the post-push suppression of one lane item.
type clankerLaneSettlement struct {
	HeadSHA string    `json:"head_sha,omitempty"`
	Holder  string    `json:"holder"`
	Until   time.Time `json:"until"`
}

// clankerLaneReleaseRecord is one recorded release. It outlives the claim it
// released, so a task that ended without a head is evidence on the board
// rather than a silent disappearance.
type clankerLaneReleaseRecord struct {
	Role    string    `json:"role"`
	Repo    string    `json:"repo"`
	Number  int       `json:"number"`
	Holder  string    `json:"holder"`
	Outcome string    `json:"outcome,omitempty"`
	Reason  string    `json:"reason,omitempty"`
	HeadSHA string    `json:"head_sha,omitempty"`
	At      time.Time `json:"at"`
}

// clankerLaneClaim is the ONE claim record shape every role's lane uses.
type clankerLaneClaim struct {
	Role      string    `json:"role"`
	Repo      string    `json:"repo"`
	Number    int       `json:"number"`
	Source    string    `json:"source"`
	ClaimKey  string    `json:"claim_key"`
	Holder    string    `json:"holder"`
	ClaimedAt time.Time `json:"claimed_at"`
	ExpiresAt time.Time `json:"expires_at"`
	RenewedAt time.Time `json:"renewed_at,omitempty"`
	// HeadSHA is the head a pull request carried when the claim was taken
	// (bindClaimHead). A turn released without a head is counted against it
	// (clanker_lane_no_progress.go). Empty for an issue.
	HeadSHA string `json:"head_sha,omitempty"`
	// ReviewHeadSHA is the head a review claim was taken at, so a renewal can
	// tell that a new commit replaced it. It is kept apart from HeadSHA, which
	// makes a turn count against the no-progress cap: a review never does.
	ReviewHeadSHA string `json:"review_head_sha,omitempty"`
	// ConflictOnly is the conflict reason the claim was granted on when that
	// was the pull request's only defect (contribute_lane_conflict_reason.go).
	ConflictOnly string `json:"conflict_only,omitempty"`
}

// clankerRoleWorkItem is one offerable item on a role's lane, carrying the
// claim record when it is held.
type clankerRoleWorkItem struct {
	Source  string `json:"source"`
	Role    string `json:"role"`
	Repo    string `json:"repo"`
	Number  int    `json:"number"`
	HeadSHA string `json:"head_sha,omitempty"`
	// ItemID, ItemType, Revision and Ask are set on an item that asks a person
	// (your_turn_lane.go): what a recommendation on it must name, and why it
	// asks. ItemID and Revision are opaque text.
	ItemID   string `json:"item_id,omitempty"`
	ItemType string `json:"item_type,omitempty"`
	Revision string `json:"revision,omitempty"`
	Ask      string `json:"ask,omitempty"`
	Title    string `json:"title,omitempty"`
	URL      string `json:"url,omitempty"`
	Lane     string `json:"lane,omitempty"`
	Author   string `json:"author,omitempty"`
	ClaimKey string `json:"claim_key"`
	// CIState, FailingChecks, FailingCheckRunIDs, ChecksURL and Labels are
	// populated only on the CI lane (clankerLaneCIQueue). They are the detail
	// a CI worker needs to start: which checks are red on this exact head,
	// the run id that pins one triage, and a log link that survives a run id
	// not being kept. Stage is set on the CI lane and on an author-owned
	// rework item (clankerLaneSourceRework), so a worker sees the stage label
	// it must not collide with.
	CIState            string   `json:"ci_state,omitempty"`
	FailingChecks      []string `json:"failing_checks,omitempty"`
	FailingCheckRunIDs []int64  `json:"failing_check_run_ids,omitempty"`
	ChecksURL          string   `json:"checks_url,omitempty"`
	Labels             []string `json:"labels,omitempty"`
	Stage              string   `json:"stage,omitempty"`
	// Held marks a CI item that is hold-gated (it came from the snapshot's
	// held list, hivecommons/hive#7438): its red can be repaired, but the
	// hold itself is a person's gate the worker must not lift.
	Held bool `json:"held,omitempty"`
	// FixReason, FailingReason, ReviewSummary, Conflicting, FromFork and
	// BranchWritable are the fixing lane's detail (stage-070 PRs,
	// fixing_lane_eligibility.go): what the fixer is being asked to repair
	// (a machine code and the one-line words), what the reviewer asked for,
	// whether a rebase is part of the work, and whether the hive can push
	// the branch at all. Only a fixing-lane row carries them; BranchWritable
	// is omitted (false) on every other item, and the lane never offers a
	// row whose branch it cannot push.
	FixReason      string `json:"fix_reason,omitempty"`
	FailingReason  string `json:"failing_reason,omitempty"`
	ReviewSummary  string `json:"review_summary,omitempty"`
	Conflicting    bool   `json:"conflicting,omitempty"`
	FromFork       bool   `json:"from_fork,omitempty"`
	BranchWritable bool   `json:"branch_writable,omitempty"`
	// FixerQueueStatus is the hive fix dispatcher's standing on a CI item:
	// the position and count ahead when the hive has queued its own fix but
	// not yet kicked it, so a worker knows the hive also intends to take it.
	// A PR the hive fixer is ALREADY on is not offered at all.
	governor.FixerQueueStatus
	// EndUser marks an actionable issue an end user opened. It is the first
	// key of the lane's offer order (unclaimed_order.go).
	EndUser bool `json:"end_user,omitempty"`
	// AgeMinutes is the item's age for the offer order: the issue's
	// enumerated age, or a PR's creation age.
	AgeMinutes int `json:"age_minutes,omitempty"`
	// PriorityTier, PriorityLabel and PriorityRank are the issue priority
	// keys, reused from github.ActionableIssueRank (unclaimed_order.go). A
	// fix-queue PR carries prPriorityTier and no label; a board-derived row
	// carries the repo's own classification of its author and labels.
	PriorityTier  int  `json:"priority_tier,omitempty"`
	PriorityLabel bool `json:"priority_label,omitempty"`
	PriorityRank  int  `json:"priority_rank,omitempty"`
	// Priority marks a priority item (hub.priority_items,
	// hivecommons/hive#26224): starred by a user whose role counts, an
	// end-user customer's issue, a high-priority label, or one a blocked
	// item waits for. Which: "starred", "end_user", "high_priority", "unblocks".
	// The lane lists priority items first (priority_items.go); the mark moves
	// an item up the list and never makes a withheld item offerable.
	Priority        bool     `json:"priority,omitempty"`
	PriorityReasons []string `json:"priority_reasons,omitempty"`
	// MergeTrainNoRebase is true on a pull request that is a member of a
	// merge train, not its front, and has a defect of its own: it may be
	// fixed, but its branch must not be rebased or updated before its turn.
	// A member offered with only its base to fix (a priority item, or one
	// past the longest wait) is not marked. MergeTrainNote says where
	// it stands (merge_train_handout.go, hivecommons/hive#26263).
	MergeTrainNoRebase bool   `json:"merge_train_no_rebase,omitempty"`
	MergeTrainNote     string `json:"merge_train_note,omitempty"`
	// priorityLabels are the item's forge labels as the lane build knew
	// them, kept only to classify the item; they are not served.
	priorityLabels []string
	// offerOverdue marks a rework row the lane offers whose offer limit has
	// passed with no worker on it: the take is due, so the lane hands the
	// row out first (arrangeLanePriority, hivecommons/hive#27710). It is
	// not served; the priority_reasons entry it becomes is.
	offerOverdue bool
	// OwnerDirection is the standing owner direction on an issue-lane item
	// (github.Issue.UnparkDecision: the text of the newest accepted
	// `/hive decision` / `/hive approve`), so a worker reading the lane
	// follows it; empty when the issue carries none
	// (hivecommons/hive#25980).
	OwnerDirection string `json:"owner_direction,omitempty"`
	// RemainderAsk is the job on an issue merged pull requests already did part
	// of; the title starts with it.
	RemainderAsk string `json:"remainder_ask,omitempty"`
	// ClaimedBy / ClaimExpiresAt name the ledger's claim record for the item.
	// A future ClaimExpiresAt is a live holder (the item is not offered to
	// this caller); a past one is a lapsed record not yet pruned — the item
	// is takeable. The next claim, renew or release of ANY item prunes it.
	ClaimedBy      string    `json:"claimed_by,omitempty"`
	ClaimedSince   time.Time `json:"claimed_since,omitzero"`
	ClaimExpiresAt time.Time `json:"claim_expires_at,omitzero"`
	// fixingRow marks a row the board's stage-070 fixing set offered
	// (clankerFixingLaneItems). Its claim is exclusive per pull request across
	// roles (ClaimFixingExclusive), so the page names whoever holds the PR in
	// ANY fixing role, not only the caller's own (issueLanePage). Never
	// serialised: it is the hive's note to itself, carried through the shared
	// lane snapshot.
	fixingRow bool
	// HiveAuthored marks a rework row whose pull request the hive opened
	// itself (contribute.hive_authored_rework, hivecommons/hive#26253): any
	// worker that holds the role and can push the branch may take it,
	// whoever opened it.
	HiveAuthored bool `json:"hive_authored,omitempty"`
	// BaseOnly marks rework whose only problem is its base (a conflict or
	// needs-rebase, no failing check, no changes requested). The shared
	// order offers it after rework with a defect of its own
	// (contribute.rework_base_only_last).
	BaseOnly bool `json:"base_only,omitempty"`
	// RebaseOnly marks a pull request that waits on a decision and is offered
	// for its conflict alone; the title starts with the ask.
	RebaseOnly bool `json:"rebase_only,omitempty"`
	// CIOnly is the same for its red checks alone (hub.simple_parked_fix).
	CIOnly bool `json:"ci_only,omitempty"`
	// FinishDraft marks the hive's own draft that nothing has moved for
	// hub.pr_wait_own_draft_idle: the job is to finish it and mark it ready,
	// or to close it when its work is already merged; the title starts with
	// the ask (hivecommons/hive#27329).
	FinishDraft bool `json:"finish_draft,omitempty"`
	// residentFixer marks a row whose claimed_by is the hive's resident
	// fixer (markResidentFixerHolders), so a relay's idle answer can name
	// that reason apart from another worker's claim. Never serialised.
	residentFixer bool
	// reworkAsk is what the row's current head needs repaired (laneReworkAsk),
	// for a hand-out whose recorded stage reason names only a wait. Never
	// serialised.
	reworkAsk string
}

// clankerRoleWorkWithheld is one lane item the hive withholds from offer and
// why. Measured live (2026-12-20, on a hosted hive): the issue lane
// reported its RAW size, so a scanner role advertised a claimed issue and an
// issue covered by an open PR as offerable work, the cluster autoscaler kept
// scanner replicas up for them, and the dispatcher then refused both - the
// lane's "2 items" was a claim the rest of the hive did not back.
//
// Reason is the ONE admission ladder's code (contribute_offerability.go) and
// Filtered the task_unavailable.filtered key the relay already prints for the
// same refusal ("claimed_by_pr", "excluded", "in_flight", "cooldown", ...),
// so a relay renders the same sentence it prints when a ready is refused.
// Short is the scannable phrase an operator reads on a row ("covered by
// #152", "tracker", "claimed by @Karibhou").
type clankerRoleWorkWithheld struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Title  string `json:"title,omitempty"`
	URL    string `json:"url,omitempty"`
	// Reason is the refusal code. For an issue-lane row it is the admission
	// ladder's code (open_pr_claim, tracker, in_flight, cooldown,
	// disabled_repo, ...), the same vocabulary the Withheld panel and
	// withheldReasonLabel carry. For a stage-070 fixing PR it is the fixing
	// lane's own `fixing_*` code (fixing_shared_ci_incident,
	// fixing_fork_not_pushable, fixing_author_engaged, fixing_human_author,
	// fixing_already_taken, fixing_no_fixable_signal, ...), which describes a PR's remediation, not
	// an issue claim; those rows carry their own Short/Detail, so a client
	// must not assume one vocabulary across every source.
	Reason string `json:"reason"`
	// Filtered is the task_unavailable.filtered key for the same refusal -
	// the string a relay already knows how to print.
	Filtered string `json:"filtered"`
	// Short is the one-scan phrase: "covered by #152", "tracker",
	// "claimed by @Karibhou".
	Short string `json:"short,omitempty"`
	// Detail is the one-line English for the refusal: the ladder's for its own
	// codes, the lane vocabulary's (laneWithheldReasons) for the lane's.
	Detail string `json:"detail,omitempty"`
	// ClaimURL / ClaimAuthor name the pull request behind an open-PR refusal;
	// ClaimedBy names the holder behind an issue-claim or in-flight refusal;
	// CooldownUntil (RFC3339) is when a cooldown refusal lapses.
	ClaimURL      string `json:"claim_url,omitempty"`
	ClaimAuthor   string `json:"claim_author,omitempty"`
	ClaimedBy     string `json:"claimed_by,omitempty"`
	CooldownUntil string `json:"cooldown_until,omitempty"`
}

// clankerRoleWorkResponse is the lane page.
type clankerRoleWorkResponse struct {
	// Waited is true when an empty adjudicator listing was held open for the
	// next item (wait=<seconds>): the worker may ask again at once.
	Waited      bool            `json:"waited,omitempty"`
	GeneratedAt time.Time       `json:"generated_at"`
	Role        string          `json:"role"`
	Lane        clankerLaneKind `json:"lane"`
	Source      string          `json:"source,omitempty"`
	Reason      string          `json:"reason,omitempty"`
	Limit       int             `json:"limit"`
	// Total is the RAW lane size: offerable plus withheld. Kept for
	// callers that read the old field; the two numbers below say the same
	// thing by name.
	Total int `json:"total"`
	// LaneTotal is the whole lane: offerable items plus withheld rows.
	LaneTotal int `json:"lane_total"`
	// OfferableTotal is how many items the dispatcher would actually hand
	// out - the number a queue-depth autoscaler may scale on.
	OfferableTotal int `json:"offerable_total"`
	// ActionableTotal is how many issues the board counts as actionable -
	// the same sum of len(repo.ActionableIssues) the health/status surfaces
	// report. On the issue lane every one of them appears in Items or
	// Withheld, so the pair reads honestly: "10 actionable, 0 offerable" is
	// a lane that refuses all ten, not ten claimable items. Fix-queue pull
	// requests are offered in Items too but are not board rows, so
	// OfferableTotal and LaneTotal count them and ActionableTotal does not.
	ActionableTotal int `json:"actionable_total"`
	// Withheld are the lane items the ONE admission ladder refuses, each with
	// its reason. Nothing in the lane is silently dropped: on the issue lane
	// every actionable row is in Items or Withheld, and actionable_total counts
	// every row even past this array's 200-row page cap.
	Withheld []clankerRoleWorkWithheld `json:"withheld"`
	// ClaimTTLS is how long a claim taken from this lane lasts without
	// renewal, so a worker renews at a third of it instead of assuming the
	// value the hive was built with. It is read from the claim store itself
	// (clankerLaneClaimStore.claimTTL), so it is the same number the claim
	// and renew endpoints apply, including after a hive.yaml hot reload.
	ClaimTTLS int `json:"claim_ttl_s"`
	// Capacity is how many items of this role ONE of the caller's worker
	// instances may hold at once. A relay that advertises subagent fan-out
	// (its auth_response capabilities.parallel_sessions, or
	// max_parallel_fixes beside the primary session) may hold several; a
	// relay that reports none holds one, and so does a farm worker. A grant's
	// max_runners separately bounds the caller's whole fleet of worker
	// instances together, on the claim endpoint.
	Capacity int                   `json:"capacity"`
	Items    []clankerRoleWorkItem `json:"items"`
	// Refusal is "producer_drain" and Drain carries the hold while Drain
	// mode is holding this role (its queue effect is `produces`): the lane
	// then offers nothing, whatever it contains, and Reason says until when
	// (hivecommons/hive#26131).
	Refusal string             `json:"refusal,omitempty"`
	Drain   *producerDrainInfo `json:"drain,omitempty"`
	// Cadence is the governor's decision for the role, present on the
	// cadence lane (clanker_cadence_lane.go): its effective cadence in the
	// current mode, whether a turn is due, when the next one is, and the
	// role's last turn. The lane's Refusal names the same decision's code
	// while it holds the role.
	Cadence *roleCadenceInfo `json:"cadence,omitempty"`
	// Snapshot staleness, set on the CI lane, which is served from the last
	// stored enumeration rather than a live forge read.
	clankerLaneSnapshotMeta
	// LaneSnapshotAt is when the shared snapshot an issue lane page was cut
	// from started building (clanker_lane_snapshot.go). The items and
	// withheld rows are as old as this; claimed_by and claim_expires_at are
	// read per request and are not. Absent on the review and CI lanes.
	LaneSnapshotAt time.Time `json:"lane_snapshot_at,omitzero"`
	// Rotation tells the caller where it stands in the contributor
	// round-robin on an issue lane (hivecommons/hive#26265) or the reviewer
	// lane (hivecommons/hive#26271): whose turn it is, whether this listing
	// registered the caller's worker as waiting, and how soon to list
	// again. Absent when the round-robin is off and on the CI lane.
	Rotation *clankerRoleWorkRotation `json:"rotation,omitempty"`
}

// clankerRoleClaimRequest is the body shared by claim / renew / release.
type clankerRoleClaimRequest struct {
	Role   string `json:"role"`
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	// Instance is the caller's worker instance (a reviewer-farm worker, a
	// scanner worker): the machine-unique id of ONE process claiming under the
	// caller's login. A farm runs many workers behind one shared GitHub login,
	// and the claim store keys ownership on the holder, so without the
	// instance every pod's claim arrives as the same holder and a second
	// worker's claim of the same item answers "renewed" instead of "held" —
	// both then run the same turn. With the instance, each worker is its own
	// holder for claim, renew and release, while the gate and the grant
	// lookup stay keyed on the login: the grant's max_runners caps the
	// login's whole fleet of instances together, and the relay fan-out
	// capacity bounds one instance. Optional: a caller that sends none keeps
	// today's one-holder-per-login behaviour.
	Instance string `json:"instance,omitempty"`
	// Model is the model the worker runs, on a claim: its place in
	// hub.contribute_model_preference. Optional; without it the worker comes
	// after every listed model. It admits and rejects nobody.
	Model   string `json:"model,omitempty"`
	Outcome string `json:"outcome,omitempty"`
	// Reason is the releasing relay's own account of how the task ended, on a
	// release: "head_pushed" when the agent pushed a head, "no_head" when it
	// finished without one, or any short free-form note. It is recorded, and
	// it is what makes a no-push release visible on the board.
	Reason string `json:"reason,omitempty"`
	// NextStep is the one action a maintainer must take, required with the
	// adjudication outcome hand-off (clanker_adjudication_lane.go).
	NextStep string `json:"next_step,omitempty"`
	// HeadSHA is the head the agent pushed, on a release. It is the identity
	// the settlement compares against: a different head on the item (a real
	// new CI failure) clears the settlement and re-offers it.
	HeadSHA string `json:"head_sha,omitempty"`
	// SupersededBy names the merged pull request that carries this pull
	// request's change ("owner/repo#123", "#123" or its URL), on a release
	// whose outcome is "superseded" (clanker_lane_no_work.go). The hive
	// verifies it; it never closes on this field alone.
	SupersededBy string `json:"superseded_by,omitempty"`
	// IssuesFiled / IssuesVerified are the cadence lane's turn accounting
	// (clanker_cadence_lane.go): how many issues the released turn filed and
	// verified, recorded on the role's turn record. Every other lane ignores
	// them.
	IssuesFiled    int `json:"issues_filed,omitempty"`
	IssuesVerified int `json:"issues_verified,omitempty"`
	// Issues names the filed issues, as owner/repo#number, for the roster.
	Issues []string `json:"issues,omitempty"`
}

// clankerLaneClaimStore is the per-server in-memory claim registry. One item
// goes to one worker: Claim refuses an item held by a different live holder and
// names them; Renew moves only the caller's own expiry; Release frees it.
//
// The claim lifetime is the ONLY bound on how long a dead holder can keep an
// item away from every other worker, so it is configurable. ttlSource, when
// set, is consulted on every claim and renew: the server points it at the
// live hive config (hub.clanker_lane_claim_ttl_s), which hive.yaml hot reload
// replaces in place, so an edited value takes effect without a restart and the
// lane answer never advertises a number the store no longer applies. ttl is a
// fixed lifetime for a store built directly (newClankerLaneClaimStoreWithTTL).
type clankerLaneClaimStore struct {
	// fixerExclusionMu makes "one PR, one fixer" atomic across the two
	// channels that hand out PR fix work: a role-work lane claim and a fix
	// queue dispatch each decide under it, so neither can be granted while
	// the other is being written. It is taken BEFORE mu, never under it
	// (fixer_exclusivity.go carries the whole lock order,
	// hivecommons/hive#25978).
	fixerExclusionMu sync.Mutex
	// adjudicationDeliveries holds the claim key of every adjudication
	// verdict being written to the forge right now
	// (beginAdjudicationDelivery, clanker_adjudication_lane.go).
	adjudicationDeliveries sync.Map
	// adjudicationClosed maps a pull request a forge read found closed to
	// when, so the adjudication lane drops it at once
	// (clanker_adjudication_ruling.go).
	adjudicationClosed sync.Map

	mu        sync.Mutex
	claims    map[string]clankerLaneClaim
	now       func() time.Time
	ttl       time.Duration
	ttlSource func() time.Duration
	// holderLive, when set, is the presence authority: a claim is in flight
	// only while its holder has live presence (a relay heartbeat through the
	// hub's Presence, or an unexpired worker-presence row for the holder's
	// role/instance, or a presence row naming THIS item in a non-terminal
	// state). nil keeps the historical TTL-only reading for a store built
	// directly (tests). A non-live claim is released on the next sweep so the
	// lane is offerable rather than withheld for a worker that is not there.
	holderLive func(role, holder, repo string, number int) bool
	// holderGrace is how long a claim is exempt from the presence test after
	// it was taken or renewed, before holderGraceEffective caps it. A worker
	// that has just claimed has not necessarily sent its first heartbeat yet;
	// presence can only refute a claim once the claim itself has outlived the
	// grace. The server wires this to the live presence window; zero means
	// judge immediately (a directly built store in a test).
	holderGrace time.Duration
	// startedAt is when this process came up (zero for a store built
	// directly: it has always been up), and bootGrace how long after it the absence of
	// presence proves nothing. Presence is in memory and process-local: it is
	// empty after a restart and never holds a sibling process's heartbeats,
	// while the claims are read back from the shared ledger. A holder is
	// therefore judged absent only by a process that has been up long enough
	// to have seen it (canJudgeHoldersLocked). bootGraceSource, when set, is
	// the live configured value (hub.clanker_lane_holder_boot_grace_s).
	startedAt       time.Time
	bootGrace       time.Duration
	bootGraceSource func() time.Duration
	// deadHolders counts, per item, the releases the hive made because the
	// holder vanished, with the instant the item may be claimed again: an
	// item that keeps killing its worker is backed off instead of being
	// re-offered every claim lifetime forever. Persisted with the claims.
	deadHolders map[string]clankerLaneDeadHolder
	// settled suppresses an item released after a push until its head moves
	// or settleWindow elapses, so the next poll cannot hand the same relay
	// the work it just pushed (CI/review own it in between).
	settled       map[string]clankerLaneSettlement
	settleWindow  time.Duration
	releaseLog    []clankerLaneReleaseRecord
	releaseLogMax int
	// noProgress counts, per lane item, the turns that ended without a new
	// head on the head they were claimed at; at noProgressCap the lane stops
	// offering that head (clanker_lane_no_progress.go). noProgressCapSource,
	// when set, is the live hub.clanker_lane_no_progress_cap.
	noProgress          map[string]clankerLaneNoProgress
	noProgressCap       int
	noProgressCapSource func() int
	// noWork holds the nothing-to-push outcomes fixers reported on pull
	// request heads (clanker_lane_no_work.go), keyed on the pull request. The
	// fix lanes withhold a head that carries one until the head moves.
	noWork map[string]clankerLaneNoWork
	// baseOffers are the times each pull request was offered to its author for
	// a base merge in the last day (clanker_lane_base_moved.go).
	baseOffers map[string][]time.Time
	// rulings holds the adjudication verdict delivered on each pull request's
	// head (clanker_adjudication_ruling.go). The adjudication lane withholds
	// a head that carries one.
	rulings map[string]clankerLaneRuling
	// recommendations holds the adjudicator's newest recommendation on each
	// item that asks a person (clanker_adjudication_recommendation.go).
	recommendations map[string]adjudication.Record
	// yourTurn is the finished board's list of what asks a person, and track
	// what became of the recommendations on it (your_turn_lane.go).
	yourTurn  atomic.Pointer[[]yourTurnRow]
	trackOnce sync.Once
	track     *adjudication.Track
	// tuneAt is when the self-tuning pass last ran (your_turn_lane.go,
	// hivecommons/hive#28821): at most once an hour, so a kind's threshold —
	// bounded to one step in 7 days — is walked and, in observe mode, logged
	// once, not once per board build.
	tuneAt atomic.Value // time.Time
	// path is the durable claim ledger's file (hivecommons/hive#25906): the
	// claims, settlements and release audit are persisted there, re-read on
	// every claim, renew and release under a file lock, so a restart (or a
	// second process sharing the directory) answers with the same holders.
	// Empty means the store is in memory only (a store built directly, or a
	// hive with no contributors data directory).
	path string
	// loadedModTime / loadedSize remember the last on-disk state read, so a
	// read-only operation only re-reads the file when another process
	// changed it (a lane page reads one record per item). loadedSize < 0
	// means the stat is unknown: always re-read.
	loadedModTime time.Time
	loadedSize    int64
	// lockHeld is true while this process holds the ledger's file lock;
	// persistLocked writes only then. Guarded by mu.
	lockHeld bool
	// laneSnapshots are the shared issue lane snapshots the listing is served
	// from (clanker_lane_snapshot.go). They have their own lock, never mu.
	laneSnapshots clankerLaneSnapshotCache
	// issueDispatchGate replaces the live forge read an issue-lane claim makes
	// (issueLaneCoverRefusal, hivecommons/hive#26157), in tests; nil means the
	// server's GitHub client. Set before the server serves, never after.
	issueDispatchGate func(ctx context.Context, repo string, number int) (string, error)
	// backoffOff reports that the dead-holder backoff does not apply (simple
	// workflow: only a live claim withholds an item); nil means it applies.
	backoffOff func() bool
	// parkedFixes are the heads whose automatic mechanical send-back was
	// logged (workflow_simple_rebase.go). It has its own lock.
	parkedFixes parkedFixLog
}

// claimTTL returns the lifetime a claim taken or renewed now gets: the live
// ttlSource value when there is one, else the fixed ttl, else the
// clankerLaneClaimTTL fallback (tests, or a server with no config).
func (st *clankerLaneClaimStore) claimTTL() time.Duration {
	if st == nil {
		return clankerLaneClaimTTL
	}
	if st.ttlSource != nil {
		if ttl := st.ttlSource(); ttl > 0 {
			return ttl
		}
	}
	if st.ttl > 0 {
		return st.ttl
	}
	return clankerLaneClaimTTL
}

func newClankerLaneClaimStore() *clankerLaneClaimStore {
	return &clankerLaneClaimStore{
		claims: map[string]clankerLaneClaim{},
		now:    time.Now,
		// settled is built on first release so a store that never releases
		// pays nothing for it.
		settled:       map[string]clankerLaneSettlement{},
		settleWindow:  clankerLaneSettleWindow,
		releaseLogMax: clankerLaneReleaseLogMax,
		deadHolders:   map[string]clankerLaneDeadHolder{},
	}
}

// newClankerLaneClaimStoreWithTTL builds a store whose claims live for ttl.
// A non-positive ttl keeps the fallback, so a hive with no configured value
// still behaves.
func newClankerLaneClaimStoreWithTTL(ttl time.Duration) *clankerLaneClaimStore {
	st := newClankerLaneClaimStore()
	if ttl > 0 {
		st.ttl = ttl
	}
	return st
}

// clankerLaneClaimTTLFromConfig resolves the claim lifetime from a hive
// config, applying the documented default and floor so a running server and a
// freshly loaded config agree without the caller repeating them.
func clankerLaneClaimTTLFromConfig(cfg *config.Config) time.Duration {
	if cfg == nil {
		return time.Duration(config.DefaultClankerLaneClaimTTLS) * time.Second
	}
	secs := cfg.HubView().ClankerLaneClaimTTLS
	if secs == 0 {
		secs = config.DefaultClankerLaneClaimTTLS
	}
	if secs < config.MinClankerLaneClaimTTLS {
		secs = config.MinClankerLaneClaimTTLS
	}
	return time.Duration(secs) * time.Second
}

// clankerLaneHolderBootGraceFromConfig resolves how long after process start a
// lane-claim holder's missing presence is not evidence that it is gone
// (hub.clanker_lane_holder_boot_grace_s), applying the documented default.
func clankerLaneHolderBootGraceFromConfig(cfg *config.Config) time.Duration {
	secs := config.DefaultClankerLaneHolderBootGraceS
	if cfg != nil && cfg.HubView().ClankerLaneHolderBootGraceS > 0 {
		secs = cfg.HubView().ClankerLaneHolderBootGraceS
	}
	return time.Duration(secs) * time.Second
}

// normalizeClankerLaneRepo canonicalizes an owner/name for claim keys: trimmed,
// lower case, no leading or trailing slash, and no repeated internal slashes.
// Two spellings of the same repository therefore share ONE claim, so the same
// item cannot be held twice under different spellings.
func normalizeClankerLaneRepo(repo string) string {
	repo = strings.ToLower(strings.TrimSpace(repo))
	repo = strings.Trim(repo, "/")
	for strings.Contains(repo, "//") {
		repo = strings.ReplaceAll(repo, "//", "/")
	}
	return repo
}

func clankerLaneClaimKey(role, repo string, number int) string {
	return normalizeAgentRole(role) + "\x00" + normalizeClankerLaneRepo(repo) + "#" + strconv.Itoa(number)
}

// pruneLocked drops expired claims and, if still over the cap, the
// least-recently-active ones.
func (st *clankerLaneClaimStore) pruneLocked(now time.Time) {
	for key, claim := range st.claims {
		if !now.Before(claim.ExpiresAt) {
			delete(st.claims, key)
		}
	}
	if len(st.claims) <= clankerLaneMaxClaims {
		return
	}
	keys := make([]string, 0, len(st.claims))
	for key := range st.claims {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		ci, cj := st.claims[keys[i]], st.claims[keys[j]]
		return lastActivity(ci).Before(lastActivity(cj))
	})
	for _, key := range keys[:len(keys)-clankerLaneMaxClaims] {
		delete(st.claims, key)
	}
}

func lastActivity(c clankerLaneClaim) time.Time {
	if !c.RenewedAt.IsZero() {
		return c.RenewedAt
	}
	return c.ClaimedAt
}

// claimInFlightLocked reports whether a claim is one a live worker holds. A
// claim is judged NOT in flight only when every one of these holds:
//
//   - there is a presence authority at all (a nil predicate keeps the
//     historical TTL-only reading);
//   - this process is in a position to have observed the holder
//     (canJudgeHoldersLocked: past the boot grace and up for a whole holder
//     grace);
//   - the claim's last renewal, read from the SHARED ledger, is older than the
//     holder grace. Renewing is itself proof of life: a holder that keeps its
//     heartbeat going is never judged by presence, whichever process serves
//     the renewals and whether or not it announces presence at all;
//   - the presence authority reads the holder absent.
//
// The caller holds st.mu.
func (st *clankerLaneClaimStore) claimInFlightLocked(now time.Time, claim clankerLaneClaim) bool {
	if st == nil || st.holderLive == nil {
		return true
	}
	if !st.canJudgeHoldersLocked(now) {
		return true
	}
	if grace := st.holderGraceEffective(); grace > 0 && now.Sub(lastActivity(claim)) < grace {
		return true
	}
	return st.holderLive(claim.Role, claim.Holder, claim.Repo, claim.Number)
}

// canJudgeHoldersLocked reports whether this process may read a holder's
// missing presence as evidence it is gone. Worker presence and relay
// heartbeats live in this process's memory only, so right after a start they
// are empty for every holder while the claims come back from the ledger:
// judging then would release every restored claim on the first poll after
// each upgrade and hand live work to a second worker. The process must have
// been up for the boot grace AND for a whole holder grace, so a holder that
// heartbeats at its normal cadence has had time to be seen here. The caller
// holds st.mu.
func (st *clankerLaneClaimStore) canJudgeHoldersLocked(now time.Time) bool {
	wait := st.bootGraceEffective()
	if grace := st.holderGraceEffective(); grace > wait {
		wait = grace
	}
	return now.Sub(st.startedAt) >= wait
}

// bootGraceEffective is the live boot grace: the configured source when there
// is one, else the fixed value (zero for a store built directly).
func (st *clankerLaneClaimStore) bootGraceEffective() time.Duration {
	if st.bootGraceSource != nil {
		if grace := st.bootGraceSource(); grace >= 0 {
			return grace
		}
	}
	return st.bootGrace
}

// holderGraceEffective is how long after a claim is taken or renewed it is
// exempt from the presence test: the presence window the server wired. It is
// deliberately NOT shortened to fit inside the claim TTL. An earlier revision
// capped it at half the TTL so the presence test would bind at the default
// 60 s TTL; a worker renews at a third of the TTL, so that cap released a
// LIVE holder after a single missed renewal whenever presence read absent.
// With a TTL shorter than the presence window the TTL is the bound on a dead
// holder, as it always was (pruneLocked), and the presence test only binds
// when an operator configures a TTL longer than the presence window.
func (st *clankerLaneClaimStore) holderGraceEffective() time.Duration {
	return st.holderGrace
}

// clankerLaneDeadHolder is the dead-holder history of one item, in the fix
// queue's vocabulary (fixqueue.Item): Attempts counts the releases the hive
// made because the item's holder vanished, NotBefore is when the item may be
// claimed again, and At is the last such release.
type clankerLaneDeadHolder struct {
	Attempts  int       `json:"attempts"`
	NotBefore time.Time `json:"not_before,omitzero"`
	At        time.Time `json:"at"`
}

const (
	// clankerLaneDeadHolderBackoffBase is the backoff booked on the SECOND
	// consecutive dead-holder release of one item; it doubles with each
	// further one. The first release books none: one worker dying (an evicted
	// pod, a dropped relay) is ordinary and the item should be re-offered at
	// once, but an item whose holder vanishes again and again is more likely
	// killing its workers than unlucky.
	clankerLaneDeadHolderBackoffBase = time.Minute
	// clankerLaneDeadHolderBackoffMax bounds the doubling.
	clankerLaneDeadHolderBackoffMax = 15 * time.Minute
	// clankerLaneDeadHolderForget is how long after the last dead-holder
	// release an item's count is kept. A holder's own release clears it at
	// once (somebody survived the item).
	clankerLaneDeadHolderForget = time.Hour
	// clankerLaneDeadHolderFreeAttempts is how many dead-holder releases of
	// one item are re-offered with no backoff.
	clankerLaneDeadHolderFreeAttempts = 1
	// clankerLaneStatusBackingOff is the claim refusal for an item in a
	// dead-holder backoff.
	clankerLaneStatusBackingOff = "backing_off"
)

// clankerLaneDeadHolderBackoff is the backoff after the attempts-th
// consecutive dead-holder release of one item.
func clankerLaneDeadHolderBackoff(attempts int) time.Duration {
	if attempts <= clankerLaneDeadHolderFreeAttempts {
		return 0
	}
	backoff := clankerLaneDeadHolderBackoffBase
	for i := clankerLaneDeadHolderFreeAttempts + 1; i < attempts; i++ {
		backoff *= 2
		if backoff >= clankerLaneDeadHolderBackoffMax {
			return clankerLaneDeadHolderBackoffMax
		}
	}
	return backoff
}

// noteDeadHolderLocked counts one dead-holder release of key and books the
// backoff. The caller holds st.mu.
func (st *clankerLaneClaimStore) noteDeadHolderLocked(now time.Time, key string) {
	if st.deadHolders == nil {
		st.deadHolders = map[string]clankerLaneDeadHolder{}
	}
	rec := st.deadHolders[key]
	if !rec.At.IsZero() && now.Sub(rec.At) >= clankerLaneDeadHolderForget {
		rec = clankerLaneDeadHolder{}
	}
	rec.Attempts++
	rec.At = now
	rec.NotBefore = now.Add(clankerLaneDeadHolderBackoff(rec.Attempts))
	st.deadHolders[key] = rec
}

// deadHolderBackoffLocked returns key's dead-holder record while its backoff
// is still running. The caller holds st.mu.
func (st *clankerLaneClaimStore) deadHolderBackoffLocked(now time.Time, key string) (clankerLaneDeadHolder, bool) {
	rec, ok := st.deadHolders[key]
	if !ok || !now.Before(rec.NotBefore) || (st.backoffOff != nil && st.backoffOff()) {
		return clankerLaneDeadHolder{}, false
	}
	return rec, true
}

// deadHolderBackoff is deadHolderBackoffLocked for a handler: the record
// behind a backing_off refusal, so the answer can say when to come back.
func (st *clankerLaneClaimStore) deadHolderBackoff(role, repo string, number int) (clankerLaneDeadHolder, bool) {
	if st == nil {
		return clankerLaneDeadHolder{}, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshIfChangedLocked()
	return st.deadHolderBackoffLocked(st.now(), clankerLaneClaimKey(role, repo, number))
}

// releaseDeadClaimLocked is the ONE path by which the hive itself gives a
// claim up - because its holder has no live presence
// (clankerLaneReleaseHolderAbsent) or because its item is gone
// (clankerLaneReleaseItemGone, clanker_lane_claims_gone.go). It drops the
// claim and records the release with its reason, so the lane audit explains
// why the claim ended. A vanished holder is counted against the item
// (noteDeadHolderLocked); a gone item is not, nothing about it failed. The
// caller holds st.mu and persists.
func (st *clankerLaneClaimStore) releaseDeadClaimLocked(now time.Time, key string, claim clankerLaneClaim, reason string) clankerLaneReleaseRecord {
	delete(st.claims, key)
	rec := clankerLaneReleaseRecord{
		Role: claim.Role, Repo: normalizeClankerLaneRepo(claim.Repo), Number: claim.Number,
		Holder: claim.Holder, Reason: reason, At: now,
	}
	if reason == clankerLaneReleaseHolderAbsent {
		st.noteDeadHolderLocked(now, key)
	}
	st.recordReleaseLocked(rec)
	return rec
}

// SweepStaleHolders releases the claims nobody is working: a claim whose
// holder has no live presence is not in flight (hivecommons/hive#25724), so
// it is returned to offer instead of withholding the item until its TTL. It
// returns the recorded releases, oldest first.
func (st *clankerLaneClaimStore) SweepStaleHolders(now time.Time) []clankerLaneReleaseRecord {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshIfChangedLocked()
	st.pruneLocked(now)
	if st.holderLive == nil {
		return nil
	}
	if !st.anyDeadClaimLocked(now, nil) {
		return nil
	}
	return st.releaseDeadClaimsLedgerLocked(now, nil)
}

// holderAbsentLocked is the dead-holder rule as a release decision for
// releaseClaimsLedgerLocked. The caller holds st.mu.
func (st *clankerLaneClaimStore) holderAbsentLocked(now time.Time, match func(key string, claim clankerLaneClaim) bool) func(string, clankerLaneClaim) (string, bool) {
	return func(key string, claim clankerLaneClaim) (string, bool) {
		if match != nil && !match(key, claim) {
			return "", false
		}
		return clankerLaneReleaseHolderAbsent, !st.claimInFlightLocked(now, claim)
	}
}

// anyDeadClaimLocked reports whether a held claim match accepts (nil accepts
// every claim) has a holder with no live presence. It mutates nothing, so a
// read path can ask it on the state refreshIfChangedLocked left. The caller
// holds st.mu.
func (st *clankerLaneClaimStore) anyDeadClaimLocked(now time.Time, match func(key string, claim clankerLaneClaim) bool) bool {
	for key, claim := range st.claims {
		if match != nil && !match(key, claim) {
			continue
		}
		if !st.claimInFlightLocked(now, claim) {
			return true
		}
	}
	return false
}

// releaseDeadClaimsLedgerLocked releases every claim match accepts (nil
// accepts every claim) whose holder has no live presence. See
// releaseClaimsLedgerLocked for the ledger contract. The caller holds st.mu
// and must NOT already hold the ledger lock.
func (st *clankerLaneClaimStore) releaseDeadClaimsLedgerLocked(now time.Time, match func(key string, claim clankerLaneClaim) bool) []clankerLaneReleaseRecord {
	return st.releaseClaimsLedgerLocked(now, st.holderAbsentLocked(now, match))
}

// releaseClaimsLedgerLocked releases every claim dead names, with the reason
// dead gives, as ONE ledger mutation: it takes the ledger's file lock, which
// re-reads the file, prunes, asks dead about each claim again on that fresh
// state and persists the releases. It is how a path that found a claim to
// give up WITHOUT the ledger lock (a lane read, a sweep's first look, a
// decision taken outside the store) releases it: a release left in memory
// only would be undone by the next re-read of the file and never reach a
// sibling process. When the lock cannot be taken the release stays
// process-local, exactly as a claim, renew or release does
// (lockLedgerLocked). The caller holds st.mu and must NOT already hold the
// ledger lock.
func (st *clankerLaneClaimStore) releaseClaimsLedgerLocked(now time.Time, dead func(key string, claim clankerLaneClaim) (reason string, release bool)) []clankerLaneReleaseRecord {
	unlockLedger := st.lockLedgerLocked()
	if unlockLedger != nil {
		defer unlockLedger()
	}
	st.pruneLocked(now)
	var out []clankerLaneReleaseRecord
	for key, claim := range st.claims {
		reason, release := dead(key, claim)
		if !release {
			continue
		}
		out = append(out, st.releaseDeadClaimLocked(now, key, claim, reason))
	}
	if len(out) > 0 {
		st.persistLocked()
	}
	return out
}

// Claim takes or renews the item for holder. It returns the record and the
// outcome ("claimed", "renewed" or "held") plus the blocking claim when the
// item belongs to someone else.
func (st *clankerLaneClaimStore) Claim(role, repo string, number int, source, holder string) (clankerLaneClaim, string, *clankerLaneClaim) {
	claim, status, blocked, _ := st.ClaimCapped(role, repo, number, source, holder, 0)
	return claim, status, blocked
}

// ClaimCapped is Claim with the holder's per-instance limit applied: when
// limit is positive and holder already holds limit live claims for role, the
// outcome is "at_cap" and nothing is taken. The count and the take happen
// under the one lock, so N racing claims from a login holding none cannot
// each observe room and all succeed. A renewal of an item the holder already
// has is never refused: it is not a new runner. The last result is the
// holder's live claim count for role after the call (the running figure a
// refusal reports).
func (st *clankerLaneClaimStore) ClaimCapped(role, repo string, number int, source, holder string, limit int) (clankerLaneClaim, string, *clankerLaneClaim, int) {
	claim, status, blocked, running, _ := st.ClaimFleetCapped(role, repo, number, source, holder, limit, "", 0)
	return claim, status, blocked, running
}

// ClaimFleetCapped is ClaimCapped plus the login-wide grant bound. The two
// limits answer two different operator questions:
//
//   - instanceLimit (the relay's advertised fan-out) caps ONE worker
//     instance: a farm worker works one item at a time, a relay with
//     subagents as many as it advertised. It counts the exact holder.
//   - loginLimit (the grant's max_runners), when positive, caps the claims
//     every worker instance of login holds TOGETHER: "how many may this
//     contributor run" is a question about the login, so a fleet of W
//     workers behind one login holds at most loginLimit items however many
//     instance strings it mints — the count cannot be reset by varying the
//     instance. Zero means the grant sets no cap, the documented default,
//     and only the per-instance bound applies.
//
// Both counts and the take happen under the one lock, so racing claims
// cannot each observe room. A renewal of an item the holder already has is
// never refused: it is not a new runner. The last two results are the
// running figure a refusal reports and whether it was the login-wide cap
// (not the instance limit) that refused.
func (st *clankerLaneClaimStore) ClaimFleetCapped(role, repo string, number int, source, holder string, instanceLimit int, login string, loginLimit int) (clankerLaneClaim, string, *clankerLaneClaim, int, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	unlockLedger := st.lockLedgerLocked()
	if unlockLedger != nil {
		defer unlockLedger()
	}
	return st.claimFleetCappedLocked(role, repo, number, source, holder, instanceLimit, login, loginLimit)
}

// claimFleetCappedLocked is ClaimFleetCapped's take, for a caller that already
// holds st.mu and the ledger lock (ClaimFleetCapped itself, and
// ClaimFixingExclusive, which decides its cross-role refusal under the same
// two locks so the check and the take are one step).
func (st *clankerLaneClaimStore) claimFleetCappedLocked(role, repo string, number int, source, holder string, instanceLimit int, login string, loginLimit int) (clankerLaneClaim, string, *clankerLaneClaim, int, bool) {
	now := st.now()
	st.pruneLocked(now)
	key := clankerLaneClaimKey(role, repo, number)
	normRole := normalizeAgentRole(role)
	if existing, ok := st.claims[key]; ok {
		if strings.EqualFold(existing.Holder, holder) {
			// The holder asking for its own item again IS its proof of life:
			// it is renewed, never judged by presence.
			existing.ExpiresAt = now.Add(st.claimTTL())
			existing.RenewedAt = now
			st.claims[key] = existing
			st.persistLocked()
			return existing, "renewed", nil, st.countByHolderLocked(normRole, holder), false
		}
		if st.claimInFlightLocked(now, existing) {
			blocked := existing
			return clankerLaneClaim{}, "held", &blocked, st.countByHolderLocked(normRole, holder), false
		}
		// The other holder is gone: the claim is not in flight, so a new
		// claimant may take it. Persisted here, under the ledger lock this
		// method already holds, because the take below can still be refused
		// (a cap, a dead-holder backoff): the release must reach the ledger
		// either way.
		st.releaseDeadClaimLocked(now, key, existing, clankerLaneReleaseHolderAbsent)
		st.persistLocked()
	}
	if _, backingOff := st.deadHolderBackoffLocked(now, key); backingOff {
		// The item's holders keep vanishing: it is not handed straight to the
		// next worker (clankerLaneDeadHolderBackoff).
		return clankerLaneClaim{}, clankerLaneStatusBackingOff, nil, st.countByHolderLocked(normRole, holder), false
	}
	running := st.countByHolderLocked(normRole, holder)
	if instanceLimit > 0 && running >= instanceLimit {
		return clankerLaneClaim{}, "at_cap", nil, running, false
	}
	fleet := st.countByLoginLocked(normRole, login)
	if loginLimit > 0 && fleet >= loginLimit {
		return clankerLaneClaim{}, "at_cap", nil, fleet, true
	}
	claim := clankerLaneClaim{
		Role:      normRole,
		Repo:      normalizeClankerLaneRepo(repo),
		Number:    number,
		Source:    source,
		ClaimKey:  key,
		Holder:    holder,
		ClaimedAt: now,
		ExpiresAt: now.Add(st.claimTTL()),
	}
	st.claims[key] = claim
	st.persistLocked()
	return claim, "claimed", nil, running + 1, false
}

// Renew moves only the caller's own claim's expiry; a claim held by someone
// else, or an expired one, is not renewed.
func (st *clankerLaneClaimStore) Renew(role, repo string, number int, holder string) (clankerLaneClaim, string, *clankerLaneClaim) {
	st.mu.Lock()
	defer st.mu.Unlock()
	unlockLedger := st.lockLedgerLocked()
	if unlockLedger != nil {
		defer unlockLedger()
	}
	now := st.now()
	st.pruneLocked(now)
	key := clankerLaneClaimKey(role, repo, number)
	existing, ok := st.claims[key]
	if !ok {
		return clankerLaneClaim{}, "not_held", nil
	}
	// No presence test here: a renewal by the holder is itself the proof of
	// life, and a renewal by anyone else changes nothing either way.
	if !strings.EqualFold(existing.Holder, holder) {
		blocked := existing
		return clankerLaneClaim{}, "held", &blocked
	}
	existing.ExpiresAt = now.Add(st.claimTTL())
	existing.RenewedAt = now
	st.claims[key] = existing
	st.persistLocked()
	return existing, "renewed", nil
}

// Release frees the caller's claim. "not_held" means there was nothing to
// release; "held" names the other holder. The safety rule is unchanged: a
// holder can only release its OWN claim.
func (st *clankerLaneClaimStore) Release(role, repo string, number int, holder string) (string, *clankerLaneClaim) {
	status, blocked, _ := st.ReleaseWithOutcome(role, repo, number, holder, "", "", "")
	return status, blocked
}

// ReleaseWithOutcome is Release plus the task's own result signal: outcome,
// the relay's reason and the head it pushed. The reason is recorded in the
// release log whatever it says, so a task that finished WITHOUT a head is
// visible instead of silently disappearing.
//
// A release that reports a pushed head ALSO settles the item: until that head
// moves or the settle window lapses, the lane does not offer it again. That is
// the "CI takes over" half of the contract — the item belongs to CI/review
// from the push to the next failure, not back to the relay that just pushed.
// A release with no head, an unrecognised reason, or a word that says no push
// is coming (clankerLaneReleaseSaysNoPush) is recorded but never settled, so
// the work is offered again on the next poll — a nothing-to-push report is a
// withhold the lane names and lifts on new information about the head
// (clanker_lane_no_work.go), not a settlement, which would drop the row
// silently.
//
// The last result reports whether the release was recorded and whether it
// settled the item.
func (st *clankerLaneClaimStore) ReleaseWithOutcome(role, repo string, number int, holder, outcome, reason, headSHA string) (string, *clankerLaneClaim, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	unlockLedger := st.lockLedgerLocked()
	if unlockLedger != nil {
		defer unlockLedger()
	}
	now := st.now()
	st.pruneLocked(now)
	key := clankerLaneClaimKey(role, repo, number)
	existing, ok := st.claims[key]
	if !ok {
		return "not_held", nil, false
	}
	// No presence test here: the holder releasing its own claim is alive, and
	// its release must be recorded (and settle the item) as its own.
	if !strings.EqualFold(existing.Holder, holder) {
		blocked := existing
		return "held", &blocked, false
	}
	delete(st.claims, key)
	// A holder that came back to release the item survived it: the item's
	// dead-holder count starts over.
	delete(st.deadHolders, key)
	headSHA = strings.TrimSpace(headSHA)
	reason = strings.TrimSpace(reason)
	// Any nothing-to-push word says the worker pushed nothing, whatever
	// head_sha a client sends beside it: it never settles
	// (hivecommons/hive#25999 review, which ruled not_writable; the same holds
	// for the outcome words the lane worker releases beside a head —
	// no_work_needed, superseded and blocked all describe a turn that ended
	// without a push, and a superseded report the forge check refuses must
	// stay on offer, not vanish for a settle window). The word is read from
	// the outcome as well as the reason, because the lane worker releases
	// these as the outcome with its sentence as the reason, and the head
	// beside them keys the nothing-to-push record, not a settlement.
	settled := reason == clankerLaneReleaseHeadPushed || (headSHA != "" && !clankerLaneReleaseSaysNoPush(reason) && !clankerLaneReleaseSaysNoPush(outcome))
	if settled {
		if st.settled == nil {
			st.settled = map[string]clankerLaneSettlement{}
		}
		window := st.settleWindow
		if window <= 0 {
			window = clankerLaneSettleWindow
		}
		st.settled[key] = clankerLaneSettlement{HeadSHA: headSHA, Holder: holder, Until: now.Add(window)}
		// The item just left the lane: the releasing worker's next poll must
		// not read it back from a snapshot built before the push.
		st.laneSnapshots.invalidate()
	}
	st.noteReleaseLocked(key, existing, outcome, reason, settled, now)
	st.recordReleaseLocked(clankerLaneReleaseRecord{
		Role: normalizeAgentRole(role), Repo: normalizeClankerLaneRepo(repo), Number: number,
		Holder: holder, Outcome: strings.TrimSpace(outcome), Reason: reason, HeadSHA: headSHA, At: now,
	})
	st.persistLocked()
	return "released", nil, settled
}

// clankerLaneReleaseSaysNoPush reports whether word is a spelling that says no
// push is coming: the relay's three reasons (the turn ended without a head,
// the forge could not be read to say, the branch cannot be written) and the
// lane worker's four outcome words (not_writable, no_work_needed, superseded,
// blocked). The worker's not_writable is spelled exactly like the relay's
// branch-cannot-be-written reason (clankerLaneReleaseNotWritable), so that one
// case covers both fields. Whichever field of a release carries one, the head
// beside it belongs to a nothing-to-push record — a withhold the lane names
// and lifts on new information about the head — never to a settlement, which
// drops the row from the lane with no reason shown until the settle window
// lapses.
func clankerLaneReleaseSaysNoPush(word string) bool {
	switch strings.TrimSpace(word) {
	case clankerLaneReleaseNoHead, clankerLaneReleaseHeadUnknown, clankerLaneReleaseNotWritable,
		clankerLaneOutcomeNoWorkNeeded, clankerLaneOutcomeSuperseded, clankerLaneOutcomeBlocked:
		return true
	}
	return false
}

// recordReleaseLocked appends one release record, keeping the newest
// releaseLogMax entries.
func (st *clankerLaneClaimStore) recordReleaseLocked(rec clankerLaneReleaseRecord) {
	st.releaseLog = append(st.releaseLog, rec)
	limit := st.releaseLogMax
	if limit <= 0 {
		limit = clankerLaneReleaseLogMax
	}
	if len(st.releaseLog) > limit {
		st.releaseLog = append([]clankerLaneReleaseRecord(nil), st.releaseLog[len(st.releaseLog)-limit:]...)
	}
}

// Releases returns a copy of the recorded releases, oldest first. It is how a
// test (and an operator reading the lane audit) sees the reason a task ended
// after its claim record is gone.
func (st *clankerLaneClaimStore) Releases() []clankerLaneReleaseRecord {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshIfChangedLocked()
	return append([]clankerLaneReleaseRecord(nil), st.releaseLog...)
}

// settledAtHeadAnyRole reports whether ANY role's lane still owns repo#number
// after a push at currentHead. The board captions an author-owned rework row
// without a role, so it asks the role-agnostic question: if one role's
// released-after-push settlement is live for this head, the item is not on
// offer to a worker in practice, and the caption must not claim it is
// (hivecommons/hive#25844 review).
func (st *clankerLaneClaimStore) settledAtHeadAnyRole(repo string, number int, currentHead string) bool {
	if st == nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshIfChangedLocked()
	now := st.now()
	for key, s := range st.settled {
		_, item, ok := strings.Cut(key, "\x00")
		if !ok {
			continue
		}
		itemRepo, numText, ok := strings.Cut(item, "#")
		if !ok {
			continue
		}
		n, err := strconv.Atoi(numText)
		if err != nil || n != number || !laneRepoMatches(itemRepo, normalizeClankerLaneRepo(repo)) {
			continue
		}
		if !now.Before(s.Until) {
			delete(st.settled, key)
			continue
		}
		currentHead = strings.TrimSpace(currentHead)
		if s.HeadSHA != "" && currentHead != "" && !strings.EqualFold(s.HeadSHA, currentHead) {
			delete(st.settled, key)
			continue
		}
		return true
	}
	return false
}

// settledFor reports whether the item is still owned by CI/review after a
// push. currentHead is the head the item carries NOW: a different head means a
// real new change happened, so the settlement is cleared and the item is
// offerable again. An unknown current head keeps the settlement (the item is
// a PR whose head could not be read; silence is not evidence of new work).
func (st *clankerLaneClaimStore) settledFor(role, repo string, number int, currentHead string) bool {
	if st == nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshIfChangedLocked()
	now := st.now()
	key := clankerLaneClaimKey(role, repo, number)
	s, ok := st.settled[key]
	if !ok {
		return false
	}
	if !now.Before(s.Until) {
		delete(st.settled, key)
		return false
	}
	currentHead = strings.TrimSpace(currentHead)
	if s.HeadSHA != "" && currentHead != "" && !strings.EqualFold(s.HeadSHA, currentHead) {
		delete(st.settled, key)
		return false
	}
	return true
}

// CountByHolder counts the live claims holder holds for role. A runner takes
// one item at a time, so this is the role-work surface's reading of "how many
// runners of this role this login has working": anything above it is a login
// holding more concurrent role work than its grant permits.
func (st *clankerLaneClaimStore) CountByHolder(role, holder string) int {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshIfChangedLocked()
	st.pruneLocked(st.now())
	return st.countByHolderLocked(normalizeAgentRole(role), holder)
}

// CountByLogin counts the live claims of role held by every worker instance of
// login together: the figure a grant's max_runners bounds.
func (st *clankerLaneClaimStore) CountByLogin(role, login string) int {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshIfChangedLocked()
	st.pruneLocked(st.now())
	return st.countByLoginLocked(normalizeAgentRole(role), login)
}

// countByHolderLocked is CountByHolder with st.mu held and role already
// normalized, so ClaimCapped can count and take under the one lock.
func (st *clankerLaneClaimStore) countByHolderLocked(role, holder string) int {
	now := st.now()
	n := 0
	for _, claim := range st.claims {
		if claim.Role == role && strings.EqualFold(claim.Holder, holder) && st.claimInFlightLocked(now, claim) {
			n++
		}
	}
	return n
}

// countByLoginLocked counts the live claims every worker instance of login
// holds for role — the bare-login holder plus each "login#instance" one — so
// the grant's max_runners bounds the login's whole fleet, not each worker
// separately. Callers hold st.mu.
func (st *clankerLaneClaimStore) countByLoginLocked(role, login string) int {
	if login == "" {
		return 0
	}
	now := st.now()
	n := 0
	for _, claim := range st.claims {
		if claim.Role == role && holderBelongsToLogin(claim.Holder, login) && st.claimInFlightLocked(now, claim) {
			n++
		}
	}
	return n
}

// holderBelongsToLogin reports whether holder is login itself or one of
// login's worker instances ("login#instance"). Holders are always composed
// server-side from the verified login, and the instance half is restricted to
// letters, digits, dots, underscores and dashes, so the first '#' ends the
// login and the split cannot be spoofed by an instance string.
func holderBelongsToLogin(holder, login string) bool {
	if strings.EqualFold(holder, login) {
		return true
	}
	if i := strings.Index(holder, "#"); i >= 0 {
		return strings.EqualFold(holder[:i], login)
	}
	return false
}

// liveClaim returns the claim for the item when a live one exists, and clears
// an expired one.
func (st *clankerLaneClaimStore) liveClaim(role, repo string, number int) (clankerLaneClaim, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshIfChangedLocked()
	now := st.now()
	st.pruneLocked(now)
	key := clankerLaneClaimKey(role, repo, number)
	claim, ok := st.claims[key]
	if !ok {
		return clankerLaneClaim{}, false
	}
	if !st.claimInFlightLocked(now, claim) {
		// A release is a ledger mutation: redo the judgement under the
		// ledger lock, on the file's current state, and persist it. The
		// re-read may show the item was taken again by a live holder.
		st.releaseDeadClaimsLedgerLocked(now, func(k string, _ clankerLaneClaim) bool { return k == key })
		claim, ok = st.claims[key]
		if !ok || !st.claimInFlightLocked(now, claim) {
			return clankerLaneClaim{}, false
		}
	}
	return claim, true
}

// claimRecord returns the ledger's claim record for the item whenever one
// exists — live or lapsed. It is what a lane row reports
// (claimed_by / claim_expires_at, hivecommons/hive#25906): a record with a
// future expiry names a real holder, and a record with a past expiry is the
// STALE holder a worker can see past without attempting a claim — the claim
// take prunes the lapsed record first, so the item is takeable exactly when
// claim_expires_at has passed. liveClaim answers the stricter liveness
// question; this one answers "what does the ledger say".
func (st *clankerLaneClaimStore) claimRecord(role, repo string, number int) (clankerLaneClaim, bool) {
	if st == nil {
		return clankerLaneClaim{}, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshIfChangedLocked()
	claim, ok := st.claims[clankerLaneClaimKey(role, repo, number)]
	return claim, ok
}

// liveClaimForItem returns the live claim on repo#number across every role
// and instance, or ok=false when none exists. It is the lane's own
// claimed_by read for the stage tracker (hivecommons/hive#25460): a scanner
// claim on a PR the board still called "waiting on its author" is the
// evidence the row was missing. When several roles hold the same number the
// most recently active claim wins, so the holder named is the one still
// working. repo may be short or qualified, the same latitude laneRepoMatches
// gives the claim endpoint.
func (st *clankerLaneClaimStore) liveClaimForItem(repo string, number int) (clankerLaneClaim, bool) {
	if st == nil || number <= 0 {
		return clankerLaneClaim{}, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshIfChangedLocked()
	st.pruneLocked(st.now())
	want := normalizeClankerLaneRepo(repo)
	var best clankerLaneClaim
	found := false
	for _, claim := range st.claims {
		if claim.Number != number || !laneRepoMatches(claim.Repo, want) {
			continue
		}
		if claim.Source == string(clankerLaneYourTurn) {
			continue // read for a recommendation, held by nobody
		}
		if !found || lastActivity(claim).After(lastActivity(best)) {
			best, found = claim, true
		}
	}
	return best, found
}

// liveReviewClaims returns the live REVIEW-lane claims held on one PR,
// across every role (a review-lane role's Source is the lane kind the claim
// was taken from, so a CI-lane or issue-lane claim on the same number never
// reads as a review). repo may be short or qualified, the same latitude
// laneRepoMatches gives the claim endpoint. It is how the stage tracker
// learns a PR a Clanker reviewer claimed is being worked: the claim is the
// only record of that before the first verdict lands.
func (st *clankerLaneClaimStore) liveReviewClaims(repo string, number int) []clankerLaneClaim {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshIfChangedLocked()
	now := st.now()
	st.pruneLocked(now)
	want := normalizeClankerLaneRepo(repo)
	onThisPR := func(_ string, claim clankerLaneClaim) bool {
		return claim.Number == number && claim.Source == string(clankerLaneReviewQueue) && laneRepoMatches(claim.Repo, want)
	}
	if st.anyDeadClaimLocked(now, onThisPR) {
		// A release is a ledger mutation: redo the judgement under the
		// ledger lock, on the file's current state, and persist it.
		st.releaseDeadClaimsLedgerLocked(now, onThisPR)
	}
	var out []clankerLaneClaim
	for key, claim := range st.claims {
		if !onThisPR(key, claim) || !st.claimInFlightLocked(now, claim) {
			continue
		}
		out = append(out, claim)
	}
	return out
}

// clankerLaneClaims returns the server's lane claim store, building it on
// first use. The store is backed by the durable claim ledger whenever the
// contributors data directory exists, so a claim survives a restart and every
// process sharing the directory refuses the same holders.
func (s *Server) clankerLaneClaims() *clankerLaneClaimStore {
	if s == nil {
		return nil
	}
	s.clankerLaneOnce.Do(func() {
		st := newClankerLaneClaimStore()
		// Resolve on every claim/renew rather than once here: hive.yaml is
		// hot-reloaded in place, and a TTL frozen at first use would make the
		// lane answer advertise a value claim/renew no longer apply.
		st.ttlSource = func() time.Duration { return clankerLaneClaimTTLFromConfig(s.laneConfig()) }
		st.noProgressCapSource = func() int { return clankerLaneNoProgressCapFromConfig(s.laneConfig()) }
		st.backoffOff = s.simpleWorkflow
		st.setLedgerPath(clankerLaneClaimsLedgerPath())
		// A claim is in flight only while its holder is live. The predicate
		// reads the SAME sources api_clanker_role_work already uses to show a
		// holder: the hub's relay presence and the worker-presence rows, so
		// there is no third notion of "live".
		// Only enforce the presence leg when there is a presence source to
		// read. A server with no contribute hub has no relay heartbeats and no
		// presence rows, so "not live" would be an answer it cannot support;
		// the claim TTL remains the only bound there, exactly as before.
		if s.contributeHub != nil {
			st.holderLive = s.laneHolderLive
			// Presence is this process's memory: nothing is judged absent
			// until the process has been up for the boot grace (and a whole
			// holder grace), so a restart does not release the claims it
			// just read back from the ledger.
			st.startedAt = s.startedAt
			st.bootGraceSource = func() time.Duration { return clankerLaneHolderBootGraceFromConfig(s.laneConfig()) }
			// The presence window. With a claim TTL shorter than it (the
			// default 60 s beside 15 minutes) the TTL prune is what ends a
			// dead holder's claim; the presence test binds only when the TTL
			// is configured longer than the window.
			st.holderGrace = s.contributeHub.presenceWindow()
		}
		s.clankerLaneStore = st
	})
	return s.clankerLaneStore
}

// clankerLaneClaimsLedgerPath resolves the durable claim ledger's file: the
// test override when set, else the contributors data directory when it exists
// (the same PVC-backed directory the hub's other clanker ledgers live in, so
// a hive restart does not forget a live claim), else "" — the store stays in
// memory, the pre-ledger behaviour.
func clankerLaneClaimsLedgerPath() string {
	// The override read is guarded: the hub's cleanup loop resolves this path
	// on a background goroutine, so a test swapping the override must not
	// race it (hivecommons/hive#25961).
	if path := clankerLaneClaimsPathOverride(); path != "" {
		return path
	}
	dir := getContributorsDir()
	if dir == "" {
		return ""
	}
	if _, err := os.Stat(dir); err != nil {
		return ""
	}
	return filepath.Join(dir, clankerLaneClaimsFileName)
}

// logClankerLaneStaleRelease names a claim the sweep gave up, so an operator
// can see which worker vanished and which item came back on offer.
func (s *Server) logClankerLaneStaleRelease(rec clankerLaneReleaseRecord) {
	if s == nil || s.logger == nil {
		return
	}
	s.logger.Warn("[clanker-lane] released a claim whose holder has no live presence",
		"role", rec.Role, "repo", rec.Repo, "number", rec.Number,
		"holder", rec.Holder, "reason", rec.Reason)
}

// laneHolderLive reports whether a lane claim holder ("login" or
// "login#instance") has live presence for role. The two sources are the ones
// the lane and the presence roster already read; this only combines them for
// "is this claim's holder still here?".
//
// A holder that names an INSTANCE is one worker process, and only that
// worker's presence counts: its own unexpired worker-presence row, or a row of
// the same login and role that names this very item as being worked (the
// claim admits one holder, so whoever is working it is the holder). Every pod
// of a farm shares one login, so a relay of that login being online, or a
// sibling pod's heartbeat, says nothing about this worker - reading either as
// "live" meant a dead pod's claim was never judged dead. A holder with no
// instance is the login itself: a relay heartbeat inside the presence window,
// or any unexpired row of the login for the role.
func (s *Server) laneHolderLive(role, holder, repo string, number int) bool {
	holder = strings.TrimSpace(holder)
	if s == nil || holder == "" {
		return false
	}
	// The same holder parser the presentation layer uses
	// (stage_tracker_live_holder.go), so the login#instance split has one
	// definition.
	login, instance := splitLaneClaimHolder(holder)
	if login == "" {
		return false
	}
	if instance == "" && s.contributeHub != nil {
		if p := s.contributeHub.Presence(context.Background(), login); p.Online {
			return true
		}
	}
	st := s.workerPresence()
	if st == nil {
		return false
	}
	wantRole := normalizeAgentRole(role)
	for _, rec := range st.List(time.Now()) {
		if !strings.EqualFold(rec.Login, login) {
			continue
		}
		if wantRole != "" && normalizeAgentRole(rec.Role) != wantRole {
			continue
		}
		working := false
		for _, item := range rec.Items {
			if item.Number != number || !laneRepoMatches(item.Repo, repo) {
				continue
			}
			if externalWorkerPresenceTerminalStates[strings.ToLower(strings.TrimSpace(item.State))] {
				continue
			}
			working = true
		}
		if working {
			// Somebody of this login and role reports the item itself as
			// being worked: that worker is the claim's holder.
			return true
		}
		if instance == "" {
			// The holder is the login itself: any unexpired row of the
			// login for the role is the holder heartbeating, whatever it
			// lists.
			return true
		}
		if rec.Instance != instance {
			// Another worker's row: it says nothing about this holder.
			continue
		}
		if len(rec.Items) == 0 {
			// The holder's own heartbeat with no work list: presence alone,
			// the row says nothing against this item.
			return true
		}
	}
	return false
}

// gateRoleWorkCaller applies the PRE-EXISTING gate: a server-verified identity
// plus localClankerGate (clanker_agent_roles, clanker_agent_grants and the
// role's trust floor). Nothing here widens it, and nothing here decides who may
// take work: it only reuses the gate the reviewer route already uses.
func (s *Server) gateRoleWorkCaller(w http.ResponseWriter, r *http.Request, role string) (string, string, bool) {
	username, failure := s.resolveVerifiedContributorIdentityDetail(r)
	if username == "" {
		// A check GitHub could not answer is not a refusal of the caller: it
		// answers 429 or 503 with Retry-After and is not audited as one.
		if refuseWorkerRouteIdentity(w, r, failure, "GitHub identity required to read a role's work lane") {
			return "", "", false
		}
		s.recordClankerGateRefusal("", clankerInvalidRole, "GitHub identity required to read a role's work lane")
		jsonError(w, "GitHub identity required to read a role's work lane", http.StatusUnauthorized)
		return "", "", false
	}
	noteWorkerRouteLogin(r, username)
	// Sanitize BEFORE the role reaches the audit, the log or the lane
	// resolution: the same plain-name contract the role-trust route applies.
	// A name that is not a configured agent becomes clankerInvalidRole, never
	// caller-supplied text.
	role = normalizeAgentRole(role)
	safeRole := s.sanitizeClankerRole(role)
	if role == "" || role == config.ClankerRoleSupervisor || safeRole != role {
		s.recordClankerGateRefusal(username, safeRole, "unknown agent role: refusing")
		jsonError(w, "unknown agent role: refusing", http.StatusForbidden)
		return "", "", false
	}
	if allowed, reason, _ := s.localClankerGate(username, safeRole); !allowed {
		jsonError(w, "role not permitted: "+reason, http.StatusForbidden)
		return "", "", false
	}
	return username, safeRole, true
}

// laneConfig is the live config as the offer rules read it
// (config.Config.OfferView), or nil. Read-only: in simple mode it is a copy.
func (s *Server) laneConfig() *config.Config {
	if s == nil || s.deps == nil {
		return nil
	}
	return s.deps.Config.OfferView()
}

// handleClankerRoleWork serves GET /api/contribute/role-work.
func (s *Server) handleClankerRoleWork(w http.ResponseWriter, r *http.Request) {
	role := normalizeAgentRole(r.URL.Query().Get("role"))
	username, safeRole, ok := s.gateRoleWorkCaller(w, r, role)
	if !ok {
		return
	}
	role = safeRole
	// The listing is the lane's sweep point. A fix dispatch nobody is working
	// is released back to the global queue FIRST, so the item leaves the
	// withheld set and appears in `items` on THIS poll, without an operator
	// verb (hivecommons/hive#25841: a started PR withheld as in_flight with
	// no live holder of any kind). The cleanup tick runs the same sweep, but
	// a lane answer must not depend on when the tick last fired.
	if hub := s.contributeHub; hub != nil {
		hub.releaseOrphanedFixes(hub.fixQueue(), time.Now())
	}
	// A lane-claim whose holder's presence has lapsed is released here too,
	// before the lane answer is built, so the item is offered on this poll
	// rather than withheld behind a worker that is not there
	// (hivecommons/hive#25724).
	// A claim whose item closed or merged goes the same way, in the same
	// sweep (hivecommons/hive#25952).
	s.sweepLaneClaims(r.Context(), time.Now())
	limit := clankerLaneWorkDefaultLimit
	if v := strings.TrimSpace(r.URL.Query().Get("limit")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 || n > clankerLaneWorkMaxLimit {
			jsonError(w, "invalid limit: must be an integer between 1 and "+strconv.Itoa(clankerLaneWorkMaxLimit), http.StatusBadRequest)
			return
		}
		limit = n
	}
	lane := resolveClankerLane(s.laneConfig(), role)
	resp := clankerRoleWorkResponse{
		GeneratedAt: time.Now().UTC(),
		Role:        role,
		Lane:        lane.Kind,
		Source:      lane.Source,
		Reason:      lane.Reason,
		Limit:       limit,
		ClaimTTLS:   int(s.clankerLaneClaims().claimTTL() / time.Second),
		Capacity:    s.clankerLaneCapacity(s.resolveVerifiedContributorIdentity(r), role),
		Items:       []clankerRoleWorkItem{},
		Withheld:    []clankerRoleWorkWithheld{},
	}
	if lane.Kind == clankerLaneNone {
		// Refused with the reason that says so, rather than an empty 200 that
		// reads as "nothing right now". A role with no lane has nothing ever.
		resp.Reason = "agent role " + role + " has no work lane: " + lane.Reason
		writeJSONStatus(w, http.StatusConflict, resp)
		return
	}
	// hivecommons/hive#26131: Drain mode holds producers. The lane is not
	// read: it offers nothing until the hold ends, and a 200 with zero
	// offerable items is what a queue-depth autoscaler should scale on.
	if hold, held := producerDrainHoldsRole(s.laneConfig(), role, resp.GeneratedAt); held {
		resp.Refusal = taskUnavailableProducerDrain
		resp.Reason = producerDrainMessage("producer role "+role, hold)
		resp.Drain = producerDrainInfoOf(hold)
		jsonResponse(w, resp)
		return
	}
	switch lane.Kind {
	case clankerLaneReviewQueue:
		snapshot, err := s.sharedReviewQueueSnapshot()
		if err != nil {
			writeWorkerRouteFailure(w, r, http.StatusInternalServerError, workerRouteReasonReviewStateUnreadable,
				err.Error(), err.Error(), 0)
			return
		}
		queue := snapshot.Queue
		// The reviewer lane offers only heads a reviewer can still claim AND
		// be paid for (reviewerLaneAdmission): the swarm has no aggregate
		// verdict for the current head, or it has one that is still being
		// collected (ReviewIncomplete); the PR is in a stage that waits on a
		// reviewer; and the verdict route would not refuse this caller's
		// verdict on this head. Every other head inflates the lane the
		// cluster autoscaler scales the reviewer pool on, and a head the
		// verdict route refuses is reviewed in full, recorded nowhere and
		// offered again on the next poll (hivecommons/hive#25950). A withheld
		// head must not vanish, though: it is listed with its reason so the
		// board can explain every queue row.
		//
		// Do NOT test confidence_score here. It is a MERGEABILITY score capped
		// at ConfidenceNeedsAttentionCap (3) whenever any perspective returns
		// requires_human, so a fully covered, fully reviewed head can
		// legitimately score 3. ReviewIncomplete, not the score, says whether
		// the aggregate is still owed perspectives.
		// One ledger read for the whole page, not one per queue entry.
		claimRecords := s.clankerLaneClaims().claimRecords(role)
		withheldRows := []clankerRoleWorkWithheld{}
		offerable := []clankerRoleWorkItem{}
		offerableTotal := 0
		refusal := s.reviewerLaneVerdictRefusal(username)
		waitForChecks := s.reviewWaitsForChecks()
		for _, entry := range queue {
			if reason, withheld := reviewerLaneAdmission(entry, refusal); withheld {
				withheldRows = append(withheldRows, reviewerLaneWithheldRow(entry, reason))
				continue
			}
			if waitForChecks && entry.ChecksRunning {
				withheldRows = append(withheldRows, reviewerLaneWithheldRow(entry, withheldReasonReviewChecksRunning))
				continue
			}
			// A head the swarm is already reviewing is not demand either: the
			// local farm and the relay both pass it over, so counting it would
			// scale the pool for work no worker takes.
			if reviewerLaneDispatchPending(entry) {
				withheldRows = append(withheldRows, reviewerLaneDispatchPendingRow(entry))
				continue
			}
			offerableTotal++
			offerable = append(offerable, clankerRoleWorkItem{
				Source:         string(clankerLaneReviewQueue),
				Role:           role,
				Repo:           entry.Repo,
				Number:         entry.Number,
				HeadSHA:        entry.HeadSHA,
				Title:          entry.Title,
				URL:            entry.URL,
				Author:         entry.Author,
				ClaimKey:       clankerLaneClaimKey(role, entry.Repo, entry.Number),
				priorityLabels: entry.Labels,
			})
		}
		// Priority items lead the offerable heads, in review-queue order
		// inside each class (hivecommons/hive#26224). The page is cut AFTER
		// the ordering, so a starred head past the first page of the review
		// queue is still on the first page of the lane.
		offerable = s.arrangeLanePriority(offerable)
		// Heads outside merge trains are reviewed before train members
		// (hivecommons/hive#26263); order only, nothing is withheld here.
		offerable, withheldRows = s.arrangeLaneTrains(offerable, withheldRows, false, time.Now())
		if len(offerable) > limit {
			offerable = offerable[:limit]
		}
		for i := range offerable {
			if claim, ok := claimRecords[offerable[i].ClaimKey]; ok {
				offerable[i].ClaimedBy = claim.Holder
				offerable[i].ClaimedSince = laneClaimWireTime(claim.ClaimedAt)
				offerable[i].ClaimExpiresAt = laneClaimWireTime(claim.ExpiresAt)
			}
		}
		resp.Items = offerable
		// The totals are the PRE-page depths, the same rule the issue lane's
		// clankerUnclaimedItems applies: the withheld array is one page capped
		// at clankerLaneWorkMaxLimit, but lane_total counts every withheld
		// head, so a hub with more withheld heads than one page reports its true
		// depth instead of silently shrinking.
		withheldTotal := len(withheldRows)
		if len(withheldRows) > clankerLaneWorkMaxLimit {
			withheldRows = withheldRows[:clankerLaneWorkMaxLimit]
		}
		resp.Withheld = withheldRows
		resp.OfferableTotal = offerableTotal
		resp.LaneTotal = offerableTotal + withheldTotal
		resp.Total = resp.LaneTotal
		resp.ActionableTotal = resp.LaneTotal
		// A reviewer worker that lists with its instance is idle and asking
		// (hivecommons/hive#26271): that is what makes its contributor count
		// in the round-robin on this lane too.
		resp.Rotation = s.laneReviewRotationAsk(role, username, r.URL.Query().Get("instance"), time.Now())
	case clankerLaneAdjudication:
		// A dormant lane answers 200 with nothing and says why: the role is
		// real and granted, the hive's level is what keeps it idle.
		resp.Reason = s.adjudicationLaneDormantReason()
		items, withheld, offerable, pending, err := s.adjudicationLaneItems(role, limit, time.Now())
		if err != nil {
			writeWorkerRouteFailure(w, r, http.StatusInternalServerError, workerRouteReasonReviewStateUnreadable,
				"the adjudication work list could not be read, so the lane is neither empty nor listed; the cause is in the hive's log", "adjudication work list unreadable: "+err.Error(), 0)
			return
		}
		if pending {
			resp.Reason = adjudicationLaneNotWrittenReason
		}
		resp.Items, resp.Withheld = items, withheld
		resp.OfferableTotal = offerable
		resp.LaneTotal = offerable + len(withheld)
		resp.Total = resp.LaneTotal
		resp.ActionableTotal = resp.LaneTotal
		s.addYourTurnItems(r, &resp, role, limit)
	case clankerLaneCIQueue:
		var withheld []clankerRoleWorkWithheld
		resp.Items, withheld, resp.OfferableTotal, resp.clankerLaneSnapshotMeta = s.clankerCIQueueItems(role, limit)
		resp.Withheld = withheld
		resp.LaneTotal = resp.OfferableTotal + len(withheld)
		resp.Total = resp.LaneTotal
		resp.ActionableTotal = resp.LaneTotal
	case clankerLaneCadence:
		// "Turn due" as a lane item (clanker_cadence_lane.go): one item
		// while the governor's cadence allows a turn to start, zero while
		// it holds the role, and the decision carried either way. Drain
		// mode was decided before this switch and wins, exactly as for
		// every other lane.
		s.serveCadenceLane(w, &resp)
		return
	case clankerLaneIssues:
		// Served from the role's shared snapshot (clanker_lane_snapshot.go):
		// the lane is built at most once per clankerLaneSnapshotTTL, not once
		// per caller. The page, the claim fields and the caller's capacity
		// are per request.
		snap, ok := s.issueLaneSnapshot(r.Context(), role)
		if !ok {
			writeLaneSnapshotUnavailable(w, role)
			return
		}
		resp.Items, resp.Withheld = closeCapableRoleWorkPage(s, username, snap, role, limit)
		// A hive-authored rework row this caller is known not to be able to
		// push is withheld from its page with the reason: a lane worker is
		// lent no credential (hivecommons/hive#26253).
		resp.Items, resp.Withheld = s.withoutUnpushableHiveRework(username, resp.Items, resp.Withheld)
		// Nor is a row offered to the login that reported it cannot push it
		// (hivecommons/hive#28233).
		resp.Items, resp.Withheld = s.withoutOwnCannotPushRework(username, resp.Items, resp.Withheld)
		resp.LaneSnapshotAt = snap.builtAt.UTC()
		resp.OfferableTotal = closeCapableRoleWorkTotal(s.contributeHub, username, snap)
		resp.ActionableTotal = snap.actionableTotal
		resp.LaneTotal = len(snap.items) + len(snap.withheld)
		resp.Total = resp.LaneTotal
		// A worker that lists with its instance is idle and asking: that is
		// what makes its contributor count in the round-robin. `sources`
		// names the lane sources it takes (default: all of them).
		q := r.URL.Query()
		resp.Rotation = s.laneRotationAsk(role, username, q.Get("instance"), q.Get("sources"), q.Get("model"), time.Now())
	}
	jsonResponse(w, resp)
}

// clankerUnclaimedItems is the issue lane's whole unclaimed set, in the one
// operator order (unclaimed_order.go): actionable issues, the board's
// 070-fixing PRs, PRs that failed CI and PRs that failed review together - now
// split by the ONE admission ladder into what is actually offerable and what
// the hive withholds.
// limit bounds the items page; the withheld page is bounded at
// clankerLaneWorkMaxLimit. The two returned counts are the PRE-limit depths -
// offerable and withheld - so the totals describe the whole lane, not one
// page: a queue-depth autoscaler and lane_total read the true numbers even
// when either list is truncated for the payload. Items settled after a push
// are left out until their head moves or the settlement lapses (CI/review own
// them meanwhile). actionableTotal is the board's own row count (see
// clankerIssueLaneItems).
func (s *Server) clankerUnclaimedItems(ctx context.Context, role string, limit int) (items []clankerRoleWorkItem, withheld []clankerRoleWorkWithheld, offerableTotal, withheldTotal, actionableTotal int) {
	items, withheld, actionableTotal = s.clankerUnclaimedLane(ctx, role)
	offerableTotal = len(items)
	withheldTotal = len(withheld)
	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}
	if len(withheld) > clankerLaneWorkMaxLimit {
		withheld = withheld[:clankerLaneWorkMaxLimit]
	}
	return items, withheld, offerableTotal, withheldTotal, actionableTotal
}

// clankerUnclaimedLane builds the issue lane's whole unclaimed set, unpaged
// and in offer order: what clankerUnclaimedItems pages and what the shared
// lane snapshot holds. Neither slice is nil.
func (s *Server) clankerUnclaimedLane(ctx context.Context, role string) (items []clankerRoleWorkItem, withheld []clankerRoleWorkWithheld, actionableTotal int) {
	items, withheld, actionableTotal = s.clankerIssueLaneItems(role)
	// The board's own 070-fixing PRs, before the fix queue's: the tracker is
	// the freshest statement of what needs a fix (fixing_lane_eligibility.go;
	// measured live 2026-12-21, twelve PRs sat at 070 while this lane answered
	// items: 0). The fix queue is keyed on nudges and reroutes, so a PR the
	// stage engine parked at 070 without a nudge never reached the lane at
	// all.
	fixingItems, fixingWithheld := s.clankerFixingLaneItems(ctx, role)
	items = append(items, fixingItems...)
	withheld = append(withheld, fixingWithheld...)
	// The board's claimed-stage rows whose claim is no longer live: the work
	// the scanner is meant to drain, parked behind a stale label
	// (stalled_claim_lane.go). Scanner only: it is the role whose band is the
	// board itself. A row the admission ladder refuses comes back WITHHELD,
	// not silently dropped, so the lane and the board agree on every row.
	staleItems, staleWithheld := s.clankerStaleClaimItems(ctx, role)
	items = append(items, staleItems...)
	withheld = append(withheld, staleWithheld...)
	// The fix queue's items follow (fix failures, changes-requested PRs, and
	// the author-owned rework the queue never carried — 070-fixing rows are
	// not, they come from the tracker above).
	fixItems, fixWithheld := s.clankerFixLaneItems(ctx, role)
	// One PR is one item: a PR that is both on the board at 070 and in the
	// fix queue is offered once, from the tracker row above — and a PR the
	// fixing lane WITHHELD (a fork the hive cannot push, an infrastructure
	// red, an engaged author) is not offered again through the fix queue,
	// which never applied those rules to its own list.
	queued := make(map[string]bool, len(fixingItems)+len(fixingWithheld))
	for _, it := range fixingItems {
		queued[clankerLaneClaimKey(role, it.Repo, it.Number)] = true
	}
	for _, w := range fixingWithheld {
		queued[clankerLaneClaimKey(role, w.Repo, w.Number)] = true
	}
	items = append(items, clankerFixQueueItemsExcluding(fixItems, queued)...)
	// One PR is one row on the withheld page too, under one reason: a PR the
	// fixing lane already reported withheld keeps its fixing_* row and is not
	// re-reported through the fix queue's own withheld list, so
	// withheld_total counts a PR once.
	for _, w := range fixWithheld {
		if queued[clankerLaneClaimKey(role, w.Repo, w.Number)] {
			continue
		}
		withheld = append(withheld, w)
	}
	items, withheld = s.withholdStackCarried(items, withheld)
	// The operator's explicit queue pin is the top key on both surfaces
	// (#queue-reorder), then the shared end-user/priority/age order. The
	// shared order runs FIRST and the pin re-sort runs LAST: the pin sort is
	// stable and ranks every unpinned item alike, so it lifts the pinned
	// items to the front in the operator's order while the order the first
	// sort established survives untouched behind them. Sorting the other way
	// round would discard the pin entirely — the shared order's tie-breakers
	// (source, repo, number) leave no ties for a stable sort to preserve
	// (hivecommons/hive#26235). The websocket selector applies the same top
	// key (contribute_select.go, orderRank), so a relay and a lane worker
	// see one order.
	sortUnclaimedItems(items)
	// Priority items (a counted star, an end-user issue, a high-priority
	// label) lead the unclaimed set, each class in the order above
	// (hivecommons/hive#26224). Only offerable items are here: a withheld
	// item is never moved into the offer by its star.
	items = s.arrangeLanePriority(items)
	// Pull requests outside merge trains before train members, and a waiting
	// member is not offered for rework that is only its base
	// (hivecommons/hive#26263).
	items, withheld = s.arrangeLaneTrains(items, withheld, true, time.Now())
	// The pin re-sort runs after the priority and merge-train arrangements
	// too, so the operator's pin stays the top key over a starred or end-user
	// item and over a pull request outside trains. It is order only: a train
	// member withheld above stays withheld.
	s.sortUnclaimedByOperatorPin(items)
	if items == nil {
		items = []clankerRoleWorkItem{}
	}
	if withheld == nil {
		withheld = []clankerRoleWorkWithheld{}
	}
	return items, withheld, actionableTotal
}

// sortUnclaimedByOperatorPin applies the operator's persisted queue override
// (#queue-reorder) as the top sort key, the same key selectTask applies, so a
// pinned issue is head-of-queue on both surfaces. It must run AFTER the lane's
// shared order: the sort is stable and ranks every unpinned item alike, so the
// incoming order is what the unpinned items keep behind the pinned ones. A
// no-op when no override is set.
func (s *Server) sortUnclaimedByOperatorPin(items []clankerRoleWorkItem) {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return
	}
	idx := queueOrderIndex(s.deps.Config.HubView().ContributeQueueOrder)
	if len(idx) == 0 {
		return
	}
	rank := func(it clankerRoleWorkItem) int {
		if r, ok := idx[fmt.Sprintf("%s#%d", it.Repo, it.Number)]; ok {
			return r
		}
		return len(idx)
	}
	sort.SliceStable(items, func(i, j int) bool { return rank(items[i]) < rank(items[j]) })
}

// clankerFixLaneItems lists the fix queue's items as lane items: the red PRs
// that failed CI and the PRs whose reviewer asked for changes. The fix queue
// is lane-agnostic by design (pkg/fixqueue: any free relay, any identity), so
// these are offered to every issue lane rather than filtered by the role's
// keyword lane. Author-owned rework the queue never carried follows the same
// rule (contribute_author_owned_lane.go): offered when the owner has no live
// lane here, withheld as owner_working when the owner's own clanker is on it.
func (s *Server) clankerFixLaneItems(ctx context.Context, role string) (items []clankerRoleWorkItem, withheld []clankerRoleWorkWithheld) {
	hub := s.contributeHub
	if hub == nil {
		return nil, nil
	}
	now := time.Now()
	claims := s.clankerLaneClaims()
	items = []clankerRoleWorkItem{}
	withheld = []clankerRoleWorkWithheld{}
	queued := map[string]bool{}
	// One tracker read serves both halves: the labels of the queued PRs (the
	// fix queue keeps none, and a high-priority label is one of the things
	// that makes a PR a priority item) and the author-owned rework rows.
	trackerItems, trackerOK := s.contributeTrackerItems(ctx)
	prLabels := s.trackerPRLabels(trackerItems)
	for _, it := range hub.fixQueue().Queued("") {
		source := clankerLaneSourceFixCI
		if it.HumanChangesRequested {
			source = clankerLaneSourceFixReview
		}
		if claims != nil && claims.settledFor(role, it.Repo, it.Number, it.HeadSHA) {
			// Released after a push and no new head since: CI/review own it.
			continue
		}
		queued[authorOwnedLaneItemKey(s.canonicalLaneRepo(it.Repo), it.Number)] = true
		if it.Cause.Signature == authorDirectionReason {
			// The author's recorded direction waits for the author's own
			// relay or worker (contribute_author_direction.go): the relay
			// dispatch path refuses it to every other login
			// (takeableFixes), so the lane withholds it from workers the
			// same way instead of offering a row the claim refuses. The
			// author's own claim still lands (claimInFixQueueLane).
			withheld = append(withheld, clankerWithheldRow(AdmissionWithheldItem{
				Repo: it.Repo, Number: it.Number, Title: it.Title, URL: it.URL,
				Reason:    withheldReasonAuthorDirection,
				ClaimedBy: it.Owner,
			}))
			continue
		}
		if row, held := s.laneNoWorkWithheld(claims, it.Repo, it.Number, it.HeadSHA, it.Title, it.URL); held {
			// A fixer already found nothing to push on this head
			// (hivecommons/hive#25979): named, not offered again.
			withheld = append(withheld, row)
			continue
		}
		item := clankerRoleWorkItem{
			Source:       source,
			Role:         role,
			Repo:         it.Repo,
			Number:       it.Number,
			HeadSHA:      it.HeadSHA,
			Title:        it.Title,
			URL:          it.URL,
			AgeMinutes:   prAgeMinutes(it, now),
			PriorityTier: prPriorityTier,
			ClaimKey:     clankerLaneClaimKey(role, it.Repo, it.Number),

			priorityLabels: prLabels[authorOwnedLaneItemKey(s.canonicalLaneRepo(it.Repo), it.Number)],
		}
		if claims != nil {
			if claim, ok := claims.claimRecord(role, it.Repo, it.Number); ok {
				item.ClaimedBy = claim.Holder
				item.ClaimedSince = laneClaimWireTime(claim.ClaimedAt)
				item.ClaimExpiresAt = laneClaimWireTime(claim.ExpiresAt)
			}
		}
		items = append(items, item)
	}
	// Author-owned rework the fix queue never carried: a PR returned to an
	// owner identity's clanker is offered to the shared lane when that clanker
	// has no live relay here (measured live, 2026-12-21). Items already queued
	// above are not listed twice.
	reworkItems, reworkWithheld := s.authorOwnedReworkLaneItems(trackerItems, trackerOK, role, queued, now)
	// A rework row a relay is already fixing from the fix queue names that
	// relay as its holder, read live (hivecommons/hive#25978).
	s.markFixQueueHolders(reworkItems)
	items = append(items, reworkItems...)
	withheld = append(withheld, reworkWithheld...)
	// A row whose PR the hive's resident fixer holds a pending fix kick on
	// names that fixer the same way, so the listing never offers what the
	// claim refuses as held (hivecommons/hive#26253).
	s.markResidentFixerHolders(items)
	s.markFixers(items)
	return items, withheld
}

// clankerFixQueueItemsExcluding drops the fix-queue items already offered from
// the board's 070 rows, so one PR is never two lane items with two claim keys.
func clankerFixQueueItemsExcluding(items []clankerRoleWorkItem, seen map[string]bool) []clankerRoleWorkItem {
	if len(seen) == 0 {
		return items
	}
	out := items[:0]
	for _, it := range items {
		if it.ClaimKey != "" && seen[it.ClaimKey] {
			continue
		}
		out = append(out, it)
	}
	return out
}

// clankerIssueLaneItems lists the role's offerable actionable issues and
// accounts for every other row the board counts as actionable.
//
// Measured live on hivecommons/hive (2026-12-21): GET
// /api/contribute/role-work?role=scanner answered items=0, withheld=4 while
// the board counted 10 actionable issues. Three of them - a `blocked` issue, a
// `needs-human` issue and a `meta-tracker` - appeared in neither list: the
// role-band matcher (scannerLaneClaimable) ran BEFORE the admission ladder and
// silently returned, so the lane could not say why the board's work was not on
// offer. The operator read "triaged and eligible, waiting for the scanner" on
// all three and concluded the scanners were idle.
//
// The candidate set is now the board's own: every element of every
// repo.ActionableIssues list. Each candidate ends in exactly one of `items` or
// `withheld` - the ladder refuses it with a named reason (a standing label,
// the ONE admission ladder, a role-band mismatch, a post-push settlement), or
// it is offered. A raw row that cannot be read, is closed, or was enumerated
// twice gets an accounting reason rather than disappearing. The returned
// count is the board's actionable total, so the items + withheld returned here
// equal it by construction. (The page also offers fix-queue pull requests,
// which are not board rows; see clankerUnclaimedItems.)
//
// Per-connection gates the dispatcher adds on top (a relay's repo scope, its
// declared capabilities, its own push holds) are not applied here: the lane
// is a connection-independent view, and selectTask counts those drops in the
// same filtered vocabulary the withheld rows carry.
func (s *Server) clankerIssueLaneItems(role string) ([]clankerRoleWorkItem, []clankerRoleWorkWithheld, int) {
	items := []clankerRoleWorkItem{}
	withheld := []clankerRoleWorkWithheld{}
	if s == nil {
		return items, withheld, 0
	}
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if status == nil {
		return items, withheld, 0
	}
	hub := s.laneAdmissionHub()
	claims := s.clankerLaneClaims()
	ladder := hub.newAdmissionLadder(time.Now(), status.Repos)
	seen := map[string]bool{}
	actionableTotal := 0
	for _, repo := range status.Repos {
		if len(repo.ActionableIssues) == 0 {
			continue
		}
		repoRefusal := ladder.repoRefusal(repo)
		for _, raw := range repo.ActionableIssues {
			actionableTotal++
			// skip already names a row that failed to decode, so the error
			// itself adds nothing here.
			issue, ref, skip, _ := readActionableIssueRow(repo.Full, raw)
			if skip != "" {
				withheld = append(withheld, clankerAccountingWithheldRow(repo.Full, issue, skip))
				continue
			}
			// From here every candidate leaves through exactly one append.
			item, refused := s.classifyIssueLaneCandidate(role, repo, issue, ref, repoRefusal, ladder, hub, claims, seen)
			if refused != nil {
				withheld = append(withheld, *refused)
				continue
			}
			if item == nil {
				// The classifier must return exactly one of item/refused; keep
				// the lane exhaustive even if a future gate returns neither.
				withheld = append(withheld, clankerAccountingWithheldRow(repo.Full, issue, withheldReasonUnclassified))
				continue
			}
			items = append(items, *item)
		}
	}
	return items, withheld, actionableTotal
}

// classifyIssueLaneCandidate runs the lane's one classification for a decoded
// actionable row. It returns exactly one of an offerable item or a withheld
// row; a nil/nil result is handled by the caller as an accounting row.
//
// Order matters: the repository-level refusal comes first (the whole
// repository is withheld for one reason), then the standing labels that make
// an issue a person's work, then the ONE admission ladder, then the role-band
// match, then a post-push settlement. The role match therefore no longer
// hides a named refusal: an out-of-band issue the ladder would have refused
// reports the ladder's reason, and only an otherwise-offerable issue outside
// the role's band reports role_mismatch.
//
// The standing labels run before the ladder on purpose: the lane names them
// by the label the operator sees (blocked, needs_human, meta_tracker,
// partially_addressed) rather than the ladder's gate codes (workflow_blocked,
// human_only, umbrella), so a standing-label row reads the same whichever
// band it is in. The claim path applies the same check
// (admissionLadder.issueOffer), so listing and claim
// agree.
func (s *Server) classifyIssueLaneCandidate(
	role string,
	repo FrontendRepo,
	issue map[string]any,
	ref worksource.Ref,
	repoRefusal *repoOfferRefusal,
	ladder *admissionLadder,
	hub *ContributeWSHub,
	claims *clankerLaneClaimStore,
	seen map[string]bool,
) (*clankerRoleWorkItem, *clankerRoleWorkWithheld) {
	cand := withheldCandidateFrom(repo.Full, ref, issue)
	key := clankerLaneClaimKey(role, repo.Full, ref.Number)
	// The dedupe key is the row's own identity (worksource.Ref.Key), not the
	// claim key: two distinct external-source rows in one repo both have
	// Number 0 and share a claim key, but never a Ref key.
	dedupeKey := normalizeAgentRole(role) + "\x00" + normalizeClankerLaneRepo(repo.Full) + "\x00" + ref.Key()
	if seen[dedupeKey] {
		w := clankerAccountingWithheldRow(repo.Full, issue, withheldReasonDuplicateRow)
		return nil, &w
	}
	seen[dedupeKey] = true
	res := ladder.issueOffer(repo, issue, ref, repoRefusal)
	if res.heldItem != nil {
		w := clankerWithheldRow(newWithheldItem(cand, filterOperatorHold))
		return nil, &w
	}
	if res.withheld != nil {
		w := clankerWithheldRow(*res.withheld)
		return nil, &w
	}
	if !hub.issueMatchesAgentRole(role, repo.Full, issue) {
		// Actionable on the board but not this role's band (an unstaged row,
		// a stage a different actor owns). Named, never silent.
		w := clankerWithheldRow(newWithheldItem(cand, withheldReasonRoleMismatch))
		return nil, &w
	}
	if claims != nil && claims.settledFor(role, repo.Full, ref.Number, "") {
		// Released after a push and no replacement head is known yet:
		// CI/review own the item until its head moves or the window lapses.
		w := clankerWithheldRow(newWithheldItem(cand, withheldReasonSettledAfterPush))
		return nil, &w
	}
	if res.offered == nil {
		return nil, nil
	}
	title, _ := issue["title"].(string)
	lane, _ := issue["lane"].(string)
	url, _ := issue["url"].(string)
	// issueUnclaimedRank is the one encoding of the priority keys — including
	// the tier-0 proxy behind the JSON priority_label field — so the
	// issue-lane row and the board-derived rows cannot derive it two ways.
	rank := issueUnclaimedRank(actionableIssueRankFromMap(issue))
	item := clankerRoleWorkItem{
		Source:         clankerLaneSourceIssue,
		Role:           role,
		Repo:           repo.Full,
		Number:         ref.Number,
		Title:          remainderTitle(res.offered.RemainderAsk, title),
		URL:            url,
		Lane:           lane,
		ClaimKey:       key,
		EndUser:        rank.EndUser,
		AgeMinutes:     rank.AgeMinutes,
		PriorityTier:   rank.PriorityTier,
		PriorityLabel:  rank.PriorityLabel,
		PriorityRank:   rank.PriorityRank,
		OwnerDirection: res.offered.UnparkDecision,
		RemainderAsk:   res.offered.RemainderAsk,
		priorityLabels: stringSliceFromAny(issue["labels"]),
	}
	if claims != nil {
		if claim, ok := claims.claimRecord(role, repo.Full, ref.Number); ok {
			// Kept in the page, marked with its holder, so a worker can see
			// the ledger's record instead of a silent gap: a future expiry is
			// a real holder, a past one a stale record the next claim takes
			// over. The claim endpoint is what refuses the second worker by
			// name.
			item.ClaimedBy = claim.Holder
			item.ClaimedSince = laneClaimWireTime(claim.ClaimedAt)
			item.ClaimExpiresAt = laneClaimWireTime(claim.ExpiresAt)
		}
	}
	return &item, nil
}

// standingLabelReason names the three standing labels that make an
// actionable issue a person's work, before the role-band match can hide it.
// These are the reasons the 2026-12-21 lane could not state. The listing and
// the claim path both call it, so an issue withheld here is refused there.
//
// directionAt is when the owner direction standing on the issue was recorded
// (standingDirectionAt), zero when it has none; none of these labels is
// answered by one. hive/partially-addressed is not among them: the rest of a
// partly done issue is work (partialRemainderRefusal).
func standingLabelReason(issue map[string]any, _ time.Time) (string, bool) {
	labels := stringSliceFromAny(issue["labels"])
	switch {
	case hasLabelFold(labels, blockedWorkflowLabel):
		return withheldReasonBlocked, true
	case hasLabelFold(labels, config.DefaultNeedsHumanLabel):
		return withheldReasonNeedsHuman, true
	case hasStandingTrackerLabel(labels):
		return withheldReasonMetaTracker, true
	}
	return "", false
}

const (
	// partiallyAddressedLabelSegment is the final segment of the pinned
	// ghpkg.PartiallyAddressedLabel (`hive/partially-addressed`), so the bare
	// spelling matches too.
	partiallyAddressedLabelSegment = "partially-addressed"
	// metaTrackerLabelSegment is the `meta-tracker` member of
	// gfi.DefaultUmbrellaLabels.
	metaTrackerLabelSegment = "meta-tracker"
)

// hasStandingTrackerLabel recognizes `meta-tracker` and its prefixed
// spellings (`kind/meta-tracker`), the label that marks a standing tracker.
func hasStandingTrackerLabel(labels []string) bool {
	return hasLabelSegmentFold(labels, metaTrackerLabelSegment)
}

// hasLabelSegmentFold matches a label by its final `/`- or `:`-separated
// segment, case-insensitively, so `hive/partially-addressed` and the bare
// `partially-addressed` both match (and `kind/meta-tracker` matches
// `meta-tracker`).
func hasLabelSegmentFold(labels []string, want string) bool {
	for _, label := range labels {
		seg := strings.ToLower(strings.TrimSpace(label))
		if i := strings.LastIndexAny(seg, "/:"); i >= 0 {
			seg = strings.TrimSpace(seg[i+1:])
		}
		if seg == want {
			return true
		}
	}
	return false
}

// clankerAccountingWithheldRow is the withheld row for a board-counted row
// that is not a normal candidate: closed, unreadable, or enumerated twice.
// It keeps the lane exhaustive without pretending the item was refused.
func clankerAccountingWithheldRow(repoFull string, issue map[string]any, reason string) clankerRoleWorkWithheld {
	title, _ := issue["title"].(string)
	url, _ := issue["url"].(string)
	w := AdmissionWithheldItem{
		Repo:   repoFull,
		Number: intFromAny(issue["number"]),
		Title:  title,
		URL:    url,
		Reason: reason,
		Detail: withheldReasonLabel(reason),
	}
	return clankerWithheldRow(w)
}

// clankerWithheldRow projects one ladder refusal onto the role-work withheld
// shape: the ladder's own reason and detail, plus the filtered key and short
// phrase the relay and the board render.
func clankerWithheldRow(w AdmissionWithheldItem) clankerRoleWorkWithheld {
	return clankerRoleWorkWithheld{
		Repo:          w.Repo,
		Number:        w.Number,
		Title:         w.Title,
		URL:           w.URL,
		Reason:        w.Reason,
		Filtered:      withheldFilteredKey(w.Reason),
		Short:         withheldShortPhrase(w),
		Detail:        w.Detail,
		ClaimURL:      w.ClaimURL,
		ClaimAuthor:   w.ClaimAuthor,
		ClaimedBy:     w.ClaimedBy,
		CooldownUntil: w.CooldownUntil,
	}
}

// laneAdmissionHub is the hub the lane's admission ladder reads: the LIVE
// contributor hub when the server wired one, so the ladder's in-flight holds
// see the same relay tasks the dispatcher sees, and a bare transient hub
// otherwise (tests, a server mid-construction). The ladder is read-only, so
// sharing the live hub cannot lease, claim or write anything.
func (s *Server) laneAdmissionHub() *ContributeWSHub {
	if s != nil && s.contributeHub != nil {
		return s.contributeHub
	}
	return &ContributeWSHub{server: s}
}

// clankerLaneInstanceRE bounds a caller-supplied worker instance: the same
// plain-name contract the presence roster applies. An instance lands in the
// claim store, the lane's claimed_by field and the release audit, so it must
// never carry caller-controlled punctuation or unbounded length.
var clankerLaneInstanceRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// laneClaimHolder returns the claim-store holder for a caller: the verified
// login, plus the caller's worker instance when it sent one
// ("alice#worker-7"). Farms run many workers behind one shared GitHub login,
// so the login alone cannot tell two workers apart — a second claim of the
// same item from that login would land on the existing claim and answer
// "renewed", and both workers would run the same turn. The instance makes
// each worker its own holder for claim, renew and release; the gate and the
// grant lookup stay keyed on the plain login, and the grant's max_runners
// caps the login's whole fleet of instances together (ClaimFleetCapped), not
// each worker separately.
func laneClaimHolder(username, instance string) string {
	instance = strings.TrimSpace(instance)
	if instance == "" {
		return username
	}
	return username + "#" + instance
}

func decodeClankerRoleClaimRequest(w http.ResponseWriter, r *http.Request) (clankerRoleClaimRequest, bool) {
	var req clankerRoleClaimRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "invalid claim request JSON: "+err.Error(), http.StatusBadRequest)
		return req, false
	}
	req.Role = normalizeAgentRole(req.Role)
	req.Repo = strings.TrimSpace(req.Repo)
	req.Instance = strings.TrimSpace(req.Instance)
	noteWorkerRouteInstance(r, req.Instance)
	if req.Role == "" || req.Repo == "" || req.Number <= 0 {
		jsonError(w, "claim requests need role, repo and a positive number", http.StatusBadRequest)
		return req, false
	}
	// An instance the store cannot key on safely is refused rather than
	// silently dropped: dropping it would collapse every worker of the login
	// onto one holder and re-create the duplicate-turn race the field exists
	// to close.
	if req.Instance != "" && !clankerLaneInstanceRE.MatchString(req.Instance) {
		jsonError(w, "invalid instance: must be 1-64 characters of letters, digits, dots, underscores or dashes", http.StatusBadRequest)
		return req, false
	}
	return req, true
}

// claimStatusDrained is the claim status for a role Drain mode is holding
// (hivecommons/hive#26131). Only a NEW claim is refused with it: renew and
// release still work, so a worker finishes the item it already holds.
const claimStatusDrained = "drained"

// writeClaimResult writes the shared claim answer and the HTTP status that goes
// with it. Every refusal names why.
func writeClaimResult(w http.ResponseWriter, status string, claim clankerLaneClaim, blocked *clankerLaneClaim, extra map[string]any) {
	out := map[string]any{
		"ok":     status != "held" && status != "not_in_lane" && status != "no_lane" && status != "at_cap" && status != "settling" && status != laneClaimStatusWithheld && status != claimStatusDrained && status != clankerLaneStatusItemGone && status != clankerLaneStatusBackingOff,
		"status": status,
	}
	if claim.ClaimKey != "" {
		out["claim"] = claim
	}
	code := http.StatusOK
	switch status {
	case "held":
		code = http.StatusConflict
		if blocked != nil {
			out["reason"] = "already claimed by " + blocked.Holder + " until " + blocked.ExpiresAt.UTC().Format(time.RFC3339)
			out["held_by"] = blocked.Holder
			out["expires_at"] = laneClaimWireTime(blocked.ExpiresAt)
		}
	case "at_cap":
		// The caller's own plain-language reason is supplied in extra; 429 is
		// the shape a retrying client already understands for "too many".
		code = http.StatusTooManyRequests
	case "settling":
		// Released after a push: CI/review own it until its head moves or the
		// settle window lapses. Not an error in the caller's claim, so 409
		// with the reason mirrors "held".
		code = http.StatusConflict
		out["reason"] = "item was released after a push and is settling with CI/review; it is offered again when its head moves or the settle window lapses"
	case laneClaimStatusWithheld:
		// Kept for another contributor (the round-robin, or a pull request's
		// own contributor): 409 like "held", so a worker takes its next
		// candidate. The caller's reason is in extra.
		code = http.StatusConflict
	case "not_held":
		out["reason"] = "no claim to renew or release for this item"
	case "not_in_lane":
		code = http.StatusConflict
	case clankerLaneStatusItemGone:
		// The item closed or merged under the holder: the claim was released
		// by this answer (clanker_lane_claims_gone.go). 409 with the reason,
		// like the other refusals a worker must stop on.
		code = http.StatusConflict
		out["reason"] = "item is no longer open work: it closed, merged or left the enumeration; the claim was released"
	case clankerLaneStatusBackingOff:
		// The item's previous holders vanished mid-work more than once: it is
		// held back for a bounded backoff instead of being handed straight to
		// the next worker. 409 like the other "pick another item" refusals;
		// the caller supplies not_before in extra.
		code = http.StatusConflict
		out["reason"] = "item is backing off: its previous holders vanished while working it; it is claimable again at not_before"
	case "no_lane":
		code = http.StatusConflict
	case claimStatusDrained:
		// Drain mode holds the role: nothing is wrong with the item, and the
		// caller's reason says when the hold ends.
		code = http.StatusConflict
	}
	for k, v := range extra {
		out[k] = v
	}
	writeJSONStatus(w, code, out)
}

// gateClaimRole resolves the caller and the role for a claim action, refusing a
// role with no lane with the table's reason. It returns the SANITIZED role the
// handlers must use for every downstream key.
func (s *Server) gateClaimRole(w http.ResponseWriter, r *http.Request, role string) (string, bool) {
	_, safeRole, ok := s.gateRoleWorkCaller(w, r, role)
	if !ok {
		return "", false
	}
	if lane := resolveClankerLane(s.laneConfig(), safeRole); lane.Kind == clankerLaneNone {
		writeClaimResult(w, "no_lane", clankerLaneClaim{}, nil, map[string]any{"role": safeRole, "reason": lane.Reason})
		return "", false
	}
	return safeRole, true
}

// claimInLane reports whether the item is currently in the role's lane, and
// returns the item's CANONICAL repository spelling (the review queue entry's
// repo, or the status snapshot's repo Full). Callers key every claim on that
// value, so a short name and a qualified name for one repository share one
// claim and one item cannot be held twice.
//
// login is the verified caller. The reviewer lane's admission depends on it
// (a reviewer is not offered its own PR, or a repository its verdict grant
// does not cover), so the claim must be decided for the same caller the
// listing was. withheld names the lane's reason when the item is there but
// withheld: the reviewer lane's code for this caller, the CI lane's
// nothing-to-push code, or an author-owned rework row's. It is empty for an
// item that is simply not there.
//
// known is false when the lane could not be READ rather than read as empty:
// there is no status snapshot yet, the rework tracker build failed, or the
// review queue's verdict artifact was unreadable. inLane then carries no
// information. The gone decision treats an unreadable lane as still holding
// the item: a claim is released only on a positive answer, never on a failed
// read.
//
// err is set only when the reviewer lane's verdict or dispatch state, or the
// adjudication lane's work file, could not be read (known is false then too). That is not "the item is not in the
// lane": the claim endpoint reports it as a fault instead of telling a worker
// to drop an item it could have claimed (#25994).
func (s *Server) claimInLane(ctx context.Context, login, role, repo string, number int) (canonicalRepo, withheld string, inLane, known bool, err error) {
	if s == nil {
		return "", "", false, false, nil
	}
	switch resolveClankerLane(s.laneConfig(), role).Kind {
	case clankerLaneReviewQueue:
		return s.claimInReviewQueueLane(login, repo, number)
	case clankerLaneCIQueue:
		// The CI queue is read from the stored enumeration (the same
		// snapshot the gone decision's first half already judged), so an
		// empty answer here is a positive one.
		canonicalRepo, withheld, inLane = s.claimInCIQueueLane(repo, number)
		return canonicalRepo, withheld, inLane, true, nil
	case clankerLaneAdjudication:
		canonicalRepo, withheld, inLane, known, err = s.claimInAdjudicationLane(repo, number, time.Now())
		if inLane || err != nil {
			return canonicalRepo, withheld, inLane, known, err
		}
		if yourRepo, why, asks := s.claimInYourTurn(repo, number); asks || why != "" && withheld == "" {
			return yourRepo, why, asks, true, nil
		}
		return canonicalRepo, withheld, inLane, known, nil
	case clankerLaneCadence:
		// The cadence lane's one item is the role's due turn
		// (clanker_cadence_lane.go): in the lane while a turn is due or a
		// live claim holds it, which is also what keeps the gone-item sweep
		// off a running turn's claim.
		canonicalRepo, inLane, known = s.claimInCadenceLane(role, repo, number)
		return canonicalRepo, "", inLane, known, nil
	}
	canonicalRepo, inLane, known = s.claimInIssueLane(ctx, login, role, repo, number)
	if !inLane {
		// An author-owned rework row the lane withholds answers with the
		// code its withheld row carries, as the reviewer lane does, so a
		// worker skips it instead of retrying the claim. A hive-authored
		// row answers "" here so the claim handler's own refusal names who
		// holds its head (the resident fixer, the rebase loop), words the
		// bare code would lose.
		withheld = s.authorOwnedReworkWithheldReason(ctx, role, repo, number)
	}
	return canonicalRepo, withheld, inLane, known, nil
}

// laneRepoMatches reports whether a lane item's repo spelling names the
// wanted repository, short or qualified.
func laneRepoMatches(have, want string) bool {
	have = normalizeClankerLaneRepo(have)
	return have == want || strings.HasSuffix(have, "/"+want)
}

// reviewerLaneHeadClaimable reports whether the swarm still owes the head a
// verdict: it has no aggregate verdict for its current head (!Reviewed), or it
// has one that is still being collected (ReviewIncomplete). The local reviewer
// farm applies the same rule client-side (bin/reviewer-farm.sh,
// `select(.reviewed != true or .review_incomplete == true)`). It is one rung
// of reviewerLaneAdmission, which is what the lane lists and claims by.
//
// ConfidenceScore is deliberately not read: it is a mergeability score capped
// at 3 by ConfidenceNeedsAttentionCap for any requires_human perspective, so a
// fully covered head can score 3 (see src/pkg/review/confidence.go).
func reviewerLaneHeadClaimable(entry ghpkg.ReviewQueueEntry) bool {
	return !entry.Reviewed || entry.ReviewIncomplete
}

// reviewerLaneVerdictRefusalFunc answers, for one queue entry, the refusal the
// external verdict route would give the lane's caller on that head for a
// reason that cannot change while the head stays the same. nil means the
// route cannot be asked (no forge client), so nothing is withheld on its
// behalf.
type reviewerLaneVerdictRefusalFunc func(entry ghpkg.ReviewQueueEntry) (ghpkg.ExternalVerdictStatus, bool)

// reviewerLaneVerdictRefusal binds the verdict route's head-bound refusals
// (ghpkg.Client.ExternalVerdictHeadRefusal, the same checks
// SubmitExternalVerdict runs) to the lane's caller. It installs the live
// review.external_verdicts grant first, exactly as the verdict route does
// before it submits, so the lane and the route read one grant. A hive with no
// forge client has no verdict route to mirror (it answers 503 for every
// head), so the lane withholds nothing on its behalf.
func (s *Server) reviewerLaneVerdictRefusal(login string) reviewerLaneVerdictRefusalFunc {
	if s == nil || s.deps == nil || s.deps.GHClient == nil {
		return nil
	}
	s.installExternalReviewerGrant()
	client := s.deps.GHClient
	onFile := client.ExternalVerdictsOnFile()
	return func(entry ghpkg.ReviewQueueEntry) (ghpkg.ExternalVerdictStatus, bool) {
		if status, refused := client.ExternalVerdictHeadRefusal(login, entry); refused {
			return status, true
		}
		if onFile(entry.Repo, entry.Number, entry.HeadSHA) {
			return ghpkg.ExternalVerdictRefusedDuplicate, true
		}
		return "", false
	}
}

// reviewerLaneVerdictRefusalReasons maps each head-bound verdict refusal onto
// the lane's withheld reason. rate_limited is deliberately absent: it depends
// on the clock, not on the head, so it is never a reason to withhold a head.
var reviewerLaneVerdictRefusalReasons = map[ghpkg.ExternalVerdictStatus]string{
	ghpkg.ExternalVerdictRefusedRedCI:        withheldReasonReviewRedCI,
	ghpkg.ExternalVerdictRefusedAuthor:       withheldReasonReviewOwnPR,
	ghpkg.ExternalVerdictRefusedUnauthorized: withheldReasonReviewNotGranted,
	ghpkg.ExternalVerdictRefusedDuplicate:    withheldReasonReviewSettled,
}

// reviewerLaneAdmission is the ONE predicate the reviewer lane lists, counts
// (offerable_total) and claims by, so the three cannot disagree. It returns
// the withheld reason for a head the lane must not offer the caller:
//
//   - review_settled: a settled aggregate verdict already answers this head
//     (reviewerLaneHeadClaimable), or every perspective's report is on file
//     and the aggregate has not been collected yet (ExternalVerdictsOnFile).
//   - review_stage: the stage engine has the PR in a stage that does not wait
//     on a reviewer (070 fixing, 071 needs-author, 072
//     returned-to-contributor, 085 needs-decision). A PR with no stage yet is
//     still reviewable.
//   - review_red_ci / review_own_pr / review_not_granted: the verdict route
//     would refuse this caller's verdict on this head (refusal), so the
//     review would be run in full and recorded nowhere.
//
// A head whose checks are still running is not this predicate's business: the
// verdict route admits it, and whether it is offered is the operator's
// setting (reviewWaitsForChecks), applied right after this one.
func reviewerLaneAdmission(entry ghpkg.ReviewQueueEntry, refusal reviewerLaneVerdictRefusalFunc) (reason string, withheld bool) {
	if !reviewerLaneHeadClaimable(entry) {
		return withheldReasonReviewSettled, true
	}
	if _, out := entry.OutOfReviewStage(); out {
		return withheldReasonReviewStage, true
	}
	if refusal == nil {
		// No verdict route to ask. A definitely red head is still rework,
		// not review: the queue entry says so by itself.
		if entry.ReworkRequired() {
			return withheldReasonReviewRedCI, true
		}
		return "", false
	}
	status, refused := refusal(entry)
	if !refused {
		return "", false
	}
	if reason, known := reviewerLaneVerdictRefusalReasons[status]; known {
		return reason, true
	}
	// A head-bound refusal this table does not name yet is still a refusal:
	// withhold it under the route's own status rather than offer a head the
	// route would refuse.
	return string(status), true
}

// reviewerLaneWithheldRow explains a head the reviewer lane will not offer,
// under the reason reviewerLaneAdmission gave. A stage withhold names the
// stage in its short phrase, so a row reads "at 072-returned-to-contributor"
// rather than only "not in a review stage".
func reviewerLaneWithheldRow(entry ghpkg.ReviewQueueEntry, reason string) clankerRoleWorkWithheld {
	short := withheldShortPhrase(AdmissionWithheldItem{Reason: reason})
	if reason == withheldReasonReviewStage {
		if stage, out := entry.OutOfReviewStage(); out {
			short = "at " + stage
		}
	}
	detail := withheldReasonLabel(reason)
	if reason == withheldReasonReviewChecksRunning && entry.ChecksWait != "" {
		// What it waits for and for how long, not only that it waits.
		detail += "; " + entry.ChecksWait
	}
	return clankerRoleWorkWithheld{
		Repo:     entry.Repo,
		Number:   entry.Number,
		Title:    entry.Title,
		URL:      entry.URL,
		Reason:   reason,
		Filtered: withheldFilteredKey(reason),
		Short:    short,
		Detail:   detail,
	}
}

func (s *Server) claimInReviewQueueLane(login, repo string, number int) (canonicalRepo, withheld string, inLane, known bool, err error) {
	// One entry, built now from the state a full rebuild reads: the claim no
	// longer waits for (or shares) a rebuild of the whole queue
	// (hivecommons/hive#26188).
	entry, found, err := s.reviewQueueEntryFor(repo, number, time.Now())
	if err != nil {
		// An unreadable reviewer lane is a fault on the hive, answered as
		// one (#25994): the claim is neither taken nor refused.
		return "", "", false, false, err
	}
	if !found {
		return "", "", false, true, nil
	}
	// A withheld head is listed as withheld, so it must not be claimable:
	// the same predicate the listing applied decides the claim.
	if reason, out := reviewerLaneAdmission(entry, s.reviewerLaneVerdictRefusal(login)); out {
		return "", reason, false, true, nil
	}
	if entry.ChecksRunning && s.reviewWaitsForChecks() {
		return "", withheldReasonReviewChecksRunning, false, true, nil
	}
	// Withheld from the listing while a swarm review is in flight, so
	// refused here too: listing and claiming must not disagree.
	if reviewerLaneDispatchPending(entry) {
		return "", withheldReasonInFlight, false, true, nil
	}
	return entry.Repo, "", true, true, nil
}

// reviewQueueSnapshotResultOrErr is one shared reviewer-lane snapshot build.
type reviewQueueSnapshotResultOrErr struct {
	snapshot reviewQueueSnapshotResult
	err      error
}

// reviewQueueBuilds shares one reviewer-lane queue rebuild among the
// worker-route callers of one server that ask while it runs. It lives here
// rather than on Server, beside its only callers.
var reviewQueueBuilds inflightGroup[reviewQueueSnapshotResultOrErr]

// reviewQueueSnapshotBuilder replaces the builder sharedReviewQueueSnapshot
// runs, in tests; nil means (*Server).reviewQueueSnapshot.
var reviewQueueSnapshotBuilder func(s *Server, now time.Time) (reviewQueueSnapshotResult, error)

// sharedReviewQueueSnapshot is reviewQueueSnapshot for the reviewer lane's
// listing: it rebuilds the whole review queue, and a fleet polls in the same
// second, so every worker paid for its own rebuild at once
// (hivecommons/hive#25981). Callers that arrive while a rebuild is running
// share it. Nothing is cached once it returns, so the answer is never older
// than one rebuild, and the claim store still decides who holds an item. The
// shared queue is read-only to callers. A claim does not come here: it builds
// the one entry it asks about (reviewQueueEntryFor).
//
// reviewQueueSnapshotBuilder, when a test sets it, replaces the whole build.
func (s *Server) sharedReviewQueueSnapshot() (reviewQueueSnapshotResult, error) {
	res, _ := reviewQueueBuilds.do(fmt.Sprintf("%p", s), func() reviewQueueSnapshotResultOrErr {
		if reviewQueueSnapshotBuilder != nil {
			snapshot, err := reviewQueueSnapshotBuilder(s, time.Now())
			return reviewQueueSnapshotResultOrErr{snapshot: snapshot, err: err}
		}
		// The parsed verdict and dispatch files are reused until they
		// change, as the claim path reuses them: a poll no longer re-parses
		// the whole verdict history.
		artifact, dispatch, err := reviewQueueState(true)
		if err != nil {
			return reviewQueueSnapshotResultOrErr{err: err}
		}
		return reviewQueueSnapshotResultOrErr{snapshot: s.reviewQueueSnapshotFrom(time.Now(), artifact, dispatch)}
	})
	return res.snapshot, res.err
}

// claimInCIQueueLane re-reads the lane at CLAIM time from the snapshot the
// last enumeration stored (not a live forge read). A PR whose newer
// enumeration shows it green is no longer a candidate, so the claim is
// refused rather than handed out; inside one enumeration cycle the PR is
// still claimable, which the role doc states. A head a worker reported
// nothing-to-push on is refused the same way: the listing withholds it, and
// the claim must not hand out what the listing names. withheld is then the
// code its withheld row carries; it is empty for a PR that is not in the lane.
func (s *Server) claimInCIQueueLane(repo string, number int) (canonicalRepo, withheld string, inLane bool) {
	want := normalizeClankerLaneRepo(repo)
	claims := s.clankerLaneClaims()
	for _, c := range s.clankerCIQueueCandidates() {
		if c.pr.Number == number && laneRepoMatches(c.repo, want) {
			if rec, standing := s.standingNoWork(claims, c.repo, c.pr.Number, c.pr.HeadSHA); standing {
				return c.repo, rec.withheldReason(), false
			}
			return c.repo, "", true
		}
	}
	return "", "", false
}

// claimInIssueLane is the issue lane's half of claimInLane. login is the
// claiming worker's verified identity: the fix queue's own rows re-read, for
// that login alone, the dispatch restrictions the relay path enforces on
// them. known is false when the lane could not be read: there is no status
// snapshot yet, or the rework tracker the author-owned half reads could not
// be built.
func (s *Server) claimInIssueLane(ctx context.Context, login, role, repo string, number int) (string, bool, bool) {
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if status == nil {
		return "", false, false
	}
	hub := &ContributeWSHub{server: s}
	want := normalizeClankerLaneRepo(repo)
	for _, r := range status.Repos {
		if normalizeClankerLaneRepo(r.Full) != want && normalizeClankerLaneRepo(r.Name) != want {
			continue
		}
		found := false
		forEachActionableIssue(nil, "", r.Full, r.ActionableIssues, func(issue map[string]any, ref worksource.Ref) {
			if ref.Number != number {
				return
			}
			if hub.issueMatchesAgentRole(role, r.Full, issue) {
				found = true
			}
		})
		if found {
			return r.Full, true, true
		}
	}
	// The issue lane also offers the board's 070-fixing PRs
	// (fixing_lane_eligibility.go) and, for the scanner, the claimed-stage
	// issues whose claim is no longer live (stalled_claim_lane.go), so a
	// claim of one must land. Each is re-read at claim time: an item that
	// left its stage, grew an owner or lost its red since it was listed is
	// refused rather than handed out.
	if canonical, ok := s.claimInFixingLane(ctx, role, repo, number); ok {
		return canonical, true, true
	}
	if canonical, ok := s.claimInStaleClaimLane(ctx, login, role, repo, number); ok {
		return canonical, true, true
	}
	// An author-owned rework PR is in the lane without being an actionable
	// issue: the fix list carries it (contribute_author_owned_lane.go), so the
	// claim must be accepted here too instead of answering not_in_lane.
	canonical, admitted, known := s.claimInAuthorOwnedReworkLane(ctx, role, repo, number)
	if admitted {
		return canonical, true, true
	}
	// The fix queue's own rows (fix_ci/fix_review with no stage) are listed
	// to this lane like every other source, so a claim of one must land too:
	// without this rung a lane worker that listed the row was answered
	// not_in_lane on every poll and never took it, while only the relay's
	// selectFixTask served it (hivecommons/hive#27099).
	if canonical, ok := s.claimInFixQueueLane(ctx, login, role, repo, number); ok {
		return canonical, true, true
	}
	if !known {
		// The rework tracker could not be read: the lane's answer is unknown
		// rather than empty, exactly as the author-owned rung reported it.
		return "", false, false
	}
	return "", false, true
}

// claimInFixQueueLane re-reads the fix queue's own half of the issue lane at
// CLAIM time and reports whether repo#number is a row the lane lists from the
// fix queue itself (a fix_ci/fix_review row with no stage, the half the
// websocket's selectFixTask also serves to relays). The board's 070 rows keep
// their own admission above (claimInFixingLane), and a pull request the board
// already offers or withholds is excluded here by the same key
// clankerIssueLaneItems excludes it with, so the listing and the claim agree
// on every row. login is the claiming worker: the rung also re-reads, for
// that login alone, the dispatch restrictions the relay path enforces on the
// same rows (takeableFixes) — a row the login is push-held from or cannot
// push with its own credential is not admitted, because the claim lends no
// key, and a row carrying the author's recorded direction is admitted to its
// author alone — unless a fixer already reported nothing to push on its head,
// which the relay path refuses the author too (takeableFixes). It returns the
// canonical repository spelling the fix queue carries.
func (s *Server) claimInFixQueueLane(ctx context.Context, login, role, repo string, number int) (string, bool) {
	hub := s.contributeHub
	if hub == nil {
		return "", false
	}
	want := normalizeClankerLaneRepo(repo)
	fixingItems, fixingWithheld := s.clankerFixingLaneItems(ctx, role)
	queued := make(map[string]bool, len(fixingItems)+len(fixingWithheld))
	for _, it := range fixingItems {
		queued[clankerLaneClaimKey(role, it.Repo, it.Number)] = true
	}
	for _, w := range fixingWithheld {
		queued[clankerLaneClaimKey(role, w.Repo, w.Number)] = true
	}
	items, fixWithheld := s.clankerFixLaneItems(ctx, role)
	for _, it := range clankerFixQueueItemsExcluding(items, queued) {
		if it.Number == number && laneRepoMatches(it.Repo, want) {
			if !hub.fixQueueRowClaimableBy(ctx, login, it.Repo, it.Number) {
				return "", false
			}
			return it.Repo, true
		}
	}
	// A directed row the listing withholds from workers generally
	// (withheldReasonAuthorDirection) is still the author's own to claim: the
	// relay path offers it to the author's relay alone
	// (contribute_fix_push_access.go), so the claim admits the author and
	// nobody else, under the same push rule as every other row.
	for _, w := range fixWithheld {
		if w.Reason != withheldReasonAuthorDirection || w.Number != number || !laneRepoMatches(w.Repo, want) {
			continue
		}
		if queued[clankerLaneClaimKey(role, w.Repo, w.Number)] {
			continue
		}
		if !strings.EqualFold(w.ClaimedBy, login) {
			return "", false
		}
		// The listing withholds a directed row before its nothing-to-push
		// check runs (clankerFixLaneItems names the direction first), but
		// the relay path applies that check to the author's own row too
		// (takeableFixes → laneNoWorkWithheld), so the claim re-reads it
		// here: a head a fixer already reported nothing to push on
		// (hivecommons/hive#25979) is not the author's to take back through
		// the lane either (hivecommons/hive#27099 review).
		if _, held := s.laneNoWorkWithheld(s.clankerLaneClaims(), w.Repo, w.Number, s.lanePRHead(ctx, w.Repo, w.Number), "", ""); held {
			return "", false
		}
		if !hub.fixQueueRowClaimableBy(ctx, login, w.Repo, w.Number) {
			return "", false
		}
		return w.Repo, true
	}
	return "", false
}

// canonicalLaneRepo resolves a caller's repo spelling to the status snapshot's
// canonical owner/name when it names a known repository, and otherwise returns
// the normalized input. Renew and release have no item to match against, so
// they canonicalize through the snapshot the same way a claim does.
func (s *Server) canonicalLaneRepo(repo string) string {
	if s == nil {
		return repo
	}
	want := normalizeClankerLaneRepo(repo)
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if status != nil {
		for _, r := range status.Repos {
			if normalizeClankerLaneRepo(r.Full) == want || normalizeClankerLaneRepo(r.Name) == want {
				return r.Full
			}
		}
	}
	return repo
}

// handleClankerRoleWorkClaim serves POST /api/contribute/role-work/claim.
func (s *Server) handleClankerRoleWorkClaim(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeClankerRoleClaimRequest(w, r)
	if !ok {
		return
	}
	role, ok := s.gateClaimRole(w, r, req.Role)
	if !ok {
		return
	}
	if hold, held := producerDrainHoldsRole(s.laneConfig(), role, time.Now().UTC()); held {
		writeClaimResult(w, claimStatusDrained, clankerLaneClaim{}, nil, map[string]any{
			"role":    role,
			"refusal": taskUnavailableProducerDrain,
			"reason":  producerDrainMessage("producer role "+role, hold),
			"drain":   producerDrainInfoOf(hold),
		})
		return
	}
	username := s.resolveVerifiedContributorIdentity(r)
	lane := resolveClankerLane(s.laneConfig(), role)
	// A reviewer item another worker holds right now is answered from the
	// claim store alone, before the lane is read: "held" is the answer
	// whatever the lane says, and a fleet that collides on one row must not
	// each pay a lane read to learn it (hivecommons/hive#26188).
	if blocked, held := s.reviewLaneForeignHolder(lane.Kind, role, req.Repo, req.Number, laneClaimHolder(username, req.Instance)); held {
		writeClaimResult(w, "held", clankerLaneClaim{}, &blocked, map[string]any{
			"role": role, "repo": blocked.Repo, "number": req.Number,
		})
		return
	}
	// An unreadable reviewer lane is a fault on the hive, answered as one
	// (#25994). Any other unreadable lane (known=false, no err) is refused
	// like an empty one: the worker picks another item, and a retry re-asks.
	// The gone decision fails closed on both.
	canonicalRepo, withheldReason, inLane, known, laneErr := s.claimInLane(r.Context(), username, role, req.Repo, req.Number)
	if laneErr != nil {
		writeWorkerRouteFailure(w, r, http.StatusInternalServerError, workerRouteReasonReviewStateUnreadable,
			"the "+role+" lane could not be read, so the claim was neither taken nor refused; the cause is in the hive's log", laneErr.Error(), 0)
		return
	}
	// Ahead of the not-in-lane answers, so the refusal of a carried pull
	// request always names the stack (hivecommons/hive#28122).
	if lane.Kind == clankerLaneIssues && !s.laneItemIsActionableIssue(s.canonicalLaneRepo(req.Repo), req.Number) {
		if detail, carried := s.stackCarriedClaimHold(r.Context(), req.Repo, req.Number); carried {
			writeClaimResult(w, "not_in_lane", clankerLaneClaim{}, nil, map[string]any{
				"role": role, "repo": s.canonicalLaneRepo(req.Repo), "number": req.Number,
				"withheld_reason": withheldReasonInFlight,
				"reason":          "item is withheld from the " + role + " lane: " + detail,
			})
			return
		}
	}
	if !inLane {
		reason := "item is not in the " + role + " lane"
		if lane.Kind == clankerLaneCIQueue {
			// Name the most likely cause, so a worker that loses a
			// red-to-green race knows to pick another item instead of
			// retrying this one.
			reason = "item is not currently in the CI queue: its checks may have gone green, or a hive fixer may have taken it, since it was listed"
		}
		if lane.Kind == clankerLaneAdjudication && !known {
			reason = adjudicationLaneNotWrittenReason
		}
		if lane.Kind == clankerLaneCadence {
			// Either the item is not the turn item, or the cadence moved
			// under the listing (a turn started in between, or the lane's
			// own minimum spacing now holds an unpaced role): the lane's
			// decision says which and when the next turn is due.
			reason = "item is not the cadence lane's turn item"
			if due, cadence := s.cadenceLaneDecision(role, time.Now().UTC()); !due {
				reason = cadence.Reason
			}
		}
		extra := map[string]any{
			"role": role, "repo": req.Repo, "number": req.Number,
			"reason": reason,
		}
		if withheldReason != "" {
			// The item is in the queue but the lane withholds it from this
			// caller: answer with the reason the listing's withheld row
			// carries, so a worker skips it instead of retrying the claim.
			extra["withheld_reason"] = withheldReason
			extra["reason"] = "item is withheld from the " + role + " lane: " + withheldReasonLabel(withheldReason)
		} else if reason, detail := s.hiveAuthoredReworkWithheld(r.Context(), lane.Kind, role, req.Repo, req.Number); reason != "" {
			// A hive-authored rework row the lane withholds (the resident
			// fixer is on its head, the hive's rebase loop has it, ...):
			// answered with the words its withheld row carries, so the
			// worker knows who has it (hivecommons/hive#26253).
			extra["withheld_reason"] = reason
			extra["reason"] = "item is withheld from the " + role + " lane: " + detail
		} else if rec, ok := s.clankerLaneClaims().noWorkAtHead(s.canonicalLaneRepo(req.Repo), req.Number, ""); ok && lane.Kind == clankerLaneIssues {
			// A fixer reported nothing to push on this pull request and its
			// head has not moved: say so, as the listing's withheld row does.
			extra["withheld_reason"] = rec.withheldReason()
			extra["reason"] = "item is withheld from the " + role + " lane: " + withheldReasonLabel(rec.withheldReason())
		} else if lane.Kind == clankerLaneAdjudication && s.adjudicationPRClosed(req.Repo, req.Number, time.Now()) {
			extra["withheld_reason"] = adjudicationRefusalClosed
			extra["reason"] = adjudicationClosedSentence
		}
		writeClaimResult(w, "not_in_lane", clankerLaneClaim{}, nil, extra)
		return
	}
	lane = s.yourTurnClaimLane(lane, canonicalRepo, req.Number)
	// The adjudication lane's work file lags the forge by minutes: the pull
	// request itself says whether it is still open and unruled.
	if lane.Kind == clankerLaneAdjudication && s.refuseAdjudicationClaim(w, r, role, canonicalRepo, req.Number) {
		return
	}
	// One issue, one worker (hivecommons/hive#26157). A claim on an issue is
	// decided by the admission ladder the listing uses, run now: an issue the
	// listing would withhold (an open pull request covers it, a cooldown, a
	// hold, ...) is refused with that reason, and an issue a relay is working
	// from task selection is refused as held, by name. The forge is read here,
	// before the exclusion lock below is taken.
	conflictOnly := ""
	if lane.Kind == clankerLaneIssues {
		if refusal := s.issueLaneClaimAdmission(r.Context(), role, canonicalRepo, req.Number, laneClaimHolder(username, req.Instance)); refusal != nil {
			writeIssueLaneClaimRefusal(w, role, canonicalRepo, req.Number, refusal)
			return
		}
		// A hive-authored rework row goes only to a worker that can push the
		// PR's branch with its own login: the claim lends no credential, so a
		// claim that could only fail is refused here, with the reason
		// (hivecommons/hive#26253). Read before the exclusion lock is taken.
		// An issue is never a rework row, so it pays no tracker read.
		if !s.laneItemIsActionableIssue(canonicalRepo, req.Number) {
			reason := s.ownCannotPushRefusal(canonicalRepo, req.Number, "", username)
			if reason != "" {
				// The head is read only when a report stands: a new one lifts it.
				reason = s.ownCannotPushRefusal(canonicalRepo, req.Number, s.lanePRHead(r.Context(), canonicalRepo, req.Number), username)
			}
			if reason == "" {
				reason = s.hiveAuthoredReworkClaimRefusal(r.Context(), username, canonicalRepo, req.Number)
			}
			if reason == "" && s.simpleWorkflow() {
				// Any worker is offered any pull request that needs a fix, so
				// the push check covers every author.
				reason = s.hiveAuthoredReworkPushRefusal(r.Context(), username, canonicalRepo, req.Number)
			}
			if reason != "" {
				writeClaimResult(w, "not_in_lane", clankerLaneClaim{}, nil, map[string]any{
					"role": role, "repo": canonicalRepo, "number": req.Number,
					"withheld_reason": filterReworkCannotPush, "reason": reason,
				})
				return
			}
			// The row's conflict may predate the push that resolved it: read
			// the pull request now, as the relay path does before a hand-out
			// (hivecommons/hive#28105). A held row is a renewal or is refused
			// as held below: neither is a hand-out, so neither costs a read.
			if _, held := s.clankerLaneClaims().liveClaimForRoleItem(role, canonicalRepo, req.Number); !held {
				conflictOnly = s.laneConflictOnlyReason(r.Context(), canonicalRepo, req.Number)
			}
			if conflictOnly != "" {
				if head, cleared := s.laneConflictCleared(r.Context(), canonicalRepo, req.Number, conflictOnly); cleared {
					s.logger.Info("lane: claim refused, the conflict it was offered for is gone", "role", role, "repo", canonicalRepo, "pr", req.Number, "reason", conflictOnly, "head", shortSHA(head))
					writeClaimResult(w, "not_in_lane", clankerLaneClaim{}, nil, map[string]any{
						"role": role, "repo": canonicalRepo, "number": req.Number,
						"withheld_reason": laneRefusalConflictCleared,
						"reason":          "item is withheld from the " + role + " lane: " + laneConflictClearedDetail,
					})
					return
				}
			}
		}
	}
	claims := s.clankerLaneClaims()
	if claims == nil {
		jsonError(w, "claim store unavailable", http.StatusServiceUnavailable)
		return
	}
	// The role-work surface honors the same per-login cap the relay admits
	// against. The count and the take are one locked step inside the store,
	// so racing claims cannot each see room; a runner that already holds this
	// item is renewing, not adding a runner, and is never refused.
	// In simple mode the lane verdict above already read the settlement against
	// the pull request's current head.
	laneDecidedSettling := s.simpleWorkflow() && lane.Kind == clankerLaneIssues && !s.laneItemIsActionableIssue(canonicalRepo, req.Number)
	if !laneDecidedSettling && claims.settledFor(role, canonicalRepo, req.Number, "") {
		writeClaimResult(w, "settling", clankerLaneClaim{}, nil, map[string]any{
			"role": role, "repo": canonicalRepo, "number": req.Number,
		})
		return
	}
	// The issue lane's turn item may read GitHub — the rework's across-roles
	// probe asks, per idle preferred relay, the same push question the
	// hand-out asks — so it is built here, before the exclusion lock below
	// is taken: under that lock a slow forge would stall every lane claim
	// and fix booking for as long as there are relays to ask (the review
	// lane's item reads no forge and is built under the lock as before). A
	// renewal of the caller's own claim asks no turn, so its item is not
	// built. The live claim is read here with the item, so a claim that
	// lapses between the two is answered as the renewal it began as.
	holder := laneClaimHolder(username, req.Instance)
	var reworkItem rotationItem
	reworkRotated := false
	if lane.Kind == clankerLaneIssues {
		if own, ok := claims.liveClaim(role, canonicalRepo, req.Number); !ok || !strings.EqualFold(own.Holder, holder) {
			reworkRotated = true
			reworkItem = s.laneRotationItem(r.Context(), role, req.Model, canonicalRepo, req.Number)
		}
	}
	// One PR, one fixer, whichever channel it came through
	// (hivecommons/hive#25978). A fixing claim is refused as held, by name,
	// while a relay is working the same pull request from the fix queue or
	// another role's lane holds a fixing claim on it. The check and the take
	// below are one step under the fixer exclusion lock, which the fix
	// queue's booking takes too, so a claim and a dispatch of one PR at the
	// same instant cannot both be granted. A review-lane claim is a
	// different kind of work and is not checked. The lock is released when
	// the handler returns: the answer it writes last is a small buffered
	// JSON body, not a wait on the client.
	fixer, viaFixQueue, unlockFixers := s.lockLaneFixClaim(lane.Kind, role, canonicalRepo, req.Number, holder)
	defer unlockFixers()
	if fixer != nil {
		unlockFixers()
		heldExtra := map[string]any{"role": role, "repo": canonicalRepo, "number": req.Number}
		if viaFixQueue {
			heldExtra["reason"] = "a relay is already fixing this pull request from the fix queue: held by " + fixer.Holder + " until " + fixer.ExpiresAt.UTC().Format(time.RFC3339)
		} else if fixer.Source == fixerHolderSourceResidentFixer {
			heldExtra["reason"] = "the hive's resident fixer already holds a pending fix kick on this pull request (agent " + fixer.Holder + "): the lane takes it back once that fix lands a head or its window lapses"
		} else if fixer.Source == issueHolderSourceRelayTask {
			heldExtra["reason"] = relayIssueHeldReason(*fixer)
		}
		writeClaimResult(w, "held", clankerLaneClaim{}, fixer, heldExtra)
		return
	}
	// A pull request is never under review and under adjudication at once.
	// lockLaneFixClaim takes no lock for the review queue, so that side takes
	// the same mutex here; both checks then run under it through the claim.
	if lane.Kind == clankerLaneReviewQueue {
		claims.fixerExclusionMu.Lock()
		defer claims.fixerExclusionMu.Unlock()
	}
	if blocker, why := s.reviewAdjudicationConflict(lane.Kind, canonicalRepo, req.Number); blocker != nil {
		writeClaimResult(w, "held", clankerLaneClaim{}, blocker, map[string]any{
			"role": role, "repo": canonicalRepo, "number": req.Number, "reason": why,
		})
		return
	}
	// Capacity is the relay's fan-out when it advertised one, still bounded
	// by the grant's max_runners (clankerLaneCapacity). A single-capacity
	// relay holds one item; a relay with subagents may hold as many as it can
	// run, so one relay can keep several lanes busy. The fan-out bounds ONE
	// worker instance; the grant's max_runners separately bounds the login's
	// whole fleet of instances, so a farm of workers behind one login cannot
	// multiply the grant's cap by minting instance strings.
	limit := s.clankerLaneCapacity(username, role)
	fleetLimit := s.clankerGrantMaxRunners(username, role)
	// WHO may take it (hivecommons/hive#26265). The lane has no server-side
	// "who is next" of its own: every worker lists the same rows and the
	// first claim used to win, so the login with the most workers took
	// nearly everything. A new claim on an issue lane or the reviewer lane
	// (hivecommons/hive#26271) is granted only when
	// it is the caller's contributor's turn; otherwise it is answered
	// `withheld` with the reason, and the turn passes on by itself at
	// contribute.round_robin_turn_pass_after. A renewal of the caller's own
	// claim is not a hand-out and is never asked.
	var turnItem rotationItem
	turn := rotationVerdict{}
	rotated := false
	if lane.Kind == clankerLaneReviewQueue {
		if own, ok := claims.liveClaim(role, canonicalRepo, req.Number); !ok || !strings.EqualFold(own.Holder, holder) {
			rotated = true
			// A review is never kept for the pull request's author
			// (hivecommons/hive#26271).
			turnItem = s.laneReviewRotationItem(canonicalRepo, req.Number)
			turn = s.laneRotationVerdict(role, username, req.Model, turnItem, time.Now())
		}
	} else if reworkRotated {
		// The issue lane's item was built before the exclusion lock was
		// taken, with the live claim read that decided it is a hand-out.
		rotated = true
		turnItem = reworkItem
		turn = s.laneRotationVerdict(role, username, req.Model, turnItem, time.Now())
	}
	if turn.Withheld {
		extra := map[string]any{
			"role": role, "repo": canonicalRepo, "number": req.Number,
			"withheld_reason": turn.Reason,
			"turn":            turn.For,
			"held_by":         turn.For,
			"reason":          rotationWithheldSentence(turn),
		}
		if !turn.Until.IsZero() {
			extra["turn_until"] = laneClaimWireTime(turn.Until)
		}
		writeClaimResult(w, laneClaimStatusWithheld, clankerLaneClaim{}, nil, extra)
		return
	}
	// takeLaneClaim keeps the stage-070 fixing rows exclusive per pull
	// request across the issue lanes and the CI queue (this PR) while the
	// rotation above decides whose turn it is (upstream #26265).
	claim, status, blocked, running, fleetCapped := s.takeLaneClaim(r.Context(), claims, lane, role, canonicalRepo, req.Number, holder, limit, username, fleetLimit)
	if rotated && status == "claimed" {
		s.laneRotationGranted(role, username, holder, req.Model, req.Number, turnItem, turn.Continuity, time.Now())
		if s.laneClaimBooksSimpleTurn(canonicalRepo, req.Number, reworkRotated) {
			// Booked outside the exclusion lock: it reads the tracker.
			unlockFixers()
			s.simpleLaneClaimed(r.Context(), canonicalRepo, req.Number, time.Now())
			if !s.laneItemIsActionableIssue(canonicalRepo, req.Number) {
				s.openFixAttempt(canonicalRepo, req.Number, s.lanePRHead(r.Context(), canonicalRepo, req.Number), username, req.Model, time.Now())
			}
		}
	}
	if status == "claimed" && lane.Kind == clankerLaneYourTurn {
		s.noteYourTurnHandOut(canonicalRepo, req.Number)
	}
	if status == "claimed" && lane.Kind == clankerLaneIssues {
		claims.noteClaimConflictOnly(role, canonicalRepo, req.Number, holder, conflictOnly)
		recordLaneRebaseDelivery(canonicalRepo, req.Number, time.Now())
	}
	extra := map[string]any{
		"role": role, "repo": canonicalRepo, "number": req.Number, "capacity": limit,
		// The live claim lifetime, so a worker renews at a fraction of what
		// the store actually applies instead of guessing a compiled-in value.
		"claim_ttl_s": int(claims.claimTTL() / time.Second),
	}
	if status == clankerLaneStatusBackingOff {
		if rec, ok := claims.deadHolderBackoff(role, canonicalRepo, req.Number); ok {
			extra["not_before"] = rec.NotBefore
			extra["attempts"] = rec.Attempts
		}
	}
	if status == "at_cap" {
		extra["running"] = running
		if fleetCapped {
			extra["max_runners"] = fleetLimit
			extra["reason"] = fmt.Sprintf("contributor %q's workers already hold %d claim(s) of agent role %q together, the grant's max_runners of %d for the whole fleet of %q's worker instances; finish or release one, or ask an operator to raise the limit", username, running, role, fleetLimit, username)
		} else {
			extra["max_runners"] = limit
			extra["reason"] = fmt.Sprintf("contributor %q is already holding %d claim(s) of agent role %q, the capacity of %d for this worker instance (the relay's advertised fan-out, bounded by max_runners on its hub.clanker_agent_grants entry); finish or release one, or ask an operator to raise the limit", holder, running, role, limit)
		}
	}
	if (status == "claimed" || status == "renewed") && lane.Kind == clankerLaneIssues {
		// A pull request on an issue role's lane is fixing work: remember
		// the head this turn starts from (lanePRHead, the one head reader
		// the lanes share, clanker_lane_no_work.go), so a release without
		// a head is counted against it (hivecommons/hive#25999). The
		// reviewer and CI lanes record their results elsewhere and are not
		// counted.
		claims.bindClaimHead(role, canonicalRepo, req.Number, holder, s.lanePRHead(r.Context(), canonicalRepo, req.Number))
	}
	if (status == "claimed" || status == "renewed") && lane.Kind == clankerLaneIssues {
		if rel, released := s.claimsLedger().IdleDraftRelease(canonicalRepo, req.Number); released {
			extra["released_drafts"], extra["released_drafts_note"] = rel.Drafts, releasedDraftPromptSection(canonicalRepo, req.Number, rel)
		}
	}
	if (status == "claimed" || status == "renewed") && lane.Kind == clankerLaneReviewQueue {
		s.bindReviewClaimHead(claims, role, canonicalRepo, req.Number, holder)
	}
	if status == "claimed" && lane.Kind == clankerLaneCadence {
		// The claim IS the turn's start (clanker_cadence_lane.go): the
		// cadence clock restarts here, exactly as it does for an allowed
		// producer-allowed answer, and the worker quotes the turn id back
		// if it reports the turn itself.
		turn := s.noteCadenceTurnStarted(role, username, time.Now().UTC())
		extra["turn_id"] = turn.TurnID
	}
	writeClaimResult(w, status, claim, blocked, extra)
}

// handleClankerRoleWorkRenew serves POST /api/contribute/role-work/renew.
func (s *Server) handleClankerRoleWorkRenew(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeClankerRoleClaimRequest(w, r)
	if !ok {
		return
	}
	role, ok := s.gateClaimRole(w, r, req.Role)
	if !ok {
		return
	}
	username := s.resolveVerifiedContributorIdentity(r)
	claims := s.clankerLaneClaims()
	if claims == nil {
		jsonError(w, "claim store unavailable", http.StatusServiceUnavailable)
		return
	}
	repo := s.canonicalLaneRepo(req.Repo)
	holder := laneClaimHolder(username, req.Instance)
	// A claim is a lease on OPEN work: when the item has closed or merged the
	// heartbeat is refused by name and the claim released, instead of being
	// extended for as long as the worker's turn runs (hivecommons/hive#25952).
	if s.releaseGoneClaimOnRenew(r.Context(), claims, role, repo, req.Number, holder) {
		writeClaimResult(w, clankerLaneStatusItemGone, clankerLaneClaim{}, nil, map[string]any{
			"role": role, "repo": repo, "number": req.Number,
		})
		return
	}
	// A renewal needs a sign of work on the issue, not only a live worker.
	if s.releaseQuietLaneClaim(claims, role, repo, req.Number, holder) {
		writeClaimResult(w, "not_held", clankerLaneClaim{}, nil, map[string]any{
			"role": role, "repo": repo, "number": req.Number,
			"reason": "this claim showed no comment, commit or pull request on the issue for " + s.contributeHub.claimNoEvidenceWindow().String() + ", so it was released to the next worker",
		})
		return
	}
	// A review of a head that a new commit replaced is over: the verdict could
	// not be recorded (hivecommons/hive#27819).
	if s.releaseMovedReviewClaim(claims, role, repo, req.Number, holder) {
		writeClaimResult(w, "not_held", clankerLaneClaim{}, nil, map[string]any{
			"role": role, "repo": repo, "number": req.Number,
			"withheld_reason": withheldReasonReviewHeadMoved,
			"reason":          withheldReasonLabel(withheldReasonReviewHeadMoved),
		})
		return
	}
	claim, status, blocked := claims.Renew(role, repo, req.Number, holder)
	writeClaimResult(w, status, claim, blocked, map[string]any{
		"role": role, "repo": repo, "number": req.Number,
		"claim_ttl_s": int(claims.claimTTL() / time.Second),
	})
}

// handleClankerRoleWorkRelease serves POST /api/contribute/role-work/release.
// Outcome is advisory ("completed", "failed", "abandoned"); the result itself
// is recorded where the hive already records it for the role: the review
// verdict artifact for the reviewer lane, the pushed head's checks for the CI
// lane, the forge for an issue lane. Two outcomes are acted on, on an issue
// lane's pull request items: "superseded" and "no_work_needed"
// (recordLaneNoWorkOutcome, hivecommons/hive#25979).
func (s *Server) handleClankerRoleWorkRelease(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeClankerRoleClaimRequest(w, r)
	if !ok {
		return
	}
	role, ok := s.gateClaimRole(w, r, req.Role)
	if !ok {
		return
	}
	username := s.resolveVerifiedContributorIdentity(r)
	claims := s.clankerLaneClaims()
	if claims == nil {
		jsonError(w, "claim store unavailable", http.StatusServiceUnavailable)
		return
	}
	repo := s.canonicalLaneRepo(req.Repo)
	holder := laneClaimHolder(username, req.Instance)
	releaseLane := resolveClankerLane(s.laneConfig(), role)
	// An adjudication verdict is delivered before the claim is let go, so a
	// verdict that could not be recorded leaves the worker holding the item.
	var adjudicated map[string]any
	if releaseLane.Kind == clankerLaneAdjudication && isAdjudicationOutcome(req.Outcome) {
		done, alone := claims.beginAdjudicationDelivery(role, repo, req.Number)
		if !alone {
			jsonError(w, "a verdict on this pull request is already being recorded by another release of this claim; this one wrote nothing", http.StatusConflict)
			return
		}
		defer done()
		delivered, handled := s.deliverAdjudicationOnRelease(w, r, role, repo, holder, req)
		if handled {
			return
		}
		adjudicated = delivered
	}
	// A superseded report is checked on the forge, which takes seconds. The
	// claim keeps the pull request from the fix queue until the answer is
	// recorded, so it is released after that (hivecommons/hive#28029).
	var noWork map[string]any
	reported := false
	if strings.EqualFold(strings.TrimSpace(req.Outcome), clankerLaneOutcomeSuperseded) {
		if own, ok := claims.claimRecord(role, repo, req.Number); ok && strings.EqualFold(own.Holder, holder) {
			noWork, reported = s.recordLaneNoWorkOutcome(r.Context(), role, repo, req, holder), true
		}
	}
	conflictOnly := "" // read before the release drops the claim
	if own, ok := claims.claimRecord(role, repo, req.Number); ok && strings.EqualFold(own.Holder, holder) {
		conflictOnly = own.ConflictOnly
	}
	status, blocked, settled := claims.ReleaseWithOutcome(role, repo, req.Number, holder, req.Outcome, req.Reason, req.HeadSHA)
	if status == "released" && releaseLane.Kind == clankerLaneCadence {
		// The release ends the turn the claim started
		// (clanker_cadence_lane.go): the outcome becomes the turn's status
		// and the worker's issue counts are recorded on it.
		s.noteLaneTurnIssues(role, req.Issues)
		s.finishCadenceTurnOnRelease(role, req.Outcome, req.IssuesFiled, req.IssuesVerified, time.Now().UTC())
	}
	extra := map[string]any{
		"role": role, "repo": repo, "number": req.Number,
		"outcome": strings.TrimSpace(req.Outcome),
		// The reason is echoed and recorded. "no_head" is the explicit
		// "finished without pushing anything" answer: the item is released
		// back to the queue (never held) and the record says why.
		"reason":   strings.TrimSpace(req.Reason),
		"settled":  settled,
		"head_sha": strings.TrimSpace(req.HeadSHA),
	}
	if status == "released" && !reported {
		// A conflict that cleared during the turn is no finding about the
		// pull request, so it is answered without being recorded.
		noWork = s.conflictClearedNoWork(r.Context(), repo, req, conflictOnly)
		if noWork == nil {
			noWork = s.recordLaneNoWorkOutcome(r.Context(), role, repo, req, holder)
		}
	}
	if noWork != nil {
		extra["no_work"] = noWork
	}
	if status == "released" {
		if !settled && clankerLaneReleaseEndedTurn(req.Outcome, req.Reason) {
			s.addNoProgressToReleaseAnswer(r.Context(), extra, claims, role, repo, req.Number)
		}
	}
	for k, v := range adjudicated {
		extra[k] = v
	}
	switch lane := releaseLane; lane.Kind {
	case clankerLaneAdjudication:
		extra["result_path"] = "this release: outcome repair, de-escalate, recommend-close or hand-off, with the evidence in reason (and next_step for hand-off)"
	case clankerLaneCadence:
		// The turn's own record is the result path: the release's outcome
		// and issue counts close the turn the claim started.
		extra["result_path"] = "this release: the turn's outcome and issue counts, recorded on the role's turn record"
	case clankerLaneReviewQueue:
		extra["result_path"] = "/api/contribute/review-verdict"
	case clankerLaneCIQueue:
		// The CI result is the fix itself: a push by the claimant's own
		// login whose failing checks go green on the forge. Release only
		// frees the claim.
		extra["result_path"] = "forge: a push to the PR head, with the claimant's own login, that turns the failing checks green"
	default:
		extra["result_path"] = "forge"
	}
	writeClaimResult(w, status, clankerLaneClaim{}, blocked, extra)
}

// clankerLaneCapacity is how many lane items one of the login's worker
// instances may hold for role at once: the relay's advertised fan-out, bounded
// by the grant's max_runners.
//
// The fan-out is read from the relay's OWN auth_response capabilities: the
// `parallel_sessions` capability's ParallelSessions (total sessions including
// the primary), or MaxParallelFixes sub-sessions beside the primary. A relay
// that advertises neither has capacity 1: it can work one item, so a second
// claim is refused at_cap rather than stacked onto a relay that cannot run it
// in parallel. max_runners on the grant, when set, still lowers the number (it
// never raises it), so the operator's cap keeps winning; the grant's
// max_runners also bounds the login's whole fleet of instances together on
// the claim endpoint (ClaimFleetCapped), so a farm of workers sharing one
// login cannot multiply it.
func (s *Server) clankerLaneCapacity(login, role string) int {
	fanout := 1
	if s != nil && s.contributeHub != nil {
		if n := s.contributeHub.relayFanoutCapacity(login); n > fanout {
			fanout = n
		}
	}
	if grant := s.clankerGrantMaxRunners(login, role); grant > 0 && grant < fanout {
		return grant
	}
	return fanout
}

// relayFanoutCapacity is the largest fan-out any live connection of login
// advertised. A relay that declared no parallel capability answers 1.
func (h *ContributeWSHub) relayFanoutCapacity(login string) int {
	if h == nil || strings.TrimSpace(login) == "" {
		return 1
	}
	h.mu.RLock()
	conns := make([]*ContributorConnection, 0, len(h.connections))
	for _, c := range h.connections {
		conns = append(conns, c)
	}
	h.mu.RUnlock()
	best := 1
	for _, c := range conns {
		if c == nil || c.profile == nil || !strings.EqualFold(c.profile.GitHubUsername, login) {
			continue
		}
		c.mu.Lock()
		caps := c.capabilities
		if caps == nil {
			c.mu.Unlock()
			continue
		}
		// ParallelSessions counts the primary session; MaxParallelFixes counts
		// sub-sessions BESIDE the primary, so its total is one more.
		n := caps.ParallelSessions
		if caps.MaxParallelFixes > 0 && caps.MaxParallelFixes+1 > n {
			n = caps.MaxParallelFixes + 1
		}
		c.mu.Unlock()
		if n > best {
			best = n
		}
	}
	return best
}

// clankerRoleLaneDemand counts the runnable work a role's OWN lane offers
// right now: the review queue's depth for a review-lane role, the CI queue's
// for a CI-lane role, and the actionable issues matching the role's lane
// filters for an issue-lane role. The lane-agnostic fix queue (red PRs and
// change-requested PRs) is deliberately NOT counted: it is offered to every
// issue lane, so counting it would make every granted role "busy" whenever any
// PR is red — the exact false "no runner registered" warning this feeds was
// reported on roles whose own lanes are empty and whose runners the autoscaler
// deliberately keeps at zero. None of the three reads touches the forge —
// they are the same snapshots GET /api/contribute/role-work serves — but the
// review lane's is the dearest (reviewQueueSnapshot re-reads the
// verdict/dispatch artifacts and re-ranks the queue), which is why this is
// only consulted for a granted role with no live authorized runner, never per
// roster row. The OFFERABLE depth (items no live claim holds, and no admission
// ladder refusal) is #25681's contribute_offerability.go surface: a scaler
// reads that, not this raw count.
func (s *Server) clankerRoleLaneDemand(role string) int {
	if s == nil {
		return 0
	}
	switch resolveClankerLane(s.laneConfig(), role).Kind {
	case clankerLaneReviewQueue:
		snapshot, err := s.reviewQueueSnapshot(time.Now())
		if err != nil {
			return 0
		}
		return len(snapshot.Queue)
	case clankerLaneAdjudication:
		return s.adjudicationLaneDemand(time.Now())
	case clankerLaneCIQueue:
		_, _, offerable, _ := s.clankerCIQueueItems(role, 1)
		return offerable
	case clankerLaneCadence:
		// One item while a turn is due, zero while the cadence holds the
		// role: the same signal the listing's offerable_total carries.
		return s.cadenceLaneOfferable(role, time.Now())
	case clankerLaneIssues:
		// The whole lane, not a page of one: the count rides the warning's
		// reason ("N item(s) are waiting in its lane"), so a capped page
		// would always say 1. The OFFERABLE count, not the raw lane: the
		// demand this warns about is work a runner could take, and a lane
		// whose every item is withheld (claimed, covered, cooled down) is
		// not waiting on a runner.
		items, _, _ := s.clankerIssueLaneItems(role)
		return len(items)
	}
	return 0
}

// clankerRoleRunnerFloor is the configured expectation that a runner exists
// for role: its agent entry is present, enabled and unpaused with a
// materialised replica count. A real hive expands every present agent to at
// least one replica, so a role the autoscaler keeps at zero — disabled,
// paused, or simply not configured — reads 0 here and is deliberately quiet
// in the unregistered-roles warning.
func (s *Server) clankerRoleRunnerFloor(role string) int {
	cfg := s.laneConfig()
	if cfg == nil {
		return 0
	}
	_, agent, ok := cfg.AgentForRole(normalizeAgentRole(role))
	if !ok || !agent.Enabled || agent.Paused {
		return 0
	}
	if agent.ReplicaCount > 0 {
		return agent.ReplicaCount
	}
	return agent.Replicas
}

// recordLaneRebaseDelivery starts the deadline clock of a routed rebase
// attempt when a lane worker claims the pull request. Where lane workers
// serve the fixer role no session kick ever carries the row, so nothing else
// records delivery and the attempt would wait out the undelivered backstop
// (hivecommons/hive#26693). A claim on a PR with no dispatched, undelivered
// attempt changes nothing.
func recordLaneRebaseDelivery(repo string, number int, at time.Time) {
	attempts := rebaseAttemptsStore()
	if attempts == nil {
		return
	}
	a, ok := attempts.Get(repo, number)
	if !ok || !a.Dispatched() || a.Delivered() {
		return
	}
	attempts.Deliver(repo, number, a.Count(), at)
}
