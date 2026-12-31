package dashboard

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/scheduler"
	"github.com/hivecommons/hive/pkg/worksource"
)

// rateLimitHourWindow and rateLimitDayWindow are the trailing (rolling) windows
// over which tier_limits.max_per_hour and max_per_day are counted (#2566). They
// are sliding windows anchored on "now", not calendar buckets: a contributor's
// assignment stops counting against the hourly cap exactly rateLimitHourWindow
// after it was made, and against the daily cap after rateLimitDayWindow. This
// matches the field names (per HOUR / per DAY) while avoiding a hard reset at the
// top of the clock hour/day that would let a burst straddle the boundary.
const (
	rateLimitHourWindow = time.Hour
	rateLimitDayWindow  = 24 * time.Hour
)

// taskUnavailableReason* are the machine-readable reasons carried on a
// task_unavailable negative-ack. They let the relay (and operators reading the
// log) tell "there is simply no admissible work right now" apart from "the hub
// refused to assign work to this contributor" for a specific enforced reason.
// See kubestellar/hive#2436.
const (
	// taskUnavailableTokenMintFailed: a scoped GitHub token could not be minted
	// for the contributor's tier (e.g. the installation lacks the permission the
	// tier requests), so no task_assign can be honestly issued. Previously this
	// path returned nil and the contributor waited forever with no explanation.
	taskUnavailableTokenMintFailed = "token_mint_failed"
	// taskUnavailableRepoUnmintable: every admissible candidate this pass lives in
	// a repository the GitHub App installation cannot mint a token for — renamed,
	// deleted, or removed from the installation (#7869). Distinct from
	// token_mint_failed so an operator reading the reason knows to fix the repo
	// list rather than the App credential.
	taskUnavailableRepoUnmintable = "repo_unmintable"
	// taskUnavailableAppNotInstalled: the hive's GitHub App has no installation
	// for its org (installation_id 0), so no token can be minted for any repo
	// (#14002). Not a repo-list problem and not a credential problem: the App
	// has to be installed on the org. The negative-ack carries a Message naming
	// the org and the install link so the contributor can tell the operator.
	taskUnavailableAppNotInstalled = "app_not_installed"
	// taskUnavailableLeasePersistFailed: the assignment's server-issued lease
	// could not be written to the lease registry on disk (#8287). The grant is
	// refused rather than handed out, because a lease that exists only in memory
	// is gone on the next restart — the contributor would resume against a hub
	// with no record of it. The item goes back to the queue untouched.
	taskUnavailableLeasePersistFailed = "lease_persist_failed"
	// taskUnavailableTierDisabled: the contributor's TrustTier is listed in
	// hub.disabled_tiers, so the operator has switched that tier off.
	taskUnavailableTierDisabled = "tier_disabled"
	// taskUnavailableConcurrencyLimit: assigning would exceed the tier's
	// tier_limits.max_concurrent for this account (counting every live
	// connection across all of the account's sessions, #23486).
	taskUnavailableConcurrencyLimit = "concurrency_limit"
	// taskUnavailableHourlyLimit / taskUnavailableDailyLimit (#2566): assigning
	// would exceed the tier's tier_limits.max_per_hour / max_per_day for this
	// account, counting the assignments handed out inside the trailing
	// rateLimitHourWindow / rateLimitDayWindow. These mirror the enforced-refusal
	// shape of taskUnavailableConcurrencyLimit (#2436) and the tier_disabled gate:
	// the fields were admin-writable and displayed by the #2562 control-plane but
	// previously left as TODO(#2436) and never enforced, so the displayed caps were
	// inert. A contributor at or over the cap now learns exactly which window it hit.
	taskUnavailableHourlyLimit = "hourly_limit"
	taskUnavailableDailyLimit  = "daily_limit"

	// The reasons below (kubestellar/hive#2546) extend the same task_unavailable
	// negative-ack to the three formerly-SILENT selectTask paths — each returned a
	// bare nil, so an idle contributor could not tell "operator suspended us" from
	// "hub is not ready yet" from "nothing matches right now". They are additive
	// and wire-compatible: same message type/shape as #2436, only new reason
	// strings. Unlike the #2436 reasons these are not enforced refusals — they mean
	// "no work to hand you right now, and here is why".
	//
	// taskUnavailableContributionSuspended: the operator has turned the whole
	// contribute queue off (hub.contribute_suspended). No contributor gets work
	// until it is re-enabled.
	taskUnavailableContributionSuspended = "contribution_suspended"
	// taskUnavailableHubNotReady: the hub has no status snapshot yet (it has not
	// finished its first enumeration, or has no server reference), so there is no
	// candidate set to select from. Transient at startup.
	taskUnavailableHubNotReady = "hub_not_ready"
	// taskUnavailableNoMatchingWork: the hub is running and unsuspended but, after
	// all filters (cooldown, disabled repos, allow/deny, skip-assigned, own-work),
	// the candidate set is empty. There is simply nothing admissible to do now.
	taskUnavailableNoMatchingWork = "no_matching_work"
	// taskUnavailableQueueEmpty (#19052): the hub is running and unsuspended and
	// no actionable item was seen at all, so there is nothing to wait out or
	// ask the hive owner about. Relays that do not know it print the raw reason.
	taskUnavailableQueueEmpty = "queue_empty"
	// taskUnavailableCapabilityMismatch: work exists, but every otherwise
	// admissible candidate had explicit task requirements contradicted by this
	// client's self-declared capabilities. Undeclared/unknown clients do not hit
	// this path; absence is not incapability.
	taskUnavailableCapabilityMismatch = "capability_mismatch"
	// taskUnavailableRoleNotPermitted: the relay requested a spoke agent role, but
	// the hive config/tier/grant policy does not allow this contributor to claim it.
	taskUnavailableRoleNotPermitted = "agent_role_not_permitted"
	// taskUnavailableRoleNoLane: the role claim was admitted (the identity is
	// listed and granted) but the role has no work lane a Clanker can be handed,
	// so there is nothing to assign. Distinct from no_matching_work: the answer
	// is about the ROLE, not the current queue, and the Message names the
	// reason (clanker_role_lanes.go). hivecommons/hive#25060. Since #26207 it
	// also answers a producer role with no work lane ("nothing due"), and
	// coverage counts it as idle like no_matching_work (idleRunKey): the hub
	// will never hand such a relay anything, so it must not keep a
	// contributor_first lane covered while it stays connected.
	taskUnavailableRoleNoLane = "agent_role_no_work_lane"
	// taskUnavailableFailureStreak (kubestellar/hive#6450): this identity's last
	// contributorFailureStreakThreshold assignments each failed within
	// contributorFastFailureMax of assignment — the signature of an agent runtime
	// dying at startup — so claims are paused for contributorFailureStreakPause.
	// Unlike no_matching_work this is about THIS contributor, not the queue, and
	// the message names the streak and the pause expiry. Not an enforced-policy
	// refusal like tier_disabled: it lifts on its own and is reset by any
	// completion or genuinely-attempted (slow) failure.
	taskUnavailableFailureStreak          = "contributor_failure_streak"
	taskUnavailableExternalDispatchFailed = "external_dispatch_failed"
	// taskUnavailableNoSelectedWork (hivecommons/hive#12805): the connection
	// acknowledged a selected repository scope and nothing admissible remains
	// inside it — out-of-scope work may exist but is left for other
	// contributors. Also sent while a ready's scope_version differs from the
	// acknowledged one (the relay is mid-reload; it waits).
	taskUnavailableNoSelectedWork = "no_selected_work"
	// taskUnavailableRepoScopeInvalid (#12805): the connection's latest
	// repo_scope was malformed; it is served nothing until a valid scope is
	// acknowledged (fail closed).
	taskUnavailableRepoScopeInvalid = "repo_scope_invalid"
)

// rateWindowCounts returns how many task assignments the given identity has been
// handed inside the trailing hour and day windows ending at `now`. It prunes any
// timestamps older than the day window (the widest of the two) as a side effect so
// assignmentTimes stays bounded to at most a day of history per identity. Caller
// must NOT hold rateMu; this method takes it. See assignmentTimes / #2566 for the
// rolling-window semantics.
func (h *ContributeWSHub) rateWindowCounts(identity string, now time.Time) (hour, day int) {
	if identity == "" {
		return 0, 0
	}
	dayCutoff := now.Add(-rateLimitDayWindow)
	hourCutoff := now.Add(-rateLimitHourWindow)

	h.rateMu.Lock()
	defer h.rateMu.Unlock()

	times := h.assignmentTimes[identity]
	kept := times[:0]
	for _, t := range times {
		if t.Before(dayCutoff) {
			// Older than the widest window — it can never count again; drop it.
			continue
		}
		kept = append(kept, t)
		day++
		if !t.Before(hourCutoff) {
			hour++
		}
	}
	if len(kept) == 0 {
		delete(h.assignmentTimes, identity)
	} else {
		h.assignmentTimes[identity] = kept
	}
	return hour, day
}

// tierRateLimitHit says which assignment-rate cap an identity has used up:
// Reason is taskUnavailableHourlyLimit or taskUnavailableDailyLimit, Count is
// the assignments counted in that window and Max the cap. A zero value means
// the identity may be handed another task.
type tierRateLimitHit struct {
	Reason     string
	Count, Max int
}

// tierMeterKey is the key hub.tier_limits are counted under for c: its
// account (accountOf), or "" when the limits do not meter this connection.
//
// The limits meter ORDINARY relay sessions: what a contributor's own relays
// may take from the managed queue, whatever number of sessions they open
// (#23486). A Clanker-run hive agent is not one of those. It was admitted
// through hub.clanker_agent_roles and an explicit per-identity
// hub.clanker_agent_grants entry, that admission is re-checked at the top of
// every selection pass, and the operator sizes it on the grant: each runner
// holds one task, and max_runners bounds how many runners the login may have
// on the role. That is the same and only bound the lane-claim path
// (POST /api/contribute/role-work/claim) applies to the same grant. Metering
// the runners under the tier as well put a whole fleet behind one login under
// that login's max_concurrent: with the shipped merger row (5) and 53 granted
// runners, 5 held an issue and every other ready was answered
// concurrency_limit while the queue had hundreds of items
// (hivecommons/hive#26130).
//
// So a Clanker runner with a role is neither refused by the limits nor counted
// against them: its tasks and assignment stamps do not use up the allowance of
// the same account's ordinary relays. Every reader of the limits takes its key
// from here (selection's concurrency and rate gates, the assignment stamps and
// their undo, RoleCoverage), so they cannot disagree about who is metered. An
// empty key is unmetered everywhere: rateWindowCounts, recordAssignment and
// unrecordAssignment already ignore it.
//
// It takes c.mu; tierMeterKeyLocked is for a caller that holds it.
func tierMeterKey(c *ContributorConnection) string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return tierMeterKeyLocked(c)
}

func tierMeterKeyLocked(c *ContributorConnection) string {
	if c == nil {
		return ""
	}
	if c.clankerAgent && normalizeAgentRole(c.role) != "" {
		return ""
	}
	return accountOf(c)
}

// tierRateLimitReached is the one rule for "this account has used up its
// hourly or daily task allowance" (#2566). selectTaskPass refuses work with it,
// and RoleCoverage uses it so a relay that selection refuses for this reason
// does not count as contributor-first cover. Callers pass the per-account key
// (accountOf), so distinct sessions under one account share one allowance
// (#23486); leases, cooldowns and failure streaks stay session-scoped.
//
// The limits are hub.tier_limits[tier] for the connection's trust tier, and
// nothing else: config load fills in the shipped row for each built-in tier
// the operator did not set (config/defaults.go), there is no per-contributor
// override (ContributorProfile.RateLimits is stored but never enforced), and a
// tier with no row is unlimited. A cap of 0 or less is unlimited. The hourly
// cap is checked first, so a relay at both caps reports hourly_limit, as
// selection always has.
//
// It takes rateMu (through rateWindowCounts) and reads the config without a
// lock, as selection does. The caller must not hold rateMu.
func (h *ContributeWSHub) tierRateLimitReached(identity, tier string, now time.Time) tierRateLimitHit {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return tierRateLimitHit{}
	}
	limits, ok := h.server.deps.Config.HubView().TierLimits[tier]
	if !ok || (limits.MaxPerHour <= 0 && limits.MaxPerDay <= 0) {
		return tierRateLimitHit{}
	}
	hourCount, dayCount := h.rateWindowCounts(identity, now)
	if limits.MaxPerHour > 0 && hourCount >= limits.MaxPerHour {
		return tierRateLimitHit{Reason: taskUnavailableHourlyLimit, Count: hourCount, Max: limits.MaxPerHour}
	}
	if limits.MaxPerDay > 0 && dayCount >= limits.MaxPerDay {
		return tierRateLimitHit{Reason: taskUnavailableDailyLimit, Count: dayCount, Max: limits.MaxPerDay}
	}
	return tierRateLimitHit{}
}

// recordAssignment appends an assignment timestamp for the identity. Called once
// per task_assign actually shipped, so the rate windows count tasks HANDED OUT
// (matching max_concurrent's semantics and the max_tasks_per_hour/day naming), not
// completions. Caller must NOT hold rateMu. See #2566.
func (h *ContributeWSHub) recordAssignment(identity string, at time.Time) {
	if identity == "" {
		return
	}
	h.rateMu.Lock()
	if h.assignmentTimes == nil {
		// The constructor initializes this map; a hub built as a bare struct literal
		// (some tests, defensive) would otherwise panic on append to a nil map.
		h.assignmentTimes = make(map[string][]time.Time)
	}
	h.assignmentTimes[identity] = append(h.assignmentTimes[identity], at)
	h.rateMu.Unlock()
}

// unrecordAssignment removes ONE assignment stamp `at` for the identity — the
// undo of recordAssignment, for a claim that was committed under selectMu and then
// could not be delivered (the token mint failed, or the task_assign send failed
// because the socket had already closed) (hivecommons/hive#7775). Without it a
// task the contributor never received would still consume one of its
// max_per_hour / max_per_day slots. Caller must NOT hold rateMu.
func (h *ContributeWSHub) unrecordAssignment(identity string, at time.Time) {
	if identity == "" || at.IsZero() {
		return
	}
	h.rateMu.Lock()
	defer h.rateMu.Unlock()
	times := h.assignmentTimes[identity]
	for i := len(times) - 1; i >= 0; i-- {
		if times[i].Equal(at) {
			times = append(times[:i], times[i+1:]...)
			break
		}
	}
	if len(times) == 0 {
		delete(h.assignmentTimes, identity)
	} else {
		h.assignmentTimes[identity] = times
	}
}

// rollbackAssignment undoes a claim selectTask committed to a connection whose
// task_assign never reached the relay (hivecommons/hive#7775): the scoped-token
// mint failed after the claim, or the send failed because the heartbeat loop had
// already closed the socket. It clears the connection's task, revokes the lease
// and frees the rate-window slot, so that nothing downstream — releaseOnDisconnect
// in particular — sees a task to release: no release cooldown is booked on an issue
// nobody worked, and no lease is left to expire. Guarded on taskID so a claim that
// was already released (or replaced) by another path is left alone. The generation
// is bumped as on every other release path, so the never-shipped generation can
// never be echoed back and accepted.
func (h *ContributeWSHub) rollbackAssignment(c *ContributorConnection, taskID string) {
	h.rollbackAssignmentClaim(c, taskID, true)
}

func (h *ContributeWSHub) rollbackAssignmentClaim(c *ContributorConnection, taskID string, releaseClaim bool) {
	if c == nil || taskID == "" {
		return
	}
	c.mu.Lock()
	if c.currentTask == nil || c.currentTask.TaskID != taskID {
		c.mu.Unlock()
		return
	}
	assignedAt := c.taskAssignedAt
	task := c.currentTask
	c.currentTask = nil
	c.currentPrompt = ""
	c.currentLabels = nil
	c.pendingToken = ""
	c.credentialDelivered = false
	c.pendingExternalTask = nil
	c.tokenMintedAt = time.Time{}
	c.lastLeaseRenew = time.Time{}
	c.taskAssignedAt = time.Time{}
	c.clearResumeAnchorLocked()
	c.taskIssuedAt = time.Time{}
	c.currentTaskGen = h.nextTaskGen()
	c.mu.Unlock()
	h.revokeLease(identityOf(c), taskID)
	h.unrecordAssignment(tierMeterKey(c), assignedAt)
	if releaseClaim && task.Forge == config.ForgeForgejo {
		if ledger := h.claimsLedger(); ledger != nil {
			ledger.ReleaseByHolderID(identityOf(c), "assignment not delivered", task.Key)
		}
	}
}

// Filter names carried in task_unavailable.filtered (#19052). Additive; relays
// that do not know a key can print it as is.
const (
	filterDisabledRepo               = "disabled_repo"
	filterUnsupportedForge           = "unsupported_forge"
	filterMissingForgejoCredential   = "missing_forgejo_credential"
	filterForgejoCapabilityRequired  = "forgejo_capability_required"
	filterForgejoTierIneligible      = "forgejo_tier_ineligible"
	filterForgejoExternalUnsupported = "forgejo_external_execution_unsupported"
	filterOperatorHold               = "operator_hold"
	filterCooldown                   = "cooldown"
	filterNoWorkVerdict              = "no_work_verdict"
	filterFailureCooldown            = "failure_cooldown"
	filterReclaimCooldown            = "reclaim_cooldown"
	filterInFlight                   = "in_flight"
	filterAdmission                  = "claimed_by_pr"
	filterExcluded                   = "excluded"
	filterRoleMismatch               = "role_mismatch"
	filterConfigFilter               = "denied_by_filter"
	filterAssignedToOthers           = "assigned_to_others"
	// filterRepoOutOfScope (the silent-drop half of the 2026-12-20 role-work
	// incident): the connection's
	// acknowledged repo scope excludes the repository. Counted so a scoped
	// relay's "N listed items were not offered to you" arithmetic accounts for
	// every item it can see rather than silently omitting the out-of-scope
	// ones.
	filterRepoOutOfScope = "repo_out_of_scope"
	// filterRepoPushHold: this contributor's fork-push hold books the whole
	// repository against them (contribute_repo_push_hold.go). The
	// no_matching_work message already names the repositories; the count says
	// how many items they hold.
	filterRepoPushHold = "repo_push_hold"
	// filterForkArchived (filterForkArchived in contribute_push_target.go):
	// this contributor's fork of the repository is archived.
	// filterFixRepoUnavailable: the issue declares a fix repository this hive
	// cannot start a task session for (not managed, wrong forge, or currently
	// unmintable — hivecommons/hive#28829). The item is withheld from every
	// pass and noted on the issue, so no worker is handed a task it cannot
	// deliver.
	filterFixRepoUnavailable = "fix_repo_unavailable"
)

// taskUnavailable builds the explicit negative-ack the ready handler sends in
// place of silence. It carries a machine-readable reason so the failure is
// diagnosable rather than an indefinite hang (kubestellar/hive#2436, finding 1).
func (h *ContributeWSHub) taskUnavailable(reason string) *WSMessage {
	return &WSMessage{
		Type:   "task_unavailable",
		Seq:    h.nextSeq(),
		Reason: reason,
	}
}

// canonicalRepoKey maps an arbitrary, possibly client-supplied repo string to the
// SAME canonical form the server keys everything on: FrontendRepo.Full, i.e. the
// exact string selectTask's activeIssues guard, the failure/quarantine cooldowns,
// and the completion cooldown all build their "repo#number" keys from.
//
// Why this is load-bearing (#2644): currentTask.Repo is normally set by selectTask
// to chosen.repoFull (== repo.Full). But the task_progress RESUME path re-populates
// currentTask from the CLIENT-supplied msg.Repo after a reconnect (the relay keeps
// its task locally and re-asserts it via task_progress). If the relay reports the
// repo in ANY other spelling than repo.Full — a bare name where the hub uses
// "owner/repo", or a differently-cased/prefixed cross-org name — then every
// server-side "%s#%d" key built from currentTask.Repo silently MISSES:
//   - the activeIssues double-assign guard no longer excludes the in-flight issue,
//     so a concurrent selectTask hands the SAME issue to a second contributor; and
//   - the disconnect/abandon reconnect-window cooldown (recordTaskFailure) is booked
//     under the wrong key, so it does not protect that issue either.
//
// This is exactly the #2356/#2492 duplicate-assignment race re-opened through a key
// mismatch, and it is intermittent + repo-specific: it only fires for a repo whose
// relay-reported name differs from the hub's repo.Full, and only across a reconnect
// that resumes via task_progress — which is why #2644 was seen "only in this repo".
//
// Resolution order:
//  1. Exact match on a known repo's Full (already canonical) → return it unchanged.
//  2. Match on a known repo's Name (case-insensitive) or its Full (case-insensitive)
//     → return that repo's Full, adopting the canonical casing/prefix.
//  3. No status/no match: fall back to the SAME rule buildRepos uses — prefix the
//     configured Org when the string carries no "owner/" segment — so a bare name
//     still lands on "org/name". If even the org is unknown, return the raw string
//     (unchanged behaviour of last resort; never worse than before).
func (h *ContributeWSHub) canonicalRepoKey(repo string) string {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return repo
	}

	var status *StatusPayload
	if h != nil && h.server != nil {
		h.server.statusMu.RLock()
		status = h.server.status
		h.server.statusMu.RUnlock()
	}
	if status != nil {
		// First pass: an exact Full match is already canonical — cheap and common.
		for _, r := range status.Repos {
			if r.Full == repo {
				return r.Full
			}
		}
		// Second pass: reconcile a differently-spelled client value against the
		// known set by Name or case-insensitive Full, adopting the canonical Full.
		for _, r := range status.Repos {
			if strings.EqualFold(r.Name, repo) || strings.EqualFold(r.Full, repo) {
				return r.Full
			}
		}
	}

	// Fallback mirrors buildRepos: a bare name is qualified with the configured org
	// so it matches the "org/name" Full the rest of the server builds.
	if !strings.Contains(repo, "/") &&
		h != nil && h.server != nil && h.server.deps != nil && h.server.deps.Config != nil {
		if org := h.server.deps.Config.Project.Org; org != "" {
			return org + "/" + repo
		}
	}
	return repo
}

