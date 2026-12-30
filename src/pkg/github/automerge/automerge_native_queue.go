package automerge

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/effects"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

const (
	nativeQueueReason        = prstage.AutoMergeReasonNativeQueued
	nativeQueueReasonRead    = prstage.AutoMergeReasonNativeQueuePrefix + "-read"
	nativeQueueReasonEnqueue = prstage.AutoMergeReasonNativeQueuePrefix + "-enqueue"
	nativeQueueReasonMethod  = prstage.AutoMergeReasonNativeQueueMethod
	nativeQueueReasonPaused  = "repo-paused-or-disabled"
	// nativeQueueReasonOwnEntryHeadMoved: the App's queue entry pins a head
	// the PR has since moved off (hivecommons/hive#22574).
	nativeQueueReasonOwnEntryHeadMoved = "queue-entry-head-moved"

	// Lanes passed to reconcileNativeQueueGate by callers outside the three
	// authoring lanes.
	nativeQueueLaneQueued   = "queued"
	nativeQueueLaneInactive = "inactive"
)

// inactiveQueueInterval bounds how often a paused repo's open PRs are re-read;
// each read costs GraphQL points per PR.
const inactiveQueueInterval = 10 * time.Minute

// DefaultNativeMergeQueueProbeTTL mirrors
// config.DefaultNativeMergeQueueProbeTTL: how long a base branch's
// "has a merge queue" answer is reused before it is re-read.
const DefaultNativeMergeQueueProbeTTL = 30 * time.Minute

// NativeMergeQueuePolicy is the live auto_merge.native_merge_queue.* policy
// (hivecommons/hive#15198). The zero value is OFF: no lane reads, enqueues
// or withdraws a native merge queue entry, so a hive without queues sees
// no behaviour change.
type NativeMergeQueuePolicy struct {
	// Enabled turns the hand-off on.
	Enabled bool
	// Repos is the lower-cased owner/repo allow-list; empty means every
	// watched repository once Enabled.
	Repos map[string]bool
	// Bases is an optional exact repo#base allow-list, preserving branch case.
	Bases map[string]bool
	// SkipCurrentBaseGate lets a queue-enabled base bypass the
	// require_current_base gate and the behind update-branch. Off keeps
	// both gates in force exactly as on any other base.
	SkipCurrentBaseGate bool
	// ProbeTTL bounds the per-base "has a merge queue" cache; <= 0 means
	// DefaultNativeMergeQueueProbeTTL.
	ProbeTTL time.Duration
}

func (p NativeMergeQueuePolicy) repoAllowed(repo string) bool {
	if !p.Enabled {
		return false
	}
	if len(p.Repos) == 0 {
		return true
	}
	return p.Repos[strings.ToLower(strings.TrimSpace(repo))]
}

func (p NativeMergeQueuePolicy) probeTTL() time.Duration {
	if p.ProbeTTL <= 0 {
		return DefaultNativeMergeQueueProbeTTL
	}
	return p.ProbeTTL
}

func (p NativeMergeQueuePolicy) baseAllowed(repo, base string) bool {
	return p.repoAllowed(repo) && (p.Bases == nil || p.Bases[strings.ToLower(strings.TrimSpace(repo))+"#"+base])
}

// nativeQueueProbe is one cached isMergeQueueEnabled answer for a base.
type nativeQueueProbe struct {
	enabled bool
	at      time.Time
}

func (c *Engine) nativeQueuePolicy() NativeMergeQueuePolicy {
	if c == nil || c.nativeMergeQueuePolicy == nil {
		return NativeMergeQueuePolicy{}
	}
	return c.nativeMergeQueuePolicy()
}

// nativeQueueOptedIn reports whether repo (owner/repo) may use the native
// queue at all: the policy is on, the repo is allow-listed and the
// transport can enqueue (App auth).
func (c *Engine) nativeQueueOptedIn(repo string) bool {
	return c.nativeQueuePolicy().repoAllowed(repo) && c.nativeQueueTransport() != nil
}

// NativeQueueOptedIn is the lanes' enqueue gate for the merge relay, which
// raises no merge-queue-required banner for a PR the lanes enqueue: the
// policy is on, the repo and base pass the allow-lists (baseAllowed, as
// nativeQueueEnabled checks) and the transport can enqueue.
func (c *Engine) NativeQueueOptedIn(repo, base string) bool {
	return c.nativeQueuePolicy().baseAllowed(repo, base) && c.nativeQueueTransport() != nil
}

// nativeQueueProbeKey identifies one base branch of one repo.
func nativeQueueProbeKey(repo string, pr *gh.PullRequest) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "#" + pr.GetBase().GetRef()
}

// cachedNativeQueueProbe returns the base's cached answer when it is
// younger than the policy's probe TTL.
func (c *Engine) cachedNativeQueueProbe(key string) (bool, bool) {
	c.nativeQueueProbeMu.Lock()
	defer c.nativeQueueProbeMu.Unlock()
	probe, ok := c.nativeQueueProbes[key]
	if !ok || c.clock().Sub(probe.at) >= c.nativeQueuePolicy().probeTTL() {
		return false, false
	}
	return probe.enabled, true
}

func (c *Engine) recordNativeQueueProbe(key string, enabled bool) {
	c.nativeQueueProbeMu.Lock()
	defer c.nativeQueueProbeMu.Unlock()
	if c.nativeQueueProbes == nil {
		c.nativeQueueProbes = map[string]nativeQueueProbe{}
	}
	c.nativeQueueProbes[key] = nativeQueueProbe{enabled: enabled, at: c.clock()}
}

type nativeQueueTransport interface {
	NativeMergeQueueAvailable() bool
	ReadNativeMergeQueue(context.Context, string) (hgithub.NativeMergeQueueState, error)
	EnqueueNativePullRequest(context.Context, string, string) (*hgithub.NativeMergeQueueEntry, error)
	DequeueNativePullRequest(context.Context, string) error
	NativeMergeQueueMethod(context.Context, string, string) (string, error)
}

