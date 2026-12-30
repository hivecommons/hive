package automerge

// Stage labels (hivecommons/hive#12429). Each automerge lane already computes
// a per-PR reason every cycle; this file maps that reason (plus the review
// verdict, CI state and the author's admission tier the lane used) onto the
// hive-owned `stage/NN-*`, `role/*`, `author/*` and `stage/stalled|regressed` label
// families in pkg/stagelabels, and reconciles them against the labels the PR
// list payload already carries — no per-PR GET, writes only on change.
//
// Flow per cycle: every lane records an observation for every PR it sees
// (recordStage). After the last lane, ApplyStageLabels picks the owning
// lane's observation per PR (self-authored > trusted-author > contributor
// lane; a lane that merely hands the PR off has no opinion), computes the
// desired set, plans add/remove against the current labels and writes the
// difference. Stage timing lives in stagelabels.Store (persisted) so stalled
// detection needs no GitHub timeline reads.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/cistatus"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/prstatus"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/workflowmodel/hivedefault"
)

// StageLabelPolicy is the live `governor.labels.stage` policy.
type StageLabelPolicy struct {
	Enabled bool
	// Dwell overrides the stage table's expected dwell per stage slug.
	Dwell map[string]time.Duration
	// StalledRequireQuiet (governor.labels.stage.stalled.require_quiet,
	// default true) measures the dwell from the last outside activity
	// (head push, comment, review, CI change, label change) rather than
	// from entering the stage, so stage/stalled means "nobody is working
	// this" (hivecommons/hive#12534). Either way it is never applied while
	// the item waits on the hive (checks running, verdict pending).
	StalledRequireQuiet bool
	// ContributorNudge turns the stage-072 nudge comment + relay interrupt
	// on (governor.labels.stage.contributor_nudge.enabled, default true).
	ContributorNudge bool
	// RenudgeInterval is the delay before the single re-nudge for a reason
	// class that persists (auto_merge.nudge_repeat_after, default 72h);
	// 0 never re-nudges.
	RenudgeInterval time.Duration
	// CIFailureCooldown is how long after a counted CI-failure nudge a
	// changed failing set on a new head folds into the existing comment
	// instead of counting as a fresh nudge
	// (governor.labels.stage.contributor_nudge.ci_failure_cooldown,
	// default 6h; hivecommons/hive#17328). 0 disables the fold.
	CIFailureCooldown time.Duration
	// AbandonAfter is governor.labels.stage.abandon_after: how long a
	// contributor PR parked at 071 or at an adoption-stalled 085 may sit
	// with no outside activity before its record is flagged abandoned
	// (stagelabels.Record.AbandonStep; automerge_stage_abandon.go). 0 is
	// off, the default: the pass does exactly what it did before.
	AbandonAfter time.Duration
	// AbandonAfterTrusted is governor.labels.stage.abandon_after_trusted:
	// the same clock for a trusted contributor's PR (role/trusted with no
	// maintainer signal; Record.AbandonTrustedTimer). 0 never flags one,
	// the default; config.StageLabelsConfig.EffectiveAbandonAfterTrusted
	// keeps it 0 while AbandonAfter is off and never below it.
	AbandonAfterTrusted time.Duration
	// AbandonClose reports whether the hive may close an abandoned
	// contributor PR in "owner/repo" (governor.labels.stage.
	// abandon_close_repos, ACMM L6 only: config.Config.AbandonCloseAllowed).
	// nil = never.
	AbandonClose func(repo string) bool
	// PersonAfter / PersonGrace / PersonTakeover are the opt-in timer for a
	// person's sent-back PR (governor.labels.stage.adoption.person_after /
	// person_grace / person_repos / person_human_repos,
	// automerge_stage_person_takeover.go): how long a person's PR at 071 /
	// 072 may sit idle before the takeover notice, how long after the
	// notice the hive takes it over through the Adopt now path (<= 0 reads
	// as config.DefaultPersonTakeoverGrace), and whether the timer applies
	// in "owner/repo" to an author/human PR (human) or an owner's
	// agent-written one (config.Config.PersonTakeoverAllowed, ACMM L6
	// only). PersonAfter 0 or a nil PersonTakeover is off, the default:
	// the hive never takes over a person's PR on its own.
	PersonAfter    time.Duration
	PersonGrace    time.Duration
	PersonTakeover func(repo string, human bool) bool
	// Adoption turns the stage-074 adoption on
	// (governor.labels.stage.adoption.enabled, default true): a contributor
	// PR still red after the grace is superseded by an App PR that preserves
	// the author's commits.
	Adoption bool
	// GraceOnline / GraceOffline are how long after the first nudge for a
	// head the hive waits before adopting, depending on whether the author's
	// relay was online at the nudge (defaults 2h / 1h).
	GraceOnline  time.Duration
	GraceOffline time.Duration
	// AdoptAfterOffline is how long the author's relay must have been
	// offline after the nudge before a clanker PR is adopted (default 30m);
	// AdoptAfterUnregistered is the wait for a clanker author with no
	// contributor profile on this hive (default 2h). Both need a presence
	// source (ContributorPresenceSource); without one the graces above apply.
	AdoptAfterOffline      time.Duration
	AdoptAfterUnregistered time.Duration
	// AdoptOfflineGrace is the stage-stalled escape for a recorded adoption
	// attempt that opened nothing (a supersede whose replay failed) while
	// the author's clanker is still offline or unregistered: after it the
	// head is admitted to adoption again instead of sitting at 072/085
	// (governor.labels.stage.adoption.offline_grace, default 30m;
	// hivecommons/hive#15307).
	AdoptOfflineGrace time.Duration
	// DraftTakeover lets the adoption clock run on a contributor's draft
	// (automerge_draft_takeover.go). On only where the lane that finishes the
	// hive's copy exists (config.HubConfig.DraftTakeoverEnabled).
	DraftTakeover bool
	// AdoptInPlace allows adoption by pushing to the PR's own branch when
	// GitHub permits (same-repo head or maintainer_can_modify) instead of a
	// superseding App PR (governor.labels.stage.adoption.in_place, default on).
	AdoptInPlace bool
	// AdoptionStrictAttribution makes in-place adoption yield on a changed head
	// unless GitHub links the commit to the App bot (the stage store only
	// caches heads that already passed that check). It defaults on after the
	// App-linked git identity rollout, with a first-deploy safety valve in
	// settleInPlaceAdoption.
	AdoptionStrictAttribution bool
	// AdoptionAutoMerge lets the contributor lane admit an in-place-adopted
	// head under the hive's own authority, without the original author's
	// trust tier (governor.labels.stage.adoption.auto_merge, default on).
	// Every other contributor-lane gate still applies; the head must be
	// exactly the one the stage store records as adopted/pushed by the hive.
	AdoptionAutoMerge bool
	// NudgeWithholdWhenAdopting withholds the nudge comment for a head the
	// hive adopts anyway (always on in production, see stageLabelPolicyFunc;
	// off in the zero policy so older tests keep their nudge;
	// hivecommons/hive#18872).
	NudgeWithholdWhenAdopting bool
	// AdoptionMaintainerPolicy is governor.labels.stage.adoption.maintainer_policy
	// (config.AdoptionMaintainerPolicy*): what adoption does when the PR
	// author holds admin or maintain on the repository. "" reads as the
	// default, adopt (hivecommons/hive#14524).
	AdoptionMaintainerPolicy string
	// AdoptAskWait is governor.labels.stage.adoption.ask_wait
	// (config.StageAdoptionConfig.EffectiveAskWait).
	AdoptAskWait time.Duration
	// AdoptSupersedeCloseFirst closes the original as soon as the hive's
	// superseding copy is open and reopens it if the copy fails
	// (governor.labels.stage.adoption.supersede.close_first, default on;
	// hivecommons/hive#15135). Off, the original stays open at 074 until
	// the copy merges.
	AdoptSupersedeCloseFirst bool
	// AdoptCloseSuperseded is governor.labels.stage.adoption.close_superseded
	// (config.AdoptionCloseSuperseded*): when an agent-authored original
	// (author/clanker, author/hive) closes once the hive's copy exists.
	// "" or on_adopt closes it in the adopting pass by policy, without the
	// write-back opt-in label the contributor_adopt kind otherwise needs;
	// on_merge leaves it open until the copy merges. Human-authored
	// originals always take the gated path.
	AdoptCloseSuperseded string
	// DCORequired resolves the per-repo `governor.labels.stage.dco.required`
	// override for "owner/repo" (stageRepoFullName, never the display name);
	// ok false means "detect" (a DCO context in the branch's required checks
	// or on the head). nil = always detect.
	DCORequired func(repo string) (required, ok bool)
	// SquashOnly reports whether "owner/repo" (stageRepoFullName) forbids
	// merge commits
	// (auto_merge.squash_only). Where it does not, a role/trusted head
	// mixing contributor and self-signed hive commits is merged with a
	// merge commit (`merge-method/merge`) rather than parked on
	// hive-signoff-attribution. nil = merge commits allowed everywhere.
	SquashOnly func(repo string) bool
	// HiveID is this hive's id; hive/<HiveID> on a PR the App did not author
	// is a stray the reconciler removes (hivecommons/hive#12545), and the
	// `<!-- hive:origin hive=<id> -->` marker naming it marks a PR as
	// author/hive (hivecommons/hive#12581).
	HiveID string
	// AuthorKindLabels are the configured `author/<kind>` names
	// (governor.labels.author); zero = defaults.
	AuthorKindLabels authorkind.Names
	// RelayKnown reports whether login has a contributor profile on this
	// hive (runs a relay that targets it) — authorkind's weakest signal for
	// author/clanker. nil = unknown.
	RelayKnown func(login string) bool
	// OwnerAuthor reports whether login is one of this hive's owners
	// (dashboard.authorized_users). Their PRs, like author/human ones, are
	// never adopted (hivecommons/hive#15202). nil = unknown.
	OwnerAuthor func(login string) bool
	// HiveAuthor reports whether login is one of this hive's own PR-authoring
	// identities (project.ai_author, the App bot: hgithub.HiveIdentity). A
	// squash of such a PR attributes the hive's commits to the hive itself,
	// so a sign-off re-home never applies to it (hivecommons/hive#16619:
	// the hive superseded its own clanker's approved PR). nil = unknown.
	HiveAuthor func(login string) bool
	// SharedCIIncident returns the open [shared-ci] incident the PR
	// (repo "owner/name", number, head SHA) is deferred to, or 0. A red PR
	// deferred to one is kept out of 070/072 and never nudged
	// (hivecommons/hive#12606). nil = unknown (no deferral).
	SharedCIIncident func(repo string, number int, head string) int
	// BaseBranchRed returns the failing checks on the PR head (repo
	// "owner/name", number, head SHA) that are also red on the base branch
	// tip, when EVERY failing check is — hgithub.PullRequest.BaseRedChecks
	// with AllFailuresBaseRed. Such a PR is kept out of 070/071/072 with
	// reason `base-branch-red:<checks>` and never nudged: the red is the
	// base branch's, not the author's. nil = unknown (no deferral).
	BaseBranchRed func(repo string, number int, head string) []string
	// BaseRedRemembered returns the checks the CI enumeration last saw red
	// on repo's ("owner/name") base branch baseRef and has not seen green
	// since (hgithub.Client.BaseRedSnapshot). A head BaseBranchRed has no
	// answer for yet is base red when every check red on it is one of these
	// and it touches no CI-owning path (foldBaseRed). Nil means none.
	BaseRedRemembered func(repo, baseRef string) []string
	// BaseRedRememberedReady reports whether the CI enumeration has
	// published BaseRedRemembered (and the BaseBranchRed index) since the
	// hive started. Until it has, both are empty for every base, so
	// foldBaseRed reads the base tip itself (baseTipRedChecks) and an
	// automatic adoption waits (adoptContributorPR). Nil means ready: no
	// tip reads, no wait.
	BaseRedRememberedReady func() bool
	// ForkGuard returns the failing checks on a fork PR head (repo
	// "owner/name", number, head SHA) that refuse it only because it is from
	// a fork, when EVERY failing check does —
	// hgithub.PullRequest.ForkGuardChecks. Such a PR is parked for a
	// maintainer at 085 with reason `fork-guard:<checks>`: neither its author
	// nor an adoption can turn the check green (hivecommons/hive#14273).
	// nil = unknown (no park).
	ForkGuard func(repo string, number int, head string) []string
	// HeldWorkflowRuns returns the workflow runs on the PR head (repo
	// "owner/name", number, head SHA) that GitHub holds behind its
	// approve-workflows gate and the hive did not approve —
	// hgithub.PullRequest.HeldWorkflowRunIDs. Such a PR is parked for a
	// maintainer at 085 with reason `workflow-approval-required:held-runs:<ids>`.
	// A nil result is unknown; a non-nil empty result reports no hold. An
	// unknown result cannot replace an existing same-head held-runs park
	// with 050, 060 or 090. A nil callback disables that check.
	HeldWorkflowRuns func(repo string, number int, head string) []int64
	// TransientCITriaged reports whether the hive's own `hive-ci-transient`
	// triage covers every failing check run on the PR head (repo
	// "owner/name", number, head SHA) — hgithub.PullRequest.TransientCITriaged.
	// The stage-072 nudge then answers the head with a failed-jobs re-run
	// (or holds while one is in flight or the runner queue is saturated)
	// instead of a fix-pr task, once per head (hivecommons/hive#22886).
	// nil = unknown (not triaged).
	TransientCITriaged func(repo string, number int, head string) bool
	// QuietNotifications is github.notifications.mode != normal (default
	// quiet): the stall note, the regression note and the trusted-human
	// 071 note are folded into the PR's one hive status comment and edited
	// in place instead of each being a fresh comment (an edit emails
	// nobody; a new comment emails the author and every watcher), and the
	// 071 note @-mentions its author once per cause, not once per head.
	QuietNotifications bool
}

// ownershipRoutingPrefix is the lane routing label family. `agent/<lane>`
// means "this hive agent owns the work" (prOwningLane, the classifier, the
// CI-repair router read it); together with hive/<id> ("authored by this
// hive") it belongs only on PRs the App itself authored. Adoption (stage/074)
// opens a NEW App PR, which carries both legitimately; the adopted
// contributor PR keeps its own authorship and must not carry either.
const ownershipRoutingPrefix = "agent/"

// strayOwnershipLabels returns the agent/* and hive/<hiveID> labels on a PR
// that the App did not author. appLogin and author are compared with the
// [bot] suffix tolerated, as the rest of the engine does; an unknown author
// or App login yields nothing (fail closed: never strip on a guess).
func strayOwnershipLabels(labels []string, author, appLogin, hiveID string) []string {
	norm := func(s string) string { return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s), "[bot]")) }
	a, self := norm(author), norm(appLogin)
	if a == "" || self == "" || a == self {
		return nil
	}
	prov := strings.ToLower(hgithub.HiveProvenanceLabel(hiveID))
	var stray []string
	for _, l := range labels {
		lower := strings.ToLower(strings.TrimSpace(l))
		if strings.HasPrefix(lower, ownershipRoutingPrefix) || (prov != "" && lower == prov) {
			stray = append(stray, strings.TrimSpace(l))
		}
	}
	return stray
}

// stripStrayOwnershipLabels self-heals a contributor PR that picked up the
// hive's routing/provenance labels — a review-fix kick's `gh pr edit --body`
// on a human's PR used to stamp agent/<lane> + hive/<id> onto it
// (hivecommons/hive#12545), re-routing a PR the hive never owned. Returns the
// number of labels removed.
func (c *Engine) stripStrayOwnershipLabels(ctx context.Context, obs stageObservation, policy StageLabelPolicy) (int, error) {
	stray := strayOwnershipLabels(obs.Labels, obs.Author, c.transport.AppBotLogin(), policy.HiveID)
	if len(stray) == 0 {
		return 0, nil
	}
	removed := 0
	for _, l := range stray {
		if err := c.removeNonStageLabel(ctx, obs.Owner, obs.Repo, obs.Number, l); err != nil {
			c.warn("stage labels: stray ownership label removal failed", "repo", obs.Display, "pr", obs.Number, "label", l, "error", err)
			return removed, err
		}
		removed++
	}
	c.info("stage labels: stray ownership labels removed from non-hive PR", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "removed", stray, "lane", obs.Lane)
	return removed, nil
}

// stageRESTCaller tags the label/comment writes for /api/gh-rate-limits.
const stageRESTCaller = "hive:stage_labels"

// stageStorePruneAge drops stage records for PRs not listed for this long.
const stageStorePruneAge = 14 * 24 * time.Hour

// Lane names as recorded on observations.
const (
	stageLaneSelf        = prstage.StageLaneSelf
	stageLaneTrusted     = prstage.StageLaneTrusted
	stageLaneContributor = contributorLaneTier
	stageLaneWorkflow    = prstage.StageLaneWorkflow
)

var stageLanePrecedence = map[string]int{stageLaneSelf: 3, stageLaneTrusted: 2, stageLaneContributor: 1}

type stageDetail = prstage.Detail
type stageObservation = prstage.Observation

const stageReasonOptionalCheckFailing = prstage.ReasonOptionalCheckFailing

// StageTracker accumulates observations across the lanes of one cycle. One
// tracker is shared process-wide (sharedStageTracker) because the governor
// sweep builds a fresh engine per lane.
type StageTracker struct {
	mu      sync.Mutex
	obs     map[string]map[string]stageObservation // key → lane → observation
	details map[string]stageDetail                 // key → detail noted by trySweep*
	ensured map[string]bool                        // repo → labels provisioned this process
	checks  map[string]humanChecksEntry            // key → head check digest (human routing)
	fences  map[string]humanFenceEntry             // key → head diff fence (human routing)
	// required caches the base branch's required check set (human
	// routing); created on first use.
	required map[string]humanRequiredEntry
	// ensuredWorkflow is the hash of the bound workflow model whose
	// labels were provisioned per repo; a rebinding changes the hash
	// and the next pass re-provisions (hivecommons/hive#17620, P4).
	ensuredWorkflow map[string]string
	// superseded remembers when the hive-authored superseded check last
	// ran per key+head, so a PR that legitimately sits at 085 is not
	// re-read every pass.
	superseded map[string]time.Time
	// owners remembers, per key, the lane whose observation set the stage
	// last written and the head it was for (stageOwnerHolds). Unlike obs it
	// survives drain: two sweeps reconcile alternate passes from one tracker.
	owners map[string]stageOwner
	// forkGuards remembers, per key, a fork head's red checks classified
	// from their annotations (foldUnclassifiedForkGuard); created on first
	// use.
	forkGuards map[string]forkGuardRead
	// humanMergePathFence remembers, per key, whether the head's changed
	// files make it a person's merge under auto_merge.human_merge_paths
	// (automerge_human_merge_path_fence.go); created on first use. Unlike
	// obs it survives drain: it is per head, not per pass.
	humanMergePathFence map[string]humanMergePathFenceEntry
	// baseRedPaths remembers, per key, whether the head touches a CI-owning
	// path (foldBaseRed); created on first use. Per head, like
	// humanMergePathFence.
	baseRedPaths map[string]baseRedPathsEntry
	// baseTipRed remembers, per base branch, the checks red on its tip
	// while the base-red memory is not published yet (baseTipRedChecks);
	// created on first use.
	baseTipRed map[string]baseTipRedEntry
	// approvals remembers, per key, the trusted approval the human route
	// read for a head no lane noted one on (headTrustedApproval); created
	// on first use. Like humanMergePathFence it survives drain.
	approvals map[string]humanApprovalEntry
	// humanReviews caches the human route's standing change requests per head.
	humanReviews map[string]humanReviewsEntry
	// trustedAuthorMerges remembers, per key, the head the trusted-author
	// lane last admitted while its review gate did not enforce
	// (noteStageTrustedAuthorMerges); created on first use. It survives
	// drain, so a pass the lane did not run in routes the PR the same way.
	trustedAuthorMerges map[string]trustedAuthorMergesEntry
	// pinOnlyLiftLogged remembers, per key, the head and verdict the
	// pin-only hold lift last logged at info (logPinOnlyLiftOnce), so a held
	// PR logs each verdict once per head across passes and engines; created
	// on first use, dropped when the PR stops wearing a hold or is lifted,
	// and capped at pinOnlyLiftLoggedCap entries.
	pinOnlyLiftLogged map[string]string
	// humanMergeNoChangeRequest remembers, per key, the head and updated_at
	// at which the human-merge rule's change-request read found none
	// (humanMergeRequiredUnlessHumanChangesRequested), capped at
	// humanMergeNoChangeRequestCap entries.
	humanMergeNoChangeRequest map[string]humanMergeNoChangeRequestSeen
	// warned remembers once-per-process warnings (key → true). It lives
	// here, not on the engine, because each sweep builds a fresh engine
	// (hivecommons/hive#20640).
	warned map[string]bool
	// carriedTrust marks the keys whose author a lane last noted as trusted
	// and whose contributor-lane record has not come yet. Unlike details it
	// survives drain: the lane notes the role when it admits the author and
	// records its result about a second later, and the other sweep driver may
	// drain in between. The contributor lane's next record takes it, and a
	// note of a lower tier removes it. Created on first use.
	carriedTrust map[string]bool
}