// resumeGateReason re-runs, for a RESUME (hivecommons/hive C4), the same admission
// gates a fresh selectTask assignment must clear that are NOT specific to a
// particular candidate issue: the profile must not be revoked, the whole contribute
// queue must not be suspended, and the contributor's trust tier must not be
// operator-disabled. It returns a non-empty machine-readable reason when resume must
// be REFUSED (so the caller can revoke the lease and tell the relay why), or "" when
// resume may proceed. It deliberately does NOT re-run the per-candidate cooldown /
// repo-filter / concurrency-window gates: the lease is for a task the hub already
// committed to this identity, so re-applying candidate selection would falsely refuse
// a legitimately in-flight task. The gates checked here are the ones that represent an
// operator turning access OFF after assignment.
func (h *ContributeWSHub) resumeGateReason(c *ContributorConnection) string {
	tier := ""
	if c != nil && c.profile != nil {
		tier = c.profile.TrustTier
	}
	// The per-contributor half (revoked, disabled tier) is tierAccessGateReason,
	// which RoleCoverage shares. A revoked profile outranks every other reason,
	// as it always has; a disabled tier is reported after the hub checks.
	tierReason := h.tierAccessGateReason(tier)
	if tierReason == resumeRefusedAccessRevoked {
		return tierReason
	}
	if h.server == nil {
		return taskUnavailableHubNotReady
	}
	if h.server.deps != nil && h.server.deps.Config != nil {
		if h.server.deps.Config.HubView().ContributeSuspended {
			return taskUnavailableContributionSuspended
		}
	}
	return tierReason
}

// resumeRefusedAccessRevoked is the reason resumeGateReason gives for a revoked
// contributor profile.
const resumeRefusedAccessRevoked = "contribution access revoked"

// tierAccessGateReason is the one rule for "this trust tier may not be handed
// work": a revoked profile (resumeRefusedAccessRevoked) or a tier the operator
// listed in hub.disabled_tiers (taskUnavailableTierDisabled). "" means the tier
// is open. resumeGateReason refuses a resume with it, selectTaskPass refuses a
// fresh assignment with its disabled-tier half (tierDisabled; selection never
// checked revoked, which is refused at auth), and RoleCoverage uses it so a
// relay that would be refused for either reason does not count as
// contributor-first cover.
//
// It takes a tier rather than a connection so callers read the tier under c.mu
// and evaluate with every lock released. It reads the config without a lock,
// as selection does.
func (h *ContributeWSHub) tierAccessGateReason(tier string) string {
	if tier == contributorTierRevoked {
		return resumeRefusedAccessRevoked
	}
	if h.tierDisabled(tier) {
		return taskUnavailableTierDisabled
	}
	return ""
}

// tierDisabled reports whether the operator listed tier in hub.disabled_tiers
// (#2436 finding 2). It is the disabled-tier half of tierAccessGateReason, and
// what selectTaskPass refuses a fresh assignment with.
func (h *ContributeWSHub) tierDisabled(tier string) bool {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return false
	}
	for _, dt := range h.server.deps.Config.HubView().DisabledTiers {
		if dt == tier {
			return true
		}
	}
	return false
}

// mintFailureRepoCooldown is how long a repository stays excluded from selection
// after the App refused to mint a token scoped to it (#7869). A renamed repo
// stays broken until the operator fixes the repo list, so the block is long
// enough that the fleet is not re-discovering it on every 30 s retry; it is short
// enough that the fix takes effect without a restart.
const mintFailureRepoCooldown = 10 * time.Minute

// maxUnmintableRepoRetries bounds how many repo-scoped mint failures one
// selectTask call will absorb by moving to the next candidate before it gives up
// and reports the pass as unavailable. Each retry costs one GitHub round-trip.
const maxUnmintableRepoRetries = 3

// markRepoUnmintable records that a token scoped to repo could not be minted, so
// selection skips the repo's items until the cooldown lapses (#7869).
func (h *ContributeWSHub) markRepoUnmintable(repo string, now time.Time) {
	h.unmintableMu.Lock()
	defer h.unmintableMu.Unlock()
	if h.unmintableRepos == nil {
		h.unmintableRepos = make(map[string]time.Time)
	}
	h.unmintableRepos[repo] = now.Add(mintFailureRepoCooldown)
}

// repoUnmintable reports whether repo is inside its post-mint-failure cooldown,
// dropping the record once it has lapsed so a fixed repo is re-offered.
func (h *ContributeWSHub) repoUnmintable(repo string, now time.Time) bool {
	return !h.repoUnmintableUntil(repo, now).IsZero()
}

// repoUnmintableUntil shares the recorded exclusion and its expiry with the
// read-only queue projection. It never attempts a token mint.
func (h *ContributeWSHub) repoUnmintableUntil(repo string, now time.Time) time.Time {
	h.unmintableMu.Lock()
	defer h.unmintableMu.Unlock()
	until, ok := h.unmintableRepos[repo]
	if !ok {
		return time.Time{}
	}
	if !now.Before(until) {
		delete(h.unmintableRepos, repo)
		return time.Time{}
	}
	return until
}

func (h *ContributeWSHub) selectTask(c *ContributorConnection) *WSMessage {
	// The contributor round-robin (hivecommons/hive#26265) follows one
	// `ready` from here to its answer: who is waiting, what was kept for
	// another contributor, and the hand-out it booked.
	turn := h.rotationRelayBegin(c)
	return h.rotationRelaySettle(c, turn, h.selectTaskInTurn(c), time.Now())
}

// selectTaskInTurn is the selection itself: fix queue, issues, lane rework.
func (h *ContributeWSHub) selectTaskInTurn(c *ContributorConnection) (handed *WSMessage) {
	// hivecommons/hive#12805: an invalid or not-yet-acknowledged contributor
	// repository scope fails closed — nothing is leased or minted at all.
	if reason := repoScopeGateReason(c); reason != "" {
		return h.taskUnavailable(reason)
	}
	// #24113: a relay admitted without a model takes no work until it
	// reports one the hive accepts.
	if msg := h.modelPendingGate(c); msg != nil {
		return msg
	}
	// hivecommons/hive#26207: a producer role with no work lane has nothing
	// due from either queue. It is answered here, before the selection lock
	// and the board scan, and is never offered issue or fix work.
	if msg := h.producerNothingDueGate(c); msg != nil {
		return msg
	}
	if c != nil && c.selectionCancelled.Load() {
		return nil
	}
	// hivecommons/hive#26131: Drain mode holds producers. A relay whose role
	// is `produces` is handed nothing, issue or rework, until it ends.
	if msg := h.producerDrainGate(c); msg != nil {
		return msg
	}
	// hivecommons/hive#26195: the governor's cadence paces a Clanker-run
	// role as it paces the hive agent of that role. A role that is not due
	// is handed nothing; a task that does go out is the role's turn.
	if msg := h.roleCadenceGate(c); msg != nil {
		return msg
	}
	defer func() { h.noteRoleTurnHandedOut(c, handed) }()
	// hivecommons/hive#12436: "contributors should clean up their mess before
	// taking on new stuff" — a contributor's queued red-PR fixes are served
	// before any new issue at every task boundary. The one exception is the
	// operator's priority order (#25060 follow-up): an END-USER issue, or any
	// item OLDER than the queued fix, is offered first. The lane endpoint
	// sorts by the same rule (unclaimed_order.go), so the relay and a lane
	// worker see one queue.
	fixFirst := h.fixBeforeIssue(c)
	if fixFirst {
		if msg := h.selectFixTask(c); msg != nil {
			return msg
		}
	}
	// #7869: one selection may drop a candidate whose repository the App cannot
	// mint a token for and scan again; skippedUnmintable counts those drops so the
	// re-scan is bounded and an empty re-scan can name the real cause.
	pass := &selectPassState{}
	var result *WSMessage
	for {
		pass.retry = false
		msg := h.selectTaskPass(c, pass)
		if msg == nil && pass.retry {
			continue
		}
		skippedUnmintable := pass.skippedUnmintable
		if msg == nil && skippedUnmintable > 0 && skippedUnmintable <= maxUnmintableRepoRetries {
			continue
		}
		if msg != nil && skippedUnmintable > 0 && msg.Type == "task_unavailable" &&
			(msg.Reason == taskUnavailableNoMatchingWork || msg.Reason == taskUnavailableTokenMintFailed) {
			// Nothing else admissible after excluding the repo(s): say so, so the
			// operator fixes the repo list rather than the App credential.
			msg.Reason = taskUnavailableRepoUnmintable
		}
		result = msg
		break
	}
	// #28829: deliver the one-shot notes for issues withheld over an
	// unhonourable fix-repository declaration. selectTaskPass has returned,
	// so selectMu is released and the forge round-trip cannot block
	// selection.
	h.deliverFixRepoWithheldNotes(pass)
	if !fixFirst && (result == nil || (result.Type == "task_unavailable" &&
		(result.Reason == taskUnavailableNoMatchingWork || result.Reason == taskUnavailableQueueEmpty))) {
		// No admissible issue at this end of the queue: the queued fix is the
		// next item after all. A policy refusal (role, tier, quota) is returned
		// above unchanged; it is not answered with fix work.
		if msg := h.selectFixTask(c); msg != nil {
			return msg
		}
	}
	// Neither a queued fix nor an admissible issue: the PR rework this
	// relay's lane offers is the last source, and when none of it can be
	// handed over the answer names why (hivecommons/hive#26249).
	return h.withLaneRework(c, result)
}

// fixBeforeIssue reports whether the next queued fix is preferred to the best
// admissible issue under the operator's unclaimed order: an end-user issue
// first, then the older item. It is a cheap PEEK (the fix queue's head and a
// status-snapshot scan); the real selection still runs the full gates, so a
// peeking mistake costs a fallback, never a wrong assignment.
func (h *ContributeWSHub) fixBeforeIssue(c *ContributorConnection) bool {
	// A ready crossing a primary fix refill must reach selectFixTask's
	// one-shot guard regardless of the issue's rank.
	if c != nil {
		c.mu.Lock()
		_, primaryHeld := c.fixTasks[c.unseenPrimaryFix]
		c.mu.Unlock()
		if primaryHeld {
			return true
		}
	}
	fixRank, ok := h.headQueuedFixRank(c)
	if !ok {
		// Let selectFixTask recover orphaned or directed rework even when
		// the queue is currently empty.
		return true
	}
	issueRank, ok := h.bestIssueRank(c)
	if !ok {
		return true
	}
	return !unclaimedLess(issueRank, fixRank)
}

// headQueuedFixRank is the rank of the oldest queued fix this relay could take.
// The queue is kept oldest-first (fixqueue.sortQueue), so its head is the
// oldest; capacity/lease eligibility is not decided here.
func (h *ContributeWSHub) headQueuedFixRank(c *ContributorConnection) (unclaimedRank, bool) {
	if h == nil || c == nil || c.profile == nil || !relaySupportsFixPR(c) {
		return unclaimedRank{}, false
	}
	items := h.fixQueue().Queued("")
	if len(items) == 0 {
		return unclaimedRank{}, false
	}
	return prUnclaimedRank(items[0], time.Now()), true
}

// bestIssueRank is the rank of the head of the issue lane's own unclaimed
// order: end-user first, then priority, then oldest. It reads the same snapshot
// and lane matcher the selection pass and the lane endpoint use, so the three
// agree on the head of the queue.
func (h *ContributeWSHub) bestIssueRank(c *ContributorConnection) (unclaimedRank, bool) {
	if h == nil || h.server == nil {
		return unclaimedRank{}, false
	}
	h.server.statusMu.RLock()
	status := h.server.status
	h.server.statusMu.RUnlock()
	if status == nil {
		return unclaimedRank{}, false
	}
	role := ""
	if c != nil {
		role = normalizeAgentRole(c.role)
	}
	var disabled []string
	var cfg *config.Config
	if h.server.deps != nil && h.server.deps.Config != nil {
		cfg = h.server.deps.Config
		disabled = cfg.HubView().DisabledRepos
	}
	matcher := &ContributeWSHub{server: h.server}
	best := unclaimedRank{}
	found := false
	for _, repo := range status.Repos {
		if len(repo.ActionableIssues) == 0 || repoSwitchedOff(cfg, repo.Full, repo.Name, disabled) {
			continue
		}
		forEachActionableIssue(nil, "", repo.Full, repo.ActionableIssues, func(issue map[string]any, _ worksource.Ref) {
			if role != "" && !matcher.issueMatchesAgentRole(role, repo.Full, issue) {
				return
			}
			rank := issueUnclaimedRank(actionableIssueRankFromMap(issue))
			if !found || unclaimedLess(rank, best) {
				best, found = rank, true
			}
		})
	}
	return best, found
}

// evalAssignType is the frame an eval dispatch is sent as
// (hivecommons/hive#22339). It is deliberately NOT task_assign: handleReady's
// task_assign path mints a scoped token, books pickup and lease state and may
// write to GitHub, and none of that may happen for an eval task. A relay that
// has not opted in never receives one.
const evalAssignType = "eval_assign"

// selectTaskOrEval is selectTask with the eval queue as the lowest priority
// (hivecommons/hive#22339). Production selection always runs first; an eval
// entry is considered only when it found nothing for this connection — no
// fix task, no admissible issue (no_matching_work or queue_empty) — and every
// other answer, including a production task and every operator or policy
// refusal, is returned unchanged.
func (h *ContributeWSHub) selectTaskOrEval(c *ContributorConnection) *WSMessage {
	// hivecommons/hive#25133: a reviewer ClankeR takes review-queue work
	// only, never issue tasks or eval.
	if h.isClankerReviewer(c) {
		return h.offerClankerReviewTask(c, time.Now())
	}
	selectProduction := h.evalSelectProduction
	if selectProduction == nil {
		selectProduction = h.selectTask
	}
	msg := selectProduction(c)
	if msg == nil || msg.Type != "task_unavailable" {
		return msg
	}
	if msg.Reason != taskUnavailableNoMatchingWork && msg.Reason != taskUnavailableQueueEmpty {
		return msg
	}
	if ev := h.offerEvalTask(c, time.Now()); ev != nil {
		return ev
	}
	return msg
}

// offerEvalTask hands c an eval entry when it is eligible, or returns nil.
// Eligible means: the relay declared capabilities.eval.opt_in, it is under
// both its declared daily cap and the hub-side count of eval tasks it was
// given in the last 24 hours, it is an otherwise idle task-driven relay (no
// role lane, standby, quota hold or task from another hive), and its run
// configuration differs from every configuration the entry already went to.
//
// It touches only the eval queue: no claim, lease, currentTask, scoped token,
// rate-window slot, label or comment, so the GitHub issue never learns an
// eval run happened.
func (h *ContributeWSHub) offerEvalTask(c *ContributorConnection, now time.Time) *WSMessage {
	if h == nil || c == nil {
		return nil
	}
	// #22316: opt-in twice over. The OPERATOR switch (hub.contribute_eval_enabled,
	// default false) gates the whole mode, on top of the contributor's own relay
	// opt-in checked below: a hive that never asked for eval never offers it.
	if h.server == nil || h.server.deps == nil || h.server.deps.Config == nil ||
		!h.server.deps.Config.HubView().ContributeEvalEnabled {
		return nil
	}
	c.mu.Lock()
	var decl *ContributorEvalDeclaration
	if c.capabilities != nil {
		decl = c.capabilities.Eval
	}
	idle := c.currentTask == nil && c.role == "" && !c.standbyDeclared && !c.quotaHeld && !c.loginHeld && !c.busyElsewhere
	c.mu.Unlock()
	dailyCap := decl.dailyCap()
	if dailyCap <= 0 || !idle {
		return nil
	}
	identity := identityOf(c)
	if _, held := h.contributorQuotaHoldActive(identity, now); held {
		return nil
	}
	configuration := evalConfigurationKey(c)
	entry, ok := h.evalQueueStore().Offer(identity, configuration, dailyCap, now)
	if !ok {
		return nil
	}
	h.logger.Info("[contribute-ws] eval task offered",
		"username", identity, "eval_id", entry.EvalID, "repo", entry.Repo,
		"number", entry.Number, "configuration", configuration)
	return &WSMessage{
		Type:    evalAssignType,
		Seq:     h.nextSeq(),
		Kind:    "eval",
		TaskID:  entry.EvalID,
		EvalID:  entry.EvalID,
		Repo:    entry.Repo,
		Number:  entry.Number,
		BaseSHA: entry.BaseSHA,
	}
}

// maxRefusedAtCommitRetries bounds how many candidates one ready may try
// after their claims were refused at commit (#23609).
const maxRefusedAtCommitRetries = 3

// selectPassState is what one selectTask call carries across its passes.
type selectPassState struct {
	// skippedUnmintable counts candidates dropped for a repo-scoped mint
	// failure (#7869).
	skippedUnmintable int
	// refusedAtCommit maps an issue whose claim the ledger refused at commit
	// on an earlier pass to the refusal, so the next pass skips it as held
	// and offers the next candidate (#23609).
	refusedAtCommit map[string]string
	// fixRepoWithheld collects the issues this pass withheld because their
	// fix-repository declaration cannot be honoured (#28829). The notes are
	// delivered after the pass returns, outside selectMu, by
	// deliverFixRepoWithheldNotes.
	fixRepoWithheld []fixRepoWithheld
	// retry is set by a pass that returns nil after a refusal at commit so
	// the caller scans again.
	retry bool
	// skippedForkArchived counts hand-outs rolled back because the
	// contributor's fork of the repository is archived (#28935).
	skippedForkArchived int
	// archivedForks maps each repository rolled back for an archived fork to
	// that fork, so the retry-cap answer names every one (#28935).
	archivedForks map[string]string
	// archivedForkItems counts the issues those rollbacks withheld.
	archivedForkItems int
}