// botSlug normalises a bot login: REST reports "<slug>[bot]" while GraphQL's
// Bot.login omits the suffix.
func botSlug(login string) string {
	return strings.TrimSuffix(strings.TrimSpace(login), "[bot]")
}

// ownNativeQueueEntry matches the enqueuer by type as well as slug: a user
// account may hold a login equal to the App's slug.
func ownNativeQueueEntry(e *hgithub.NativeMergeQueueEntry, slug string) bool {
	return e != nil && e.Enqueuer.Typename == "Bot" && strings.EqualFold(botSlug(e.Enqueuer.Login), slug)
}

// nativeQueueWithdrawReason reports whether a lane's rejection reason means
// the PR lost merge eligibility (#15198): a hold, a withdrawn or stale
// approval, changes requested (on the head or awaiting a re-review), a
// workflow-file edit no owner approved on the head, a
// paused or disabled repo, a draft or closed PR, a release in progress, or a
// human-merge path. Anything else — pending or red checks, behind, a moved head, an
// API error, a routing observation — keeps the App's queue entry. A
// breaking-change title or an auto_merge.human_merge_labels label added
// while the PR waits in the queue withdraws it too: no lane merges it.
func nativeQueueWithdrawReason(reason string) bool {
	switch reason {
	case "held", "label:hold", autoMergeReasonLabelBlocked, "label:needs-human", "sentinel", contributorLaneReasonSentinelBlocked, "exempt-label",
		"label-removed", autoMergeReasonNoHiveQueueApproval, autoMergeReasonUntrustedQueueApproval,
		"queue-approval-missing-head", "queue-approval-head-changed", "self-merge-ban", autoMergeReasonUntrustedMerger,
		"changes-requested", autoMergeReasonHumanChangesRequested, contributorLaneReasonChangesRequested,
		contributorLaneReasonWorkflowPath,
		prstage.ContributorLaneReasonNoDCO,
		nativeQueueReasonPaused, nativeQueueReasonOwnEntryHeadMoved, "repo-auto-merge-disabled", relayLaneReasonDisabled,
		"draft", "closed", releaseInProgressStatusContext, autoMergeReasonHumanMergePath, autoMergeReasonHumanMergeRequired,
		// A queued promotion that no longer carries exactly the protected
		// source tip's tree, or whose test merge does not (automerge_promotion_lane.go).
		// promotion-merge-unknown is not here: the test merge is recomputed
		// whenever the target moves, which a queue does all the time.
		autoMergeReasonPromotionSourceMoved, autoMergeReasonPromotionNoLongerMatches, hgithub.PromotionReasonMergeTreeMismatch,
		autoMergeReasonPromotionBehindTarget:
		return true
	}
	if _, _, _, linked := prstage.ParseLinkedIssueReason(reason); linked {
		return true
	}
	return strings.HasPrefix(reason, "label:do-not-merge") || strings.HasPrefix(reason, "excluded-label:") ||
		strings.HasPrefix(reason, autoMergeReasonReviewGatePrefix+ReviewGateOutcomeChangesRequested) ||
		strings.HasPrefix(reason, prstage.ReReviewRequestedReasonPrefix)
}

// nativeQueueEnabled reports whether the PR's base has a native merge queue
// and repo (owner/repo) opted in. The isMergeQueueEnabled answer is cached
// per repo#base for the policy's probe TTL (default 30m) so a sweep over
// many PRs costs one GraphQL read per base, not one per PR. A read failure
// reports false (and is not cached) so the lane keeps its pre-queue
// behaviour.
func (c *Engine) nativeQueueEnabled(ctx context.Context, repo string, pr *gh.PullRequest) bool {
	t := c.nativeQueue(repo)
	if t == nil || pr.GetNodeID() == "" || !c.nativeQueuePolicy().baseAllowed(repo, pr.GetBase().GetRef()) {
		return false
	}
	key := nativeQueueProbeKey(repo, pr)
	if enabled, ok := c.cachedNativeQueueProbe(key); ok {
		return enabled
	}
	state, err := t.ReadNativeMergeQueue(ctx, pr.GetNodeID())
	if err != nil {
		return false
	}
	c.recordNativeQueueProbe(key, state.IsMergeQueueEnabled)
	return state.IsMergeQueueEnabled
}

// nativeQueueReasonAlreadyQueued starts the reason of a PR the lane found
// already in GitHub's merge queue at its current head while GitHub reported
// its mergeability unknown (nativeQueueEntryWhileUnknown). It is a
// native-merge-queued reason, so the stage reads 100, but no admission,
// review or CI gate ran. The store reads
// the same constant to book the entry's exit as a hand-back, not a
// regression (stagelabels.NativeQueueHandBack).
const nativeQueueReasonAlreadyQueued = stagelabels.LaneReasonNativeQueueAlreadyQueued

// nativeQueueReasonOwnQueued starts the reason of a PR the lane found in
// GitHub's merge queue on the hive's own entry. mergeTrainNativeQueued
// matches on it to admit the train's next member, so the producer and the
// matcher share this one spelling.
const nativeQueueReasonOwnQueued = nativeQueueReason + ": queued"

