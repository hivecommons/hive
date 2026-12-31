package review

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/outputschema"
	"github.com/hivecommons/hive/pkg/review/autoscale"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

const (
	DefaultMaxParallelReviews = 5
	ReviewDispatchStateFile   = "review-dispatch-state.json"
	RecentDispatchTTL         = 24 * time.Hour
	// DefaultDispatchStateDir is the durable data dir. It matches the path the
	// knowledge engine and the dashboard config overlay already persist to,
	// which on a hosted spoke is the PersistentVolumeClaim.
	DefaultDispatchStateDir = "/data"
	DefaultFixerAgent       = "scanner"
	reviewRoleToken         = "review"
	// DefaultPendingReviewTTL is how long a dispatched review may sit without
	// a verdict before its pending entry expires and the perspectives are
	// re-dispatched (review.pending_ttl). A kick turn that dies — model
	// timeout, proxy read timeout, pod restart — leaves no verdict and no
	// error, and without an expiry its pending entries made every perspective
	// look covered forever (hivecommons/hive#12045 sat 3.5h at queue
	// position 1).
	DefaultPendingReviewTTL = 45 * time.Minute
	// DefaultMaxRedispatch is how many times the same head may have its
	// pending reviews expire before the planner stops re-kicking and hands
	// the PR to a human (review.max_redispatch).
	DefaultMaxRedispatch = 3
	// DefaultPendingFixTTL is how long a dispatched fix may sit without a new
	// head before its pending row expires and the next bounded attempt is
	// dispatched. A fixer turn that never pushes leaves no signal, so without
	// an expiry the row excluded the PR forever (hivecommons/hive#14604).
	DefaultPendingFixTTL = 2 * time.Hour
	// HoldReasonDispatchExhausted prefixes the requires_human reason recorded
	// when a head's reviews expired DefaultMaxRedispatch times.
	HoldReasonDispatchExhausted = "review-dispatch-exhausted"
)

// PushCapableFixerFallbacks are the builder lanes PR-branch rework falls back
// to, after the configured fixer candidates, when none of those can push to a
// PR branch (hivecommons/hive#20677). At ACMM L4 the default fixer (scanner)
// is ISSUES_ONLY while quality and ci-maintainer are ISSUES_AND_PRS. A
// fallback is only used when it is a configured, enabled agent whose mode can
// push.
var PushCapableFixerFallbacks = []string{"quality", "ci-maintainer"}

// ReviewDispatchStatePath is where the review swarm records which
// (repo, number, headSHA, perspective) tuples it has already dispatched. It is
// NOT a cache: it is the reviewer's only memory of what it has already looked
// at. PlanDispatch keeps no cursor — it re-walks the actionable PR list from
// the top every cycle and relies on this file to skip the PRs it already
// dispatched, so the parallel budget lands on the NEXT PRs in the queue.
//
// It therefore lives on the durable data dir, not under AgentReportDir
// (/var/run/hive-metrics), which is scratch space for regenerable per-cycle
// artifacts — actionable.json, tokens.json, github-cache.json — on the
// container's ephemeral writable layer. Storing dispatch state there meant
// every pod restart wiped the reviewer's memory: it re-walked the queue from
// the top, re-reviewed the same first PRs, and never advanced to the rest of
// the queue. Once reviewers publish comments, that also re-posts on those same
// PRs. A var (not const) so tests can point it at a temp dir — through
// SetDispatchStatePathForTest, never a bare assignment (see reviewPathMu in
// review.go).
var ReviewDispatchStatePath = filepath.Join(DefaultDispatchStateDir, ReviewDispatchStateFile)

// LegacyReviewDispatchStatePath is the pre-migration location. LoadDispatchState
// falls back to it so a hive upgrading in place keeps the state it already has
// instead of restarting its sweep of the queue from the top.
var LegacyReviewDispatchStatePath = filepath.Join(outputschema.AgentReportDir, ReviewDispatchStateFile)

type AgentCapability struct {
	Name string
	// ReplicaOf is the base agent a derived replica was expanded from.
	ReplicaOf      string
	Enabled        bool
	Paused         bool
	OnDemand       bool
	UsesKick       bool
	Role           string
	LaneKeywords   []string
	DetectKeywords []string
	Aliases        []string
	// Backend/Model are the agent's own launch backend and model: what the
	// "pinned" review_models fallback returns, and what a verdict with no
	// review_model of its own is attributed to.
	Backend string
	Model   string
	// ReviewModels is agents.<name>.review_models. The swarm applies it per
	// perspective kick exactly as the cadence kick applies it per PR line.
	ReviewModels config.ReviewModelsConfig
	// ReviewHead is the head key when this agent was derived from a base's
	// review_heads (config.AgentConfig.ReviewHead), and ReviewHeadOf that
	// base. HasReviewHeads marks the base itself and its plain replicas: the
	// agents that declare heads and are kept out of head dispatch
	// (hivecommons/hive#13542).
	ReviewHead     string
	ReviewHeadOf   string
	HasReviewHeads bool
	// Draining marks a reviewer the autoscaler is retiring
	// (hivecommons/hive#14685): it finishes what it has but is handed no
	// new review, exactly as if it were paused.
	Draining bool
	// Adjudicates marks the adjudicator (config.AgentAdjudicates). It
	// carries the reviewer role to reach its own lane, so without a
	// review.reviewer_agents list that role does not make it a reviewer
	// (hivecommons/hive#28781).
	Adjudicates bool
}

// CapabilityFromConfig builds the dispatcher's view of one configured lane
// from its agents.<name> entry. Every site that hands an agent to the review
// package goes through here so a field added to AgentCapability is populated
// everywhere at once. Callers layer runtime state (an agent-manager pause) on
// top of the result.
func CapabilityFromConfig(name string, ac config.AgentConfig) AgentCapability {
	return AgentCapability{
		Name:           name,
		ReplicaOf:      ac.ReplicaOf,
		Enabled:        ac.Enabled,
		Paused:         ac.Paused,
		OnDemand:       ac.OnDemand,
		UsesKick:       ac.UsesGovernorKick(),
		Role:           ac.Role,
		LaneKeywords:   ac.LaneKeywords,
		DetectKeywords: ac.DetectKeywords,
		Aliases:        ac.Aliases,
		Backend:        ac.Backend,
		Model:          ac.Model,
		ReviewModels:   ac.ReviewModels,
		ReviewHead:     ac.ReviewHead,
		ReviewHeadOf:   reviewHeadBase(ac),
		HasReviewHeads: len(ac.ReviewHeads) > 0 && !ac.IsReviewHead(),
		Adjudicates:    config.AgentAdjudicates(name, ac),
	}
}

// reviewHeadBase is the base agent a review head was derived from, so that
// review.reviewer_agents naming the base admits its heads
// (hivecommons/hive#13542). Empty for every other agent.
func reviewHeadBase(ac config.AgentConfig) string {
	if ac.IsReviewHead() {
		return ac.ReplicaOf
	}
	return ""
}

// baseOf is the lane an agent's reviewer identity resolves to: the base agent
// for a replica, otherwise the agent itself (config.AgentConfig.BaseName).
func baseOf(a AgentCapability) string {
	if a.ReplicaOf != "" {
		return a.ReplicaOf
	}
	return a.Name
}

type DispatchOptions struct {
	RequireApproval    bool
	FanOut             bool
	MaxParallelReviews int
	// MaxPerspectivesPerPR caps how many perspectives one PR receives for a
	// given head SHA, across cycles rather than within a single one. Each
	// perspective is a separate review comment, so this is the control over
	// how much review traffic a single pull request attracts.
	// Zero means DefaultMaxPerspectivesPerPR.
	MaxPerspectivesPerPR int
	// AutoMergeLabel is the hive's governor.labels.automerge value: the label
	// a merger or owner queue action applies to a PR. With
	// MergeApprovalLabels it names the heads that are already settled for
	// merge, which the planner does not queue for review. Empty means the
	// default (`lgtm`).
	AutoMergeLabel string
	// HoldLabels are the configured names of the hold-class labels (the
	// sentinel alert, needs-human). SettledForMerge appends them to the
	// built-in names, so a hive that renamed either label still never settles
	// a held head.
	HoldLabels []string
	// Perspectives is the set this hive reviews with, including any it
	// defines itself. The zero value means the built-in defaults.
	Perspectives PerspectiveSet
	// PerspectivesFor resolves the perspective set for one repository (e.g.
	// from its bound workflow). Nil uses Perspectives for every repository.
	PerspectivesFor func(repo string) PerspectiveSet
	// CombinedPerspectives dispatches ONE kick covering every perspective a PR
	// still needs, instead of one kick per perspective.
	//
	// It exists because breadth and quiet were in direct conflict. One kick
	// per perspective meant five agent sessions and five review comments on a
	// single PR, and capping that (max_perspectives_per_pr, #7562) bought
	// quiet by never reviewing four of the five perspectives at all. Reviewing
	// all of them in one session costs one comment, and reads the diff and its
	// surrounding tree once rather than five times.
	//
	// The verdicts stay separate: the reviewer emits one per perspective, and
	// any single one of them can still withhold approval.
	CombinedPerspectives bool
	ReviewerAgents       []string
	FixerAgent           string
	FixerFallbackAgents  []string
	// FixerAvailable optionally filters repair candidates by runtime liveness.
	// Nil preserves the existing capability-only selection.
	FixerAvailable func(string) bool
	// FixerModePaused reports a fix candidate the governor pauses in its
	// current mode (governor.Governor.AgentPausedByMode). Such an agent is
	// skipped like a config-paused one and the next candidate is tried: the
	// eval cycle's governor gate never kicks it, so a fix planned for it was
	// dropped every cycle (hivecommons/hive#26536). Nil keeps the old
	// selection.
	FixerModePaused func(agent string) bool
	// FixerHeld reports, for a PR the planner is about to fix-kick, that a
	// lane worker or a relay is fixing it right now, and who holds it. The
	// resident fixer then yields: the fix is not kicked this cycle (the
	// exclusion is retryable backpressure, never a human hold), so one PR
	// has one worker across hive agents, relays and lane workers
	// (hivecommons/hive#26253). Fed from the one-fixer rule's own live
	// reads (a live lane fix claim, a live fix dispatch). Nil keeps the
	// old behaviour: the planner never asks.
	FixerHeld func(repo string, number int) (holder string, held bool)
	// FixerPushBlocked reports a candidate whose mode cannot push to a PR
	// branch (config.AgentPushBlocked). Such an agent never receives fix
	// rework: its token cannot push, so the rework could never land
	// (hivecommons/hive#20677). A PR with no push-capable candidate is held
	// for a human at once. Nil keeps the old selection.
	FixerPushBlocked func(string) bool
	// FixerExtraLanes are further push-capable agents tried after the built-in
	// PushCapableFixerFallbacks when every configured fixer cannot push
	// (hivecommons/hive#24923).
	FixerExtraLanes []string
	// FixerLanePushCapable admits a PushCapableFixerFallbacks lane. The lanes
	// are tried only after a configured candidate was skipped as
	// push-blocked, so a hive where nobody is blocked routes exactly as
	// before. Nil never tries them.
	FixerLanePushCapable func(string) bool
	// FixerPushesWorkflows reports whether agent may push .github/workflows/**
	// to repo (owner/repo): its scoped token asks for the Workflows
	// permission (config.AgentPushesWorkflows) and it serves repo
	// (config.AgentServesRepo). A fix for a PR that edits a workflow file goes
	// to the first candidate that can: GitHub refuses that push from any other
	// token, so the fix is done and then lost. Nil keeps the candidate order
	// as it is.
	FixerPushesWorkflows func(agent, repo string) bool
	// PRChangedFiles lists a PR's changed paths (known false when they could
	// not be read). The planner calls it only while planning a fix kick whose
	// first candidate cannot push workflow files and some other candidate
	// can, and only when pr.ChangedFilesKnown is false.
	PRChangedFiles func(pr PullRequest) (paths []string, known bool)
	// WorkflowsLanes lists the lanes serving repo (owner/repo) whose token can
	// push workflow files, in order (config.WorkflowsCapableLanes). They are
	// the last fixer candidates for a PR that edits one, each held to the same
	// checks as the rest.
	WorkflowsLanes func(repo string) []string
	ProjectOrg     string
	AIAuthor       string
	// AppLogin is this hive's GitHub App bot login ("<slug>[bot]", "" when
	// no App is installed). With AIAuthor it is what a PR opened by the hive
	// itself carries, so neither is ever another bot (otherBotAuthor).
	AppLogin string
	// PostComments carries config.ReviewConfig.PostComments into the prompt
	// builder, so reviewers are told to publish their verdict on the PR.
	PostComments bool
	// WritingGuideSection carries project.writing_guide into review-swarm
	// prompt builders, matching template-based issue/PR filing kicks.
	WritingGuideSection string
	// ReviewBotLogins carries classification.review_bots.logins into the
	// prompt builder, so reviewers read and answer those bots' unresolved
	// threads (hivecommons/hive#9360).
	ReviewBotLogins      []string
	ReviewBotMinPriority string
	// BlockAt carries review.severity.block_at into the prompt builder
	// (PromptOptions.BlockAt).
	BlockAt string
	// VerifyOwnBlockingNotes carries review.own_threads.resolve_fixed_blocking
	// into the prompt builder (PromptOptions.VerifyOwnBlockingNotes), so every
	// review asked for while it is on re-checks the hive's open blocking
	// notes (hivecommons/hive#21694).
	VerifyOwnBlockingNotes bool
	// PerspectiveModels is review.perspective_models: a backend/model that
	// replaces the reviewer's review_models pool for the named perspective.
	// The reviewer's exclusions and fallback still apply to it.
	PerspectiveModels map[string]config.ReviewModelPoolEntry
	// BotAuthorRoute is review.bot_authors / bot_author_model /
	// bot_author_full_review_paths: the cheaper model a review of a PR opened
	// by a listed bot runs with. Off when its Model is empty.
	BotAuthorRoute BotAuthorRoute
	// AllAuthors is a no-op kept for configs that still set
	// review.all_authors. Every open PR is reviewed regardless of author
	// (hivecommons/hive#12974); the planner never reads this field.
	//
	// Deprecated: review dispatch no longer filters by author.
	AllAuthors bool
	// FixHumanPRs mirrors review.fix_human_prs. It no longer lets a fix kick
	// push onto a PR this hive's agents did not open: that commit would be
	// signed off by the hive, not the PR author, and the squash sign-off gate
	// rejects it as bot-signoff — a red only the author can clear
	// (hivecommons/hive#12897). Such a PR gets its review published with the
	// fix as a suggestion or patch block whichever way this is set; the value
	// is kept so the withheld-fix audit can say which way it was. AllAuthors
	// never implies pushing either (hivecommons/hive#8421).
	FixHumanPRs bool
	// AcknowledgeNoFindings carries config.ReviewConfig.AcknowledgeNoFindings
	// into the prompt builder, so a clean review still leaves a record.
	AcknowledgeNoFindings bool
	// ReviseRepos allowlists repos whose existing verdicts may be revisited
	// and whose reviews may be corrected in place. See
	// config.ReviewConfig.ReviseRepos.
	ReviseRepos []string
	// ReviseVerdictsBefore re-opens verdicts recorded before this instant for
	// a fresh review even though the PR's head SHA has not moved. Zero
	// disables revisiting entirely.
	ReviseVerdictsBefore time.Time
	// PendingTTL is how long a pending review entry stays authoritative with
	// no verdict for its head before it expires and is re-dispatched. Zero
	// means DefaultPendingReviewTTL; negative disables expiry.
	PendingTTL time.Duration
	// MaxRedispatch caps how many times one head's pending reviews may expire
	// before the PR is held for a human instead of re-kicked. Zero means
	// DefaultMaxRedispatch.
	MaxRedispatch int
	// AgentGitHubRefusal, when set, is the hive GitHub proxy's record of the
	// agents it refused for agents.github_api_hourly_cap or
	// github.agent_reserve_floor. An expiry whose every row went to an agent
	// refused after the row was sent is the cap's doing, not the
	// reviewer's: it waits for the refusal to clear and counts against
	// MaxCapRedispatch instead of MaxRedispatch (see expireCapCaused).
	AgentGitHubRefusal AgentGitHubRefusal
	// MaxCapRedispatch caps the expiries the agent cap caused for one head.
	// Zero means DefaultMaxCapRedispatch.
	MaxCapRedispatch int
	// PendingFixTTL is how long a pending fix row stays authoritative with
	// no new head before the next bounded attempt replaces it
	// (review.pending_fix_ttl). Zero means
	// DefaultPendingFixTTL; negative disables expiry. Attempts are capped by
	// escalation.MaxReEngagements plus the reroute budget below.
	PendingFixTTL time.Duration
	// ExhaustedRerouteAttempts is the effective number of fix attempts past
	// escalation.MaxReEngagements the reroute policy may spend on fixer
	// agents the PR's recorded attempts never ran on
	// (review.fix_exhausted_reroute_attempts; cmd/hive passes the resolved
	// value). Zero disables the reroute: the cap parks the head as before.
	ExhaustedRerouteAttempts int
	// HeadMaxRetries caps how many times one review head's expired review of a
	// perspective is re-sent (review.head_max_retries). Zero means
	// MaxRedispatch.
	HeadMaxRetries int
	// DeltaRereview is review.delta_rereview: a PR with a verdict at an
	// earlier head is re-reviewed against the diff between that head and the
	// current one (planDelta), and a trivial delta re-stamps the earlier
	// verdict instead of running a session. DeltaTrivialLines is the
	// threshold for that skip (0 means DefaultDeltaTrivialLines, negative
	// disables it); DeltaMaxAge is how old a changes_requested verdict with
	// findings may be and still anchor a delta (0 means DefaultDeltaMaxAge).
	DeltaRereview     bool
	DeltaTrivialLines int
	DeltaMaxAge       time.Duration
	// ProviderBudgetExceeded is the inference budget latch and
	// ProviderHeadroomPct the lowest remaining provider quota: the inputs
	// the reviewer autoscaler's provider guards read. While either guard
	// would refuse a scale-up, spare slots are not spent on pending-CI heads
	// (ReviewPriorityCIPendingSpare); every other band is unaffected
	// (hivecommons/hive#21830). ProviderHeadroomKnown is false when no
	// provider has a reading, so the zero value never holds anything.
	ProviderBudgetExceeded bool
	ProviderHeadroomKnown  bool
	ProviderHeadroomPct    float64
	Agents                 []AgentCapability
	Now                    time.Time
	// RecordedReports are the perspective reports on disk for the planned
	// PRs (RecordedReportsFor). A head with no aggregate yet treats the ones
	// for its current head and body, received within the pending TTL, as
	// delivered: the relay recorded them after this cycle's collect, and
	// asking again would run a second review of a head already judged.
	RecordedReports []RecordedReport

	// AnsweredHeadsOnly plans the heads a trusted maintainer answered
	// (PullRequest.HumanChangeRequest on the current head) even when review
	// dispatch is off (RequireApproval or FanOut unset): the answer is
	// handed to the author agent as a fix kick, and nothing else is planned,
	// reviewed or pruned. Without it a `/hive decision <instruction>` on a
	// hive that does not require review approval was recorded, the PR moved
	// to 070-fixing, and no agent was ever told (Danathar/dns-failover#155).
	AnsweredHeadsOnly bool

	// WithholdCIPendingSpare keeps review kicks off PR heads whose CI is
	// still running (ReviewPriorityCIPendingSpare) even above the provider
	// floor; such a head is reviewed once its CI settles and it falls into a
	// normal band. The caller decides it from review.spare_ci_pending and
	// provider headroom (hivecommons/hive#21829). False keeps the historical
	// behaviour.
	WithholdCIPendingSpare bool
}