// selectTaskPass is one selection scan. It returns nil when it dropped a
// candidate for a repo-scoped mint failure (#7869) or a claim refused at
// commit (#23609) and the caller should scan again; every other outcome is a
// message.
func (h *ContributeWSHub) selectTaskPass(c *ContributorConnection, pass *selectPassState) *WSMessage {
	skippedUnmintable := &pass.skippedUnmintable
	// selectMu makes offer→claim atomic: scan the candidates, pick one, commit
	// it to the connection, so two contributors are never handed the same item.
	// It guards IN-MEMORY state only. The GitHub round-trips that decorate a
	// claim — the scoped-token mint and the push-permission lookup — run AFTER
	// the unlock below (hivecommons/hive#7775). They used to run inside this
	// section, which serialized every contributor's `ready` behind one
	// contributor's GitHub latency; and before #26207, when handleReady still
	// ran on the connection's read goroutine, a contributor queued behind a
	// few slow selections stopped reading the hub's pongs, was hung up on by
	// the heartbeat loop, and then had an assignment committed to its dead
	// socket. Selection now runs on the connection's worker (ws_inbox.go)
	// with the read loop left free for liveness frames, and the
	// selectionCancelled check below gives the lock straight back when the
	// socket dies while its request waits. The claim itself (currentTask, the
	// lease, the rate-window slot) IS the
	// reservation other selections see, so it can safely be decorated unlocked
	// and rolled back if the decoration fails.
	h.selectMu.Lock()
	unlocked := false
	unlock := func() {
		if !unlocked {
			unlocked = true
			h.selectMu.Unlock()
		}
	}
	defer unlock()

	// hivecommons/hive#26207: this connection closed while its request waited
	// for the lock. Give the lock straight back instead of scanning the board
	// for a socket nobody reads; nothing has been claimed yet.
	if c != nil && c.selectionCancelled.Load() {
		return nil
	}

	if h.server == nil {
		// No server reference — the hub cannot read status or config, so there is
		// nothing to select from. Jorge flagged this path as arguably not
		// contributor-visible; it is folded into hub_not_ready since it is the same
		// "the hub cannot serve work yet" condition and giving it a reason is
		// trivial and harmless (#2546).
		return h.taskUnavailable(taskUnavailableHubNotReady)
	}

	requestedRole := ""
	if c != nil {
		requestedRole = normalizeAgentRole(c.role)
	}
	// The gate that admitted the claim is the gate that must keep admitting its
	// WORK. A Clanker-run agent is checked against hub.clanker_agent_roles and
	// hub.clanker_agent_grants here, not against the ordinary delegatable list,
	// so a granted privileged role actually receives that lane's tasks and a
	// revoked grant refuses the next request.
	clankerAgent := c != nil && c.clankerAgent
	if requestedRole != "" {
		if ok, reason := h.roleClaimAllowedForRunner(c, requestedRole, clankerAgent); !ok {
			h.logger.Warn("[contribute-ws] refusing task: agent role not permitted",
				"username", identityOf(c), "role", requestedRole, "reason", reason)
			h.recordDecision(decisionUsername(c), decisionRefused, "", "", 0,
				"agent role "+requestedRole+" not permitted: "+reason)
			return h.taskUnavailable(taskUnavailableRoleNotPermitted)
		}
		// A Clanker may hold a role only if that role has work it can be
		// handed. The role/grant gate above says WHO may run it; this says
		// WHETHER there is anything to offer. A role the table marks "none"
		// (or a disabled lane) is refused with its reason instead of sitting
		// idle and being reported as running.
		if clankerAgent {
			var cfg *config.Config
			if h.server.deps != nil {
				cfg = h.server.deps.Config
			}
			lane := resolveClankerLane(cfg, requestedRole)
			// A ci_queue role has work, but it is pull requests served by
			// GET /api/contribute/role-work, never issues from this
			// selector. Refuse here with a reason that names the route, so
			// a relay authenticating with the role is not handed CI-labelled
			// issues by keyword (the issue match refuses the lane kind too).
			if lane.Kind == clankerLaneCIQueue || lane.Kind == clankerLaneAdjudication {
				lane = clankerLane{Kind: clankerLaneNone, Reason: "its work is pull requests on GET /api/contribute/role-work?role=" + requestedRole + ", not issues"}
			}
			// A cadence role's work is one due turn, served by the same
			// role-work claim a lane worker makes, never the selector. The
			// producer gate above usually answers first; this keeps the
			// refusal true even where that gate does not apply.
			if lane.Kind == clankerLaneCadence {
				lane = clankerLane{Kind: clankerLaneNone, Reason: "its work is the one turn its cadence lane offers on GET /api/contribute/role-work?role=" + requestedRole + ", never issues from this selector"}
			}
			if lane.Kind == clankerLaneNone {
				h.logger.Warn("[contribute-ws] refusing task: agent role has no work lane",
					"username", identityOf(c), "role", requestedRole, "reason", lane.Reason)
				h.recordDecision(decisionUsername(c), decisionRefused, "", "", 0,
					"agent role "+requestedRole+" has no work lane: "+lane.Reason)
				msg := h.taskUnavailable(taskUnavailableRoleNoLane)
				msg.Message = "agent role " + requestedRole + " has no work lane: " + lane.Reason
				return msg
			}
		}
	}
	if h.server.deps != nil && h.server.deps.Config != nil && h.server.deps.Config.HubView().ContributeSuspended {
		// #2546: the operator suspended the whole contribute queue. Previously this
		// returned a bare nil and the contributor waited in silence, unable to tell
		// "suspended" from "misconfigured" from "wedged". Send an explicit
		// contribution_suspended negative-ack so the idle state is legible.
		return h.taskUnavailable(taskUnavailableContributionSuspended)
	}

	h.server.statusMu.RLock()
	status := h.server.status
	h.server.statusMu.RUnlock()

	if status == nil {
		// #2546: no status snapshot yet (hub still warming up). Same wire-shape as
		// above, distinct reason, so the contributor learns it is a transient
		// not-ready state rather than a permanent refusal.
		return h.taskUnavailable(taskUnavailableHubNotReady)
	}

	// #2436 finding 2: refuse to assign work to a contributor whose TrustTier is
	// switched off via hub.disabled_tiers. This control was declared and
	// admin-writable but never read, so an operator "disabling" a tier changed
	// nothing. Send an explicit tier_disabled negative-ack rather than silently
	// handing out work anyway.
	tier := ""
	if c.profile != nil {
		tier = c.profile.TrustTier
	}
	// The disabled-tier rule is tierDisabled, which RoleCoverage shares through
	// tierAccessGateReason, so a relay refused here is never reported as
	// covering its role.
	if h.tierDisabled(tier) {
		h.logger.Warn("[contribute-ws] refusing task: tier disabled",
			"username", identityOf(c), "tier", tier)
		h.recordDecision(decisionUsername(c), decisionRefused, "", "", 0,
			"tier "+tier+" is disabled on this hive")
		return h.taskUnavailable(taskUnavailableTierDisabled)
	}

	// identityHolds counts, per account, how many tasks that account currently
	// holds across ALL of its live connections and sessions, the source of
	// truth for the #2436 finding 3 concurrency gate (one account opening
	// several connections or sessions must not exceed MaxConcurrent, #23486).
	// Both are keyed by tierMeterKey: a Clanker-run agent is sized by its
	// grant, so its task is not one of the account's tier slots and it is not
	// refused for them (meterKey is "" for it).
	identityHolds := make(map[string]int)
	h.mu.RLock()
	for _, conn := range h.connections {
		conn.mu.Lock()
		if key := tierMeterKeyLocked(conn); conn.currentTask != nil && key != "" {
			identityHolds[key]++
		}
		conn.mu.Unlock()
	}
	h.mu.RUnlock()
	meterKey := tierMeterKey(c)

	// activeIssues is every issue held against this contributor, named by its
	// hold, through the one definition the Ready-work queue reads too
	// (issueHolds, #23609): live relay tasks so we do not double-assign,
	// unexpired leases (#7773, #29086), ledger claims, this contributor's own
	// included (#8380, #29114), a person's claim the issue wears
	// (hive/claimed-by-human) and the bundle holds of held roots (#22416). An
	// issue whose claim was refused at commit on an earlier pass of this
	// ready is held too, so the rescan offers the next candidate instead.
	activeIssues := h.issueHolds(status.Repos, time.Now())
	// An issue a lane worker holds through the role-work claim endpoint is
	// held too, whatever login the worker runs under (#26157).
	h.addLaneIssueHolds(activeIssues, status.Repos)
	for key, reason := range pass.refusedAtCommit {
		if _, held := activeIssues[key]; !held {
			activeIssues[key] = issueHoldRefusedAtCommit + reason
		}
	}

	// #2436 finding 3 / #2566: enforce tier_limits per identity. The config ships
	// populated MaxConcurrent/MaxPerHour/MaxPerDay defaults, so an operator
	// reasonably believes concurrency AND rate are capped — and since #2562 the
	// Management & Operations control-plane DISPLAYS all three as if authoritative.
	// Before this, only MaxConcurrent was enforced; MaxPerHour / MaxPerDay were left
	// as TODO(#2436) and never read, so the hourly/daily numbers an operator set (or
	// saw in the control-plane) were inert. All three are now enforced here.
	//
	// A limit <= 0 is treated as "unlimited" for every field (the "advisor" default
	// is 0 across the board, and existing configs that never set a field must keep
	// working). MaxConcurrent counts tasks currently HELD (identityHolds, from the
	// live-connection scan above); MaxPerHour / MaxPerDay count tasks ASSIGNED inside
	// the trailing rateLimitHourWindow / rateLimitDayWindow (rolling windows, see
	// assignmentTimes). Concurrency is checked first as the tightest, most immediate
	// gate; the rate windows are checked next so a contributor learns exactly which
	// cap they hit. The daily assignment is recorded only once a task is actually
	// shipped, at the task_assign site below.
	if h.server.deps != nil && h.server.deps.Config != nil {
		if limits, ok := h.server.deps.Config.HubView().TierLimits[tier]; ok {
			if meterKey != "" && limits.MaxConcurrent > 0 && identityHolds[meterKey] >= limits.MaxConcurrent {
				h.logger.Warn("[contribute-ws] refusing task: concurrency limit reached",
					"username", identityOf(c), "tier", tier,
					"held", identityHolds[meterKey], "max_concurrent", limits.MaxConcurrent)
				h.recordDecision(decisionUsername(c), decisionRefused, "", "", 0,
					"concurrency limit for tier "+tier+": holding "+
						strconv.Itoa(identityHolds[meterKey])+" of "+
						strconv.Itoa(limits.MaxConcurrent))
				return h.taskUnavailable(taskUnavailableConcurrencyLimit)
			}
		}
	}
	// The hourly/daily caps live in tierRateLimitReached, which RoleCoverage
	// shares, so a relay refused here is never reported as covering its role.
	switch hit := h.tierRateLimitReached(meterKey, tier, time.Now()); hit.Reason {
	case taskUnavailableHourlyLimit:
		h.logger.Warn("[contribute-ws] refusing task: hourly rate limit reached",
			"username", identityOf(c), "tier", tier,
			"assigned_last_hour", hit.Count, "max_per_hour", hit.Max)
		h.recordDecision(decisionUsername(c), decisionRefused, "", "", 0,
			"hourly rate limit for tier "+tier+": "+strconv.Itoa(hit.Count)+
				" assigned in the last hour, max "+strconv.Itoa(hit.Max))
		return h.taskUnavailable(taskUnavailableHourlyLimit)
	case taskUnavailableDailyLimit:
		h.logger.Warn("[contribute-ws] refusing task: daily rate limit reached",
			"username", identityOf(c), "tier", tier,
			"assigned_last_day", hit.Count, "max_per_day", hit.Max)
		h.recordDecision(decisionUsername(c), decisionRefused, "", "", 0,
			"daily rate limit for tier "+tier+": "+strconv.Itoa(hit.Count)+
				" assigned in the last day, max "+strconv.Itoa(hit.Max))
		return h.taskUnavailable(taskUnavailableDailyLimit)
	}

	// A contributor whose provider account is out of quota is offered nothing
	// until the quota is back (contribute_quota_hold.go). Checked after the
	// operator gates and before the candidate scan, like the streak below,
	// which it replaces for this kind of failure. The wire reason stays
	// no_matching_work, so an existing relay backs off and prints the message
	// at its slow cadence instead of a raw reason code every 30 seconds.
	// Logged once per hold, not on every ready, and at Info: the refusal is
	// the hold working as designed.
	if hold, held, first := h.contributorQuotaHoldSkip(identityOf(c), time.Now()); held {
		if first {
			h.logger.Info("[contribute-ws] refusing task: "+contributorQuotaHoldReason,
				"username", identityOf(c),
				"hold_count", hold.Count,
				"held_until", hold.Until.UTC().Format(time.RFC3339),
				"reset_stated", hold.ResetStated)
			h.recordDecision(decisionUsername(c), decisionRefused, "", "", 0,
				contributorQuotaHoldReason+": provider quota exhausted, held until "+hold.Until.UTC().Format(time.RFC3339))
		}
		msg := h.taskUnavailable(taskUnavailableNoMatchingWork)
		msg.Message = contributorQuotaHoldNotice(hold)
		return msg
	}

	// #6450: pause claims for an identity whose recent assignments all died
	// within seconds — a dying agent runtime. Checked after the operator gates
	// (which are policy and must win the log/refusal narrative) and before the
	// candidate scan (so a broken runtime cannot book another issue's failure
	// cooldown). Hub-measured only; see contribute_failure_streak.go.
	if paused, streak, until := h.contributorFailureStreakActive(identityOf(c), time.Now()); paused {
		h.logger.Warn("[contribute-ws] refusing task: contributor failure streak",
			"username", identityOf(c),
			"consecutive_fast_failures", streak.Count,
			"consecutive_stall_failures", streak.StallCount,
			"paused_until", until.UTC().Format(time.RFC3339))
		h.recordDecision(decisionUsername(c), decisionRefused, "", "", 0,
			"contributor failure streak: "+strconv.Itoa(streak.Count)+
				" consecutive fast failures, "+strconv.Itoa(streak.StallCount)+
				" consecutive stall failures, paused until "+until.UTC().Format(time.RFC3339))
		msg := h.taskUnavailable(taskUnavailableFailureStreak)
		msg.Message = contributorFailureStreakMessage(streak, until)
		return msg
	}

	// Every worker-level gate let this connection through: it is an idle,
	// eligible worker asking for work, which is what makes its contributor
	// count in the round-robin (hivecommons/hive#26265).
	h.rotationRelayAsk(c, time.Now())

	totalAvailable := 0
	for _, repo := range status.Repos {
		totalAvailable += len(repo.ActionableIssues)
	}
	h.logger.Info("[contribute-ws] selectTask scanning", "repos", len(status.Repos), "totalIssues", totalAvailable, "cooldown", len(h.completedTasks), "active", len(activeIssues))

	var disabledRepos []string
	var heldIssues map[string]struct{}
	if h.server.deps != nil && h.server.deps.Config != nil {
		disabledRepos = h.server.deps.Config.HubView().DisabledRepos
		// Operator HOLD (#queue-hold): a manually-parked issue must never be offered,
		// indefinitely, until the operator Resumes it. Built once per selectTask from
		// the same canonical "%s#%d" keys the cooldown/active/failure checks use, so
		// the exclusion cannot miss on a repo-name spelling mismatch (#2648).
		heldIssues = queueHoldSet(h.server.deps.Config.HubView().ContributeQueueHold)
	}

	// --- Collect the eligible candidates, then order them (#2390) ---------------
	//
	// #2390 (castrojo): "a great default would be starting with MY PRs that are
	// blocking someone else or have been reviewed and are waiting for something."
	// i.e. before we hand a connected contributor a brand-new issue, prefer a work
	// item that is already THEIRS and needs their attention.
	//
	// Priority order applied below:
	//   1. The contributor's OWN work (candidate author == c.profile.GitHubUsername)
	//   2. Everything else — today's plain first-eligible ordering
	//
	// Honest scope note on the available signal:
	//   selectTask only iterates ActionableIssues (issues), and the per-candidate
	//   map carries `author` but NO review state. The richer signal #2390 really
	//   wants — "my PR has been reviewed / is approved / requested changes / is
	//   blocking someone else" — is not collected anywhere yet:
	//     * bin/enumerate-actionable.sh enumerates PRs with only
	//       title/labels/author/draft/url (no reviewDecision, no requested-changes,
	//       no "blocking"), and those PRs land in FrontendRepo.OpenPrs, which this
	//       selector does not read at all.
	//     * github.PullRequest has no review-decision field.
	//   So this change implements ONLY the ordering half of #2390, keyed on the one
	//   own-work signal that actually exists today (issue authorship). When the
	//   contributor has no own-authored candidate, we fall back to today's exact
	//   ordering — behaviour is unchanged in that (common) case.
	//
	//   TODO(#2390, depends on read-only-gh #2393-#2396): thread review state into
	//   the candidate data — extend enumerate-actionable.sh to collect the
	//   contributor's own open PRs together with their reviewDecision
	//   (APPROVED / CHANGES_REQUESTED / REVIEW_REQUIRED) and any "blocking" signal,
	//   surface those as candidates here, and refine ownWorkPriority to rank a
	//   reviewed/blocking own-PR ahead of a merely-own issue. Guard gracefully when
	//   that data is absent, exactly as the ownWork fallback does now.
	ownUsername := ""
	var ownInterests []string
	if c.profile != nil {
		ownUsername = c.profile.GitHubUsername
		ownInterests = c.profile.LabelInterests
	}
	// interestMatchesLabels reports whether any of the issue's labels matches one of
	// the contributor's opt-in label interests (#2637), case-insensitively. Empty
	// interests → never a match (the affinity tier is then a no-op). This is the
	// SOFT routing signal: a contributor with interests set is offered matching work
	// first (see the sort below), but still receives non-matching work when none
	// matches, so a willing contributor never sits idle.
	interestMatchesLabels := func(labels []string) bool {
		if len(ownInterests) == 0 || len(labels) == 0 {
			return false
		}
		for _, want := range ownInterests {
			for _, have := range labels {
				if strings.EqualFold(strings.TrimSpace(want), strings.TrimSpace(have)) {
					return true
				}
			}
		}
		return false
	}
	declaredCaps, declaredBackend := capabilityRoutingInputs(c)

	type candidate struct {
		repoFull string
		number   int
		forge    string
		host     string
		forgeURL string
		// ref is the candidate's canonical, source-aware identity
		// (kubestellar/hive#4245). Every exclusion below keys on ref.Key(), so
		// two zero-numbered external items are distinct work rather than one
		// shared "repo#0".
		ref            worksource.Ref
		title          string
		body           string
		targetBranch   string
		unparkDecision string
		url            string
		stage          string
		labels         []string
		lane           string
		// issue is the enumeration's record, for the role match of the model
		// preference (rotationOtherRoles).
		issue map[string]any
		// issueRank is the ONE actionable-issue rank (end-user, priority tier,
		// priority label, age) github.RankActionableIssues sorts by. The lane
		// endpoint reuses the same key (unclaimed_order.go), so a relay and a
		// lane worker see one priority order.
		issueRank ghpkg.ActionableIssueRank
		isOwn     bool
		// interestMatch is true when the issue carries a label the contributor has
		// opted into (#2637). It is a SOFT priority tier below own-work: matching
		// work is offered first, but a contributor with no match still gets other
		// work. Off entirely when the contributor set no interests.
		interestMatch bool
		requirements  ContributorTaskRequirements
		// recentFailures is the issue's current consecutive-failure count (#2435).
		// It is a stable tie-break in the ordering below: among equally-admissible
		// candidates, fewer-recent-failures first. Issues in an active failure
		// cooldown are already excluded above, so this only deprioritises an issue
		// whose short cooldown just elapsed but which still has failure history —
		// a backstop that keeps the queue moving even if the ledger is imperfect.
		recentFailures     int
		extEngine          string
		extMode            string
		extCapability      string
		extWorkflowVersion string
		// family is the candidate as the dispatch-time bundling reads it
		// (number, title, body, dependencies) - hivecommons/hive#22408.
		family ghpkg.Issue
		// openSubIssues > 0 marks a decomposed root the tracker rule would
		// hold for its open children: it is offered only as the anchor of a
		// work bundle, never as a single task.
		openSubIssues int
		// bundle is the work package this candidate anchors: claiming the
		// root hands over the root plus these children (#22408).
		bundle *scheduler.WorkBundle
		// stackBlocked marks a candidate withheld only for open GitHub
		// blocked-by edges, kept for the stack planners (#22903): it is
		// offered only with a stack plan. stackDecision is that refusal.
		stackBlocked  bool
		stackDecision contributorAdmissionDecision
		// stack is the candidate's active-stacking plan (#22903), nil
		// when it is offered as before.
		stack *scheduler.StackLayerPlan
		// fixRepo / fixForge are the managed repository the task's fix
		// belongs to when it is not the repository the issue is in, and that
		// repository's forge (#28829). Empty for an ordinary task; resolved
		// against the hive's managed repositories before the candidate is
		// admissible, so issue text alone can never widen a credential.
		fixRepo  string
		fixForge string
	}
	var candidates []candidate
	capabilityMismatchSeen := false
	unmintableRepoSeen := false
	// The repositories skipped below because this contributor cannot push to
	// their fork of them (contribute_repo_push_hold.go).
	var pushHeldRepos []contributorRepoPushHold
	// The repositories skipped because this contributor's fork of them is
	// archived, repository to fork (contribute_push_target.go).
	archivedForks := map[string]string{}
	// #19052: candidates seen vs dropped per filter, so an empty candidate set
	// can say whether the queue is empty or every item was filtered out.
	issuesSeen := 0
	filtered := map[string]int{}
	// liveGateFirst is the first live-gate refusal this pass met (a remembered
	// one in the scan, or a fresh one in the gate loop below), kept so the
	// no_matching_work answer can name it instead of leaving the relay and
	// the operator with an opaque live_gate count (#23488).
	liveGateFirst := ""
	// #12805: the connection's acknowledged repository scope. Nil / mode "all"
	// leaves selection exactly as before; "selected" skips every repo outside
	// it here, before any lease or mint, so out-of-scope work stays available
	// to other contributors.
	repoScope := acknowledgedRepoScope(c)
	scopeHost := repoScopeDefaultHost
	if repoScope.restricts() && h.server.deps != nil && h.server.deps.Config != nil {
		scopeHost = h.server.deps.Config.GitHub.Forge()
	}

	// One ledger snapshot for this whole selection pass (#3845), shared with the
	// contributor-neutral admission gate below so ReadyQueue and selectTask judge
	// dependencies against the same contract. Discarded when the pass ends, so
	// every selection re-observes current state rather than trusting a cache.
	admissionSweep := h.newAdmissionSweep()

	// Active stacking (#22903): whether any scanned repository builds
	// stacks, and the family siblings being worked right now (a relay lease
	// or an issue claim), which hold their family's next layer.
	stackingSeen := false
	stackInFlight := map[string][]int{}

	for _, repo := range status.Repos {
		if len(repo.ActionableIssues) == 0 {
			continue
		}
		var cfg *config.Config
		if h.server.deps != nil {
			cfg = h.server.deps.Config
		}
		if repoSwitchedOff(cfg, repo.Full, repo.Name, disabledRepos) {
			issuesSeen += len(repo.ActionableIssues)
			filtered[filterDisabledRepo] += len(repo.ActionableIssues)
			continue
		}
		forge, host, forgeURL, eligible := contributorRepoIdentity(cfg, repo.Full)
		if !repoInAcknowledgedScope(cfg, repo.Full, repoScope, scopeHost) {
			// Counted, not silent (the 2026-12-20 role-work incident). A scoped
			// relay's refused-ready
			// summary must account for every listed item; an out-of-scope
			// repository dropped without a count made an eligible item in a
			// second repo invisible - neither offered nor named as withheld.
			issuesSeen += len(repo.ActionableIssues)
			filtered[filterRepoOutOfScope] += len(repo.ActionableIssues)
			continue
		}
		if !eligible {
			issuesSeen += len(repo.ActionableIssues)
			filtered[contributorRepoRefusal(cfg, repo.Full)] += len(repo.ActionableIssues)
			continue
		}
		if forge == config.ForgeForgejo {
			if declaredCaps == nil || !declaredCaps.DeclaresCapability("forgejo_contributor_v1") {
				issuesSeen += len(repo.ActionableIssues)
				filtered[filterForgejoCapabilityRequired] += len(repo.ActionableIssues)
				continue
			}
			if c.profile.TrustTier != "contributor" && c.profile.TrustTier != "trusted" && c.profile.TrustTier != "merger" {
				issuesSeen += len(repo.ActionableIssues)
				filtered[filterForgejoTierIneligible] += len(repo.ActionableIssues)
				continue
			}
		}
		// #22936: CI busy or worse in enforce mode pauses new issue tasks here.
		if h.ciPressureRelayPaused(repo.Full) {
			issuesSeen += len(repo.ActionableIssues)
			filtered[filterCIPressure] += len(repo.ActionableIssues)
			continue
		}
		if h.repoArchived(repo.Full) {
			// hivecommons/hive#24291: an archived repository is read-only;
			// no contributor can open a PR there.
			issuesSeen += len(repo.ActionableIssues)
			filtered[filterArchivedRepo] += len(repo.ActionableIssues)
			h.logArchivedSkipOnce(repo.Full, "items", len(repo.ActionableIssues))
			continue
		}
		if h.repoUnmintable(repo.Full, time.Now()) {
			unmintableRepoSeen = true
			// #7869: the App could not mint a token scoped to this repo moments ago
			// (renamed / deleted / dropped from the installation). Offering its items
			// would fail the same way; skip the whole repo until the cooldown lapses.
			// The skip is COUNTED, never silent - measured live (2026-12-20), an
			// eligible unclaimed issue in an unmintable second repo was neither
			// offered nor named in the relay's "N listed items were not offered
			// to you" summary, so it was never dispatched and nobody could tell
			// why.
			issuesSeen += len(repo.ActionableIssues)
			filtered[taskUnavailableRepoUnmintable] += len(repo.ActionableIssues)
			h.logger.Info("[contribute-ws] skip: repo excluded after a repo-scoped token mint failure",
				"repo", repo.Full, "items", len(repo.ActionableIssues))
			continue
		}
		// This contributor's last task in the repository ended because the
		// push to their fork was rejected, and the hold booked for it still
		// stands: every issue here would end the same way for them, so the
		// whole repository is skipped. Only for this contributor (every
		// session of the account): other contributors scan it as usual, and
		// nothing is booked against its issues. Logged once per hold, not on
		// every scan.
		if hold, held, first := h.contributorRepoPushHoldSkip(contributorFlapIdentity(c), repo.Full, time.Now()); held {
			// Counted like every other drop: the message names the
			// held repositories, and the filtered count says how many items
			// they hold so the relay's arithmetic is total.
			issuesSeen += len(repo.ActionableIssues)
			filtered[filterRepoPushHold] += len(repo.ActionableIssues)
			pushHeldRepos = append(pushHeldRepos, hold)
			if first {
				h.logger.Info("[contribute-ws] skip: "+contributorRepoPushHoldReason,
					"username", decisionUsername(c), "repo", repo.Full, "items", len(repo.ActionableIssues),
					"hold_count", hold.Count, "held_until", hold.Until.UTC().Format(time.RFC3339))
			}
			continue
		}
		// hivecommons/hive#28935: this contributor's fork of the repository
		// is archived, so every push to it is refused. Only this account is
		// held out; the dispatch check below put the entry there.
		if fork, archived := h.forkArchivedSkip(repo.Full, ownUsername, time.Now()); archived {
			issuesSeen += len(repo.ActionableIssues)
			filtered[filterForkArchived] += len(repo.ActionableIssues)
			archivedForks[repo.Full] = fork
			continue
		}
		repoStacking := h.relayStackingOn(repo.Full)
		repoFamilyStacking := repoStacking && h.relayStackPolicy(repo.Full).Mode == config.StackModeFamily
		if repoStacking {
			stackingSeen = true
		}
		forEachActionableIssue(h.logger, "[contribute-ws]", repo.Full, repo.ActionableIssues, func(issue map[string]any, ref worksource.Ref) {
			itemKey := ref.Key()
			number := ref.Number
			issuesSeen++
			if repoFamilyStacking && relayStackableRef(ref, forge, "") {
				body, _ := issue["body"].(string)
				if root := ghpkg.ParseParentMarker(body); root > 0 && root != number {
					_, inFlight := activeIssues[itemKey]
					if !inFlight {
						_, inFlight = h.claimFromIssueMap(issue, time.Now())
					}
					if inFlight {
						key := relayStackFamilyKey(repo.Full, root)
						stackInFlight[key] = append(stackInFlight[key], number)
					}
				}
			}
			// Operator HOLD (#queue-hold): skip a manually-parked issue outright. This
			// is a persistent operator decision, DISTINCT from the time-based cooldown
			// below — a held issue never becomes a candidate until the operator Resumes
			// it. Keyed on the same canonical "%s#%d" as every other exclusion.
			if _, isHeld := heldIssues[itemKey]; isHeld {
				filtered[filterOperatorHold]++
				return
			}
			// The live gate below refused this item moments ago (a hold, a
			// lost triage label, a failed read): leave it out without
			// another forge read until the refusal lapses.
			if gateReason, _, gateBlocked := h.assignBlockedRefusal(itemKey, time.Now()); gateBlocked {
				filtered[filterLiveGate]++
				if liveGateFirst == "" {
					liveGateFirst = gateReason
				}
				return
			}
			if h.isTaskInCooldownKey(itemKey) {
				filtered[filterCooldown]++
				return
			}
			// #3987: skip an issue with a live no_work_needed completion verdict
			// (the #2547 shape — shippable parts merged, remainder maintainer-
			// gated, no open PR left for the claim ledger to see). The verdict
			// is voided the moment the issue shows activity newer than it, so a
			// genuinely reopened issue comes straight back into the pool.
			// A verdict recorded before a standing owner direction does not
			// withhold the issue (#25980); see contribute_owner_direction.go.
			directionAt := h.standingDirectionAt(repo.Full, number)
			if h.isSuppressedByNoWorkVerdictKey(itemKey, issueUpdatedAtFromMap(issue)) && !h.noWorkVerdictPredatesDirection(itemKey, directionAt) {
				filtered[filterNoWorkVerdict]++
				return
			}
			// #2435: skip an issue still inside its short post-failure cooldown or
			// its longer quarantine. This is the primary livelock fix — a failing
			// issue at the head of the scan is no longer instantly re-admissible.
			if h.isTaskInFailureCooldownKey(itemKey) {
				filtered[filterFailureCooldown]++
				return
			}
			// hivecommons/hive#13093: this contributor released the item
			// without shipping recently; others may take it, not them.
			if h.inReclaimCooldown(identityOf(c), itemKey) {
				filtered[filterReclaimCooldown]++
				return
			}
			// hivecommons/hive#13579: an item contributors keep dropping is
			// withheld from the contributor that dropped it for the cool-off
			// (#13763); other contributors and the hive's agents still take it.
			if _, ok := h.inContributorCoolOff(contributorFlapKey(contributorFlapIdentity(c), itemKey)); ok {
				filtered[filterCooldown]++
				return
			}
			if hold, held := activeIssues[itemKey]; held {
				// A claim the ledger refused at commit on an earlier pass of
				// this ready stays an admission refusal in the filter counts,
				// as it was before the rescan (#23609).
				if strings.HasPrefix(hold, issueHoldRefusedAtCommit) {
					filtered[filterAdmission]++
				} else {
					filtered[filterInFlight]++
				}
				if h.inFlightSkipChanged(itemKey, hold) {
					h.logger.Info("[contribute-ws] skip: issue is held",
						"username", decisionUsername(c), "repo", repo.Full, "number", number, "hold", hold)
				}
				return
			}
			labels := stringSliceFromAny(issue["labels"])
			stage := runStageFromIssueMap(issue)
			if stage != "" && !relaySupportsRunStage(c) {
				capabilityMismatchSeen = true
				h.logger.Info("[contribute-ws] skip: run stage requires a relay capability",
					"repo", repo.Full, "number", number, "stage", stage, "required_capability", capRunStage)
				return
			}
			// #8361: an item bound to an external engine is refused, never
			// downgraded to local work, unless the binding is enabled and the
			// relay declared the engine capability.
			extEngine := extExecEngineFromIssueMap(issue)
			extMode := ""
			extCapability := ""
			extWorkflowVersion := ""
			if extEngine != "" {
				// External execution has no Forgejo credential handoff; never dispatch
				// it as though the external engine could work this repository.
				if forge == config.ForgeForgejo {
					filtered[filterForgejoExternalUnsupported]++
					return
				}
				if ok, reason := h.extExecAdmissible(extEngine, c); !ok {
					capabilityMismatchSeen = true
					h.logger.Info("[contribute-ws] skip: external execution item refused",
						"repo", repo.Full, "number", number, "engine", extEngine, "reason", reason)
					return
				}
				var cfg *config.Config
				if h.server != nil && h.server.deps != nil {
					cfg = h.server.deps.Config
				}
				extMode = extExecMode(extEngine, cfg)
				extCapability, _, _ = extExecGate(extEngine, cfg)
				extWorkflowVersion = extExecWorkflowVersion(extEngine, cfg)
			}
			requirements := TaskRequirementsFromLabels(labels)
			if !ContributorCanRunTask(declaredCaps, declaredBackend, requirements) {
				capabilityMismatchSeen = true
				h.logger.Info("[contribute-ws] skip: issue requirements do not fit declared client capabilities",
					"repo", repo.Full, "number", number,
					"required_container_runtime", requirements.ContainerRuntime,
					"required_os", requirements.OS,
					"required_arch", requirements.Arch,
					"required_backend", requirements.CLIBackend,
					"required_credential", requirements.CredentialType)
				return
			}
			// #3768: skip an issue that an open PR — from ANYONE, hive agent or
			// human contributor — already claims to fix. The activeIssues guard
			// above only covers tasks held by LIVE connections, and the
			// completion cooldown only starts when the relay reports a verified
			// task_complete; a contributor who opens a PR but whose completion
			// report is missed (relay scrape failure, disconnect, verification
			// downgrade) left the issue re-offerable after the short 4h no-PR
			// cooldown, so projectbluefin/dakota#353 accumulated one duplicate
			// PR per window. The claim ledger sees the open PR itself on the
			// next eval cycle, which closes that hole regardless of what the
			// relay managed to report.
			issueClaim, claimed := h.claimFromIssueMap(issue, time.Now())
			reporter, reporterHuman, reporterAssociation := reporterFieldsFromIssueMap(issue)
			closesOnNextRun, authorCommentedAt, waitForRunDecidedAt := closesOnNextRunFromIssueMap(issue)
			decision := h.evaluateContributorNeutralAdmission(admissionSweep, contributorAdmissionCandidate{
				repoFull:   repo.Full,
				repoName:   repo.Name,
				number:     number,
				ref:        ref,
				labels:     labels,
				dependsOn:  dependenciesFromIssueMap(issue),
				issueClaim: issueClaim,
				claimed:    claimed,
				createdAt:  issueCreatedAtFromMap(issue),
				// author_trusted rides on the enumerated envelope
				// (github.Issue.AuthorTrusted); absent reads as untrusted.
				authorTrusted: issueAuthorTrustedFromMap(issue),

				author:              reporter,
				authorIsHuman:       reporterHuman,
				authorAssociation:   reporterAssociation,
				closesOnNextRun:     closesOnNextRun,
				authorCommentedAt:   authorCommentedAt,
				waitForRunDecidedAt: waitForRunDecidedAt,
				directionAt:         directionAt,
			})
			// Active stacking (#22903): a candidate withheld only for its
			// open GitHub blocked-by edges stays in the pass for the stack
			// planners below, which offer it as a layer or drop it.
			stackBlocked := repoStacking && relayStackableRef(ref, forge, extEngine) &&
				onlyNativeBlockers(decision, dependenciesFromIssueMap(issue))
			// An unchanged refusal was already logged on an earlier pass,
			// but it still refuses the item on this one, so it is counted
			// (#23728): a relay told no_matching_work learns what held the
			// work back whether or not this pass logged it.
			if !decision.admitted && !stackBlocked && !h.admissionSkipChanged(itemKey, decision) {
				filtered[filterAdmission]++
				return
			}
			if !decision.admitted && !stackBlocked {
				switch decision.reason {
				case contributorAdmissionReasonOpenPRClaim:
					h.logger.Info("[contribute-ws] skip: issue already claimed by a PR",
						"repo", repo.Full, "number", number,
						"pr_url", decision.claim.PRURL, "pr_author", decision.claim.PRAuthor,
						"merged", decision.claim.MergedPR,
						"source", decision.claim.Source, "source_reporter", decision.claim.SourceReporter)
				case contributorAdmissionReasonMergedPRClaim:
					// The claiming PR merged: the issue waits to be closed,
					// it is not "claimed by a PR" that is still open.
					h.logger.Info("[contribute-ws] skip: merged PR claim, waiting for the issue to be closed",
						"repo", repo.Full, "number", number,
						"pr_url", decision.claim.PRURL, "pr_author", decision.claim.PRAuthor,
						"merged_at", decision.claim.MergedAt,
						"source", decision.claim.Source, "source_reporter", decision.claim.SourceReporter)
				case contributorAdmissionReasonOpenPRLinked:
					// #14799: the forge, not the ledger, says the fix is open.
					h.logger.Info("[contribute-ws] claim skipped: open PR already linked",
						"repo", repo.Full, "number", number,
						"pr", decision.openPR.PRNumber, "pr_url", decision.openPR.PRURL, "pr_author", decision.openPR.PRAuthor)
				case contributorAdmissionReasonIssueClaim:
					// #8380: someone claimed the issue on the issue itself; the
					// claim expires on its own, so the log names when.
					h.logger.Info("[contribute-ws] skip: issue claimed",
						"repo", repo.Full, "number", number,
						"claimed_by", decision.issueClaim.Identity,
						"claim_expires_at", decision.issueClaim.ExpiresAt.UTC().Format(time.RFC3339),
						"claim_source", decision.issueClaim.Source)
				case contributorAdmissionReasonOwnerGrace:
					// #18898: the owner (or the owner's dispatcher) claims first.
					h.logger.Info("[contribute-ws] skip: owner grace window",
						"repo", repo.Full, "number", number, "reason", decision.detail)
				case contributorAdmissionReasonCoveringPRStalled:
					// The covering PR is flagged abandoned: the issue stays
					// locked; the log names the PR a person has to settle.
					h.logger.Info("[contribute-ws] skip: covering PR stalled — owner decides whether to close it or take it over",
						"repo", repo.Full, "number", number,
						"pr_url", decision.coveringPRURL(), "detail", decision.detail)
				case contributorAdmissionReasonMergedClaimStale:
					// #8003: the fix landed days ago and the issue is still
					// open. Logged as the question it is, so the Operations
					// feed reads "close it" rather than "claimed by a PR".
					h.logger.Info("[contribute-ws] skip: merged claim is stale — issue needs a maintainer to close it",
						"repo", repo.Full, "number", number,
						"pr_url", decision.claim.PRURL, "pr_author", decision.claim.PRAuthor,
						"settled_at", decision.claim.SettledAt(),
						"source", decision.claim.Source, "source_reporter", decision.claim.SourceReporter)
				case contributorAdmissionReasonClosesOnNextRun:
					// #21670: the repository's workflow closes it after its
					// next passing run, once a fix merged or (#22381) a
					// maintainer decided to wait for that run.
					h.logger.Info("[contribute-ws] skip: its workflow closes the issue after the next run passes",
						"repo", repo.Full, "number", number,
						"pr_url", decision.claim.PRURL, "merged_at", decision.claim.MergedAt)
				case contributorAdmissionReasonIssueChurn:
					// #7995: not "somebody is on it" but "this issue has
					// already eaten several PRs and nobody can say what is
					// left". Logged with the counts so the reason is legible
					// without opening the Withheld panel.
					h.logger.Info("[contribute-ws] skip: issue churn needs maintainer triage",
						"repo", repo.Full, "number", number,
						"merged_prs", len(decision.churn.Merged),
						"closed_prs", len(decision.churn.ClosedUnmerged),
						"prs", strings.Join(decision.churn.PRNumbers(), ","))
				case contributorAdmissionReasonWorkflowBlocked:
					h.logger.Info("[contribute-ws] skip: issue is blocked by workflow state",
						"repo", repo.Full, "number", number, "label", decision.skippedLabel)
				case contributorAdmissionReasonLabelSkipped:
					h.logger.Info("[contribute-ws] skip: issue has contribute skip label",
						"repo", repo.Full, "number", number, "label", decision.skippedLabel)
				case contributorAdmissionReasonHeld:
					h.logger.Info("[contribute-ws] skip: issue is on hold",
						"repo", repo.Full, "number", number)
				case contributorAdmissionReasonAwaitingTriage:
					h.logger.Info("[contribute-ws] skip: untrusted reporter's issue awaits triage",
						"repo", repo.Full, "number", number)
				// #3845: a declared dependency is not satisfied (or cannot be
				// resolved), so this issue is not admissible work yet. Only THIS
				// candidate is withheld — the scan continues and unrelated ready
				// work is still offered.
				case contributorAdmissionReasonDependencyBlocked, contributorAdmissionReasonDependencyUnknown:
					h.logger.Info("[contribute-ws] skip: dependency not satisfied",
						"repo", repo.Full, "number", number,
						"reason", decision.convergence.Reason,
						"bead", decision.convergence.ObservedRecord,
						"generation", decision.convergence.ObservedGeneration,
						"blockers", strings.Join(decision.convergence.Blockers, ","))
				}
				filtered[filterAdmission]++
				return
			}
			if !stackBlocked {
				h.admissionSkipCleared(itemKey)
			}
			// Yank self-exclusion: an issue this SAME clanker was just yanked off is
			// briefly skipped for it (yankSelfExcludeSeconds), so the immediate post-yank
			// reassignment moves the clanker to genuinely different work instead of re-
			// grabbing the same item. Scoped to (this clanker, this issue): every OTHER
			// contributor may still be offered the issue immediately. Guarded by h.mu.
			if c.profile != nil {
				h.mu.Lock()
				selfExcluded := h.isYankSelfExcludedKeyLocked(c.profile.ContributorID, itemKey)
				h.mu.Unlock()
				if selfExcluded {
					filtered[filterCooldown]++
					return
				}
			}

			title, _ := issue["title"].(string)
			body, _ := issue["body"].(string)
			url, _ := issue["url"].(string)
			author, _ := issue["author"].(string)
			lane, _ := issue["lane"].(string)
			assignees := stringSliceFromAny(issue["assignees"])

			// #28829: an issue may declare the managed repository its fix
			// belongs to. Resolve it BEFORE the item can become a candidate:
			// a declaration this hive cannot honour (unmanaged repository,
			// wrong forge, or a target currently inside its mint-failure
			// cooldown) withholds the item from every pass — the worker that
			// would take it could prepare the fix but never deliver it, and
			// handing it to a second worker only repeats the dead end. The
			// pass collects the withholding so the note naming the missing
			// access is posted on the issue once, outside the selection lock.
			fixRepo, fixErr := resolveTaskFixRepo(h.fixRepoConfig(), body, repo.Full)
			if fixErr == nil && fixRepo != "" && h.repoUnmintable(fixRepo, time.Now()) {
				fixErr = fmt.Errorf("no task credential can currently be minted for repository %q", fixRepo)
			}
			if fixErr != nil {
				filtered[filterFixRepoUnavailable]++
				declared := fixRepositoryFromBody(body)
				if h.admissionSkipChanged(ref.Key(), contributorAdmissionDecision{reason: filterFixRepoUnavailable + ": " + fixErr.Error()}) {
					h.logger.Info("[contribute-ws] skip: issue's fix-repository declaration cannot be honoured",
						"repo", repo.Full, "number", number,
						"declared", declared, "reason", fixErr.Error())
				}
				pass.fixRepoWithheld = append(pass.fixRepoWithheld, fixRepoWithheld{
					repo: repo.Full, number: number, key: ref.Key(),
					declared: declared, reason: fixErr.Error(),
				})
				return
			}
			fixForge := ""
			if fixRepo != "" {
				fixForge = h.fixRepoConfig().ForgeKindForRepo(fixRepo)
			}
			// Review follow-up on #28829: every repository-level gate the
			// issue's own repository passed in the loop above must also hold
			// for the repository the credential is about to be scoped to.
			// A declaration moves the WORK, never the gates: an issue in an
			// enabled, in-scope, unpaused repository must not route a mint
			// into a repository the operator switched off, this relay never
			// acknowledged, or that is archived — and a Forgejo target needs
			// this relay's capability and tier exactly as an issue there
			// would. Filtered under the same key the repository loop uses,
			// counted per item, and never noted on the issue: these gates
			// speak for the hive's and this connection's state, not for the
			// declaration, and several of them (scope, capability, tier,
			// push hold) are per-connection while the note is global. All of
			// them run here, before any lease or mint, exactly as the
			// repo-scope contract documents.
			if fixRepo != "" {
				if reason := h.fixRepoAdmissionRefusal(fixRepo, cfg, disabledRepos, repoScope, scopeHost, declaredCaps, c.profile.TrustTier); reason != "" {
					filtered[reason]++
					return
				}
				// The per-contributor fork-push hold books the repository
				// the push goes to — for a fix-repository task that is the
				// fix repository, so the hold is checked against it, not
				// against the issue's.
				if hold, held, first := h.contributorRepoPushHoldSkip(contributorFlapIdentity(c), fixRepo, time.Now()); held {
					filtered[filterRepoPushHold]++
					pushHeldRepos = append(pushHeldRepos, hold)
					if first {
						h.logger.Info("[contribute-ws] skip: "+contributorRepoPushHoldReason,
							"username", decisionUsername(c), "repo", fixRepo, "items", 1,
							"hold_count", hold.Count, "held_until", hold.Until.UTC().Format(time.RFC3339))
					}
					return
				}
				// #28935 review: the dispatch check reads the fork of the
				// repository the credential is scoped to — this fix
				// repository, not the issue's — and caches the archived
				// answer under that key. The repository loop's skip above
				// consults only the issue's own repository, so without this
				// gate a rolled-back fix-repository task would be re-offered
				// and rolled back again until the retry cap. Counted under
				// the same filter key, and the fork is named in the idle
				// message through archivedForks exactly as the loop's skip
				// names the issue's own repository.
				if fork, archived := h.forkArchivedSkip(fixRepo, ownUsername, time.Now()); archived {
					filtered[filterForkArchived]++
					archivedForks[fixRepo] = fork
					return
				}
			}

			// A tracker/umbrella issue is coordination-only: its children carry
			// the work and are queued independently, so handing the parent to one
			// contributor is never right. The enumerator has flagged these all
			// along (github.Issue.IsTracker) and this queue simply never read it —
			// scheduler.go consumed the flag for a "[TRACKER]" prompt annotation
			// and nothing else.
			//
			// Live cost of the omission: kubestellar/hive#4188 ("coordination-only
			// umbrella. Do not assign #4188 as one Hive task", per its own body,
			// above a 13-item child task list) was offered to a contributor, which
			// spent the full 30-minute MAX_TASK_DURATION budget and booked a
			// failure on an issue that only final integration can close. The agent
			// behaved correctly throughout — it triaged the children and shipped
			// one — but no agent can "complete" a parent like this.
			//
			// Logged rather than skipped silently: an issue that is never offered
			// should not be a mystery to the operator watching the queue.
			//
			// hivecommons/hive#19078 widens the gate beyond the enumerator flag:
			// an umbrella by the hub.contribute_umbrella rules (label, body
			// marker, title prefix, task list, sub-issues) and an owner-only issue
			// are refused the same way. They stay actionable for the owner and the
			// hive; only this offer is withheld. A tracker goes through the
			// tracker rule below, which also holds a parent with open sub-issues.
			if reason, why := h.contributorExclusion(repo.Full, issue); reason != "" && reason != withheldReasonTracker {
				h.logger.Info("[contribute-ws] skipping umbrella/tracker or owner-only issue",
					"repo", repo.Full, "number", number, "title", title, "reason", reason, "rule", why)
				filtered[filterExcluded]++
				return
			}
			// A parent held only for its open sub-issues stays a candidate
			// for now: if its children bundle into a work package below, the
			// root is offered as that package (#22408); otherwise it is
			// skipped there exactly as here.
			trackerHold := h.trackerHoldFor(repo.Full, number, issue)
			if trackerHold.held && trackerHold.openSubIssues == 0 {
				h.logger.Info("[contribute-ws] skipping tracker/umbrella issue",
					"repo", repo.Full, "number", number, "title", title, "open_sub_issues", trackerHold.openSubIssues)
				filtered[filterExcluded]++
				return
			}
			if _, _, held := h.partialRemainderHold(repo.Full, number, issue); held {
				filtered[filterExcluded]++
				return
			}
			if requestedRole != "" && !h.issueMatchesAgentRole(requestedRole, repo.Full, issue) {
				filtered[filterRoleMismatch]++
				return
			}

			// Apply the title / author / label contribute filters: hive-wide
			// first, then any full-repo override.
			if h.server.deps != nil && h.server.deps.Config != nil {
				hub := h.server.deps.Config.HubView()
				if !hub.EvaluateContributeFiltersFor(repo.Full, title, author, labels, issueAuthorTrustedFromMap(issue)).Admitted() {
					filtered[filterConfigFilter]++
					return
				}
				// #2357: optionally skip issues already assigned to someone else.
				// An issue assigned to the contributor themselves (or unassigned)
				// stays eligible; only issues assigned solely to OTHER users are
				// skipped when the toggle is on.
				if hub.ContributeSkipAssignedToOthers &&
					((forge == config.ForgeForgejo && len(assignees) > 0) ||
						(forge != config.ForgeForgejo && assignedToOthers(assignees, c.profile.GitHubUsername))) {
					filtered[filterAssignedToOthers]++
					return
				}
			}

			// #2390: instead of assigning the first eligible issue inline, collect
			// it as a candidate. The own-work partition below reorders the whole
			// eligible set before we pick and assign one. The sibling filters
			// (#2357 skip-assigned, contribute allow/deny) have already run above,
			// so every appended candidate is genuinely assignable.
			candidates = append(candidates, candidate{
				repoFull: repo.Full,
				forge:    forge,
				host:     host,
				forgeURL: forgeURL,
				number:   number,
				ref:      ref,
				title:    title,
				body:     body,
				targetBranch: h.wrongBaseTargetBranchKey(
					itemKey, issueUpdatedAtFromMap(issue)),
				unparkDecision: stringFromAny(issue["unpark_decision"]),
				url:            url,
				stage:          stage,
				// The issue's own labels travel with the candidate so the chosen
				// task_assign can populate the Labels envelope field (kubestellar/
				// hive#2393 item 8). They're already computed for filtering above.
				labels:    labels,
				lane:      lane,
				issue:     issue,
				issueRank: actionableIssueRankFromMap(issue),
				// "Own work" is the only #2390 signal available today: the
				// candidate was authored by the connected contributor. When the
				// username is unknown (empty), nothing is own → we keep today's
				// ordering untouched.
				isOwn:         forge != config.ForgeForgejo && ownUsername != "" && strings.EqualFold(author, ownUsername),
				interestMatch: interestMatchesLabels(labels),
				requirements:  requirements,
				// #2435: carry any lingering failure history so the ordering below
				// can deprioritise a recently-failed issue within its bucket.
				recentFailures:     h.recentFailureCountKey(itemKey),
				extEngine:          extEngine,
				extMode:            extMode,
				extCapability:      extCapability,
				extWorkflowVersion: extWorkflowVersion,
				family: ghpkg.Issue{
					Repo: repo.Full, Number: number, Title: title, Body: body,
					Labels: labels, DependsOn: dependenciesFromIssueMap(issue),
					UnparkDecision: stringFromAny(issue["unpark_decision"]),
				},
				openSubIssues: trackerHold.openSubIssues,
				stackBlocked:  stackBlocked,
				stackDecision: decision,
				fixRepo:       fixRepo,
				fixForge:      fixForge,
			})
		})
	}

	// Contributor bundle claims (hivecommons/hive#22408): group the admissible
	// candidates with the same dispatch-time rule the hive's implementing
	// lanes use (scheduler.BundleWorkPackages), so a clanker that claims a
	// decomposed root receives the root plus its same-file children as one
	// work package instead of the root alone. A bundled child is reachable
	// only through its package; a root held for open sub-issues that anchors
	// no package is skipped as the tracker rule always skipped it. A root
	// with children in two file groups anchors its first package; the other
	// group's children come back as singles once the root is held. External
	// execution items take no part: they have their own dispatch contract.
	{
		familyInput := make([]ghpkg.Issue, 0, len(candidates))
		for _, cand := range candidates {
			// A candidate kept only for the stack planners (#22903) is
			// not ready work, so it never joins a bundle.
			if cand.extEngine == "" && cand.ref.IsGitHubIssue() && !cand.stackBlocked {
				familyInput = append(familyInput, cand.family)
			}
		}
		_, bundles := scheduler.BundleWorkPackages(familyInput)
		byRoot := make(map[string]*scheduler.WorkBundle, len(bundles))
		consumed := make(map[string]bool)
		for i := range bundles {
			rootKey := worksource.Ref{Repo: bundles[i].Root.Repo, Number: bundles[i].Root.Number}.Key()
			if _, taken := byRoot[rootKey]; taken {
				continue
			}
			byRoot[rootKey] = &bundles[i]
			for _, key := range bundles[i].ChildKeys() {
				consumed[key] = true
			}
		}
		kept := candidates[:0]
		for _, cand := range candidates {
			key := cand.ref.Key()
			if consumed[key] {
				continue
			}
			if b := byRoot[key]; b != nil {
				cand.bundle = b
				h.logger.Debug("[contribute-ws] work bundle: decomposed root offered with its bundled children",
					"repo", cand.repoFull, "number", cand.number,
					"children", strings.Join(b.ChildKeys(), ","), "reason", b.Reason)
			} else if cand.openSubIssues > 0 {
				h.logger.Info("[contribute-ws] skipping tracker/umbrella issue",
					"repo", cand.repoFull, "number", cand.number, "title", cand.title, "open_sub_issues", cand.openSubIssues)
				filtered[filterExcluded]++
				continue
			}
			kept = append(kept, cand)
		}
		candidates = kept
	}

	// Active stacking (#22903): run the scheduler's planners over the pass.
	// Skipped entirely, native-stack probe included, when no scanned
	// repository builds stacks.
	if stackingSeen {
		var stackCands []scheduler.RelayStackCandidate
		for _, cand := range candidates {
			if cand.bundle != nil || !relayStackableRef(cand.ref, cand.forge, cand.extEngine) {
				continue
			}
			stackCands = append(stackCands, scheduler.RelayStackCandidate{Issue: cand.family, Blocked: cand.stackBlocked})
		}
		planned := scheduler.PlanRelayStacks(stackCands, h.relayStackView(status.Repos, stackInFlight))
		kept := candidates[:0]
		for _, cand := range candidates {
			key := scheduler.IssueKey(cand.family)
			// Logged at INFO like every other hold (#23728), once per item
			// and reason: the planners run on every ready, so the dedupe is
			// what keeps the line from repeating each pass.
			stackLogKey := cand.ref.Key() + "\x00" + filterStackHold
			if reason, held := planned.Held[key]; held {
				if h.admissionSkipChanged(stackLogKey, contributorAdmissionDecision{reason: reason}) {
					h.logger.Info("[contribute-ws] skip: held by active stacking",
						"repo", cand.repoFull, "number", cand.number, "reason", reason)
				}
				filtered[filterStackHold]++
				continue
			}
			h.admissionSkipCleared(stackLogKey)
			plan, ok := planned.Plans[key]
			if cand.stackBlocked && (!ok || cand.bundle != nil) {
				// Not stackable: held for its blockers exactly as before.
				if h.admissionSkipChanged(cand.ref.Key(), cand.stackDecision) {
					h.logger.Info("[contribute-ws] skip: dependency not satisfied",
						"repo", cand.repoFull, "number", cand.number,
						"reason", cand.stackDecision.convergence.Reason,
						"blockers", strings.Join(cand.stackDecision.convergence.Blockers, ","))
				}
				filtered[filterAdmission]++
				continue
			}
			if ok && !relayStackBaseSafe(plan) {
				// A head branch the prompt cannot name safely: fail closed.
				h.logger.Warn("[contribute-ws] active stacking: prerequisite head is not a plain branch name; not stacked",
					"repo", cand.repoFull, "number", cand.number, "prereq", plan.Prereq)
				if cand.stackBlocked {
					filtered[filterAdmission]++
					continue
				}
				ok = false
			}
			if ok {
				p := plan
				cand.stack = &p
				h.logger.Info("[contribute-ws] active stacking: offered as a stack layer",
					"repo", cand.repoFull, "number", cand.number, "prereq", p.Prereq,
					"base", p.BaseRef, "layer", p.Layer, "family", p.Family, "fixes_main", p.FixesMain)
			}
			kept = append(kept, cand)
		}
		candidates = kept
	}

	if len(candidates) == 0 {
		// #2546: the hub is running and unsuspended but nothing is admissible right
		// now (everything is in cooldown, filtered out, disabled, or already held).
		// Previously a bare nil — indistinguishable on the wire from "suspended" or
		// "hub not ready". Send an explicit no_matching_work negative-ack.
		if capabilityMismatchSeen {
			return h.taskUnavailable(taskUnavailableCapabilityMismatch)
		}
		if unmintableRepoSeen {
			// #14003: retain the recorded failure on later ready requests,
			// not only in the selection call that discovered it. The 2026-12-20
			// role-work incident's own shape: the
			// filtered counts ride along, so the relay's "N listed items were
			// not offered to you" summary accounts for every item — the
			// unmintable repository's issues AND the claimed / tracker drops
			// of the same pass. Measured live, this bare answer is what made
			// an eligible item in a second repo invisible.
			msg := h.taskUnavailable(taskUnavailableRepoUnmintable)
			msg.Filtered = filtered
			return msg
		}
		if repoScope.restricts() {
			msg := h.taskUnavailable(taskUnavailableNoSelectedWork)
			for _, reason := range []string{filterUnsupportedForge, filterMissingForgejoCredential, filterForgejoCapabilityRequired, filterForgejoTierIneligible, filterForgejoExternalUnsupported, filterCIPressure, filterRepoOutOfScope} {
				if count := filtered[reason]; count > 0 {
					if msg.Filtered == nil {
						msg.Filtered = make(map[string]int)
					}
					msg.Filtered[reason] = count
				}
			}
			return msg
		}
		// A contributor held out of every repository that had work is answered
		// no_matching_work like any other relay with nothing to take, so an
		// existing relay backs off as it does today and RoleCoverage stops
		// counting it after coverageNoWorkWindow. The message says why.
		if issuesSeen == 0 && len(pushHeldRepos) == 0 && len(archivedForks) == 0 {
			return h.taskUnavailable(taskUnavailableQueueEmpty)
		}
		msg := h.taskUnavailable(taskUnavailableNoMatchingWork)
		msg.Message = contributorRepoPushHoldIdleMessage(pushHeldRepos)
		if forks := forkArchivedIdleMessage(archivedForks); forks != "" {
			if msg.Message != "" {
				msg.Message += " "
			}
			msg.Message += forks
		}
		if msg.Message == "" && filtered[filterCIPressure] > 0 {
			msg.Message = ciPressureRelayIdleMessage
		}
		if msg.Message == "" && filtered[filterLiveGate] > 0 {
			msg.Message = liveGateRefusalMessage(liveGateFirst, filtered[filterLiveGate])
		}
		if msg.Message == "" && filtered[filterFixRepoUnavailable] > 0 {
			msg.Message = fixRepoUnavailableMessage(filtered[filterFixRepoUnavailable])
		}
		msg.Filtered = filtered
		return msg
	}

	// Operator priority override (#queue-reorder): the ordered list of issue keys
	// the operator dragged to the front of the ready-work queue on the Operations
	// tab. It takes precedence over the default ordering below so a prioritised
	// issue is OFFERED FIRST. It never bypasses admission: every entry in
	// `candidates` already passed the SAME cooldown / failure / disabled-repo /
	// filter / in-flight exclusions above, so a pinned-but-no-longer-actionable key
	// simply never became a candidate (stale keys are skipped). Rank sentinel: a
	// candidate NOT in the override ranks at len(override), so all pinned candidates
	// sort ahead of all unpinned ones while their own relative order is the operator's.
	var queueOrderIdx map[string]int
	if h.server.deps != nil && h.server.deps.Config != nil {
		queueOrderIdx = queueOrderIndex(h.server.deps.Config.HubView().ContributeQueueOrder)
	}
	orderRank := func(c candidate) int {
		if len(queueOrderIdx) == 0 {
			return 0 // no override → every candidate ties, key is a no-op
		}
		if r, ok := queueOrderIdx[fmt.Sprintf("%s#%d", c.repoFull, c.number)]; ok {
			return r
		}
		return len(queueOrderIdx)
	}

	// Order the admissible set with a STABLE sort so the pick is deterministic
	// (easy to reason about and to test — no randomness):
	//   0. operator priority override first (#queue-reorder) — pinned issues in the
	//      operator's dragged order; a no-op when no override is set;
	//   1. an end-user customer's issue next: it outranks own-work, interests
	//      and everything below, because the person it came from has no other
	//      route into the project. The operator override still wins, and a
	//      hold, an in-flight claim or any admission refusal still withholds
	//      the issue above this ordering;
	//   2. own-work first (#2390, preserved unchanged);
	//   3. label interests (#2637);
	//   4. then fewer recent failures first (#2435 remedy 3 backstop): an issue
	//      whose short failure cooldown has just elapsed but which still carries
	//      failure history is deprioritised behind never-failed peers, so a
	//      flaky issue can no longer monopolise the head of the queue even if the
	//      ledger is imperfect;
	//   5. otherwise the established per-repo / creation scan order is kept.
	// When the contributor has no own work AND nothing has failed AND no override is
	// set, this is a no-op and behaviour is identical to the previous first-eligible pick.
	ownFirst := make([]candidate, len(candidates))
	copy(ownFirst, candidates)
	integrationKeys := make([]string, 0, len(candidates))
	for _, c := range candidates {
		integrationKeys = append(integrationKeys, c.ref.Key())
	}
	integrationRanks := h.server.integrationAgingRanks(integrationKeys)
	// Priority issues first, right after the operator's pin
	// (hivecommons/hive#26453): the lanes' order (arrangeLanePriority),
	// read from the hive's one classifier. When ordinary_after priority
	// issues in a row were handed out for this role, ordinaryDue turns the
	// two classes round for this ask so ordinary issues are not starved.
	// With hub.priority_items off priorityIssue stays empty and ordinaryDue
	// false: every candidate is in one class and the order is unchanged.
	relayPrio, ordinaryDue := h.relayPriorityState(requestedRole)
	priorityIssue := make(map[string]bool, len(candidates))
	if relayPrio.Active() {
		for _, cand := range candidates {
			if h.server.rotationPriorityItem(relayPrio, cand.repoFull, cand.number, cand.labels, cand.issueRank.EndUser) {
				priorityIssue[cand.ref.Key()] = true
			}
		}
	}
	sort.SliceStable(ownFirst, func(i, j int) bool {
		if ri, rj := orderRank(ownFirst[i]), orderRank(ownFirst[j]); ri != rj {
			return ri < rj // operator-pinned (lower rank) sorts ahead
		}
		if ci, cj := relayPriorityClass(priorityIssue[ownFirst[i].ref.Key()], ordinaryDue), relayPriorityClass(priorityIssue[ownFirst[j].ref.Key()], ordinaryDue); ci != cj {
			return ci < cj // priority issues ahead, or ordinary ones when one is due
		}
		// The repository's ONE issue order: end-user first, then priority tier
		// and label, then oldest first. The lane endpoint sorts by the same key
		// (unclaimed_order.go), so a relay and a lane worker see one order.
		if ownFirst[i].issueRank.Less(ownFirst[j].issueRank) {
			return true
		}
		if ownFirst[j].issueRank.Less(ownFirst[i].issueRank) {
			return false
		}
		if ownFirst[i].isOwn != ownFirst[j].isOwn {
			return ownFirst[i].isOwn // own work sorts ahead of non-own
		}
		if ownFirst[i].interestMatch != ownFirst[j].interestMatch {
			return ownFirst[i].interestMatch // label-affinity matches ahead of non-matches (#2637)
		}
		if ownFirst[i].recentFailures != ownFirst[j].recentFailures {
			return ownFirst[i].recentFailures < ownFirst[j].recentFailures // fewer failures first
		}
		if len(integrationRanks) > 0 {
			return integrationRanks[ownFirst[i].ref.Key()] < integrationRanks[ownFirst[j].ref.Key()]
		}
		return false // equal keys → SliceStable preserves original scan order
	})

	// Live gate (the hold-on-assign incident): the candidates above were
	// judged on the cached status snapshot, which a maintainer's `hold` or a
	// removed triage label can be ahead of. Read the chosen issue from the
	// forge now — BEFORE the lease, the claim and the token mint — and move
	// on to the next candidate when it refuses. A failed read refuses too:
	// an unknown verdict is never permission to assign. Nothing has been
	// committed yet, so a refusal needs no rollback. The reads run under
	// selectMu so no other selection can reserve the item between the read
	// and the claim; assignGatePassBudget bounds them.
	gateCtx, gateCancel := context.WithTimeout(context.Background(), assignGatePassBudget)
	defer gateCancel()
	chosenIdx := -1
	// chosenDraft is the ended hive task's draft that covers the chosen
	// issue, when there is one (hivecommons/hive#26549).
	var chosenDraft *unfinishedDraft
	noGitHubClient := false
	// The hive's one priority-items classifier, for the round-robin: a
	// priority item is never kept for another contributor's turn.
	var turnPriority *ghpkg.PriorityItemClassifier
	if rot, _ := h.rotationOn(c); rot != nil {
		turnPriority = h.server.priorityClassifier()
	}
	for i, cand := range ownFirst {
		if i >= maxAssignGateCandidates {
			break
		}
		// WHO gets the next item (hivecommons/hive#26265). The order above
		// decided which item is next; an item that is another contributor's
		// turn is left for that contributor, before any forge read.
		// An issue this contributor already holds is its work in progress,
		// not new work: it is not rotated. The hold filter has already
		// withheld every lease, live task and ledger claim, this
		// contributor's own included (#29086, #29114), so a hold reaches
		// this question only when one was recorded in between.
		if !h.issueHeldByAnyone(cand.ref.Key(), time.Now()) {
			if turn := h.rotationIssueVerdictFor(c, cand.repoFull, cand.ref, cand.issue,
				h.server.rotationPriorityItem(turnPriority, cand.repoFull, cand.number, cand.labels, cand.issueRank.EndUser), time.Now()); turn.Withheld {
				filtered[turn.Reason]++
				continue
			}
		}
		blockedFor := assignGateBlockedTTL
		reason, err := h.assignGateRefusal(gateCtx, cand.repoFull, cand.number, cand.ref)
		if err == nil && reason == "" {
			// An ended hive task's draft is unfinished work, not fresh work
			// (hivecommons/hive#26549): tell the worker to finish it, or
			// do not hand the issue out. Nothing is committed yet, so a
			// refusal needs no rollback.
			draft, draftVerdict, draftErr := h.unfinishedDraftFor(gateCtx, cand.repoFull, cand.number, cand.forge, ownUsername, time.Now())
			if draftErr == nil && draftVerdict == unfinishedDraftCannotPush {
				// This relay only: other relays are still offered the issue.
				h.bookReclaimCooldown(identityOf(c), cand.ref.Key())
				filtered[filterReclaimCooldown]++
				h.logger.Info("[contribute-ws] skip: the issue's unfinished draft is on a branch this relay cannot push to",
					"repo", cand.repoFull, "number", cand.number, "pr", draft.Number)
				continue
			}
			if draftErr == nil && draftVerdict != unfinishedDraftFresh && draftVerdict != unfinishedDraftHeld && draftVerdict != unfinishedDraftTakeover {
				chosenIdx = i
				chosenDraft = draft
				break
			}
			switch {
			case draftErr != nil:
				err = draftErr
			case draftVerdict == unfinishedDraftHeld:
				reason = unfinishedDraftHeldReason(*draft)
			case draftVerdict == unfinishedDraftTakeover:
				reason = unfinishedDraftTakeoverReason(*draft)
			default:
				reason = unfinishedDraftFreshReason(*draft)
				if !draft.QuietAt.IsZero() {
					// Not refused any longer than the draft is too fresh.
					blockedFor = min(blockedFor, max(time.Until(draft.QuietAt), 0))
				}
			}
		}
		if errors.Is(err, ghpkg.ErrNoGitHubClient) {
			noGitHubClient = true
			h.logger.Warn("[contribute-ws] skip: live issue check unavailable because this hive has no GitHub client; not assigning on an unknown verdict",
				"repo", cand.repoFull, "number", cand.number, "error", err)
			continue
		}
		filtered[filterLiveGate]++
		// Nobody can be handed it now, so no preferred model left it untaken.
		h.rotationUnkeep(cand.ref.Key())
		if err != nil {
			gateReason := "live issue read failed: " + truncateFailureReason(err.Error())
			h.markAssignBlocked(cand.ref.Key(), time.Now(), assignGateErrorTTL, gateReason)
			if liveGateFirst == "" {
				liveGateFirst = gateReason
			}
			h.logger.Warn("[contribute-ws] skip: live issue check failed; not assigning on an unknown verdict",
				"repo", cand.repoFull, "number", cand.number, "error", err)
			continue
		}
		h.markAssignBlocked(cand.ref.Key(), time.Now(), blockedFor, reason)
		if liveGateFirst == "" {
			liveGateFirst = reason
		}
		h.logger.Info("[contribute-ws] skip: issue refused by the live check before assignment",
			"repo", cand.repoFull, "number", cand.number, "reason", reason)
	}
	if chosenIdx < 0 {
		if noGitHubClient {
			org, installURL := h.appOrgAndInstallURL()
			msg := h.taskUnavailable(taskUnavailableAppNotInstalled)
			msg.Message = appNotInstalledMessage(org, installURL)
			return msg
		}
		msg := h.taskUnavailable(taskUnavailableNoMatchingWork)
		msg.Filtered = filtered
		msg.Message = liveGateRefusalMessage(liveGateFirst, filtered[filterLiveGate])
		if msg.Message == "" && filtered[filterFixRepoUnavailable] > 0 {
			msg.Message = fixRepoUnavailableMessage(filtered[filterFixRepoUnavailable])
		}
		return msg
	}
	chosen := ownFirst[chosenIdx]
	if chosen.isOwn {
		h.logger.Info("[contribute-ws] prioritizing contributor's own work (#2390)",
			"username", ownUsername, "repo", chosen.repoFull, "number", chosen.number)
	}

	// The task id carries the item's own identity segment so two zero-numbered
	// external items cannot mint the same id within one second
	// (kubestellar/hive#4245). GitHub-backed work keeps its historical
	// "ct-<repo>-<number>-<unix>" shape byte for byte.
	taskID := fmt.Sprintf("ct-%s-%s-%d", chosen.repoFull, taskIDSegment(chosen.ref), time.Now().Unix())

	// #2568: mint a fresh assignment generation for this task. It is stamped on the
	// connection, shipped in task_assign below, and echoed back by the relay so a
	// later stale-worker completion carrying an older generation is fenced out.
	gen := h.nextTaskGen()
	assignedAt := time.Now()

	// Commit the CLAIM under selectMu (#7775): currentTask is what the
	// activeIssues scan above reads, so from here on no other selection can pick
	// this item. The prompt and the scoped token are filled in below, after the
	// unlock, once the GitHub round-trips that produce them have returned; if
	// either the mint or the send then fails, rollbackAssignment undoes exactly
	// this claim.
	assignment := &WSTaskAssign{
		TaskID:       taskID,
		Kind:         "issue",
		Stage:        chosen.stage,
		Role:         requestedRole,
		Repo:         chosen.repoFull,
		FixRepo:      chosen.fixRepo,
		FixForge:     chosen.fixForge,
		Number:       chosen.number,
		Title:        chosen.title,
		Labels:       chosen.labels,
		Key:          chosen.ref.Key(),
		SourceType:   chosen.ref.SourceType,
		ExternalID:   chosen.ref.ExternalID,
		URL:          chosen.url,
		Forge:        chosen.forge,
		Host:         chosen.host,
		ForgeURL:     chosen.forgeURL,
		Complexity:   taskComplexityFromLabels(chosen.labels),
		IssueQuality: ghpkg.GradeIssueSpecification(chosen.body),
		Requirements: func() *ContributorTaskRequirements {
			if chosen.requirements.IsZero() {
				return nil
			}
			req := chosen.requirements
			return &req
		}(),
	}
	var bundleKeys []string
	var bundleNumbers []int
	if chosen.bundle != nil {
		bundleKeys = chosen.bundle.ChildKeys()
		for _, child := range chosen.bundle.Children {
			bundleNumbers = append(bundleNumbers, child.Number)
		}
		assignment.BundleKeys = bundleKeys
	}
	if chosenDraft != nil {
		assignment.FinishPR = chosenDraft.Number
	}
	// One issue, one worker (#26157): the lane's claim endpoint decides under
	// the same lock, so a lane claim and this assignment of one issue at the
	// same instant cannot both be granted. A lane worker that claimed the
	// issue since the candidate scan wins, and the scan runs again.
	draftFixers := h.draftFixStores(time.Now())
	unlockIssue, laneHolder := h.lockIssueForRelay(chosen.repoFull, chosen.number)
	if laneHolder == nil {
		// The draft that covers the issue, on a branch of the repository or
		// of a fork, may have gone out as rework since the live check.
		if claim, ok := h.neverMergePRClaim(chosen.repoFull, chosen.number); ok {
			if fixer, held := h.draftFixHolder(draftFixers, chosen.repoFull, claim.PRNumber); held {
				laneHolder = &fixer
			}
		}
	}
	if laneHolder != nil {
		unlockIssue()
		return h.issueLaneHeldAtCommit(c, pass, chosen.repoFull, chosen.number, chosen.ref.Key(), *laneHolder)
	}
	c.mu.Lock()
	c.currentTask = assignment
	c.currentTaskGen = gen
	h.noteConsoleTask(c, assignment.TaskID, gen)
	// #2568: start the hub-owned lease clock. task_progress renews it; cleanupLoop
	// auto-releases the task if it is not renewed within wsTaskTimeout.
	c.lastLeaseRenew = assignedAt
	// Duration anchor for the run log — lastLeaseRenew moves on every
	// progress report, so it cannot serve as the start time. Also the stamp
	// rollbackAssignment hands back to unrecordAssignment.
	c.taskAssignedAt = assignedAt
	c.clearResumeAnchorLocked()
	c.taskIssuedAt = assignedAt
	c.currentLabels = chosen.labels
	c.clearIdleReasonLocked()
	// The prompt and the credential are not known yet — see below. A stale
	// pendingToken from a previous task must not survive into this claim.
	c.currentPrompt = ""
	c.pendingToken = ""
	c.credentialDelivered = false
	c.tokenMintedAt = time.Time{}
	c.mu.Unlock()
	unlockIssue()
	// The hand-out is committed: the contributor moves to the back of the
	// rotation. A claim that does not ship is undone when the ready is
	// answered (rotationRelaySettle).
	h.rotationRelayGrant(c, rotationIssueItem(chosen.repoFull, chosen.ref.Key(),
		h.server.rotationPriorityItem(turnPriority, chosen.repoFull, chosen.number, chosen.labels, chosen.issueRank.EndUser)),
		h.issueHeldByAnyone(chosen.ref.Key(), assignedAt), assignedAt)

	// C4: record the SERVER-AUTHORITATIVE lease for this assignment so a later
	// reconnect can be validated against what the hub actually issued — the exact
	// {task, repo, generation, tier} bound here — instead of reconstructing ownership
	// from client-supplied task_progress fields. Revoked on every release path.
	// #5681: record the item's canonical key too, so the double-assignment guard can
	// recognise the lease after a restart — including for external work, whose
	// identity is Key rather than repo#number (#4245).
	// #8287: a grant whose lease did not reach disk is refused, not handed out.
	// The claim is rolled back in full — the item is offerable again at once, no
	// slot or lease records a task that never shipped — and the contributor gets
	// an explicit lease_persist_failed instead of a task_assign the hub would
	// have no record of after its next restart. No task-MCP lease token is
	// minted for it either: that mint sits downstream of the task_assign.
	if err := h.recordLeaseForKeyStage(identityOf(c), taskID, chosen.repoFull, chosen.number,
		chosen.ref.Key(), c.profile.TrustTier, chosen.stage, gen, assignedAt, chosen.forge); err != nil {
		h.rollbackAssignment(c, taskID)
		h.logger.Warn("[contribute-ws] refusing task: lease could not be persisted — "+
			"the grant would not survive a hub restart; check the lease registry directory",
			"username", identityOf(c), "task", taskID, "repo", chosen.repoFull,
			"number", chosen.number, "reason", taskUnavailableLeasePersistFailed, "error", err)
		h.recordDecision(decisionUsername(c), decisionRefused, taskID, chosen.repoFull, chosen.number,
			"reason="+taskUnavailableLeasePersistFailed+": "+err.Error())
		return h.taskUnavailable(taskUnavailableLeasePersistFailed)
	}
	// #22408: the one lease on the root covers the bundled children too.
	if err := h.attachLeaseBundle(identityOf(c), taskID, bundleKeys); err != nil {
		h.rollbackAssignment(c, taskID)
		h.logger.Warn("[contribute-ws] refusing task: bundle lease could not be persisted",
			"username", identityOf(c), "task", taskID, "repo", chosen.repoFull,
			"number", chosen.number, "reason", taskUnavailableLeasePersistFailed, "error", err)
		h.recordDecision(decisionUsername(c), decisionRefused, taskID, chosen.repoFull, chosen.number,
			"reason="+taskUnavailableLeasePersistFailed+": "+err.Error())
		return h.taskUnavailable(taskUnavailableLeasePersistFailed)
	}
	h.setLeaseFinishPR(identityOf(c), taskID, assignment.FinishPR)
	// #28829: the lease carries the fix-repository target so a resume after
	// a reconnect or restart re-mints the credential for the repository the
	// fix belongs to, not the issue's.
	h.setLeaseFixTarget(identityOf(c), taskID, chosen.fixRepo, chosen.fixForge)
	if chosen.bundle != nil {
		h.logger.Info("[contribute-ws] bundle claim: root assigned with its work package",
			"username", identityOf(c), "task", taskID, "repo", chosen.repoFull,
			"root", chosen.number, "children", strings.Join(bundleKeys, ","))
	}

	// #2566: record this assignment against the identity's rolling hourly/daily
	// windows so the next selectTask enforces tier_limits.max_per_hour /
	// max_per_day. Recorded here, under the lock, so the next selection's count
	// is exact; a refused pass (which returns early above) never consumes a slot,
	// and a claim that fails to ship hands its slot back through
	// rollbackAssignment (#7775). Uses the same key as the concurrency gate
	// (tierMeterKey), so a Clanker-run agent's assignment is not stamped.
	h.recordAssignment(tierMeterKey(c), assignedAt)

	// The ledger claim is the record every other taker reads: a hive agent's
	// claim gate (issueClaimCommit) and its kick filter see the ledger, never
	// this hub's relay leases. A lease without its claim therefore leaves the
	// issue free for an agent to claim — on hivecommons/hive#22749 the
	// claim's admission read failed during a GitHub rate-limit window, the
	// assignment went ahead on the lease alone, the scanner claimed the same
	// issue eight minutes later, and both opened PRs in ten repos. An
	// assignment whose claim was not recorded (admission errored or refused,
	// or another holder got there first) is rolled back: an unknown verdict
	// is never permission to assign. Forgejo additionally needs a ledger with
	// its live admission check, which protects against human claims and
	// linked PRs, so a durable lease is not sufficient there without it.
	ledger := h.claimsLedger()
	if chosen.forge == config.ForgeForgejo && (ledger == nil || !ledger.AdmissionCheckInstalled() || chosen.number <= 0) {
		h.rollbackAssignmentClaim(c, taskID, false)
		msg := h.taskUnavailable(taskUnavailableNoMatchingWork)
		msg.Filtered = map[string]int{filterAdmission: 1}
		return msg
	}
	if ledger != nil && chosen.number > 0 {
		result, err := h.claimIssueForContributor(c, chosen.repoFull, chosen.number)
		if err != nil || !result.Outcome.Changed() {
			h.rollbackAssignmentClaim(c, taskID, result.Outcome.Changed())
			if result.Outcome.Changed() {
				ledger.ReleaseByHolderID(identityOf(c), "claim admission failed", chosen.ref.Key())
			}
			// hivecommons/hive#23019: a person's claim outlasts this pass, so
			// without a cooldown the next poll picks the same issue, is refused
			// again, and repeats every minute. Keep the pair apart for the
			// reclaim window; other contributors are judged on their own.
			if _, human := claims.ParseHumanClaimReason(result.Reason); human && err == nil {
				h.bookReclaimCooldown(identityOf(c), chosen.ref.Key())
				// #23609: record the person's claim so the Ready-work
				// queue and every later ready treat the issue as held.
				h.recordRefusedHumanClaim(chosen.repoFull, chosen.number, result.Reason)
			}
			// hivecommons/hive#23609: a refusal (not an error) says this one
			// issue is held; the rest of the ready work is not. Scan again
			// without it, so the same ready hands out the next candidate
			// instead of no_matching_work.
			if err == nil && len(pass.refusedAtCommit) < maxRefusedAtCommitRetries {
				if pass.refusedAtCommit == nil {
					pass.refusedAtCommit = map[string]string{}
				}
				reason := result.Reason
				if reason == "" {
					reason = string(result.Outcome)
				}
				pass.refusedAtCommit[chosen.ref.Key()] = reason
				h.rotationRelayUngrant(c)
				pass.retry = true
				return nil
			}
			msg := h.taskUnavailable(taskUnavailableNoMatchingWork)
			msg.Filtered = map[string]int{filterAdmission: 1}
			return msg
		}
		c.mu.Lock()
		live := c.currentTask != nil && c.currentTask.TaskID == taskID
		c.mu.Unlock()
		if !live {
			ledger.ReleaseByHolderID(identityOf(c), "assignment released during claim admission", chosen.ref.Key())
			return nil
		}
	}

	// The hand-out is committed: count it for the ordinary-item guard
	// (hivecommons/hive#26453). Still under selectMu, so the next
	// selection reads the new count.
	h.noteRelayHandOut(requestedRole, priorityIssue[chosen.ref.Key()])

	// The claim is committed and visible to every other selection; nothing below
	// touches the shared selection state, so the fleet-wide lock is released
	// BEFORE the GitHub round-trips (#7775).
	unlock()

	var contribLabels []string
	if chosen.forge == config.ForgeGitHub {
		contribLabels = []string{"contributor/" + c.profile.GitHubUsername}
	}

	if chosen.extEngine != "" {
		hints := h.taskPromptRepoHints(chosen.repoFull)
		hints.UnparkDecision = chosen.unparkDecision
		hints.RemainderAsk = h.partialRemainderAsk(chosen.repoFull, chosen.number, chosen.labels)
		prompt := buildTaskPromptForContributorWithIssue(chosen.ref, chosen.title, chosen.body,
			chosen.targetBranch, chosen.labels, false, h.writingGuideSection(), hints)
		if chosen.stage != "" {
			prompt += runStageWorktreePrompt(chosen.repoFull, chosen.ref.Key(), chosen.stage, gen)
		}
		task := ExternalExecutionTask{
			Engine:           chosen.extEngine,
			Mode:             chosen.extMode,
			Capability:       chosen.extCapability,
			WorkflowVersion:  chosen.extWorkflowVersion,
			ContractRevision: externalWorkflowContractRevision,
			Identity:         identityOf(c),
			Tier:             c.profile.TrustTier,
			TaskID:           taskID,
			TaskGen:          gen,
			WorkKey:          chosen.ref.Key(),
			Repo:             chosen.repoFull,
			Number:           chosen.number,
			Stage:            chosen.stage,
			Title:            chosen.title,
			Summary:          prompt,
			SourceType:       chosen.ref.SourceType,
			ExternalID:       chosen.ref.ExternalID,
			URL:              chosen.url,
		}
		task.InputRevision = externalInputRevision(task)
		c.mu.Lock()
		if c.currentTask == nil || c.currentTask.TaskID != taskID {
			c.mu.Unlock()
			h.logger.Info("[contribute-ws] external claim released before dispatch; not sending assignment ack",
				"username", ownUsername, "task", taskID)
			return nil
		}
		c.currentPrompt = prompt
		c.pendingToken = ""
		c.credentialDelivered = false
		c.tokenMintedAt = time.Time{}
		pending := task
		c.pendingExternalTask = &pending
		c.mu.Unlock()
		if chosen.forge == config.ForgeGitHub {
			h.recordAgentClaim(context.Background(), c, taskID, chosen.repoFull, chosen.number, time.Now())
		}
		return &WSMessage{
			Type:           "task_assign_external",
			Seq:            h.nextSeq(),
			TaskID:         taskID,
			TaskGen:        gen,
			Stage:          chosen.stage,
			Kind:           "issue",
			Repo:           chosen.repoFull,
			Number:         chosen.number,
			Title:          chosen.title,
			URL:            chosen.url,
			TaskKey:        chosen.ref.Key(),
			SourceType:     chosen.ref.SourceType,
			ExternalID:     chosen.ref.ExternalID,
			ExternalEngine: chosen.extEngine,
			Prompt:         prompt,
			Labels:         chosen.labels,
			ContribLabels:  contribLabels,
		}
	}

	// Mint through the shared path so task_assign and the heartbeat token-refresh
	// advertise tokens minted the same way (#2393 item 2). tokenMintedAt below
	// arms the refresh ticker for the token we hand out here. C4: the token is
	// scoped to the chosen issue's REPOSITORY, not the whole installation.
	// #28829: when the fix belongs in a different managed repository, the
	// credential is scoped to THAT repository — the one the worker must be
	// able to push to — still a single repository and still at this tier.
	credentialRepo, credentialForge := chosen.repoFull, chosen.forge
	if chosen.fixRepo != "" {
		credentialRepo, credentialForge = chosen.fixRepo, chosen.fixForge
	}
	ghToken, err := h.mintTaskToken(credentialForge, c.profile.TrustTier, credentialRepo, c.profile.GitHubUsername)
	if err != nil {
		// #7775: the claim was committed before the mint; hand it back in full so
		// the item is offerable again at once and no slot, lease or cooldown
		// records a task that never shipped.
		h.rollbackAssignment(c, taskID)

		// #14002: installation_id 0 means the App is not installed on this
		// hive's org at all. Without this check GitHub's 404 for installation 0
		// is read below as a repo-scope failure and the contributor is told to
		// fix the repo list. Nothing in this pass can be minted, so do not
		// exclude the repo or scan again; name the real cause instead.
		if errors.Is(err, ghpkg.ErrAppNotInstalled) {
			org, installURL := h.appOrgAndInstallURL()
			h.logger.Warn("[contribute-ws] GitHub App is not installed on this hive's org — "+
				"no scoped token can be minted; install the App on the org or set github.installation_id",
				"org", org, "install_url", installURL, "error", err)
			msg := h.taskUnavailable(taskUnavailableAppNotInstalled)
			msg.Message = appNotInstalledMessage(org, installURL)
			return msg
		}

		// #7869: since C4 the token is scoped to the CANDIDATE'S repository, so a
		// 422/404 from GitHub means that repo — renamed, deleted, or removed from
		// the installation — cannot be minted for, and nothing else in the pass
		// need be affected. Exclude the repo for a cooldown and select again
		// (bounded), rather than letting one stale repo-list entry wedge the hive
		// behind an opaque token_mint_failed for every contributor.
		// A Forgejo credential that failed its identity or scope check is an
		// operator fix on that repository's integration, like a GitHub repo
		// the App cannot mint for: exclude the repo for the same cooldown so
		// every ready does not repeat the check against Forgejo.
		if errors.Is(err, errForgejoCredentialRefused) {
			h.markRepoUnmintable(credentialRepo, time.Now())
			h.logger.Warn("[contribute-ws] Forgejo contributor credential failed its identity or scope check — "+
				"excluding the repo from selection; fix its contributor integration",
				"repo", credentialRepo, "cooldown", mintFailureRepoCooldown.String(), "error", err)
			*skippedUnmintable++
			if *skippedUnmintable <= maxUnmintableRepoRetries {
				return nil // selectTask scans again without this repo
			}
			return h.taskUnavailable(taskUnavailableRepoUnmintable)
		}
		if ghpkg.IsRepoScopeMintError(err) {
			h.markRepoUnmintable(credentialRepo, time.Now())
			h.logger.Warn("[contribute-ws] GitHub App cannot mint a token scoped to this repo — "+
				"excluding it from selection; check the project repo list for a renamed or removed repository",
				"repo", credentialRepo, "cooldown", mintFailureRepoCooldown.String(), "error", err)
			*skippedUnmintable++
			if *skippedUnmintable <= maxUnmintableRepoRetries {
				return nil // selectTask scans again without this repo
			}
			return h.taskUnavailable(taskUnavailableRepoUnmintable)
		}

		// #2436 finding 1: a mint failure previously returned nil, stranding the
		// contributor with no message (the log even said "skipping task" while
		// abandoning the whole selection). Send an explicit token_mint_failed
		// negative-ack so the failure is diagnosable instead of an indefinite
		// hang. Any other mint error is keyed on the tier or the App, not the
		// candidate, so every candidate in this pass would fail identically; do not
		// fall through. Preserve the existing Warn log.
		h.logger.Warn("[contribute-ws] failed to mint scoped token — task unavailable",
			"tier", c.profile.TrustTier, "repo", credentialRepo, "error", err)
		return h.taskUnavailable(taskUnavailableTokenMintFailed)
	}

	// #2539: build the prompt through the shared, credential-free buildTaskPrompt
	// so the exact text shipped in task_assign below can also be PREVIEWED
	// read-only in the ops tab. The prompt is a pure function of task metadata —
	// the minted github_token is attached to the WSMessage separately (never inside
	// the prompt), so previewing the prompt can never leak the token. buildTaskPrompt
	// itself carries the #2545 workspace-clone instruction (real checkout into
	// $HIVE_WORKSPACE_DIR rather than a fork-only --clone=false).
	// #28829: push access is resolved against the repository the work
	// happens in — the fix repository when the task carries one.
	canPush := credentialForge != config.ForgeForgejo && h.contributorCanPush(credentialRepo, ownUsername)
	// hivecommons/hive#28935: a contributor who cannot push to the repository
	// pushes to their fork; when that fork is archived every push is refused
	// and the finished fix cannot be delivered. Hand nothing out against it:
	// roll the hand-out back and scan again, which now skips the repository
	// for this account and offers the next candidate. The fork checked is the
	// fork of the same repository the push target resolves to (#28829): the
	// fix repository when the task carries one, else the issue's repository.
	if !canPush && credentialForge != config.ForgeForgejo {
		if fork, archived := h.contributorForkArchived(context.Background(), credentialRepo, ownUsername); archived {
			h.rollbackAssignment(c, taskID)
			// The selection lock was released before this forge read, and
			// rotationRelayUngrant's contract is to be called with it held.
			h.selectMu.Lock()
			h.rotationRelayUngrant(c)
			h.selectMu.Unlock()
			h.logger.Warn("[contribute-ws] contributor's fork is archived — not offering its repository to them",
				"username", ownUsername, "repo", credentialRepo, "fork", fork, "issue", chosen.number)
			h.recordDecision(decisionUsername(c), decisionRefused, taskID, chosen.repoFull, chosen.number,
				"the fork "+fork+" is archived, so a push to it would be refused; to fix it, "+forkArchivedFix(false))
			pass.skippedForkArchived++
			pass.archivedForkItems++
			if pass.archivedForks == nil {
				pass.archivedForks = map[string]string{}
			}
			pass.archivedForks[credentialRepo] = fork
			if pass.skippedForkArchived <= maxForkArchivedRetries {
				pass.retry = true
				return nil
			}
			msg := h.taskUnavailable(taskUnavailableNoMatchingWork)
			msg.Message = forkArchivedIdleMessage(pass.archivedForks)
			msg.Filtered = map[string]int{filterForkArchived: pass.archivedForkItems}
			return msg
		}
	}
	// #8124: the guide is THIS hive's project.writing_guide, resolved here
	// rather than inside the builder — the builder stays a pure function of task
	// metadata, and the assigning hub is the only party that should decide how
	// PRs in its repos read. A relay subscribed to two hives therefore gets each
	// hive's guide on that hive's tasks. Unset renders nothing.
	guide := h.writingGuideSection()
	hints := h.taskPromptRepoHints(credentialRepo)
	hints.UnparkDecision = chosen.unparkDecision
	hints.RemainderAsk = h.partialRemainderAsk(chosen.repoFull, chosen.number, chosen.labels)
	// #28829: a fix-repository task works in the repository its fix belongs
	// to; the prompt's checkout, base and PR instructions name it.
	hints.FixRepo = chosen.fixRepo
	prompt := buildTaskPromptForContributorWithIssue(chosen.ref, chosen.title, chosen.body,
		chosen.targetBranch, chosen.labels, canPush, guide, hints)
	var releasedDrafts []int
	if chosenDraft != nil {
		prompt += unfinishedDraftPromptSection(chosen.repoFull, *chosenDraft)
	} else if rel, released := h.claimsLedger().IdleDraftRelease(chosen.repoFull, chosen.number); released {
		prompt += releasedDraftPromptSection(chosen.repoFull, chosen.number, rel)
		releasedDrafts = rel.Drafts
	}
	if chosen.bundle != nil {
		prompt += bundleTaskPromptSection(chosen.repoFull, chosen.number, *chosen.bundle)
	}
	if chosen.stack != nil {
		prompt += relayStackPromptSection(*chosen.stack)
	}
	prompt += h.workNotePromptSection(c, chosen.ref.Key(), time.Now())
	if requestedRole != "" {
		task := ghpkg.Issue{Repo: chosen.repoFull, Number: chosen.number, Title: chosen.title, Body: chosen.body, Labels: chosen.labels, UnparkDecision: chosen.unparkDecision}
		prompt = wrapRoleTaskPrompt(prompt, requestedRole, h.roleKickPrompt(requestedRole, task))
	}
	if chosen.stage != "" {
		prompt += runStageWorktreePrompt(chosen.repoFull, chosen.ref.Key(), chosen.stage, gen)
	}
	// #4105: tell the agent up front — from the hub's own handshake-recorded
	// invocation values — the exact attribution trailer its PR body must end
	// with, so the footer is intentionally produced rather than appended only
	// by the post-merge reconciliation safety net (#4088, unchanged).
	prompt += attributionPromptInstruction(promptInvocationMeta(c))

	// Decorate the claim. If it is no longer on the connection — the socket
	// dropped during the GitHub round-trips and releaseOnDisconnect released it —
	// there is nobody to send to: return nil, which handleReady treats as
	// "nothing to send", rather than a task_assign for a released item.
	c.mu.Lock()
	if c.currentTask == nil || c.currentTask.TaskID != taskID {
		c.mu.Unlock()
		h.logger.Info("[contribute-ws] claim released while its credential was being minted; not sending task_assign",
			"username", ownUsername, "task", taskID)
		return nil
	}

	// Store the prompt (never the token) so FleetSnapshot can preview it (#2539).
	c.currentPrompt = prompt
	// #2537: hold the minted scoped token as PENDING rather than shipping it in the
	// task_assign below. It is delivered only AFTER the acceptance decision — see
	// the ready-handler (auto-accept default) and the task_accepted handler
	// (explicit-accept mode) — via deliverTaskCredential. A fresh assignment resets
	// the delivered flag so the new task's credential is (re)delivered post-accept.
	// tokenMintedAt is set here so the #2393 refresh cycle is armed for the token we
	// hand out; deliverTaskCredential re-stamps it on actual delivery to anchor the
	// 50-minute refresh on when the relay truly received the credential.
	c.pendingToken = ghToken
	c.credentialDelivered = false
	c.tokenMintedAt = time.Now()
	c.mu.Unlock()

	turnEnvelopeID := h.persistTurnEnvelopeForAssignment(c, assignment, gen, prompt, chosen.labels)
	mcp := h.mintTaskMCPForAssignment(identityOf(c), assignment, assignedAt.Add(taskMCPLeaseTokenMaxTTL), c.profile.GitHubUsername)

	// #8380: assert the issue claim for this lease — on the issue itself when
	// the tier may write comments, on the lease alone otherwise. Runs after the
	// assignment is confirmed still live and off the selection lock, like the
	// mint; a failed post never refuses the task.
	if chosen.forge == config.ForgeGitHub {
		h.recordAgentClaim(context.Background(), c, taskID, chosen.repoFull, chosen.number, time.Now())
	}

	// #28829 review: the forge identity fields below (Forge, Host, ForgeURL,
	// ForgeLogin) describe the repository the relay runs the session against
	// — the one its token cache, clone route and PR route engage — so they
	// are resolved from the repository the credential is scoped to: the fix
	// repository when the issue declares one, the issue's own otherwise.
	// resolveTaskFixRepo refuses a target on a different forge than the
	// issue's, so this never changes the forge KIND, only which host and
	// forge login the relay engages (a Forgejo fix target may live on
	// another instance than the issue's repository).
	frameRepo, frameForge, frameHost, frameForgeURL := chosen.repoFull, chosen.forge, chosen.host, chosen.forgeURL
	if chosen.fixRepo != "" {
		if f, hst, fu, eligible := contributorRepoIdentity(h.fixRepoConfig(), chosen.fixRepo); eligible {
			frameRepo, frameForge, frameHost, frameForgeURL = chosen.fixRepo, f, hst, fu
		}
	}
	return &WSMessage{
		Type:       "task_assign",
		Seq:        h.nextSeq(),
		TaskID:     taskID,
		TaskGen:    gen,
		Stage:      chosen.stage,
		Kind:       "issue",
		Role:       requestedRole,
		Repo:       chosen.repoFull,
		Number:     chosen.number,
		Title:      chosen.title,
		URL:        chosen.url,
		Forge:      frameForge,
		FixRepo:    chosen.fixRepo,
		FixForge:   chosen.fixForge,
		Host:       frameHost,
		ForgeURL:   frameForgeURL,
		ForgeLogin: forgejoContributorLogin(h, frameForge, frameRepo, ownUsername),
		// #23930: a contributor without push access works from a fork whose
		// base branch the relay brings up to date before the agent starts.
		BaseBranch: taskBaseBranchForIssue(chosen.title, chosen.body, chosen.targetBranch, credentialRepo, upstreamBranch(), chosen.labels),
		PushToFork: credentialForge == config.ForgeGitHub && !canPush,
		// Source-aware identity (kubestellar/hive#4245). Additive: a GitHub
		// assignment carries exactly the fields it always did, and these tell a
		// relay working a Linear or Jira item what the item actually IS instead
		// of leaving it to infer one from `number: 0`.
		TaskKey:      chosen.ref.Key(),
		SourceType:   chosen.ref.SourceType,
		ExternalID:   chosen.ref.ExternalID,
		BundleIssues: bundleNumbers,
		Requirements: func() *ContributorTaskRequirements {
			if chosen.requirements.IsZero() {
				return nil
			}
			req := chosen.requirements
			return &req
		}(),
		Complexity: taskComplexityFromLabels(chosen.labels),
		MCP:        mcp,
		// #2537: NO github_token / token_expires_at here. The scoped credential is
		// split out of task_assign and delivered only after acceptance (see
		// pendingToken / deliverTaskCredential). task_assign now carries exactly the
		// metadata needed to DECIDE — repo/number/title/url/labels/prompt — plus the
		// #2568 TaskGen lease token, and no credential, so nothing an agent could act
		// on is authenticated until the task's source has been accepted under the
		// operator/contributor policy.
		Prompt:               prompt,
		ReleasedDrafts:       releasedDrafts,
		PlainTextAgentFooter: h.plainTextAgentFooter(),
		// The chosen issue's own labels — the Labels envelope field was declared
		// but never populated, so a client reading it got nothing (kubestellar/
		// hive#2393 item 8). Carried on the candidate from the scan above.
		Labels:         chosen.labels,
		ContribLabels:  contribLabels,
		TurnEnvelopeID: turnEnvelopeID,
	}
}