// nativeQueueEntryWhileUnknown is the lane's reason for a PR whose
// mergeable_state reads "unknown" because it sits in GitHub's merge queue,
// or "" when it does not. GitHub does not compute mergeability while a PR is
// queued, so a lane that stops on mergeable-unknown would stop there for as
// long as the entry stands, and a PR a person queued (one the hive would not
// merge itself, at 090) would never leave 090. The entry may be anyone's:
// a person's, another App's or this App's own.
//
// It only reads: it never enqueues, dequeues, updates a branch or approves.
// It reads only for a repo and base opted in to the native queue with an App
// transport, and not for a base the cached probe says has no queue; the one
// read also refreshes that probe. It does not read on an observe-only pass
// (a repo whose auto-merge is off): that pass records any 100 as
// repo-auto-merge-disabled (observeOnlyStageReason), so the read would buy
// nothing. The pull request's head, read in the same query as the entry,
// must be the head the lane read. GitHub's MergeQueueEntry.headCommit is
// not that head (it is the merge group's commit, and empty while the entry
// waits), so it is not compared. A push takes a PR out of GitHub's queue,
// so a matching head is the queued head; in the moment between a push and
// GitHub dequeuing the old entry the new head can read as queued for a
// pass, until its mergeability is computed. The hive's own entry keeps
// the hive's own `queued` reason, so only an entry someone else queued is
// handed back quietly when it leaves the queue.
func (c *Engine) nativeQueueEntryWhileUnknown(ctx context.Context, repo string, pr *gh.PullRequest) string {
	if c == nil || c.observeOnly {
		return ""
	}
	t := c.nativeQueue(repo)
	if t == nil || pr == nil || pr.GetNodeID() == "" || !c.nativeQueuePolicy().baseAllowed(repo, pr.GetBase().GetRef()) {
		return ""
	}
	key := nativeQueueProbeKey(repo, pr)
	if enabled, ok := c.cachedNativeQueueProbe(key); ok && !enabled {
		return ""
	}
	state, err := t.ReadNativeMergeQueue(ctx, pr.GetNodeID())
	if err != nil {
		return ""
	}
	c.recordNativeQueueProbe(key, state.IsMergeQueueEnabled)
	head := strings.TrimSpace(pr.GetHead().GetSHA())
	e := state.MergeQueueEntry
	if !state.IsInMergeQueue || head == "" || e == nil || !strings.EqualFold(strings.TrimSpace(state.HeadRefOid), head) {
		return ""
	}
	if slug := botSlug(c.transport.AppBotLogin()); slug != "" && ownNativeQueueEntry(e, slug) {
		// The hive queued this head itself: keep its own reason, so a
		// rejection of its entry is still booked as a fall, not a hand-back
		// (stagelabels.NativeQueueHandBack). The enqueuer is GitHub's
		// answer, so this holds across a restart too.
		owner, name, _ := strings.Cut(repo, "/")
		ctx = hgithub.WithPRCommitList(ctx, owner, name, pr.GetNumber())
		if reason, _ := c.linkedIssueGate(ctx, owner, name, pr); reason != "" {
			if _, _, _, linked := prstage.ParseLinkedIssueReason(reason); linked {
				return reason
			}
		}
		if reason, err := c.contributorDCOGate(ctx, owner, name, pr); err == nil && reason != "" {
			return reason
		}
		return fmt.Sprintf("%s (position %d, %s)", nativeQueueReasonOwnQueued, e.Position, e.State)
	}
	return fmt.Sprintf("%s (position %d, %s)", nativeQueueReasonAlreadyQueued, e.Position, e.State)
}

// nativeQueueSkipsCurrentBase reports whether a lane may bypass the
// current-base gate and the behind update-branch for pr: only when the
// operator set auto_merge.native_merge_queue.skip_current_base_gate AND the
// base has a queue. By default the gate stays in force on queue bases.
//
// A head the merge queue already rejected (knownNativeQueueRejection) keeps
// the gates too: queueing the same behind head again buys the same
// rejection, so the lane updates the branch instead.
func (c *Engine) nativeQueueSkipsCurrentBase(ctx context.Context, repo string, pr *gh.PullRequest) bool {
	return c.nativeQueuePolicy().SkipCurrentBaseGate && c.nativeQueueEnabled(ctx, repo, pr) &&
		!c.knownNativeQueueRejection(repo, pr.GetNumber(), pr.GetHead().GetSHA())
}

// nativeQueueGatedState: a PR not yet merged through a required queue reads
// blocked (or behind) even when every gate the queue re-tests has passed.
func nativeQueueGatedState(pr *gh.PullRequest) bool {
	switch strings.ToLower(strings.TrimSpace(pr.GetMergeableState())) {
	case "blocked", "behind":
		return true
	}
	return false
}

// nativeQueueTransport returns the transport when it can enqueue (App auth),
// regardless of policy.
func (c *Engine) nativeQueueTransport() nativeQueueTransport {
	if c == nil {
		return nil
	}
	t, ok := c.transport.(nativeQueueTransport)
	if !ok || !t.NativeMergeQueueAvailable() {
		return nil
	}
	return t
}

// nativeQueue returns the queue transport for repo (owner/repo), or nil when
// the repo has not opted in or the transport cannot enqueue.
func (c *Engine) nativeQueue(repo string) nativeQueueTransport {
	if !c.nativeQueuePolicy().repoAllowed(repo) {
		return nil
	}
	return c.nativeQueueTransport()
}

// nativeQueueChangesRequested is the open change-request gate, and the
// person's-PR base gate (#20635), for the queue and integration paths: a
// skip reason when a writer's change request is open or the PR is stacked on
// a person's PR head, nativeQueueReasonRead with the error when the reviews
// cannot be read.
func (c *Engine) nativeQueueChangesRequested(ctx context.Context, pr *gh.PullRequest, claim effects.Claim) (string, error) {
	repo := claim.Repo
	if !strings.Contains(repo, "/") {
		repo = pr.GetBase().GetRepo().GetFullName()
	}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		// Every lane's merge claim names the repo; a direct merge is still
		// gated in executeMergeEffect.
		return "", nil
	}
	err := c.gateChangesRequested(ctx, owner, name, pr.GetNumber(), hgithub.ChangesRequestedGateActionEnqueue)
	if err == nil {
		// A queued PR stacked on a person's PR head would merge onto their
		// branch (hivecommons/hive#20635).
		err = c.gatePersonPRBase(ctx, owner, name, pr.GetNumber())
	}
	if err == nil {
		return "", nil
	}
	if reason, ok := c.mergeGateRefusalReason(ctx, owner, name, pr.GetNumber(), pr.GetHead().GetSHA(), err); ok {
		return reason, nil
	}
	return nativeQueueReasonRead, err
}

