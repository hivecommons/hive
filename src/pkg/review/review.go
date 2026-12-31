// Package review models Hive's structured multi-perspective PR review verdicts.
package review

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/outputschema"
	"github.com/hivecommons/hive/pkg/review/reviewtext"
	"github.com/hivecommons/hive/pkg/sentinel"
)

const (
	PerspectiveCorrectness     Perspective = "correctness"
	PerspectiveSecurity        Perspective = "security"
	PerspectiveIntentAlignment Perspective = "intent-alignment"
	PerspectiveStyle           Perspective = "style"
	PerspectiveDocsCurrency    Perspective = "docs-currency"
	// PerspectivePlanMatch scores a PR against the approved plan wave it
	// claims to implement (hivecommons/hive#8317). Built in but NOT in
	// DefaultPerspectives: it runs only when review.plan_match.enabled is set,
	// because it needs the run trailers (#8310) and a plan to compare against,
	// and a hive without either would pay a perspective for nothing.
	PerspectivePlanMatch Perspective = "plan_match"
	// PerspectiveFinalReview is the opt-in last pass before merge
	// (review.final_review, hivecommons/hive#21582). Built in but NOT in
	// DefaultPerspectives. The swarm holds it back until every other
	// perspective has approved the head (holdFinalReview), and an aggregate
	// is approve only once it has approved too (finalReviewSatisfied).
	PerspectiveFinalReview Perspective = "final_review"
)

var DefaultPerspectives = []Perspective{
	PerspectiveCorrectness,
	PerspectiveSecurity,
	PerspectiveIntentAlignment,
	PerspectiveStyle,
	PerspectiveDocsCurrency,
}

type Perspective string

type Verdict string

const (
	VerdictApprove          Verdict = "approve"
	VerdictChangesRequested Verdict = "changes_requested"
	VerdictRequiresHuman    Verdict = "requires_human"
	VerdictReject           Verdict = "reject"
	// VerdictIncomplete is an aggregate-only state: every perspective that
	// reported approved, but the head has not yet received every perspective
	// it is owed. It is not a judgement — nothing disagreed and no human is
	// needed — it is a review still in progress, and the dispatcher keeps
	// asking for the missing perspectives. A perspective report may never
	// carry it (see validVerdict).
	VerdictIncomplete Verdict = "incomplete"
)

const (
	// DefaultHumanThreshold is the first finding severity that promotes an
	// aggregate review to requires_human even when perspective verdicts agree.
	DefaultHumanThreshold = outputschema.SeverityHigh

	// DefaultFixCycleCap mirrors escalation.MaxReEngagements so review-triggered
	// bot fix iterations share the same bounded-loop policy as CI re-engagements.
	DefaultFixCycleCap = escalation.MaxReEngagements

	ReviewReportFilePrefix = "review-report-"
	ReviewReportFileSuffix = ".json"
	ReviewVerdictsFile     = "review-verdicts.json"
	// DefaultVerdictsDir is the durable data dir, matching the dispatch state.
	DefaultVerdictsDir = DefaultDispatchStateDir
)

// DefaultReportDir is where the verdict relay drops each perspective's
// review-report-*.json and where Collect reads them back. It lives under the
// durable data dir for the same reason the artifact does: the reports used to
// sit in outputschema.AgentReportDir (/var/run/hive-metrics), on the
// container's ephemeral layer, and were merged into the artifact only on the
// next eval cycle. A pod replacement inside that window lost the verdict, the
// head looked unreviewed, and the reviewer posted the same review on the same
// SHA a second time. Observed on a bluefin spoke with the fleet updater rolling
// pods several times a day.
//
// A var, not a const, only so tests can keep accepted verdicts off the host's
// real data dir — the ReviewDispatchStatePath pattern.
var DefaultReportDir = DefaultDispatchStateDir + "/review-reports"

// ReportDir resolves the directory review reports are written to and read
// from: the caller's explicit choice, else DefaultReportDir.
func ReportDir(dir string) string {
	if dir == "" {
		return DefaultReportDir
	}
	return dir
}

// ReviewVerdictsPath is the other half of the reviewer's memory: the recorded
// verdicts that make PlanDispatch treat a (PR, head SHA) as already judged. If
// it is missing, AggregateFor reports "never reviewed" and the PR is dispatched
// again from scratch — the same PR, the same perspectives, another round of
// comments.
//
// It therefore lives on the durable data dir for the same reason the dispatch
// state does. Under AgentReportDir (/var/run/hive-metrics) it sat on the
// container's ephemeral writable layer, so every restart erased the record of
// what had already been judged. Observed on a bluefin spoke: nine restarts in
// one day, and one PR accumulated six reviews in seventy-seven minutes while
// fourteen of the hive's sixteen repositories were never reached at all.
//
// A var (not const) so tests can point it at a temp dir — through
// SetVerdictsPathForTest, never a bare assignment (see reviewPathMu).
var ReviewVerdictsPath = filepath.Join(DefaultVerdictsDir, ReviewVerdictsFile)

// LegacyReviewVerdictsPath is the pre-migration location. LoadArtifact falls
// back to it once so an upgrading hive keeps the verdicts it already recorded
// instead of re-reviewing everything it had already judged.
var LegacyReviewVerdictsPath = filepath.Join(outputschema.AgentReportDir, ReviewVerdictsFile)

// reviewPathMu guards the four path vars of this package — ReviewVerdictsPath
// and LegacyReviewVerdictsPath here, ReviewDispatchStatePath and
// LegacyReviewDispatchStatePath in dispatch.go. They are vars only so tests
// can redirect them at a temp dir, but they are also read by background
// goroutines that outlive their own test: the dashboard's status sweeps
// (spawned by UpdateStatusIfFresh) keep reading them through
// LoadArtifact/LoadDispatchState after the test that started them has
// returned, so a later test's bare redirect is a data race under the shuffled
// -race suite (run 51717570375, hivecommons/hive#26892). Every read therefore
// goes through the VerdictsPath/... getters and every test redirect through
// the Set...PathForTest setters, both under this mutex — the same shape as
// the dashboard's audit log path seam (hivecommons/hive#25889).
var reviewPathMu sync.RWMutex

// VerdictsPath returns the current verdicts artifact path.
func VerdictsPath() string {
	reviewPathMu.RLock()
	defer reviewPathMu.RUnlock()
	return ReviewVerdictsPath
}

// LegacyVerdictsPath returns the current legacy verdicts artifact path.
func LegacyVerdictsPath() string {
	reviewPathMu.RLock()
	defer reviewPathMu.RUnlock()
	return LegacyReviewVerdictsPath
}

// DispatchStatePath returns the current review dispatch state path.
func DispatchStatePath() string {
	reviewPathMu.RLock()
	defer reviewPathMu.RUnlock()
	return ReviewDispatchStatePath
}

// LegacyDispatchStatePath returns the current legacy dispatch state path.
func LegacyDispatchStatePath() string {
	reviewPathMu.RLock()
	defer reviewPathMu.RUnlock()
	return LegacyReviewDispatchStatePath
}

// SetVerdictsPathForTest points the verdicts artifact path at path and
// returns a func that restores the previous path.
func SetVerdictsPathForTest(path string) func() {
	reviewPathMu.Lock()
	prev := ReviewVerdictsPath
	ReviewVerdictsPath = path
	reviewPathMu.Unlock()
	return func() {
		reviewPathMu.Lock()
		ReviewVerdictsPath = prev
		reviewPathMu.Unlock()
	}
}

// SetLegacyVerdictsPathForTest points the legacy verdicts artifact path at
// path and returns a func that restores the previous path.
func SetLegacyVerdictsPathForTest(path string) func() {
	reviewPathMu.Lock()
	prev := LegacyReviewVerdictsPath
	LegacyReviewVerdictsPath = path
	reviewPathMu.Unlock()
	return func() {
		reviewPathMu.Lock()
		LegacyReviewVerdictsPath = prev
		reviewPathMu.Unlock()
	}
}

// SetDispatchStatePathForTest points the review dispatch state path at path
// and returns a func that restores the previous path.
func SetDispatchStatePathForTest(path string) func() {
	reviewPathMu.Lock()
	prev := ReviewDispatchStatePath
	ReviewDispatchStatePath = path
	reviewPathMu.Unlock()
	return func() {
		reviewPathMu.Lock()
		ReviewDispatchStatePath = prev
		reviewPathMu.Unlock()
	}
}

// SetLegacyDispatchStatePathForTest points the legacy review dispatch state
// path at path and returns a func that restores the previous path.
func SetLegacyDispatchStatePathForTest(path string) func() {
	reviewPathMu.Lock()
	prev := LegacyReviewDispatchStatePath
	LegacyReviewDispatchStatePath = path
	reviewPathMu.Unlock()
	return func() {
		reviewPathMu.Lock()
		LegacyReviewDispatchStatePath = prev
		reviewPathMu.Unlock()
	}
}

type PerspectiveReport struct {
	outputschema.AgentReport
	Perspective  Perspective `json:"perspective"`
	Verdict      Verdict     `json:"verdict"`
	Repo         string      `json:"repo"`
	Number       int         `json:"number"`
	HeadSHA      string      `json:"head_sha,omitempty"`
	BodyDigest   string      `json:"body_digest,omitempty"`
	HiveAuthored bool        `json:"hive_authored,omitempty"`
	// HiveSuperseding marks the hive App's own superseding copy of another
	// PR ("Supersedes #N" in its body), stamped by the verdict relay from
	// the PR, never from the reviewer's JSON. Its requires_human findings
	// — security-sensitive included — route to the fixer instead of
	// parking for an operator (hiveSupersedingFixRoute).
	HiveSuperseding bool   `json:"hive_superseding,omitempty"`
	AuthorModel     string `json:"author_model,omitempty"`
	ReviewModel     string `json:"review_model,omitempty"`
	// HarnessName, HarnessVersion, HiveVersion record the reviewer CLI
	// harness, its version, and the hive build version that produced this
	// report (#24046).
	HarnessName    string `json:"harness_name,omitempty"`
	HarnessVersion string `json:"harness_version,omitempty"`
	HiveVersion    string `json:"hive_version,omitempty"`
	// Head is the review head (agents.<name>.review_heads key, e.g.
	// code-reviewer-sol) this report came from, set by the relay from the
	// dispatch record. Empty for ordinary single-reviewer perspectives.
	Head string `json:"head,omitempty"`
	// Decided marks the decision step's reconciled report for this perspective
	// (hivecommons/hive#13542), set by the relay from the dispatch record,
	// never from the reviewer's JSON. When a PR has review heads, only decided
	// reports drive routing; the heads' raw reports are evidence.
	Decided bool `json:"decided,omitempty"`
	// ReporterAgent is the actual sender, overwritten by the relay. A sibling
	// may answer a perspective without completing the assigned worker's kick.
	ReporterAgent string `json:"reporter_agent,omitempty"`
	// Dispositions is the decision step's call on each finding the heads
	// raised for this perspective: confirmed, not_reproducible or
	// out_of_scope, with a reason.
	Dispositions []FindingDisposition `json:"dispositions,omitempty"`
	// BacklogRechecks is the reviewer's call on each backlog item blocked
	// on this PR (PullRequest.BlockedBacklog): fixed or still present at
	// this head (hivecommons/hive#23071).
	BacklogRechecks  []BacklogRecheck `json:"backlog_rechecks,omitempty"`
	RequestedChanges RequestedChanges `json:"requested_changes,omitempty"`
	// Confidence is the optional binned self-report; it never feeds the gate.
	Confidence    *float64 `json:"confidence,omitempty"`
	ConfidenceRaw *float64 `json:"confidence_raw,omitempty"`
	// DecisionRequested means the review found no code defect it can route
	// to the author, but explicitly deferred a maintainer/product decision.
	DecisionRequested bool   `json:"decision_requested,omitempty"`
	DecisionQuestion  string `json:"decision_question,omitempty"`
	// RedundantOf is the PR the review found already carries this change
	// (`<!-- hive-redundant-of: #N -->`), set by the relay from the review
	// body. A decision question that names one is never self-resolved to
	// approve: the answer is a close, which the superseded closer performs
	// for the hive's own PRs (hivecommons/hive#15499).
	RedundantOf int `json:"redundant_of,omitempty"`
	// DecisionRiskHigh is the reviewer's explicit escape hatch: the review
	// body carried `<!-- hive-decision-risk: high -->`, so the question parks
	// the PR for a person even when its wording matches no risk class.
	DecisionRiskHigh bool `json:"decision_risk_high,omitempty"`
	// NotApplicable marks a report whose perspective had nothing to judge on
	// this PR -- today only plan_match on a PR with no Hive-Run / Hive-Plan
	// trailer. It is neither an approval nor a withheld one: the aggregate
	// treats it as approve for unanimity and the confidence score drops it
	// from the expected count, so it neither helps nor hurts.
	NotApplicable bool `json:"not_applicable,omitempty"`
	// ConcreteRemediation is set by the relay when the posted review body names
	// an agent-actionable fix. It lets self-authored decision policy route
	// mislabeled requires_human engineering findings back to the fixer lane
	// without storing the whole PR review body in the durable verdict file.
	ConcreteRemediation bool `json:"concrete_remediation,omitempty"`
	// PermissionsTighteningOnly is set by the relay when
	// WorkflowPermissionsTighteningOnly proved the PR's diff only removes or
	// narrows workflow `permissions:` scopes. It suppresses the direction-blind
	// permissions-credentials and sensitive-paths risk classes (and the
	// "permission"/"privilege" escalation terms) for this report; every other
	// risk class still parks the PR (hivecommons/hive#13068).
	PermissionsTighteningOnly bool `json:"permissions_tightening_only,omitempty"`
	// DeltaPreviousHead is the head SHA this report was judged as a delta
	// against (review.delta_rereview), stamped by the collector from the
	// dispatch record (ModelStamps), never from the reviewer's JSON. Empty
	// for a full review.
	DeltaPreviousHead string `json:"delta_previous_head,omitempty"`
	// DispatchedAt is when the planner asked for the review this report
	// answers, set by the relay from the dispatch record, never from the
	// reviewer's JSON. Zero for an advisory (queue-mode) review and for a
	// binding the relay does not treat as that dispatch's own answer (a
	// sibling reviewer's, or one recorded before the kick was delivered).
	// KeepsPriorReport reads it: only a review asked for after a stricter
	// verdict arrived may replace it on the same head.
	DispatchedAt time.Time `json:"dispatched_at,omitzero"`
	// ReceivedAt is when the relay recorded this report, stamped by the relay
	// as it writes the file, never taken from the reviewer's JSON. It, not
	// the file's modification time, orders a stored verdict against a later
	// dispatch (ReportArrival): copying, rsyncing or restoring the report
	// dir rewrites modification times. Zero on files written before it
	// existed, which fall back to the modification time.
	ReceivedAt time.Time `json:"received_at,omitzero"`
}