// ----------------------------------------------------------------------------
// Fix-repository routing (hivecommons/hive#28829). This block folds what
// used to be a separate contribute_fix_repo.go into contribute_select.go so
// the package root does not grow another file (#28368's shape admission
// test ratchets the root file count).
//
// Some managed repositories have issues turned off, so findings about them
// are filed in the hive's own repository. A worker that takes such an issue
// used to receive a credential for the repository the ISSUE is in, not for
// the repository the FIX belongs to: it could do the work but not deliver
// it, and neither could the next worker (#28788 — two sessions in a row
// stopped at the same 403).
//
// The contract this block implements, per the accepted direction on #28829:
// an issue may NAME the managed repository its fix belongs to with an
// issue-body declaration, and the worker that takes it gets its session and
// credential for that repository — never for one the hive does not manage.
// Text in an issue alone is never enough to widen a credential: the declared
// repository must already be one of the hive's managed repositories
// (project.repos, Config.IsManagedRepo), on a forge the hive can start a
// task session for, and it must pass every repository-level gate the issue's
// own repository passes. When no session can be started for the target, the
// hive says so on the issue at once and does not hand the issue to a second
// worker: the item is filtered out of every selection pass while the
// declaration stands, so no worker repeats the dead end.

// fixRepoDeclarationKeyPattern matches the KEY of an issue-body declaration
// of the repository a fix belongs to, in the same line-anchored shape as
// the release-line declaration (targetBranchDeclarationPattern):
//
//	Fix repository: hivecommons/vexa
//	fix-repo: hivecommons/vexa
//	**Fix repo:** `hivecommons/vexa`
//	Fix: hivecommons/vexa
//	- Fix repository: hivecommons/vexa
//	… prose. Fix repository: hivecommons/vexa (issues are off there).
//
// A declaration key starts a line (optionally behind a list marker) or
// follows a sentence boundary. The capture group records whether the key
// spelled the routing word out ("fix repository", "fix repo", "fix-repo")
// or used the bare short form ("Fix:"): a value that is not an owner/repo
// slug is only refused as a malformed declaration behind the EXPLICIT key —
// behind the short key it is ordinary prose ("Fix: owner/repo#141", "Fix:
// cmd/foo/bar.go"), which must not withhold a legitimate issue (review on
// hivecommons/hive#28829: the short key is collision-prone, so it fails
// safe). The VALUE is read by fixRepositoryFromBody as the first non-space
// token after the colon, with backticks and trailing sentence punctuation
// stripped. Prose that merely mentions a repository
// ("the fix repository for this is undecided") has no colon-anchored
// `fix …:` key, and a bare single name is not a routing directive: only an
// "owner/repo" slug is.
var fixRepoDeclarationKeyPattern = regexp.MustCompile("(?im)(?:^[ \t]*(?:[-*+][ \t]+)?|[.;)][ \t]+)(?:\\*\\*)?fix(?:[ \t-](repository|repo))?(?:\\*\\*)?:(?:\\*\\*)?[ \t]*")