const (
	integrationMemberCaptureUnavailable = "integration exact member capture unavailable"
	integrationMemberIdentityChanged    = "integration exact member identity changed"
)

// routeIntegrationMerge applies the exact-member capture and execution
// authority before either serialized or direct merge execution.
func (c *Engine) routeIntegrationMerge(ctx context.Context, pr *gh.PullRequest, claim effects.Claim) (bool, string, error) {
	if capture, ok := ctx.Value(integrationEligibilityContextKey{}).(*integrationEligibilityCapture); ok {
		if capture == nil {
			return false, integrationMemberCaptureUnavailable, nil
		}
		if pr.GetNumber() != capture.number || pr.GetHead().GetSHA() != capture.head || pr.GetBase().GetRef() != capture.base ||
			pr.GetBase().GetRepo().GetFullName() != capture.repo {
			return false, integrationMemberIdentityChanged, nil
		}
		// An integration promotion lands the captured PR by a ref update,
		// not through executeMergeEffect: gate it here (#20067).
		if reason, err := c.nativeQueueChangesRequested(ctx, pr, claim); reason != "" || err != nil {
			return false, reason, err
		}
		capture.pr = pr
		return false, integrationEligibilityCaptured, nil
	}
	if c.observeOnly {
		// An observe-only pass stops at the merge decision: no merge, no
		// native-queue enqueue (automerge_observe_only.go).
		return false, observeOnlyReasonRepoAutoMergeDisabled, nil
	}
	requiredNative := false
	if c.integrationExecution != nil {
		decision, err := c.integrationExecution(ctx, claim.Repo, pr, c.IntegrationEligibility)
		if err != nil {
			return false, decision.Reason, err
		}
		switch decision.Authority {
		case "hive", "hold":
			if decision.Reason == "" {
				decision.Reason = "integration execution owns destination; no direct fallback"
			}
			return false, decision.Reason, nil
		case "native":
			requiredNative = true
		case "":
		default:
			return false, "integration execution authority unknown; no fallback", nil
		}
	}
	return requiredNative, "", nil
}

// nativeQueueEnqueueInputs are the inputs one enqueue is journaled under:
// the head it pins, and the ID of the PR's latest removal from the queue
// when it was made ("" when the PR was never removed), which names the queue
// cycle. With the claim's repo, kind and target they are the whole identity
// of the journaled operation: the lane, the merge method and the actor are
// not part of it, so an enqueue made by one lane is found by any other.
//
// The enqueue and the lookup after a restart (nativeQueueOwnEntryJournaled)
// both build their inputs here, so the two cannot drift apart. A change to
// the keys or values also strands the enqueues journaled before it: a hive
// upgraded across such a change does not find them.
func nativeQueueEnqueueInputs(head, afterRemoval string) map[string]string {
	return map[string]string{"operation": "enqueue", "expected_head_sha": head, "after_removal": afterRemoval}
}

// nativeQueueAnswerFresh is how long the outcome of a good queue read may
// stand in for a read that failed: two recheck windows. In a steady park
// every good pass sets the outcome again, and the method refusal itself is
// re-read every mergeRefusalRecheck, so a park outlives a few failed reads;
// an outcome older than this is not reused, and the failed read is reported
// as the read failure it is.
const nativeQueueAnswerFresh = 2 * mergeRefusalRecheck

// nativeQueueOutcomeKeyPrefix starts the key of the last good-read outcome;
// the prune keeps such marks for nativeQueueAnswerFresh (mergeRefusalPrunable).
const nativeQueueOutcomeKeyPrefix = "queue-outcome|"

func nativeQueueOutcomeKey(repo string, number int) string {
	return nativeQueueOutcomeKeyPrefix + strings.ToLower(repo) + "#" + strconv.Itoa(number)
}

// nativeQueueOutcomeHolds reports whether reason, returned without an error
// after a good queue read, is a park on the queue's answer that a failed read
// may report again: the queue's method refuses the head, or the merge queue
// rejected it.
func nativeQueueOutcomeHolds(reason string, err error) bool {
	if err != nil {
		return false
	}
	switch reason {
	case nativeQueueReasonMethod, nativeQueueReasonRejected, nativeQueueReasonRejectedRepeatedly:
		return true
	}
	return false
}

// noteNativeQueueOutcome records what the lane's pass returned after a good
// queue read for head of repo#number. Only a park on the queue's answer
// (nativeQueueOutcomeHolds) is kept, stamped now; any other outcome (the PR
// queued by anyone, no queue on the base, a moved head, an enqueue, an
// error) drops the mark, so a refusal or rejection still remembered for the
// head but not reported by the last good read never stands in for a failed
// one.
func (c *Engine) noteNativeQueueOutcome(repo string, number int, head, reason string, err error) {
	head = strings.TrimSpace(head)
	if c == nil || number <= 0 {
		return
	}
	key := nativeQueueOutcomeKey(repo, number)
	if head != "" && nativeQueueOutcomeHolds(reason, err) {
		c.rememberMergeRefusal(key, mergeRefusal{head: head, state: reason})
		return
	}
	m := c.memory()
	m.mergeRefusalsMu.Lock()
	defer m.mergeRefusalsMu.Unlock()
	delete(m.mergeRefusals, key)
}

// rememberedNativeQueueRefusal is the reason the last good queue read gave
// for head of repo#number (the head the lane evaluated,
// claim.Inputs["expect_sha"]) when that reason parked the PR on the queue's
// answer and the read is younger than nativeQueueAnswerFresh, or "". A mark
// for another head, an older one, or a last good read that reported
// anything else gives "".
//
// The lane asks it only when the queue read failed. It does not replace the
// read: the read is what sees a pushed head, a person queueing the head
// again, a queue taken off the base, and the removal that names a new
// rejection, so a good read always decides.
func (c *Engine) rememberedNativeQueueRefusal(repo string, number int, head string) string {
	head = strings.TrimSpace(head)
	if c == nil || head == "" {
		return ""
	}
	now := c.clock()
	m := c.memory()
	m.mergeRefusalsMu.Lock()
	defer m.mergeRefusalsMu.Unlock()
	r, ok := m.mergeRefusals[nativeQueueOutcomeKey(repo, number)]
	if !ok || !strings.EqualFold(r.head, head) || now.Sub(r.at) >= nativeQueueAnswerFresh {
		return ""
	}
	return r.state
}