type AggregateOptions struct {
	// SendBackNonSecurityPersonVerdict applies the one rule for asking a
	// person (hivecommons/hive#27691, decisions.one_rule): a "requires a
	// person" verdict that no security perspective and no security finding
	// stands behind is routed as changes requested, with the perspective's
	// reason, instead of parking the head on a person
	// (sendBackNonSecurityPersonVerdict).
	SendBackNonSecurityPersonVerdict bool
	HumanThreshold                   outputschema.Severity
	FixAttempts                      int
	MaxFixAttempts                   int
	// FixAttemptsFor is the fix attempts spent on one PR, asked per
	// aggregate with the head its reports judge (FixAttemptsFromState reads
	// the dispatcher's own count). AggregateReports uses the larger of it
	// and FixAttempts, so a scalar set for every PR still applies. Nil
	// leaves FixAttempts alone. Without it the fix cycle cap never fired in
	// production: the refresh set no FixAttempts, so a PR the dispatcher
	// had stopped fixing kept its changes_requested verdict and no person's
	// release could act on it.
	FixAttemptsFor func(repo string, number int, headSHA string) int
	// SelfAuthoredDecisionPolicy is "resolve" (default) or "escalate".
	// Resolve lets Hive-authored PRs keep moving when the only human hold is
	// a decision question that matches no DecisionRiskClass and carries no
	// `hive-decision-risk: high` marker.
	SelfAuthoredDecisionPolicy string
	// HiveSupersedingAutoMergeOff is `auto_merge.hive_superseding.auto_merge:
	// false`: the hive's superseding copy of another PR is then judged like
	// any other hive-authored PR, so a risk / security-sensitive
	// requires_human parks it for a person. Off (the zero value) is the
	// owner's rule: such findings go to the fixer and the PR auto-merges
	// once CI and review are clean.
	HiveSupersedingAutoMergeOff bool
	// SensitivePaths are the operator's extra `security.sensitive_paths`
	// globs; a contributor-PR finding on one of them (or on a
	// sentinel.DefaultSensitivePaths path) is a security finding that may
	// park the PR for a person during CI/Review (IsSecuritySensitiveFinding).
	SensitivePaths []string
	// MaxPerspectivesPerPR mirrors DispatchOptions.MaxPerspectivesPerPR. A
	// perspective the dispatcher never hands out cannot approve, so unanimity
	// must be judged against what the PR was eligible to receive. Zero means
	// "no cap": every perspective in the hive's set is required.
	MaxPerspectivesPerPR int
	// CombinedPerspectives mirrors DispatchOptions.CombinedPerspectives. A
	// combined kick asks every outstanding perspective whatever
	// MaxPerspectivesPerPR says, so every configured perspective is owed by
	// name (reviewCoverage).
	CombinedPerspectives bool
	// Asked are the perspectives the planner asked for on each PR head
	// (AskedFromState). Under split dispatch with a per-PR cap, each one is
	// owed by name until it reports, so another perspective's report does
	// not stand in for it. Nil falls back to the cap's count alone.
	Asked []AskedPerspective
	// Perspectives is the set this hive reviews with. The zero value means the
	// built-in default set, so unanimity is judged against the perspectives
	// actually configured rather than a hardcoded five -- a hive that reviews
	// with three could otherwise never reach unanimity at all.
	Perspectives PerspectiveSet
	// PerspectivesFor resolves the perspective set for one repository (e.g.
	// from its bound workflow). Nil uses Perspectives for every repository.
	PerspectivesFor func(repo string) PerspectiveSet
	// ModelStamps fills author_model / review_model on reports that omitted
	// them, from what the planner recorded when it dispatched the review
	// (ModelStampsFromState). Nil leaves reports as written.
	ModelStamps ModelStamps
	// ExpectedHeads are the review head keys every perspective must hear from
	// (hivecommons/hive#13542). When a head's reports carry Head, an all-approve
	// aggregate stays incomplete until each expected head has reported each
	// perspective. Reports without Head are judged as before.
	ExpectedHeads []string
	// MissingHeads names, per PR head (reviewKey without a body digest), the
	// "<perspective>/<head>" pairs whose head ran out of retries
	// (review.head_max_retries) while another head answered the perspective
	// (MissingHeadsFromState). They count as settled: the decision proceeds
	// without them and says so.
	MissingHeads map[string][]string
	// BlockAt is review.severity.block_at (P1–P3, or empty). Under P3 a low
	// or info finding blocks, so a change request made only of them keeps
	// its verdict (NonBlockingChangeRequest).
	BlockAt string
}

type Aggregate struct {
	Repo                 string `json:"repo"`
	Number               int    `json:"number"`
	HeadSHA              string `json:"head_sha,omitempty"`
	BodyDigest           string `json:"body_digest,omitempty"`
	AuthorModel          string `json:"author_model,omitempty"`
	ReviewModel          string `json:"review_model,omitempty"`
	HarnessName          string `json:"harness_name,omitempty"`
	HarnessVersion       string `json:"harness_version,omitempty"`
	HiveVersion          string `json:"hive_version,omitempty"`
	ReviewDelayedByPause bool   `json:"review_delayed_by_pause,omitempty"`
	HiveAuthored         bool   `json:"hive_authored,omitempty"`
	HiveAuthoredKnown    bool   `json:"hive_authored_known,omitempty"`
	// BlockAt is the review.severity.block_at line this aggregate was judged
	// under, so a reader of a newer verdict can apply the same rule.
	BlockAt string `json:"block_at,omitempty"`
	// HiveSuperseding is true when any report marked the PR as the hive's
	// superseding copy of another PR (PerspectiveReport.HiveSuperseding).
	HiveSuperseding bool    `json:"hive_superseding,omitempty"`
	Verdict         Verdict `json:"verdict"`
	MergeEligible   bool    `json:"merge_eligible"`
	FixCycle        bool    `json:"fix_cycle"`
	RequiresHuman   bool    `json:"requires_human"`
	// PersonQuestionWaits: a perspective wanted a person on this head, and
	// another asked for changes, which come first (changesFirst). Nobody is
	// asked while the changes are owed, but the pull request stays held from
	// a self-merge until a later review approves it (BlocksSelfMerge).
	PersonQuestionWaits bool   `json:"person_question_waits,omitempty"`
	CloseRecommended    bool   `json:"close_recommended"`
	DecisionRequested   bool   `json:"decision_requested,omitempty"`
	DecisionQuestion    string `json:"decision_question,omitempty"`
	// DecisionEscalated: the aggregate was recorded under
	// SelfAuthoredDecisionPolicy=escalate, the operator's standing rule that
	// every decision question is a person's. A change request another
	// perspective asked for on the same head does not go ahead of it
	// (changesFirst).
	DecisionEscalated bool `json:"decision_escalated,omitempty"`
	// DecisionFinding names what the review found that makes the decision
	// question a person's to answer — a duplicate, a finding at or above
	// the human threshold, a risk-class question (workflow, security, …)
	// or the reviewer's explicit high-risk marker. A question with no
	// finding behind it never parks a PR in CI/Review (owner rule, see
	// contributorDecisionBacking); the text is what the tracker and the
	// 085 comment print as "the review found".
	DecisionFinding string `json:"decision_finding,omitempty"`
	// DecisionRiskHigh: a report behind DecisionQuestion carried the
	// reviewer's explicit high-risk marker.
	DecisionRiskHigh bool `json:"decision_risk_high,omitempty"`
	// RedundantOf is the PR a reviewer named as already carrying this
	// change, carried from the first report that set one.
	RedundantOf    int      `json:"redundant_of,omitempty"`
	HumanSummaries []string `json:"human_summaries,omitempty"`
	// SecurityRoutedToPerson: the security perspective's own report
	// returned requires_human (not a decision question the relay stamped
	// across every perspective), so the head is routed to a person for a
	// security read no delegate or fixer can give. Read it through
	// SecurityRequiresPerson, which also needs the aggregate to still
	// require a human (hivecommons/hive#19229, #19226).
	SecurityRoutedToPerson bool                    `json:"security_routed_to_person,omitempty"`
	FixAttempts            int                     `json:"fix_attempts,omitempty"`
	MaxFixAttempts         int                     `json:"max_fix_attempts,omitempty"`
	Threshold              outputschema.Severity   `json:"human_threshold"`
	Reasons                []string                `json:"reasons,omitempty"`
	Findings               []PerspectiveFinding    `json:"findings,omitempty"`
	Perspectives           map[Perspective]Verdict `json:"perspectives"`
	// BlockSummaries are the summaries of the perspectives whose own
	// verdict is changes_requested or reject, one "<perspective>: <summary>"
	// each. A reviewer can block with no structured finding and explain
	// itself only there ("still present at the new head"); the contributor
	// nudge lists them when the verdict has no in-scope finding to list
	// (BlockSummaryAsks). They are not Reasons: nothing routes on them.
	BlockSummaries   []string         `json:"block_summaries,omitempty"`
	RequestedChanges RequestedChanges `json:"requested_changes,omitempty"`
	// Heads lists, per perspective, the review heads whose reports this
	// aggregate holds. Empty unless reports came from review_heads; with
	// several heads Perspectives holds the strictest of their verdicts.
	Heads map[Perspective][]string `json:"heads,omitempty"`
	// Review-heads decision state (hivecommons/hive#13542). Decided: the
	// verdict comes from the decision step's reconciled reports.
	// DecisionSkipped: every head approved every perspective with no
	// findings, so no decision session ran. AwaitingDecision: every head has
	// settled and the reconciliation is still owed (Verdict is incomplete).
	Decided          bool `json:"decided,omitempty"`
	DecisionSkipped  bool `json:"decision_skipped,omitempty"`
	AwaitingDecision bool `json:"awaiting_decision,omitempty"`
	// HeadReports are the heads' raw reports, kept as the decision step's
	// input and as the reference reviewer accuracy scores each head against.
	HeadReports []HeadReport `json:"head_reports,omitempty"`
	// Dispositions are the decision step's call on every head finding.
	Dispositions []FindingDisposition `json:"dispositions,omitempty"`
	// MissingHeads are "<perspective>/<head>" pairs that never answered after
	// review.head_max_retries; the decision was made without them.
	MissingHeads []string `json:"missing_heads,omitempty"`
	// Confidence is the derived 0–5 mergeability score (hivecommons/hive#8182),
	// computed from the same reports as the verdict so the two never disagree.
	Confidence Confidence `json:"confidence"`
	// RecordedAt is when this verdict was last merged into the durable
	// artifact. It exists so stale entries (PRs long since merged or closed)
	// can be pruned instead of accumulating forever.
	RecordedAt time.Time `json:"recorded_at,omitempty"`
	// FirstRecordedAt is when this verdict was first merged into the durable
	// artifact. Unlike RecordedAt it does not move when an unchanged verdict
	// is collected again, so a person's release of a verdict hold, judged
	// against it, survives artifact refreshes (hivecommons/hive#12957). Zero
	// on entries written before the field existed; FirstRecorded falls back
	// to RecordedAt.
	FirstRecordedAt time.Time `json:"first_recorded_at,omitzero"`
	// ReportReceipts retain server-side file arrival times. Recollection must
	// not make a report older than a dispatch appear to complete that dispatch.
	ReportReceipts []ReportReceipt `json:"report_receipts,omitempty"`
	// PermissionsTighteningOnly mirrors the reports' flag so Normalize judges
	// risk escalation with the same carve-out AggregateReports did.
	PermissionsTighteningOnly bool `json:"permissions_tightening_only,omitempty"`
	// Delta is set when this verdict came from a delta re-review against an
	// earlier head (review.delta_rereview): either a session that read only
	// the diff between the two heads, or (Trivial) the earlier verdict
	// re-stamped without a session. nil is a full review.
	Delta *DeltaReviewInfo `json:"delta,omitempty"`
	// Owed are the perspectives this head was owed by name when it was
	// aggregated (reviewCoverage.owed): every configured perspective, or
	// under split dispatch with a per-PR cap the ones the planner asked
	// for. It outlives the dispatch rows it was read from, so a later head
	// can tell whether this verdict holds a report from each of them
	// (planDelta). Collects keep the union of what was recorded.
	Owed []Perspective `json:"owed_perspectives,omitempty"`
	// ReviewError marks an incomplete head whose ReviewErrorPerspectives
	// failed for a hive-side reason (credential, token or quota) rather than
	// being judged (hivecommons/hive#21213). Those perspectives count as not
	// reviewed: the planner re-asks them after a backoff and the head is not
	// a decision for a person.
	ReviewError             bool          `json:"review_error,omitempty"`
	ReviewErrorPerspectives []Perspective `json:"review_error_perspectives,omitempty"`
}