// stageOwner is the lane that set a PR's current stage, for which head, and
// when it last reported.
type stageOwner struct {
	Lane  string
	Head  string
	Stage stagelabels.Stage
	At    time.Time
}

// stageOwnerAbsenceGrace bounds how long a stage is kept for a lane that
// stopped reporting: twice the slowest self-authored sweep interval, so one
// missed tick never hands the stage to a lower lane, and a lane that is gone
// for good (config change) does not pin it.
const stageOwnerAbsenceGrace = 2 * selfAuthoredSweepMaxInterval

func (t *StageTracker) owner(key string) (stageOwner, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	o, ok := t.owners[key]
	return o, ok
}

func (t *StageTracker) noteOwner(key string, o stageOwner) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.owners[key] = o
}

// stageOwnerHolds reports whether this pass's stage for the PR must wait:
// the lane that set the current stage outranks the lane deciding now, did
// not report this pass, and last reported within the grace for this same
// head. projectbluefin/utah-packages#878: the self-authored lane runs only
// in the engine's tick pass, so the queued sweep's contributor lane wrote
// 072 over its 070 on every other pass with nothing changed. A new head, a
// terminal outcome, or the same stage never waits.
func stageOwnerHolds(owner stageOwner, ok bool, list []stageObservation, obs stageObservation, verdict stageVerdict, current stagelabels.Stage, hadCurrent bool, now time.Time) bool {
	if !ok || !hadCurrent || verdict.Terminal || owner.Head == "" || owner.Head != obs.HeadSHA {
		return false
	}
	if current != owner.Stage || verdict.Stage == current {
		return false
	}
	if stageLanePrecedence[owner.Lane] <= stageLanePrecedence[obs.Lane] || now.Sub(owner.At) > stageOwnerAbsenceGrace {
		return false
	}
	for _, o := range list {
		if o.Lane == owner.Lane {
			return false
		}
	}
	return true
}

// NewStageTracker returns an empty tracker.
func NewStageTracker() *StageTracker {
	return &StageTracker{obs: map[string]map[string]stageObservation{}, details: map[string]stageDetail{}, ensured: map[string]bool{}, ensuredWorkflow: map[string]string{}, checks: map[string]humanChecksEntry{}, fences: map[string]humanFenceEntry{}, superseded: map[string]time.Time{}, owners: map[string]stageOwner{}, warned: map[string]bool{}}
}

var sharedStageTracker = NewStageTracker()

func stageKey(owner, repo string, number int) string {
	return stagelabels.Key(owner+"/"+repo, number)
}

// markWarned reports whether key is new, remembering it: the first
// caller logs, later passes (on any engine sharing the tracker) do not.
func (t *StageTracker) markWarned(key string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.warned == nil {
		t.warned = map[string]bool{}
	}
	if t.warned[key] {
		return false
	}
	t.warned[key] = true
	return true
}

func (t *StageTracker) note(key string, fn func(*stageDetail)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	d := normalizeStageDetail(t.details[key])
	fn(&d)
	t.details[key] = normalizeStageDetail(d)
}

// creditOwnComment records one hive comment posted after the comment count
// a lane fetched for key this cycle, and reports whether there was such a
// fetch. The fetch preceded the comment, so without the credit
// ApplyStageLabels would store the pre-comment count and the next cycle's
// fetch would read the hive's own comment as a person acting.
func (t *StageTracker) creditOwnComment(key string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	d, ok := t.details[key]
	if !ok || !d.CommentsKnown {
		return false
	}
	d.OwnComments++
	t.details[key] = d
	return true
}

func (t *StageTracker) record(obs stageObservation) {
	t.mu.Lock()
	defer t.mu.Unlock()
	key := stageKey(obs.Owner, obs.Repo, obs.Number)
	if obs.Lane == stageLaneContributor {
		if t.carriedTrust[key] {
			obs.Detail.Role = obs.Detail.Role.Merge(stagelabels.RoleTrusted)
		}
		delete(t.carriedTrust, key)
	}
	lanes := t.obs[key]
	if lanes == nil {
		lanes = map[string]stageObservation{}
		t.obs[key] = lanes
	}
	lanes[obs.Lane] = obs
}

// has reports whether any lane recorded key since the last drain.
func (t *StageTracker) has(key string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.obs[key]) > 0
}

// drain returns and clears the cycle's observations, sorted by key.
func (t *StageTracker) drain() [][]stageObservation {
	t.mu.Lock()
	defer t.mu.Unlock()
	keys := make([]string, 0, len(t.obs))
	for k := range t.obs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([][]stageObservation, 0, len(keys))
	for _, k := range keys {
		lanes := t.obs[k]
		detail := normalizeStageDetail(t.details[k])
		list := make([]stageObservation, 0, len(lanes))
		for _, o := range lanes {
			o.Detail = normalizeStageDetail(o.Detail)
			// Details noted by any lane's deep evaluation (verdict, author
			// tier) apply to every lane's view of the PR.
			if detail.VerdictKnown {
				o.Detail.Verdict, o.Detail.VerdictKnown = detail.Verdict, true
			}
			if detail.HumanApprover != "" && detail.HumanApprovalHead != "" && detail.HumanApprovalHead == o.HeadSHA {
				o.Detail.HumanApprover, o.Detail.HumanApprovalHead = detail.HumanApprover, detail.HumanApprovalHead
			}
			if detail.HumanChangeRequester != "" && detail.HumanChangeRequestHead != "" && detail.HumanChangeRequestHead == o.HeadSHA {
				o.Detail.HumanChangeRequester, o.Detail.HumanChangeRequestHead = detail.HumanChangeRequester, detail.HumanChangeRequestHead
			}
			if detail.Role != stagelabels.RoleNone {
				o.Detail.Role = detail.Role
			}
			if detail.RedChecksHead == "" || o.HeadSHA == "" || detail.RedChecksHead == o.HeadSHA {
				o.Detail.RedChecks, o.Detail.RedChecksHead = detail.RedChecks, detail.RedChecksHead
			}
			if detail.CommentsKnown {
				o.Detail.Comments, o.Detail.CommentsKnown, o.Detail.OwnComments = detail.Comments, true, detail.OwnComments
			}
			if detail.ReviewsKnown {
				o.Detail.Reviews, o.Detail.ReviewsKnown = detail.Reviews, true
				o.Detail.StandingChangeRequests = detail.StandingChangeRequests
			}
			if detail.DCOGateHead != "" && (o.HeadSHA == "" || detail.DCOGateHead == o.HeadSHA) {
				o.Detail.DCOGate, o.Detail.DCOGateHead = detail.DCOGate, detail.DCOGateHead
				o.Detail.SquashSignoffGate = detail.SquashSignoffGate
			}
			if detail.MergeableStateHead != "" && detail.MergeableStateHead == o.HeadSHA {
				o.Detail.MergeableState, o.Detail.MergeableStateHead = detail.MergeableState, detail.MergeableStateHead
			}
			list = append(list, o)
		}
		sort.Slice(list, func(i, j int) bool { return stageLanePrecedence[list[i].Lane] > stageLanePrecedence[list[j].Lane] })
		out = append(out, list)
	}
	t.obs = map[string]map[string]stageObservation{}
	t.details = map[string]stageDetail{}
	return out
}

func (c *Engine) stagePolicy() StageLabelPolicy {
	if c == nil || c.stageLabelPolicy == nil {
		return StageLabelPolicy{}
	}
	return c.stageLabelPolicy()
}

func (c *Engine) stageTrackerOrShared() *StageTracker {
	if c != nil && c.stageTracker != nil {
		return c.stageTracker
	}
	return sharedStageTracker
}

func (c *Engine) stageStoreOrShared() *stagelabels.Store {
	if c != nil && c.stageStore != nil {
		return c.stageStore
	}
	return stagelabels.Shared()
}

// stageReconcilerTransport is the transport that owns the process's
// stageengine.StageWriter (hgithub.Client). The reconciler is built over
// it so every stage write the engine makes goes through that one writer.
type stageReconcilerTransport interface {
	StageReconciler(store *stagelabels.Store, opts *stageengine.Options, logger *slog.Logger) stageengine.Reconciler
}

// ErrNoStageWriter is returned when the transport cannot supply the stage
// writer the reconciler needs; the sweep writes nothing rather than
// guess.
var ErrNoStageWriter = errors.New("automerge: transport provides no stage writer")

// stageReconciler returns the reconciler for this pass (see
// Options.StageEngine).
func (c *Engine) stageReconciler(store *stagelabels.Store) (stageengine.Reconciler, error) {
	t, ok := c.transport.(stageReconcilerTransport)
	if !ok {
		return nil, ErrNoStageWriter
	}
	r := t.StageReconciler(store, c.stageEngine, c.logger)
	if r == nil {
		return nil, ErrNoStageWriter
	}
	return r, nil
}

// restageAfterAdoption re-derives and writes the stage of a PR this pass
// just adopted, in the same pass: the batch write above ran before the
// adoption, so the label it placed (085 needs-decision on a reviewer
// `requires_human`, 072 returned-to-contributor) is the stage of a PR
// nobody owned. With the adoption on record the stage is 074
// adopted-by-hive now — the hive owns the PR and answers the question on
// the superseding PR — not on the next sweep, when the Activity Monitor
// would have shown "Needs human decision" on it in the meantime
// (hivecommons/hive#14975 → #14980, #14947 → #14977). A hold label or
// sentinel alert keeps the park (YieldsToAdoptionFor), and so does a
// supersede that opened nothing: it records an attempt, not a copy.
func (c *Engine) restageAfterAdoption(ctx context.Context, reconciler stageengine.Reconciler, store *stagelabels.Store, p prStagePending) error {
	rec, ok := store.Get(p.key)
	if !ok || reconciler == nil || p.facts.PR == nil || p.facts.PR.Pass == nil || !rec.AdoptionLive(p.obs.HeadSHA) || p.adoptionYielded {
		return nil
	}
	if p.want.Stage == stagelabels.AdoptedByHive || !p.want.Stage.YieldsToAdoptionFor(p.facts.PR.Pass.Route) {
		return nil
	}
	if !rec.AdoptedInPlace() && rec.AdoptedBy == 0 {
		// A supersede that opened nothing is an attempt, not an adoption:
		// the record keeps the mark so the head is tried once, but there is
		// no copy to own the work, so re-deriving here would claim 074 on a
		// head the hive could not move. The stall path's 085 park (its
		// supersede-failed:<reason>) stands instead, as it does for a
		// base-repository re-home that failed the same way.
		return nil
	}
	facts := p.facts
	pass := *facts.PR.Pass
	pass.AdoptionLive = true
	pr := *facts.PR
	pr.Pass = &pass
	facts.PR = &pr
	facts.Adoption = stageengine.AdoptionFacts{Adopted: true, Live: true, Head: rec.AdoptedHead, InPlace: rec.AdoptedInPlace(), SupersededBy: rec.AdoptedBy}
	tr, err := reconciler.Reconcile(ctx, facts)
	if err != nil {
		c.warn("stage labels: re-stage after adoption failed", "repo", p.obs.Display, "pr", p.obs.Number, "superseded_by", rec.AdoptedBy, "error", err)
		return err
	}
	if tr.Outcome.Changed() {
		c.info("stage labels: adopted PR re-staged", "repo", p.obs.Display, "pr", p.obs.Number, "from", p.want.Stage.String(), "stage", tr.Outcome.Stage.String(), "superseded_by", rec.AdoptedBy)
		// Leaving 072 in this pass: the nudge queue entry resolves now, as
		// it would have on the next pass's 072 → 074 observation.
		c.resolveNudge(ctx, stagelabels.Record{Stage: p.want.Stage}, true, tr.Outcome.Stage, p.obs)
	}
	return nil
}

// prStagePending is one PR the pass derived a stage for, waiting on the
// reconciler's write before its post-write work (stall note, hand-off
// entry, 07x nudge/adoption, regression note) runs.
type prStagePending struct {
	obs   stageObservation
	key   string
	role  stagelabels.Role
	want  stagelabels.Desired
	tr    stagelabels.Transition
	facts stageengine.Facts
	// prevRec/hadPrev: the stage record this pass started from, before the
	// verdict write; the nudge reads its merge-train seat from it.
	prevRec stagelabels.Record
	hadPrev bool
	// mergeCommit carries the head's commit stats when the lane elected a
	// merge commit: its note is posted only once the write landed.
	mergeCommit *dcoStats
	// owned: the deciding lane held an owned opinion, so it becomes the
	// stage's owner once the write lands (stageOwnerHolds).
	owned bool
	// adoptionYielded: the pass gave a live adoption's head back to its
	// author on a person's decision; restageAfterAdoption leaves it there.
	adoptionYielded bool
}

// removeNonStageLabel takes one non-hive label off a PR (the stray
// agent/* and hive/<id> ownership labels). Stage labels never come
// through here; those are the StageWriter's alone.
func (c *Engine) removeNonStageLabel(ctx context.Context, owner, repo string, number int, label string) error {
	_, err := c.gh.Issues.RemoveLabelForIssue(ctx, owner, repo, number, url.PathEscape(label))
	if isGitHubStatus(err, http.StatusNotFound) {
		return nil
	}
	return err
}

// recordStage is called by every lane for every PR it listed, with the
// reason it settled on (""+merged for a merge). It is a no-op when the
// policy is off so lanes never pay for it.
func (c *Engine) recordStage(lane, displayRepo, owner, repo string, pr *gh.PullRequest, reason string, merged bool, err error) {
	c.observeBasePreparation(lane, owner, repo, pr, reason, merged, err)
	c.observeMergeTrainStack(lane, owner, repo, pr, reason, merged, err)
	policy := c.stagePolicy()
	if !policy.Enabled || pr == nil || pr.GetNumber() <= 0 {
		return
	}
	obs := stageObservation{
		Lane:    lane,
		Display: displayRepo,
		Owner:   owner,
		Repo:    repo,
		Number:  pr.GetNumber(),
		Labels:  labelNames(pr.Labels),
		Reason:  reason,
		Merged:  merged,
		Err:     err != nil,
	}
	if pr.GetHead() != nil {
		obs.HeadSHA = pr.GetHead().GetSHA()
		obs.HeadRef = pr.GetHead().GetRef()
	}
	if pr.GetHead() != nil && pr.GetHead().GetRepo() != nil {
		obs.HeadRepo = pr.GetHead().GetRepo().GetFullName()
	}
	if pr.GetBase() != nil {
		obs.BaseRef = pr.GetBase().GetRef()
	}
	obs.ForwardMerge = hgithub.IsForwardMergeHead(pr.GetHead().GetRef())
	obs.Author = hgithub.SafeGetLogin(pr.GetUser())
	obs.AuthorAssociation = pr.GetAuthorAssociation()
	obs.Title = pr.GetTitle()
	obs.URL = pr.GetHTMLURL()
	obs.Body = pr.GetBody()
	obs.OpenedAt = pr.GetCreatedAt().Time
	obs.Draft, obs.UpdatedAt = pr.GetDraft(), pr.GetUpdatedAt().Time
	obs.SharedCIIncident = stageSharedCIIncident(policy, owner, repo, obs.Number, obs.HeadSHA)
	obs.BaseRedChecks = stageBaseBranchRed(policy, owner, repo, obs.Number, obs.HeadSHA)
	obs.ForkGuardChecks = stageForkGuard(policy, owner, repo, obs.Number, obs.HeadSHA)
	obs.HeldWorkflowRuns = stageHeldWorkflowRuns(policy, owner, repo, obs.Number, obs.HeadSHA)
	if len(obs.ForkGuardChecks) == 0 {
		rec, ok := c.stageStoreOrShared().Get(stageKey(owner, repo, obs.Number))
		obs.ForkGuardChecks = carriedForkGuard(rec, ok, obs)
		obs.ForkGuardCarried = len(obs.ForkGuardChecks) > 0
	}
	c.stageTrackerOrShared().record(obs)
}

// noteStageVerdict records the reviewer verdict a lane resolved for the PR
// head, so the stage can tell review-pending from reviewed even when the
// lane's own reason stopped at CI.
func (c *Engine) noteStageVerdict(owner, repo string, number int, v ContributorLaneVerdict) {
	v = normalizeContributorLaneVerdict(v)
	if !c.stagePolicy().Enabled {
		return
	}
	c.stageTrackerOrShared().note(stageKey(owner, repo, number), func(d *stageDetail) {
		d.Verdict, d.VerdictKnown = v, true
	})
}

// noteStageTrustedHumanApproval records that a trusted human approved the
// exact head. Stage derivation uses it only to clear requires_human; rejection
// verdicts still win.
func (c *Engine) noteStageTrustedHumanApproval(owner, repo string, number int, head, login string) {
	if !c.stagePolicy().Enabled || strings.TrimSpace(login) == "" || strings.TrimSpace(head) == "" {
		return
	}
	c.stageTrackerOrShared().note(stageKey(owner, repo, number), func(d *stageDetail) {
		d.HumanApprover, d.HumanApprovalHead = strings.TrimSpace(login), strings.TrimSpace(head)
	})
}

// noteStageHumanChangeRequest records that a trusted human's change request
// (review or `/hive decision <text>`) stands against the exact head. Stage
// derivation reads it as "the person answered": the requires_human /
// decision-requested verdict on that head no longer parks the PR at 085
// (hivecommons/hive#14679).
func (c *Engine) noteStageHumanChangeRequest(owner, repo string, number int, head, login string) {
	if !c.stagePolicy().Enabled || strings.TrimSpace(login) == "" || strings.TrimSpace(head) == "" {
		return
	}
	c.stageTrackerOrShared().note(stageKey(owner, repo, number), func(d *stageDetail) {
		d.HumanChangeRequester, d.HumanChangeRequestHead = strings.TrimSpace(login), strings.TrimSpace(head)
	})
}