// fixRepoSlugPattern is the VALUE a declaration accepts: an "owner/repo"
// slug, each side made of letters, digits, underscores, hyphens and dots.
var fixRepoSlugPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]+)*/[A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]+)*$`)

// fixRepositoryFromBody extracts the issue's explicit fix-repository
// declaration (see fixRepoDeclarationKeyPattern): the declared value when
// the body carries one, "" when it does not. A value that contains a slash
// but is not a well-formed slug — a pasted URL, a path with extra slashes
// or stray characters — is returned as-is behind the EXPLICIT key ("fix
// repository:", "fix repo:", "fix-repo:"), so resolveTaskFixRepo can refuse
// it instead of silently treating the issue as ordinary. Behind the bare
// short key ("Fix:") a non-slug value is ordinary prose — a cross-reference
// like "Fix: owner/repo#141" or a path like "Fix: cmd/foo/bar.go" — and
// yields "" (review on hivecommons/hive#28829: the short key collides with
// ordinary sentence shape, so it fails safe instead of withholding a
// legitimate issue); a value with no slash is a bare name, which is not a
// routing directive either way. A declaration that yields no value does not
// shadow a later one: every key in the body is read in order and the first
// VALUE-YIELDING declaration wins, so an early prose line behind the short
// key cannot silence an explicit "Fix repository:" declaration further down
// and leave the issue silently working in its own repository (review on
// hivecommons/hive#28886).
func fixRepositoryFromBody(body string) string {
	for _, groups := range fixRepoDeclarationKeyPattern.FindAllStringSubmatchIndex(body, -1) {
		explicitKey := groups[2] >= 0
		rest := body[groups[1]:]
		if i := strings.IndexByte(rest, '\n'); i >= 0 {
			rest = rest[:i]
		}
		token := strings.TrimSpace(rest)
		if i := strings.IndexAny(token, " \t"); i >= 0 {
			token = token[:i]
		}
		token = strings.Trim(token, "`")
		token = strings.TrimRight(token, ".,;)")
		if token == "" || !strings.Contains(token, "/") {
			continue
		}
		if !explicitKey && !fixRepoSlugPattern.MatchString(token) {
			continue
		}
		return token
	}
	return ""
}