// SpareCIPendingSettingHold is the SpareCIPendingHeld reason when
// review.spare_ci_pending, not the provider floor, holds a pending-CI head
// (hivecommons/hive#21829).
const SpareCIPendingSettingHold = "review.spare_ci_pending"

// spareCIPendingGuard names what holds the ci-pending-spare band this cycle:
// the autoscale provider guard when the floor is down, else
// SpareCIPendingSettingHold when the setting withholds it, else "" when spare
// slots may go to it.
func (o DispatchOptions) spareCIPendingGuard() string {
	headroom := float64(-1)
	if o.ProviderHeadroomKnown {
		headroom = o.ProviderHeadroomPct
	}
	if guard := autoscale.ProviderGuard(o.ProviderBudgetExceeded, headroom); guard != "" {
		return guard
	}
	if o.WithholdCIPendingSpare {
		return SpareCIPendingSettingHold
	}
	return ""
}

type DispatchState struct {
	GeneratedAt time.Time         `json:"generated_at"`
	Pending     []PendingReview   `json:"pending_reviews,omitempty"`
	Recent      []RecentReview    `json:"recent_reviews,omitempty"`
	Fixes       []PendingFix      `json:"pending_fixes,omitempty"`
	FixAttempts []FixAttempt      `json:"fix_attempts,omitempty"`
	Human       []HumanReviewHold `json:"requires_human,omitempty"`
	// Withheld records the PR heads whose fix kick was refused because the PR
	// is not hive-authored. Keyed by head SHA like
	// Fixes, so each refusal is reported (and audited) once per head rather
	// than on every eval cycle, and a new push earns a fresh decision.
	Withheld []WithheldFix `json:"withheld_fixes,omitempty"`
	// Redispatches counts, per head, how many times its pending reviews
	// expired without a verdict. It is what turns a dead reviewer into a
	// bounded number of retries and then a human hold, rather than either an
	// indefinite stall or an endless re-kick.
	Redispatches []RedispatchCount `json:"redispatches,omitempty"`
	// CapRedispatches counts, per head, the expiries the agent GitHub API
	// cap caused (expireCapCaused). They are kept apart from Redispatches so
	// a reviewer capped for a few hours does not spend max_redispatch and
	// ask a person, while a reviewer capped for good still ends in a hold.
	CapRedispatches []RedispatchCount `json:"cap_redispatches,omitempty"`
	// Review heads (hivecommons/hive#13542). HeadRetries counts each
	// (PR head, perspective, head)'s expiries against review.head_max_retries;
	// MissingHeads are the heads that ran out while another head answered,
	// which the decision step proceeds without; Acknowledged are the PR heads
	// whose no-findings acknowledgement was already posted under the skip rule.
	HeadRetries  []HeadRetryCount   `json:"head_retries,omitempty"`
	MissingHeads []MissingHead      `json:"missing_heads,omitempty"`
	Acknowledged []AcknowledgedHead `json:"acknowledged,omitempty"`
	// RevisitStarved counts, per head, the consecutive cycles in which a
	// changes_requested verdict was sent down the revisit path instead of
	// the fix path. At RevisitStarvationCycles the planner forces the fix
	// (hivecommons/hive#14665). Cleared when the head is settled normally.
	RevisitStarved []RevisitStarvation `json:"revisit_starved,omitempty"`
	// Waits records, per head, the consecutive cycles in which the head
	// still owed perspectives but got no reviewer (plan.Waiting). Without
	// it a half-reviewed head could starve indefinitely behind the webhook
	// PRs the caller moves to the front of every cycle, and the stall was
	// invisible: nothing recorded that the head had been passed over. At
	// ReviewWaitStarvationCycles the planner moves the head ahead of the
	// rest of the list; the record is dropped once it is dispatched or
	// settled.
	Waits []ReviewWaitRecord `json:"review_waits,omitempty"`
	// ProviderHolds records, per head, the intervals during which the
	// planner withheld the head's review for a provider guard
	// (plan.SpareCIPendingHeld with an autoscale guard reason). Unlike
	// Waits a record survives its hold ending (EndedAt is stamped), so the
	// review queue can expose the whole interval as throttled_intervals
	// (hivecommons/hive#24919); pruneState drops it with the head.
	ProviderHolds []ProviderHoldRecord `json:"provider_holds,omitempty"`
	// CheckRecovered records, per head of another bot's PR, the required
	// checks that were red when its changes_requested verdict arrived,
	// and when the one re-review their recovery earns was asked
	// (CheckRecoveredRevisit). It is what keeps that re-review to one per
	// head, across restarts too.
	CheckRecovered []CheckRecoveredRevisit `json:"check_recovered_revisits,omitempty"`
	// ReviewErrors counts, per head, the reviews that failed for a hive-side
	// reason, which sets the backoff before the next retry
	// (hivecommons/hive#21213). Dropped once the head gets a real verdict.
	ReviewErrors []ReviewErrorRetry `json:"review_errors,omitempty"`
}

// ReviewWaitRecord is the durable form of ReviewWait: the per-head count of
// consecutive cycles a head with perspectives still owed got no reviewer.
type ReviewWaitRecord struct {
	Repo    string    `json:"repo"`
	Number  int       `json:"number"`
	HeadSHA string    `json:"head_sha,omitempty"`
	Reason  string    `json:"reason"`
	Cycles  int       `json:"cycles"`
	FirstAt time.Time `json:"first_at"`
	LastAt  time.Time `json:"last_at"`
}

// ReviewWaitStarvationCycles is how many consecutive cycles a head may wait
// for a reviewer before the planner walks it ahead of every other PR,
// including the webhook-event PRs the caller promoted. Three cycles is long
// enough that an ordinary busy cycle never reorders the queue, and short
// enough that a head is not left half-reviewed for an hour while fresher PRs
// keep taking the free reviewers (hivecommons/hive#15229).
const ReviewWaitStarvationCycles = 3

// ProviderHoldRecord is the durable form of one provider-guard hold: the
// interval during which the planner withheld a PR head's review because the
// provider floor was down. Kept after the hold ends (unlike Waits) so the
// review queue can expose the whole interval (hivecommons/hive#24919).
type ProviderHoldRecord struct {
	Repo    string `json:"repo"`
	Number  int    `json:"number"`
	HeadSHA string `json:"head_sha,omitempty"`
	// Reason is the autoscale guard name that held the head
	// (GuardProviderHeadroom or GuardProviderBudget).
	Reason  string    `json:"reason"`
	FirstAt time.Time `json:"first_at"`
	LastAt  time.Time `json:"last_at"`
	// EndedAt is when the hold lifted; zero while the hold is still on.
	EndedAt time.Time `json:"ended_at,omitzero"`
}

// PerspectiveRun is one perspective's dispatch timing on a PR head: when the
// planner asked for it and, once the verdict was collected, when it was
// collected. It backs the review queue's per-head timing fields
// (hivecommons/hive#24919).
type PerspectiveRun struct {
	Perspective Perspective `json:"name"`
	Dispatched  time.Time   `json:"started_at"`
	// Confirmed is when the verdict was collected; zero while the
	// perspective is still in flight.
	Confirmed time.Time `json:"done_at,omitzero"`
}

// ProviderHoldInterval is one interval during which a PR head's review was
// withheld for a provider guard, as the review queue exposes it
// (hivecommons/hive#24919).
type ProviderHoldInterval struct {
	Reason  string    `json:"reason"`
	StartAt time.Time `json:"start"`
	// EndAt is when the hold lifted; zero while the hold is still on.
	EndAt time.Time `json:"end,omitzero"`
}

// RevisitStarvation is the per-head counter behind RevisitStarvationCycles.
type RevisitStarvation struct {
	Repo    string    `json:"repo"`
	Number  int       `json:"number"`
	HeadSHA string    `json:"head_sha,omitempty"`
	Reason  string    `json:"reason"`
	Cycles  int       `json:"cycles"`
	LastAt  time.Time `json:"last_at"`
}

// ForcedFix is a fix kick the planner took despite a revisit being due,
// because the head had been starved of its fix for RevisitStarvationCycles
// consecutive cycles. The caller logs each one.
type ForcedFix struct {
	Repo    string
	Number  int
	HeadSHA string
	Reason  string
	Cycles  int
}

// RedispatchCount is the per-head expiry counter behind review.max_redispatch.
type RedispatchCount struct {
	Repo        string    `json:"repo"`
	Number      int       `json:"number"`
	HeadSHA     string    `json:"head_sha,omitempty"`
	Count       int       `json:"count"`
	LastExpired time.Time `json:"last_expired_at"`
}

// ExpiredPending is one pending review the planner dropped this cycle because
// it outlived PendingTTL with no verdict. The caller logs each so a reviewer
// that keeps dying is visible in the governor log, not only in the state file.
type ExpiredPending struct {
	Repo        string
	Number      int
	HeadSHA     string
	Perspective Perspective
	Agent       string
	Dispatched  time.Time
	Age         time.Duration
	// Count is the head's expiry count after this one: its max_redispatch
	// count, or its cap count when CapCaused.
	Count int
	// CapCaused marks an expiry the agent GitHub API cap caused; it counts
	// against MaxCapRedispatch, not MaxRedispatch.
	CapCaused bool
}

// WithheldFix is a fix kick the planner declined to dispatch. It carries what
// the audit trail needs to explain the silence: which PR, who opened it, and
// the setting that once allowed the push.
type WithheldFix struct {
	Repo    string `json:"repo"`
	Number  int    `json:"number"`
	HeadSHA string `json:"head_sha,omitempty"`
	Author  string `json:"author,omitempty"`
	Setting string `json:"setting"`
	// SettingEnabled is the value Setting had when the fix was withheld. On
	// is still withheld: the push would fail the squash sign-off gate
	// (hivecommons/hive#12897).
	SettingEnabled bool      `json:"setting_enabled,omitempty"`
	Reason         string    `json:"reason"`
	Withheld       time.Time `json:"withheld_at"`
	// CarriedFrom is the earlier head whose verdict a delta re-stamp carried
	// onto this one without a review session. Nothing was published for
	// this head; the review the author can read is the one on CarriedFrom.
	CarriedFrom string `json:"carried_from,omitempty"`
	// Excluded is the fix-dispatch exclusion code the refusal recorded
	// (FixDispatchExcluded*), so a reader can tell the cases apart without
	// parsing Reason: FixDispatchExcludedOtherBotAuthor means another bot
	// owns the branch and the hive will not push a fix to this head. Empty
	// on records written before the field existed.
	Excluded string `json:"excluded,omitempty"`
}

// WithheldFixSetting names the config key an operator turns on to let the
// fixer push to PRs the hive did not open. It is what the audit entry cites.
const WithheldFixSetting = "review.fix_human_prs"

// WithheldFixBotSetting is the setting an other-bot withholding cites: the
// review.bot_authors list that named the PR's author as another bot.
const WithheldFixBotSetting = "review.bot_authors"

type PendingReview struct {
	RequestedChanges RequestedChanges `json:"requested_changes,omitempty"`
	Repo             string           `json:"repo"`
	Number           int              `json:"number"`
	HeadSHA          string           `json:"head_sha,omitempty"`
	BodyDigest       string           `json:"body_digest,omitempty"`
	Perspective      Perspective      `json:"perspective"`
	Agent            string           `json:"agent"`
	// Head is the review head key this perspective was dispatched to, empty
	// outside review_heads (hivecommons/hive#13542).
	Head string `json:"head,omitempty"`
	// Decision marks the decision step's dispatch: the base reviewer
	// reconciling the heads' reports for this perspective.
	Decision    bool   `json:"decision,omitempty"`
	AuthorAgent string `json:"author_agent,omitempty"`
	// HiveAuthored is the planner's hiveAuthored answer for the PR at
	// dispatch: App login, attributed agent, attribution trailer, or an
	// adoption the stage reconciler owns. The relay stamps it on the
	// verdict; before hivecommons/hive#15499 it derived the flag from
	// AuthorAgent alone, so an adoption with no agent attribution read as
	// a person's PR and its decision questions were never self-resolved.
	HiveAuthored bool `json:"hive_authored,omitempty"`
	// AuthorModel/ReviewModel are what the planner knew when it dispatched:
	// the PR's attribution-trailer model, and the model the kick told the
	// reviewer to run with (empty when no pool applied). Collect uses them
	// to stamp a verdict whose report omitted either (ModelStamps).
	AuthorModel string `json:"author_model,omitempty"`
	ReviewModel string `json:"review_model,omitempty"`
	// DeltaPreviousHead is the head this dispatch was a delta re-review
	// against (review.delta_rereview); empty for a full review. Collect
	// stamps it onto the verdict (ModelStamps) so the artifact says so.
	DeltaPreviousHead string    `json:"delta_previous_head,omitempty"`
	Dispatched        time.Time `json:"dispatched_at"`
	// Delivered is when ConfirmDelivered saw this row's kick reach its
	// agent; zero until then. The relay reads it (PendingDelivered) to tell
	// the dispatch's own answer from a queue-mode review the agent ran
	// before the kick arrived.
	Delivered time.Time `json:"delivered_at,omitzero"`
}

type RecentReview struct {
	RequestedChanges  RequestedChanges `json:"requested_changes,omitempty"`
	Repo              string           `json:"repo"`
	Number            int              `json:"number"`
	HeadSHA           string           `json:"head_sha,omitempty"`
	BodyDigest        string           `json:"body_digest,omitempty"`
	Perspective       Perspective      `json:"perspective"`
	Agent             string           `json:"agent"`
	Head              string           `json:"head,omitempty"`
	Decision          bool             `json:"decision,omitempty"`
	AuthorAgent       string           `json:"author_agent,omitempty"`
	HiveAuthored      bool             `json:"hive_authored,omitempty"`
	AuthorModel       string           `json:"author_model,omitempty"`
	ReviewModel       string           `json:"review_model,omitempty"`
	DeltaPreviousHead string           `json:"delta_previous_head,omitempty"`
	Dispatched        time.Time        `json:"dispatched_at,omitempty"`
	Confirmed         time.Time        `json:"confirmed_at"`
	Priority          string           `json:"priority,omitempty"`
}

type PendingFix struct {
	Repo       string    `json:"repo"`
	Number     int       `json:"number"`
	HeadSHA    string    `json:"head_sha,omitempty"`
	Agent      string    `json:"agent"`
	Attempts   int       `json:"attempts"`
	Dispatched time.Time `json:"dispatched_at"`
	// RequestSource and RequestID name the maintainer request the fix was
	// kicked for (HumanChangeRequest Source and SourceID), when there was
	// one: a request carried over the hive's own base merge onto a later
	// head is the same request and gets no second kick while this fix is
	// pending (carriedRequestFixPending).
	RequestSource string `json:"request_source,omitempty"`
	RequestID     int64  `json:"request_id,omitempty"`
	// Reroute marks a fix the reroute policy (fix_reroute_grant.go) sent
	// past the re-engagement cap to an agent none of the PR's earlier
	// attempts ran on, so readers can tell a spent reroute from an attempt
	// a direction or regression grant allowed.
	Reroute bool `json:"reroute,omitempty"`
}

type FixAttempt struct {
	Repo       string    `json:"repo"`
	Number     int       `json:"number"`
	HeadSHA    string    `json:"head_sha,omitempty"`
	Agent      string    `json:"agent"`
	Attempts   int       `json:"attempts"`
	Dispatched time.Time `json:"dispatched_at"`
	// Reroute carries PendingFix.Reroute onto the delivered attempt.
	Reroute bool `json:"reroute,omitempty"`
}

type HumanReviewHold struct {
	Repo      string    `json:"repo"`
	Number    int       `json:"number"`
	HeadSHA   string    `json:"head_sha,omitempty"`
	Reason    string    `json:"reason"`
	UpdatedAt time.Time `json:"updated_at"`
}

type DispatchKick struct {
	RequestedChanges RequestedChanges
	Agent            string
	Message          string
	PRRef            string
	Kind             string
	Repo             string
	Number           int
	HeadSHA          string
	BodyDigest       string
	Perspective      Perspective
	AuthorAgent      string
	// HiveAuthored mirrors PendingReview.HiveAuthored for the confirmed
	// (Recent) record.
	HiveAuthored bool
	// Head is the review head key for a head kick (hivecommons/hive#13542).
	Head string
	// Decision marks the decision kick that reconciles the heads' reports.
	Decision bool
	// Perspectives is every perspective this kick covers. It is set only by
	// combined dispatch; Perspective stays populated with the first of them so
	// existing consumers (logging, metrics, kick dedup) keep working unchanged
	// rather than silently seeing an empty perspective.
	Perspectives []Perspective
	// AuthorModel is the PR's attribution-trailer model; ReviewBackend and
	// ReviewModel are what the kick told the reviewer to run with, empty when
	// no review_models pool applied. ReviewModelFallback is true when the
	// agent's fallback (not its pool) chose the model.
	AuthorModel         string
	ReviewBackend       string
	ReviewModel         string
	ReviewModelFallback bool
	// BotAuthorRouted is true when ReviewModel came from review.bot_author_model
	// because the PR's author is a listed bot.
	BotAuthorRouted bool
	// DeltaPreviousHead is set when this kick is a delta re-review against
	// that head (review.delta_rereview); empty for a full review.
	DeltaPreviousHead string
	// Priority is why the PR was placed where it was in this cycle's
	// dispatch order (ReviewPriority*), for the dispatch log.
	Priority string
	// WorkflowsRouted marks a fix kick moved to a candidate that can push
	// .github/workflows/** because the PR edits a workflow file and the
	// agent the candidate order picked cannot. WorkflowsRoutedFrom is that
	// agent, empty when no candidate in the usual order was available.
	WorkflowsRouted     bool
	WorkflowsRoutedFrom string
}

// SkippedReviewModel is a perspective kick the planner withheld because the
// reviewer's review_models fallback is "skip" and no pool entry was eligible
// against the PR's author model. The caller logs and audits each one; it is
// the swarm analogue of the cadence kick dropping the PR from ${PR_LIST}.
type SkippedReviewModel struct {
	Repo        string
	Number      int
	HeadSHA     string
	Perspective Perspective
	Agent       string
	AuthorModel string
}