// tryNativeQueue runs only after the lane's existing merge gates passed. A
// queued PR is not a merged PR: no merged audit, issue closure or merge event.
func (c *Engine) tryNativeQueue(ctx context.Context, pr *gh.PullRequest, claim effects.Claim) (string, error) {
	requiredNative, reason, err := c.routeIntegrationMerge(ctx, pr, claim)
	if reason != "" || err != nil {
		return reason, err
	}
	return c.tryNativeQueueAfterRouting(ctx, pr, claim, requiredNative)
}

func (c *Engine) tryNativeQueueAfterRouting(ctx context.Context, pr *gh.PullRequest, claim effects.Claim, requiredNative bool) (reason string, err error) {
	// Every outcome but a failed queue read is recorded for the next failed
	// read (noteNativeQueueOutcome). The enqueue below replaces
	// claim.Inputs, so the head is taken first.
	outcomeRepo, outcomeHead, readFailed := claim.Repo, claim.Inputs["expect_sha"], false
	defer func() {
		if !readFailed {
			c.noteNativeQueueOutcome(outcomeRepo, pr.GetNumber(), outcomeHead, reason, err)
		}
	}()
	direct := func() (string, error) {
		if requiredNative {
			return "integration native authority unavailable; no direct fallback", nil
		}
		return "", nil
	}
	t := c.nativeQueue(claim.Repo)
	if t == nil || pr.GetNodeID() == "" || !c.nativeQueuePolicy().baseAllowed(claim.Repo, pr.GetBase().GetRef()) {
		return direct()
	}
	key := nativeQueueProbeKey(claim.Repo, pr)
	if enabled, ok := c.cachedNativeQueueProbe(key); ok && !enabled {
		return direct()
	}
	state, err := t.ReadNativeMergeQueue(ctx, pr.GetNodeID())
	if err != nil {
		// A failed read (a GraphQL 5xx, a timeout) says nothing new about
		// the PR. When the last good read, a fresh one, parked the exact
		// head the lane evaluated on the queue's answer, that answer is
		// reported again: read as a lane error it derived a weak 080 that
		// lifted the 085 (or 100) the answer had set, and the next good
		// read put it back.
		readFailed = true
		if reason := c.rememberedNativeQueueRefusal(claim.Repo, pr.GetNumber(), claim.Inputs["expect_sha"]); reason != "" {
			c.info("automerge native queue read failed; the remembered answer for the head stands", "repo", claim.Repo, "pr", pr.GetNumber(), "head", claim.Inputs["expect_sha"], "reason", reason, "error", err)
			return reason, nil
		}
		return nativeQueueReasonRead, err
	}
	c.recordNativeQueueProbe(key, state.IsMergeQueueEnabled)
	if !state.IsMergeQueueEnabled && !state.IsInMergeQueue {
		return direct()
	}
	if state.HeadRefOid != claim.Inputs["expect_sha"] {
		return "head-changed-since-eval", nil
	}
	// The App's entry pins the head it was queued at (expectedHeadOid), and
	// GitHub does not always drop it when the PR is pushed while its merge
	// group runs: the older head then lands and the newer commits never do
	// (hivecommons/hive#22574). An entry still standing for a head the hive
	// did not queue is withdrawn; the next pass queues the current head.
	if state.IsInMergeQueue {
		if queued, moved := c.nativeQueueOwnEntryHeadMoved(claim.Repo, pr.GetNumber(), state.HeadRefOid); moved &&
			ownNativeQueueEntry(state.MergeQueueEntry, botSlug(c.transport.AppBotLogin())) {
			c.info("native merge queue entry holds an older head", "repo", claim.Repo, "pr", pr.GetNumber(), "queued_head", queued, "head", state.HeadRefOid)
			owner, name, _ := strings.Cut(claim.Repo, "/")
			live, err := c.withdrawOwnNativeQueueEntry(ctx, t, owner, name, pr, claim.Inputs["lane"], nativeQueueReasonOwnEntryHeadMoved, queued)
			if err != nil {
				return nativeQueueReasonRead, err
			}
			if strings.EqualFold(strings.TrimSpace(live), queued) {
				return "head-changed-since-eval", nil
			}
			c.forgetNativeQueueOwnEntry(claim.Repo, pr.GetNumber())
			return nativeQueueReasonOwnEntryHeadMoved, nil
		}
	}
	// The queue already turned this exact head away. A behind head is
	// updated on the next pass (nativeQueueSkipsCurrentBase,
	// nativeQueueRejectedHeadBehind); any other head waits here instead of
	// buying the same merge-group run again, at 085 once its retry on the
	// same base tip is spent (nativeQueueReasonRejectedRepeatedly).
	if reason := c.nativeQueueHeadRejected(ctx, claim, pr.GetNumber(), state); reason != "" {
		return reason, nil
	}
	// A queue chooses its own merge method. Preserve the attribution gate
	// that elected a merge commit to retain each author's signed commits.
	if claim.Inputs["method_reason"] == mergeMethodReasonMixedAuthorship {
		if c.knownNativeQueueMethodRefusal(claim, state.HeadRefOid) {
			return nativeQueueReasonMethod, nil
		}
		// The mark for this head, if any, is one whose recheck is due.
		markAge, rechecking := c.nativeQueueMethodRefusalAge(claim, state.HeadRefOid)
		method, err := t.NativeMergeQueueMethod(ctx, state.ID, pr.GetBase().GetRef())
		if err != nil {
			// A transient read failure is not a merge-method refusal; it
			// must not park the PR at stage/085. Nor does it lift the park
			// when it is the recheck of this head's refusal that failed,
			// while that refusal is fresh (nativeQueueAnswerFresh).
			if rechecking && markAge < nativeQueueAnswerFresh {
				c.info("automerge native queue method recheck failed; the refusal for the head stands", "repo", claim.Repo, "pr", pr.GetNumber(), "head", state.HeadRefOid, "error", err)
				return nativeQueueReasonMethod, nil
			}
			return nativeQueueReasonRead, err
		}
		if !strings.EqualFold(method, "MERGE") {
			// A definite answer, not an error: an errored observation reads
			// as a lane that tripped (a weak 080), not as this 085 park, so
			// the first refusal and every recheck that confirms it would
			// lift the park for a pass (mergeRefusalAsksPerson).
			c.noteNativeQueueMethodRefusal(claim, state.HeadRefOid)
			detail := fmt.Sprintf("mixed authorship requires a merge commit; queue uses %s", method)
			if rechecking {
				c.debug("automerge native queue method still refuses the head", "repo", claim.Repo, "pr", pr.GetNumber(), "head", state.HeadRefOid, "detail", detail)
			} else {
				c.info("automerge native queue method refuses the head", "repo", claim.Repo, "pr", pr.GetNumber(), "head", state.HeadRefOid, "detail", detail)
			}
			return nativeQueueReasonMethod, nil
		}
		c.forgetNativeQueueMethodRefusal(claim)
	}
	attempt := nativeQueueMergeAttempt(claim.Repo, pr, state)
	if state.IsInMergeQueue {
		// Queued, by whoever: no failed enqueue of this head is left to
		// wait out.
		c.forgetNativeQueueEnqueueFailure(attempt)
	} else {
		// GitHub already refused this head for unresolved review
		// conversations (parked, or waiting out a retry): do not ask again
		// every pass.
		if reason := c.knownUnresolvedThreads(claim.Repo, pr.GetNumber(), state.HeadRefOid); reason != "" {
			return reason, nil
		}
		// Nor while GitHub's refusal of this head for a missing review or a
		// failing required check is remembered, or a failed enqueue of it
		// waits out its backoff.
		// GitHub's reviewDecision alone never holds a head: only a
		// refusal does, so an App the base's rules let past the review is
		// enqueued as before.
		if reason := c.knownNativeQueueEnqueueRefusal(attempt); reason != "" {
			return reason, nil
		}
	}
	// An open change request keeps the PR out of the queue, and the
	// withdraw reason it returns takes the hive's own entry back out
	// (hivecommons/hive#20067).
	if reason, err := c.nativeQueueChangesRequested(ctx, pr, claim); reason != "" || err != nil {
		return reason, err
	}
	// GitHub already refused this head for unresolved review conversations
	// (parked, or waiting out a retry): do not ask again every pass.
	if !state.IsInMergeQueue {
		if reason := c.knownUnresolvedThreads(claim.Repo, pr.GetNumber(), state.HeadRefOid); reason != "" {
			return reason, nil
		}
	}
	if !state.IsInMergeQueue {
		if c.integrationAdmission != nil {
			reason, err := c.integrationAdmission(ctx, claim.Repo, pr)
			if reason != "" || err != nil {
				return "integration-admission: " + reason, err
			}
		}
		// Each removal starts a new queue attempt, even at the same head.
		// The previous applied journal entry must never suppress re-enqueue.
		cycle := ""
		if latest := latestNativeQueueRemoval(state); latest != nil {
			cycle = latest.ID
		}
		claim.Inputs = nativeQueueEnqueueInputs(state.HeadRefOid, cycle)
		observe := func(ctx context.Context) (effects.ExternalState, error) {
			current, err := t.ReadNativeMergeQueue(ctx, pr.GetNodeID())
			if err != nil {
				return effects.ExternalState{}, err
			}
			result := effects.ExternalState{Applied: current.IsInMergeQueue}
			if current.MergeQueueEntry != nil {
				result.Provenance = current.MergeQueueEntry.ID
			}
			return result, nil
		}
		// enqueueErr is what GitHub answered the enqueue call with; it
		// stays nil when the boundary never ran the effect (a denied or
		// fenced write sent nothing).
		var enqueueErr error
		_, err = effects.ExecuteReconciling(ctx, c.mutation, claim, observe, effects.DefaultUnresolvedTTL, func(ctx context.Context) (effects.Result, error) {
			entry, err := t.EnqueueNativePullRequest(ctx, state.ID, state.HeadRefOid)
			if err != nil {
				enqueueErr = err
				if nativeQueueEnqueueNotApplied(err) {
					// A definite refusal: nothing was queued, so the
					// journal must not hold it as an uncertain outcome.
					return effects.Result{}, effects.NotApplied(err)
				}
				return effects.Result{}, err
			}
			state.MergeQueueEntry = entry
			return effects.Result{Provenance: entry.ID}, nil
		})
		if err != nil {
			if hgithub.IsUnresolvedConversationsError(err) {
				c.forgetNativeQueueEnqueueFailure(attempt)
				return c.unresolvedThreadsRefusal(ctx, claim.Repo, pr.GetNumber(), state.HeadRefOid), nil
			}
			// The same test the effect used to journal the enqueue as not
			// applied, so the journal and the lane never disagree.
			refused := nativeQueueEnqueueNotApplied(enqueueErr)
			if nativeQueueEnqueueRefusedReview(err) || (enqueueErr != nil && hgithub.IsGraphQLUnprocessable(enqueueErr) && nativeQueueReviewOutstanding(state.ReviewDecision)) {
				// GitHub turned the enqueue down and either says in words
				// that a review is missing, or refused it on one of its
				// rules for the PR while its own review state says a
				// review is outstanding: the PR waits on a person's
				// approval, as it does on the direct merge path, and this
				// head is not sent again while that stands. A FORBIDDEN or
				// NOT_FOUND refusal is not that (the App may not enqueue,
				// or the PR is gone) and backs off below under its own
				// text.
				c.forgetNativeQueueEnqueueFailure(attempt)
				answer := err
				if enqueueErr != nil {
					answer = enqueueErr
				}
				c.noteNativeQueueReviewRefusal(attempt, answer)
				return autoMergeReasonMergeRefusedReview, nil
			}
			checkAnswer := enqueueErr
			if checkAnswer == nil {
				checkAnswer = err
			}
			if checks, ok := nativeQueueEnqueueRefusedRequiredCheck(checkAnswer); ok {
				// GitHub turned the enqueue down because a check its rules
				// require failed on this head, although the lane's own CI
				// gate passed it. The App cannot re-run a check: the PR
				// waits on a person (a re-run or a fix), and this head is
				// not sent again while that stands.
				c.forgetNativeQueueEnqueueFailure(attempt)
				return c.noteNativeQueueRequiredCheckRefusal(attempt, checks, checkAnswer), nil
			}
			if enqueueErr != nil {
				// A failure no rule above names: the same head is not
				// sent again until its backoff has passed.
				reason := c.noteNativeQueueEnqueueFailure(attempt, enqueueErr, refused)
				if refused {
					// GitHub answered, and nothing was queued: a wait
					// that names its cause, not an error.
					return reason, nil
				}
			}
			if hgithub.IsUnresolvedConversationsError(err) {
				return c.unresolvedThreadsRefusal(ctx, claim.Repo, pr.GetNumber(), state.HeadRefOid), nil
			}
			return nativeQueueReasonEnqueue, err
		}
		c.forgetNativeQueueEnqueueFailure(attempt)
		if state.MergeQueueEntry != nil {
			c.noteNativeQueueOwnEntry(claim.Repo, pr.GetNumber(), state.HeadRefOid, cycle)
		}
	}
	if e := state.MergeQueueEntry; e != nil {
		c.info("automerge queued", "repo", claim.Repo, "pr", pr.GetNumber(), "position", e.Position, "state", e.State)
		return fmt.Sprintf("%s (position %d, %s)", nativeQueueReasonOwnQueued, e.Position, e.State), nil
	}
	return nativeQueueReason, nil
}