// resolveTaskFixRepo resolves the managed repository a task's fix belongs
// to from the issue body: "" for an ordinary task (no declaration, or one
// naming the repository the issue is already in), and an error when the
// declaration cannot be honoured — the value is not an owner/repo slug, the
// repository is not one the hive manages, or it sits on a forge the hive
// cannot start a task session for. The error is what the selection filter
// and the issue note report; it never widens a credential
// (hivecommons/hive#28829).
func resolveTaskFixRepo(cfg *config.Config, body, issueRepo string) (string, error) {
	declared := fixRepositoryFromBody(body)
	if declared == "" {
		return "", nil
	}
	// A value with a slash that is not a well-formed slug is a malformed
	// declaration, not prose: the body clearly means to route the fix
	// somewhere, so refuse it loudly (withheld, noted on the issue) rather
	// than silently working in the issue's repository.
	if !fixRepoSlugPattern.MatchString(declared) {
		return "", fmt.Errorf("fix repository %q is not an owner/repo slug", declared)
	}
	if cfg == nil {
		return "", fmt.Errorf("fix repository %q cannot be verified without the hive configuration", declared)
	}
	// The managed-set check is the whole security posture of this feature: a
	// repository an issue's text alone names is not a repository this hive
	// will mint for. NormalizeOwnerPromptRepo refuses a malformed slug and
	// anything outside project.repos, and returns the canonical spelling.
	canonical, err := cfg.NormalizeOwnerPromptRepo(declared)
	if err != nil {
		return "", err
	}
	if issueRepo != "" && strings.EqualFold(canonical, strings.TrimSpace(issueRepo)) {
		// The fix belongs where the issue already is: an ordinary task.
		return "", nil
	}
	// The relay branches on the assignment's forge identity — token cache,
	// clone and PR routes — for the repository the WORK happens in, so a
	// target on a different forge than the issue would reach the worker as
	// a task of the issue's forge holding a credential for the other: the
	// same undeliverable dead end this feature exists to remove, in a shape
	// the relay cannot be taught cheaply. Refused here, at the declaration,
	// before any worker is handed the item (hivecommons/hive#28886 review:
	// gate the feature to the modes that work).
	if issueRepo != "" && !strings.EqualFold(cfg.ForgeKindForRepo(canonical), cfg.ForgeKindForRepo(issueRepo)) {
		return "", fmt.Errorf("fix repository %q is on forge %q while the issue is in %s on forge %q; a fix may only route to a repository on the issue's own forge",
			canonical, cfg.ForgeKindForRepo(canonical), issueRepo, cfg.ForgeKindForRepo(issueRepo))
	}
	// The routing decision must not depend on one forge's credential type:
	// resolve the target's forge from the config, exactly as mintTaskToken
	// will, and refuse here — before any worker is handed the item — when
	// the hive has no task-credential path for it. GitHub and Forgejo have
	// one; anything else cannot be started as a session today.
	kind := cfg.ForgeKindForRepo(canonical)
	if kind == config.ForgeForgejo {
		// A Forgejo target needs a contributor audience for that repository;
		// without one no credential can be minted for it, whatever the
		// integration's other settings allow.
		if err := forgejoTaskRepoEligible(cfg, canonical); err != nil {
			return "", err
		}
	} else if kind != config.ForgeGitHub {
		return "", fmt.Errorf("fix repository %q is on forge %q, for which this hive cannot start a task session", canonical, kind)
	}
	return canonical, nil
}