type DispatchPlan struct {
	ReviewKicks    []DispatchKick
	FixKicks       []DispatchKick
	NewHuman       []HumanReviewHold
	SettledReviews int
	// SkippedReviewModels are perspective kicks withheld under a "skip"
	// review_models fallback this cycle.
	SkippedReviewModels []SkippedReviewModel
	// WithheldFixes are the refusals NEW this cycle — the ones the caller
	// should log and audit. Refusals already recorded in State.Withheld for
	// the same head are not repeated here.
	WithheldFixes []WithheldFix
	// FixExclusions are changes-requested PRs whose fix kick was deliberately
	// not added to FixKicks this cycle. Callers log them so a stuck PR never
	// disappears behind a silent planner branch.
	FixExclusions []FixDispatchExclusion
	// Expired are the pending reviews dropped THIS cycle for outliving
	// PendingTTL without a verdict; their perspectives are re-dispatched in
	// the same plan unless the head's retry budget is exhausted.
	Expired []ExpiredPending
	// Exhausted are the heads that hit MaxRedispatch this cycle and were
	// held for a human instead of re-kicked.
	Exhausted []HumanReviewHold
	// Acknowledgements are the no-findings comments to post this cycle for PR
	// heads the review-heads skip rule settled (every head clean), when
	// review.acknowledge_no_findings is on. The caller posts them.
	Acknowledgements []ReviewAcknowledgement
	// DeltaRestamps are verdicts carried from an earlier head onto the
	// current head without a session this cycle (review.delta_rereview,
	// trivial delta). The caller records them in the verdict artifact
	// (RecordDeltaRestamps) and logs each one.
	DeltaRestamps []DeltaRestamp
	// ForcedFixes are the changes_requested heads whose fix kick was forced
	// this cycle after RevisitStarvationCycles revisit-suppressed cycles.
	ForcedFixes []ForcedFix
	// Waiting are the PRs that needed a review kick this cycle and got none
	// because every eligible reviewer was busy or the parallel budget was
	// spent. They are the reviewer autoscaler's demand signal
	// (hivecommons/hive#14685): one entry per PR, on its current head.
	Waiting []ReviewWait
	// SpareCIPendingHeld are the pending-CI heads that still owed
	// perspectives but were kept out of this cycle's spare review slots
	// because the provider floor is down (DispatchOptions.ProviderBudgetExceeded,
	// ProviderHeadroomPct) or review.spare_ci_pending withholds them
	// (DispatchOptions.WithholdCIPendingSpare). Reason names the autoscale
	// guard, or SpareCIPendingSettingHold for the setting. They are not
	// Waiting: the hold is deliberate, not a reviewer shortage.
	SpareCIPendingHeld []ReviewWait
	// Promoted are the heads this cycle walked ahead of the rest of the
	// list because they had waited ReviewWaitStarvationCycles or more
	// consecutive cycles for a reviewer. The caller logs each one.
	Promoted []ReviewWaitRecord
	// SettledForMerge are the PR heads this cycle left out of the review
	// queue because they already carry the label that makes them
	// merge-eligible (SettledForMerge). They are not Waiting: the decision
	// on the head is made, so no reviewer is owed. The caller logs each one.
	SettledForMerge []ReviewWait
	// RedCISkipped are the heads this cycle left out of the review queue
	// because a gating check was definitely red (PullRequest.CIFailing).
	// They belong to the rework/fix lane: no reviewer slot, review kick or
	// perspective admission is spent on them, and they are not Waiting
	// because nothing is owed to a reviewer. Reason is the
	// ReviewReworkRequired reason naming the failing checks. The caller
	// logs one line per cycle with the count (hivecommons/hive#25168,
	// #25422). A head that goes green re-enters the queue on its own: the
	// verdicts already recorded stay bound to the heads they judged.
	RedCISkipped []ReviewWait
	// CheckRecoveredRevisits are the heads whose one re-review after a
	// recovered required check was asked for THIS cycle. The caller logs
	// each one.
	CheckRecoveredRevisits []CheckRecoveredRevisit
	// CheckRecoveredEnded are the heads whose recovered-check re-review
	// ended THIS cycle (AnsweredAt set). The caller logs each one.
	CheckRecoveredEnded []CheckRecoveredEnd
	// ReviewErrorEscalations are heads whose reviews failed for a hive-side
	// reason ReviewErrorEscalateAfter or more times, reported once per new
	// failure. The caller logs them as a hive health problem for the
	// operator; they are retried, never handed to the repo maintainer.
	ReviewErrorEscalations []ReviewErrorRetry
	State                  DispatchState
}

// ReviewWait is one PR left waiting for a reviewer this cycle.
type ReviewWait struct {
	Repo    string
	Number  int
	HeadSHA string
	Reason  string
}

// Key identifies the wait across cycles: a push to the PR starts a new wait.
func (w ReviewWait) Key() string { return fmt.Sprintf("%s#%d@%s", w.Repo, w.Number, w.HeadSHA) }

const (
	// ReviewWaitNoFreeReviewer: every reviewer eligible for the PR has a
	// review kick in flight.
	ReviewWaitNoFreeReviewer = "no-free-reviewer"
	// ReviewWaitNoParallelSlot: review.max_parallel_reviews is spent.
	ReviewWaitNoParallelSlot = "no-parallel-slot"
	// ReviewSettledForMerge: the head already carries the label that makes
	// it merge-eligible, so no perspective is owed (DispatchPlan.SettledForMerge).
	ReviewSettledForMerge = "settled-for-merge"
	// ReviewReworkRequired prefixes the reason of a head left out of the
	// review queue because a gating check is red (DispatchPlan.RedCISkipped):
	// "rework-required: <failing checks>". It is the same state the review
	// queue payload publishes as review_state.
	ReviewReworkRequired = "rework-required"
)

// reviewReworkReason renders the RedCISkipped reason, naming the failing
// checks when the caller knew them.
func reviewReworkReason(checks []string) string {
	if len(checks) == 0 {
		return ReviewReworkRequired + ": a gating check is red"
	}
	return ReviewReworkRequired + ": " + strings.Join(checks, ", ")
}

// recordWait notes a PR that still has perspectives to review but could not
// be dispatched this cycle. Idempotent per PR.
func (plan *DispatchPlan) recordWait(pr PullRequest, reason string) {
	for _, w := range plan.Waiting {
		if w.Repo == pr.Repo && w.Number == pr.Number {
			return
		}
	}
	plan.Waiting = append(plan.Waiting, ReviewWait{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, Reason: reason})
}

type FixDispatchExclusion struct {
	Repo     string
	Number   int
	HeadSHA  string
	Author   string
	Reason   string
	Attempts int
	// HeldBy names the lane worker or relay a held-by-worker exclusion
	// yielded to (FixDispatchExcludedHeldByWorker): who is fixing the PR in
	// the other channel. Empty for every other reason.
	HeldBy string
}

const (
	FixDispatchExcludedPending           = "pending-fix-already-dispatched"
	FixDispatchExcludedAttemptsExhausted = "fix-attempts-exhausted"
	FixDispatchExcludedNoEnabledFixer    = "no-enabled-fixer"
	// FixDispatchExcludedNoPushCapableFixer: fixer agents exist, but none of
	// them has a mode that can push to the PR branch (hivecommons/hive#20677).
	FixDispatchExcludedNoPushCapableFixer = "no-push-capable-fixer"
	// NoPushCapableFixerHumanDecisionReason is the hold reason recorded for
	// that case. It keeps the "no enabled kick-capable fixer" phrase the fix
	// dispatch status keys on.
	NoPushCapableFixerHumanDecisionReason   = "no enabled kick-capable fixer agent can push to the PR branch"
	FixDispatchExcludedNotHiveAuthored      = "not-hive-authored"
	FixDispatchExcludedNotHiveAuthoredDCO   = "not-hive-authored-squash-signoff"
	FixAttemptsExhaustedHumanDecisionReason = "fix-attempts-exhausted"
	// The revisit reasons name why a changes_requested verdict was sent back
	// to the reviewers instead of the fixer this cycle (hivecommons/hive#14665).
	FixDispatchExcludedRevisitBodyEdited = "verdict-revisit:body-edited"
	FixDispatchExcludedRevisitStale      = "verdict-revisit:stale-reviewer"
	// FixDispatchExcludedRevisitCheckRecovered is another bot's head whose
	// changes_requested verdict arrived while a required check was
	// red, and that check has passed since (checkRecoveredRevisitDue).
	FixDispatchExcludedRevisitCheckRecovered = "verdict-revisit:required-check-recovered"
	// FixDispatchExcludedOtherBotAuthor is a PR another bot opened and
	// keeps regenerating (otherBotAuthor): a fix pushed there is
	// overwritten on the bot's next run, so it spends no fix attempt.
	FixDispatchExcludedOtherBotAuthor = "other-bot-author"
	// FixDispatchExcludedSupersededByHive is a PR the hive adopted by
	// supersession (PullRequest.SupersededByHive): its fixes go to the
	// hive's copy, never to the original's branch.
	FixDispatchExcludedSupersededByHive = "superseded-by-hive-copy"
	// FixDispatchExcludedDuplicateHeld is a PR held as a duplicate of
	// another (PullRequest.DuplicateHeldBy): no push lifts the hold.
	FixDispatchExcludedDuplicateHeld = "held-as-duplicate"
	// FixDispatchExcludedDecisionNoChange is a head a person's `/hive
	// decision <text>` sent to fixing whose fix run was delivered and ended
	// with no new head: the instruction needed no change (it meant "keep it
	// as it is"), so the PR goes back to that person instead of being
	// re-kicked on the same head (hivecommons/hive#23273).
	FixDispatchExcludedDecisionNoChange = "decision-no-change"
	// FixDispatchExcludedHeldByWorker is a PR a lane worker or a relay is
	// fixing right now (DispatchOptions.FixerHeld, the one-fixer rule's live
	// reads): the resident fixer yields rather than pushing to one branch
	// twice (hivecommons/hive#26253). Like a liveness refusal it is
	// retryable backpressure — never a human hold — so the fix is kicked
	// once the other channel's claim or dispatch ends.
	FixDispatchExcludedHeldByWorker = "held-by-lane-worker-or-relay"
	// DecisionNoChangeHumanDecisionReason prefixes the hold recorded for
	// that case; the decision's comment id follows the colon, so a newer
	// decision on the same head is planned again (DecisionNoChangeHoldReason).
	DecisionNoChangeHumanDecisionReason = "decision-needed-no-change"
)

// DecisionNoChangeHoldReason is the hold reason for a decision whose fix
// run pushed no new head: DecisionNoChangeHumanDecisionReason and the
// decision's id.
func DecisionNoChangeHoldReason(requestID int64) string {
	return DecisionNoChangeHumanDecisionReason + ":" + strconv.FormatInt(requestID, 10)
}

func LoadDispatchState(path string) (DispatchState, error) {
	explicit := path != ""
	if !explicit {
		path = DispatchStatePath()
	}
	data, err := os.ReadFile(path)
	if err != nil {
		// One-time migration: a hive that ran before the state moved to the
		// durable dir still has its dispatch record at the legacy scratch
		// path. Read it so the upgrade does not look like amnesia and re-walk
		// the queue from the top. The next WriteDispatchState lands on the
		// durable path, so this fallback stops firing on its own. Only for the
		// default path — an explicit path means a caller (or a test) asked for
		// exactly that file.
		if explicit || !os.IsNotExist(err) || LegacyDispatchStatePath() == path {
			return DispatchState{}, err
		}
		legacy, legacyErr := os.ReadFile(LegacyDispatchStatePath())
		if legacyErr != nil {
			return DispatchState{}, err
		}
		data = legacy
	}
	var state DispatchState
	if err := json.Unmarshal(data, &state); err != nil {
		return DispatchState{}, err
	}
	return state, nil
}