// foldRecordedDecision stamps the trusted human's recorded decision on each
// observation's head into its verdict before classification. The lanes note
// the same answer when they reach it, but a lane that skips early (the
// contributor lane on an app-authored PR, a lane stopped at CI) never does,
// and the stage pass must not re-derive 085 from the stale decision-requested
// verdict in that case — that was the 070↔085 flap on hive#14628
// (hivecommons/hive#14679). Reads the durable store, so it holds across
// restarts and across the drain that clears the tracker's details. A
// decision recorded on the previous head is carried onto this one first
// when the hive's own base refresh is all that moved the head
// (hivecommons/hive#15649). A direction the "Let hive decide" delegate
// recorded gives way to a trusted approval of the head after it, and one a
// person gave to that person's own later approval (supersedeDirection). It
// returns the heads whose approval it took back this pass
// (dropRevokedApproval), for foldHeadApproval.
func (c *Engine) foldRecordedDecision(ctx context.Context, list []stageObservation) map[string]bool {
	if c == nil || c.humanChangeRequests == nil {
		return nil
	}
	// The direction reads run once per head per pass, on the first
	// observation that reaches it (tried). superseded is the direction an
	// approval replaced on a head this pass, and revoked the approval a
	// dismissal took back: the lanes read the store before either change,
	// so every observation of that head drops what they noted from it.
	tried := map[string]bool{}
	superseded := map[string]review.HumanChangeRequest{}
	revoked := map[string]review.HumanChangeRequest{}
	revokedHeads := map[string]bool{}
	for i := range list {
		o := &list[i]
		if o.HeadSHA == "" {
			continue
		}
		req, ok := c.recordedDecisionFor(ctx, o.Owner, o.Repo, o.Number, o.BaseRef, o.HeadSHA)
		if ok && !tried[o.HeadSHA] {
			tried[o.HeadSHA] = true
			req, ok = c.revalidateRecordedDecision(ctx, *o, req, superseded, revoked)
		}
		if approval, dropped := revoked[o.HeadSHA]; dropped && (!ok || !req.IsApproval()) {
			dropRevokedApproval(o, approval)
			revokedHeads[o.HeadSHA] = true
		}
		if !ok {
			continue
		}
		if direction, replaced := superseded[o.HeadSHA]; replaced && req.IsApproval() {
			dropSupersededDirection(o, direction, req)
		}
		// A standing change request is the person's answer whether or not
		// a reviewer verdict was read for the head: a lane that skipped
		// before reviews (the contributor lane on a sentinel park,
		// hivecommons/hive#15159) carries no verdict to hang it on.
		if !req.IsApproval() && o.Detail.HumanChangeRequestHead != o.HeadSHA {
			o.Detail.HumanChangeRequester, o.Detail.HumanChangeRequestHead = strings.TrimSpace(req.Actor), o.HeadSHA
		}
		if v := o.Detail.Verdict; !req.IsApproval() && v.DecisionAnswered && v.DecisionAnsweredHead == o.HeadSHA && v.DecisionDirective == review.DecisionDirectiveApprove {
			// The lane folded an approval into its verdict and the store's
			// newest decision is now an instruction: the lane read the
			// approval before it reconciled it away as dismissed. The
			// instruction is what the next pass reads, so answer with it now.
			dropRevokedApproval(o, review.HumanChangeRequest{Actor: v.DecisionAnsweredBy})
			revokedHeads[o.HeadSHA] = true
		}
		if o.Detail.VerdictKnown && o.Detail.Verdict.DecisionAnswered && o.Detail.Verdict.DecisionAnsweredHead == o.HeadSHA {
			continue
		}
		o.Detail.Verdict = o.Detail.Verdict.WithDecisionAnswer(strings.ToLower(req.Actor), o.HeadSHA, req.Directive())
		o.Detail = normalizeStageDetail(o.Detail)
	}
	return revokedHeads
}

// foldHeadApproval stamps a trusted approval on the head onto every
// observation of a requires_human head no lane noted it on this pass. A
// lane notes the approval only when it reads it, and the contributor lane
// refuses an author it does not admit before that read. Without the fold
// such a PR derived 085 on most passes, and 090 (or 060 while its checks or
// soak ran) on the one pass after the human route's own read noted the
// approval for the next drain: the stage flipped on an unchanged head. The
// approval answers the verdict (hivecommons/hive#14568) whichever pass reads
// it, so it is read here, before the opinion is formed, from the head's
// reviews and recorded decisions (headTrustedApproval, cached per head like
// the human route's read, so a dismissal stops counting within the TTL).
// A head in revoked had its approval taken back this pass
// (foldRecordedDecision): it is not read, and the cached read from before
// the dismissal is dropped, so neither this fold nor the human route puts
// the approval back.
func (c *Engine) foldHeadApproval(ctx context.Context, tracker *StageTracker, list []stageObservation, revoked map[string]bool, now time.Time) {
	for i := range list {
		o := &list[i]
		d := normalizeStageDetail(o.Detail)
		head := strings.TrimSpace(o.HeadSHA)
		if head == "" {
			continue
		}
		key := stageKey(o.Owner, o.Repo, o.Number)
		if revoked[o.HeadSHA] {
			if tracker != nil {
				tracker.mu.Lock()
				if entry, ok := tracker.approvals[key]; ok && entry.head == o.HeadSHA {
					delete(tracker.approvals, key)
				}
				tracker.mu.Unlock()
			}
			continue
		}
		if o.Merged || !verdictNeedsHuman(d) {
			continue
		}
		if (strings.TrimSpace(d.HumanApprover) != "" && strings.TrimSpace(d.HumanApprovalHead) == head) ||
			(strings.TrimSpace(d.HumanChangeRequester) != "" && strings.TrimSpace(d.HumanChangeRequestHead) == head) {
			continue
		}
		if login := c.headTrustedApproval(ctx, tracker, key, *o, d.Verdict, now); login != "" {
			o.Detail.HumanApprover, o.Detail.HumanApprovalHead = login, o.HeadSHA
		}
	}
}

// revalidateRecordedDecision is the decision standing on o's head once the
// superseding-approval rule has run on req, the recorded one. An approval
// this pass recorded over a direction (SupersedesDirection) is checked
// against the live review first (reconcileReviewBackedApproval, which drops
// it only on a definite read): a dismissed one is dropped and noted in
// revoked, and the direction under it stands again. A direction is then
// superseded by a later trusted approval (supersedeDirection, noted in
// superseded). Any other decision is returned as it is, with no read. False
// when nothing stands on the head any more.
func (c *Engine) revalidateRecordedDecision(ctx context.Context, o stageObservation, req review.HumanChangeRequest, superseded, revoked map[string]review.HumanChangeRequest) (review.HumanChangeRequest, bool) {
	var dropped review.HumanChangeRequest
	if req.IsApproval() && req.SupersedesDirection && req.Source == review.HumanChangeRequestSourceReview {
		standing, found := c.reconcileReviewBackedApproval(ctx, o.Owner, o.Repo, o.Number, o.HeadSHA)
		if !found {
			// A failed Forget still took the record out of memory: read
			// what the store answers now rather than trust either result.
			standing, found = c.humanChangeRequests.For(o.Owner+"/"+o.Repo, o.Number, o.HeadSHA)
		}
		if !found || standing.Source != req.Source || standing.SourceID != req.SourceID {
			dropped = req
			if !found {
				revoked[o.HeadSHA] = dropped
				c.info("stage labels: approval over a direction was taken back; no decision stands on the head", "repo", o.Owner+"/"+o.Repo, "pr", o.Number, "head", o.HeadSHA, "approved_by", dropped.Actor, "review", dropped.SourceID)
				return review.HumanChangeRequest{}, false
			}
			req = standing
		}
	}
	if supersedableDirection(req) {
		if approval, ok := c.supersedeDirection(ctx, o, req); ok {
			superseded[o.HeadSHA], req = req, approval
		}
	}
	if dropped.SourceID != 0 && !req.IsApproval() {
		revoked[o.HeadSHA] = dropped
		c.info("stage labels: approval over a direction was taken back; the direction stands again", "repo", o.Owner+"/"+o.Repo, "pr", o.Number, "head", o.HeadSHA, "approved_by", dropped.Actor, "review", dropped.SourceID, "direction_by", req.Actor)
	}
	return req, true
}

// decisionNoChangeRoute is the 085 route for a hive PR whose fix run for a
// person's decision pushed no new head (hivecommons/hive#23273): the
// decision needed no change, so the person approves the head as it is or
// gives a direction that does change it.
func decisionNoChangeRoute(head string) stagelabels.Route {
	return stagelabels.Route{
		Stage:          stagelabels.NeedsDecision,
		Reasons:        []string{"your decision needed no change: the hive's fixer ran for it on `" + stagelabels.ShortSHA(head) + "` and pushed no new head; reply `/hive decision approve <reason>` to merge this head"},
		Head:           head,
		SelfAuthored:   true,
		ActionsHeading: "Your options:",
		Actions: []string{
			"**Merge this head as it is**: reply `/hive decision approve <reason>`.",
			"**Give direction**: reply `/hive decision <what to change>` naming the change to make; the hive's fixer runs again with it.",
		},
	}
}

// supersedableDirection reports whether a later approval of its head may
// supersede req (supersedeDirection): a `/hive decision` direction (the "Let
// hive decide" delegate's, or a person's) or a CHANGES_REQUESTED review,
// which only the same reviewer's later approval replaces. A hand-applied
// stage label is never superseded here.
func supersedableDirection(req review.HumanChangeRequest) bool {
	return !req.IsApproval() && (req.Source == review.HumanChangeRequestSourceDecision || req.Source == review.HumanChangeRequestSourceReview) && strings.TrimSpace(req.Actor) != ""
}

// supersedeDirection records the trusted approval that supersedes
// direction, a direction standing on o's head, and returns it as the head's
// decision.
//
//   - A "Let hive decide" direction (Delegated) is the hive's own, never a
//     maintainer's change request (hivecommons/hive#15063): any trusted
//     merger's approval of the head after it was recorded supersedes it
//     (laterTrustedApproval, the self lane's rule for a body-only fix), so
//     the head is approved, not waiting on a commit that a PR-body edit
//     never brings.
//   - A direction a person gave is theirs: only that same person's later
//     approval of the head supersedes it (laterTrustedApprovalBy), timed
//     from when they typed it (CommentedAt) when that is known. Their latest
//     answer on the head wins (hivecommons/hive#22855: an "Accept as is"
//     decision read as changes requested, then the same maintainer's
//     APPROVED review of that head, left the PR at fixing). Another
//     merger's approval does not overrule it.
//
// A person's standing CHANGES_REQUESTED review is theirs, not the
// direction's: one on the head, or carried onto it over the hive's own base
// merge (carriedTrustedHumanChangesRequested), keeps the head blocked, and
// the direction stands beside it as before; so does a review list or
// base-refresh proof that could not be read. The change-request reads run
// only once an approval qualifies.
func (c *Engine) supersedeDirection(ctx context.Context, o stageObservation, direction review.HumanChangeRequest) (review.HumanChangeRequest, bool) {
	var approval *gh.PullRequestReview
	var ok bool
	if direction.Delegated {
		approval, ok = c.laterTrustedApproval(ctx, o.Owner, o.Repo, o.Number, o.HeadSHA, direction.RecordedAt)
	} else {
		after := direction.RecordedAt
		if !direction.CommentedAt.IsZero() {
			after = direction.CommentedAt
		}
		approval, ok = c.laterTrustedApprovalBy(ctx, o.Owner, o.Repo, o.Number, o.HeadSHA, after, direction.Actor)
	}
	if !ok {
		return review.HumanChangeRequest{}, false
	}
	reviews, read := c.standingTrustedHumanReviewsRead(ctx, o.Owner, o.Repo, o.Number)
	if !read || newestReviewOnHead(reviews, "CHANGES_REQUESTED", o.HeadSHA) != nil {
		return review.HumanChangeRequest{}, false
	}
	if _, _, carried, definite := c.carriedTrustedHumanChangesRequested(ctx, o.Owner, o.Repo, o.Number, o.HeadSHA, reviews); carried || !definite {
		return review.HumanChangeRequest{}, false
	}
	req, ok := c.recordTrustedApproval(o.Owner, o.Repo, o.Number, o.HeadSHA, approval, &direction)
	if ok {
		c.info("stage labels: direction superseded by a later trusted approval", "repo", o.Owner+"/"+o.Repo, "pr", o.Number, "head", o.HeadSHA, "delegated", direction.Delegated, "direction_by", direction.Actor, "recorded_at", direction.RecordedAt, "approved_by", req.Actor, "approved_at", req.RecordedAt)
	}
	return req, ok
}

// dropSupersededDirection takes off o what the lanes read from direction
// before approval superseded it on o's head: the change requester they
// noted for its actor and the changes_requested answer folded into the
// verdict. A requester other than the direction's actor came from somewhere
// else (a review, a returned stage label) and stays. The approval is noted
// in their place.
func dropSupersededDirection(o *stageObservation, direction, approval review.HumanChangeRequest) {
	actor := strings.TrimPrefix(strings.TrimSpace(direction.Actor), "@")
	requester := strings.TrimPrefix(strings.TrimSpace(o.Detail.HumanChangeRequester), "@")
	if o.Detail.HumanChangeRequestHead == o.HeadSHA && actor != "" && strings.EqualFold(requester, actor) {
		o.Detail.HumanChangeRequester, o.Detail.HumanChangeRequestHead = "", ""
	}
	if v := o.Detail.Verdict; v.DecisionAnswered && v.DecisionAnsweredHead == o.HeadSHA && v.DecisionDirective != review.DecisionDirectiveApprove {
		// The fold below re-answers the verdict with the approval.
		o.Detail.Verdict.DecisionAnswered = false
	}
	if login := strings.TrimSpace(approval.Actor); login != "" && o.Detail.HumanApprovalHead != o.HeadSHA {
		o.Detail.HumanApprover, o.Detail.HumanApprovalHead = login, o.HeadSHA
	}
}

// dropRevokedApproval is dropSupersededDirection the other way round: the
// lanes read approval, now dismissed, as the head's answer, so o loses the
// approver they noted for its reviewer and the approve answer folded into
// the verdict, and the fold re-answers it with the direction that stands.
func dropRevokedApproval(o *stageObservation, approval review.HumanChangeRequest) {
	actor := strings.TrimSpace(approval.Actor)
	if actor == "" {
		return
	}
	if o.Detail.HumanApprovalHead == o.HeadSHA && strings.EqualFold(strings.TrimSpace(o.Detail.HumanApprover), actor) {
		o.Detail.HumanApprover, o.Detail.HumanApprovalHead = "", ""
	}
	if v := o.Detail.Verdict; v.DecisionAnswered && v.DecisionAnsweredHead == o.HeadSHA && v.DecisionDirective == review.DecisionDirectiveApprove && strings.EqualFold(v.DecisionAnsweredBy, actor) {
		o.Detail.Verdict.DecisionAnswered = false
	}
}

// noteStageRole records the author's admission tier as the lane computed
// it. Lanes disagree by design (the contributor lane reports "untrusted"
// for a maintainer with no registry profile), so tiers merge by precedence
// rather than last-writer-wins (#12490).
func (c *Engine) noteStageRole(owner, repo string, number int, r stagelabels.Role) {
	if !c.stagePolicy().Enabled || r == stagelabels.RoleNone {
		return
	}
	key := stageKey(owner, repo, number)
	tracker := c.stageTrackerOrShared()
	// note runs the function under the tracker's lock.
	tracker.note(key, func(d *stageDetail) {
		d.Role = d.Role.Merge(r)
		if r != stagelabels.RoleTrusted {
			delete(tracker.carriedTrust, key)
			return
		}
		if tracker.carriedTrust == nil {
			tracker.carriedTrust = map[string]bool{}
		}
		tracker.carriedTrust[key] = true
	})
}

// trustedAuthorMergesEntry is the trusted-author lane's last word on a PR:
// it admitted head while its review gate did not enforce, so a reviewer's
// requires_human verdict does not stop the merge. holdLabel is the label
// that does (TrustedAuthorPolicy.HoldLabel).
type trustedAuthorMergesEntry struct {
	head      string
	at        time.Time
	holdLabel string
}

// noteStageTrustedAuthorMerges records that the trusted-author lane admitted
// head and will merge it over a requires_human verdict: the lane holds on
// the verdict only when its review gate enforces (mergeReviewGate), and an
// observe-only pass merges nothing. An empty head, or a gate that enforces,
// clears the note. The 085 comment reads it so it does not say the PR will
// not merge unattended (hivecommons/hive#19421).
func (c *Engine) noteStageTrustedAuthorMerges(owner, repo string, number int, head, holdLabel string) {
	if !c.stagePolicy().Enabled {
		return
	}
	head = strings.TrimSpace(head)
	gate := c.currentReviewGate()
	merges := head != "" && !c.observeOnly && (gate == nil || gate.effectiveMode() != ReviewGateModeEnforce)
	at := time.Now()
	if c.now != nil {
		at = c.now()
	}
	t := c.stageTrackerOrShared()
	key := stageKey(owner, repo, number)
	t.mu.Lock()
	defer t.mu.Unlock()
	if !merges {
		delete(t.trustedAuthorMerges, key)
		return
	}
	if t.trustedAuthorMerges == nil {
		t.trustedAuthorMerges = map[string]trustedAuthorMergesEntry{}
	}
	t.trustedAuthorMerges[key] = trustedAuthorMergesEntry{head: head, at: at, holdLabel: strings.TrimSpace(holdLabel)}
}

// stageTrustedAuthorMerges reads the note for head: ok when the lane's last
// evaluation, within stageOwnerAbsenceGrace, admitted this very head, and
// the label that stops the merge. A new head, or a lane that stopped
// evaluating the PR (trusted_authors switched off), reads as no note.
func stageTrustedAuthorMerges(t *StageTracker, key, head string, now time.Time) (string, bool) {
	if t == nil || strings.TrimSpace(head) == "" {
		return "", false
	}
	t.mu.Lock()
	entry, ok := t.trustedAuthorMerges[key]
	t.mu.Unlock()
	if !ok || entry.head != strings.TrimSpace(head) || now.Sub(entry.at) > stageOwnerAbsenceGrace {
		return "", false
	}
	return entry.holdLabel, true
}

// settleStageTrustedAuthorMerges writes the trusted-author lane's note once
// per evaluation, from its outcome: admitted is the head the lane admitted
// the author for ("" when it did not), and reason / err are what the
// evaluation returned. The note says the lane merges the head only when the
// evaluation merged it or stopped on a wait that still ends in its merge
// (trustedAuthorMergeWait); any other stop clears it. A lookup error says
// nothing new about the head, so the last note stands; so does a stop on a
// state the lane could not read this pass (trustedAuthorMergeUnread).
func (c *Engine) settleStageTrustedAuthorMerges(owner, repo string, number int, admitted, holdLabel, reason string, err error) {
	if err != nil || trustedAuthorMergeUnread(reason) {
		return
	}
	if reason != "" && !trustedAuthorMergeWait(reason) {
		admitted = ""
	}
	c.noteStageTrustedAuthorMerges(owner, repo, number, admitted, holdLabel)
}

// trustedAuthorMergeWait reports whether a trusted-author evaluation that
// stopped with reason still ends in the lane's merge of the head once the
// wait clears: CI pending or a required check not reported yet, a branch
// update (behind, base refresh), the native merge queue, a merge-train seat,
// a head that moved under the evaluation, or an integration capture. A
// conflict, red check, refused merge method or unsigned squash, release
// hold, fence, human-merge path, linked issue, freshness gate, known merge
// refusal or an enforcing review gate is not a wait: the lane will not merge
// the head as it stands.
func trustedAuthorMergeWait(reason string) bool {
	switch reason {
	case "behind", "check-pending", "status-pending", "head-changed-since-eval", integrationEligibilityCaptured:
		return true
	}
	for _, prefix := range []string{"required-check-pending:", cistatus.RequiredCheckMissingPrefix, cistatus.RequiredCheckMissingUnpublishedPrefix, "pending: ", basePreparationPrefix, prstage.AutoMergeReasonNativeQueued, prstage.MergeTrainReasonPrefix} {
		if strings.HasPrefix(reason, prefix) {
			return true
		}
	}
	return false
}

// trustedAuthorMergeUnread reports a stop on state the lane could not read
// this pass (the forge-state snapshot stale or not ready, the current-base
// check unanswered): like a lookup error it says nothing new about the head.
func trustedAuthorMergeUnread(reason string) bool {
	switch reason {
	case autoMergeReasonForgeStateStale, autoMergeReasonForgeStateNotReady, autoMergeReasonCurrentBaseCheck:
		return true
	}
	return false
}

// forgetStageTrustedAuthorMerges drops the trusted-author lane's notes for
// repo (owner/name), or every note when repo is "": the lane stopped
// evaluating those PRs (trusted_authors switched off, the repository left
// its list, or auto-merge is off for it), so nothing it said still holds.
func (c *Engine) forgetStageTrustedAuthorMerges(repo string) {
	t := c.stageTrackerOrShared()
	prefix := stagelabels.Key(repo, 0)
	prefix = prefix[:strings.LastIndex(prefix, "#")+1]
	t.mu.Lock()
	defer t.mu.Unlock()
	for key := range t.trustedAuthorMerges {
		if repo == "" || strings.HasPrefix(key, prefix) {
			delete(t.trustedAuthorMerges, key)
		}
	}
}

// noteStageRedChecks records the red non-required checks the CI gate
// skipped on head, replacing any earlier note (a later evaluation of the
// same or a newer head is the fresher rollup).
func (c *Engine) noteStageRedChecks(owner, repo string, number int, head string, names []string) {
	if !c.stagePolicy().Enabled {
		return
	}
	c.stageTrackerOrShared().note(stageKey(owner, repo, number), func(d *stageDetail) {
		d.RedChecks, d.RedChecksHead = append([]string(nil), names...), head
	})
}