// repoInAcknowledgedScope reports whether repo falls inside a connection's
// acknowledged repository scope (#12805). It is the one scope computation
// both the repository loop in selectTaskPass and fixRepoAdmissionRefusal
// gate with — the fix-repository refusal must answer exactly what the loop
// would answer for an issue in that repository, so the two share this
// helper instead of a copy that can drift (review on hivecommons/hive#28886).
func repoInAcknowledgedScope(cfg *config.Config, repo string, repoScope *contributorRepoScope, scopeHost string) bool {
	forge, host, _, eligible := contributorRepoIdentity(cfg, repo)
	onGitHub := cfg == nil || cfg.RepoOnGitHub(repo)
	inScope := false
	if eligible {
		inScope = repoScope.allows(repoScopeID(forge, host, repo))
	} else {
		inScope = repoScope.allows(repoScopeID(repoScopeDefaultForge, scopeHost, repo))
	}
	if !eligible && !inScope && !onGitHub {
		kind := cfg.ForgeKindForRepo(repo)
		if u, err := url.Parse(cfg.ForgeURLForRepo(repo)); err == nil && u.Host != "" {
			inScope = repoScope.allows(repoScopeID(kind, u.Host, repo))
			if !inScope && kind == config.ForgeForgejo {
				inScope = repoScope.allows(repoScopeID(config.ForgeGitea, u.Host, repo))
			}
		}
	}
	return inScope
}