func WriteDispatchState(path string, state DispatchState) error {
	if path == "" {
		path = DispatchStatePath()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func PlanDispatch(prs []PullRequest, artifact Artifact, state DispatchState, opts DispatchOptions) DispatchPlan {
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if (!opts.RequireApproval || !opts.FanOut) && opts.AnsweredHeadsOnly {
		return planAnsweredHeads(prs, artifact, state, opts, now)
	}
	state.GeneratedAt = now
	state = pruneState(state, prs, opts.ProjectOrg)
	state.Pending = pruneUnconfiguredAgents(state.Pending, opts.Agents)
	plan := DispatchPlan{State: state}
	if !opts.RequireApproval || !opts.FanOut {
		return plan
	}
	// Release completed kicks before priority ordering: a later PR's delivered
	// result must not make its reviewer look busy to every earlier PR.
	pendingBefore := len(plan.State.Pending)
	plan.State.Pending = removeCompletedReviews(plan.State.Pending, artifact)
	plan.SettledReviews = pendingBefore - len(plan.State.Pending)
	capable := reviewCapableAgents(opts)
	heads, reviewers := dispatchReviewers(capable)
	headsMode := len(heads) > 0
	maxParallel := opts.MaxParallelReviews
	if maxParallel <= 0 {
		maxParallel = DefaultMaxParallelReviews
	}
	availableSlots := maxParallel
	spareGuard := opts.spareCIPendingGuard()
	prs, plan.Promoted = promoteStarvedWaits(prs, plan.State.Waits, opts.ProjectOrg)
	// recoveredDue are the heads sent down the recovered-check revisit this
	// cycle; markCheckRecoveredAsked spends the ask of those that got a kick.
	recoveredDue := map[string]bool{}
	prs = orderByReviewPriority(prs, plan.Promoted, opts.ProjectOrg, lastReviewWasPreparation(plan.State.Recent))
	for _, pr := range prs {
		pr.Repo = fullRepoName(pr.Repo, opts.ProjectOrg)
		if pr.Number <= 0 || pr.Repo == "" {
			continue
		}
		opts := opts
		if opts.PerspectivesFor != nil {
			opts.Perspectives = opts.PerspectivesFor(pr.Repo)
		}
		// Every open PR is reviewed, whoever opened it — hive agent, human,
		// clanker, dependabot or any other bot (hivecommons/hive#12974). The
		// only switch is whether review itself is on (RequireApproval and
		// FanOut, checked above). Author kind still decides what happens AFTER
		// the verdict: fixPushAllowed and the merge lanes, not this loop.
		revisiting := false
		// checkRecovered is a same-head revisit of another bot's head
		// whose required check recovered (checkRecoveredRevisitDue). It is
		// asked like any revisit, and like one it is never a delta.
		checkRecovered := false
		// recordedOnly: delivered holds only reports the relay recorded
		// after this cycle's collect (recordedDelivered), not an aggregate.
		recordedOnly := false
		var delivered map[Perspective]Verdict
		var deliveredHeads map[Perspective][]string
		var awaiting *Aggregate
		// recordedOwed is what this head's aggregate recorded it was owed
		// (Aggregate.Owed): perspectives asked here, kept after the
		// dispatch rows they were read from are gone.
		var recordedOwed []Perspective
		if answeredHead(pr) {
			plan.answerHead(pr, artifact, opts, now)
			continue
		}
		if approvalAnsweredHead(pr) {
			// A maintainer's `/hive decision approve` stands on this head
			// (hivecommons/hive#22430, the maintainer decision, option A):
			// it overrides the swarm's reject / changes_requested there, so
			// the planner kicks no fix and holds no person, and a hold an
			// earlier verdict placed on the head comes off. The merge gates
			// and the stage engine read the same record.
			plan.approveHead(pr)
			continue
		}
		if SettledForMerge(pr, artifact, opts.AutoMergeLabel, opts.HoldLabels) {
			// The head already carries the approval that makes it
			// merge-eligible, and no hive verdict on it says otherwise. A
			// reviewer asked about it would spend a slot on a decision a
			// person (or the hive's approval lane) already made, and the
			// wait record it would keep alive is what the activity monitor
			// showed as "queued". Recorded, not queued: it is neither
			// Waiting nor a pending kick.
			plan.SettledForMerge = append(plan.SettledForMerge, ReviewWait{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, Reason: ReviewSettledForMerge})
			continue
		}
		if agg, ok := artifact.AggregateForBody(pr.Repo, pr.Number, pr.HeadSHA, pr.BodyDigest); ok {
			plan.liftUnansweredHeadsHold(pr, agg)
			recordedOwed = agg.Owed
			// A verdict normally settles a PR until its head moves. That is
			// right while the reviewer is sound, and a trap once a
			// reviewer-side defect is found: without this, verdicts produced
			// by a known-broken reviewer stay frozen until someone happens to
			// push a commit.
			revisitReason := ""
			// revisitCutoff is the in-flight guard's line: a review of the
			// head dispatched after it is the revisit's own.
			revisitCutoff := opts.ReviseVerdictsBefore
			// recoveredAnswered are the perspectives a recovered-check
			// re-review already has (checkRecoveredRevisitDue).
			var recoveredAnswered map[Perspective]Verdict
			var recoveredHeads map[Perspective][]string
			if len(pr.RequestedChanges) != 0 && len(agg.RequestedChanges) == 0 && agg.Verdict == VerdictApprove {
				// The head was approved before the reviewer was asked for
				// the checklist. Give it a full review, including the points.
				revisitReason, revisitCutoff = "requested-changes", agg.RecordedAt
			} else if staleVerdictRevisitable(pr.Repo, agg, opts) {
				revisitReason = FixDispatchExcludedRevisitStale
			} else if bodyEditedVerdictRevisitable(pr, agg) {
				revisitReason = FixDispatchExcludedRevisitBodyEdited
			} else if due, cutoff, answered, heads := plan.checkRecoveredRevisitDue(pr, agg, opts, now); due {
				revisitReason = FixDispatchExcludedRevisitCheckRecovered
				revisitCutoff = cutoff
				recoveredAnswered, recoveredHeads = answered, heads
			}
			// A revisit re-asks the reviewers; it must not keep the fixer
			// away from a changes_requested head indefinitely. After
			// RevisitStarvationCycles consecutive revisit cycles with no fix
			// kick, the fix path is taken regardless (hivecommons/hive#14665).
			// A recovered-check revisit keeps no fixer away: the head is
			// another bot's, whose fix is withheld either way.
			fixerWaits := revisitReason != "" && revisitReason != FixDispatchExcludedRevisitCheckRecovered && agg.Verdict == VerdictChangesRequested
			forcedFix := false
			if fixerWaits {
				if starved := revisitStarvedCycles(plan.State, pr); starved >= RevisitStarvationCycles {
					plan.ForcedFixes = append(plan.ForcedFixes, ForcedFix{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, Reason: revisitReason, Cycles: starved})
					revisitReason = ""
					forcedFix = true
				}
			}
			if revisitReason == "" {
				plan.State.RevisitStarved = removeRevisitStarvedForHead(plan.State.RevisitStarved, pr)
				if agg.Verdict == VerdictIncomplete {
					// Every perspective that reported approved; some never
					// reported. The head is not settled, it is under-asked:
					// keep the delivered perspectives off the pending list
					// (their reports exist) and let the normal missing-
					// perspective path below re-ask only for the rest, under
					// the same TTL and max_redispatch budget as any head.
					if strings.TrimSpace(agg.BodyDigest) == strings.TrimSpace(pr.BodyDigest) {
						delivered = agg.Perspectives
						deliveredHeads = agg.Heads
						if agg.AwaitingDecision {
							a := agg
							awaiting = &a
						}
					}
					if plan.redispatchExhausted(pr) {
						continue
					}
					if headsMode {
						plan.expireHeadPending(pr, opts, deliveredHeads, now)
					}
					plan.expirePending(pr, opts, now)
					if agg.ReviewError {
						// A hive-side failure is not a decision for a person:
						// drop any hold an earlier requires_human reading left,
						// and re-ask the failed perspectives once the backoff
						// has elapsed (hivecommons/hive#21213).
						plan.State.Human = removeHiveSideFailureHolds(plan.State.Human, pr)
						if !plan.reviewErrorRetryDue(pr, agg, now) {
							continue
						}
					}
				} else {
					// A forced fix leaves the in-flight revisit's pending
					// entries alone: the relay binds its verdicts to them.
					if !forcedFix {
						plan.State.Pending = removePendingForHead(plan.State.Pending, pr)
					}
					plan.State.ReviewErrors = removeReviewErrorsForHead(plan.State.ReviewErrors, pr)
					if headsMode {
						plan.acknowledgeSkippedDecision(pr, agg, opts, now)
					}
					switch agg.Verdict {
					case VerdictChangesRequested:
						if fixPushAllowed(pr, opts) {
							plan.dispatchFix(pr, agg, artifact, opts, now)
						} else {
							plan.withholdFix(pr, agg, opts, now)
						}
					case VerdictRequiresHuman, VerdictReject:
						plan.holdForHuman(pr, agg, now)
					}
					continue
				}
			} else {
				checkRecovered = revisitReason == FixDispatchExcludedRevisitCheckRecovered
				if checkRecovered {
					recoveredDue[checkRecoveredKey(pr.Repo, pr.Number, pr.HeadSHA)] = true
					// Asked one perspective at a time, the re-review must
					// not ask again the ones that answered it or that it
					// already kicked.
					delivered, deliveredHeads = recoveredAnswered, recoveredHeads
				}
				if fixerWaits {
					plan.noteRevisitStarvation(pr, revisitReason, now)
				}
				// Pending entries are the lifetime record of what this head has
				// already been asked, and a PR with a verdict always has them —
				// so left in place they make every perspective look covered and
				// the revisit silently never dispatches. Clear them so the whole
				// set is asked again. But only once: a revisit already in flight
				// shows as entries dispatched after the cutoff, and clearing
				// those would re-kick the same PR every cycle until its new
				// verdict lands.
				if revisitInFlight(plan.State, pr, revisitCutoff) {
					// A revisit whose reviewer died is stuck the same way an
					// unreviewed head is: the stale verdict stands and nothing
					// re-asks. Let the TTL release it.
					// Only the entries that outlived the TTL were dropped; the
					// rest are perspectives still owed or already answered, so
					// they stay and only the missing ones are re-asked.
					if dropped := plan.expirePending(pr, opts, now); !dropped {
						continue
					}
				} else {
					plan.State.Pending = removePendingForHead(plan.State.Pending, pr)
				}
				// Ask for an in-place correction only where the publish side
				// will accept one. The stale-verdict path is allowlisted by
				// construction, but a body-only edit re-arms review in any
				// repo, and the watcher refuses --revise outside
				// review.revise_repos as terminal (errReviseNotAllowlisted):
				// the finished review is discarded, the pending entry expires,
				// and after max_redispatch tries the PR parks as
				// review-dispatch-exhausted. Outside the allowlist the
				// re-review posts and records like any other review.
				revisiting = reviseRepoAllowed(pr.Repo, opts.ReviseRepos)
			}
		} else if plan.redispatchExhausted(pr) {
			continue
		} else {
			if headsMode {
				plan.expireHeadPending(pr, opts, nil, now)
			}
			plan.expirePending(pr, opts, now)
			// A verdict the relay recorded after this cycle's collect is a
			// review of this head that already happened; only the
			// perspectives it did not answer are owed.
			if recorded := recordedDelivered(pr, opts, now); len(recorded) > 0 {
				delivered = recorded
				recordedOnly = true
			}
		}
		// A head whose gating CI is definitely red is rework, not review.
		// No reviewer slot, review kick, perspective admission or delta
		// restamp is spent on it: it goes to the fix lane, which already
		// owns red heads, and it re-enters this queue by itself once a
		// green head exists. This sits AFTER the aggregate branch above, so
		// a red changes_requested head still gets its fix kick there, and
		// BEFORE every review kick below, so an in-flight verdict at the
		// red head is left exactly as recorded (hivecommons/hive#25168:
		// a red head consumed all five reviewer slots; #25422: a verdict
		// recorded against a red head parked it). A pending head
		// (CIPending, nothing failed yet) is not red and keeps its
		// ci-pending-spare band.
		if pr.CIFailing {
			plan.RedCISkipped = append(plan.RedCISkipped, ReviewWait{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, Reason: reviewReworkReason(pr.CIFailingChecks)})
			continue
		}
		// Delta re-review: a head whose PR was judged at an earlier head is
		// reviewed against the diff from that head, and a trivial delta
		// carries the earlier verdict forward without a session. Not on a
		// same-head revisit (the prior verdict is the one being redone) and
		// not once this head already has dispatch entries (a review is in
		// flight or partly delivered; the restamp would race it).
		var delta *DeltaContext
		// carried are the perspectives a scoped delta carry keeps from the
		// previous head: they count as delivered for this head, so only the
		// perspectives the delta can move are asked.
		var carried []Perspective
		// Reports recorded after the collect keep the delta re-review for
		// the perspectives still owed; like pending entries, they rule out
		// the restamp, which would race them.
		if len(pr.RequestedChanges) == 0 && !revisiting && !checkRecovered && (delivered == nil || recordedOnly) {
			mode, ctx, prior := planDelta(pr, artifact, plan.State, opts, now)
			switch mode {
			case deltaModeTrivial:
				if !plan.hasPendingForHead(pr) && !recordedOnly {
					plan.DeltaRestamps = append(plan.DeltaRestamps, DeltaRestamp{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, PreviousHead: ctx.PreviousHead, Aggregate: restampAggregate(prior, pr, *ctx, now)})
					continue
				}
				delta = ctx
			case deltaModeScopedCarry:
				// A docs-only delta under a merge-eligible approve: the code
				// perspectives are carried and only the perspectives a docs
				// change moves are reviewed (deltaScopedCarry). The carry is
				// recorded on the new head, not implied, so the next cycle,
				// the merge gate and the dashboard read which perspectives
				// stand and which were re-read.
				if !plan.hasPendingForHead(pr) && !recordedOnly {
					plan.DeltaRestamps = append(plan.DeltaRestamps, DeltaRestamp{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, PreviousHead: ctx.PreviousHead, Aggregate: scopedCarryAggregate(prior, pr, *ctx, ctx.Carried, now)})
				}
				delta, carried = ctx, ctx.Carried
			case deltaModeDelta:
				delta = ctx
			}
		}
		if len(carried) > 0 {
			if delivered == nil {
				delivered = map[Perspective]Verdict{}
			}
			for _, p := range carried {
				delivered[p] = VerdictApprove
			}
		}
		if awaiting != nil && plan.holdUnansweredHeads(pr, *awaiting, opts, now) {
			continue
		}
		// Below the provider floor the autoscaler adds no reviewer, so the
		// ones there are not spent on a head whose CI is still running: it
		// is the head most likely to be pushed again (hivecommons/hive#21830).
		// review.spare_ci_pending (#21829) can withhold those slots above the
		// floor too; the head waits for its CI and returns in a normal band.
		if spareGuard != "" && pr.Priority == ReviewPriorityCIPendingSpare {
			if len(dispatchableMissingPerspectives(plan.State, pr, opts.Perspectives, delivered)) > 0 {
				plan.SpareCIPendingHeld = append(plan.SpareCIPendingHeld, ReviewWait{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, Reason: spareGuard})
			}
			continue
		}
		if availableSlots <= 0 {
			if len(dispatchableMissingPerspectives(plan.State, pr, opts.Perspectives, delivered)) > 0 {
				plan.recordWait(pr, ReviewWaitNoParallelSlot)
			}
			continue
		}
		authorBase := prAuthorBase(pr, opts.Agents)
		asked := askedForPR(plan.State, pr, recordedOwed, opts.Perspectives)
		if prHeads := reviewersForPR(heads, pr.AuthorAgent, authorBase); len(prHeads) > 0 {
			availableSlots = plan.dispatchHeads(pr, prHeads, opts, delivered, deliveredHeads, asked, revisiting, delta, availableSlots, now)
			// Once every head has settled, the base reviews the heads'
			// reports and records the decided verdict (#13542).
			if awaiting != nil {
				availableSlots = plan.dispatchDecision(pr, *awaiting, reviewersForPR(decisionAgents(capable), pr.AuthorAgent, authorBase), opts, revisiting, availableSlots, now)
			}
		}
		// Plain reviewers (none in a hive whose config passed
		// validateReviewHeads with heads on) take the perspectives the heads
		// left unasked, on the ordinary path.
		prReviewers := reviewersForPR(reviewers, pr.AuthorAgent, authorBase)
		if len(prReviewers) == 0 {
			continue
		}
		missing := dispatchableMissingPerspectives(plan.State, pr, opts.Perspectives, delivered)
		if len(missing) == 0 {
			continue
		}
		if availableSlots <= 0 {
			plan.recordWait(pr, ReviewWaitNoParallelSlot)
			continue
		}
		// One kick, every outstanding perspective, one comment. The per-PR cap
		// is deliberately not applied here: it exists to bound how many review
		// COMMENTS one PR collects, and a combined review produces exactly one
		// however many perspectives it covers. Applying it anyway would drop
		// perspectives to buy quiet that has already been bought. Every
		// perspective the kick asks is owed by name until it reports
		// (reviewCoverage), whatever the cap says.
		if opts.CombinedPerspectives {
			reviewer, free := freeReviewer(prReviewers, plan.inFlight(opts, now))
			if !free {
				plan.recordWait(pr, ReviewWaitNoFreeReviewer)
				continue
			}
			agent := reviewer.Name
			// One kick covers several perspectives, so a per-perspective
			// override can only apply when it is the only perspective.
			var overridePerspective Perspective
			if len(missing) == 1 {
				overridePerspective = missing[0]
			}
			choice := chooseReviewModel(reviewer, overridePerspective, pr.AuthorModel, pr.AuthorOrchestratorPlanner, pr.AuthorOrchestratorExecutor, opts.PerspectiveModels)
			choice, botRouted := applyBotAuthorRoute(choice, pr, opts)
			if choice.Skip {
				for _, p := range missing {
					plan.SkippedReviewModels = append(plan.SkippedReviewModels, SkippedReviewModel{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, Perspective: p, Agent: agent, AuthorModel: pr.AuthorModel})
				}
				continue
			}
			if choice.RequiresHuman {
				plan.State.Human = upsertHuman(plan.State.Human, HumanReviewHold{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, Reason: noIndependentModelReason(pr.AuthorModel), UpdatedAt: now})
				continue
			}
			// One prompt for every perspective it asks: a delta only when
			// each of them reported at the previous head.
			kickDelta := deltaFor(delta, missing...)
			msg := BuildCombinedPrompt(pr, missing, PromptOptions{
				PostComments:           opts.PostComments,
				AcknowledgeNoFindings:  opts.AcknowledgeNoFindings,
				Revise:                 revisiting,
				Perspectives:           opts.Perspectives,
				ProposeFixesOnly:       !fixPushAllowed(pr, opts),
				ProposeFixesBotAuthor:  proposeFixesBotAuthor(pr, opts),
				WritingGuideSection:    opts.WritingGuideSection,
				ReviewBotLogins:        opts.ReviewBotLogins,
				ReviewBotMinPriority:   opts.ReviewBotMinPriority,
				BlockAt:                opts.BlockAt,
				VerifyOwnBlockingNotes: opts.VerifyOwnBlockingNotes,
				ReviewBackend:          choice.Backend,
				ReviewModel:            choice.Model,
				ReviewEffort:           choice.Effort,
				Delta:                  kickDelta,
			})
			plan.ReviewKicks = append(plan.ReviewKicks, DispatchKick{RequestedChanges: pr.RequestedChanges, Agent: agent, Message: msg, PRRef: fmt.Sprintf("%s#%d", pr.Repo, pr.Number), Kind: "review", Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, BodyDigest: pr.BodyDigest, Perspective: missing[0], Perspectives: missing, AuthorAgent: pr.AuthorAgent, HiveAuthored: hiveAuthored(pr, opts), AuthorModel: pr.AuthorModel, ReviewBackend: choice.Backend, ReviewModel: choice.Model, ReviewModelFallback: choice.Fallback, BotAuthorRouted: botRouted, DeltaPreviousHead: deltaPreviousHead(kickDelta), Priority: pr.Priority})
			for _, p := range missing {
				plan.State.Pending = append(plan.State.Pending, PendingReview{RequestedChanges: pr.RequestedChanges.ForPerspective(missing[0], p), Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, BodyDigest: pr.BodyDigest, Perspective: p, Agent: agent, AuthorAgent: pr.AuthorAgent, HiveAuthored: hiveAuthored(pr, opts), AuthorModel: pr.AuthorModel, ReviewModel: stampedReviewModel(reviewer, choice), DeltaPreviousHead: deltaPreviousHead(kickDelta), Dispatched: now})
			}
			availableSlots--
			continue
		}
		limit := len(missing)
		// Breadth before depth: the parallel budget is spent in PR order, so
		// an uncapped first PR would take every slot for its own perspectives
		// and leave the rest of the queue unreviewed this cycle.
		//
		// The cap is also a lifetime budget per head SHA, not merely a
		// per-cycle one. Perspectives a PR has already been given persist in
		// state.Pending, so without counting them a capped hive still works
		// through every perspective one cycle at a time and posts a separate
		// review comment for each. From a maintainer's side that is the same
		// pile of comments, just spread out. Counting what a head SHA has
		// already received is what makes "max perspectives per PR" mean what
		// it says. A force-push clears the pending entries, so genuinely new
		// code earns a fresh budget.
		//
		// A perspective already asked on this head whose row expired with no
		// report is owed until it reports (reviewCoverage), and it already
		// holds part of the budget: it is asked again first, and even when
		// the rest of the budget is spent, so the cap never leaves an asked
		// perspective unasked while the head waits on it.
		if perPR := opts.effectiveMaxPerspectivesPerPR(); perPR > 0 {
			covered := opts.Perspectives.Len() - len(missing)
			remaining := perPR - covered
			var reasked int
			missing, reasked = owedFirst(missing, asked)
			// In one cycle no more re-asks than the cap as it stands now: a
			// cap lowered since the perspectives were asked bounds them too.
			reasked = min(reasked, perPR)
			if remaining < reasked {
				remaining = reasked
			}
			if remaining <= 0 {
				continue
			}
			if limit > remaining {
				limit = remaining
			}
		}
		if len(prReviewers) == 1 && limit > 1 {
			limit = 1
		}
		if limit > availableSlots {
			limit = availableSlots
		}
		for i := 0; i < limit; i++ {
			reviewer, free := freeReviewer(prReviewers, plan.inFlight(opts, now))
			if !free {
				if i == 0 {
					plan.recordWait(pr, ReviewWaitNoFreeReviewer)
				}
				break
			}
			agent := reviewer.Name
			perspective := missing[i]
			choice := chooseReviewModel(reviewer, perspective, pr.AuthorModel, pr.AuthorOrchestratorPlanner, pr.AuthorOrchestratorExecutor, opts.PerspectiveModels)
			choice, botRouted := applyBotAuthorRoute(choice, pr, opts)
			if choice.Skip {
				plan.SkippedReviewModels = append(plan.SkippedReviewModels, SkippedReviewModel{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, Perspective: perspective, Agent: agent, AuthorModel: pr.AuthorModel})
				continue
			}
			if choice.RequiresHuman {
				plan.State.Human = upsertHuman(plan.State.Human, HumanReviewHold{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, Reason: noIndependentModelReason(pr.AuthorModel), UpdatedAt: now})
				continue
			}
			// A delta only for a perspective that reported at the previous
			// head; one absent there reads the whole change.
			perspectiveDelta := deltaFor(delta, perspective)
			msg := BuildPerspectivePromptWith(perspective, pr, PromptOptions{
				PostComments:           opts.PostComments,
				AcknowledgeNoFindings:  opts.AcknowledgeNoFindings,
				Revise:                 revisiting,
				Perspectives:           opts.Perspectives,
				ProposeFixesOnly:       !fixPushAllowed(pr, opts),
				ProposeFixesBotAuthor:  proposeFixesBotAuthor(pr, opts),
				WritingGuideSection:    opts.WritingGuideSection,
				ReviewBotLogins:        opts.ReviewBotLogins,
				ReviewBotMinPriority:   opts.ReviewBotMinPriority,
				BlockAt:                opts.BlockAt,
				VerifyOwnBlockingNotes: opts.VerifyOwnBlockingNotes,
				ReviewBackend:          choice.Backend,
				ReviewModel:            choice.Model,
				ReviewEffort:           choice.Effort,
				Delta:                  perspectiveDelta,
			})
			plan.ReviewKicks = append(plan.ReviewKicks, DispatchKick{RequestedChanges: pr.RequestedChanges, Agent: agent, Message: msg, PRRef: fmt.Sprintf("%s#%d", pr.Repo, pr.Number), Kind: "review", Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, BodyDigest: pr.BodyDigest, Perspective: perspective, AuthorAgent: pr.AuthorAgent, HiveAuthored: hiveAuthored(pr, opts), AuthorModel: pr.AuthorModel, ReviewBackend: choice.Backend, ReviewModel: choice.Model, ReviewModelFallback: choice.Fallback, BotAuthorRouted: botRouted, DeltaPreviousHead: deltaPreviousHead(perspectiveDelta), Priority: pr.Priority})
			plan.State.Pending = append(plan.State.Pending, PendingReview{RequestedChanges: pr.RequestedChanges, Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, BodyDigest: pr.BodyDigest, Perspective: perspective, Agent: agent, AuthorAgent: pr.AuthorAgent, HiveAuthored: hiveAuthored(pr, opts), AuthorModel: pr.AuthorModel, ReviewModel: stampedReviewModel(reviewer, choice), DeltaPreviousHead: deltaPreviousHead(perspectiveDelta), Dispatched: now})
			availableSlots--
		}
	}
	plan.State.Waits = reconcileWaits(plan.State.Waits, plan.Waiting, opts.ProjectOrg, now)
	plan.State.ProviderHolds = reconcileProviderHolds(plan.State.ProviderHolds, plan.SpareCIPendingHeld, opts.ProjectOrg, now)
	plan.markCheckRecoveredAsked(recoveredDue, now)
	return plan
}

// promoteStarvedWaits returns prs with every head whose wait record has
// reached ReviewWaitStarvationCycles moved to the front, in their existing
// relative order, and the records it promoted. The caller has usually
// already moved webhook-event PRs to the front; a head that has been passed
// over for that many cycles goes ahead of them, so a steady stream of fresh
// events cannot leave a half-reviewed head waiting indefinitely
// (hivecommons/hive#15229). Every gate in PlanDispatch still applies.
func promoteStarvedWaits(prs []PullRequest, waits []ReviewWaitRecord, org string) ([]PullRequest, []ReviewWaitRecord) {
	if len(waits) == 0 || len(prs) < 2 {
		return prs, nil
	}
	starved := make([]bool, len(prs))
	var promoted []ReviewWaitRecord
	for i, pr := range prs {
		// A red head owes no reviewer, so its wait record is not promotion:
		// logRedCISkipped, not the promotion line, explains its cycle.
		if pr.CIFailing {
			continue
		}
		repo := fullRepoName(pr.Repo, org)
		for _, w := range waits {
			if w.Cycles >= ReviewWaitStarvationCycles && samePRHead(w.Repo, w.Number, w.HeadSHA, repo, pr.Number, pr.HeadSHA) {
				starved[i] = true
				promoted = append(promoted, w)
				break
			}
		}
	}
	if len(promoted) == 0 {
		return prs, nil
	}
	out := make([]PullRequest, 0, len(prs))
	for i, pr := range prs {
		if starved[i] {
			out = append(out, pr)
		}
	}
	for i, pr := range prs {
		if !starved[i] {
			out = append(out, pr)
		}
	}
	return out, promoted
}

// reconcileWaits folds this cycle's Waiting into the durable wait records:
// a head still waiting gains a cycle; a head that was waiting and now is
// not (dispatched or settled) loses its record. Records for PRs no longer
// open were already dropped by pruneState.
func reconcileWaits(records []ReviewWaitRecord, waiting []ReviewWait, org string, now time.Time) []ReviewWaitRecord {
	stillWaiting := make(map[string]ReviewWait, len(waiting))
	for _, w := range waiting {
		stillWaiting[reviewKey(fullRepoName(w.Repo, org), w.Number, w.HeadSHA, "")] = w
	}
	out := make([]ReviewWaitRecord, 0, len(waiting))
	seen := map[string]bool{}
	for _, r := range records {
		key := reviewKey(fullRepoName(r.Repo, org), r.Number, r.HeadSHA, "")
		w, waits := stillWaiting[key]
		if !waits {
			continue
		}
		r.Cycles++
		r.Reason = w.Reason
		r.LastAt = now
		if r.FirstAt.IsZero() {
			r.FirstAt = now
		}
		seen[key] = true
		out = append(out, r)
	}
	for _, w := range waiting {
		key := reviewKey(fullRepoName(w.Repo, org), w.Number, w.HeadSHA, "")
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, ReviewWaitRecord{Repo: fullRepoName(w.Repo, org), Number: w.Number, HeadSHA: w.HeadSHA, Reason: w.Reason, Cycles: 1, FirstAt: now, LastAt: now})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// reconcileProviderHolds folds this cycle's provider-guard holds into durable
// intervals: a head still held extends its record, a head no longer held has
// EndedAt stamped once. Only the autoscale guard reasons count as a provider
// hold; review.spare_ci_pending (SpareCIPendingSettingHold) is a deliberate
// setting, not provider headroom. Unlike reconcileWaits the records survive
// the hold ending, so the review queue can expose the whole interval
// (hivecommons/hive#24919).
func reconcileProviderHolds(records []ProviderHoldRecord, held []ReviewWait, org string, now time.Time) []ProviderHoldRecord {
	current := make(map[string]ReviewWait, len(held))
	for _, w := range held {
		if w.Reason != autoscale.GuardProviderHeadroom && w.Reason != autoscale.GuardProviderBudget {
			continue
		}
		current[reviewKey(fullRepoName(w.Repo, org), w.Number, w.HeadSHA, "")] = w
	}
	out := make([]ProviderHoldRecord, 0, len(records)+len(current))
	// extended names the heads whose OPEN record this pass kept going; a
	// hold that returned after its interval closed needs a NEW record, not a
	// reopen of the closed one.
	extended := map[string]bool{}
	for _, r := range records {
		key := reviewKey(r.Repo, r.Number, r.HeadSHA, "")
		w, holds := current[key]
		switch {
		case holds && r.EndedAt.IsZero():
			r.Reason = w.Reason
			r.LastAt = now
			if r.FirstAt.IsZero() {
				r.FirstAt = now
			}
			extended[key] = true
		case !holds && r.EndedAt.IsZero():
			// The hold lifted this cycle (the head was dispatched, settled
			// or moved on): close the interval once.
			r.EndedAt = now
		}
		out = append(out, r)
	}
	// Iterate the held slice, not the map, so the appended order is stable.
	for _, w := range held {
		if w.Reason != autoscale.GuardProviderHeadroom && w.Reason != autoscale.GuardProviderBudget {
			continue
		}
		key := reviewKey(fullRepoName(w.Repo, org), w.Number, w.HeadSHA, "")
		if extended[key] {
			continue
		}
		out = append(out, ProviderHoldRecord{Repo: fullRepoName(w.Repo, org), Number: w.Number, HeadSHA: w.HeadSHA, Reason: w.Reason, FirstAt: now, LastAt: now})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// WaitFor returns the wait record for this PR head, if the planner has been
// passing it over for lack of a reviewer.
func (s DispatchState) WaitFor(repo string, number int, headSHA string) (ReviewWaitRecord, bool) {
	for _, w := range s.Waits {
		if samePRHead(w.Repo, w.Number, w.HeadSHA, repo, number, headSHA) {
			return w, true
		}
	}
	return ReviewWaitRecord{}, false
}

// deltaPreviousHead is the head a delta kick is judged against, "" for a
// full review.
func deltaPreviousHead(d *DeltaContext) string {
	if d == nil {
		return ""
	}
	return strings.TrimSpace(d.PreviousHead)
}

// hasPendingForHead reports whether any dispatch entry exists for this PR
// head: a review in flight, or one already answered in part.
func (p *DispatchPlan) hasPendingForHead(pr PullRequest) bool {
	for _, e := range p.State.Pending {
		if samePRHead(e.Repo, e.Number, e.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) {
			return true
		}
	}
	return false
}

// stampedReviewModel is the model a pending review is attributed to when its
// report arrives without one: the chosen pool model, else the reviewer's own
// launch model — the same fallback pkg/github's evidence writer applies.
func stampedReviewModel(reviewer AgentCapability, choice ReviewModelChoice) string {
	if m := strings.TrimSpace(choice.Model); m != "" {
		return m
	}
	return strings.TrimSpace(reviewer.Model)
}

func noIndependentModelReason(authorModel string) string {
	reason := "no independent review model available (review_models fallback requires_human)"
	if m := strings.TrimSpace(authorModel); m != "" {
		reason += " for author model " + m
	}
	return reason
}

// pendingKickKey identifies the review kick a pending entry belongs to. A
// head kick covers one perspective; a combined kick and a decision kick cover
// several perspectives of one PR head in one session, so their entries share a
// key. Plain per-perspective entries cannot be told apart from a combined
// kick's (both carry no head), so they key on the PR head: for load counting
// that undercounts one agent holding several plain perspectives of the same PR,
// which the one-kick-in-flight rule in freeReviewer prevents for new dispatch.
func pendingKickKey(p PendingReview) string {
	base := fmt.Sprintf("%s#%d@%s", strings.ToLower(p.Repo), p.Number, p.HeadSHA)
	switch {
	case p.Decision:
		return base + "/decision"
	case p.Head != "":
		return base + "/" + string(p.Perspective) + "/" + p.Head
	default:
		return base
	}
}

// pendingKicksByAgent counts the review kicks still pending on each agent
// (dispatched and not yet answered), including kicks planned earlier in this
// cycle: the planner appends to state.Pending as it goes.
func pendingKicksByAgent(pending []PendingReview) map[string]int {
	kicks := map[string]map[string]bool{}
	for _, p := range pending {
		if kicks[p.Agent] == nil {
			kicks[p.Agent] = map[string]bool{}
		}
		kicks[p.Agent][pendingKickKey(p)] = true
	}
	out := make(map[string]int, len(kicks))
	for agent, keys := range kicks {
		out[agent] = len(keys)
	}
	return out
}

// freeReviewer picks the reviewer for a review kick: the first, in name order,
// with no review kick in flight (pending on it, counting this cycle's kicks),
// and false when every reviewer is busy.
//
// It replaces leastLoadedReviewer, which counted distinct PR heads per agent
// (#13401, itself replacing "always reviewers[0]"). Replicas holding the same
// PR tied on that count, so one PR's remaining perspectives all went to the
// first replica in name order: on a two-replica Sonnet head, four perspective
// kicks reached one Claude session within three minutes, it ran one turn, and
// three verdicts never came back. An agent's CLI works one prompt at a time; a
// second review kick typed into a busy session is merged into, or lost behind,
// the turn in progress, and its pending entry can only expire.
//
// When nobody is free the work waits for a later cycle. Nothing is recorded,
// so waiting costs no redispatch and no head retry, and pending_ttl starts
// when the kick is actually sent to an idle agent.
func freeReviewer(reviewers []AgentCapability, pending []PendingReview) (AgentCapability, bool) {
	load := pendingKicksByAgent(pending)
	for _, r := range reviewers {
		if load[r.Name] == 0 {
			return r, true
		}
	}
	return AgentCapability{}, false
}

// inFlight is the subset of pending entries that still mean "this agent is
// working on a kick", the only ones freeReviewer may count. A pending entry is
// also the lifetime record of what a head was asked, and two kinds outlive the
// work they stood for (hivecommons/hive#14361):
//
//   - entries of a head whose redispatch budget is exhausted: expirePending
//     deliberately leaves them in place so the head is never re-kicked, and
//     holds the PR for a human;
//   - entries older than pending_ttl that expirePending has not dropped,
//     because the planner did not reach their PR this cycle.
//
// Counted as load, they pinned every replica of every head (and the decision
// agent) indefinitely: three PRs that ran out of redispatches left 13 entries
// behind and the swarm dispatched nothing for any PR for ~36 hours while every
// reviewer sat idle. They stay in state for their bookkeeping; they just do not
// make anyone busy. An entry with no dispatched_at has no measurable age and
// still counts, as before.
func (p *DispatchPlan) inFlight(opts DispatchOptions, now time.Time) []PendingReview {
	ttl := opts.effectivePendingTTL()
	out := make([]PendingReview, 0, len(p.State.Pending))
	for _, e := range p.State.Pending {
		if ttl > 0 && !e.Dispatched.IsZero() && now.Sub(e.Dispatched) >= ttl {
			continue
		}
		if p.headExhausted(e.Repo, e.Number, e.HeadSHA) {
			continue
		}
		out = append(out, e)
	}
	return out
}

// headExhausted is redispatchExhausted keyed on a pending entry's PR head.
func (p *DispatchPlan) headExhausted(repo string, number int, headSHA string) bool {
	for _, h := range p.State.Human {
		if samePRHead(h.Repo, h.Number, h.HeadSHA, repo, number, headSHA) && strings.HasPrefix(h.Reason, HoldReasonDispatchExhausted) {
			return true
		}
	}
	return false
}

// pruneUnconfiguredAgents drops pending entries for agents the hive no longer
// runs, such as a replica or review head removed by lowering `replicas`. Their
// verdict can never arrive, so the entry would only hold its perspective as
// "asked" forever. A pruned perspective is simply asked again. With no agent
// list (callers that plan without one) nothing is pruned.
func pruneUnconfiguredAgents(pending []PendingReview, agents []AgentCapability) []PendingReview {
	if len(agents) == 0 {
		return pending
	}
	known := make(map[string]bool, len(agents))
	for _, a := range agents {
		known[a.Name] = true
	}
	kept := pending[:0]
	for _, e := range pending {
		if e.Agent != "" && !known[e.Agent] {
			continue
		}
		kept = append(kept, e)
	}
	return kept
}

// agentBase resolves an agent's base lane from the full configured set, so an
// authoring replica that is itself paused, on-demand or not review-capable
// still maps to its base.
func agentBase(all []AgentCapability, name string) string {
	name = strings.TrimSpace(name)
	for _, a := range all {
		if a.Name == name {
			return baseOf(a)
		}
	}
	return name
}

// prAuthorBase is the PR's author base: the caller-resolved AuthorBase when
// set, otherwise AuthorAgent resolved against agents.
func prAuthorBase(pr PullRequest, agents []AgentCapability) string {
	if base := strings.TrimSpace(pr.AuthorBase); base != "" {
		return base
	}
	return agentBase(agents, pr.AuthorAgent)
}

func reviewersForPR(reviewers []AgentCapability, authorAgent, authorBase string) []AgentCapability {
	authorAgent = strings.TrimSpace(authorAgent)
	if authorAgent == "" {
		return reviewers
	}
	if authorBase == "" {
		authorBase = authorAgent
	}
	out := make([]AgentCapability, 0, len(reviewers))
	for _, reviewer := range reviewers {
		if reviewer.Name != authorAgent && baseOf(reviewer) != authorBase {
			out = append(out, reviewer)
		}
	}
	return out
}

// holdForHuman records a settled requires_human or reject verdict as a human
// hold so the operator's triage label is applied to the PR, not just written
// into the review body. Before this, only fixer-side exhaustion produced a
// hold, so the most common "a human must decide" outcome — the reviewer saying
// so — never reached the label at all.
//
// An aggregate with no perspectives means no report was ever collected; that
// is an unreviewed PR, not one awaiting a decision, and must not be labelled.
func (p *DispatchPlan) holdForHuman(pr PullRequest, agg Aggregate, now time.Time) {
	if len(agg.Perspectives) == 0 {
		return
	}
	// Route through addHuman so a fresh hold also reaches NewHuman and the
	// v6 escalation fan-out sees it, not only the label pass.
	p.addHuman(pr, humanReason(agg), now)
}

// bodyEditedVerdictRevisitable reports whether a non-approve verdict was
// judged against an earlier PR title/body than the one the PR carries now.
// Only a present-and-different digest proves an edit. A verdict with no
// digest is unknown, not edited: perspective reports may omit body_digest
// (the prompt allows it), and reading the gap as "edited" sent every such
// changes_requested verdict down the revisit path instead of the fix path,
// forever (hivecommons/hive#14665). The UpdatedAt fallback is for PR
// snapshots that predate digests altogether.
func bodyEditedVerdictRevisitable(pr PullRequest, agg Aggregate) bool {
	if agg.Verdict == VerdictApprove || agg.Verdict == VerdictIncomplete {
		return false
	}
	prDigest := strings.TrimSpace(pr.BodyDigest)
	aggDigest := strings.TrimSpace(agg.BodyDigest)
	if prDigest != "" {
		if aggDigest == "" {
			return false
		}
		return prDigest != aggDigest
	}
	return !pr.UpdatedAt.IsZero() && !agg.RecordedAt.IsZero() && pr.UpdatedAt.After(agg.RecordedAt)
}

// RevisitStarvationCycles is how many consecutive planner cycles a
// changes_requested head may be sent down the revisit path with no fix kick
// before the planner forces the fix path. The revisit exists to re-ask the
// reviewers; it must never become a reason the fixer is not asked at all.
const RevisitStarvationCycles = 3

// revisitStarvedCycles returns how many consecutive cycles this head's
// changes_requested verdict was suppressed by the revisit path so far.
func revisitStarvedCycles(state DispatchState, pr PullRequest) int {
	for _, s := range state.RevisitStarved {
		if samePRHead(s.Repo, s.Number, s.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) {
			return s.Cycles
		}
	}
	return 0
}

// noteRevisitStarvation counts one more cycle in which the revisit path
// suppressed this head's fix kick, and records the exclusion so the caller
// logs why fix_kicks stayed at zero.
func (p *DispatchPlan) noteRevisitStarvation(pr PullRequest, reason string, now time.Time) {
	cycles := 0
	found := false
	for i := range p.State.RevisitStarved {
		s := &p.State.RevisitStarved[i]
		if samePRHead(s.Repo, s.Number, s.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) {
			s.Cycles++
			s.Reason = reason
			s.LastAt = now
			cycles = s.Cycles
			found = true
			break
		}
	}
	if !found {
		cycles = 1
		p.State.RevisitStarved = append(p.State.RevisitStarved, RevisitStarvation{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, Reason: reason, Cycles: cycles, LastAt: now})
	}
	p.recordFixExclusion(pr, reason, cycles)
}

func removeRevisitStarvedForHead(items []RevisitStarvation, pr PullRequest) []RevisitStarvation {
	kept := items[:0]
	for _, s := range items {
		if samePRHead(s.Repo, s.Number, s.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) {
			continue
		}
		kept = append(kept, s)
	}
	return kept
}

// effectivePendingTTL resolves PendingTTL: zero is the default, negative
// turns expiry off.
func (o DispatchOptions) effectivePendingTTL() time.Duration {
	if o.PendingTTL < 0 {
		return 0
	}
	if o.PendingTTL == 0 {
		return DefaultPendingReviewTTL
	}
	return o.PendingTTL
}

func (o DispatchOptions) effectiveMaxRedispatch() int {
	if o.MaxRedispatch <= 0 {
		return DefaultMaxRedispatch
	}
	return o.MaxRedispatch
}

// expirePending drops this head's pending entries that have outlived
// PendingTTL with no verdict, so pendingMissingPerspectives re-dispatches
// them, and reports whether it dropped any. Each cycle that drops something
// counts one expiry against the head; once the count reaches MaxRedispatch
// the entries are left in place (so nothing is re-kicked) and the PR is held
// for a human with a HoldReasonDispatchExhausted reason. An expiry the agent
// GitHub API cap caused waits for the cap and counts against
// MaxCapRedispatch instead (capCausedExpiry, expireCapCaused).
//
// An entry with no dispatched_at has no measurable age and is never expired.
func (p *DispatchPlan) expirePending(pr PullRequest, opts DispatchOptions, now time.Time) bool {
	ttl := opts.effectivePendingTTL()
	if ttl <= 0 || p.redispatchExhausted(pr) {
		return false
	}
	var expired []ExpiredPending
	for _, e := range p.State.Pending {
		if !samePRHead(e.Repo, e.Number, e.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) || e.Dispatched.IsZero() {
			continue
		}
		age := now.Sub(e.Dispatched)
		if age < ttl {
			continue
		}
		expired = append(expired, ExpiredPending{Repo: e.Repo, Number: e.Number, HeadSHA: e.HeadSHA, Perspective: e.Perspective, Agent: e.Agent, Dispatched: e.Dispatched, Age: age})
	}
	if len(expired) == 0 {
		return false
	}
	if capCaused, wait := capCausedExpiry(expired, opts, ttl, now); capCaused {
		if wait {
			return false
		}
		return p.expireCapCaused(pr, expired, opts, ttl, now)
	}
	idx := redispatchIndex(p.State.Redispatches, pr)
	if idx < 0 {
		p.State.Redispatches = append(p.State.Redispatches, RedispatchCount{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA})
		idx = len(p.State.Redispatches) - 1
	}
	p.State.Redispatches[idx].Count++
	p.State.Redispatches[idx].LastExpired = now
	count := p.State.Redispatches[idx].Count
	for i := range expired {
		expired[i].Count = count
	}
	p.Expired = append(p.Expired, expired...)
	if count >= opts.effectiveMaxRedispatch() {
		hold := HumanReviewHold{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA,
			Reason:    fmt.Sprintf("%s: %d review dispatches for this head ended without a verdict", HoldReasonDispatchExhausted, count),
			UpdatedAt: now}
		// Through addHuman so the hold reaches NewHuman once per head: the
		// escalation fan-out and the human-decision label see it like every
		// other review hold, not only a log line (#12377).
		p.addHuman(pr, hold.Reason, now)
		p.Exhausted = append(p.Exhausted, hold)
		return false
	}
	p.dropExpiredPending(pr, ttl, now)
	return true
}

// dropExpiredPending removes this head's pending entries that outlived ttl,
// so pendingMissingPerspectives asks those perspectives again.
func (p *DispatchPlan) dropExpiredPending(pr PullRequest, ttl time.Duration, now time.Time) {
	kept := p.State.Pending[:0]
	for _, e := range p.State.Pending {
		if samePRHead(e.Repo, e.Number, e.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) && !e.Dispatched.IsZero() && now.Sub(e.Dispatched) >= ttl {
			continue
		}
		kept = append(kept, e)
	}
	p.State.Pending = kept
}

// redispatchExhausted reports whether this head already spent its
// MaxRedispatch budget, so the planner neither re-kicks it nor counts another
// expiry against it every cycle.
func (p *DispatchPlan) redispatchExhausted(pr PullRequest) bool {
	for _, h := range p.State.Human {
		if samePRHead(h.Repo, h.Number, h.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) && strings.HasPrefix(h.Reason, HoldReasonDispatchExhausted) {
			return true
		}
	}
	return false
}

func redispatchIndex(items []RedispatchCount, pr PullRequest) int {
	for i, r := range items {
		if samePRHead(r.Repo, r.Number, r.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) {
			return i
		}
	}
	return -1
}

// RedispatchCountFor is the number of times this head's pending reviews have
// expired, for the review queue's status line.
func (s DispatchState) RedispatchCountFor(repo string, number int, headSHA string) int {
	for _, r := range s.Redispatches {
		if samePRHead(r.Repo, r.Number, r.HeadSHA, repo, number, headSHA) {
			return r.Count
		}
	}
	return 0
}

// PendingSince is the earliest dispatch time among this head's pending
// reviews, or zero when none is pending.
func (s DispatchState) PendingSince(repo string, number int, headSHA string) time.Time {
	var since time.Time
	for _, p := range s.Pending {
		if !samePRHead(p.Repo, p.Number, p.HeadSHA, repo, number, headSHA) || p.Dispatched.IsZero() {
			continue
		}
		if since.IsZero() || p.Dispatched.Before(since) {
			since = p.Dispatched
		}
	}
	return since
}

// ReviewRequestedAtFor is the earliest dispatch among this head's pending and
// recent perspectives: when review of this head was asked for. Zero when the
// state knows no dispatch for the head (hivecommons/hive#24919).
func (s DispatchState) ReviewRequestedAtFor(repo string, number int, headSHA string) time.Time {
	var since time.Time
	consider := func(t time.Time) {
		if t.IsZero() {
			return
		}
		if since.IsZero() || t.Before(since) {
			since = t
		}
	}
	for _, p := range s.Pending {
		if samePRHead(p.Repo, p.Number, p.HeadSHA, repo, number, headSHA) {
			consider(p.Dispatched)
		}
	}
	for _, r := range s.Recent {
		if samePRHead(r.Repo, r.Number, r.HeadSHA, repo, number, headSHA) {
			consider(r.Dispatched)
		}
	}
	return since
}

// PerspectiveRunsFor returns every perspective dispatch recorded for one PR
// head, earliest dispatch first: still-pending runs (no done time) and
// collected ones. Nil when the state knows nothing for the head
// (hivecommons/hive#24919).
func (s DispatchState) PerspectiveRunsFor(repo string, number int, headSHA string) []PerspectiveRun {
	var runs []PerspectiveRun
	for _, p := range s.Pending {
		if samePRHead(p.Repo, p.Number, p.HeadSHA, repo, number, headSHA) {
			runs = append(runs, PerspectiveRun{Perspective: p.Perspective, Dispatched: p.Dispatched})
		}
	}
	for _, r := range s.Recent {
		if samePRHead(r.Repo, r.Number, r.HeadSHA, repo, number, headSHA) {
			runs = append(runs, PerspectiveRun{Perspective: r.Perspective, Dispatched: r.Dispatched, Confirmed: r.Confirmed})
		}
	}
	sort.SliceStable(runs, func(i, j int) bool { return runs[i].Dispatched.Before(runs[j].Dispatched) })
	return runs
}

// ProviderHoldsFor returns the provider-guard hold intervals recorded for one
// PR head (hivecommons/hive#24919).
func (s DispatchState) ProviderHoldsFor(repo string, number int, headSHA string) []ProviderHoldInterval {
	var out []ProviderHoldInterval
	for _, h := range s.ProviderHolds {
		if !samePRHead(h.Repo, h.Number, h.HeadSHA, repo, number, headSHA) {
			continue
		}
		out = append(out, ProviderHoldInterval{Reason: h.Reason, StartAt: h.FirstAt, EndAt: h.EndedAt})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].StartAt.Before(out[j].StartAt) })
	return out
}

// hiveAuthored reports whether this hive is answerable for the PR: its login
// is an agent's (isAgentAuthored), the audit trail attributes it to one of
// this hive's agents (AuthorAgent), its body carries the hive attribution
// trailer (HiveAttributed — a PR an agent opened on a person's credentials),
// or the stage reconciler says the hive adopted the contributor PR in place.
// Anything else was opened by someone the hive does not speak for.
func hiveAuthored(pr PullRequest, opts DispatchOptions) bool {
	return isAgentAuthored(pr.Author, opts.AIAuthor) || strings.TrimSpace(pr.AuthorAgent) != "" || pr.HiveAttributed || hasLabelFold(pr.Labels, stagelabels.AdoptedByHive.Label())
}

// fixPushAllowed is the authorship check in front of every fix kick. A fix
// kick tells an agent to push a commit onto the PR branch, so it is only ever
// dispatched when the PR's LOGIN author is a bot-shaped (App) login. AllAuthors
// is deliberately not consulted: it widens what is REVIEWED, and reviewing a
// contributor's PR is not a reason to rewrite it (hivecommons/hive#8421).
// review.fix_human_prs is not consulted either. The fixer's commit is signed
// off by the hive, the squash merge is attributed to the PR's login author,
// and the squash sign-off gate skips only when that login is a bot; otherwise
// every sign-off must name the author, so a hive-signed commit fails as
// bot-signoff and the hive cannot repair it (it cannot sign off for a person).
// That holds for a HiveAttributed or AuthorAgent PR under a person login too
// (a contributor-relay PR): the hive is answerable for it, but a hive-signed
// fix would still fail, so the push is withheld and the fix is proposed in the
// review. The contributor relay's fix-pr task is the path that can land a
// correctly signed commit (hivecommons/hive#12897, hivecommons/hive#13124).
// The one person-login exception is a PR the stage reconciler adopted in
// place (`stage/074-adopted-by-hive`): adoption is the explicit decision that the
// hive owns the branch and fixes it there (hivecommons/hive#12987).
//
// A supersede adoption is not that decision. The original keeps the 074
// label while the hive's copy (hive/adopt-<n>) is worked, but its branch
// stays its author's, so the hive never pushes to it, whoever opened it: the
// copy is where fixes go (SupersededByHive). projectbluefin/chairlift#787, a
// Renovate PR superseded by #796, took a review fix on its own branch and
// was then left open as "moved on" when the copy merged.
//
// A bot-shaped login is not enough on its own: a PR another bot opened
// (otherBotAuthor) is that bot's branch, regenerated and force-pushed on its
// next run, so a fix pushed there is lost and can leave the PR red until
// then. The hive does not push to it; the finding belongs on the base branch.
func fixPushAllowed(pr PullRequest, opts DispatchOptions) bool {
	if pr.SupersededByHive || pr.DuplicateHeldBy > 0 {
		return false
	}
	if adoptedOwnsBranch(pr) {
		return true
	}
	return fixPushAuthorOK(pr.Author) && !otherBotAuthor(pr, opts)
}

// adoptedOwnsBranch reports the 074 exception: the stage reconciler adopted
// pr (`stage/074-adopted-by-hive`) and did not do it by supersession, so the
// hive owns the PR's own branch (hivecommons/hive#12987).
func adoptedOwnsBranch(pr PullRequest) bool {
	return !pr.SupersededByHive && hasLabelFold(pr.Labels, stagelabels.AdoptedByHive.Label())
}

// otherBotAuthor reports whether pr was opened by a bot other than this hive:
// its login matches review.bot_authors (the list the bot-author model route
// already uses, `*[bot]` by default), it is not this hive's ai_author or App
// login, and nothing ties the PR to this hive (no agent attribution, no
// attribution trailer). Such a bot owns its branch: GitHub Actions
// promotion and release PRs, Dependabot and Renovate all rewrite it on their
// next run. An operator who lists no bots (`review.bot_authors: []`) keeps
// the bot-login rule alone.
func otherBotAuthor(pr PullRequest, opts DispatchOptions) bool {
	if strings.TrimSpace(pr.AuthorAgent) != "" || pr.HiveAttributed {
		return false
	}
	author := ownLoginKey(pr.Author)
	for _, own := range []string{opts.AIAuthor, opts.AppLogin} {
		if k := ownLoginKey(own); k != "" && k == author {
			return false
		}
	}
	return IsBotAuthor(pr.Author, opts.BotAuthorRoute.Authors, opts.AIAuthor)
}

// ownLoginKey folds a login for comparing it with this hive's own: case and
// the App's `[bot]` suffix are ignored, so an ai_author of `hive-bot` still
// owns the PRs its App opens as `hive-bot[bot]`.
func ownLoginKey(login string) string {
	login = strings.ToLower(strings.TrimSpace(login))
	return strings.TrimSuffix(login, "[bot]")
}

// proposeFixesBotAuthor is the PromptOptions.ProposeFixesBotAuthor value for
// pr: its author's login when that is another bot, else "".
func proposeFixesBotAuthor(pr PullRequest, opts DispatchOptions) string {
	if adoptedOwnsBranch(pr) || !otherBotAuthor(pr, opts) {
		return ""
	}
	return strings.TrimSpace(pr.Author)
}

// fixPushAuthorOK admits only bot-shaped logins, the ones the squash check
// skips (is_bot_identity in src/scripts/check-squash-signoff-attribution.sh).
// A plain-login ai_author is reviewed but never pushed to.
func fixPushAuthorOK(author string) bool {
	return strings.HasSuffix(strings.TrimSpace(author), "[bot]")
}

// answeredHead reports whether a trusted maintainer answered pr's current
// head: a changes_requested review or `/hive decision <text>` recorded
// against exactly that head.
func answeredHead(pr PullRequest) bool {
	req := pr.HumanChangeRequest
	return req != nil && SameHeadSHA(req.HeadSHA, pr.HeadSHA)
}

// answerHead plans an answered head: whatever the swarm said about it is
// superseded (hivecommons/hive#13041), so the instruction goes to the author
// agent and the swarm re-reviews the head the fix pushes. One kick per head:
// dispatchFix's pending check.
func (p *DispatchPlan) answerHead(pr PullRequest, artifact Artifact, opts DispatchOptions, now time.Time) {
	if decisionNoChangeHeld(p.State.Human, pr) {
		// The fixer already ran for this decision on this head and pushed
		// nothing: the head waits for the person, not another kick
		// (hivecommons/hive#23273).
		p.recordFixExclusion(pr, FixDispatchExcludedDecisionNoChange, maxHistoricalFixAttemptsForPR(p.State.FixAttempts, pr.Repo, pr.Number))
		return
	}
	p.State.Pending = removePendingForHead(p.State.Pending, pr)
	p.State.Human = removeHumanForHead(p.State.Human, pr)
	if f, ok := carriedRequestFixPending(p.State.Fixes, p.State.FixAttempts, pr, opts, now); ok {
		// One fix kick per maintainer request: the hive only merged the
		// base into the branch since the fixer was kicked for it.
		p.recordFixExclusion(pr, FixDispatchExcludedPending, f.Attempts)
		return
	}
	agg, _ := artifact.AggregateForBody(pr.Repo, pr.Number, pr.HeadSHA, pr.BodyDigest)
	if fixPushAllowed(pr, opts) {
		p.dispatchFix(pr, agg, artifact, opts, now)
	} else {
		p.withholdFix(pr, agg, opts, now)
	}
}

// approvalAnsweredHead reports whether a trusted maintainer's bare
// `/hive decision approve` stands against pr's current head: the head is
// answered-approved, so the verdict on it holds nothing
// (hivecommons/hive#22430).
func approvalAnsweredHead(pr PullRequest) bool {
	req := pr.HumanApproval
	return req != nil && SameHeadSHA(req.HeadSHA, pr.HeadSHA)
}

// approveHead clears an approval-answered head: the pending reviews and the
// human holds an earlier verdict on that head placed come off, and nothing
// is kicked (hivecommons/hive#22430). The record is durable in the
// HumanChangeRequestStore, so no state entry is needed to keep it.
func (p *DispatchPlan) approveHead(pr PullRequest) {
	p.State.Pending = removePendingForHead(p.State.Pending, pr)
	p.State.Human = removeHumanForHead(p.State.Human, pr)
}

// planAnsweredHeads is PlanDispatch while review dispatch is off
// (DispatchOptions.AnsweredHeadsOnly): only the answered heads among prs are
// planned, as the full planner plans them, and the state of every other PR
// is left exactly as loaded (prs is not the open set, so nothing is
// pruned). The state is stamped only when a head was planned, so an idle
// cycle writes nothing.
func planAnsweredHeads(prs []PullRequest, artifact Artifact, state DispatchState, opts DispatchOptions, now time.Time) DispatchPlan {
	plan := DispatchPlan{State: state}
	for _, pr := range prs {
		pr.Repo = fullRepoName(pr.Repo, opts.ProjectOrg)
		if pr.Number <= 0 || pr.Repo == "" || !answeredHead(pr) {
			continue
		}
		plan.State.GeneratedAt = now
		plan.answerHead(pr, artifact, opts, now)
	}
	return plan
}

// withholdFix records that a changes_requested PR got no fix kick because
// fixPushAllowed refused it. Once per head: the state entry is what stops
// the next cycle re-reporting the same refusal, and the plan entry is what
// the caller audits this cycle. agg is the head's verdict (zero when there is
// none); a delta re-stamp's previous head is recorded as CarriedFrom, since
// nothing was published for this head.
func (p *DispatchPlan) withholdFix(pr PullRequest, agg Aggregate, opts DispatchOptions, now time.Time) {
	for _, w := range p.State.Withheld {
		if samePRHead(w.Repo, w.Number, w.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) {
			return
		}
	}
	reason := "PR's login author is not a bot login, so a squash would attribute it to a person; review published, fix not pushed"
	if opts.FixHumanPRs {
		reason = "PR's login author is not a bot login, so a squash would attribute it to a person; a hive-signed fix commit would fail the squash sign-off gate, so the fix was proposed in the review, not pushed"
	}
	setting, enabled, excluded := WithheldFixSetting, opts.FixHumanPRs, FixDispatchExcludedNotHiveAuthored
	if opts.FixHumanPRs {
		excluded = FixDispatchExcludedNotHiveAuthoredDCO
	}
	if bot := proposeFixesBotAuthor(pr, opts); bot != "" {
		reason = "PR was opened by another bot (" + bot + "), which regenerates its branch, so a pushed fix would be overwritten; the finding belongs on the base branch, so review published, fix not pushed"
		setting, enabled, excluded = WithheldFixBotSetting, true, FixDispatchExcludedOtherBotAuthor
	}
	if pr.SupersededByHive {
		copyRef := "the hive's superseding copy"
		if pr.SupersedingPR > 0 {
			copyRef = fmt.Sprintf("%s #%d", copyRef, pr.SupersedingPR)
		}
		reason = "PR was adopted by supersession: its commits went to " + copyRef + ", which takes the fixes, and this branch stays its author's; review published, fix not pushed"
		excluded = FixDispatchExcludedSupersededByHive
	}
	if pr.DuplicateHeldBy > 0 {
		reason = fmt.Sprintf("PR is held as a duplicate of #%d, which no push lifts; review published, fix not pushed", pr.DuplicateHeldBy)
		excluded = FixDispatchExcludedDuplicateHeld
	}
	w := WithheldFix{
		Repo:           pr.Repo,
		Number:         pr.Number,
		HeadSHA:        pr.HeadSHA,
		Author:         strings.TrimSpace(pr.Author),
		Setting:        setting,
		SettingEnabled: enabled,
		Reason:         reason,
		Withheld:       now,
		Excluded:       excluded,
	}
	if agg.Delta != nil && agg.Delta.Trivial && SameHeadSHA(agg.HeadSHA, pr.HeadSHA) {
		w.CarriedFrom = strings.TrimSpace(agg.Delta.PreviousHead)
		carried := "verdict carried from " + shortSHA(w.CarriedFrom) + " without a review (nothing published for this head)"
		if strings.Contains(w.Reason, "review published") {
			w.Reason = strings.Replace(w.Reason, "review published", carried, 1)
		} else {
			w.Reason += "; " + carried
		}
	}
	p.State.Withheld = append(p.State.Withheld, w)
	p.WithheldFixes = append(p.WithheldFixes, w)
	p.recordFixExclusion(pr, excluded, 0)
}

func (p *DispatchPlan) dispatchFix(pr PullRequest, agg Aggregate, artifact Artifact, opts DispatchOptions, now time.Time) {
	// The resident fixer yields to the one-fixer rule
	// (hivecommons/hive#26253): a PR a lane worker or a relay is fixing
	// right now is not also this kick's to push, or the two channels push
	// to one branch twice. Checked first, before the pending rows: whoever
	// holds the PR now keeps it, and this exclusion spends no attempt and
	// records no hold, so the next cycle re-plans the fix once the other
	// channel's claim or dispatch ends.
	if opts.FixerHeld != nil {
		if holder, held := opts.FixerHeld(pr.Repo, pr.Number); held {
			p.recordFixExclusionHeld(pr, FixDispatchExcludedHeldByWorker, holder, maxFixAttemptsForPR(p.State.Fixes, pr.Repo, pr.Number))
			return
		}
	}
	// Read before an expired pending fix comes off the books below: a fix
	// kicked for a direction spends that direction's grant.
	lastDispatched := FixDispatchStatusFor(p.State, pr.Repo, pr.Number, pr.HeadSHA).LastDispatched
	idx := fixIndex(p.State.Fixes, pr.Repo, pr.Number, pr.HeadSHA)
	pendingAttempts := 0
	if idx >= 0 {
		if !adoptedHiveOwnedFix(pr, opts) && !pendingFixExpired(p.State.Fixes[idx], opts, now) {
			p.recordFixExclusion(pr, FixDispatchExcludedPending, p.State.Fixes[idx].Attempts)
			return
		}
		if f := p.State.Fixes[idx]; pendingFixExpired(f, opts, now) && decisionFixPushedNothing(p.State.FixAttempts, f, pr) {
			// The fix run for a person's decision was delivered and its
			// time is up with the head unchanged: the decision needed no
			// change. Hand the head back to that person rather than
			// spending the fix budget re-kicking it (hivecommons/hive#23273).
			p.State.Fixes = append(p.State.Fixes[:idx], p.State.Fixes[idx+1:]...)
			p.recordFixExclusion(pr, FixDispatchExcludedDecisionNoChange, f.Attempts)
			p.addHuman(pr, DecisionNoChangeHoldReason(f.RequestID), now)
			return
		}
		pendingAttempts = p.State.Fixes[idx].Attempts
		p.State.Fixes = append(p.State.Fixes[:idx], p.State.Fixes[idx+1:]...)
	}
	attempts := maxFixAttemptsForPR(p.State.Fixes, pr.Repo, pr.Number)
	if pendingAttempts > attempts {
		attempts = pendingAttempts
	}
	if historical := maxHistoricalFixAttemptsForPR(p.State.FixAttempts, pr.Repo, pr.Number); historical > attempts {
		attempts = historical
	}
	granted := pr.HumanChangeRequest != nil && DirectionGrantOpen(*pr.HumanChangeRequest, pr.HeadSHA, lastDispatched)
	maxAttempts := escalation.MaxReEngagements
	// One read of the PR's files at most, shared by every selection below.
	touchesWorkflows := workflowFilesCheck(pr, opts)
	rerouteAgent, rerouteTried := "", []string(nil)
	if attempts >= escalation.MaxReEngagements && !granted {
		// The attempt that spent the cap introduced what the review of its
		// head now blocks on: one more attempt, limited to those findings
		// (hivecommons/hive#23643). A fix already kicked on this head had
		// its chance at it. The reroute policy (fix_reroute_grant.go) is the
		// other way past the cap: a bounded extra attempt on a fixer agent
		// none of the PR's recorded attempts ran on.
		regressions, regressionGrant := RegressionGrantFor(p.State, artifact, pr.Repo, pr.Number, pr.HeadSHA)
		if !regressionGrant && RerouteBudgetOpen(attempts, opts.ExhaustedRerouteAttempts) {
			rerouteTried = triedFixAgents(p.State, pr.Repo, pr.Number)
			rerouteAgent = rerouteFixerFor(p.State, pr, opts, touchesWorkflows)
		}
		if (pendingAttempts > 0 || !regressionGrant) && rerouteAgent == "" {
			p.recordFixExclusion(pr, FixDispatchExcludedAttemptsExhausted, attempts)
			p.addHuman(pr, FixAttemptsExhaustedHumanDecisionReason, now)
			return
		}
		if regressionGrant {
			agg = regressionFixAggregate(agg, regressions)
			maxAttempts += RegressionGrantAttempts
		} else {
			maxAttempts += opts.ExhaustedRerouteAttempts
		}
	}
	agent, from, routed := planFixer(pr, opts, touchesWorkflows)
	if rerouteAgent != "" {
		// An explicit reroute to another clanker: the untried agent takes
		// the fix planFixer would have sent to one that already failed it,
		// and the prompt names who already tried.
		agent, routed = rerouteAgent, false
		agg = rerouteFixAggregate(agg, rerouteTried)
	}
	if agent == "" {
		// Temporary runtime backpressure must remain retryable rather than
		// becoming a maintainer decision. Preserve the configuration hold only
		// when no candidate is capable even without the liveness filter and
		// the mode-pause filter (a mode pause ends when the mode changes).
		capabilityOnly := opts
		capabilityOnly.FixerAvailable = nil
		capabilityOnly.FixerModePaused = nil
		exclusion := FixDispatchExcludedNoEnabledFixer
		hold := ""
		if capable, _, _ := planFixer(pr, capabilityOnly, touchesWorkflows); capable == "" {
			hold = "no enabled kick-capable fixer agent is available"
			if opts.FixerPushBlocked != nil {
				noPushFilter := capabilityOnly
				noPushFilter.FixerPushBlocked = nil
				if selectFixerAgent(pr, noPushFilter) != "" {
					// Agents exist, but none of them can push to the PR
					// branch: hold for a human now instead of spending the
					// fix budget on rework that cannot land (#20677).
					hold = NoPushCapableFixerHumanDecisionReason
					exclusion = FixDispatchExcludedNoPushCapableFixer
				}
			}
		}
		p.recordFixExclusion(pr, exclusion, attempts)
		if hold != "" {
			p.addHuman(pr, hold, now)
		}
		return
	}
	attempts++
	msg := BuildFixPrompt(pr, agg, attempts, maxAttempts)
	p.FixKicks = append(p.FixKicks, DispatchKick{Agent: agent, Message: msg, PRRef: fmt.Sprintf("%s#%d", pr.Repo, pr.Number), Kind: "fix", Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, WorkflowsRouted: routed, WorkflowsRoutedFrom: from})
	fix := PendingFix{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, Agent: agent, Attempts: attempts, Dispatched: now, Reroute: rerouteAgent != ""}
	if req := pr.HumanChangeRequest; req != nil && SameHeadSHA(req.HeadSHA, pr.HeadSHA) {
		fix.RequestSource, fix.RequestID = req.Source, req.SourceID
	}
	p.State.Fixes = append(p.State.Fixes, fix)
}

// decisionFixPushedNothing reports whether f, a pending fix on pr's head,
// was kicked for the `/hive decision <text>` that still stands on that head
// and was delivered to its agent (a FixAttempt is recorded): the agent ran
// for the decision and the head did not move.
func decisionFixPushedNothing(attempts []FixAttempt, f PendingFix, pr PullRequest) bool {
	req := pr.HumanChangeRequest
	if req == nil || req.IsApproval() || req.Source != HumanChangeRequestSourceDecision || req.SourceID == 0 {
		return false
	}
	if f.RequestSource != req.Source || f.RequestID != req.SourceID || !SameHeadSHA(f.HeadSHA, pr.HeadSHA) || !SameHeadSHA(req.HeadSHA, pr.HeadSHA) {
		return false
	}
	return hasFixAttempt(attempts, f)
}

// decisionNoChangeHeld reports whether pr's head holds for its person
// because the fix run for the decision standing on it pushed nothing
// (DecisionNoChangeHoldReason). A newer decision on the same head carries
// another id and is planned again.
func decisionNoChangeHeld(holds []HumanReviewHold, pr PullRequest) bool {
	req := pr.HumanChangeRequest
	if req == nil || req.Source != HumanChangeRequestSourceDecision || req.SourceID == 0 {
		return false
	}
	want := DecisionNoChangeHoldReason(req.SourceID)
	for _, h := range holds {
		if h.Reason == want && samePRHead(h.Repo, h.Number, h.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) {
			return true
		}
	}
	return false
}

// carriedRequestFixPending returns the fix already kicked for pr's
// maintainer request when that request was carried onto pr's head over the
// hive's own base merge (CarriedFromHead set) and that fix is still open:
// same PR, same request source and ID, at another head, no FixAttempt
// recorded for it yet, and not past PendingFixTTL. Once its FixAttempt is
// recorded (attempts) the carried head is planned under the ordinary rules,
// as before carried requests were deduplicated.
func carriedRequestFixPending(fixes []PendingFix, attempts []FixAttempt, pr PullRequest, opts DispatchOptions, now time.Time) (PendingFix, bool) {
	req := pr.HumanChangeRequest
	if req == nil || strings.TrimSpace(req.CarriedFromHead) == "" || req.SourceID == 0 {
		return PendingFix{}, false
	}
	for _, f := range fixes {
		if f.Number != pr.Number || !strings.EqualFold(f.Repo, pr.Repo) || SameHeadSHA(f.HeadSHA, pr.HeadSHA) {
			continue
		}
		if f.RequestSource != req.Source || f.RequestID != req.SourceID {
			continue
		}
		if hasFixAttempt(attempts, f) || pendingFixExpired(f, opts, now) {
			continue
		}
		return f, true
	}
	return PendingFix{}, false
}

func (p *DispatchPlan) addHuman(pr PullRequest, reason string, now time.Time) {
	hold := HumanReviewHold{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, Reason: reason, UpdatedAt: now}
	if !hasHuman(p.State.Human, hold) {
		p.NewHuman = append(p.NewHuman, hold)
	}
	p.State.Human = upsertHuman(p.State.Human, hold)
}

// PlacedByVerdict reports whether h is the hold the dispatcher parks for agg's
// own reject or requires_human verdict, as opposed to a fix-cap or no-fixer hold.
func (h HumanReviewHold) PlacedByVerdict(agg Aggregate) bool {
	if h.Reason == humanReason(agg) {
		return true
	}
	if !agg.PersonQuestionWaits {
		return false
	}
	// The hold was placed when the verdict still read requires_human.
	agg.Reasons = slices.DeleteFunc(slices.Clone(agg.Reasons), func(r string) bool { return r == ChangesFirstReason })
	agg.Verdict = VerdictRequiresHuman
	return h.Reason == humanReason(agg)
}

func humanReason(agg Aggregate) string {
	if len(agg.Reasons) > 0 {
		return strings.Join(agg.Reasons, "; ")
	}
	if agg.Verdict == VerdictReject {
		return "review verdict reject"
	}
	return "review verdict requires_human"
}

// pendingFixExpired reports whether a pending fix outlived PendingFixTTL with
// no head change. A row with no dispatched_at has no measurable age.
func pendingFixExpired(f PendingFix, opts DispatchOptions, now time.Time) bool {
	ttl := opts.PendingFixTTL
	if ttl < 0 || f.Dispatched.IsZero() {
		return false
	}
	if ttl == 0 {
		ttl = DefaultPendingFixTTL
	}
	return now.Sub(f.Dispatched) >= ttl
}

func adoptedHiveOwnedFix(pr PullRequest, opts DispatchOptions) bool {
	return adoptedOwnsBranch(pr) && hiveAuthored(pr, opts)
}

func (p *DispatchPlan) recordFixExclusion(pr PullRequest, reason string, attempts int) {
	p.FixExclusions = append(p.FixExclusions, FixDispatchExclusion{
		Repo:     pr.Repo,
		Number:   pr.Number,
		HeadSHA:  pr.HeadSHA,
		Author:   strings.TrimSpace(pr.Author),
		Reason:   reason,
		Attempts: attempts,
	})
}

// recordFixExclusionHeld records an exclusion that names who holds the PR in
// the other channel (FixDispatchExclusion.HeldBy).
func (p *DispatchPlan) recordFixExclusionHeld(pr PullRequest, reason, holder string, attempts int) {
	p.recordFixExclusion(pr, reason, attempts)
	if n := len(p.FixExclusions); n > 0 {
		p.FixExclusions[n-1].HeldBy = holder
	}
}

func hasLabelFold(labels []string, want string) bool {
	for _, label := range labels {
		if strings.EqualFold(strings.TrimSpace(label), want) {
			return true
		}
	}
	return false
}

// fixerCandidates is the fix kick's candidate order: review.fixer_agent, the
// PR's lane, the default fixer, then review.fixer_fallback_agents.
func fixerCandidates(pr PullRequest, opts DispatchOptions) []string {
	candidates := []string{strings.TrimSpace(opts.FixerAgent), strings.TrimSpace(pr.Lane), DefaultFixerAgent}
	return append(candidates, opts.FixerFallbackAgents...)
}

// fixerUsable reports whether candidate may take a fix kick: enabled,
// unpaused, kick-driven and not on demand, available when FixerAvailable is
// set, not paused by the governor's current mode when FixerModePaused is set
// (hivecommons/hive#26536), and able to push to a PR branch when
// FixerPushBlocked is set (hivecommons/hive#20677).
func fixerUsable(candidate string, opts DispatchOptions) bool {
	if candidate == "" || fixerPushBlocked(candidate, opts) || (opts.FixerAvailable != nil && !opts.FixerAvailable(candidate)) {
		return false
	}
	if opts.FixerModePaused != nil && opts.FixerModePaused(candidate) {
		return false
	}
	for _, a := range opts.Agents {
		if a.Name == candidate && a.Enabled && !a.Paused && !a.OnDemand && a.UsesKick {
			return true
		}
	}
	return false
}

// fixerPushBlocked reports a candidate whose mode cannot push to a PR branch.
func fixerPushBlocked(candidate string, opts DispatchOptions) bool {
	return opts.FixerPushBlocked != nil && opts.FixerPushBlocked(candidate)
}

func selectFixerAgent(pr PullRequest, opts DispatchOptions) string {
	blocked := false
	for _, candidate := range fixerCandidates(pr, opts) {
		if candidate == "" {
			continue
		}
		if fixerPushBlocked(candidate, opts) {
			blocked = true
			continue
		}
		if fixerUsable(candidate, opts) {
			return candidate
		}
	}
	// Only a hive whose configured fixer cannot push falls back to the
	// built-in builder lanes (#20677).
	if blocked && opts.FixerLanePushCapable != nil {
		for _, lane := range append(append([]string(nil), PushCapableFixerFallbacks...), opts.FixerExtraLanes...) {
			if opts.FixerLanePushCapable(lane) && fixerUsable(lane, opts) {
				return lane
			}
		}
	}
	return ""
}

// ConfirmDeliveredInProgress is ConfirmDelivered for a kick pass that is still
// delivering: it records the kicks delivered so far and drops nothing for the
// planned kicks not yet delivered. A kick still being sent may already have
// reached its agent, and the verdict relay binds that agent's verdict to the
// pending rows on disk; dropping them at an intermediate persist bound a
// decision verdict as advisory (hivecommons/hive#15559). The end-of-pass
// persist uses ConfirmDelivered to release the kicks that never landed.
func ConfirmDeliveredInProgress(state DispatchState, delivered []DispatchKick) DispatchState {
	return ConfirmDelivered(state, delivered, delivered)
}

func ConfirmDelivered(state DispatchState, planned, delivered []DispatchKick) DispatchState {
	now := time.Now().UTC()
	deliveredSet := map[string]bool{}
	for _, k := range delivered {
		deliveredSet[dispatchKickKey(k)] = true
		if k.Kind == "review" {
			// One recent entry per perspective the kick covered, not one for
			// the kick. The verdict relay binds a late verdict to a recent
			// entry by perspective, so a combined kick recorded under its
			// first perspective alone would leave every other verdict in the
			// array with nothing to bind to once its pending entry is gone.
			for _, p := range kickPerspectives(k) {
				// Dispatched carries the pending row's planning time, so a
				// verdict that binds this row after the pending one is gone
				// (pending_ttl, a settled head) is still known as a review
				// asked for at that time (review.KeepsPriorReport).
				state.Recent = upsertRecentReview(state.Recent, RecentReview{RequestedChanges: k.RequestedChanges.ForPerspective(k.Perspective, p), Repo: k.Repo, Number: k.Number, HeadSHA: k.HeadSHA, BodyDigest: k.BodyDigest, Perspective: p, Agent: k.Agent, Head: k.Head, Decision: k.Decision, AuthorAgent: k.AuthorAgent, HiveAuthored: k.HiveAuthored, AuthorModel: k.AuthorModel, ReviewModel: k.ReviewModel, DeltaPreviousHead: k.DeltaPreviousHead, Dispatched: pendingDispatchedAt(state.Pending, k, p), Confirmed: now, Priority: k.Priority})
			}
		}
	}
	// Undelivered is keyed per PERSPECTIVE, because pending entries are. A
	// combined kick wrote one pending entry for each perspective it covered;
	// if it never reached the agent, every one of those must be released or
	// the ones after the first stay "pending" for a review that never
	// happened — never re-dispatched, never judged, and holding the PR's
	// unanimity check open indefinitely.
	undelivered := map[string]bool{}
	for _, k := range planned {
		if deliveredSet[dispatchKickKey(k)] {
			continue
		}
		if k.Kind != "review" {
			undelivered[dispatchKickKey(k)] = true
			continue
		}
		for _, p := range kickPerspectives(k) {
			one := k
			one.Perspective = p
			undelivered[dispatchKickKey(one)] = true
		}
	}
	var pending []PendingReview
	for _, p := range state.Pending {
		k := DispatchKick{Kind: "review", Agent: p.Agent, Repo: p.Repo, Number: p.Number, HeadSHA: p.HeadSHA, Perspective: p.Perspective}
		if !undelivered[dispatchKickKey(k)] {
			if p.Delivered.IsZero() && pendingRowDelivered(p, delivered) {
				// The row itself records that its kick reached the agent,
				// so the relay can tell the dispatch's own answer from a
				// queue-mode review for as long as the row lives, past the
				// recent-dispatch row's 24-hour retention
				// (review.PendingDelivered).
				p.Delivered = now
			}
			pending = append(pending, p)
		}
	}
	state.Pending = pending
	var fixes []PendingFix
	for _, f := range state.Fixes {
		k := DispatchKick{Kind: "fix", Agent: f.Agent, Repo: f.Repo, Number: f.Number, HeadSHA: f.HeadSHA}
		if deliveredSet[dispatchKickKey(k)] && !hasFixAttempt(state.FixAttempts, f) {
			state.FixAttempts = append(state.FixAttempts, FixAttempt{Repo: f.Repo, Number: f.Number, HeadSHA: f.HeadSHA, Agent: f.Agent, Attempts: f.Attempts, Dispatched: f.Dispatched, Reroute: f.Reroute})
		}
		if !undelivered[dispatchKickKey(k)] {
			fixes = append(fixes, f)
		}
	}
	state.Fixes = fixes
	state.Recent = pruneRecentReviews(state.Recent, now)
	return state
}

// pendingRowDelivered reports whether pending row p belongs to one of the
// delivered review kicks: same agent, PR head, review head and decision step,
// and a perspective the kick covered.
func pendingRowDelivered(p PendingReview, delivered []DispatchKick) bool {
	for _, k := range delivered {
		if k.Kind != "review" || k.Agent != p.Agent || k.Head != p.Head || k.Decision != p.Decision ||
			!samePRHead(k.Repo, k.Number, k.HeadSHA, p.Repo, p.Number, p.HeadSHA) {
			continue
		}
		for _, persp := range kickPerspectives(k) {
			if persp == p.Perspective {
				return true
			}
		}
	}
	return false
}

// pendingDispatchedAt is when the pending row a delivered kick wrote for
// perspective p was planned: the latest matching row's dispatched_at, zero
// when none matches.
func pendingDispatchedAt(pending []PendingReview, k DispatchKick, p Perspective) time.Time {
	var at time.Time
	for _, e := range pending {
		if e.Agent != k.Agent || e.Perspective != p || e.Head != k.Head || e.Decision != k.Decision ||
			!samePRHead(e.Repo, e.Number, e.HeadSHA, k.Repo, k.Number, k.HeadSHA) {
			continue
		}
		if e.Dispatched.After(at) {
			at = e.Dispatched
		}
	}
	return at
}

// kickPerspectives is every perspective a kick covers: the combined list when
// set, else the single Perspective. Never empty for a review kick.
func kickPerspectives(k DispatchKick) []Perspective {
	if len(k.Perspectives) > 0 {
		return k.Perspectives
	}
	return []Perspective{k.Perspective}
}

func upsertRecentReview(items []RecentReview, item RecentReview) []RecentReview {
	for i := range items {
		if recentReviewSameDispatch(items[i], item) {
			items[i] = item
			return items
		}
	}
	return append(items, item)
}

func pruneRecentReviews(items []RecentReview, now time.Time) []RecentReview {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	cutoff := now.Add(-RecentDispatchTTL)
	out := items[:0]
	for _, item := range items {
		if item.Confirmed.IsZero() || !item.Confirmed.Before(cutoff) {
			out = append(out, item)
		}
	}
	return out
}

func recentReviewSameDispatch(a, b RecentReview) bool {
	return strings.EqualFold(strings.TrimSpace(a.Repo), strings.TrimSpace(b.Repo)) &&
		a.Number == b.Number &&
		strings.TrimSpace(a.HeadSHA) == strings.TrimSpace(b.HeadSHA) &&
		a.Perspective == b.Perspective &&
		a.Agent == b.Agent
}

func BuildFixPrompt(pr PullRequest, agg Aggregate, attempt, maxAttempts int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[review-fix:%s#%d]\n", pr.Repo, pr.Number)
	fmt.Fprintf(&b, "Fix review findings for PR %s#%d", pr.Repo, pr.Number)
	if pr.Title != "" {
		fmt.Fprintf(&b, " — %s", pr.Title)
	}
	b.WriteString(".\n")
	if pr.URL != "" {
		fmt.Fprintf(&b, "URL: %s\n", pr.URL)
	}
	if pr.HeadSHA != "" {
		fmt.Fprintf(&b, "Head SHA: %s\n", pr.HeadSHA)
	}
	fmt.Fprintf(&b, "Auto-fix attempt %d of %d. Stay narrowly scoped to the review findings below; push a new commit to the PR branch.\n\n", attempt, maxAttempts)
	fmt.Fprintf(&b, "When committing the fix, include this exact git trailer so rework metrics can count the attempt: Hive-Fix-Attempt: %d/%d\n\n", attempt, maxAttempts)
	// Sign only the agent's own commits: a blanket `git rebase --signoff`
	// re-signs every commit in the range, a contributor's too
	// (hivecommons/hive#19267 and its follow-up audit).
	b.WriteString("REQUIRED: every follow-up commit MUST carry a Signed-off-by trailer: create it with `git commit -s`, and if a commit you authored lacks one, sign off ONLY your own commits before pushing: `git rebase <base> --exec " + stagelabels.OwnSignoffRebaseExec + "`. Never add your Signed-off-by to a commit someone else wrote. An unsigned fix commit bounces the PR to no-dco.\n\n")
	// Session notes (hivecommons/hive#20678): per-PR notes in a shared file
	// conflict with every concurrent PR, and a rework must not delete
	// another session's notes.
	b.WriteString(stagelabels.SessionNotesRule + " " + stagelabels.SessionNotesRebaseRule + "\n\n")
	if req := pr.HumanChangeRequest; req != nil && strings.TrimSpace(req.Body) != "" {
		b.WriteString(humanChangeRequestPromptSection(*req))
	}
	for _, p := range agg.RequestedChanges {
		if !p.Done {
			fmt.Fprintf(&b, "Outstanding request from %s: %q\nEvidence: %q\n", p.Reviewer, p.Point, p.Evidence)
		}
	}
	b.WriteString("Aggregated review findings:\n")
	if len(agg.Findings) == 0 && len(agg.Reasons) == 0 {
		if pr.HumanChangeRequest != nil {
			b.WriteString("- No structured swarm findings for this head; the maintainer instruction above is the whole scope.\n")
		} else {
			b.WriteString("- Review requested changes but did not include structured findings; inspect the PR conversation and latest diff.\n")
		}
	}
	for _, reason := range agg.Reasons {
		fmt.Fprintf(&b, "- %s\n", reason)
	}
	for _, f := range agg.Findings {
		fmt.Fprintf(&b, "- [%s/%s] %s: %s\n", f.Perspective, f.Finding.Severity, f.Finding.Title, f.Finding.Summary)
	}
	b.WriteString("\nReturn the standard fix AgentReport when done. If the findings are unsafe or ambiguous, request human review instead of guessing.\n")
	return b.String()
}

// humanChangeRequestPromptSection renders a maintainer's instruction into
// the fix prompt. The body goes in verbatim: it is the maintainer's words,
// and paraphrasing a conditional answer is how the condition gets lost.
func humanChangeRequestPromptSection(req HumanChangeRequest) string {
	var b strings.Builder
	actor := strings.TrimSpace(req.Actor)
	if actor == "" {
		actor = "maintainer"
	}
	what := "changes-requested review"
	if req.Source == HumanChangeRequestSourceDecision {
		what = "/hive decision"
	}
	fmt.Fprintf(&b, "Maintainer instruction (@%s via %s", actor, what)
	if url := strings.TrimSpace(req.URL); url != "" {
		fmt.Fprintf(&b, ", %s", url)
	}
	b.WriteString("). This is the primary instruction; implement it as written and treat the swarm findings below as secondary:\n")
	for _, line := range strings.Split(strings.TrimRight(req.Body, "\n"), "\n") {
		fmt.Fprintf(&b, "> %s\n", line)
	}
	b.WriteString("\n")
	return b.String()
}

func removeHumanForHead(items []HumanReviewHold, pr PullRequest) []HumanReviewHold {
	kept := items[:0]
	for _, h := range items {
		if samePRHead(h.Repo, h.Number, h.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) {
			continue
		}
		kept = append(kept, h)
	}
	return kept
}

func (a Artifact) AggregateFor(repo string, number int, headSHA string) (Aggregate, bool) {
	return a.AggregateForBody(repo, number, headSHA, "")
}

func (a Artifact) AggregateForBody(repo string, number int, headSHA, bodyDigest string) (Aggregate, bool) {
	wantRepo := strings.TrimSpace(repo)
	wantSHA := strings.TrimSpace(headSHA)
	wantBody := strings.TrimSpace(bodyDigest)
	var fallback Aggregate
	var haveFallback bool
	for _, item := range a.Items {
		// Match on identity first. Normalize rewrites only the routing
		// verdict, never the repo, number or head, and it is the expensive
		// step (a risk-term scan over every reason and finding): running it
		// on every aggregate in the artifact for every lookup made one review
		// queue rebuild cost (open PRs x recorded aggregates) scans
		// (hivecommons/hive#26188).
		if item.Number != number || strings.TrimSpace(item.Repo) != wantRepo || !SameHeadSHA(item.HeadSHA, wantSHA) {
			continue
		}
		item = item.Normalize()
		if wantBody != "" && strings.TrimSpace(item.BodyDigest) == wantBody {
			return item, true
		}
		if !haveFallback || item.RecordedAt.After(fallback.RecordedAt) {
			fallback = item
			haveFallback = true
		}
	}
	return fallback, haveFallback
}

// effectiveMaxPerspectivesPerPR returns the per-PR perspective cap, or 0 for
// "no cap". Unlimited is the default deliberately: fanning every perspective
// out at once is the review swarm's designed behavior, and a hive that wants
// depth on each PR should keep getting it. The cap is for the opposite
// situation — a queue too deep to review in depth — and is opt-in so no
// existing hive silently changes shape.
func (o DispatchOptions) effectiveMaxPerspectivesPerPR() int {
	if o.MaxPerspectivesPerPR <= 0 {
		return 0
	}
	return o.MaxPerspectivesPerPR
}

func reviewCapableAgents(opts DispatchOptions) []AgentCapability {
	allowed := ReviewerAgentSet(opts.ReviewerAgents)
	var out []AgentCapability
	for _, a := range opts.Agents {
		if a.Name == "" || !a.Enabled || a.Paused || a.Draining || a.OnDemand || !a.UsesKick {
			continue
		}
		if ReviewCapable(a, allowed) {
			out = append(out, a)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ReviewCapable reports whether one agent is a reviewer under the same rule
// the dispatcher uses to hand out review kicks: when review.reviewer_agents
// names lanes, membership in that set decides; otherwise the agent's role is
// reviewer, or (legacy) its name, aliases or keywords carry the review token.
// The relay uses it to
// decide whose dispatch-less verdicts may be recorded. A replica is review-
// capable when its base agent is a listed reviewer.
func ReviewCapable(a AgentCapability, reviewerAgents map[string]bool) bool {
	if len(reviewerAgents) > 0 {
		// Naming a base admits its replicas and the heads derived from its
		// review_heads.
		return reviewerAgents[a.Name] || reviewerAgents[baseOf(a)] ||
			(a.ReviewHeadOf != "" && reviewerAgents[a.ReviewHeadOf])
	}
	return !a.Adjudicates && hasReviewCapability(a)
}

// ReviewsOrAdjudicates is ReviewCapable with the adjudicator counted in: the
// agents whose review comment the relay takes as a reviewer's, and which open
// pull requests never hold back. The adjudicator posts its verdict that way.
func ReviewsOrAdjudicates(a AgentCapability, reviewerAgents map[string]bool) bool {
	a.Adjudicates = false
	return ReviewCapable(a, reviewerAgents)
}

// ReviewerAgentSet builds the membership set ReviewCapable consults from the
// configured review.reviewer_agents list.
func ReviewerAgentSet(names []string) map[string]bool {
	set := map[string]bool{}
	for _, name := range names {
		if n := strings.TrimSpace(name); n != "" {
			set[n] = true
		}
	}
	return set
}

func hasReviewCapability(a AgentCapability) bool {
	// The role is decisive. A configured role that is not the agent's own
	// name is the only thing consulted: a review role is a reviewer, any
	// other role is not, and a name, alias or keyword cannot change that.
	// The token scan below runs only for a pack agent whose role is unset or
	// equals its own name (config defaults a role-less agent's role to its
	// name), which is the legacy name convention.
	role := config.NormalizeRole(a.Role)
	if role != "" && role != config.NormalizeRole(a.Name) {
		return strings.Contains(role, reviewRoleToken)
	}
	fields := append([]string{a.Name, a.Role}, a.Aliases...)
	fields = append(fields, a.LaneKeywords...)
	fields = append(fields, a.DetectKeywords...)
	for _, f := range fields {
		if strings.Contains(strings.ToLower(f), reviewRoleToken) {
			return true
		}
	}
	return false
}

// dispatchableMissingPerspectives is pendingMissingPerspectives with
// final_review held back until the rest of the set approved this head
// (holdFinalReview), so a head waiting only on the final pass's turn is not
// recorded as waiting for a reviewer.
func dispatchableMissingPerspectives(state DispatchState, pr PullRequest, set PerspectiveSet, delivered map[Perspective]Verdict) []Perspective {
	return holdFinalReview(pendingMissingPerspectives(state, pr, set.List(), delivered), set, delivered)
}

// pendingMissingPerspectives lists the perspectives this head still needs
// asked: not already dispatched (state.Pending) and not already reported
// (delivered, the perspectives of an incomplete aggregate for this head).
func pendingMissingPerspectives(state DispatchState, pr PullRequest, perspectives []Perspective, delivered map[Perspective]Verdict) []Perspective {
	pending := map[Perspective]bool{}
	for _, p := range state.Pending {
		if samePRHead(p.Repo, p.Number, p.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) &&
			strings.TrimSpace(p.BodyDigest) == strings.TrimSpace(pr.BodyDigest) {
			pending[p.Perspective] = true
		}
	}
	for p := range delivered {
		pending[p] = true
	}
	if len(perspectives) == 0 {
		perspectives = DefaultPerspectives
	}
	var missing []Perspective
	for _, p := range perspectives {
		if !pending[p] {
			missing = append(missing, p)
		}
	}
	return missing
}

func removeCompletedReviews(pending []PendingReview, artifact Artifact) []PendingReview {
	out := pending[:0]
	for _, p := range pending {
		if !PendingReviewCompleted(p, artifact) {
			out = append(out, p)
		}
	}
	return out
}

// PendingReviewCompleted is the dispatch ledger's completion rule, shared
// with display consumers. Another agent's same-perspective report is not a
// receipt for this assignment.
func PendingReviewCompleted(p PendingReview, artifact Artifact) bool {
	agg, ok := artifact.AggregateForBody(p.Repo, p.Number, p.HeadSHA, p.BodyDigest)
	if !ok || strings.TrimSpace(agg.BodyDigest) != strings.TrimSpace(p.BodyDigest) ||
		(!agg.RecordedAt.IsZero() && agg.RecordedAt.Before(p.Dispatched)) {
		return false
	}
	_, reported := agg.Perspectives[p.Perspective]
	if !reported && agg.ReviewError && !p.Decision && containsPerspective(agg.ReviewErrorPerspectives, p.Perspective) {
		// The assignment ended in a hive-side failure. It is answered; the
		// retry is a new dispatch after the backoff.
		reported = true
	} else if p.Decision {
		reported = reported && agg.Decided && agg.Verdict != VerdictIncomplete
	} else if p.Head != "" {
		reported = containsHead(agg.Heads[p.Perspective], p.Head)
	}
	if !reported {
		return false
	}
	for _, receipt := range agg.ReportReceipts {
		if receipt.Agent != "" && receipt.Agent == p.Agent &&
			receipt.Perspective == p.Perspective && receipt.Head == p.Head &&
			receipt.Decided == p.Decision && !receipt.ReceivedAt.IsZero() &&
			!receipt.ReceivedAt.Before(p.Dispatched) {
			return true
		}
	}
	return false
}

// PendingReviewerOccupancy counts durable dispatch bookkeeping, not running
// processes. Confirmation means kick delivery, never review completion.
func PendingReviewerOccupancy(state DispatchState) (records, agents, confirmedAgents int) {
	pending := map[string]bool{}
	confirmed := map[string]bool{}
	for _, p := range state.Pending {
		pending[p.Agent] = true
		for _, r := range state.Recent {
			if r.Agent == p.Agent && r.Perspective == p.Perspective && r.Head == p.Head &&
				r.Decision == p.Decision && r.BodyDigest == p.BodyDigest &&
				samePRHead(r.Repo, r.Number, r.HeadSHA, p.Repo, p.Number, p.HeadSHA) &&
				!r.Confirmed.IsZero() && !r.Confirmed.Before(p.Dispatched) {
				confirmed[p.Agent] = true
				break
			}
		}
	}
	return len(state.Pending), len(pending), len(confirmed)
}

// revisitInFlight reports whether this head already has a review dispatched
// after the revise cutoff — i.e. the revisit has been kicked and its verdict
// has not yet replaced the stale one.
func revisitInFlight(state DispatchState, pr PullRequest, cutoff time.Time) bool {
	for _, p := range state.Pending {
		if samePRHead(p.Repo, p.Number, p.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) && p.Dispatched.After(cutoff) {
			return true
		}
	}
	return false
}

// removePendingForPerspectives drops this head's pending entries for the
// perspectives that have already reported, leaving the ones still owed so
// their TTL keeps running.
func removePendingForPerspectives(pending []PendingReview, pr PullRequest, reported map[Perspective]Verdict) []PendingReview {
	out := pending[:0]
	for _, p := range pending {
		if _, done := reported[p.Perspective]; done && samePRHead(p.Repo, p.Number, p.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) {
			continue
		}
		out = append(out, p)
	}
	return out
}

func removePendingForHead(pending []PendingReview, pr PullRequest) []PendingReview {
	out := pending[:0]
	for _, p := range pending {
		if !samePRHead(p.Repo, p.Number, p.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) {
			out = append(out, p)
		}
	}
	return out
}

func pruneState(state DispatchState, prs []PullRequest, org string) DispatchState {
	openHeads := map[string]bool{}
	authorAgents := map[string]string{}
	openPRs := map[string]bool{}
	for _, pr := range prs {
		repo := fullRepoName(pr.Repo, org)
		key := reviewKey(repo, pr.Number, pr.HeadSHA, "")
		openHeads[key] = true
		if strings.TrimSpace(pr.AuthorAgent) != "" {
			authorAgents[key] = pr.AuthorAgent
		}
		openPRs[fmt.Sprintf("%s#%d", repo, pr.Number)] = true
	}
	var pending []PendingReview
	for _, p := range state.Pending {
		key := reviewKey(p.Repo, p.Number, p.HeadSHA, "")
		if openHeads[key] {
			if strings.TrimSpace(p.AuthorAgent) == "" {
				p.AuthorAgent = authorAgents[key]
			}
			if strings.TrimSpace(p.AuthorAgent) != "" && p.Agent == p.AuthorAgent {
				continue
			}
			pending = append(pending, p)
		}
	}
	state.Pending = pending
	state.Recent = pruneRecentReviews(state.Recent, time.Now().UTC())
	var fixes []PendingFix
	for _, f := range state.Fixes {
		if openPRs[fmt.Sprintf("%s#%d", f.Repo, f.Number)] {
			fixes = append(fixes, f)
		}
	}
	state.Fixes = fixes
	var human []HumanReviewHold
	for _, h := range state.Human {
		if openHeads[reviewKey(h.Repo, h.Number, h.HeadSHA, "")] {
			human = append(human, h)
		}
	}
	state.Human = human
	var withheld []WithheldFix
	for _, w := range state.Withheld {
		if openHeads[reviewKey(w.Repo, w.Number, w.HeadSHA, "")] {
			withheld = append(withheld, w)
		}
	}
	state.Withheld = withheld
	var redispatches []RedispatchCount
	for _, r := range state.Redispatches {
		if openHeads[reviewKey(r.Repo, r.Number, r.HeadSHA, "")] {
			redispatches = append(redispatches, r)
		}
	}
	state.Redispatches = redispatches
	var capRedispatches []RedispatchCount
	for _, r := range state.CapRedispatches {
		if openHeads[reviewKey(r.Repo, r.Number, r.HeadSHA, "")] {
			capRedispatches = append(capRedispatches, r)
		}
	}
	state.CapRedispatches = capRedispatches
	var starved []RevisitStarvation
	for _, s := range state.RevisitStarved {
		if openHeads[reviewKey(s.Repo, s.Number, s.HeadSHA, "")] {
			starved = append(starved, s)
		}
	}
	state.RevisitStarved = starved
	var waits []ReviewWaitRecord
	for _, w := range state.Waits {
		if openHeads[reviewKey(w.Repo, w.Number, w.HeadSHA, "")] {
			waits = append(waits, w)
		}
	}
	state.Waits = waits
	var holds []ProviderHoldRecord
	for _, h := range state.ProviderHolds {
		if openHeads[reviewKey(h.Repo, h.Number, h.HeadSHA, "")] {
			holds = append(holds, h)
		}
	}
	state.ProviderHolds = holds
	var recovered []CheckRecoveredRevisit
	for _, r := range state.CheckRecovered {
		if openHeads[reviewKey(r.Repo, r.Number, r.HeadSHA, "")] {
			recovered = append(recovered, r)
		}
	}
	state.CheckRecovered = recovered
	var reviewErrors []ReviewErrorRetry
	for _, r := range state.ReviewErrors {
		if openHeads[reviewKey(r.Repo, r.Number, r.HeadSHA, "")] {
			reviewErrors = append(reviewErrors, r)
		}
	}
	state.ReviewErrors = reviewErrors
	state = pruneReviewHeadState(state, openHeads)
	return state
}

func fullRepoName(repo, org string) string {
	if repo == "" || strings.Contains(repo, "/") || org == "" {
		return repo
	}
	return org + "/" + repo
}

func isAgentAuthored(author, aiAuthor string) bool {
	author = strings.TrimSpace(author)
	return author != "" && (strings.EqualFold(author, strings.TrimSpace(aiAuthor)) || strings.HasSuffix(author, "[bot]"))
}

func samePRHead(repo string, number int, sha string, wantRepo string, wantNumber int, wantSHA string) bool {
	return number == wantNumber && strings.TrimSpace(repo) == strings.TrimSpace(wantRepo) && SameHeadSHA(sha, wantSHA)
}

func fixIndex(fixes []PendingFix, repo string, number int, headSHA string) int {
	for i, f := range fixes {
		if samePRHead(f.Repo, f.Number, f.HeadSHA, repo, number, headSHA) {
			return i
		}
	}
	return -1
}

func maxFixAttemptsForPR(fixes []PendingFix, repo string, number int) int {
	max := 0
	for _, f := range fixes {
		if f.Repo == repo && f.Number == number && f.Attempts > max {
			max = f.Attempts
		}
	}
	return max
}

func maxHistoricalFixAttemptsForPR(fixes []FixAttempt, repo string, number int) int {
	max := 0
	for _, f := range fixes {
		if f.Repo == repo && f.Number == number && f.Attempts > max {
			max = f.Attempts
		}
	}
	return max
}

func hasFixAttempt(items []FixAttempt, pending PendingFix) bool {
	for _, item := range items {
		if item.Repo == pending.Repo && item.Number == pending.Number && item.HeadSHA == pending.HeadSHA && item.Agent == pending.Agent && item.Attempts == pending.Attempts {
			return true
		}
	}
	return false
}

func upsertHuman(items []HumanReviewHold, item HumanReviewHold) []HumanReviewHold {
	for i := range items {
		if samePRHead(items[i].Repo, items[i].Number, items[i].HeadSHA, item.Repo, item.Number, item.HeadSHA) {
			items[i] = item
			return items
		}
	}
	return append(items, item)
}

func hasHuman(items []HumanReviewHold, item HumanReviewHold) bool {
	for i := range items {
		if samePRHead(items[i].Repo, items[i].Number, items[i].HeadSHA, item.Repo, item.Number, item.HeadSHA) {
			return true
		}
	}
	return false
}

func dispatchKickKey(k DispatchKick) string {
	return fmt.Sprintf("%s|%s|%s#%d@%s|%s", k.Kind, k.Agent, strings.TrimSpace(k.Repo), k.Number, strings.TrimSpace(k.HeadSHA), k.Perspective)
}

// staleVerdictRevisitable reports whether an existing verdict should be set
// aside so the PR is reviewed again, despite its head SHA being unchanged.
//
// Both gates must pass. The repo must be allowlisted for revision, so a
// revisit can only happen where the hive also holds the quieter in-place
// correction path and cannot stack a second review on someone's PR. And the
// verdict must predate the configured cutoff, which is what scopes the
// correction to verdicts produced by the reviewer that was wrong.
//
// The cutoff is self-limiting: a complete re-review records a fresh timestamp
// that is necessarily after it, so a PR is revisited at most once per bump
// rather than entering a loop. An incomplete re-review of a requires_human
// head keeps the prior verdict and its RecordedAt (see CollectAndMerge), so
// that PR stays revisitable until full perspective coverage replaces it.
func staleVerdictRevisitable(repo string, agg Aggregate, opts DispatchOptions) bool {
	if opts.ReviseVerdictsBefore.IsZero() || len(opts.ReviseRepos) == 0 {
		return false
	}
	if !reviseRepoAllowed(repo, opts.ReviseRepos) {
		return false
	}
	if agg.RecordedAt.IsZero() {
		// An undated verdict cannot be shown to predate the cutoff. Leave it
		// alone rather than guess: re-reviewing on a guess is how a narrow
		// correction turns into a sweep.
		return false
	}
	return agg.RecordedAt.Before(opts.ReviseVerdictsBefore)
}

// reviseRepoAllowed reports whether a repo is in the revision allowlist.
func reviseRepoAllowed(repo string, allowlist []string) bool {
	want := strings.ToLower(strings.TrimSpace(repo))
	if want == "" {
		return false
	}
	for _, entry := range allowlist {
		if strings.EqualFold(strings.TrimSpace(entry), want) {
			return true
		}
	}
	return false
}