// noteStagePR records what a lane's deep PullRequests.Get learned that the
// list payload lacks: the comment count, which feeds the quiet clock behind
// stage/stalled. Neither payload carries a commit or comment timestamp, so
// activity is dated by the cycle that first observes it (Activity.At zero).
func (c *Engine) noteStagePR(owner, repo string, number int, pr *gh.PullRequest) {
	if !c.stagePolicy().Enabled || pr == nil {
		return
	}
	comments := pr.GetComments() + pr.GetReviewComments()
	mergeableState := strings.ToLower(strings.TrimSpace(pr.GetMergeableState()))
	head := strings.TrimSpace(pr.GetHead().GetSHA())
	c.stageTrackerOrShared().note(stageKey(owner, repo, number), func(d *stageDetail) {
		// A fresh fetch already includes any comment credited before it.
		d.Comments, d.CommentsKnown, d.OwnComments = comments, true, 0
		if head != "" {
			d.MergeableState, d.MergeableStateHead = mergeableState, head
		}
	})
}

// noteStageReviews records the review submissions a lane's ListReviews walk
// saw on the PR, minus the hive app's own (queue approvals, reviewer
// verdicts). A body-only Approve or Request-changes from a maintainer adds
// nothing to the comment counts, so this is how it reaches the quiet clock.
func (c *Engine) noteStageReviews(owner, repo string, number int, reviews []*gh.PullRequestReview) {
	if !c.stagePolicy().Enabled {
		return
	}
	n := 0
	for _, r := range reviews {
		if r != nil && !c.isHiveAppReviewAuthor(r) {
			n++
		}
	}
	standing := c.standingChangeRequests(reviews)
	c.stageTrackerOrShared().note(stageKey(owner, repo, number), func(d *stageDetail) {
		d.Reviews, d.ReviewsKnown = n, true
		d.StandingChangeRequests = standing
	})
}

// standingChangeRequests returns the people whose latest opinionated review
// in reviews (APPROVED, CHANGES_REQUESTED or DISMISSED, in list order) is
// CHANGES_REQUESTED, on any commit, oldest first. The hive app and bot
// logins are left out.
func (c *Engine) standingChangeRequests(reviews []*gh.PullRequestReview) []prstage.ChangeRequestRef {
	latest := map[string]*gh.PullRequestReview{}
	for _, r := range reviews {
		if r == nil {
			continue
		}
		login := strings.ToLower(strings.TrimSpace(hgithub.SafeGetLogin(r.GetUser())))
		if login == "" || strings.HasSuffix(login, "[bot]") || c.isHiveAppReviewAuthor(r) {
			continue
		}
		switch strings.ToUpper(strings.TrimSpace(r.GetState())) {
		case "APPROVED", "CHANGES_REQUESTED", "DISMISSED":
			latest[login] = r
		}
	}
	var out []prstage.ChangeRequestRef
	for _, r := range latest {
		if !strings.EqualFold(strings.TrimSpace(r.GetState()), "CHANGES_REQUESTED") {
			continue
		}
		out = append(out, prstage.ChangeRequestRef{
			Login:       strings.TrimSpace(hgithub.SafeGetLogin(r.GetUser())),
			CommitID:    strings.TrimSpace(r.GetCommitID()),
			SubmittedAt: r.GetSubmittedAt().Time,
			URL:         strings.TrimSpace(r.GetHTMLURL()),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].SubmittedAt.Equal(out[j].SubmittedAt) {
			return out[i].SubmittedAt.Before(out[j].SubmittedAt)
		}
		return strings.ToLower(out[i].Login) < strings.ToLower(out[j].Login)
	})
	return out
}

// noteOwnStageComment records that this engine posted a comment on the PR
// outside ApplyStageLabels (takeover notice, ok-to-test command, stale-approval
// or hold-release note), so the next observed comment count does not read
// as outside activity and restart the quiet clock. When a lane already
// fetched the PR this cycle the credit goes on that observation (the fetch
// preceded the comment, and ApplyStageLabels stores the observed count as
// is); otherwise it goes on the store's last count. Comments from other
// hive processes (the reviewer swarm's review comments) are not visible
// here and still count as activity: the stall is then later, never earlier.
func (c *Engine) noteOwnStageComment(owner, repo string, number int) {
	if !c.stagePolicy().Enabled {
		return
	}
	key := stageKey(owner, repo, number)
	if c.stageTrackerOrShared().creditOwnComment(key) {
		return
	}
	c.stageStoreOrShared().CountOwnComments(key, 1)
}

// stageReasonSkipsContributorReview reports admission failures that stop the
// contributor lane before it requests a reviewer verdict. A person must clear
// admission before a missing verdict can mean the hive owes a review.
func stageReasonSkipsContributorReview(reason string) bool {
	switch reason {
	case contributorLaneReasonNoClaim, contributorLaneReasonNoLinkedIssue, contributorLaneReasonClaimUnverified,
		contributorLaneReasonClaimAuthor, contributorLaneReasonClaimOtherHive, contributorLaneReasonClaimTier,
		contributorLaneReasonAuthorAssociation:
		return true
	}
	return false
}

// stageActivity derives this cycle's outside-activity view of a PR.
func stageActivity(obs stageObservation, stage stagelabels.Stage) stagelabels.Activity {
	a := stagelabels.Activity{Head: obs.HeadSHA, Comments: -1, Reviews: -1}
	if obs.Detail.CommentsKnown {
		a.Comments, a.OwnComments = obs.Detail.Comments, obs.Detail.OwnComments
	}
	if obs.Detail.ReviewsKnown {
		a.Reviews = obs.Detail.Reviews
	}
	verdict := "verdict:?"
	if obs.Detail.VerdictKnown {
		verdict = "verdict:" + obs.Detail.Verdict.Verdict
	}
	ci := classifyCIReason(obs.Reason)
	labels := make([]string, 0, len(obs.Labels))
	for _, l := range obs.Labels {
		if stagelabels.Owned(l) || strings.HasPrefix(strings.ToLower(l), "hive/") || strings.HasPrefix(strings.ToLower(l), hgithub.ReviewPriorityLabelPrefix) {
			continue
		}
		labels = append(labels, strings.ToLower(l))
	}
	sort.Strings(labels)
	a.Digest = verdict + "|ci:" + ci.String() + "|" + strings.Join(labels, ",")
	// Checks still running, or a review-pending head with no reviewer
	// verdict yet, is waiting on the hive, not on a person. A contributor PR
	// the lane skipped for an admission failure gets no verdict until the
	// contributor or a maintainer acts, so the missing verdict alone does
	// not make it wait on the hive (ApplyStageLabels still honours the
	// head's running checks from the human route's digest).
	a.WaitingOnHive = ci == ciReasonPending || stageReasonWaitsOnHive(obs.Reason) ||
		(stage == stagelabels.ReviewPending && !stageReasonSkipsContributorReview(obs.Reason) &&
			!(obs.Detail.VerdictKnown && obs.Detail.Verdict.Verdict != ""))
	return a
}

// noteStageDCOGate records whether the CI gate saw a DCO context for head
// (hivecommons/hive#12542): in the required-check set or reported on the
// head by the DCO App / Prow's plugin. It is the detected "this repo
// enforces DCO" signal; a head without one is not routed to 072 for a
// missing sign-off unless config says the repo requires it. It also records
// whether the `Sign-off survives the squash` check is among them, which only
// the sign-off attribution notes read.
func (c *Engine) noteStageDCOGate(owner, repo string, number int, head string, required map[string]bool, observed map[string]bool) {
	if !c.stagePolicy().Enabled || number <= 0 {
		return
	}
	gate, squashGate := dcoGateContexts(required, observed)
	c.stageTrackerOrShared().note(stageKey(owner, repo, number), func(d *stageDetail) {
		d.DCOGate, d.DCOGateHead, d.SquashSignoffGate = gate, head, squashGate
	})
}

// stageRepoFullName is obs's repository as "owner/repo", the form per-repo
// policy lists are keyed on (the dashboard stores auto_merge.squash_only that
// way). Display is the sweep's display name, which is the bare repo name in a
// single-org hive, so matching policy on it missed every owner/repo entry:
// squash_only never applied and projectbluefin/utah#1005 was elected a merge
// commit its repository refuses.
func stageRepoFullName(obs stageObservation) string {
	if obs.Owner != "" && obs.Repo != "" {
		return obs.Owner + "/" + obs.Repo
	}
	return obs.Display
}

// dcoRequired reports whether a missing sign-off may route obs to 072: the
// per-repo override when configured, else the detected gate for this head.
func dcoRequired(policy StageLabelPolicy, obs stageObservation) bool {
	if policy.DCORequired != nil {
		if required, ok := policy.DCORequired(stageRepoFullName(obs)); ok {
			return required
		}
	}
	return obs.Detail.DCOGate && (obs.Detail.DCOGateHead == "" || obs.HeadSHA == "" || obs.Detail.DCOGateHead == obs.HeadSHA)
}

type stageVerdict = prstage.Verdict
type ciReasonKind = stageengine.CIReasonKind

const (
	stageRankNone                   = prstage.RankNone
	stageRankRole                   = prstage.RankRole
	stageRankAdmission              = prstage.RankAdmission
	stageRankOwned                  = prstage.RankOwned
	ciReasonNone                    = stageengine.CIReasonNone
	ciReasonPending                 = stageengine.CIReasonPending
	ciReasonRed                     = stageengine.CIReasonRed
	stageReasonVerdictRequiresHuman = stageengine.StageReasonVerdictRequiresHuman
	stageReasonDecisionRequested    = stageengine.StageReasonDecisionRequested
	stageReasonDecisionAnswered     = stageengine.StageReasonDecisionAnswered
)

func classifyCIReason(reason string) ciReasonKind    { return stageengine.ClassifyCIReason(reason) }
func normalizeStageDetail(d stageDetail) stageDetail { return stageengine.NormalizeStageDetail(d) }
func verdictBlocks(d stageDetail) bool               { return stageengine.VerdictBlocks(d) }
func verdictNeedsHuman(d stageDetail) bool           { return stageengine.VerdictNeedsHuman(d) }
func trustedHumanChangeRequested(d stageDetail, head string) bool {
	return stageengine.TrustedHumanChangeRequested(d, head)
}
func fixingStage(o stageObservation) stagelabels.Stage { return stageengine.FixingStage(o) }
func classifyStage(o stageObservation) stageVerdict    { return stageengine.ClassifyStage(o) }
func preserveNormalizedFixingStage(prev stagelabels.Record, hadPrev bool, obs stageObservation, verdict stageVerdict) (stageVerdict, bool) {
	return stageengine.PreserveNormalizedFixingStage(prev, hadPrev, obs, verdict)
}
func preserveNeedsDecisionOnSameHead(prev stagelabels.Record, hadPrev bool, obs stageObservation, verdict stageVerdict) (stageVerdict, bool) {
	return stageengine.PreserveNeedsDecisionOnSameHead(prev, hadPrev, obs, verdict)
}
func hasLabelFold(labels []string, want string) bool { return stageengine.HasLabelFold(labels, want) }
func resolveStage(list []stageObservation) (stageVerdict, stagelabels.Role, stageObservation) {
	return stageengine.ResolveStage(list)
}

// stageEntryRungEligible reports whether a pull request no lane has an
// opinion about is a never-staged item the pass may place on the ladder's
// entry rung (stageengine.entryRungPRDecision is the rule; this is the cheap
// precondition that keeps an ineligible PR out of the batch, so the pass
// does not pay the reconciler's fresh read for it).
//
// It refuses an item that is already staged (a stage/* label, or a record in
// the store: the pass must never churn a stage a lane set), deliberately held
// (the hold is the reason it is not staged, and the board narrates the hold
// rather than the stage pass), a draft (a draft has no stage of its own and
// the deriver abstains on it), and one already merged.
//
// It is deliberately cheaper than the deriver, not equivalent to it: the
// deriver also refuses a PR whose lane did not evaluate the head this pass
// (mergeable-unknown, base-refresh merge guard) and reads the wider
// stagelabels.Holds park set. Such a PR passes here, reaches the reconciler
// batch and abstains there — no write, just the fresh read — so the two
// refusal sets disagree only in the safe, abstain direction.
func stageEntryRungEligible(obs stageObservation, store *stagelabels.Store, key string) bool {
	if obs.Merged || obs.Reason == approveUnholdReasonDraft {
		return false
	}
	if stagelabels.Current(obs.Labels) != stagelabels.None {
		return false
	}
	if store != nil {
		if _, ok := store.Get(key); ok {
			return false
		}
	}
	return wornHoldLabel(obs.Labels) == ""
}

// stageAuthorKind decides who wrote the PR from the observation and the
// engine's own identity. Labels the same pass is about to strip as strays
// (agent/<lane> on a PR the App did not author, #12545) are excluded first,
// so a mis-stamped human PR is never read as author/hive for a cycle.
//
// relayKnown is extra evidence the caller already holds (a live presence
// source saying the author runs a registered relay here); it ORs with the
// policy's RelayKnown hook.
func (c *Engine) stageAuthorKind(obs stageObservation, policy StageLabelPolicy, relayKnown bool) authorkind.Kind {
	kind, _ := c.stageAuthorKindRule(obs, policy, relayKnown)
	return kind
}

// stageAuthorKindRule is stageAuthorKind with the authorkind rule that
// decided it (authorkind.Explain), so the pass can tell a kind read from
// the PR itself from one only the contributor registry supplied.
func (c *Engine) stageAuthorKindRule(obs stageObservation, policy StageLabelPolicy, relayKnown bool) (authorkind.Kind, string) {
	appLogin := c.transport.AppBotLogin()
	stray := strayOwnershipLabels(obs.Labels, obs.Author, appLogin, policy.HiveID)
	labels := obs.Labels
	if len(stray) > 0 {
		isStray := map[string]bool{}
		for _, l := range stray {
			isStray[l] = true
		}
		labels = make([]string, 0, len(obs.Labels))
		for _, l := range obs.Labels {
			if !isStray[strings.TrimSpace(l)] {
				labels = append(labels, l)
			}
		}
	}
	in := authorkind.Input{Author: obs.Author, AppLogin: appLogin, HiveID: policy.HiveID, Labels: labels, Body: obs.Body, RelayKnown: relayKnown, PRURL: obs.URL}
	if !in.RelayKnown && policy.RelayKnown != nil && obs.Author != "" {
		in.RelayKnown = policy.RelayKnown(obs.Author)
	}
	kind, rule := authorkind.Explain(in)
	c.debug("stage labels: author kind", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "kind", kind.String(), "rule", rule)
	return kind, rule
}

// headChecksGreen reports whether the head's check digest (headChecks, the
// one the human route reads) is known and reports checks, none of them
// red, pending or missing, with no failing DCO context: the evidence on
// which the human route would park an approved fork-workflow-update at 085
// for the decision cause alone.
func (c *Engine) headChecksGreen(ctx context.Context, tracker *StageTracker, key string, obs stageObservation, now time.Time) bool {
	summary, known := c.headChecks(ctx, tracker, key, obs, now)
	return known && summary.Total > 0 && len(summary.Red) == 0 && summary.Pending == 0 && len(summary.MissingRequired) == 0 && summary.DCO >= 0
}

// authorUpdateLapsed reports whether head, sent back to its agent author at
// 072 for a branch update the App could not push, has spent the 072 dwell
// there with no fork escalation armed. When the adoption pass declined
// the fork and the author was nudged on this head, escalateUnadoptableFork
// hands the PR on after the same dwell with its own note, so this fallback
// stands aside. A zero 072 dwell (never stalled) still ends: the stage
// table's dwell applies, so the PR never waits on its author forever.
func authorUpdateLapsed(rec stagelabels.Record, head string, policy StageLabelPolicy, now time.Time) bool {
	since := rec.AuthorUpdateOwedSince(head)
	if since.IsZero() {
		return false
	}
	wait := stagelabels.Dwell(stagelabels.ReturnedToContributor, policy.Dwell)
	if wait > 0 && rec.ForkRehomeRefused(head) && !rec.AdoptionLive(head) && rec.TakeoverClock().Head == head && !rec.TakeoverClock().Since.IsZero() {
		return false
	}
	if wait <= 0 {
		wait = stagelabels.ReturnedToContributor.Dwell()
	}
	return wait > 0 && !now.Before(since.Add(wait))
}

// missingStageLanes names the lanes that evaluate every PR of displayRepo
// under the live policies but have no observation in list. A weak opinion
// (an admission reason: "this lane cannot vouch for the author") is only
// actionable once every such lane has spoken — the lane that can vouch may
// simply not be in this drain.
//
// Two drivers run the lanes against one process-wide tracker: the engine's
// own ticker (StartSelfAuthoredAutoMergeSweep) and the main loop's queued
// sweep (cmd/hive runAutoMergeSweepIfDue). When one driver's
// ApplyStageLabels lands while the other is mid-sweep, a PR's observations
// are split across two drains, and the second drain holds only the
// contributor lane's `no-claim` for a maintainer the trusted-author lane
// admitted a minute earlier: the PR was written to 090 and flipped back
// on the next pass. Seen on the hive spoke for
// every maintainer PR; the fix is to treat an incomplete drain as no
// opinion rather than to trust the weak one.
//
// A repo an owner switched off at L6 is no exception: every lane observes
// it in an observe-only pass (automerge_observe_only.go), so the same lanes
// must have spoken before a weak opinion there is acted on.
//
// Whether there are lanes to wait for is asked of every driver, not of this
// engine alone (repoLanesEvaluate). The governor's sweep reads the switch
// from its configuration snapshot and the hive's config, and treats a repo
// as on only while both say on. Just after an owner switches a repo on, the
// snapshot still says off: the governor's lanes skip the repo, and it is not
// switched off in the hive's config, so it gets no observe-only pass either.
// The engine loop's lanes are already evaluating it into the same tracker,
// so a governor drain that lands mid engine-loop sweep could hold only the
// contributor lane's `no-claim`, the flap above. The stage pass therefore
// still waits for every lane there. A repo no driver's lanes reach has no
// lanes to wait for.
func (c *Engine) missingStageLanes(displayRepo string, list []stageObservation) []string {
	if c == nil || !c.repoLanesEvaluate(displayRepo) {
		return nil
	}
	seen := make(map[string]bool, len(list))
	for _, o := range list {
		seen[o.Lane] = true
	}
	var missing []string
	if c.currentTrustedAuthorPolicy().repoAllowed(displayRepo) && !seen[stageLaneTrusted] {
		missing = append(missing, stageLaneTrusted)
	}
	if c.currentContributorLanePolicy().repoAllowed(displayRepo) && !seen[stageLaneContributor] {
		missing = append(missing, stageLaneContributor)
	}
	return missing
}

// StageLabelResult summarises one ApplyStageLabels pass.
type StageLabelResult struct {
	Items    int
	Writes   int
	Comments int
	Skipped  int
	// Healed counts PRs found carrying more than one stage label.
	Healed int
	// HiveHeld counts PRs past their stage's dwell while waiting on the
	// hive (checks running, reviewer verdict pending). They never get
	// stage/stalled — the author is not the holder — so the signal is this
	// count and a warn log per PR, for the reviewer lane to act on
	// (hivecommons/hive#12534, specimen #12417).
	HiveHeld int
	// ClosedSuperseded counts hive-authored PRs the pass closed as
	// superseded instead of parking them on a person (hivecommons/hive#15208).
	ClosedSuperseded int
}

// oneRuleEnforced reports decisions.one_rule.mode: enforce, as the transport
// reads it.
func (c *Engine) oneRuleEnforced() bool {
	t, ok := c.transport.(interface{ OneRuleMode() string })
	return ok && t.OneRuleMode() == config.OneRuleModeEnforce
}