// FirstRecorded is when the verdict was first recorded: FirstRecordedAt, or
// RecordedAt for an entry written before FirstRecordedAt existed.
func (a Aggregate) FirstRecorded() time.Time {
	if !a.FirstRecordedAt.IsZero() {
		return a.FirstRecordedAt
	}
	return a.RecordedAt
}

// sameRecordedVerdict reports whether fresh is the verdict prev already
// recorded for the same key, re-collected from the same reports rather than
// produced by a new review that reached a different outcome.
func sameRecordedVerdict(prev, fresh Aggregate) bool {
	return prev.Verdict == fresh.Verdict &&
		prev.RequiresHuman == fresh.RequiresHuman &&
		prev.MergeEligible == fresh.MergeEligible &&
		slices.Equal(prev.Reasons, fresh.Reasons)
}

type PerspectiveFinding struct {
	Perspective Perspective          `json:"perspective"`
	Finding     outputschema.Finding `json:"finding"`
}

type ReportReceipt struct {
	Perspective Perspective `json:"perspective"`
	Agent       string      `json:"agent,omitempty"`
	Head        string      `json:"head,omitempty"`
	Decided     bool        `json:"decided,omitempty"`
	ReceivedAt  time.Time   `json:"received_at"`
	// DispatchedAt is the report's own DispatchedAt: when the planner asked
	// for the review it answers. Zero when the report has none (an advisory
	// review, or a binding that is not that dispatch's own answer).
	DispatchedAt time.Time `json:"dispatched_at,omitzero"`
}

type CollectionStats struct {
	FilesRead    int
	NewReports   int
	MaxReportLag time.Duration
	// UnreadableSkipped counts report files set aside because they only
	// say the hive's own plumbing (a rate limit, or a gh the agent could
	// not use) kept the reviewer from reading the PR
	// (UnreadableReviewReason). They are not verdicts.
	UnreadableSkipped int
	// unreadable are those reports, kept so the merge can withdraw a stored
	// verdict that rested on them alone.
	unreadable []unreadableReport
}

// unreadableReport is a report file the collect set aside as no verdict.
type unreadableReport struct {
	Repo        string
	Number      int
	HeadSHA     string
	Perspective Perspective
	// HumanSummary is how an aggregate built from the report quotes it
	// (humanSummaryReason); Finding is the security hold it would claim
	// (IsSecuritySensitiveFinding), if any.
	HumanSummary string
	Finding      string
}

type Artifact struct {
	GeneratedAt time.Time       `json:"generated_at"`
	Items       []Aggregate     `json:"items"`
	Collection  CollectionStats `json:"-"`
}

// ValidateReport validates a verdict against the built-in perspective set. Use
// ValidateReportFor on a hive that defines its own perspectives.
func ValidateReport(raw []byte) (*PerspectiveReport, error) {
	return ValidateReportFor(raw, PerspectiveSet{})
}