// reconcileNativeQueueGate runs for the owning lane's rejected candidates,
// including cheap prefilter holds. Never withdraw another actor's entry, and
// never withdraw for the queued lane's own authority an entry another lane
// vouches for (hivecommons/hive#22294).
func (c *Engine) reconcileNativeQueueGate(ctx context.Context, lane, owner, repo string, pr *gh.PullRequest, reason string) {
	if c == nil || c.observeOnly {
		return
	}
	t := c.nativeQueue(owner + "/" + repo)
	if t == nil || pr == nil {
		return
	}
	// A forge-state snapshot PR carries no node ID, yet the lane's outcome
	// still vouches for (or stops vouching for) the head it evaluated.
	vouches := c.nativeQueueVouchesOrShared()
	key, head := stageKey(owner, repo, pr.GetNumber()), pr.GetHead().GetSHA()
	vouches.note(key, lane, head, reason, c.clock())
	if pr.GetNodeID() == "" {
		return
	}
	// The App's entry holds an older head than the PR's (hivecommons/hive#22574):
	// whatever the lane thinks of the new head, the entry would land the old
	// one, so it is withdrawn whichever lane vouched for it. The live head is
	// read first: a PR listed before the hive queued its current head must
	// not take that entry out.
	if queued, moved := c.nativeQueueOwnEntryHeadMoved(owner+"/"+repo, pr.GetNumber(), head); moved {
		live, err := c.withdrawOwnNativeQueueEntry(ctx, t, owner, repo, pr, lane, nativeQueueReasonOwnEntryHeadMoved, queued)
		if err != nil {
			c.warn("native merge queue gate reconciliation failed", "repo", owner+"/"+repo, "pr", pr.GetNumber(), "reason", nativeQueueReasonOwnEntryHeadMoved, "error", err)
			return
		}
		if !strings.EqualFold(strings.TrimSpace(live), queued) {
			c.info("native merge queue entry for an older head reconciled", "repo", owner+"/"+repo, "pr", pr.GetNumber(), "queued_head", queued, "head", live, "lane", lane)
			c.forgetNativeQueueOwnEntry(owner+"/"+repo, pr.GetNumber())
		}
		return
	}
	if !nativeQueueWithdrawReason(reason) {
		return
	}
	// A base without a queue holds no entry to withdraw; reuse the probe
	// so held PRs on plain bases cost nothing.
	if enabled, ok := c.cachedNativeQueueProbe(nativeQueueProbeKey(owner+"/"+repo, pr)); ok && !enabled {
		return
	}
	author := hgithub.SafeGetLogin(pr.GetUser())
	if _, own := c.sweepLaneForAuthor(author); own && lane != stageLaneSelf && lane != nativeQueueLaneInactive {
		return
	}
	// The trusted-author lane owns the entry of an author it trusts, unless it
	// left the head to the contributor lane: then that lane's hold, sentinel or
	// change request must take the entry out (hivecommons/hive#28162).
	if lane == stageLaneContributor && c.trustedAuthorDecision(author, c.currentTrustedAuthorPolicy().RequireRole).Allowed && !c.leftToContributorLane(owner, repo, pr.GetNumber(), head) {
		return
	}
	// A missing or stale Hive queue approval says only that the queued lane
	// cannot merge the PR. When the contributor or trusted-author lane let
	// this head through every gate into the queue, the entry is that lane's:
	// withdrawing it cancelled the merge group, and that lane enqueued it
	// again on its next pass.
	if lane == nativeQueueLaneQueued && queuedLaneAuthorityReason(reason) {
		if other := vouches.otherLane(key, lane, head, c.clock()); other != "" {
			c.debug("native merge queue entry kept", "repo", owner+"/"+repo, "pr", pr.GetNumber(), "lane", lane, "reason", reason, "vouched_by", other)
			return
		}
	}
	// A trusted merger queued this exact head, which is an owner's approval of
	// its workflow edit, and the queued lane put it in line. Another lane does
	// not read that approval, so its fence says nothing about this entry.
	if reason == contributorLaneReasonWorkflowPath && lane != nativeQueueLaneQueued && vouches.laneVouches(key, nativeQueueLaneQueued, head, c.clock()) {
		c.debug("native merge queue entry kept", "repo", owner+"/"+repo, "pr", pr.GetNumber(), "lane", lane, "reason", reason, "vouched_by", nativeQueueLaneQueued)
		return
	}
	if _, err := c.withdrawOwnNativeQueueEntry(ctx, t, owner, repo, pr, lane, reason, ""); err != nil {
		c.warn("native merge queue gate reconciliation failed", "repo", owner+"/"+repo, "pr", pr.GetNumber(), "reason", reason, "error", err)
	}
}