// ApplyStageLabels reconciles the stage/role/author/health labels for every PR
// observed since the last pass and persists stage timing. It is the single
// write point for the families; lanes only record.
func (c *Engine) ApplyStageLabels(ctx context.Context) (StageLabelResult, error) {
	var result StageLabelResult
	policy := c.stagePolicy()
	tracker := c.stageTrackerOrShared()
	if !policy.Enabled {
		// No stage pass runs with governor.labels.stage off, so the store is
		// never observed and no pr_stage_changed fires from this path.
		tracker.drain()
		return result, nil
	}
	if !c.ready() {
		return result, hgithub.ErrNoGitHubClient
	}
	store := c.stageStoreOrShared()
	reconciler, err := c.stageReconciler(store)
	if err != nil {
		tracker.drain()
		return result, err
	}
	ctx = hgithub.WithRESTCaller(ctx, stageRESTCaller)
	c.observeWorkflowModelPRs(ctx, tracker)
	now := c.now()
	var firstErr error
	var pending []prStagePending
	oneRule := c.oneRuleEnforced()
	for _, list := range tracker.drain() {
		if len(list) == 0 {
			continue
		}
		result.Items++
		if c.archivedWrite(list[0].Owner+"/"+list[0].Repo, nil) {
			result.Skipped++
			continue
		}
		c.foldHumanReturnLabel(ctx, store, list)
		c.foldObserveOnlyVerdict(list)
		c.foldLaneNotedVerdict(list)
		revokedApprovals := c.foldRecordedDecision(ctx, list)
		c.foldAuthorReplyApproval(ctx, store, list)
		c.foldHeadApproval(ctx, tracker, list, revokedApprovals, now)
		c.foldForkGuard(ctx, tracker, store, list, now)
		c.foldBaseRed(ctx, tracker, list, now)
		if oneRule {
			for i := range list {
				list[i].OneRuleEnforced = true
			}
		}
		verdict, role, obs := resolveStage(list)
		key := stageKey(obs.Owner, obs.Repo, obs.Number)
		if policy.HeldWorkflowRuns != nil && obs.HeldWorkflowRuns == nil && obs.HeadSHA != "" &&
			!verdict.Terminal && (verdict.Stage == stagelabels.ReviewPending || verdict.Stage == stagelabels.Reviewed || verdict.Stage == stagelabels.ReadyForHumanMerge) &&
			stagelabels.Current(obs.Labels) == stagelabels.NeedsDecision {
			// Neither a missing check nor a lane that stopped at another gate
			// is evidence that approval is no longer needed. Keep both the
			// label and the recorded held-run reason until the CI index has an
			// answer for this head (#23476). The lane's reason does not matter:
			// an admission reason (`contributor-lane:no-claim`) arrives here as
			// a 090 candidate and is refined to 050 or 060 only below, so a
			// restart dropped the park (hivecommons/hive#26877).
			if prev, ok := store.Get(key); ok && prev.Stage == stagelabels.NeedsDecision &&
				strings.EqualFold(prev.ActivityHead, obs.HeadSHA) && strings.HasPrefix(prev.Reason, prstage.WorkflowRunsHeldPrefix) {
				result.Skipped++
				continue
			}
		}
		if verdict.Rank == stageRankNone && c.workflowDerivesPRs(obs.Owner, obs.Repo) {
			// No lane has a built-in opinion (every one handed the PR
			// off, or only the workflow lane listed it), but the bound
			// model's rules derive PR state from the facts alone: the PR
			// goes to the reconciler with no built-in stage, as a draft
			// does, and the model writes its state's stage and whose-turn
			// labels (hivecommons/hive#19768).
			verdict = stageVerdict{Stage: stagelabels.None, Rank: stageRankOwned}
		}
		if verdict.Rank == stageRankNone {
			if !stageEntryRungEligible(obs, store, key) {
				c.repointStrandedQueue(ctx, store, key, obs)
				result.Skipped++
				continue
			}
			// No lane has an opinion about a pull request that has never
			// been staged. The pass still holds the facts that place it on
			// the ladder's entry rung, so it goes to the reconciler with no
			// built-in stage (as the workflow-model and draft paths do) and
			// the deriver places it from those facts
			// (stageengine.entryRungPRDecision). Skipping it here left a
			// newly opened PR with no stage and no board column until a
			// later pass happened to form a lane opinion
			// (hivecommons/hive#25848).
			verdict = stageVerdict{Stage: stagelabels.None, Rank: stageRankOwned}
		}
		if verdict.Rank < stageRankOwned && !verdict.Terminal {
			if missing := c.missingStageLanes(obs.Display, list); len(missing) > 0 {
				c.debug("stage labels: weak opinion deferred until every lane reports", "repo", obs.Display, "pr", obs.Number, "stage", verdict.Stage.String(), "lane", obs.Lane, "missing", missing)
				result.Skipped++
				continue
			}
		}
		// An approved, otherwise-ready PR whose only red is a required check
		// GitHub concluded `cancelled`/`stale` has nobody to fix it: re-run
		// the workflows and record the wait as `check-cancelled:rerun`
		// (CI pending), so the PR stays at 060 progressing instead of going
		// to 07x for a check no one failed (hivecommons/forager#145).
		// The same for a head a worker found nothing to change on, for an
		// optional run that timed out, and for an optional run that ended
		// `failure` only because GitHub never gave its jobs a runner, where
		// auto_merge.ci_rerun is on; and a required check no run on the
		// head produces is named (automerge_unattended_ci_rerun.go).
		rewritten, ciRerunParked := c.rerunCancelledRequiredCheck(ctx, &obs, verdict), ""
		if !rewritten {
			rewritten, ciRerunParked = c.rerunUnattendedCI(ctx, &obs, verdict)
		}
		if rewritten || c.nameUnreportedRequiredCheck(ctx, &obs, verdict) {
			for i := range list {
				if sameStageRef(list[i], obs) {
					list[i].Reason = obs.Reason
					list[i].LaneReason = obs.Reason
				}
			}
			verdict, role, obs = resolveStage(list)
		}
		kind, kindRule := c.stageAuthorKindRule(obs, policy, false)
		obs.AuthorKind = kind
		// pass is what this pass learns past resolveStage; it rides on the
		// Facts so the engine's DerivePR reproduces the stage written here.
		pass := &stageengine.PRPassFacts{
			AuthorIsApp:          normalizeBotLogin(obs.Author) == normalizeBotLogin(c.transport.AppBotLogin()),
			SentinelAlert:        c.sentinelLabelPresent(obs.Labels),
			AuthorKindByRegistry: kind == authorkind.Clanker && kindRule == authorkind.RuleRegistry,
		}
		if !obs.Draft {
			store.EndDraftTakeover(key)
		}
		// The record this pass starts from; the split reads it to keep an
		// agent's 072 on a pass that lost the head's verdict.
		prevRec, hadPrev := store.Get(key)
		// adoptionYielded: a live adoption gave way to the author's turn a
		// person gave this head (adoptionEscape.AuthorsTurn); the post-write
		// re-stage must not pin it back to 074.
		adoptionYielded := false
		if hadPrev {
			pass.Prior = &stageengine.PriorStage{Stage: prevRec.Stage, Reason: prevRec.Reason, ActivityHead: prevRec.ActivityHead, AdmittedHead: prevRec.AdmittedHead, AuthorUpdateOwedHead: prevRec.AuthorUpdateOwedHead}
		}
		if !verdict.Terminal && verdict.Stage == stagelabels.NeedsDecision && obs.Reason == autoMergeReasonForkWorkflowUpdate && kind == authorkind.Clanker && obs.Lane != stageLaneSelf {
			// The agent route needs a green head; the digest is the one the
			// human route reads for the same PR (cached per head).
			pass.HeadChecksGreen = c.headChecksGreen(ctx, tracker, key, obs, now)
		}
		var draftAuthorOnline bool
		pass.DraftTakeover, draftAuthorOnline = c.draftTakeover(ctx, obs, pass, prevRec, policy, now)
		// classifyStage ran before the author kind was known: split the
		// author-blocked outcome by kind now (human 071 / clanker 072), and
		// send an agent author's approved, green fork-workflow-update back to
		// it (072).
		verdict = stageengine.SplitByAuthorKind(verdict, obs, pass)
		current, hadCurrent := store.Get(key)
		owner, ownerKnown := tracker.owner(key)
		if stageOwnerHolds(owner, ownerKnown, list, obs, verdict, current.Stage, hadCurrent, now) {
			c.debug("stage labels: owning lane did not report this pass; stage kept", "repo", obs.Display, "pr", obs.Number, "stage", current.Stage.String(), "owner_lane", owner.Lane, "lane", obs.Lane, "wanted", verdict.Stage.String())
			result.Skipped++
			continue
		}
		obs.LaneReason = obs.Reason
		if verdict.Reason != "" {
			obs.Reason = verdict.Reason
		}
		// An agent author owes the branch update GitHub refused the App on
		// its fork; the clock is kept below once the record exists.
		authorUpdateOwed := stageengine.AuthorUpdateOwed(verdict)
		if authorUpdateOwed && hadPrev && authorUpdateLapsed(prevRec, obs.HeadSHA, policy, now) {
			// Nobody pushed the update on this head for the 072 dwell spent
			// at 072, and no fork escalation is armed to hand it on
			// (adoption or the nudge off, maintainer_policy, a person's
			// claim): it goes back to the 085 hand-off, routed by the
			// head's evidence like any fork-workflow-update.
			if prevRec.Stage == stagelabels.ReturnedToContributor && prevRec.Reason == autoMergeReasonForkWorkflowUpdate {
				// Logged once: on the pass that moves the stage off 072.
				c.info("stage labels: agent fork PR still owes the branch update past the 072 dwell; handing it to a person", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "owed_since", prevRec.AuthorUpdateOwedSince(obs.HeadSHA))
			}
			verdict = stageengine.AuthorUpdateLapsedStage()
			pass.AuthorUpdateLapsed = true
		}
		if replacement, ok := preserveNormalizedFixingStage(prevRec, hadPrev, obs, verdict); ok {
			verdict = replacement
			obs.Reason = replacement.Reason
		}
		fixer, fixerKnown := c.fixDispatchStatusFor(obs, pass, hadPrev && prevRec.AdoptedInPlace())
		var reauthored reauthorRecord
		pass.FixerExcluded = fixerKnown && fixer.Excluded()
		if replacement, ok := stageengine.PreserveStageOnStaleDecisionAnswer(prevRec, hadPrev, obs, verdict, pass.FixerExcluded); ok {
			verdict = replacement
			obs.Reason = replacement.Reason
		}
		if replacement, ok := preserveNeedsDecisionOnSameHead(prevRec, hadPrev, obs, verdict); ok {
			verdict = replacement
			obs.Reason = replacement.Reason
		}
		if !hasLabelFold(obs.Labels, hgithub.HumanMergePathLabel) {
			// No human-merge-path label any more: what the pin-only lift
			// logged for it is moot.
			tracker.forgetPinOnlyLiftLog(key)
		}
		if holdLabel := provenanceHoldLabel(obs.Labels); holdLabel != "" && !verdict.Terminal {
			// Who held it and why rides the row (hivecommons/hive#15020);
			// a reporter-trust hold the hive put on its own PR is lifted
			// here — the hive is the author, the reporter's trust is moot.
			// Only the gate's own decision-needed label is ever lifted: a
			// `hold` is a person's (or awaits the #18468 migration) and is
			// never removed by the hive.
			// The human-merge-path rule no longer holds a PR: it applies
			// hgithub.HumanMergePathLabel, handled below.
			prov, notice, _, err := c.holdProvenanceWithComments(ctx, obs.Owner, obs.Repo, obs.Number, holdLabel)
			if err != nil {
				c.debug("stage labels: hold provenance unreadable", "repo", obs.Display, "pr", obs.Number, "error", err)
			}
			hiveAuthored := pass.AuthorIsApp || obs.AuthorKind == authorkind.Hive
			if hiveAuthored && prov.SelfImposed() && prov.ReporterTrust() && strings.EqualFold(holdLabel, hgithub.DecisionNeededLabelName()) {
				released, err := c.releaseSelfImposedReporterTrustHold(ctx, obs, prov, notice)
				if err != nil {
					c.warn("stage labels: could not release self-imposed reporter-trust hold", "repo", obs.Display, "pr", obs.Number, "error", err)
					if firstErr == nil {
						firstErr = err
					}
				}
				if released {
					result.Comments++
					result.Skipped++
					store.ClearHold(key)
					continue
				}
			}
			obs.Hold = prov
		}
		// The human-merge-path label (hivecommons/hive#18468: the rule no
		// longer applies `hold`): every lane skips a PR wearing it
		// (auto_merge.human_merge_labels) before its gate re-checks the
		// files, so the label comes off here when the hive put it on and the
		// current head no longer touches a listed path, qualifies for the
		// pin-only exception, or carries a trusted merger's approval on a
		// repository that lets one release it. While it stays, the route
		// reads it as the human-merge-path rule rather than a breaking
		// change. A label a person put on is theirs: it reads as the
		// manual-merge rule it always was. A repository with no
		// human_merge_paths costs no read: the rule cannot have applied it.
		if hasLabelFold(obs.Labels, hgithub.HumanMergePathLabel) && !verdict.Terminal && len(c.currentHumanMergePaths(obs.Owner+"/"+obs.Repo)) > 0 {
			proven, pathComments, err := c.humanMergePathLabelProvenance(ctx, obs.Owner, obs.Repo, obs.Number)
			if err != nil {
				c.debug("stage labels: human-merge-path label provenance unreadable", "repo", obs.Display, "pr", obs.Number, "error", err)
			}
			if proven {
				prov := humanMergePathLabelHold()
				lifted, stale, err := c.liftStaleHumanMergePathHold(ctx, obs, prov, pathComments)
				if err != nil {
					c.warn("stage labels: could not remove human-merge-path label", "repo", obs.Display, "pr", obs.Number, "error", err)
					if firstErr == nil {
						firstErr = err
					}
				}
				if lifted {
					result.Comments++
					result.Skipped++
					continue
				}
				if !stale {
					// The head still touches the path: on a repository
					// that lets an owner's approval release it, an
					// approved head's label comes off here and the lanes
					// take the PR from the gate.
					released, err := c.releaseApprovedHumanMergePathHold(ctx, obs, prov)
					if err != nil {
						c.warn("stage labels: could not release approved human-merge-path label", "repo", obs.Display, "pr", obs.Number, "error", err)
						if firstErr == nil {
							firstErr = err
						}
					}
					if released {
						result.Comments++
						result.Skipped++
						continue
					}
					obs.HumanMergePathLabel = true
				}
			}
		}
		// Issue-closed beats the reviewer's verdict: a hive-authored PR
		// whose work a merged PR already delivered is closed here, not
		// parked at 085 for a person to say so, and not sent to 070 to
		// rebase a conflicting head onto it (hivecommons/hive#15208).
		if !verdict.Terminal && verdict.Reason != prstage.ReasonSupersessionPending &&
			supersededCheckWarranted(verdict, obs) &&
			c.closeSupersededBeforeHumanRoute(ctx, tracker, key, obs, pass, now) {
			store.Forget(key)
			// None: the PR left the ladder by closing, not a stage move.
			c.resolveNudge(ctx, prevRec, hadPrev, stagelabels.None, obs)
			result.ClosedSuperseded++
			result.Skipped++
			continue
		}
		var route stagelabels.Route
		if verdict.Human && !verdict.Terminal && verdict.Reason != prstage.ReasonSupersessionPending {
			var evidence stagelabels.Evidence
			route, evidence = c.routeHuman(ctx, tracker, key, obs, verdict.Stage, now)
			pass.Route = &evidence
			if keepStageWhileChecksUnreadable(prevRec, hadPrev, obs.HeadSHA, route, evidence) {
				c.debug("stage labels: stage kept while the head's checks are unreadable", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "stage", prevRec.Stage.String())
				result.Skipped++
				continue
			}
			if approver := evidence.HumanApprover; approver != "" && obs.HeadSHA != "" && obs.Detail.HumanApprovalHead != obs.HeadSHA {
				// The route read the approval no lane noted this pass
				// (headTrustedApproval): the steps below see it too.
				obs.Detail.HumanApprover, obs.Detail.HumanApprovalHead = approver, obs.HeadSHA
			}
			verdict.Stage = route.Stage
			if route.LaneReason != "" {
				obs.Reason = route.LaneReason
			}
			obs.Route = &route
		}
		var want stagelabels.Desired
		var tr stagelabels.Transition
		var mergeCommitStats *dcoStats
		// dcoRead is true once the commit check for this head was read (or
		// served from the cache) without error; it is what gates caching, not
		// the label state, which is reset below for informational no-dco and
		// is unknown for heads with nothing to sign.
		dcoRead := false
		if !verdict.Terminal && verdict.Stage != stagelabels.None && verdict.Reason != prstage.ReasonSupersessionPending {
			// The commit check is the one author-side gate decided here,
			// before CI or a verdict: an unsigned head goes straight back
			// to its author (hivecommons/hive#12542).
			var stats dcoStats
			if !obs.ForwardMerge {
				// A forward-merge lands as a merge commit carrying other
				// people's commits by design: nothing is squashed, and a
				// rebase to re-sign them would rewrite the source line
				// (hivecommons/hive#13635). The skip caches nothing: a
				// zero record for the head would be served back if the
				// same head later stopped matching.
				var err error
				stats, err = c.stageDCO(ctx, store, key, obs, policy)
				if err != nil {
					c.warn("stage labels: dco commit check failed", "repo", obs.Display, "pr", obs.Number, "error", err)
					if firstErr == nil {
						firstErr = err
					}
				}
				dcoRead = err == nil
			}
			obs.Detail.DCO = dcoState(stats.total, stats.unsigned)
			obs.Detail.DCOTotal = stats.total
			obs.Detail.FirstCommitAt = stats.firstCommitAt
			obs.Detail.DCOUnsigned = stats.unsigned
			obs.Detail.DCOUnsignedHive = stats.unsignedHive
			obs.Detail.DCOUnsignedOther = stats.unsignedOther
			obs.Detail.DCOSquashUnsafeHive = stats.squashUnsafeHive
			obs.Detail.DCOSquashUnsafeOther = stats.squashUnsafeOther
			obs.Detail.DCOMismatchedSignoff = stats.mismatchedSignoff
			obs.Detail.DCOHiveCommits = stats.hiveCommits
			obs.Detail.DCOHiveCommitsFirst = stats.hiveCommitsFirst
			want.DCO = obs.Detail.DCO
			if dcoRead && stats.squashUnsafeHive == 0 && stats.squashUnsafeOther == 0 {
				// Nothing a squash would misattribute: a head that no
				// longer needs the merge commit drops the label. A head
				// with another author's self-signed fixes still needs it
				// (#24908), so a label already on the PR is kept.
				want.MergeCommit = stagelabels.MergeCommitNotWanted
			}
			pass.DCO, pass.DCOKnown = want.DCO, true
			pass.MergeCommit = want.MergeCommit
			pass.DCORequired = dcoRequired(policy, obs)
			pass.SquashUnsafeHive = stats.squashUnsafeHive
			// The label is written everywhere; the 072 override only where
			// the repo actually enforces DCO (config, else detected gate).
			if want.DCO == stagelabels.DCONo && dcoRequired(policy, obs) && !strings.HasPrefix(verdict.Reason, prstage.FiledForHelpReasonPrefix) {
				verdict.Stage = fixingStage(obs)
				verdict.Rank = stageRankOwned
				obs.Reason = stagelabels.LaneReasonDCOMissing
			} else if stats.squashUnsafeHive > 0 && !pass.AuthorIsApp {
				// A sign-off naming the App on a commit the squash would
				// land as the contributor. For a role/trusted PR, or a
				// head a trusted human approved, whose every commit is
				// self-signed the lane selects a merge commit instead
				// (mergeCommitElection): nothing is squashed, so nothing
				// is misattributed, and the PR stays in its lane.
				// Otherwise a hive-caused head (signoffHiveCaused) is a
				// maintainer's call (085): the contributor did not make
				// those commits (projectbluefin/testsuite#991). A head of
				// the author's own App-signed commits, or one the author
				// built on top of a hive commit (hivecommons/hive#27633),
				// goes back to its author by kind (071/072), not to 070
				// where nothing can act (hivecommons/hive OWNERS PRs of
				// 2026-10-20, hivecommons/pluk#315).
				hiveCaused := signoffHiveCaused(stats, prevRec, hadPrev, obs.HeadSHA)
				approved := obs.Detail.HumanApprover != "" && obs.Detail.HumanApprovalHead == obs.HeadSHA
				election := mergeCommitElection(stats, role, approved, policy, stageRepoFullName(obs))
				_, mergersConfigured := c.isTrustedMerger("")
				if election.Refused == mergeCommitRefusedRole && (hiveCaused || stats.total > stats.squashUnsafeHive) && mergersConfigured && obs.HeadSHA != "" && !(obs.Detail.ReviewsKnown && obs.Detail.Reviews == 0) {
					// No lane asked for the approval on this head yet:
					// read it once here rather than park a PR a
					// maintainer already approved.
					if login, ok := c.latestTrustedHumanApproval(ctx, obs.Owner, obs.Repo, obs.Number, obs.HeadSHA); ok {
						obs.Detail.HumanApprover, obs.Detail.HumanApprovalHead = login, obs.HeadSHA
						election = mergeCommitElection(stats, role, true, policy, stageRepoFullName(obs))
					}
				}
				if election.Elected && hadPrev && prevRec.LabelsSuppressed && !stagelabels.HasMergeCommitLabel(obs.Labels) {
					// The write-back gate keeps the hive's labels off this
					// PR, so `merge-method/merge` cannot land and the
					// attribution check would stay on the squash rule
					// (hivecommons/hive#15710): take the fallback instead.
					election = mergeCommitDecision{Refused: mergeCommitRefusedLabelsSuppressed}
				}
				obs.Detail.MergeCommit, obs.Detail.MergeCommitRefused = election.Elected, election.Refused
				if election.Elected {
					want.MergeCommit = stagelabels.MergeCommitWanted
					pass.MergeCommit = want.MergeCommit
					elected := stats
					mergeCommitStats = &elected
				} else {
					want.MergeCommit, pass.MergeCommit = stagelabels.MergeCommitNotWanted, stagelabels.MergeCommitNotWanted
					// A live adoption keeps its own path: the 074 pin
					// escalates an unfixable adopted head to 085 with the
					// same maintainer ask (adoptedHeadSignoffUnfixable).
					park := hiveCaused && !(hadPrev && prevRec.AdoptionLive(obs.HeadSHA))
					pass.SignoffHiveCaused = park
					verdict.Stage = fixingStage(obs)
					if park {
						verdict.Stage = stagelabels.NeedsDecision
					}
					verdict.Rank = stageRankOwned
					obs.Reason = stagelabels.LaneReasonHiveSignoffAttribution
				}
			} else if stats.squashUnsafeOther > 0 && !pass.AuthorIsApp {
				// A person's own self-signed fix commits on someone else's
				// PR (hivecommons/hive#24908): a maintainer reviewed the
				// PR and pushed a fix authored and signed off as
				// themselves. A squash would land those commits under the
				// PR author's name with someone else's sign-off — the
				// attribution gate's foreign-signoff — and the contributor
				// did not make them and cannot re-sign them. When every
				// commit on the head is signed by its own author or by the
				// PR author, and the head is one the lane may merge
				// (role/trusted, or a trusted human's approval of exactly
				// this head — the same anchors as the hive-commit election
				// above; the commit's author login is
				// contributor-controlled and never elects on its own), the
				// lane selects the same merge commit it uses for its own
				// pushes: nothing is squashed, every commit keeps its own
				// author and sign-off, and the attribution check accepts
				// the head under the label. Refused, the head stays in its
				// lane exactly as before — no park, no nudge: the ask is a
				// maintainer's, and the CI check says so already.
				approved := obs.Detail.HumanApprover != "" && obs.Detail.HumanApprovalHead == obs.HeadSHA
				election := mergerCommitElection(stats, role, approved, policy, stageRepoFullName(obs))
				_, mergersConfigured := c.isTrustedMerger("")
				if election.Refused == mergeCommitRefusedRole && mergersConfigured && obs.HeadSHA != "" {
					// No lane asked for the approval on this head yet:
					// read it once here rather than leave a PR a
					// maintainer already approved waiting on nothing.
					// Every head-bound form the lane treats as a trusted
					// approval counts (mergerApprovalForHead), not only a
					// GitHub review: a maintainer approving a multi-author
					// contributor PR from the dashboard leaves no review,
					// and a review-only read refused elections the anchors
					// allow (hivecommons/hive#27431).
					if login, ok := c.mergerApprovalForHead(ctx, obs, obs.Detail.ReviewsKnown && obs.Detail.Reviews == 0); ok {
						obs.Detail.HumanApprover, obs.Detail.HumanApprovalHead = login, obs.HeadSHA
						election = mergerCommitElection(stats, role, true, policy, stageRepoFullName(obs))
					}
				}
				if election.Elected && hadPrev && prevRec.LabelsSuppressed && !stagelabels.HasMergeCommitLabel(obs.Labels) {
					// The write-back gate keeps the hive's labels off this
					// PR, so `merge-method/merge` cannot land and the
					// attribution check would stay on the squash rule
					// (hivecommons/hive#15710): refuse rather than promise
					// a label that cannot land.
					election = mergeCommitDecision{Refused: mergeCommitRefusedLabelsSuppressed}
				}
				obs.Detail.MergeCommit, obs.Detail.MergeCommitRefused = election.Elected, election.Refused
				if election.Elected {
					want.MergeCommit = stagelabels.MergeCommitWanted
					pass.MergeCommit = want.MergeCommit
					elected := stats
					mergeCommitStats = &elected
				} else {
					// Leave the label as found (MergeCommitUnknown): a
					// maintainer may have added `merge-method/merge` by
					// hand, and the head still needs it.
					want.MergeCommit, pass.MergeCommit = stagelabels.MergeCommitUnknown, stagelabels.MergeCommitUnknown
				}
			} else if want.DCO == stagelabels.DCONo {
				// Not enforced here: keep the lane's stage and do not ask
				// the author to rebase in the nudge.
				obs.Detail.DCO = stagelabels.DCOUnknown
			}
		}
		if verdict.Terminal {
			store.Forget(key)
			// None: the PR left the ladder (merged or closed), not a
			// stage move.
			c.resolveNudge(ctx, prevRec, hadPrev, stagelabels.None, obs)
		} else {
			if hadPrev && prevRec.AdoptedInPlace() {
				// In-place adoption: a head the hive pushed keeps the
				// adoption; a head the contributor pushed yields it.
				// Settled on every head change whatever the lane sees —
				// the hive's fix going green must not hide the yield.
				n, err := c.settleInPlaceAdoption(ctx, store, key, obs, prevRec, policy, now)
				result.Comments += n
				if err != nil && firstErr == nil {
					firstErr = err
				}
				prevRec, _ = store.Get(key)
				if c.releaseApprovedFixerRevert(store, key, obs, prevRec) {
					prevRec, _ = store.Get(key)
				}
			}
			if hadPrev && prevRec.AdoptionLive(obs.HeadSHA) && verdict.Stage.YieldsToAdoptionFor(pass.Route) {
				// The hive owns this PR: whether the lane sees it red,
				// pending or awaiting a verdict, the stage is 074 until the
				// adoption is released or the merge gate takes it
				// (hivecommons/hive#12736) — unless nothing can finish it
				// there: a dead-end in-place adoption re-homes, and an
				// adoption nobody is working past the dwell is a person's
				// (085) with the lane reason named (hivecommons/hive#12858).
				verdict.Stage = stagelabels.AdoptedByHive
				pass.AdoptionLive = true
				// An adopted contributor PR whose fixer gave up parks at
				// 085 fixer-exhausted below, not on the generic stall.
				esc, n, err := c.escapeStalledAdoption(ctx, store, key, obs, policy, now, fixerKnown && !hiveFixedPR(obs, pass) && fixer.Exhausted())
				result.Comments += n
				if err != nil && firstErr == nil {
					firstErr = err
				}
				if esc.Escalated {
					verdict.Stage = stagelabels.NeedsDecision
					verdict.Rank = stageRankOwned
					obs.Reason = esc.Reason
					pass.EscalationReason = esc.Reason
				} else if author := fixingStage(obs); esc.AuthorsTurn && (author == stagelabels.ReturnedToContributor || author == stagelabels.NeedsAuthor) {
					// A person sent a head the hive cannot push back to its
					// author: the author's 071/072 stands, whatever stage the
					// lane read this pass, not a 074 claiming the hive is
					// finishing it, until the 072 dwell from the decision
					// ends and the stall escalates again
					// (stageengine.PRPassFacts.AuthorsTurn).
					// The reason is the decision's changes request, not the
					// lane's reading of the moment: CI rerunning on the head
					// must not flip the nudge's reason class every pass.
					verdict.Stage = author
					verdict.Rank = stageRankOwned
					verdict.Reason = autoMergeReasonHumanChangesRequested
					obs.Reason = autoMergeReasonHumanChangesRequested
					pass.AdoptionLive = false
					pass.AuthorsTurn = true
					adoptionYielded = true
					prevRec, _ = store.Get(key)
				}
			}
			forkStalled := hadPrev && prevRec.AdoptionEscalated(obs.HeadSHA) &&
				prevRec.AdoptEscalatedReason == stagelabels.LaneReasonAdoptionStalledPrefix+adoptStallForkRehomeRefused
			if hadPrev && !prevRec.AdoptionLive(obs.HeadSHA) && prevRec.ForkRehomeRefused(obs.HeadSHA) &&
				stageengine.ForkEscalationApplies(verdict, forkStalled) {
				// A fork PR the hive declined to adopt waits with its author
				// for the 072 dwell, then goes to a person - unless the hive
				// can move it itself (escalateUnadoptableFork supersedes it).
				// A head already parked on the refusal is re-evaluated every
				// pass too, so a PR escalated before this takeover existed
				// leaves 085 without a person touching it.
				esc, n, err := c.escalateUnadoptableFork(ctx, store, key, obs, policy, now)
				result.Comments += n
				if err != nil && firstErr == nil {
					firstErr = err
				}
				if esc.Escalated {
					verdict.Stage = stagelabels.NeedsDecision
					verdict.Rank = stageRankOwned
					obs.Reason = esc.Reason
					pass.ForkEscalationReason = esc.Reason
				} else if esc.Adopted {
					// The hive took the refused fork over: its copy is live,
					// so the original is the hive's own work (074), not a
					// person's. No person is asked for the head.
					verdict.Stage = stagelabels.AdoptedByHive
					verdict.Rank = stageRankOwned
					pass.AdoptionLive = true
					prevRec, _ = store.Get(key)
				} else if esc.Released {
					prevRec, _ = store.Get(key)
				}
			}
			if hadPrev && !verdict.Terminal && verdict.Rank != stageRankNone && verdict.Stage != stagelabels.None && !prevRec.AdoptionLive(obs.HeadSHA) && prevRec.AuthorReplied(obs.HeadSHA) && !c.authorReplyAnswered(ctx, obs, prevRec) {
				// The author answered the review in writing after the
				// nudge instead of pushing, and adoption came due
				// (adoptionAwaitsAuthorReply): a person decides, until one
				// answers on this head or the author pushes. Whatever the
				// lanes read on this head meanwhile (checks re-running, a
				// weaker opinion), it stays parked, so it does not flap.
				// The route posts the one 085 entry comment.
				reason := stagelabels.AuthorRepliedReason(prevRec.AuthorRepliedChangesBy != "")
				verdict.Stage = stagelabels.NeedsDecision
				verdict.Rank = stageRankOwned
				obs.Reason = reason
				pass.AuthorRepliedReason = reason
				route := stagelabels.AuthorRepliedRoute(obs.HeadSHA, obs.Author, prevRec.AuthorRepliedChangesBy)
				obs.Route = &route
			}
			if hadPrev && stageengine.HoldsEscalation(verdict) && prevRec.AdoptionEscalated(obs.HeadSHA) && (prevRec.AdoptionLive(obs.HeadSHA) || prevRec.ForkRehomeRefused(obs.HeadSHA)) {
				// The escalation is the hive's own verdict on this head; a
				// weak opinion (an errored lane reading an approved head as
				// 080) does not release it — only the escape above, on an
				// owned opinion, does. Without the hold the PR flipped
				// 085 → 080 → 085 on one head.
				verdict.Stage = stagelabels.NeedsDecision
				verdict.Rank = stageRankOwned
				obs.Reason = prevRec.AdoptEscalatedReason
				if prevRec.AdoptionLive(obs.HeadSHA) {
					pass.AdoptionLive, pass.EscalationReason = true, prevRec.AdoptEscalatedReason
				} else {
					pass.ForkEscalationReason = prevRec.AdoptEscalatedReason
				}
			}
			if hadPrev && !verdict.Terminal && prevRec.AdoptionBlocked(obs.HeadSHA) == stagelabels.AdoptBlockedSupersedeConflict && verdict.Stage == fixingStage(obs) {
				// A delegated supersede that could not replay onto the base
				// keeps the PR on its fixing stage with the failure named.
				obs.Reason = stagelabels.AdoptBlockedSupersedeConflict
				pass.AdoptionRefusedReason = stagelabels.AdoptBlockedSupersedeConflict
			}
			if !verdict.Terminal && verdict.Stage == fixingStage(obs) && c.adoptionCopyRebaseFailedTwice(obs) {
				// The hive's own adoption copy, still conflicting after the
				// fixer's two rebase-resolve attempts (hivecommons/hive#15307):
				// a person decides (adopt into a fresh branch / close as
				// superseded) instead of the copy idling on its fixing stage.
				verdict.Stage = stagelabels.NeedsDecision
				verdict.Rank = stageRankOwned
				obs.Reason = stagelabels.LaneReasonRebaseFailedTwice
				pass.RebaseFailedTwice = true
			}
			if bot := c.botAuthorFinding(obs, pass, verdict); bot != "" {
				// Another bot's PR (a workflow's promotion or release PR,
				// a dependency bump) the reviewer asked to change: the hive
				// pushes nothing to it and the bot cannot act on a review,
				// so a maintainer decides where the fix lands instead of
				// the PR waiting at 071 on an author that never answers.
				verdict.Stage = stagelabels.NeedsDecision
				verdict.Rank = stageRankOwned
				obs.Reason = stagelabels.LaneReasonBotAuthorFinding
				pass.BotAuthorFinding = bot
				route := c.botAuthorFindingRoute(obs, bot)
				obs.Route = &route
			}
			if reason := c.botAuthorOptionalRed(ctx, tracker, obs, pass, verdict, prevRec, hadPrev, now); reason != "" {
				// Another bot's PR that only a person merges, held only by
				// failed checks the base does not require: the relay
				// refuses a PR with any failed check and the hive does not
				// push to the bot's branch, so a person decides, with the
				// check named, instead of the PR reading "the hive fixing
				// this head" at 070 (automerge_bot_author_optional_red.go).
				verdict.Stage = stagelabels.NeedsDecision
				verdict.Rank = stageRankOwned
				obs.Reason = reason
				pass.BotAuthorOptionalRed = reason
				// Built from the reason alone, so a pass that only keeps
				// the park writes the comment it already wrote and never
				// edits it while the checks re-run.
				route := stagelabels.BotAuthorOptionalRedRoute(obs.HeadSHA, obs.Author, reason)
				obs.Route = &route
			}
			// The hive's own PR is fixed on its fixing stage; a contributor's
			// PR it adopted in place is pinned at 074 while the adoption
			// stays live and in place on this head. Its fixer gave up the
			// same way, and before this sat at 074 with nobody fixing it.
			fixerStage := fixingStage(obs)
			if fixerKnown && !hiveFixedPR(obs, pass) {
				fixerStage = stagelabels.None
				if cur, ok := store.Get(key); ok && cur.AdoptedInPlace() && pass.AdoptionLive {
					fixerStage = stagelabels.AdoptedByHive
				}
			}
			if !verdict.Terminal && fixerStage != stagelabels.None && verdict.Stage == fixerStage && fixerKnown && fixer.DecisionNoChange() && hiveFixedPR(obs, pass) {
				// A person's `/hive decision <text>` sent the head to
				// fixing and the fix run for it pushed no new head: the
				// decision needed no change (it meant "keep it as it is").
				// The PR goes back to that person at 085 instead of
				// waiting at 070 for a head that never comes
				// (hivecommons/hive#23273).
				verdict.Stage = stagelabels.NeedsDecision
				verdict.Rank = stageRankOwned
				obs.Reason = stageReasonDecisionRequested
				route := decisionNoChangeRoute(obs.HeadSHA)
				obs.Route = &route
				// As below: the reconciler re-derives from the pass facts
				// and would otherwise clamp the PR back to 070.
				pass.HumanDecisionBlocked = true
			} else if !verdict.Terminal && fixerStage != stagelabels.None && verdict.Stage == fixerStage && fixerKnown && fixer.Exhausted() && hiveFixedPR(obs, pass) && humanDecisionBlocker(obs, prevRec.Reason) {
				// The fixer's spent attempts on a PR whose blocker is a
				// person's decision do not count (hivecommons/hive#21806):
				// it had nothing to fix, so the PR is neither re-authored
				// nor closed; it parks at 085 for the decision instead.
				verdict.Stage = stagelabels.NeedsDecision
				verdict.Rank = stageRankOwned
				obs.Reason = stageReasonDecisionRequested
				route := stagelabels.Route{Stage: stagelabels.NeedsDecision}
				obs.Route = &route
				// The reconciler re-derives from the pass facts and would
				// otherwise clamp the PR back to 070 (hivecommons/hive#21806).
				pass.HumanDecisionBlocked = true
			} else if !verdict.Terminal && fixerStage != stagelabels.None && verdict.Stage == fixerStage && fixerKnown && fixer.Exhausted() {
				// The hive's own PR whose fix dispatcher refuses another
				// fix (re-engagement cap spent, hivecommons/hive#15744).
				// First time for its issue: the hive re-authors it itself
				// (closes it as superseded, a fresh PR opens from the
				// current base) — a hive agent's PR needs no re-author
				// pill. Already re-authored once, or no issue to redo:
				// a person decides (give direction / hand over / close
				// as not planned) instead of the row reading "Fixing"
				// with nobody on it for hours (#15308). An adopted
				// contributor's PR is never re-authored: it is someone
				// else's, so it goes straight to the person's 085.
				var target reauthorTarget
				if hiveFixedPR(obs, pass) {
					if prev, ok := store.Get(key); ok && prev.Reauthored() {
						target = reauthorTarget{Issue: prev.ReauthorIssue}
					} else {
						target = c.autoReauthorTarget(ctx, store, obs)
					}
				}
				if target.eligible() && policy.Adoption && !obs.Merged {
					n, noted, err := c.reauthorExhaustedHivePR(ctx, store, key, obs, fixer, target.Issue, now)
					result.Comments += n
					if err != nil && firstErr == nil {
						firstErr = err
					}
					if err == nil {
						reauthored = reauthorRecord{issue: target.Issue, attempts: fixer.Attempts, noted: noted}
					}
					obs.Reason = stagelabels.ReauthoringReason(target.Issue)
					pass.Reauthoring = target.Issue
				} else {
					verdict.Stage = stagelabels.NeedsDecision
					verdict.Rank = stageRankOwned
					obs.Reason = stagelabels.FixerExhaustedReason(fixer.Attempts)
					pass.FixerExhausted = fixer.Attempts
					route := c.fixerExhaustedRoute(obs, fixer, max(target.PriorPR, 0), !hiveFixedPR(obs, pass))
					obs.Route = &route
				}
			}
			// The refusal's label and comment are written either way; it
			// takes the stage only when CI is what holds the PR, never over a
			// review gate or another 085 (stageengine.RecoveryUnauthorizedOwnsStage).
			if step := c.sharedCIRecoveryUnauthorized(ctx, obs); step != "" && stageengine.RecoveryUnauthorizedOwnsStage(verdict, obs.Reason, obs.Detail) {
				pass.RecoveryUnauthorized = step
				verdict.Stage = stagelabels.NeedsDecision
				verdict.Rank = stageRankOwned
				obs.Reason = unauthorizedReason(step)
				route := stagelabels.Route{Stage: stagelabels.NeedsDecision}
				if cause := decisionCause(obs.Reason); cause != "" {
					route.Reasons = []string{cause}
				}
				obs.Route = &route
			}
			if ciRerunParked != "" && stageengine.CIRerunParkOwnsStage(verdict, obs.Reason, obs.Detail) {
				pass.CIRerunParked = ciRerunParked
				verdict.Stage = stagelabels.NeedsDecision
				verdict.Rank = stageRankOwned
				obs.Reason = ciRerunParked
				obs.Route = &stagelabels.Route{Stage: stagelabels.NeedsDecision, Reasons: []string{decisionCause(obs.Reason)}}
			}
			// Only re-park when the post-steps would leave 085: an adoption
			// that cleared it, or a fresher 085 reason, must stand.
			if verdict.Stage != stagelabels.NeedsDecision && !pass.AdoptionLive {
				if replacement, ok := preserveNeedsDecisionOnSameHead(prevRec, hadPrev, obs, verdict); ok && !c.sameHeadApproved(ctx, tracker, key, &obs, now) {
					verdict = replacement
					obs.Reason = replacement.Reason
					route := c.withTrustedAuthorMerges(tracker, key, obs, sameHeadDecisionRoute(obs), now)
					obs.Route = &route
				}
			}
			tr = store.ObserveHead(key, obs.HeadSHA, verdict.Stage, obs.Reason)
			if tr.Changed && !tr.Suppressed {
				// Report the move here, before the batch write below and
				// independently of it. The store observation is the durable
				// commit; the GitHub label write is gated separately, so a
				// hive with stage write-back off still reports every move.
				c.emitStageChange(stageChangeEvent(obs, tr.Prev.Slug(), tr.Next.Slug(), store, now))
			}
			if reauthored.issue > 0 {
				store.MarkReauthored(key, reauthored.issue, obs.HeadSHA, reauthored.attempts, now)
				if reauthored.noted {
					store.MarkReauthorNoted(key)
				}
			}
			// hivecommons/hive#12502: remember the author so the dashboard can
			// list "PRs returned to this contributor" from the store alone.
			store.NoteAuthor(key, obs.Author)
			store.NoteHold(key, obs.Hold)
			if pass.DraftTakeover && prevRec.AdoptedBy == 0 {
				store.StartDraftTakeover(key, obs.HeadSHA, draftAuthorOnline, draftMovedAt(obs))
			}
			// The owed clock is time at 072 for this reason on this head:
			// it starts when that stage is written for the head, and any
			// pass that sends the head elsewhere clears it, so the next
			// return starts afresh. The one exception is the hand-off the
			// lapse itself makes, which keeps it so the PR stays handed
			// off. A pass that lost the head's verdict keeps 072 for a head
			// already there (stageengine.SplitByAuthorKind), so it does
			// not send it elsewhere; when it cannot (a new head, a red
			// check) it is a pass like any other.
			switch {
			case pass.AuthorUpdateLapsed:
			case authorUpdateOwed && verdict.Stage == stagelabels.ReturnedToContributor:
				store.NoteAuthorUpdateOwed(key, obs.HeadSHA, now)
			default:
				store.ClearAuthorUpdateOwed(key)
			}
			// The head's trusted approval, for the Activity monitor's 085
			// row (hivecommons/hive#18849 follow-up): the reason carries no
			// approver there.
			if obs.Detail.HumanApprovalHead == obs.HeadSHA {
				store.NoteHeadApproval(key, obs.HeadSHA, obs.Detail.HumanApprover)
			}
			// A requires_human 085 the trusted-author lane merges anyway, for
			// the Activity monitor's popover and the "Your move" section
			// (hivecommons/hive#19421); any other route clears it.
			trustedHold := ""
			if obs.Route != nil && obs.Route.Stage == stagelabels.NeedsDecision && obs.Route.TrustedAuthorMerges {
				trustedHold = obs.Route.TrustedAuthorHoldLabel
			}
			store.NoteTrustedAuthorMerges(key, obs.HeadSHA, trustedHold, now)
			soakFirstGreen, _ := c.contributorSoak.FirstGreen(obs.Owner, obs.Repo, obs.Number, obs.HeadSHA)
			noteSoak(store, key, soakLaneReason(obs.Reason, obs.LaneReason, verdict.Stage), obs.HeadSHA, pass.Route, c.contributorSoakWindow(obs.Owner, obs.Repo, obs.Number, obs.HeadSHA), soakFirstGreen, now)
			if dcoRead {
				store.NoteDCO(key, obs.HeadSHA, obs.Detail.DCOTotal, obs.Detail.DCOUnsigned, obs.Detail.DCOUnsignedHive, obs.Detail.DCOSquashUnsafeHive, policy.HiveAuthor != nil)
				store.NoteFirstCommit(key, obs.Detail.FirstCommitAt)
				store.NoteDCOSignoff(key, obs.HeadSHA, obs.Detail.DCOSquashUnsafeOther, obs.Detail.DCOMismatchedSignoff)
				store.NoteDCOHiveCommits(key, obs.HeadSHA, obs.Detail.DCOHiveCommits, obs.Detail.DCOHiveCommitsFirst)
			}
			// The pass's activity note goes in before the leave report
			// below: the sink's keep (fixRunsWhileChecksPending in the
			// dashboard hub) ends a kept task by reading the record's
			// ActivityHead against the dispatch's head, so a report that
			// outran the note would be re-kept for one pass on the stale
			// head — the author's newer head, over which the worker could
			// still push its old-head fix (review of
			// hivecommons/hive#27141).
			act := stageActivity(obs, verdict.Stage)
			if !act.WaitingOnHive && verdict.Stage == stagelabels.ReviewPending && pass.Route != nil && pass.Route.Checks.Known && pass.Route.Checks.Pending > 0 {
				// An admission reason decided before CI was read (no
				// linked issue) says nothing about the checks; the human
				// route's digest of the head does, and running checks
				// wait on the hive.
				act.WaitingOnHive = true
			}
			// The stale contributor PR idle clock (automerge_stage_abandon.go)
			// runs for contributor PRs only, and keeps its own activity
			// anchor only while it runs (Activity.TrackIdle).
			c.noteAbandonTrust(store, key, obs, role, policy)
			trustRec, _ := store.Get(key)
			abandonEligible := c.abandonContributor(obs, policy, trustRec)
			// The person-PR takeover timer (automerge_stage_person_takeover.go)
			// reads the same anchor for a person's PR in a listed repository.
			_, personTimed := personTakeoverApplies(obs, policy)
			act.TrackIdle = abandonThreshold(policy, trustRec, abandonEligible) > 0 || personTimed
			store.NoteActivity(key, act)
			// A transition the flap dampener refused leaves the record at
			// 072 (tr.Suppressed): the PR did not really leave, so the
			// leave resolveNudge reports never happened. The refused move
			// is a check not yet finished on the head the flaps were
			// counted on — running, queued or unverified, the keep's own
			// case and the only reason gated here — while a refused move
			// for any other reason is a real leave the store only delayed
			// and still reports: a confirmed ci-reporting-stalled check
			// has stopped, so it is a real leave too. A later real move
			// reports the gated one too: the dampener window is 30 minutes
			// and a new head resets it (review of
			// hivecommons/hive#27141).
			if verdict.Stage != stagelabels.ReturnedToContributor && verdict.Stage != stagelabels.NeedsAuthor {
				if !tr.Suppressed || !cistatus.ReasonAwaitsCheck(obs.Reason) {
					c.resolveNudge(ctx, prevRec, hadPrev, verdict.Stage, obs)
				}
				c.withdrawNudge(ctx, store, key, obs)
			} else if verdict.Stage == stagelabels.NeedsAuthor && hadPrev && (prevRec.Stage == stagelabels.ReviewPending || prevRec.Stage == stagelabels.Reviewed) {
				// A kept task whose PR moved on to 071 ends too, from 050 or
				// from 060: the check finished and the author owes work. A
				// move straight from 072 to 071 still reports nothing — the
				// author owes the work and the nudge stays.
				c.resolveNudge(ctx, prevRec, hadPrev, verdict.Stage, obs)
			}
			// A flag on the record only; the stage written below is unchanged.
			c.reconcileAbandoned(ctx, store, key, obs, policy, abandonEligible, now)
			rec, _ := store.Get(key)
			if tr.Suppressed {
				verdict.Stage = rec.Stage
				obs.Reason = rec.Reason
			}
			want = stagelabels.Desired{
				Stage:       verdict.Stage,
				Role:        role,
				Kind:        obs.AuthorKind,
				KindLabels:  policy.AuthorKindLabels,
				Stalled:     stagelabels.StalledWith(rec, policy.Dwell, now, policy.StalledRequireQuiet),
				DCO:         want.DCO,
				MergeCommit: want.MergeCommit,
			}
			if stagelabels.HiveHeld(rec, policy.Dwell, now) {
				result.HiveHeld++
				if !rec.HiveHeldWarned {
					c.warn("stage labels: PR waits on the hive past the stage dwell — reviewer lane needs attention", "repo", obs.Display, "pr", obs.Number, "stage", verdict.Stage.String(), "quiet_for", rec.QuietFor(now).Truncate(time.Minute).String(), "reason", obs.Reason, "lane", obs.Lane)
					store.MarkHiveHeldWarned(key)
				}
			}
		}
		if !verdict.Terminal {
			n, err := c.stripStrayOwnershipLabels(ctx, obs, policy)
			result.Writes += n
			if err != nil && firstErr == nil {
				firstErr = err
			}
		}
		if obs.Detail.VerdictKnown {
			rawVerdict := obs.Detail.Verdict
			normalizedVerdict := normalizeContributorLaneVerdict(rawVerdict)
			c.info("stage labels: reviewer verdict route", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "lane", obs.Lane, "raw_verdict", rawVerdict.Verdict, "normalized_verdict", normalizedVerdict.Verdict, "decision_requested", normalizedVerdict.DecisionRequested, "decision_answered", normalizedVerdict.DecisionAnswered && normalizedVerdict.DecisionAnsweredHead == obs.HeadSHA, "decision_by", normalizedVerdict.DecisionAnsweredBy, "decision_directive", normalizedVerdict.DecisionDirective, "decision_finding", normalizedVerdict.DecisionFinding, "stage", verdict.Stage.String(), "reason", obs.Reason)
		}
		add, remove := stagelabels.Plan(obs.Labels, want)
		if len(add)+len(remove) > 0 {
			if err := c.ensureStageLabels(ctx, obs.Owner, obs.Repo, tracker, policy.AuthorKindLabels); err != nil {
				if c.archivedWrite(obs.Owner+"/"+obs.Repo, err) {
					c.debug("stage labels: skipping archived repository", "repo", obs.Display, "error", err)
					result.Skipped++
					continue
				}
				c.warn("stage labels: provisioning failed", "repo", obs.Display, "error", err)
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
		}
		// The stalled flag is a computed signal beside the stage, not a stage
		// of its own: report only its flip. The tracker seeds a key silently
		// on its first observation, so the first pass after a restart fires
		// nothing and only a real flip does.
		if seen := c.stallSeenOrShared(); verdict.Terminal {
			seen.forget(key)
		} else if prev, known := seen.flip(key, want.Stalled); known && prev != want.Stalled {
			from, to := want.Stage.Slug(), stageStalledSlug
			if !want.Stalled {
				from, to = stageStalledSlug, want.Stage.Slug()
			}
			c.emitStageChange(stageChangeEvent(obs, from, to, store, now))
		}
		facts := factsFrom(list)
		facts.ObservedAt = now
		pass.AuthorKind = obs.AuthorKind
		pass.Stalled, pass.KindLabels = want.Stalled, want.KindLabels
		facts.PR.Pass = pass
		pending = append(pending, prStagePending{obs: obs, key: key, role: role, want: want, tr: tr, facts: facts, prevRec: prevRec, hadPrev: hadPrev, mergeCommit: mergeCommitStats, owned: verdict.Rank >= stageRankOwned, adoptionYielded: adoptionYielded})
	}
	// The write: one ReconcileBatch for the pass. The reconciler re-reads
	// each PR before writing so a stage another writer placed since the
	// lane's snapshot is replaced, never joined (hivecommons/hive#12512).
	facts := make([]stageengine.Facts, 0, len(pending))
	for _, p := range pending {
		facts = append(facts, p.facts)
	}
	var transitions []stageengine.Transition
	if len(facts) > 0 {
		transitions, _ = reconciler.ReconcileBatch(ctx, facts)
	}
	for i, p := range pending {
		if i >= len(transitions) {
			// A context or writer deadline stopped the batch. The tail
			// was never attempted and must not trigger public side effects.
			if firstErr == nil {
				firstErr = ctx.Err()
				if firstErr == nil {
					firstErr = fmt.Errorf("stage labels: batch stopped before %s#%d", p.obs.Display, p.obs.Number)
				}
			}
			break
		}
		obs, key, role, want, tr := p.obs, p.key, p.role, p.want, p.tr
		commentsBefore := result.Comments
		out, err := transitions[i].Outcome, transitions[i].Err
		archived := (err != nil || out.Suppressed) && c.archivedWrite(obs.Owner+"/"+obs.Repo, err)
		if err != nil && archived {
			c.debug("stage labels: skipping archived repository", "repo", obs.Display, "error", err)
		} else if err != nil {
			c.warn("stage labels: write failed", "repo", obs.Display, "pr", obs.Number, "stage", want.Stage.String(), "error", err)
			if firstErr == nil {
				firstErr = err
			}
		}
		// The stage the pass decided. A debounced pass reports the stage
		// still on the label (the old one), but the record has already
		// moved: the owner guard and the dwell/abandon timers must follow
		// the record, as they do on a write (hivecommons/hive#22942).
		writtenStage := out.Stage
		if out.Debounced {
			if rec, ok := store.Get(key); ok {
				writtenStage = rec.Stage
			}
		}
		if err == nil && !archived && p.owned {
			tracker.noteOwner(key, stageOwner{Lane: obs.Lane, Head: obs.HeadSHA, Stage: writtenStage, At: now})
		}
		result.Writes += len(out.Removed)
		if len(out.Added) > 0 {
			result.Writes++
		}
		if out.Healed {
			result.Healed++
		}
		if out.Changed() {
			c.info("stage labels reconciled", "repo", obs.Display, "pr", obs.Number, "stage", out.Stage.String(), "role", role.String(), "author_kind", obs.AuthorKind.String(), "added", out.Added, "removed", out.Removed, "healed", out.Healed, "clamped", out.Clamped, "wanted", out.Wanted.String(), "reason", obs.Reason, "lane", obs.Lane)
		}
		if archived {
			// Keep any partial write counts, but do not post notes or
			// dispatch rework against a repository that is read-only.
			result.Skipped++
			continue
		}
		// Clanker rework stats (hivecommons/hive#20604): the hub sees every
		// observed head so it can count pushes after a red CI or a review
		// kickback; it ignores PRs no clanker linked.
		c.observeContributorHead(ctx, store, key, obs, now)
		if p.mergeCommit != nil && err == nil && !out.Suppressed {
			// The note promises the label; it is posted only once the
			// write landed (hivecommons/hive#15710). A suppressed write
			// leaves the record marked and the next pass refuses the
			// election with the reason named. A debounced pass writes the
			// merge-method label but holds only the stage, so its note
			// follows that label in the same pass (hivecommons/hive#22942).
			n, nerr := c.noteMergeCommit(ctx, store, key, obs, *p.mergeCommit)
			result.Comments += n
			if nerr != nil && firstErr == nil {
				firstErr = nerr
			}
		}
		if want.Stalled && want.Stage.StallNote() {
			if rec, ok := store.Get(key); ok && !rec.StallCommented {
				body := stagelabels.StallComment(want.Stage, stagelabels.Dwell(want.Stage, policy.Dwell), obs.Reason)
				n, err := c.postStageNote(ctx, policy, obs, prstatus.KeyStageStalled, body)
				if err != nil {
					c.warn("stage labels: stall note failed", "repo", obs.Display, "pr", obs.Number, "error", err)
					if firstErr == nil {
						firstErr = err
					}
				} else {
					store.MarkStallCommented(key)
					result.Comments += n
				}
			}
		}
		if abandonRec, _ := store.Get(key); err == nil && !out.Suppressed && c.abandonContributor(obs, policy, abandonRec) {
			// abandon_close_repos: warn once, then close after the grace.
			n, closed, aerr := c.closeAbandonedIfDue(ctx, store, key, obs, policy, writtenStage, now)
			result.Comments += n
			if aerr != nil && firstErr == nil {
				firstErr = aerr
			}
			if closed {
				// The PR is closed: nothing else this pass does for it
				// (entry note, adoption, nudge) applies any more.
				store.CountOwnComments(key, result.Comments-commentsBefore)
				continue
			}
		}
		if err == nil && !out.Suppressed && !obs.Merged {
			// governor.labels.stage.adoption.person_after: warn once, then
			// after the grace hand a person's idle PR to the Adopt now path.
			n, takeover, perr := c.takeOverPersonPRIfDue(ctx, store, key, obs, policy, writtenStage, now)
			result.Comments += n
			if perr != nil && firstErr == nil {
				firstErr = perr
			}
			if takeover {
				// The forced-adoption mark is on the record; the
				// adoption/supersede block below runs the operator's Adopt
				// now path for it in this pass, as the pass after an
				// operator's click does. The label is added to this pass's
				// copy only: nothing is written to GitHub for it.
				obs.Labels = append(append([]string(nil), obs.Labels...), delegatedecision.LabelAdoptSupersede)
			}
		}
		if obs.Route != nil && (want.Stage == stagelabels.ReadyForHumanMerge || want.Stage == stagelabels.NeedsDecision) {
			n, err := c.postHumanEntry(ctx, store, key, obs, role, *obs.Route)
			result.Comments += n
			if err != nil && firstErr == nil {
				firstErr = err
			}
		}
		if err == nil && !out.Suppressed && !out.Debounced {
			// The 071 note and the 085 comment must not outlive their
			// stage (projectbluefin/server#653), whatever moved the PR on.
			// A debounced pass still wears the old stage label, so its notes
			// are retired on the pass that writes the move instead.
			c.retireLeftStageNotes(ctx, store, key, obs, now)
		}
		if obs.Route != nil && err == nil && !out.Suppressed && want.Stage == stagelabels.ReadyForHumanMerge && out.Stage == stagelabels.ReadyForHumanMerge {
			// The hive's own non-blocking threads must not block the
			// person's merge on a base that requires conversation
			// resolution (automerge_review_threads_ready.go). Once per head.
			c.resolveOwnThreadsAtReady(ctx, obs, *obs.Route)
		}
		if want.Stage == stagelabels.NeedsDecision && obs.Reason == stagelabels.LaneReasonHiveSignoffAttribution {
			// Hive-caused attribution: the maintainer is told what clears
			// it; the contributor is not nudged.
			n, err := c.noteSignoffAttributionDecision(ctx, store, key, obs)
			result.Comments += n
			if err != nil && firstErr == nil {
				firstErr = err
			}
		}
		// Explicit delegated adoption also applies to a PR parked at 085,
		// whether or not a nudge was ever sent — except for a PR a person
		// pushed themselves, which adoptContributorPR refuses and records
		// (hivecommons/hive#15202).
		if policy.Adoption && !obs.Merged && hasLabel(obs.Labels, delegatedecision.LabelAdoptSupersede) {
			before, _ := store.Get(key)
			// Presence is read so a forced adoption's note can tell an
			// online author the maintainer took over; the request itself
			// does not depend on it.
			presence, hasPresence := c.contributorPresence(ctx, obs.Author, obs.Owner+"/"+obs.Repo)
			n, err := c.adoptContributorPR(ctx, store, key, obs, policy, presence, hasPresence, now)
			result.Comments += n
			if err != nil && firstErr == nil {
				firstErr = err
			}
			if err := c.restageAfterAdoption(ctx, reconciler, store, p); err != nil && firstErr == nil {
				firstErr = err
			}
			// The request is one attempt, not a standing order: clear the
			// label once an attempt was recorded for this head (success or
			// failure) so a persistent write failure re-parks the PR at 085
			// instead of retrying every sweep. A deferral (hold label, fence
			// unreadable) records nothing and keeps the label for a retry. A
			// terminal refusal that recorded no adoption (the App's own PR,
			// a replay that conflicted) is consumed too (AdoptionRequestConsumed).
			if after, ok := store.Get(key); ok && (after.AdoptedBy > 0 || delegatedAdoptionAttempted(before, after) || after.AdoptionRequestConsumed(obs.HeadSHA)) {
				if err := c.removeNonStageLabel(ctx, obs.Owner, obs.Repo, obs.Number, delegatedecision.LabelAdoptSupersede); err != nil && firstErr == nil {
					firstErr = err
				}
			}
		}
		// hivecommons/hive#15307: an adoption attempt that opened nothing
		// pins the PR at 074/085 where this block never ran, so a clanker
		// that stayed offline was never adopted again. The retry runs the
		// adoption half only (adoptionRetryDue gates it on the offline
		// grace); nobody is re-nudged.
		adoptionRetry := false
		if policy.Adoption && !obs.Merged && (want.Stage == stagelabels.AdoptedByHive || want.Stage == stagelabels.NeedsDecision) {
			if rec, ok := store.Get(key); ok && rec.AdoptionAttemptedNothingOpened(obs.HeadSHA) {
				adoptionRetry = true
			}
		}
		dup := mergeTrainDuplicateOf(obs.Reason)
		if dup == 0 && (want.Stage == stagelabels.ReturnedToContributor || want.Stage == stagelabels.NeedsAuthor) {
			// The lane reason can predate the settlement: a red-CI loser
			// was parked with check-failing before the duplicate-fix sweep
			// resolved its pair, and the reason keeps saying that until the
			// next lane pass records the duplicate-of hold. The sweep's
			// superseded notice on the PR is the same verdict, read once
			// per head (hivecommons/hive#26367, pluk 714).
			dup = c.duplicateFixSupersededOnHead(ctx, obs)
		}
		if dup > 0 && (want.Stage == stagelabels.ReturnedToContributor || want.Stage == stagelabels.NeedsAuthor) {
			// A duplicate held out of the merge queue
			// (hivecommons/hive#15469) is parked with its author as
			// superseded: no "fix your CI" nudge, no adoption — there is
			// nothing to fix, and adopting it would land the issue twice.
			// Its one notice is the duplicate-fix sweep's gated comment.
			if rec, ok := store.Get(key); !ok || rec.TakeoverClock().Head != obs.HeadSHA {
				c.info("stage labels: 07x duplicate held without interrupt", "stage", want.Stage.String(), "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "duplicate_of", dup)
			}
		} else if !hasLabel(obs.Labels, delegatedecision.LabelAdoptSupersede) && (want.Stage == stagelabels.ReturnedToContributor || want.Stage == stagelabels.NeedsAuthor || adoptionRetry) && (policy.ContributorNudge || policy.Adoption) {
			// The 072 interrupt machinery (nudge + adoption) is for
			// author/clanker only: there is a hive on the other end to
			// interrupt or stand in for. A human-authored PR simply waits
			// at 071 (docs: "Stage 07x by author kind").
			presence, hasPresence := c.contributorPresence(ctx, obs.Author, obs.Owner+"/"+obs.Repo)
			kind := obs.AuthorKind
			if kind != authorkind.Clanker && hasPresence && presence.Registered {
				// Live presence is registry evidence the label pass did
				// not have: a registered relay author is a clanker.
				kind = c.stageAuthorKind(obs, policy, true)
			}
			if kind == authorkind.Clanker {
				if policy.ContributorNudge && !adoptionRetry && !p.facts.PR.Pass.DraftTakeover {
					n, err := c.nudgeContributor(ctx, store, key, p.prevRec, p.hadPrev, obs, policy, presence, hasPresence, now)
					result.Comments += n
					if err != nil && firstErr == nil {
						firstErr = err
					}
				}
				if policy.Adoption {
					n, err := c.adoptContributorPR(ctx, store, key, obs, policy, presence, hasPresence, now)
					result.Comments += n
					if err != nil && firstErr == nil {
						firstErr = err
					}
					if err := c.restageAfterAdoption(ctx, reconciler, store, p); err != nil && firstErr == nil {
						firstErr = err
					}
				}
			} else if obs.Reason == stagelabels.LaneReasonHiveSignoffAttribution {
				// A person owns the fix and nothing else will tell them:
				// one comment per PR with the exact commands, rewritten
				// in place on a new head (hivecommons/hive#17066).
				n, err := c.nudgeSignoffAttribution(ctx, store, key, obs, now)
				result.Comments += n
				if err != nil && firstErr == nil {
					firstErr = err
				}
			} else if rec, ok := store.Get(key); ok && rec.NudgeHead != obs.HeadSHA {
				c.info("stage labels: 07x without interrupt (author kind)", "stage", want.Stage.String(), "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "kind", string(kind))
			}
		}
		// The reviewer's requires_human question on a person's PR is the
		// maintainer's decision at 085 (hivecommons/hive#20750), told by the
		// 085 entry comment, so no 071 note is owed for it here.
		if want.Stage == stagelabels.NeedsAuthor && role == stagelabels.RoleTrusted && obs.AuthorKind != authorkind.Clanker && obs.Reason != stagelabels.LaneReasonHiveSignoffAttribution {
			// Silence is the worst outcome for a trusted person
			// (hivecommons/hive#13636): always on, not gated on policy.
			n, err := c.noteTrustedHuman071(ctx, store, key, obs, policy, now)
			result.Comments += n
			if err != nil && firstErr == nil {
				firstErr = err
			}
		}
		if want.Stage == stagelabels.AdoptedByHive {
			n, err := c.settleAdoption(ctx, store, key, obs, policy, now)
			result.Comments += n
			if err != nil && firstErr == nil {
				firstErr = err
			}
		} else if rec, ok := store.Get(key); ok && rec.AdoptedBy > 0 && !obs.Merged {
			// hivecommons/hive#14471: the superseder is still on record while
			// the lane derives 085 (needs-human) or 072 (a later contributor
			// head). Its merge must still close this PR.
			n, err := c.settleSuperseder(ctx, store, key, obs, rec, policy, now)
			result.Comments += n
			if err != nil && firstErr == nil {
				firstErr = err
			}
		} else if ok && adoptionMarkerScanDue(obs, rec, ok, want.Stage, policy) {
			// hivecommons/hive#15052: the record forgot its adoption but the
			// PR may still wear the marker; settle it from the copy's state.
			n, err := c.recoverOrphanedAdoptionFromMarker(ctx, store, key, obs, policy, now)
			result.Comments += n
			if err != nil && firstErr == nil {
				firstErr = err
			}
		}
		if tr.Regressed && regressionNotable(obs.Reason) {
			// Keyed by head SHA: a gate flapping between two stages on one
			// head (e.g. min_head_age) must not post every sweep (#12557).
			// A pending check or a hive-controlled wait is not a
			// regression at all (regressionNotable) and posts nothing.
			if rec, ok := store.Get(key); ok && rec.RegressionCommentDue(obs.HeadSHA) {
				body := stagelabels.RegressionComment(tr.Prev, tr.Next, obs.Reason)
				n, err := c.postStageNote(ctx, policy, obs, prstatus.KeyStageRegressed, body)
				if err != nil {
					c.warn("stage labels: regression comment failed", "repo", obs.Display, "pr", obs.Number, "error", err)
					if firstErr == nil {
						firstErr = err
					}
				} else {
					store.MarkRegressionCommentedForHead(key, obs.HeadSHA)
					result.Comments += n
				}
			}
		}
		// The hive's own comments are not outside activity.
		store.CountOwnComments(key, result.Comments-commentsBefore)
	}
	// hivecommons/hive#15135: a close-first original is in no lane's
	// listing; its copy is polled from the store.
	if n, err := c.settleCloseFirstSupersessions(ctx, store, policy, now); true {
		result.Comments += n
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	store.Prune(stageStorePruneAge)
	if err := store.Save(); err != nil {
		c.warn("stage labels: persisting state failed", "error", err)
		if firstErr == nil {
			firstErr = err
		}
	}
	return result, firstErr
}

// regressionNotable reports whether a stage regression is worth telling the
// PR about: something failed, or a person is being asked for something. A
// check that went back to pending (CI restarted after a push) or a state
// the hive itself controls (merge train, base refresh, shared-CI incident)
// is not a regression anyone can act on, and posting it as one is noise.
func regressionNotable(reason string) bool {
	return classifyCIReason(reason) != ciReasonPending && !stageReasonWaitsOnHive(reason)
}

// postStageNote delivers one of the stage notes (stall, regression) to
// the PR. In normal mode it is a fresh comment. In quiet mode it is folded
// into the PR's single hive status comment under key, edited in place: the
// comment is created only the first time, and only that creation counts
// as a comment posted. body is copied prose: in quiet mode prstatus.Write
// neutralises any @login in it. Returns the number of comments created.
func (c *Engine) postStageNote(ctx context.Context, policy StageLabelPolicy, obs stageObservation, key, body string) (int, error) {
	return c.postStageNoteWith(ctx, policy, obs, key, body, prstatus.Write)
}

// postStageNoteMentioning is postStageNote for the trusted-human 071 note,
// whose @author is deliberate: body is delivered verbatim, so the composer
// must have neutralised the copied text in it itself.
func (c *Engine) postStageNoteMentioning(ctx context.Context, policy StageLabelPolicy, obs stageObservation, key, body string) (int, error) {
	return c.postStageNoteWith(ctx, policy, obs, key, body, prstatus.WriteMentioning)
}

func (c *Engine) postStageNoteWith(ctx context.Context, policy StageLabelPolicy, obs stageObservation, key, body string, write statusWriter) (int, error) {
	if policy.QuietNotifications {
		return c.writeStatusSectionWith(ctx, obs.Owner, obs.Repo, obs.Number, key, body, write)
	}
	// Share the quiet-mode creation adapter so both modes use the same
	// transport primitive and fail closed when it is unavailable.
	f := &engineStatusForge{e: c, owner: obs.Owner, repo: obs.Repo, number: obs.Number}
	if err := f.CreateComment(ctx, body); err != nil {
		return 0, err
	}
	return 1, nil
}

// statusWriter is prstatus.Write or prstatus.WriteMentioning.
type statusWriter func(ctx context.Context, f prstatus.Forge, item, key, text string) (prstatus.WriteResult, error)

// writeStatusSectionWith rewrites section key of the PR's hive status
// comment to text through write (prstatus.Write or prstatus.WriteMentioning),
// the one status writer the GitHub client shares: it is serialised per PR,
// the edit is retried when the comment changed underneath, and the comment
// is created only when the PR has none. Returns the number of comments
// created.
func (c *Engine) writeStatusSectionWith(ctx context.Context, owner, repo string, number int, key, text string, write statusWriter) (int, error) {
	f := &engineStatusForge{e: c, owner: owner, repo: repo, number: number}
	res, err := write(ctx, f, prstatus.ItemKey(owner+"/"+repo, number), key, text)
	if res.Created {
		return 1, err
	}
	return 0, err
}

// engineStatusForge adapts the engine's comment calls on one PR to
// prstatus.Forge.
type engineStatusForge struct {
	e      *Engine
	owner  string
	repo   string
	number int
}

func (f *engineStatusForge) ListComments(ctx context.Context) ([]prstatus.Comment, error) {
	comments, err := f.e.listIssueComments(ctx, f.owner, f.repo, f.number)
	if err != nil {
		return nil, err
	}
	// Own is an exact match on this hive's App login; unknown fails closed.
	appLogin := strings.TrimSpace(f.e.transport.AppBotLogin())
	out := make([]prstatus.Comment, 0, len(comments))
	for _, cm := range comments {
		if cm == nil {
			continue
		}
		own := appLogin != "" && strings.EqualFold(strings.TrimSpace(cm.GetUser().GetLogin()), appLogin)
		out = append(out, prstatus.Comment{ID: cm.GetID(), Body: cm.GetBody(), Own: own})
	}
	return out, nil
}

func (f *engineStatusForge) EditComment(ctx context.Context, id int64, body string) error {
	if _, _, err := f.e.gh.Issues.EditComment(ctx, f.owner, f.repo, id, &gh.IssueComment{Body: gh.Ptr(body)}); err != nil {
		return fmt.Errorf("editing hive status comment on %s/%s#%d: %w", f.owner, f.repo, f.number, err)
	}
	return nil
}

func (f *engineStatusForge) CreateComment(ctx context.Context, body string) error {
	commenter, ok := f.e.transport.(issueCommenter)
	if !ok {
		return fmt.Errorf("creating hive status comment on %s/%s#%d: transport has no comment primitive", f.owner, f.repo, f.number)
	}
	return commenter.CreateIssueComment(ctx, f.owner+"/"+f.repo, f.number, body)
}

// issueCommenter is the tagged notification-write primitive (canary gate,
// effects journal) the production transport, *hgithub.Client, provides.
type issueCommenter interface {
	CreateIssueComment(ctx context.Context, repo string, number int, body string) error
}

func (f *engineStatusForge) DeleteComment(ctx context.Context, id int64) error {
	if _, err := f.e.gh.Issues.DeleteComment(ctx, f.owner, f.repo, id); err != nil {
		return fmt.Errorf("deleting hive status comment on %s/%s#%d: %w", f.owner, f.repo, f.number, err)
	}
	return nil
}

// ensureStageLabels provisions (or recolours) the family's labels in a repo
// once per process: one list call, then a create or patch per label that is
// missing or whose colour drifted from the table. A PATCH keeps the label on
// every PR wearing it, so a pre-existing `dco` label is recoloured in place
// rather than re-added.
//
// A repository bound to a workflow model (hivecommons/hive#17620, P4) also
// gets that model's own label vocabulary (Profile.LabelDefs) created or
// recoloured, memoised by the model's hash so a rebinding — or a new
// version of the bound model — re-provisions on the next pass, and the
// labels a previous binding provisioned that the new one no longer
// declares are reclaimed under the safety rules in
// automerge_stage_labels_gc.go. An unbound repository that was never
// bound takes exactly the built-in path.
func (c *Engine) ensureStageLabels(ctx context.Context, owner, repo string, tracker *StageTracker, kinds authorkind.Names) error {
	full := strings.ToLower(owner + "/" + repo)
	var model []workflowmodel.LabelDef
	modelHash := ""
	profile := c.workflowProfile(owner, repo)
	if profile != nil {
		model, modelHash = profile.LabelDefs(stagelabels.StageColor), profile.Hash
	}
	tracker.mu.Lock()
	done := tracker.ensured[full] && tracker.ensuredWorkflow[full] == modelHash
	tracker.mu.Unlock()
	if done {
		return nil
	}
	existing := map[string]*gh.Label{}
	opts := &gh.ListOptions{PerPage: 100}
	for {
		labels, resp, err := c.gh.Issues.ListLabels(ctx, owner, repo, opts)
		if err != nil {
			return fmt.Errorf("listing labels for %s: %w", full, err)
		}
		for _, l := range labels {
			if l != nil {
				existing[strings.ToLower(l.GetName())] = l
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	for old, stage := range stagelabels.Renames {
		// Rename in place so every item carrying the old spelling keeps its
		// stage; a repo that already has the new name just drops the old.
		cur, hadOld := existing[strings.ToLower(old)]
		if _, hasNew := existing[strings.ToLower(stage.Label())]; !hadOld || hasNew {
			continue
		}
		renamed, _, err := c.gh.Issues.EditLabel(ctx, owner, repo, cur.GetName(), &gh.Label{Name: gh.Ptr(stage.Label()), Color: gh.Ptr(stagelabels.StageColor), Description: gh.Ptr(stagelabels.ClampLabelDescription(stage.Description()))})
		if err != nil {
			return fmt.Errorf("renaming label %s to %s in %s: %w", old, stage.Label(), full, err)
		}
		delete(existing, strings.ToLower(old))
		if renamed == nil {
			renamed = &gh.Label{Name: gh.Ptr(stage.Label()), Color: gh.Ptr(stagelabels.StageColor)}
		}
		existing[strings.ToLower(stage.Label())] = renamed
	}
	ensure := func(name, color, description string) error {
		cur, ok := existing[strings.ToLower(name)]
		switch {
		case !ok:
			created, _, err := c.gh.Issues.CreateLabel(ctx, owner, repo, &gh.Label{Name: gh.Ptr(name), Color: gh.Ptr(color), Description: gh.Ptr(stagelabels.ClampLabelDescription(description))})
			if err != nil && !isGitHubStatus(err, http.StatusUnprocessableEntity) {
				return fmt.Errorf("creating label %s in %s: %w", name, full, err)
			}
			if created == nil {
				created = &gh.Label{Name: gh.Ptr(name), Color: gh.Ptr(color)}
			}
			existing[strings.ToLower(name)] = created
		case !strings.EqualFold(cur.GetColor(), color):
			_, _, err := c.gh.Issues.EditLabel(ctx, owner, repo, cur.GetName(), &gh.Label{Name: gh.Ptr(name), Color: gh.Ptr(color), Description: gh.Ptr(stagelabels.ClampLabelDescription(description))})
			if err != nil {
				return fmt.Errorf("recolouring label %s in %s: %w", name, full, err)
			}
			cur.Color = gh.Ptr(color)
		}
		return nil
	}
	for _, def := range stagelabels.LabelDefsFor(kinds) {
		if err := ensure(def.Name, def.Color, def.Description); err != nil {
			return err
		}
	}
	for _, def := range model {
		if err := ensure(def.Name, def.Color, def.Description); err != nil {
			return err
		}
	}
	// Remember what the model owns here and reclaim what a previous
	// binding left behind (automerge_stage_labels_gc.go). A stopped workflow
	// is still bound: its labels wait for it.
	if profile.Stopped() == "" {
		c.reconcileWorkflowLabels(ctx, owner, repo, profile, model, existing, kinds)
	}
	tracker.mu.Lock()
	tracker.ensured[full] = true
	if tracker.ensuredWorkflow == nil {
		tracker.ensuredWorkflow = map[string]string{}
	}
	tracker.ensuredWorkflow[full] = modelHash
	tracker.mu.Unlock()
	return nil
}

// workflowProfile is the compiled workflow model bound to owner/repo, or
// nil when the engine has no stage-engine options, no lookup (P2's
// Options.WorkflowFor), the repository is unbound, or the binding is
// hive-default (whose labels are the built-in family already provisioned
// above).
func (c *Engine) workflowProfile(owner, repo string) *workflowmodel.Profile {
	if c == nil || c.stageEngine == nil || c.stageEngine.WorkflowFor == nil {
		return nil
	}
	p := c.stageEngine.WorkflowFor(owner, repo)
	if p == nil || p.Name == hivedefault.Name {
		return nil
	}
	return p
}

// workflowDerivesPRs reports whether owner/repo is bound to a workflow
// model whose rules derive PR state (derivation mode rules): its PRs have a
// stage whatever the auto-merge lanes think of them.
func (c *Engine) workflowDerivesPRs(owner, repo string) bool {
	p := c.workflowProfile(owner, repo)
	return p != nil && p.Mode == workflowmodel.DerivationRules
}

// observeWorkflowModelPRs records, on the workflow lane, every open PR of a
// rules-mode bound repository that no auto-merge lane recorded since the
// last drain. The lanes skip a repository with auto-merge off (every
// repository below ACMM L6) before listing its PRs, so without this the
// stage pass never saw a PR there and the model's PR rules never ran: the
// deliverable PR carried no stage or whose-turn label while its request
// issue was staged (hivecommons/hive#19768). A listing failure is logged
// and the repository waits for the next pass.
func (c *Engine) observeWorkflowModelPRs(ctx context.Context, tracker *StageTracker) {
	if c == nil || c.stageEngine == nil || c.stageEngine.WorkflowFor == nil || tracker == nil {
		return
	}
	for _, repo := range c.activeRepos() {
		owner, name := c.transport.SplitRepo(repo)
		if owner == "" || name == "" || !c.workflowDerivesPRs(owner, name) {
			continue
		}
		prs, skipReason, err := c.openPullRequests(ctx, owner, name, nil)
		if err != nil {
			c.warn("stage labels: workflow lane could not list open PRs", "repo", repo, "error", err)
			continue
		}
		if skipReason != "" {
			c.debug("stage labels: workflow lane skipped repo", "repo", repo, "reason", skipReason)
			continue
		}
		for _, pr := range prs {
			if pr == nil || pr.GetNumber() <= 0 || tracker.has(stageKey(owner, name, pr.GetNumber())) {
				continue
			}
			reason := prstage.StageReasonWorkflowModel
			if pr.GetDraft() {
				// The model's `draft` fact is read from this reason.
				reason = "draft"
			}
			c.recordStage(stageLaneWorkflow, repo, owner, name, pr, reason, false, nil)
		}
	}
}

// ApplyStageLabels runs the reconcile pass on a one-shot engine. The
// tracker and store are process-shared, so observations recorded by the
// lanes' own one-shot engines earlier in the cycle are what it applies.
func ApplyStageLabels(ctx context.Context, transport Transport, opts Options) (StageLabelResult, error) {
	return New(transport, opts).ApplyStageLabels(ctx)
}