// ValidateReportFor validates a verdict against the perspectives THIS hive
// reviews with. A verdict naming anything else is refused: nothing dispatched
// it, nothing is waiting on it, and accepting it would let a reviewer
// manufacture a judgment for a perspective no one asked for.
func ValidateReportFor(raw []byte, set PerspectiveSet) (*PerspectiveReport, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, fmt.Errorf("review report must be a non-empty JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	// Unknown fields are ignored rather than rejected. The report is written by a
	// model that routinely adds descriptive keys ("detail", "message") alongside
	// the schema; refusing the whole object over one extra key discards a review
	// that is otherwise complete and correct. Every field the hive routes on is
	// validated explicitly below, so an unrecognised key cannot change a verdict.
	var report PerspectiveReport
	if err := dec.Decode(&report); err != nil {
		return nil, fmt.Errorf("decode review report: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, fmt.Errorf("review report must contain exactly one JSON object")
	}
	clampBookkeepingTitles(&report.AgentReport)
	clampReviewerProse(&report.AgentReport)
	if _, err := outputschema.Validate(agentReportJSON(report.AgentReport)); err != nil {
		return nil, err
	}
	if report.Kind != outputschema.KindReview {
		return nil, fmt.Errorf("kind must be %q", outputschema.KindReview)
	}
	if !set.Known(report.Perspective) {
		return nil, fmt.Errorf("perspective must be one of %s", set.Names())
	}
	if !validVerdict(report.Verdict) {
		return nil, fmt.Errorf("verdict must be one of approve, changes_requested, requires_human, reject")
	}
	if strings.TrimSpace(report.Repo) == "" {
		return nil, fmt.Errorf("repo is required")
	}
	if !strings.Contains(strings.TrimSpace(report.Repo), "/") {
		return nil, fmt.Errorf("repo must be fully qualified as owner/name")
	}
	if report.Number <= 0 {
		return nil, fmt.Errorf("number must be greater than zero")
	}
	if err := validateDispositions(report.Dispositions); err != nil {
		return nil, err
	}
	normalizeReportedConfidence(&report)
	return &report, nil
}

func (o AggregateOptions) perspectivesForRepo(repo string) PerspectiveSet {
	if o.PerspectivesFor != nil {
		return o.PerspectivesFor(repo)
	}
	return o.Perspectives
}

func AggregateReports(reports []PerspectiveReport, opts AggregateOptions) Aggregate {
	if len(reports) > 0 {
		opts.Perspectives = opts.perspectivesForRepo(reports[0].Repo)
	}
	if judged, failed := splitHiveSideFailures(reports); len(failed) > 0 {
		return reviewErrorAggregate(judged, failed, opts, aggregateJudgedReports)
	}
	return aggregateJudgedReports(reports, opts)
}

func aggregateJudgedReports(reports []PerspectiveReport, opts AggregateOptions) Aggregate {
	opts = opts.withPRFixAttempts(reports)
	var agg Aggregate
	if usesReviewHeads(reports) {
		agg = aggregateWithHeads(reports, opts)
	} else {
		agg = aggregatePlainReports(reports, opts)
	}
	if len(reports) > 0 {
		agg.Owed = opts.coverageOf(agg).owed()
		agg.collectRequestedChanges(reports)
	}
	return changesFirst(agg)
}

// withPRFixAttempts folds FixAttemptsFor for the PR head reports judge into
// FixAttempts; the larger count wins. Every report in one aggregate is for
// the same PR head (the collector groups them by it).
func (o AggregateOptions) withPRFixAttempts(reports []PerspectiveReport) AggregateOptions {
	if o.FixAttemptsFor == nil || len(reports) == 0 {
		return o
	}
	r := reports[0]
	if n := o.FixAttemptsFor(r.Repo, r.Number, r.HeadSHA); n > o.FixAttempts {
		o.FixAttempts = n
	}
	return o
}

// aggregatePlainReports is the aggregate of reports that need no
// reconciliation: one judgement per perspective.
func aggregatePlainReports(reports []PerspectiveReport, opts AggregateOptions) Aggregate {
	agg := sendBackNonSecurityPersonVerdict(aggregateReports(reports, opts), reports, opts)
	if agg.PermissionsTighteningOnly && agg.Verdict != VerdictRequiresHuman {
		// The suppression removed a human hold; say so where the verdict is
		// read (review-verdicts.json, stage comments) so it is auditable.
		agg.Reasons = append(agg.Reasons, PermissionsTighteningReason)
	}
	return agg
}

func aggregateReports(reports []PerspectiveReport, opts AggregateOptions) Aggregate {
	threshold := opts.HumanThreshold
	sensitivePaths := SecuritySensitivePaths(opts.SensitivePaths)
	if threshold == "" {
		threshold = DefaultHumanThreshold
	}
	maxFix := opts.MaxFixAttempts
	if maxFix <= 0 {
		maxFix = DefaultFixCycleCap
	}
	effectiveReports := ScopeEffectiveReportsAt(reports, opts.BlockAt)
	agg := Aggregate{
		Threshold:      threshold,
		FixAttempts:    opts.FixAttempts,
		MaxFixAttempts: maxFix,
		Perspectives:   map[Perspective]Verdict{},
	}
	agg.Confidence = ScoreConfidence(effectiveReports, opts.Perspectives.Len())
	if len(reports) == 0 {
		agg.Verdict = VerdictRequiresHuman
		agg.RequiresHuman = true
		agg.Reasons = []string{"no review reports were collected"}
		return agg
	}
	agg.BlockAt = opts.BlockAt
	agg.HiveAuthoredKnown = true
	agg.HiveAuthored = reportsHiveAuthored(reports)
	agg.HiveSuperseding = reportsHiveSuperseding(reports)
	agg.PermissionsTighteningOnly = reportsPermissionsTighteningOnly(reports)
	seenVerdicts := map[Verdict]bool{}
	var decisionRequested bool
	var decisionQuestion string
	var decisionQuestions []string
	var hasReject, hasChanges, unresolvedRequiresHuman, riskEscalation bool
	var selfAuthoredHumanWithConcreteRemediation, selfAuthoredHumanWithoutRemediation bool
	var signOffAsk, requiresHumanBeyondSignOff bool
	for i, r := range reports {
		effective := effectiveReports[i]
		if agg.Repo == "" {
			agg.Repo, agg.Number, agg.HeadSHA = r.Repo, r.Number, r.HeadSHA
			agg.BodyDigest = strings.TrimSpace(r.BodyDigest)
			agg.AuthorModel, agg.ReviewModel = r.AuthorModel, r.ReviewModel
		}
		if agg.BodyDigest == "" {
			agg.BodyDigest = strings.TrimSpace(r.BodyDigest)
		}
		if agg.AuthorModel == "" {
			agg.AuthorModel = r.AuthorModel
		}
		if agg.ReviewModel == "" {
			agg.ReviewModel = r.ReviewModel
		}
		if agg.HarnessName == "" {
			agg.HarnessName = strings.TrimSpace(r.HarnessName)
		}
		if agg.HarnessVersion == "" {
			agg.HarnessVersion = strings.TrimSpace(r.HarnessVersion)
		}
		if agg.HiveVersion == "" {
			agg.HiveVersion = strings.TrimSpace(r.HiveVersion)
		}
		if agg.Delta == nil && strings.TrimSpace(r.DeltaPreviousHead) != "" {
			agg.Delta = &DeltaReviewInfo{PreviousHead: strings.TrimSpace(r.DeltaPreviousHead)}
		}
		recordAggregateHead(&agg, r)
		if r.NotApplicable {
			// Nothing to judge is not a judgement withheld. Findings on a
			// not-applicable report are ignored: there was no plan to find
			// anything against.
			setStrictestPerspectiveVerdict(agg.Perspectives, r.Perspective, VerdictApprove)
			seenVerdicts[VerdictApprove] = true
			continue
		}
		setStrictestPerspectiveVerdict(agg.Perspectives, r.Perspective, effective.Verdict)
		seenVerdicts[effective.Verdict] = true
		switch effective.Verdict {
		case VerdictReject:
			hasReject = true
		case VerdictChangesRequested:
			hasChanges = true
		case VerdictRequiresHuman:
			if reportAsksForSignOff(r) {
				signOffAsk = true
			} else {
				requiresHumanBeyondSignOff = true
			}
			if selfAuthoredRequiresHumanReportIsResolvable(r, opts) {
				if reportHasConcreteRemediation(r) {
					selfAuthoredHumanWithConcreteRemediation = true
				} else {
					selfAuthoredHumanWithoutRemediation = true
				}
			} else {
				unresolvedRequiresHuman = true
			}
		}
		if reportRequiresRiskEscalation(r, opts) {
			riskEscalation = true
		}
		if r.RedundantOf > 0 && agg.RedundantOf == 0 {
			agg.RedundantOf = r.RedundantOf
		}
		if r.DecisionRequested {
			decisionRequested = true
			if decisionQuestion == "" {
				decisionQuestion = strings.TrimSpace(r.DecisionQuestion)
				agg.DecisionRiskHigh = r.DecisionRiskHigh
			}
			decisionQuestions = append(decisionQuestions, strings.TrimSpace(r.DecisionQuestion))
			agg.Reasons = append(agg.Reasons, decisionReason(r.DecisionQuestion))
		}
		if effective.Verdict == VerdictRequiresHuman && r.Perspective == PerspectiveSecurity && !r.DecisionRequested {
			agg.SecurityRoutedToPerson = true
		}
		if effective.Verdict == VerdictRequiresHuman {
			if summary := humanSummaryReason(r); summary != "" {
				agg.HumanSummaries = append(agg.HumanSummaries, summary)
				agg.Reasons = append(agg.Reasons, summary)
			}
		}
		if effective.Verdict == VerdictChangesRequested || effective.Verdict == VerdictReject {
			if summary := blockSummaryReason(r); summary != "" {
				agg.BlockSummaries = append(agg.BlockSummaries, summary)
			}
		}
		for _, f := range r.Findings {
			agg.Findings = append(agg.Findings, PerspectiveFinding{Perspective: r.Perspective, Finding: f})
			if blockingFinding(r.HiveAuthored, r.Perspective, f) && severityAtLeast(f.Severity, threshold) {
				agg.Reasons = append(agg.Reasons, fmt.Sprintf("%s finding %q is %s (threshold %s)", r.Perspective, f.Title, f.Severity, threshold))
			}
		}
	}
	sortReasons(agg.Reasons)
	sort.Strings(agg.HumanSummaries)
	sort.Strings(agg.BlockSummaries)
	agg.BlockSummaries = slices.Compact(agg.BlockSummaries)

	signOffOnly := signOffAsk && !requiresHumanBeyondSignOff && !hasReject && !hasChanges
	if hiveSupersedingFixRoute(agg, opts, hasReject, decisionRequested, riskEscalation, unresolvedRequiresHuman, signOffOnly) {
		// Owner rule: a PR the hive created to supersede another PR auto-
		// merges with no operator decision. A reviewer's requires_human —
		// a risk-class question, a security-sensitive finding — is a
		// finding the fixer addresses and the swarm re-reviews, exactly
		// like a changes_requested; only an exhausted fix cycle hands the
		// head to a person (the stage engine's hard-stops cover the
		// sentinel, holds, red CI and conflicts).
		if finding, backed := securityFindingAcross(effectiveReports, sensitivePaths); backed {
			agg.DecisionFinding = finding
		}
		if opts.FixAttempts >= maxFix {
			agg.Verdict = VerdictRequiresHuman
			agg.RequiresHuman = true
			agg.DecisionRequested = decisionRequested
			agg.DecisionQuestion = decisionQuestion
			agg.Reasons = []string{fmt.Sprintf("fix cycle cap reached (%d/%d)", opts.FixAttempts, maxFix)}
			return agg
		}
		agg.Verdict = VerdictChangesRequested
		agg.FixCycle = true
		markRequiresHumanPerspectivesAsChangesRequested(&agg)
		agg.RequiresHuman = false
		agg.DecisionRequested = false
		agg.DecisionQuestion = ""
		agg.Reasons = append(append([]string{}, agg.Reasons...), HiveSupersedingFixRouteReason)
		sortReasons(agg.Reasons)
		return agg
	}

	if decisionRequested {
		if finding, backed := securityFindingAcross(effectiveReports, sensitivePaths); !backed && contributorHandsFree(agg, opts) {
			// Owner rule (hivecommons/hive#15640): no human decision while
			// a contributor's PR is in CI/Review unless the review found
			// something fishy or insecure. A question with no security
			// finding behind it is advisory: the PR keeps moving and the
			// person has the last word at the merge gate (090), where the
			// untrusted-author merge is theirs. Twelve of hive's own PRs
			// sat 3–21h on such questions.
			if hasReject {
				// The rule makes the question advisory, not a sibling
				// perspective's reject: the head gets what the reject
				// alone would give it (the reject check below). The
				// question stays in Reasons.
				agg.Verdict = VerdictReject
				agg.CloseRecommended = true
				return agg
			}
			return contributorHandsFreeAggregate(agg, opts, hasChanges || reportsHaveInScopeFinding(reports), maxFix, decisionQuestions)
		} else if backed {
			agg.DecisionFinding = finding
		}
		if resolveSelfAuthoredDecisionQuestions(reports, opts, decisionQuestions, hasReject || riskEscalation || unresolvedRequiresHuman) {
			if hasChanges || selfAuthoredHumanWithConcreteRemediation {
				if opts.FixAttempts >= maxFix {
					agg.Verdict = VerdictRequiresHuman
					agg.RequiresHuman = true
					agg.Reasons = []string{fmt.Sprintf("fix cycle cap reached (%d/%d)", opts.FixAttempts, maxFix)}
					return agg
				}
				agg.Verdict = VerdictChangesRequested
				agg.FixCycle = true
				markRequiresHumanPerspectivesAsChangesRequested(&agg)
				agg.RequiresHuman = false
				agg.DecisionRequested = false
				agg.DecisionQuestion = ""
				agg.Reasons = append(append([]string{}, agg.Reasons...), selfAuthoredDecisionAdvisory(decisionQuestions))
				sortReasons(agg.Reasons)
				return agg
			}
			if !hasRequiredCoverage(agg, opts) {
				return incompleteForMissingCoverage(agg, opts)
			}
			agg.Verdict = VerdictApprove
			agg.MergeEligible = true
			agg.RequiresHuman = false
			agg.DecisionRequested = false
			agg.DecisionQuestion = ""
			agg.Reasons = []string{selfAuthoredDecisionAdvisory(decisionQuestions)}
			return agg
		}
		agg.Verdict = VerdictRequiresHuman
		agg.RequiresHuman = true
		agg.DecisionRequested = true
		agg.DecisionQuestion = decisionQuestion
		// The operator's escalate rule keeps the question a person's ahead
		// of any change request a sibling perspective asked for, so the
		// mark survives into the artifact and Normalize reads it too
		// (changesFirst, hivecommons/hive#28794).
		agg.DecisionEscalated = strings.EqualFold(strings.TrimSpace(opts.SelfAuthoredDecisionPolicy), "escalate")
		return agg
	}
	if seenVerdicts[VerdictReject] {
		agg.Verdict = VerdictReject
		agg.CloseRecommended = true
		return agg
	}

	if seenVerdicts[VerdictChangesRequested] {
		if opts.FixAttempts >= maxFix {
			agg.Verdict = VerdictRequiresHuman
			agg.RequiresHuman = true
			agg.Reasons = []string{fmt.Sprintf("fix cycle cap reached (%d/%d)", opts.FixAttempts, maxFix)}
			return agg
		}
		if seenVerdicts[VerdictRequiresHuman] && contributorHandsFree(agg, opts) {
			// A security finding is the contributor rule's one early exit
			// to a person (hivecommons/hive#15640). It is recorded here,
			// and changesFirst then sends the head back for the change the
			// sibling perspective wants: the finding keeps the self-merge
			// hold and is asked about once a new head has passed review
			// (hivecommons/hive#28794).
			if finding, backed := securityFindingAcross(effectiveReports, sensitivePaths); backed {
				agg.DecisionFinding = finding
				agg.Verdict = VerdictRequiresHuman
				agg.RequiresHuman = true
				return agg
			}
		}
		agg.Verdict = VerdictChangesRequested
		agg.FixCycle = true
		markRequiresHumanPerspectivesAsChangesRequested(&agg)
		agg.RequiresHuman = false
		return agg
	}
	if len(agg.Reasons) > 0 || seenVerdicts[VerdictRequiresHuman] {
		if seenVerdicts[VerdictRequiresHuman] && contributorHandsFree(agg, opts) {
			// Same rule for a bare requires_human on a contributor's PR
			// (hivecommons/hive#15640): only a security finding parks it.
			if finding, backed := securityFindingAcross(effectiveReports, sensitivePaths); backed {
				agg.DecisionFinding = finding
			} else {
				return contributorHandsFreeAggregate(agg, opts, hasChanges || reportsHaveInScopeFinding(reports), maxFix, agg.HumanSummaries)
			}
		}
		if !riskEscalation && selfAuthoredHumanWithConcreteRemediation {
			if opts.FixAttempts >= maxFix {
				agg.Verdict = VerdictRequiresHuman
				agg.RequiresHuman = true
				agg.Reasons = []string{fmt.Sprintf("fix cycle cap reached (%d/%d)", opts.FixAttempts, maxFix)}
				return agg
			}
			agg.Verdict = VerdictChangesRequested
			agg.FixCycle = true
			markRequiresHumanPerspectivesAsChangesRequested(&agg)
			agg.RequiresHuman = false
			return agg
		}
		if !riskEscalation && !hasChanges && selfAuthoredHumanWithoutRemediation && !selfAuthoredHumanWithConcreteRemediation && selfAuthoredResolvableRequiresHumanOnly(reports, opts) {
			if !hasRequiredCoverage(agg, opts) {
				return incompleteForMissingCoverage(agg, opts)
			}
			agg.Verdict = VerdictApprove
			agg.MergeEligible = true
			agg.RequiresHuman = false
			agg.Reasons = []string{"self-authored non-risk requires_human recorded as advisory"}
			return agg
		}
		if agg.DecisionFinding == "" {
			// The 085 comment prints it after "the review found:", and
			// Normalize reads it as the reason the hold stays a person's.
			if finding, ok := selfAuthoredSensitivePathAskAcross(reports, opts); ok {
				agg.DecisionFinding = finding
			}
		}
		agg.Verdict = VerdictRequiresHuman
		agg.RequiresHuman = true
		return agg
	}
	if len(seenVerdicts) == 1 && seenVerdicts[VerdictApprove] {
		if hasAllRequiredPerspectives(agg.Perspectives, opts.coverageOf(agg)) &&
			finalReviewSatisfied(agg.Perspectives, opts.Perspectives) {
			agg.Verdict = VerdictApprove
			agg.MergeEligible = true
			return agg
		}
		// Every report that arrived approved; the set is just short. That is
		// a review still in flight, not one a human must settle: labelling
		// it requires_human parked the PR and stopped the dispatcher from
		// ever asking for the perspective that never reported.
		agg.Verdict = VerdictIncomplete
		agg.Reasons = []string{incompleteCoverageReason(agg, opts)}
		return agg
	}
	agg.Verdict = VerdictRequiresHuman
	agg.RequiresHuman = true
	agg.Reasons = []string{"review perspectives did not unanimously approve"}
	return agg
}

// Normalize returns the routing verdict Hive should use for this aggregate.
// Older review-verdicts.json entries may carry the raw reviewer verdict even
// after newer aggregation policy would route the same evidence to the fixer
// lane. Normalizing those entries on read makes gate, stage labels, and fix
// dispatch consume one verdict without needing a re-review of the head. Known
// non-Hive authorship and fix-cycle caps stay human-owned holds, except that a
// change request beside the question comes first whoever wrote the pull request
// (changesFirst).
func (a Aggregate) Normalize() Aggregate {
	a = changesFirst(a)
	if a.Verdict == VerdictChangesRequested && a.FixCycle && !a.DecisionRequested && !aggregateRequiresRiskEscalation(a) {
		markRequiresHumanPerspectivesAsChangesRequested(&a)
		return a
	}
	if a.Verdict != VerdictRequiresHuman || !a.RequiresHuman || a.DecisionRequested {
		return a
	}
	if a.HiveAuthoredKnown && !a.HiveAuthored {
		return a
	}
	if FixCycleCapReached(a) {
		return a
	}
	if strings.TrimSpace(a.DecisionFinding) != "" {
		// The aggregate recorded what makes the hold a person's (a
		// sensitive-path ask on the hive's own PR); a re-read must not
		// hand it to the fixer.
		return a
	}
	if aggregateRequiresRiskEscalation(a) || (!aggregateHasConcreteRemediation(a) && !aggregateHasBlockingPerspective(a)) {
		return a
	}
	a.Verdict = VerdictChangesRequested
	a.RequiresHuman = false
	a.FixCycle = true
	a.DecisionRequested = false
	a.DecisionQuestion = ""
	markRequiresHumanPerspectivesAsChangesRequested(&a)
	return a
}

// Normalize returns a copy with every aggregate normalized for routing.
func (a Artifact) Normalize() Artifact {
	out := a
	out.Items = append([]Aggregate(nil), a.Items...)
	for i := range out.Items {
		out.Items[i] = out.Items[i].Normalize()
	}
	return out
}

func aggregateHasBlockingPerspective(a Aggregate) bool {
	for _, v := range a.Perspectives {
		if v == VerdictChangesRequested || v == VerdictReject {
			return true
		}
	}
	return false
}

func markRequiresHumanPerspectivesAsChangesRequested(a *Aggregate) {
	if a == nil || len(a.Perspectives) == 0 {
		return
	}
	for p, v := range a.Perspectives {
		if v == VerdictRequiresHuman {
			a.Perspectives[p] = VerdictChangesRequested
		}
	}
}

// markRequiresHumanPerspectivesAsApprove is the approve counterpart: the
// relay stamps every perspective of a decision-requested review
// requires_human, so once the question is resolved as advisory the
// perspectives read as the approvals they were.
func markRequiresHumanPerspectivesAsApprove(a *Aggregate) {
	if a == nil || len(a.Perspectives) == 0 {
		return
	}
	for p, v := range a.Perspectives {
		if v == VerdictRequiresHuman {
			a.Perspectives[p] = VerdictApprove
		}
	}
}

// FixCycleCapReached reports whether an aggregate is held because the review
// repair loop exhausted its configured retry budget.
func FixCycleCapReached(a Aggregate) bool {
	if a.MaxFixAttempts > 0 && a.FixAttempts >= a.MaxFixAttempts {
		return true
	}
	for _, reason := range a.Reasons {
		if strings.Contains(strings.ToLower(reason), "fix cycle cap reached") {
			return true
		}
	}
	return false
}

func aggregateHasConcreteRemediation(a Aggregate) bool {
	if ConcreteRemediationText(a.DecisionQuestion) {
		return true
	}
	for _, text := range append(append([]string{}, a.Reasons...), a.HumanSummaries...) {
		if ConcreteRemediationText(text) {
			return true
		}
	}
	for _, f := range a.Findings {
		if !InScopeFinding(f.Finding) {
			continue
		}
		if strings.TrimSpace(f.Finding.File) != "" || f.Finding.Line > 0 || ConcreteRemediationText(f.Finding.Title) || ConcreteRemediationText(f.Finding.Summary) {
			return true
		}
	}
	return false
}

func aggregateRequiresRiskEscalation(a Aggregate) bool {
	tightening := a.PermissionsTighteningOnly
	if _, risk := DecisionQuestionRiskClassFor(a.DecisionQuestion, tightening); risk {
		return true
	}
	for _, text := range append(append([]string{}, a.Reasons...), a.HumanSummaries...) {
		if text == PermissionsTighteningReason {
			continue
		}
		if containsRiskEscalationTermFor(text, tightening) {
			return true
		}
	}
	for _, f := range a.Findings {
		if containsRiskEscalationTermFor(f.Finding.Title, tightening) || containsRiskEscalationTermFor(f.Finding.Summary, tightening) {
			return true
		}
	}
	return false
}

func reportsPermissionsTighteningOnly(reports []PerspectiveReport) bool {
	for _, r := range reports {
		if r.PermissionsTighteningOnly {
			return true
		}
	}
	return false
}

func selfAuthoredRequiresHumanReportIsResolvable(r PerspectiveReport, opts AggregateOptions) bool {
	if !r.HiveAuthored || strings.EqualFold(strings.TrimSpace(opts.SelfAuthoredDecisionPolicy), "escalate") {
		return false
	}
	if r.Verdict != VerdictRequiresHuman || reportRequiresRiskEscalation(r, opts) {
		return false
	}
	if r.DecisionRequested {
		return selfAuthoredDecisionResolvable(r)
	}
	return true
}

func selfAuthoredResolvableRequiresHumanOnly(reports []PerspectiveReport, opts AggregateOptions) bool {
	found := false
	for _, r := range reports {
		if r.Verdict != VerdictRequiresHuman {
			continue
		}
		if !selfAuthoredRequiresHumanReportIsResolvable(r, opts) {
			return false
		}
		found = true
	}
	return found
}

func reportHasConcreteRemediation(r PerspectiveReport) bool {
	if r.ConcreteRemediation || ConcreteRemediationText(r.Summary) {
		return true
	}
	for _, f := range r.Findings {
		if !InScopeFinding(f) {
			continue
		}
		if strings.TrimSpace(f.File) != "" || f.Line > 0 || ConcreteRemediationText(f.Title) || ConcreteRemediationText(f.Summary) {
			return true
		}
	}
	return false
}

func reportRequiresRiskEscalation(r PerspectiveReport, opts AggregateOptions) bool {
	tightening := r.PermissionsTighteningOnly
	if _, risk := DecisionQuestionRiskClassFor(r.DecisionQuestion, tightening); risk || r.DecisionRiskHigh {
		return true
	}
	if _, onPath := selfAuthoredSensitivePathAsk(r, opts); onPath {
		return true
	}
	if containsRiskEscalationTermFor(r.Summary, tightening) {
		return true
	}
	for _, f := range r.Findings {
		if containsRiskEscalationTermFor(f.Title, tightening) || containsRiskEscalationTermFor(f.Summary, tightening) {
			return true
		}
	}
	return false
}

// selfAuthoredSensitivePathAsk is the sensitive-paths risk class applied to
// what a hive-authored review asks a person about, not only to how the
// question is worded. A requires_human or decision-requested report whose
// in-scope finding sits on a sensitive path (sentinel.DefaultSensitivePaths
// plus `security.sensitive_paths`) stays a person's decision under the
// resolve policy, as a question naming the path already does.
//
// Seen on projectbluefin/bonedigger#106: the reviewer asked a maintainer to
// "apply the `pr-validate.yml` + `BASELINE` hunks from the PR body", with
// the finding on `.github/workflows/pr-validate.yml`. The wording named no
// risk class, so the ask was resolved to changes_requested and the PR sat at
// stage/070-fixing through six fix attempts that never pushed, then wore
// stage/stalled on and off until a maintainer applied the hunk 38h later;
// nobody was asked.
//
// A report that asks for changes is not covered: the fixer is still the one
// to try it. The permissions-tightening carve-out (hivecommons/hive#13068)
// applies here as it does to the question.
func selfAuthoredSensitivePathAsk(r PerspectiveReport, opts AggregateOptions) (string, bool) {
	if !r.HiveAuthored || r.PermissionsTighteningOnly || strings.EqualFold(strings.TrimSpace(opts.SelfAuthoredDecisionPolicy), "escalate") {
		return "", false
	}
	if r.Verdict != VerdictRequiresHuman && !r.DecisionRequested {
		return "", false
	}
	return sensitivePathFinding(r, SecuritySensitivePaths(opts.SensitivePaths))
}

// selfAuthoredSensitivePathAskAcross returns the first report's
// selfAuthoredSensitivePathAsk finding.
func selfAuthoredSensitivePathAskAcross(reports []PerspectiveReport, opts AggregateOptions) (string, bool) {
	for _, r := range reports {
		if finding, ok := selfAuthoredSensitivePathAsk(r, opts); ok {
			return finding, true
		}
	}
	return "", false
}

// ConcreteRemediationText reports whether review prose names an actionable
// engineering fix instead of merely saying a person should decide.
func ConcreteRemediationText(text string) bool { return reviewtext.ConcreteRemediationText(text) }

// RiskEscalationText reports whether review prose names a category that must
// remain a human decision instead of being normalized to a fixer route.
func RiskEscalationText(text string) bool {
	return containsRiskEscalationTerm(text)
}

func containsRiskEscalationTerm(text string) bool {
	return containsRiskEscalationTermFor(text, false)
}

// containsRiskEscalationTermFor is containsRiskEscalationTerm with the
// permissions-tightening carve-out: on a PR whose diff only narrows workflow
// permissions, prose that merely names permissions is not an escalation.
func containsRiskEscalationTermFor(text string, permissionsTighteningOnly bool) bool {
	q := strings.ToLower(strings.TrimSpace(text))
	if q == "" {
		return false
	}
	for _, term := range riskEscalationTerms() {
		if permissionsTighteningOnly && permissionsTighteningSuppressedTerms[term] {
			continue
		}
		if strings.Contains(q, term) {
			return true
		}
	}
	return false
}

func riskEscalationTerms() []string { return reviewtext.RiskEscalationTerms() }

func resolveSelfAuthoredDecisionQuestions(reports []PerspectiveReport, opts AggregateOptions, questions []string, blocked bool) bool {
	if blocked || strings.EqualFold(strings.TrimSpace(opts.SelfAuthoredDecisionPolicy), "escalate") {
		return false
	}
	if len(questions) == 0 || !reportsHiveAuthored(reports) {
		return false
	}
	for _, r := range reports {
		if !r.DecisionRequested {
			continue
		}
		if !selfAuthoredDecisionResolvable(r) {
			return false
		}
	}
	return true
}

// HiveSupersedingFixRouteReason is the aggregate reason recorded when a
// hive-authored superseding PR's requires_human was routed to the fixer
// instead of an operator decision (owner rule, @clubanderson: "if a pr is
// superseded by a pr that a hive agent creates, it should auto merge").
const HiveSupersedingFixRouteReason = "hive-authored superseding PR: reviewer requires_human routed to the fixer; auto-merges once CI and review are clean"

// hiveSupersedingFixRoute says whether this aggregate is one the owner's
// superseder rule turns from a human park into a fix cycle: the PR is the
// hive's superseding copy, the knob is on, no perspective rejected, and
// the only thing holding it is a requires_human / decision question the
// ordinary self-authored resolution would have escalated (a risk-class
// question, a security-sensitive finding, an unresolvable summary). A
// reject stays a reject: it is an emergent problem with the PR, not a
// finding to fix. Everything the self-authored path already resolves on
// its own (non-risk questions, concrete remediation) keeps that path.
//
// signOffOnly is the one requires_human the fixer cannot answer: every
// perspective explicitly deferred a maintainer decision and none raised a
// finding above informational severity (reportAsksForSignOff). Routing that
// to the fixer dispatched six no-op fix kicks, exhausted the cycle, and
// re-authored the same change three times (#16398 → #16456 → #16607) while
// the approver who was asked never saw a decision pill. It stays a
// decision-requested requires_human, which the stage engine parks at 085
// needs-decision with approve / request-changes options.
func hiveSupersedingFixRoute(agg Aggregate, opts AggregateOptions, hasReject, decisionRequested, riskEscalation, unresolvedRequiresHuman, signOffOnly bool) bool {
	if !agg.HiveSuperseding || !agg.HiveAuthored || opts.HiveSupersedingAutoMergeOff || hasReject || signOffOnly {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(opts.SelfAuthoredDecisionPolicy), "escalate") {
		return false
	}
	return unresolvedRequiresHuman || (decisionRequested && riskEscalation)
}

// reportAsksForSignOff reports whether a requires_human report (the caller
// has already established the effective verdict) is a pure approver
// question: it explicitly requested a maintainer decision and carries no
// in-scope finding above informational severity, so there is no code change
// an agent could make to clear it.
func reportAsksForSignOff(r PerspectiveReport) bool {
	if !r.DecisionRequested {
		return false
	}
	for _, f := range r.Findings {
		if InScopeFinding(f) && severityRank(f.Severity) > severityRank(outputschema.SeverityInfo) {
			return false
		}
	}
	return true
}

func reportsHiveSuperseding(reports []PerspectiveReport) bool {
	for _, r := range reports {
		if r.HiveSuperseding {
			return true
		}
	}
	return false
}

func reportsHiveAuthored(reports []PerspectiveReport) bool {
	for _, r := range reports {
		if r.HiveAuthored {
			return true
		}
	}
	return false
}

// selfAuthoredDecisionResolvable is the denylist test for one reviewer
// decision question on a Hive-authored PR: the hive resolves the question
// itself unless the reviewer marked it high-risk or its wording lands in a
// DecisionRiskClass. Before hivecommons/hive#13020 this was an allowlist of
// "non-risk" words (naming, scope, changelog, …) and every question outside
// it parked a green, agent-authored PR for a person -- including one whose
// answer the linked issue had already written down.
func selfAuthoredDecisionResolvable(r PerspectiveReport) bool {
	q := strings.TrimSpace(r.DecisionQuestion)
	if q == "" || r.DecisionRiskHigh || r.RedundantOf > 0 {
		// A redundancy question ("close as a no-op, #N already landed
		// it?") has no approve answer: resolving it would merge an empty
		// PR. It stays a decision so the superseded closer can act.
		return false
	}
	_, risk := DecisionQuestionRiskClassFor(q, r.PermissionsTighteningOnly)
	return !risk
}

// DecisionRiskClass names one category of reviewer decision question that
// stays a human's call on a self-authored PR. Terms are matched as lower-case
// substrings; Patterns are whole-word matches for terms too short to be safe
// as substrings ("auth" inside "author", "role" inside "controller").
type DecisionRiskClass struct {
	Name     string
	Terms    []string
	Patterns []*regexp.Regexp
}

// DecisionRiskClasses is the denylist that parks a Hive-authored PR's
// reviewer decision question at stage/085-needs-decision. Anything a
// reviewer asks that matches none of these is the hive's own engineering
// call and is resolved by policy; the question is kept as an audit reason.
// The sensitive-path class is derived from sentinel.DefaultSensitivePaths so
// the two lists cannot drift apart.
var DecisionRiskClasses = []DecisionRiskClass{
	{
		Name: "permissions-credentials",
		Terms: []string{
			"permission", "privilege", "token", "secret", "credential", "password",
			"api key", "apikey", "write access", "admin access", ": write", "contents: write",
			"be granted", "grant ", "escalat", "sudo", "root access",
		},
	},
	{
		Name: "security",
		Terms: []string{
			"security", "vulnerab", "cve-", "exploit", "injection", "sanitiz", "xss", "csrf",
			"crypto", "cipher", "signing key", "certificate", "tls ", "ssl ", "authentication", "authorization",
		},
		Patterns: []*regexp.Regexp{
			regexp.MustCompile(`\bauth[nz]?\b`), regexp.MustCompile(`\boauth\b`), regexp.MustCompile(`\bsso\b`),
		},
	},
	{
		Name:  "sensitive-paths",
		Terms: append([]string{"workflow", "codeowners", "branch protection", "ruleset"}, sentinelSensitivePathTerms()...),
	},
	{
		Name: "data-loss-irreversible",
		Terms: []string{
			"data loss", "delete", "destructive", "irreversible", "migration", "truncate",
			"wipe", "purge", "overwrite", "drop the", "drop a ", "drop column", "drop table",
			"breaking", "public-facing", "cannot be undone", "can't be undone", "force-push", "force push",
		},
	},
	{
		Name: "merge-trust-policy",
		Terms: []string{
			"merge polic", "automerge", "auto-merge", "auto merge", "trust tier", "trusted tier", "trust level",
			"acmm", "maintainer tier", "approver", "governance", "policy", "owners file", "who may merge", "who can merge",
		},
		Patterns: []*regexp.Regexp{regexp.MustCompile(`\brole\b`), regexp.MustCompile(`\broles\b`), regexp.MustCompile(`\blevel [0-9]\b`)},
	},
	{
		Name: "external-side-effects",
		Terms: []string{
			"publish", "release", "tag a version", "deploy to", "billing", "spend", "cost", "paid ",
			"email", "e-mail", "notify humans", "notification to", "notifications to", "outbound", "webhook",
			"announce", "post to slack", "post to discord", "npm registry", "pypi", "docker hub", "ghcr",
		},
	},
	{
		Name: "licensing-legal",
		Terms: []string{
			"license", "licensing", "copyright", "legal", "privacy", "compliance", "gdpr", "trademark", "cla ",
		},
	},
	{
		// A question the reviewer admits it could not judge is not a question
		// the hive can answer for it either.
		Name: "unverifiable",
		Terms: []string{
			"unreadable", "could not read", "cannot read", "can't read", "could not judge", "cannot judge",
			"missing context", "unfamiliar subsystem", "ambiguous", "cannot test", "can't test", "high-risk",
		},
	},
}

// DecisionQuestionRiskClass classifies a reviewer decision question against
// DecisionRiskClasses and returns the first class it lands in.
func DecisionQuestionRiskClass(question string) (string, bool) {
	return DecisionQuestionRiskClassFor(question, false)
}

// DecisionQuestionRiskClassFor is DecisionQuestionRiskClass with the
// permissions-tightening carve-out (hivecommons/hive#13068): when the PR's
// workflow diff was proved to only narrow `permissions:`, the
// direction-blind permissions-credentials and sensitive-paths classes are
// skipped, so "confirm the permissions narrowing is acceptable" is the
// hive's own call. Every other class still applies to the same question.
func DecisionQuestionRiskClassFor(question string, permissionsTighteningOnly bool) (string, bool) {
	q := strings.ToLower(strings.TrimSpace(question))
	if q == "" {
		return "", false
	}
	for _, class := range DecisionRiskClasses {
		if permissionsTighteningOnly && permissionsTighteningSuppressedClasses[class.Name] {
			continue
		}
		for _, term := range class.Terms {
			if strings.Contains(q, term) {
				return class.Name, true
			}
		}
		for _, pat := range class.Patterns {
			if pat.MatchString(q) {
				return class.Name, true
			}
		}
	}
	return "", false
}

// sentinelSensitivePathTerms flattens sentinel.DefaultSensitivePaths globs
// into lower-case substrings a decision question could name: "**/OWNERS" ->
// "owners", ".github/workflows/**" -> ".github/workflows". Fragments shorter
// than four characters ("*.tf" -> ".tf") are dropped as too noisy.
func sentinelSensitivePathTerms() []string {
	const minLen = 4
	seen := map[string]bool{}
	var terms []string
	for _, glob := range sentinel.DefaultSensitivePaths {
		term := strings.ToLower(glob)
		term = strings.ReplaceAll(term, "**/", "")
		term = strings.ReplaceAll(term, "/**", "")
		term = strings.ReplaceAll(term, "*", "")
		term = strings.Trim(term, "/")
		if len(term) < minLen || seen[term] {
			continue
		}
		seen[term] = true
		terms = append(terms, term)
	}
	sort.Strings(terms)
	return terms
}

// decisionTopic gives the audit line a short name for what kind of
// engineering choice the hive resolved. It is descriptive only: the
// resolve/escalate decision is DecisionQuestionRiskClass's.
func decisionTopic(question string) string {
	q := strings.ToLower(question)
	topics := []struct {
		name  string
		terms []string
	}{
		{"sequencing", []string{"land before", "land now", "land later", "sequenc", "groundwork", "consumer"}},
		{"naming", []string{"naming", "rename", "namespace", "flag name", "label name", "called"}},
		{"default-value", []string{"default"}},
		{"config-shape", []string{"config shape", "configuration shape", "config namespace", "nesting", "top-level", "ledger path"}},
		{"scope", []string{"scope", "placement", "organize", "organisation", "organization", "dead-code", "dead code", "loader"}},
		{"changelog", []string{"changelog", "fragment", "duplicate", "trim", "reword"}},
	}
	for _, t := range topics {
		for _, term := range t.terms {
			if strings.Contains(q, term) {
				return t.name
			}
		}
	}
	return "engineering-choice"
}

func selfAuthoredDecisionAdvisory(questions []string) string {
	var cleaned []string
	for _, q := range questions {
		if q = strings.TrimSpace(q); q != "" {
			cleaned = append(cleaned, q)
		}
	}
	sort.Strings(cleaned)
	if len(cleaned) == 0 {
		return "decision resolved by policy: engineering-choice — not a risk question"
	}
	topics := map[string]bool{}
	var names []string
	for _, q := range cleaned {
		if t := decisionTopic(q); !topics[t] {
			topics[t] = true
			names = append(names, t)
		}
	}
	sort.Strings(names)
	return "decision resolved by policy: " + strings.Join(names, ", ") + " — not a risk question; recorded as advisory: " + strings.Join(cleaned, " | ")
}

func decisionReason(question string) string {
	question = strings.TrimSpace(question)
	if question == "" {
		return "maintainer decision requested"
	}
	return "maintainer decision requested: " + question
}

// RequiresHumanSummarySeparator joins a perspective and its summary in a
// HumanSummaries entry: "<perspective> requires human: <summary>". The
// governor's follow-up issues quote that entry verbatim, so
// SecurityRequiresHumanSummary can recognise one filed before the
// structured marker existed.
const RequiresHumanSummarySeparator = " requires human: "

func humanSummaryReason(r PerspectiveReport) string {
	summary := strings.TrimSpace(r.Summary)
	if summary == "" {
		return ""
	}
	return string(r.Perspective) + RequiresHumanSummarySeparator + summary
}

// SecurityRequiresPerson reports a head the security review routed to a
// person: its own report returned requires_human and the aggregate still
// requires a human (a policy resolution or the hive-superseding fix route
// clears RequiresHuman, and with it this answer).
func (a Aggregate) SecurityRequiresPerson() bool {
	return a.SecurityRoutedToPerson && a.RequiresHuman
}

// SecuritySoleHoldout reports whether the security perspective is the only
// one that withheld approval on this aggregate: its own report returned
// requires_human with no decision question, and every other perspective the
// head was owed (Aggregate.Owed) reported and approved (a not-applicable
// report counts as approving). A perspective or review head that never
// answered approved nothing, so an incomplete review is not a sole holdout,
// and neither is one with no approving sibling or no recorded Owed. This is
// the shape the read-only workflow permission release may act on
// (hivecommons/hive#27328): the security hand-off is the only hold the
// review left on the head.
func (a Aggregate) SecuritySoleHoldout() bool {
	if !a.SecurityRoutedToPerson || a.DecisionRequested {
		return false
	}
	if a.Perspectives[PerspectiveSecurity] != VerdictRequiresHuman {
		return false
	}
	if len(a.Owed) == 0 || len(a.MissingHeads) > 0 || a.AwaitingDecision {
		return false
	}
	for _, p := range a.Owed {
		if _, reported := a.Perspectives[p]; !reported {
			return false
		}
	}
	for p, v := range a.Perspectives {
		if p != PerspectiveSecurity && v != VerdictApprove {
			return false
		}
	}
	return len(a.Perspectives) > 1
}

// SecurityRequiresHumanSummary reports whether text carries the security
// perspective's HumanSummaries entry ("security requires human: …"), the
// exact form humanSummaryReason writes.
func SecurityRequiresHumanSummary(text string) bool {
	return strings.Contains(strings.ToLower(text), string(PerspectiveSecurity)+RequiresHumanSummarySeparator)
}

// incompleteCoverageReason names the perspectives this head is owed and has
// not yet received a report for (reviewCoverage.reason). Under a per-PR cap
// the head may not be owed all of them, so the reason also says how many
// more are needed.
func incompleteCoverageReason(agg Aggregate, opts AggregateOptions) string {
	return opts.coverageOf(agg).reason(agg.Perspectives)
}

// ScopeEffectiveReports returns copies of reports with non-blocking findings
// removed from verdict/confidence inputs: out-of-scope findings, and on a
// Hive-authored PR the AI-credit trailer asks the hive is forbidden to
// answer (aiCreditExempt). If a report only contains non-blocking
// findings, its effective verdict is approve: the findings still travel in
// the original report for backlog filing, but do not block the PR. So is a
// change request whose in-scope findings are all low or info on a PR the
// hive did not author (NonBlockingChangeRequest); its findings stay as notes.
// It judges with no review.severity.block_at; ScopeEffectiveReportsAt takes
// the configured line.
func ScopeEffectiveReports(reports []PerspectiveReport) []PerspectiveReport {
	return ScopeEffectiveReportsAt(reports, "")
}

// ScopeEffectiveReportsAt is ScopeEffectiveReports under the blocking line
// blockAt (review.severity.block_at).
func ScopeEffectiveReportsAt(reports []PerspectiveReport, blockAt string) []PerspectiveReport {
	out := make([]PerspectiveReport, len(reports))
	for i, r := range reports {
		out[i] = r
		if r.NotApplicable {
			continue
		}
		inScope := make([]outputschema.Finding, 0, len(r.Findings))
		outOfScope := 0
		for _, f := range r.Findings {
			if blockingFinding(r.HiveAuthored, r.Perspective, f) {
				inScope = append(inScope, f)
			} else {
				outOfScope++
			}
		}
		out[i].Findings = append([]outputschema.Finding(nil), inScope...)
		if (outOfScope > 0 && len(inScope) == 0) || NonBlockingChangeRequest(r, blockAt) {
			out[i].Verdict = VerdictApprove
		}
	}
	return out
}

// InScopeFinding reports whether a review finding counts against the PR under
// the linked issue's scope contract. Reports written before review_scope
// existed are treated as in-scope to preserve their original routing semantics.
func InScopeFinding(f outputschema.Finding) bool {
	return strings.TrimSpace(f.ReviewScope) != "out-of-scope"
}

func Collect(dir string, opts AggregateOptions) (Artifact, error) {
	return collectForPRs(dir, opts, nil)
}

// ReportFilePrefix identifies the relay's files for one PR without opening
// the historical reports belonging to every other PR on the volume.
func ReportFilePrefix(repo string, number int) string {
	return fmt.Sprintf("%s%s-%d-", ReviewReportFilePrefix, reportSlug(repo), number)
}

func reportSlug(value string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(value) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	if slug := strings.Trim(b.String(), "-"); slug != "" {
		return slug
	}
	return "unknown"
}

func collectForPRs(dir string, opts AggregateOptions, prs []PullRequest) (Artifact, error) {
	dir = ReportDir(dir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return Artifact{}, err
	}
	prefixes := map[string]bool{}
	targets := map[string]bool{}
	for _, pr := range prs {
		prefixes[strings.ToLower(ReportFilePrefix(pr.Repo, pr.Number))] = true
		targets[strings.ToLower(fmt.Sprintf("%s#%d", pr.Repo, pr.Number))] = true
	}
	groups := map[string][]PerspectiveReport{}
	receipts := map[string][]ReportReceipt{}
	stats := CollectionStats{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, ReviewReportFilePrefix) || !strings.HasSuffix(name, ReviewReportFileSuffix) {
			continue
		}
		if prs != nil {
			selected := false
			for prefix := range prefixes {
				if strings.HasPrefix(strings.ToLower(name), prefix) {
					selected = true
					break
				}
			}
			if !selected {
				continue
			}
		}
		raw, receivedAt, err := readCollectedReport(filepath.Join(dir, name))
		if err != nil {
			return Artifact{}, err
		}
		// Reports on disk are accepted for every built-in perspective plus
		// whatever this repo's workflow configured and whatever was already
		// recorded on this head, not the selected set alone: a perspective
		// toggled off or changed after its report landed must not make the
		// whole collect fail on a file the hive itself wrote.
		reportSet := opts.Perspectives
		var extraPersp []Perspective
		var peek struct {
			Repo    string `json:"repo"`
			Number  int    `json:"number"`
			HeadSHA string `json:"head_sha"`
		}
		if json.Unmarshal(raw, &peek) == nil && strings.TrimSpace(peek.Repo) != "" {
			reportSet = opts.perspectivesForRepo(peek.Repo)
			for _, a := range opts.Asked {
				if sameAskedHead(a.Repo, a.Number, a.HeadSHA, peek.Repo, peek.Number, peek.HeadSHA) {
					extraPersp = append(extraPersp, a.Perspective)
				}
			}
		}
		report, err := ValidateReportFor(raw, reportSet.acceptingExtra(extraPersp...))
		if err != nil {
			return Artifact{}, fmt.Errorf("%s: %w", name, err)
		}
		if prs != nil && !targets[strings.ToLower(fmt.Sprintf("%s#%d", report.Repo, report.Number))] {
			continue
		}
		if _, unread := UnreadableReviewReason(*report); unread {
			// A rate limit or an undelivered token kept this reviewer from
			// reading the PR: that is no verdict. The relay no longer
			// records such a report, but files written before it learned
			// to skip them are still on disk, and read as a verdict they
			// park the head at 085 (projectbluefin/testsuite#1116). Set it
			// aside as missing, so the head reads incomplete and the
			// planner asks again.
			stats.UnreadableSkipped++
			stats.unreadable = append(stats.unreadable, unreadableReport{Repo: report.Repo, Number: report.Number,
				HeadSHA: report.HeadSHA, Perspective: report.Perspective, HumanSummary: humanSummaryReason(*report),
				Finding: unreadableFinding(*report, opts.SensitivePaths)})
			continue
		}
		opts.ModelStamps.apply(report)
		key := reviewKey(report.Repo, report.Number, report.HeadSHA, report.BodyDigest)
		groups[key] = append(groups[key], *report)
		receipts[key] = append(receipts[key], ReportReceipt{Perspective: report.Perspective, Agent: report.ReporterAgent,
			Head: report.Head, Decided: report.Decided, ReceivedAt: ReportArrival(*report, receivedAt),
			DispatchedAt: report.DispatchedAt})
		stats.FilesRead++
	}
	groups = foldDigestlessReports(groups)
	artifact := Artifact{GeneratedAt: time.Now().UTC(), Collection: stats}
	for _, key := range sortedKeys(groups) {
		agg := AggregateReports(groups[key], opts)
		if agg.Verdict == VerdictApprove && len(unreadableForHead(stats.unreadable, agg.Repo, agg.Number, agg.HeadSHA)) > 0 &&
			!hasAllRequiredPerspectives(agg.Perspectives, opts.coverageOf(agg)) {
			// A perspective set aside as unread is owed, not approved. The
			// contributor rule resolves a requires_human with no security
			// finding to approve whatever the coverage; with the security
			// review the one that could not read, that would mark an
			// unread head merge-eligible. Wait for the re-ask instead.
			agg.Verdict = VerdictIncomplete
			agg.MergeEligible = false
			agg.Reasons = append(agg.Reasons, incompleteCoverageReason(agg, opts))
			sortReasons(agg.Reasons)
		}
		agg.ReportReceipts = receipts[key]
		artifact.Items = append(artifact.Items, agg)
	}
	return artifact, nil
}

func readCollectedReport(path string) ([]byte, time.Time, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, time.Time{}, err
	}
	// The relay replaces reports atomically. Read bytes and metadata through
	// the same descriptor so a replacement cannot stamp old bytes as new.
	raw, err := io.ReadAll(file)
	return raw, info.ModTime().UTC(), err
}