// fixRepoAdmissionRefusal mirrors selectTaskPass's repository-level gates
// onto the repository a fix-repository task's credential is scoped to
// (#28829 review follow-up): the gates the issue's own repository passed in
// the repository loop must hold for the fix repository too, or the item is
// filtered under the same key the loop would have used. "" when the target
// is admissible for this connection. The repo-unmintable cooldown is
// checked earlier, at the declaration, because it drives the issue note;
// the per-contributor push hold is checked by the caller, because its
// refusal message carries the booked hold.
func (h *ContributeWSHub) fixRepoAdmissionRefusal(fixRepo string, cfg *config.Config, disabledRepos []string, repoScope *contributorRepoScope, scopeHost string, declaredCaps *ContributorCapabilities, tier string) string {
	if fixRepo == "" {
		return ""
	}
	// hub.disabled_repos / operator pause, asked of the target exactly as of
	// the issue's repository.
	name := fixRepo[strings.LastIndex(fixRepo, "/")+1:]
	if repoSwitchedOff(cfg, fixRepo, name, disabledRepos) {
		return filterDisabledRepo
	}
	// The relay's acknowledged repository scope: its documented contract is
	// "skips every repo outside it here, before any lease or mint", and the
	// mint here is for the FIX repository. The same helper the repository
	// loop gates with, so the two can never drift (the gate-parity contract
	// this refusal exists to uphold).
	forge, _, _, eligible := contributorRepoIdentity(cfg, fixRepo)
	if !repoInAcknowledgedScope(cfg, fixRepo, repoScope, scopeHost) {
		return filterRepoOutOfScope
	}
	if !eligible {
		return contributorRepoRefusal(cfg, fixRepo)
	}
	// A Forgejo target needs this relay's declared capability and tier
	// exactly as an issue in that repository would.
	if forge == config.ForgeForgejo {
		if declaredCaps == nil || !declaredCaps.DeclaresCapability("forgejo_contributor_v1") {
			return filterForgejoCapabilityRequired
		}
		if tier != "contributor" && tier != "trusted" && tier != "merger" {
			return filterForgejoTierIneligible
		}
	}
	// #22936: CI busy or worse in enforce mode pauses new issue tasks in the
	// repository the work happens in.
	if h.ciPressureRelayPaused(fixRepo) {
		return filterCIPressure
	}
	// hivecommons/hive#24291: an archived repository is read-only; no
	// contributor can open a PR there.
	if h.repoArchived(fixRepo) {
		return filterArchivedRepo
	}
	return ""
}

// fixRepoUnavailableMessage is the no_matching_work text when issues were
// withheld over an unhonourable fix-repository declaration: it names the
// missing access for the relay, which cannot see the notes posted on the
// issues themselves.
func fixRepoUnavailableMessage(count int) string {
	return fmt.Sprintf("%d issue(s) name a fix repository this hive cannot start a task session for; each carries a comment on the issue naming the missing access (fix_repo_unavailable)", count)
}

// fixRepoConfig is the config resolveTaskFixRepo is answered from,
// nil-safe for hubs constructed in tests without a full dependency graph.
func (h *ContributeWSHub) fixRepoConfig() *config.Config {
	if h == nil || h.server == nil || h.server.deps == nil {
		return nil
	}
	return h.server.deps.Config
}

// fixRepoWithheld is one issue a selection pass withheld because its
// fix-repository declaration cannot be honoured. It travels out of the
// selection pass (which holds selectMu) to the note delivery below, so the
// GitHub round-trip never runs under the lock.
type fixRepoWithheld struct {
	repo     string
	number   int
	key      string
	declared string
	reason   string
}

// fixRepoWithheldComment is the note posted on the issue once, naming the
// missing access. It says why no worker is offered the issue and what makes
// it offerable again, so a person reading the issue knows the work is not
// being silently dropped (hivecommons/hive#28829: "the hive says so before
// a worker starts, and does not hand the issue to a second worker").
//
// The declared value and the reason both originate in issue-body text, and
// the note is posted under the hive's identity: neither may carry markdown
// into it (review on hivecommons/hive#28886). Both are run through
// fixRepoNoteText (backticks neutralised) and the value is %q-quoted, so an
// interior backtick in a declared slug cannot break out of the quoting into
// a live mention or arbitrary formatting.
func fixRepoWithheldComment(w fixRepoWithheld) string {
	var b strings.Builder
	b.WriteString("<!-- hive:fix-repo-withheld -->\n")
	b.WriteString(fmt.Sprintf("hive: this issue declares its fix belongs in %q, but this hive cannot start a task session for that repository:\n\n> ", fixRepoNoteText(w.declared)))
	b.WriteString(fixRepoNoteText(w.reason))
	b.WriteString("\n\nNo worker is offered this issue while that stands — a worker would take it, prepare the fix, and be unable to deliver it. ")
	b.WriteString("Add the repository to this hive's managed repositories (project.repos) and make sure the hive's credential covers it, or drop the declaration, and the issue is offered again.")
	return b.String()
}

// fixRepoNoteText makes a withholding reason safe to interpolate into the
// issue note: reasons embed the issue-body's declared value verbatim
// (ErrNotManagedRepo wraps it with %s), so a backtick in it must not open a
// markdown code span inside the note's blockquote.
func fixRepoNoteText(reason string) string {
	return strings.ReplaceAll(strings.ReplaceAll(reason, "`", "'"), "\r", " ")
}

// fixRepoPromptNote is the sentence the assignment prompt carries when the
// fix belongs in a different repository than the issue: it tells the worker
// where the work happens and that the credential it holds is scoped to that
// repository alone. issueRef is the issue's own reference ("owner/repo#N");
// the PR-body example must name it in full, because a bare repository slug
// is not a reference any forge resolves, so it would link nothing (review
// on #28886).
func fixRepoPromptNote(issueRepo, fixRepo, issueRef string) string {
	example := ""
	if strings.Contains(issueRef, "#") {
		example = fmt.Sprintf(" (for example 'Fixes %s')", issueRef)
	}
	return fmt.Sprintf(
		" This issue is filed in %s, but its fix belongs in %s: do ALL work in %s — "+
			"clone that repository (not the issue's), read ITS AGENTS.md and CONTRIBUTING, "+
			"branch, implement, and open the pull request THERE. The task credential you "+
			"receive is scoped to %s and cannot write to any other repository. "+
			"A pull request in %s cannot close an issue in %s, so reference the issue "+
			"from the PR body%s and leave closing it to the maintainers.",
		issueRepo, fixRepo, fixRepo, fixRepo, fixRepo, issueRepo, example)
}

// fixRepoSkipChanged reports whether the one-shot note for this item should
// be acted on: true the first time an item is withheld, never again for the
// same item. The dedupe is keyed on the ITEM alone, not on the reason: a
// reason string embeds the issue-body's declared value, so keying on it
// would let editing the issue body re-arm the note without bound
// (review on hivecommons/hive#28886 — the map is a bound on how often the
// hive comments on one issue, and the bound holds only if the item key is
// the whole key). At the cap one entry is evicted rather than the map
// wiped, so a busy hive does not re-arm every previously noted item at
// once — and the eviction runs only after the membership check below, so
// the entry evicted is never the item being asked about (evicting first
// let the cap itself re-arm the one-shot note, review on
// hivecommons/hive#28886); the map is only advanced by a successful
// delivery below.
func (h *ContributeWSHub) fixRepoSkipChanged(itemKey string) bool {
	h.fixRepoNotedMu.Lock()
	defer h.fixRepoNotedMu.Unlock()
	if h.fixRepoNoted == nil {
		h.fixRepoNoted = make(map[string]struct{})
	}
	if _, noted := h.fixRepoNoted[itemKey]; noted {
		return false
	}
	if len(h.fixRepoNoted) >= admissionSkipLogLimit {
		for key := range h.fixRepoNoted {
			delete(h.fixRepoNoted, key)
			break
		}
	}
	h.fixRepoNoted[itemKey] = struct{}{}
	return true
}

// deliverFixRepoWithheldNotes posts the one-shot note on every issue the
// pass withheld for an unhonourable fix-repository declaration. Called from
// selectTaskInTurn AFTER the selection pass returned, so the comment post
// (a forge round-trip) never runs under selectMu; a failed post is logged
// and retried on the next pass that withholds the item, because the dedupe
// map is only advanced by a successful delivery.
func (h *ContributeWSHub) deliverFixRepoWithheldNotes(pass *selectPassState) {
	if h == nil || pass == nil {
		return
	}
	for _, w := range pass.fixRepoWithheld {
		commenter := h.claimCommenterFor()
		if commenter == nil || w.number <= 0 {
			// No forge seam to post through. The dedupe map is NOT advanced,
			// so a client wired later still delivers the note.
			h.logger.Debug("[contribute-ws] fix-repository declaration cannot be honoured; no issue note without a forge client",
				"repo", w.repo, "number", w.number, "declared", w.declared, "reason", w.reason)
			continue
		}
		if !h.fixRepoSkipChanged(w.key) {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), claimCommentTimeout)
		// The note answers the issue's own fix-repository declaration, which
		// asked for this routing; it says why the hive cannot honour it, on
		// the item that asked.
		err := commenter.CreateIssueComment(ctx, w.repo, w.number, fixRepoWithheldComment(w)) // writeback:solicited the issue's own fix-repository declaration asked for this routing
		cancel()
		if err != nil {
			// Roll the dedupe back so the next pass retries the note: the
			// issue must not sit silent because one post failed.
			h.fixRepoNotedMu.Lock()
			delete(h.fixRepoNoted, w.key)
			h.fixRepoNotedMu.Unlock()
			h.logger.Warn("[contribute-ws] fix-repository withholding note could not be posted; will retry on the next pass",
				"repo", w.repo, "number", w.number, "declared", w.declared, "error", err)
			continue
		}
		h.logger.Info("[contribute-ws] fix-repository declaration cannot be honoured; issue withheld and noted",
			"repo", w.repo, "number", w.number, "declared", w.declared, "reason", w.reason)
	}
}

// setLeaseFixTarget records on the lease that the task's credential targets
// a managed repository other than the issue's, so a task resumed after a
// reconnect or a hub restart is still minted for the repository the fix
// belongs to (the resume path re-mints from the lease, and without this it
// would hand the resumed session a credential for the issue's repository —
// the original #28829 failure, recurring on every flap). A failed save is
// only logged: the lease in memory keeps the target, like setLeaseFinishPR.
func (h *ContributeWSHub) setLeaseFixTarget(identity, taskID, fixRepo, fixForge string) {
	if h == nil || identity == "" || taskID == "" || strings.TrimSpace(fixRepo) == "" {
		return
	}
	h.leaseMu.Lock()
	defer h.leaseMu.Unlock()
	l := h.leases[leaseKey(identity, taskID)]
	if l == nil {
		return
	}
	l.fixRepo = strings.TrimSpace(fixRepo)
	l.fixForge = strings.TrimSpace(fixForge)
	if err := h.saveLeasesLocked(); err != nil {
		h.logger.Warn("[contribute-ws] lease fix-repository target not persisted", "task", taskID, "error", err)
	}
}

// taskCredentialTarget reports the repository and forge a task's credential
// must be scoped to: the declared fix repository when the assignment carries
// one, the issue's own repository otherwise. It is the one reader every mint
// path (assignment, heartbeat refresh, resume) resolves through, so all
// three advertise credentials scoped the same way for one task.
func (t *WSTaskAssign) taskCredentialTarget() (repo, forge string) {
	if t == nil {
		return "", ""
	}
	if t.FixRepo != "" {
		return t.FixRepo, t.FixForge
	}
	return t.Repo, t.Forge
}

// leaseCredentialTarget is taskCredentialTarget for a lease: the persisted
// fix-repository target when the task carries one, the lease's issue
// repository otherwise.
func (l *taskLease) leaseCredentialTarget() (repo, forge string) {
	if l == nil {
		return "", ""
	}
	if l.fixRepo != "" {
		return l.fixRepo, l.fixForge
	}
	return l.repo, l.forge
}

// runStageWorktreePrompt tells a run-stage-capable relay to put the task's
// writes in a per-stage git worktree instead of the shared checkout.
func runStageWorktreePrompt(repoFull, runKey, stage string, gen uint64) string {
	if repoFull == "" || runKey == "" || stage == "" || gen == 0 {
		return ""
	}
	return fmt.Sprintf(" This is run stage %q generation %d for %s. After the shared checkout exists, create and use a per-stage worktree at '$HIVE_WORKSPACE_DIR/runs/%s/%s-%d' from the task's target base branch with 'mkdir -p \"$HIVE_WORKSPACE_DIR/runs/%s\"' and 'git -C \"$HIVE_WORKSPACE_DIR/%s\" worktree add --detach \"$HIVE_WORKSPACE_DIR/runs/%s/%s-%d\" upstream/<base-branch>'; do all edits and git status checks in that worktree, not in the shared checkout. ",
		stage, gen, runKey, sanitizeRunPromptPath(runKey), sanitizeRunPromptPath(stage), gen, sanitizeRunPromptPath(runKey), repoFull, sanitizeRunPromptPath(runKey), sanitizeRunPromptPath(stage), gen)
}

func runStageWorktreePath(identity, runKey, stage string, gen uint64) string {
	if identity == "" || runKey == "" || stage == "" || gen == 0 {
		return ""
	}
	return filepath.Join(currentAgentWorkspaceRoot(), identity, "runs", sanitizeRunPromptPath(runKey), fmt.Sprintf("%s-%d", sanitizeRunPromptPath(stage), gen))
}

func removeRunStageWorktree(identity, runKey, stage string, gen uint64) error {
	path := runStageWorktreePath(identity, runKey, stage, gen)
	if path == "" {
		return nil
	}
	return os.RemoveAll(path)
}

func sanitizeRunPromptPath(s string) string {
	s = strings.TrimSpace(strings.ToLower(s))
	var b strings.Builder
	lastDash := false
	for _, r := range s {
		ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if ok {
			b.WriteRune(r)
			lastDash = false
			continue
		}
		if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "run"
	}
	return out
}

// assignedToOthers reports whether an issue is assigned to at least one user
// AND none of its assignees is the given contributor. An unassigned issue
// (empty list) returns false, and an issue assigned to the contributor
// themselves returns false, so both remain eligible for pickup (#2357). The
// username comparison is case-insensitive to match GitHub login semantics.
func assignedToOthers(assignees []string, username string) bool {
	if len(assignees) == 0 {
		return false
	}
	for _, a := range assignees {
		if strings.EqualFold(a, username) {
			return false
		}
	}
	return true
}

// stringSliceFromAny coerces a JSON-decoded value (from an issue map marshaled
// via encoding/json) into a []string. Labels arrive as []any of strings; any
// non-string elements are skipped. Returns nil for a missing/other-typed value.
func stringSliceFromAny(v any) []string {
	items, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		if s, ok := it.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func runStageFromIssueMap(issue map[string]any) string {
	for _, key := range []string{"stage", "run_stage"} {
		if raw, ok := issue[key].(string); ok && validStage(strings.TrimSpace(raw)) {
			return strings.TrimSpace(raw)
		}
	}
	return ""
}

// assignmentHost is the host segment stamped on task_assign, from the same
// source the advertised repository-scope ids use.
func (h *ContributeWSHub) assignmentHost() string {
	if h.server != nil && h.server.deps != nil && h.server.deps.Config != nil {
		return h.server.deps.Config.GitHub.Forge()
	}
	return repoScopeDefaultHost
}