// withdrawOwnNativeQueueEntry takes this App's entry for pr out of the
// merge queue through the mutation boundary and returns the PR head it read.
// An entry another actor queued, or none, is left alone, and so is any entry
// while the PR's head reads as keepHead (when keepHead is set).
func (c *Engine) withdrawOwnNativeQueueEntry(ctx context.Context, t nativeQueueTransport, owner, repo string, pr *gh.PullRequest, lane, reason, keepHead string) (string, error) {
	login := botSlug(c.transport.AppBotLogin())
	if login == "" {
		return "", nil
	}
	state, err := t.ReadNativeMergeQueue(ctx, pr.GetNodeID())
	if err == nil && keepHead != "" && strings.EqualFold(strings.TrimSpace(state.HeadRefOid), keepHead) {
		return state.HeadRefOid, nil
	}
	if err == nil && state.IsInMergeQueue && ownNativeQueueEntry(state.MergeQueueEntry, login) {
		entryID := state.MergeQueueEntry.ID
		withdrew := false
		claim := effects.Claim{Repo: owner + "/" + repo, Kind: effects.KindPullRequestMerge, Target: strconv.Itoa(pr.GetNumber()), Actor: "automerge", Inputs: map[string]string{"operation": "dequeue", "entry": entryID}}
		observe := func(ctx context.Context) (effects.ExternalState, error) {
			current, err := t.ReadNativeMergeQueue(ctx, pr.GetNodeID())
			if err != nil {
				return effects.ExternalState{}, err
			}
			return effects.ExternalState{Applied: !current.IsInMergeQueue || current.MergeQueueEntry == nil || current.MergeQueueEntry.ID != entryID, Provenance: entryID}, nil
		}
		_, err = effects.ExecuteReconciling(ctx, c.mutation, claim, observe, effects.DefaultUnresolvedTTL, func(ctx context.Context) (effects.Result, error) {
			// Recheck provenance immediately before the write; a person may have
			// removed and re-enqueued the PR since the lane evaluated it.
			current, err := t.ReadNativeMergeQueue(ctx, pr.GetNodeID())
			if err != nil {
				return effects.Result{}, err
			}
			if !current.IsInMergeQueue || current.MergeQueueEntry == nil || current.MergeQueueEntry.ID != entryID || !ownNativeQueueEntry(current.MergeQueueEntry, login) {
				return effects.Result{}, nil
			}
			if err := t.DequeueNativePullRequest(ctx, state.ID); err != nil {
				return effects.Result{}, err
			}
			withdrew = true
			return effects.Result{Provenance: entryID}, nil
		})
		if err == nil && withdrew {
			c.info("native merge queue entry withdrawn", "repo", owner+"/"+repo, "pr", pr.GetNumber(), "lane", lane, "reason", reason, "entry", entryID)
		}
	}
	return state.HeadRefOid, err
}