// foldDigestlessReports merges reports that carry no body digest into the
// digest-keyed group for the same repo/number/head when exactly one such
// group exists. Perspective reports from one swarm run do not all record the
// digest (observed: style on hivecommons/hive#12421, correctness and
// docs-currency on #12332), and keyed apart they read as two "incomplete"
// aggregates — a 5/5 approval never became merge-eligible. With several
// digest groups for a head the digestless reports cannot be attributed and
// stay separate.
func foldDigestlessReports(groups map[string][]PerspectiveReport) map[string][]PerspectiveReport {
	byHead := map[string][]string{}
	for key, reports := range groups {
		if len(reports) == 0 || strings.TrimSpace(reports[0].BodyDigest) == "" {
			continue
		}
		head := reviewKey(reports[0].Repo, reports[0].Number, reports[0].HeadSHA, "")
		byHead[head] = append(byHead[head], key)
	}
	for head, keys := range byHead {
		if len(keys) != 1 {
			continue
		}
		loose, ok := groups[head]
		if !ok {
			continue
		}
		groups[keys[0]] = append(groups[keys[0]], loose...)
		delete(groups, head)
	}
	return groups
}

func WriteArtifact(path string, artifact Artifact) error {
	artifact = artifact.Normalize()
	if path == "" {
		path = VerdictsPath()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(artifact, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func CollectAndWrite(dir, path string, opts AggregateOptions) (Artifact, error) {
	artifact, err := Collect(dir, opts)
	if err != nil {
		return Artifact{}, err
	}
	artifact = artifact.Normalize()
	return artifact, WriteArtifact(path, artifact)
}

// VerdictRetention bounds how long a verdict stays in the durable artifact
// after it was last seen. Long enough to outlive any realistic review cycle,
// short enough that the file does not grow without bound as PRs close.
const VerdictRetention = 30 * 24 * time.Hour

// retainsOverIncomplete reports whether a prior aggregate verdict is a settled
// non-approve decision that a partial re-review must not displace.
func retainsOverIncomplete(v Verdict) bool {
	return v == VerdictRequiresHuman || v == VerdictChangesRequested || v == VerdictReject
}

func recordedApproveCovered(prev Aggregate) bool {
	if prev.Verdict != VerdictApprove || len(prev.Perspectives) == 0 || len(prev.Owed) == 0 {
		return false
	}
	for _, p := range prev.Owed {
		if prev.Perspectives[p] != VerdictApprove {
			return false
		}
	}
	return true
}

// CollectAndMerge refreshes the durable verdict artifact without losing
// verdicts whose per-perspective reports have aged out of the report dir.
//
// Collect rebuilds from review-report-*.json files, which live on the
// container's ephemeral layer. A plain collect-and-replace therefore shrinks
// the artifact every time that layer is reset: the hive forgets what it had
// already judged and re-reviews those PRs, posting a second (and sixth) round
// of comments on work it had already handled.
//
// Merging keeps the union. Freshly collected verdicts win for a given
// repo/number/head-SHA/body-digest, except that incomplete coverage cannot
// replace a settled non-approve verdict (requires_human,
// changes_requested, reject), unless the fresh aggregate is a review_error:
// its reports say the head was never judged, so a requires_human stored from
// them must not outlive the reclassification. Previously recorded verdicts survive,
// and anything not re-confirmed within VerdictRetention is dropped.
//
// RecordedAt is restamped on every collect because it is the retention
// clock. FirstRecordedAt is not: a re-collected verdict unchanged from the
// one already recorded under its key keeps the original first-recorded time,
// so a person who released its hold afterwards stays released
// (hivecommons/hive#12957). A new head, a new body digest, or a changed
// outcome for the same key is a new verdict and starts a new first-recorded
// time.
func CollectAndMerge(dir, path string, opts AggregateOptions, now time.Time) (Artifact, error) {
	fresh, err := Collect(dir, withRecordedOwed(opts, path, nil))
	if err != nil {
		return Artifact{}, err
	}
	return mergeCollected(fresh, dir, path, now)
}

// CollectAndMergeForPRs collects only the open PRs in the governor snapshot.
// Historical aggregates remain durable; incompatible bodies stay separate.
func CollectAndMergeForPRs(dir, path string, prs []PullRequest, opts AggregateOptions, now time.Time) (Artifact, error) {
	if prs == nil {
		prs = []PullRequest{}
	}
	fresh, err := collectForPRs(dir, withRecordedOwed(opts, path, prs), prs)
	if err != nil {
		return Artifact{}, err
	}
	return mergeCollected(fresh, dir, path, now)
}

var artifactMergeMu sync.Mutex

func mergeCollected(fresh Artifact, dir, path string, now time.Time) (Artifact, error) {
	artifactMergeMu.Lock()
	defer artifactMergeMu.Unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	}

	// A missing or unreadable prior artifact is not fatal: this may be the
	// first run, in which case the fresh collect is the whole truth.
	merged := map[string]Aggregate{}
	order := []string{}
	generatedAt := now
	if existing, loadErr := LoadArtifact(path); loadErr == nil {
		if existing.GeneratedAt.After(generatedAt) {
			generatedAt = existing.GeneratedAt
		}
		for _, item := range existing.Items {
			if now.Sub(item.RecordedAt) > VerdictRetention && !item.RecordedAt.IsZero() {
				continue
			}
			key := reviewKey(item.Repo, item.Number, item.HeadSHA, item.BodyDigest)
			if _, seen := merged[key]; !seen {
				order = append(order, key)
			}
			merged[key] = item
		}
	}

	if len(fresh.Collection.unreadable) > 0 {
		kept := order[:0]
		for _, key := range order {
			if prior := merged[key]; !prior.RecordedAt.After(now) && verdictRestsOnUnreadable(prior, fresh.Collection.unreadable) {
				// The stored requires_human came only from reports that
				// were never verdicts. Withdraw it, so the fresh collect
				// (incomplete, or nothing yet) stands for this head and
				// the missing perspectives are asked again.
				delete(merged, key)
				continue
			}
			kept = append(kept, key)
		}
		order = kept
	}

	for _, item := range fresh.Items {
		item.RecordedAt = now
		item.FirstRecordedAt = now
		key := reviewKey(item.Repo, item.Number, item.HeadSHA, item.BodyDigest)
		if prior, ok := merged[key]; ok && prior.RecordedAt.After(now) {
			// A slow older collection must not roll back a newer result.
			continue
		}
		prev, seen := merged[key]
		if seen {
			// What a head was owed only grows: the dispatch rows a fresh
			// collect reads it from expire, the record of the ask must not.
			item.Owed = unionPerspectives(prev.Owed, item.Owed)
		}
		if seen && (retainsOverIncomplete(prev.Verdict) || recordedApproveCovered(prev)) && item.Verdict == VerdictIncomplete && !item.ReviewError {
			// A re-review can arrive one perspective at a time. Missing
			// reports do not withdraw a settled non-approve verdict (human
			// decision and its question, fix cycle, or reject): doing so sends
			// a settled head back to 050 — requires_human from 085, and
			// changes_requested/reject from the fix path — on the same head.
			// Likewise, a complete approve already recorded for this head
			// stays valid if the workflow's perspective set later changes, so
			// approved pull requests are not reviewed again (#28661).
			// Keep its timestamp too, so partial coverage cannot extend the
			// retention window or make a deliberate revisit look complete.
			continue
		}
		if !seen {
			order = append(order, key)
		} else if first := prev.FirstRecorded(); !first.IsZero() && sameRecordedVerdict(prev, item) {
			item.FirstRecordedAt = first
		}
		for _, receipt := range item.ReportReceipts {
			seen := false
			for _, prior := range merged[key].ReportReceipts {
				if receipt.Perspective == prior.Perspective && receipt.Agent == prior.Agent && receipt.Head == prior.Head &&
					receipt.Decided == prior.Decided && !receipt.ReceivedAt.After(prior.ReceivedAt) {
					seen = true
					break
				}
			}
			if !seen {
				fresh.Collection.NewReports++
				if lag := time.Since(receipt.ReceivedAt); lag > fresh.Collection.MaxReportLag {
					fresh.Collection.MaxReportLag = lag
				}
			}
		}
		if seen {
			item = foldScopedDeltaCarry(prev, item)
		}
		merged[key] = item
	}

	artifact := Artifact{GeneratedAt: generatedAt, Items: make([]Aggregate, 0, len(order)), Collection: fresh.Collection}
	for _, key := range order {
		artifact.Items = append(artifact.Items, merged[key])
	}
	artifact = artifact.Normalize()
	if err := WriteArtifact(path, artifact); err != nil {
		return artifact, err
	}
	// Only after the merge is durable: a report is redundant once its verdict
	// is in the artifact, but it is deleted on the artifact's own horizon, not
	// immediately, because a combined verdict lands one file per perspective
	// and a collect between two of those files must not turn the survivors
	// into a partial aggregate.
	_, _ = PruneReports(dir, VerdictRetention, now)
	return artifact, nil
}

// foldScopedDeltaCarry folds the perspectives a scoped delta carry recorded
// for this head (DeltaReviewInfo.CarriedPerspectives) into the fresh aggregate
// built from the reports that arrived for it.
//
// A scoped carry (deltaScopedCarry) writes an incomplete aggregate holding the
// code perspectives' approve verdicts and owes the perspectives a docs change
// moves. Those report on the new head, and this fold makes the head settle on
// what was reviewed plus what the delta provably could not affect, instead of
// asking the carried perspectives again on every later cycle.
//
// It is deliberately narrow: the fresh verdict must still be incomplete (a
// settled or non-approve verdict is never changed), every perspective the
// carry owes (Delta.OwedPerspectives) must have reported approve on THIS head,
// only carried approve verdicts with no fresh verdict of their own are added,
// and the result is approve and merge-eligible only when every perspective the
// carried aggregate held is now approve, with merge eligibility taken from the
// carried aggregate's own (a scoped carry is only planned from a
// merge-eligible approve). Any other shape is left exactly as the collect
// produced it.
//
// The OwedPerspectives check is what keeps a partial collect from settling the
// head. The two perspectives a docs delta moves report independently, so the
// collect after the first one is itself incomplete: folding on "the fresh
// aggregate is incomplete" alone would mark the head approve with the second
// perspective never asked, and every later collect would re-fold the same
// one-report item. The item keeps the carry record while it waits, so the
// collect that completes the set still folds.
func foldScopedDeltaCarry(prev, item Aggregate) Aggregate {
	if prev.Delta == nil || len(prev.Delta.CarriedPerspectives) == 0 {
		return item
	}
	if item.Verdict != VerdictIncomplete {
		return item
	}
	// Carry the record forward on the intermediate aggregate, so a later
	// collect that completes the owed set can still fold it. The fresh
	// aggregate is never Delta-nil in production: a delta-dispatched kick
	// stamps DeltaPreviousHead on its reports and aggregateReports writes a
	// minimal Delta from it, so the carry facts are merged into whatever
	// record is already there rather than only filling an empty one.
	item.Delta = mergeDeltaCarry(prev.Delta, item.Delta)
	if item.Perspectives == nil {
		item.Perspectives = map[Perspective]Verdict{}
	}
	added := false
	for _, p := range prev.Delta.CarriedPerspectives {
		if v, ok := prev.Perspectives[p]; ok && v == VerdictApprove && item.Perspectives[p] == "" {
			item.Perspectives[p] = VerdictApprove
			added = true
		}
	}
	owed := prev.Delta.OwedPerspectives
	if len(owed) == 0 {
		// A record that does not say what it owes cannot be folded safely.
		return item
	}
	for _, p := range owed {
		if item.Perspectives[p] != VerdictApprove {
			return item
		}
	}
	if !added || !prev.Delta.CarriedFromMergeEligible {
		return item
	}
	for p, v := range prev.Perspectives {
		if got, ok := item.Perspectives[p]; !ok || got != VerdictApprove || v != VerdictApprove {
			return item
		}
	}
	item.Verdict = VerdictApprove
	item.MergeEligible = true
	item.RequiresHuman = false
	item.DecisionRequested = false
	item.DecisionQuestion = ""
	item.DecisionFinding = ""
	item.Owed = nil
	// The settled aggregate carries the carry record itself, not the
	// delta-dispatched reports' minimal one: CarriedPerspectives is what the
	// dashboard reads to accept the carried perspectives without a bundle
	// verdict for this head (trackerBundleApproves).
	item.Delta = prev.Delta
	item.Reasons = []string{scopedCarryReason(item.Delta)}
	return item
}

// mergeDeltaCarry folds the carry facts of prev into item's delta record,
// filling only fields item does not already carry. It never invents a record:
// a nil item with no prev is nil.
func mergeDeltaCarry(prev, item *DeltaReviewInfo) *DeltaReviewInfo {
	if prev == nil {
		return item
	}
	if item == nil {
		copied := *prev
		return &copied
	}
	if len(item.CarriedPerspectives) == 0 {
		item.CarriedPerspectives = append([]Perspective(nil), prev.CarriedPerspectives...)
	}
	if len(item.OwedPerspectives) == 0 {
		item.OwedPerspectives = append([]Perspective(nil), prev.OwedPerspectives...)
	}
	if prev.CarriedFromMergeEligible {
		item.CarriedFromMergeEligible = true
	}
	return item
}

// scopedCarryReason words the aggregate's reason line for a folded scoped
// delta carry: what was reviewed on this head and what was carried.
func scopedCarryReason(d *DeltaReviewInfo) string {
	carried := make([]string, 0, len(d.CarriedPerspectives))
	for _, p := range d.CarriedPerspectives {
		carried = append(carried, string(p))
	}
	sort.Strings(carried)
	reason := "delta re-review from " + shortSHA(d.PreviousHead) + ": reviewed the perspectives the delta moves; carried " + strings.Join(carried, ", ") + " from " + shortSHA(d.PreviousHead)
	if strings.TrimSpace(d.Note) != "" {
		reason = "delta re-review: " + strings.TrimSpace(d.Note)
	}
	return reason
}

// verdictRestsOnUnreadable reports whether a stored aggregate is a
// requires_human that only the unreadable reports set aside by this collect
// produced: every perspective it holds at requires_human, and every human
// summary it carries, belongs to one of them. Anything else a person may
// need to see keeps it: a decision question, an in-scope finding, a fix
// cycle that ran out, or a DecisionFinding that is not one of those reports'
// own (on #1116 it was "the security review withheld approval: Delta not
// readable (GitHub API 429 cap …)", the unread security report). So does any requires_human perspective or summary the unreadable
// reports do not account for, such as one from a report no longer on disk.
func verdictRestsOnUnreadable(prior Aggregate, unread []unreadableReport) bool {
	if prior.Verdict != VerdictRequiresHuman || prior.DecisionRequested || FixCycleCapReached(prior) || len(prior.HumanSummaries) == 0 {
		return false
	}
	for _, f := range prior.Findings {
		if InScopeFinding(f.Finding) {
			return false
		}
	}
	perspectives := map[Perspective]bool{}
	summaries := map[string]bool{}
	finding := strings.TrimSpace(prior.DecisionFinding)
	findingExplained := finding == ""
	for _, u := range unreadableForHead(unread, prior.Repo, prior.Number, prior.HeadSHA) {
		perspectives[u.Perspective] = true
		summaries[u.HumanSummary] = true
		if u.Finding != "" && u.Finding == finding {
			findingExplained = true
		}
	}
	if len(perspectives) == 0 || !findingExplained {
		return false
	}
	for p, v := range prior.Perspectives {
		if v == VerdictRequiresHuman && !perspectives[p] {
			return false
		}
	}
	for _, s := range prior.HumanSummaries {
		if !summaries[s] {
			return false
		}
	}
	return true
}

// unreadableFinding is the security hold an aggregate would have claimed from
// r: the security perspective withholding approval reads as a finding,
// whatever it said.
func unreadableFinding(r PerspectiveReport, sensitivePaths []string) string {
	finding, _ := IsSecuritySensitiveFinding(r, SecuritySensitivePaths(sensitivePaths))
	return strings.TrimSpace(finding)
}

// unreadableForHead returns the set-aside reports for one PR head.
func unreadableForHead(unread []unreadableReport, repo string, number int, headSHA string) []unreadableReport {
	var out []unreadableReport
	for _, u := range unread {
		if u.Number == number && strings.EqualFold(strings.TrimSpace(u.Repo), strings.TrimSpace(repo)) && SameHeadSHA(u.HeadSHA, headSHA) {
			out = append(out, u)
		}
	}
	return out
}

// PruneReports removes review-report-*.json files in dir whose modification
// time is older than olderThan. Reports live on the durable data dir now
// (DefaultReportDir), so without this they would accumulate for the life of
// the volume. It is best-effort: an entry that cannot be inspected or removed
// is skipped, never fatal, because a stale file costs a few kilobytes and a
// failed collect costs a review cycle. Returns the number of files removed.
func PruneReports(dir string, olderThan time.Duration, now time.Time) (int, error) {
	dir = ReportDir(dir)
	if now.IsZero() {
		now = time.Now().UTC()
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, ReviewReportFilePrefix) || !strings.HasSuffix(name, ReviewReportFileSuffix) {
			continue
		}
		info, err := entry.Info()
		if err != nil || now.Sub(info.ModTime()) <= olderThan {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err == nil {
			removed++
		}
	}
	return removed, nil
}

func LoadArtifact(path string) (Artifact, error) {
	explicit := path != ""
	if !explicit {
		path = VerdictsPath()
	}
	data, err := os.ReadFile(path)
	if err != nil {
		// Only the default path migrates. An explicit path is a caller's
		// deliberate choice and must not silently read some other file.
		if !explicit && errors.Is(err, os.ErrNotExist) && LegacyVerdictsPath() != path {
			legacy, legacyErr := os.ReadFile(LegacyVerdictsPath())
			if legacyErr != nil {
				return Artifact{}, err
			}
			data = legacy
		} else {
			return Artifact{}, err
		}
	}
	var artifact Artifact
	if err := json.Unmarshal(data, &artifact); err != nil {
		return Artifact{}, err
	}
	artifact = artifact.Normalize()
	// A changes_requested or requires_human an earlier planner carried
	// across a real change was never read against that change: drop it, so
	// the head reads as not yet judged and gets reviewed, and the next
	// write leaves it out of the file (Aggregate.CarriedWithoutReading).
	artifact.Items = dropCarriedWithoutReading(artifact.Items)
	return artifact, nil
}

func (a Artifact) HasAggregateApproval(repo string, number int, headSHA string) bool {
	wantRepo := strings.TrimSpace(repo)
	wantSHA := strings.TrimSpace(headSHA)
	var match Aggregate
	var ok bool
	for _, item := range a.Items {
		item = item.Normalize()
		if item.Number != number || strings.TrimSpace(item.Repo) != wantRepo || !SameHeadSHA(item.HeadSHA, wantSHA) {
			continue
		}
		if !ok || item.RecordedAt.After(match.RecordedAt) {
			match = item
			ok = true
		}
	}
	return ok && match.MergeEligible && match.Verdict == VerdictApprove
}

func agentReportJSON(r outputschema.AgentReport) []byte {
	data, _ := json.Marshal(r)
	return data
}

func validVerdict(v Verdict) bool {
	switch v {
	case VerdictApprove, VerdictChangesRequested, VerdictRequiresHuman, VerdictReject:
		return true
	default:
		return false
	}
}

func severityAtLeast(got, threshold outputschema.Severity) bool {
	return severityRank(got) >= severityRank(threshold)
}

func severityRank(s outputschema.Severity) int {
	switch s {
	case outputschema.SeverityInfo:
		return 1
	case outputschema.SeverityLow:
		return 2
	case outputschema.SeverityMedium:
		return 3
	case outputschema.SeverityHigh:
		return 4
	case outputschema.SeverityCritical:
		return 5
	default:
		return 0
	}
}

// hasAllRequiredPerspectives decides whether enough perspectives approved to
// call the review unanimous.
//
// The bar was every perspective in DefaultPerspectives. That was right while
// every PR received all five, but max_perspectives_per_pr caps how many a PR is
// ever given, and a perspective that is never dispatched can never approve. At
// a cap of 1, "unanimous" became unreachable: every PR aggregated to
// requires_human with the reason "review perspectives did not unanimously
// approve", approve and merge_eligible could not occur, and a hive running
// require_approval could never clear anything.
//
// The bar is therefore what the PR is owed (reviewCoverage), not the full
// set: every perspective that was asked, by name, and under split dispatch
// with a cap at least the cap's count. A hive that selected three
// perspectives must reach unanimity on three -- holding it to five would make
// approve unreachable for the same reason the cap did.
func hasAllRequiredPerspectives(got map[Perspective]Verdict, cov reviewCoverage) bool {
	if !cov.met(got) {
		return false
	}
	for _, v := range got {
		if v != VerdictApprove {
			return false
		}
	}
	return true
}

// hasRequiredCoverage reports whether every perspective the head is owed has
// reported, whatever it said. hasAllRequiredPerspectives also needs each
// verdict to be approve; the paths that read a requires_human as advisory
// need only this half of it.
func hasRequiredCoverage(agg Aggregate, opts AggregateOptions) bool {
	return opts.coverageOf(agg).met(agg.Perspectives)
}

// incompleteForMissingCoverage is the verdict of a head that would resolve
// to an advisory approve but that a perspective it is owed never reported
// on: a reviewer kick that died, or a security review the relay did not
// record because a rate limit or a missing token kept it from reading
// (hivecommons/hive#16994). That perspective judged nothing,
// so the head is still under review, as on the all-approve path: incomplete,
// nobody is asked, and the planner re-asks only the missing perspectives
// under pending_ttl / max_redispatch. Once they report, the same reports
// resolve to the advisory approve.
func incompleteForMissingCoverage(agg Aggregate, opts AggregateOptions) Aggregate {
	agg.Verdict = VerdictIncomplete
	agg.MergeEligible = false
	agg.RequiresHuman = false
	agg.FixCycle = false
	agg.DecisionRequested = false
	agg.DecisionQuestion = ""
	agg.HumanSummaries = nil
	agg.Reasons = []string{incompleteCoverageReason(agg, opts)}
	return agg
}

// finalReviewSatisfied reports whether a head that would otherwise be
// approved has also passed the final review its set requires. A set without
// final_review is always satisfied. Coverage by name alone is not enough: a
// stray report for another perspective must never stand in for the final
// pass, which is the gate this check exists to make fail closed, including
// when max_perspectives_per_pr capped which perspectives were asked.
func finalReviewSatisfied(got map[Perspective]Verdict, set PerspectiveSet) bool {
	if !set.Known(PerspectiveFinalReview) {
		return true
	}
	return got[PerspectiveFinalReview] == VerdictApprove
}

func joinPerspectives(ps []Perspective) string {
	parts := make([]string, 0, len(ps))
	for _, p := range ps {
		parts = append(parts, string(p))
	}
	return strings.Join(parts, ", ")
}

func sortReasons(reasons []string) {
	sort.Strings(reasons)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func reviewKey(repo string, number int, headSHA, bodyDigest string) string {
	if strings.TrimSpace(bodyDigest) == "" {
		return fmt.Sprintf("%s#%d@%s", repo, number, headSHA)
	}
	return fmt.Sprintf("%s#%d@%s body:%s", repo, number, headSHA, bodyDigest)
}

// verdictStrictness orders verdicts for folding several reports on one
// perspective into the aggregate's per-perspective verdict: the strictest
// wins. Review heads' raw reports are folded this way only for display while
// the decision step is owed (hivecommons/hive#13542).
func verdictStrictness(v Verdict) int {
	switch v {
	case VerdictReject:
		return 4
	case VerdictRequiresHuman:
		return 3
	case VerdictChangesRequested:
		return 2
	case VerdictApprove:
		return 1
	default:
		return 0
	}
}

// setStrictestPerspectiveVerdict records v for p unless a stricter verdict
// for p is already recorded. With one report per perspective, the case for
// every hive without review_heads, it is a plain assignment.
func setStrictestPerspectiveVerdict(m map[Perspective]Verdict, p Perspective, v Verdict) {
	if cur, ok := m[p]; ok && verdictStrictness(cur) >= verdictStrictness(v) {
		return
	}
	m[p] = v
}

// recordAggregateHead notes which review head a report came from.
func recordAggregateHead(agg *Aggregate, r PerspectiveReport) {
	head := strings.TrimSpace(r.Head)
	if head == "" {
		return
	}
	if agg.Heads == nil {
		agg.Heads = map[Perspective][]string{}
	}
	for _, h := range agg.Heads[r.Perspective] {
		if h == head {
			return
		}
	}
	agg.Heads[r.Perspective] = append(agg.Heads[r.Perspective], head)
	sort.Strings(agg.Heads[r.Perspective])
}