// Pausing a repo stops new merges, but GitHub may still hold entries from a
// previous pass. Withdraw only this App's entries through the usual boundary.
func (c *Engine) reconcileInactiveNativeQueues(ctx context.Context) {
	if !c.nativeQueuePolicy().Enabled || c.nativeQueueTransport() == nil {
		return
	}
	active := map[string]bool{}
	for _, repo := range c.activeRepos() {
		active[repo] = true
	}
	for _, display := range c.transport.Repositories() {
		if (active[display] && c.repoAutoMergeAllowed(display)) || (c.repoOnGitHub != nil && !c.repoOnGitHub(display)) {
			continue
		}
		owner, repo := c.transport.SplitRepo(display)
		// Only an opted-in repo ever held an App entry; listing the others'
		// open PRs every 10 minutes would be pure API cost.
		if !c.nativeQueueOptedIn(owner + "/" + repo) {
			continue
		}
		if !c.inactiveQueueDue(display) {
			continue
		}
		opts := &gh.PullRequestListOptions{State: "open", ListOptions: gh.ListOptions{PerPage: 100}}
		for {
			prs, resp, err := c.gh.PullRequests.List(ctx, owner, repo, opts)
			if err != nil {
				c.warn("native merge queue pause reconciliation failed", "repo", display, "error", err)
				break
			}
			for _, pr := range prs {
				c.reconcileNativeQueueGate(ctx, nativeQueueLaneInactive, owner, repo, pr, nativeQueueReasonPaused)
			}
			if resp == nil || resp.NextPage == 0 {
				break
			}
			opts.Page = resp.NextPage
		}
	}
}

func (c *Engine) inactiveQueueDue(repo string) bool {
	c.inactiveQueueMu.Lock()
	defer c.inactiveQueueMu.Unlock()
	now := c.now()
	if last, ok := c.inactiveQueueLast[repo]; ok && now.Sub(last) < inactiveQueueInterval {
		return false
	}
	if c.inactiveQueueLast == nil {
		c.inactiveQueueLast = map[string]time.Time{}
	}
	c.inactiveQueueLast[repo] = now
	return true
}

// nativeQueueChecksFailing reports whether an enqueue error is GitHub's
// UNPROCESSABLE refusal for failing required statuses.
func nativeQueueChecksFailing(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unprocessable") &&
		(strings.Contains(msg, "failing required statuses") || strings.Contains(msg, "required status check"))
}
