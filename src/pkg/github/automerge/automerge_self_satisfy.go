package automerge

// Prow merge-gate self-satisfaction (P0-1).
//
// On a Prow-managed repository Tide merges a PR only once it carries both the
// `lgtm` and `approved` labels from an account other than the PR's author. The
// hive can push the PR, make every required check green, and still leave it
// waiting for a person to add two labels: measured over two weeks (2026-12-06)
// the operator added 225 of 283 approval labels and performed 453 of 1,441
// merges, and five of eight sampled manual merges had zero failing checks and
// only `tide=pending` ("needs approved, lgtm"). Prow refuses `/lgtm` on a PR the
// same account pushed, so the labels cannot be relayed as comments; they have
// to be applied through the API.
//
// This pass does exactly one write: on a PR that is already green, conflict
// free and eligible it adds `lgtm` and `approved` through the normal
// label-write path. It NEVER merges — Tide does, with its own presubmits and
// merge commit. The
// PR must be the hive's own (`author/hive`), a trusted author's
// (`role/trusted`), or one a merge lane has admitted — the lane's recorded
// answer for exactly this head (its per-PR admission: a claim, a registry
// tier) or the lane author rule that trusts the author without reading the
// pull request (Engine.MergeLaneTrustsAuthor) — which is the author trust
// the board's rule derives; PRs by authors no lane has admitted keep
// waiting for a human review. A soak
// (governor.merge_gate_self_satisfy_soak) and a per-pass cap
// (governor.merge_gate_self_satisfy_max_per_pass) bound the pass, and the head
// that was labelled is remembered so a new push re-arms it only after the soak
// has elapsed for the new head.
//
// The labels stand for the hive's own approval, so the pass applies them only
// where that approval exists and Tide is what merges (hivecommons/hive#22476):
//   - the PR's stage is 080 awaiting-merge-admission, 095 pre-merge-soak or
//     100 merge-queue — the hive reviewed the current head, approved it and
//     found nothing left. 050/060 (review pending or gated), 070–074 (sent
//     back) and 090 (a person's merge) are never labelled. The one opt-in
//     exception is 050 review-pending: with
//     governor.merge_gate_self_satisfy_stage_050 on (default off) a trusted,
//     green, mergeable PR parked there is labelled under every other gate
//     here, so it no longer waits for a person's label round
//     (hivecommons/hive#24363);
//   - the repository's auto-merge is on and the PR carries no
//     needs-owner-merge label: a person's merge keeps a person's labels;
//   - the PR carries no size/xl or size/xxl label: an oversize change stays
//     a person's call even from a trusted lane (hivecommons/hive#24266);
//   - Tide reports a `tide` status on the head: a repository that merges
//     through GitHub's merge queue has no Tide waiting on the labels;
//   - nobody but the App removed `lgtm`/`approved` after the App applied them
//     on this head. That is read from the PR's label events, so it survives a
//     restart that clears the in-memory record of labelled heads.

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/askpolicy"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

const (
	// selfSatisfyLGTMLabel / selfSatisfyApprovedLabel are Prow's approve and
	// lgtm plugin labels: Tide requires both, from an account other than the
	// author, before it merges.
	selfSatisfyLGTMLabel      = "lgtm"
	selfSatisfyApprovedLabel  = "approved"
	selfSatisfyAuthorHive     = "author/hive"
	selfSatisfyRoleTrusted    = "role/trusted"
	selfSatisfyDoNotMergePref = "do-not-merge/"
)

// selfSatisfyOversizeLabel reports whether label is a size label at or above
// XL, compared case-insensitively so a repo's `size/XL` spelling matches.
// An XL/XXL change is a person's call even from a trusted lane
// (hivecommons/hive#24266).
func selfSatisfyOversizeLabel(label string) bool {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "size/xl", "size/xxl":
		return true
	}
	return false
}

// Defaults for a wired policy. The pass itself is off when no policy is
// installed (Options.SelfSatisfyPolicy nil), so existing engines and tests are
// unchanged; cmd/hive always installs the config-derived policy, which is on
// unless governor.merge_gate_self_satisfy_enabled is false or the soak is 0.
const (
	DefaultSelfSatisfySoak       = 15 * time.Minute
	DefaultSelfSatisfyMaxPerPass = 3
)

// SelfSatisfyPolicy is the live governor.merge_gate_self_satisfy_* policy.
// Enabled with a positive Soak turns the pass on; MaxPerPass <= 0 falls back
// to DefaultSelfSatisfyMaxPerPass.
type SelfSatisfyPolicy struct {
	Enabled    bool
	Soak       time.Duration
	MaxPerPass int
	// Stage050 is governor.merge_gate_self_satisfy_stage_050 (default off):
	// a PR at stage/050-review-pending is eligible too, under every other
	// gate the pass applies (hivecommons/hive#24363).
	Stage050 bool
	// Verdict resolves the recorded review aggregate for a PR head. When it
	// is installed, an aggregate that is complete, unanimous and
	// merge-eligible is the pass's approval evidence, so the labels follow
	// the verdict the swarm actually recorded instead of the stage label the
	// stage engine derived from that same verdict one step earlier. It
	// replaces only the review evidence: a stage that records a non-review
	// refusal (060 gated, 070-074 sent back, 085 parked, 090 a person's
	// merge) still blocks the write (selfSatisfyStageRefusesVerdict). nil
	// keeps the historical stage-label rule.
	Verdict SelfSatisfyVerdictFunc
}

// SelfSatisfyVerdict is the recorded review aggregate for one PR head, as
// the merge gates read it from review-verdicts.json
// (review.Artifact.HasAggregateApproval). It is the evidence the
// self-satisfy pass uses to authorise Prow's `lgtm` and `approved`.
type SelfSatisfyVerdict struct {
	// Found is true when the artifact holds an aggregate for the PR.
	Found bool
	// Approved is true only for a complete, unanimous, merge-eligible
	// aggregate on HeadSHA: every configured perspective reported and every
	// one of them is an approving verdict. It is the only state that may
	// authorise the labels.
	Approved bool
	// Verdict is the aggregate's normalized verdict: approve,
	// changes_requested, requires_human, reject or incomplete.
	Verdict string
	// HeadSHA is the head the aggregate judged. The pass refuses the labels
	// when it is not the PR's current head.
	HeadSHA string
	// RecordedAt is when the aggregate was last merged into the artifact.
	RecordedAt time.Time
	// Perspectives lists the per-perspective verdicts ("security=approve",
	// ...), sorted, so the audit trail can name what caused the labels.
	Perspectives []string
}

// SelfSatisfyVerdictFunc resolves the recorded aggregate for repo#number at
// head. bodyDigest is review.PullRequestBodyDigest of the PR's current title
// and body: the artifact can hold several aggregates for one head (one per
// body digest), and the one for the current body is the one that counts.
// ok is false when the artifact holds no verdict for the PR at all, in
// which case the pass keeps its historical stage-label rule. A read failure
// is reported the same way: refusing to label is always the safe direction.
type SelfSatisfyVerdictFunc func(repo string, number int, head, bodyDigest string) (SelfSatisfyVerdict, bool)

// NewSelfSatisfyVerdict turns a recorded aggregate into the pass's view of
// it. Approved is deliberately strict and independent of MergeEligible alone:
// a verdict of approve with a perspective that withheld approval (an
// advisory resolution of a requires_human), an open decision question, or an
// incomplete set never authorises the labels.
func NewSelfSatisfyVerdict(agg review.Aggregate) SelfSatisfyVerdict {
	agg = agg.Normalize()
	v := SelfSatisfyVerdict{
		Found:        true,
		Verdict:      string(agg.Verdict),
		HeadSHA:      strings.TrimSpace(agg.HeadSHA),
		RecordedAt:   agg.RecordedAt,
		Perspectives: perspectiveVerdictList(agg.Perspectives),
	}
	v.Approved = agg.Verdict == review.VerdictApprove &&
		agg.MergeEligible &&
		!agg.RequiresHuman &&
		!agg.DecisionRequested &&
		len(agg.Perspectives) > 0 &&
		unanimousApprove(agg.Perspectives)
	return v
}

// unanimousApprove reports whether every recorded perspective is approve.
func unanimousApprove(perspectives map[review.Perspective]review.Verdict) bool {
	for _, verdict := range perspectives {
		if verdict != review.VerdictApprove {
			return false
		}
	}
	return true
}

// perspectiveVerdictList renders the per-perspective verdicts as sorted
// "perspective=verdict" pairs for the audit line.
func perspectiveVerdictList(perspectives map[review.Perspective]review.Verdict) []string {
	if len(perspectives) == 0 {
		return nil
	}
	out := make([]string, 0, len(perspectives))
	for p, v := range perspectives {
		out = append(out, string(p)+"="+string(v))
	}
	sort.Strings(out)
	return out
}

func (p SelfSatisfyPolicy) effectiveMaxPerPass() int {
	if p.MaxPerPass > 0 {
		return p.MaxPerPass
	}
	return DefaultSelfSatisfyMaxPerPass
}

// SelfSatisfyEvent is the audit record for one PR the pass labelled.
type SelfSatisfyEvent struct {
	Repo    string
	Number  int
	HeadSHA string
	Author  string
	Labels  []string
	Soak    time.Duration
	// Stage is the PR's stage label when it was labelled, so the audit
	// trail tells an opt-in stage/050 write from an 080/095/100 one.
	Stage string
	// Evidence names what authorised the labels: "aggregate" when a recorded
	// review aggregate approved the head, "stage" when the pass fell back to
	// the stage label.
	Evidence string
	// Verdict, VerdictHead, VerdictRecordedAt and Perspectives name the
	// aggregate that caused the write, so the audit trail answers "which
	// verdict labelled this PR, for which head, on which perspectives, when
	// was it recorded". The recording time distinguishes two aggregates for
	// one head (a body edit re-dispatches a review without a push). Empty
	// when Evidence is "stage".
	Verdict           string
	VerdictHead       string
	VerdictRecordedAt time.Time
	Perspectives      []string
}

// SelfSatisfyResult summarises one pass.
type SelfSatisfyResult struct {
	Seen       int
	Applied    int
	Skipped    int
	AppliedPRs []SelfSatisfyEvent
}

// selfSatisfyFacts is everything the pure eligibility check needs. The pass
// builds it from the PR list for the cheap pre-filter and from a fresh PR read
// for the final decision.
type selfSatisfyFacts struct {
	State           string
	Draft           bool
	BaseRef         string
	DefaultBranch   string
	Labels          []string
	CreatedAt       time.Time
	HeadPushedAt    time.Time
	Now             time.Time
	Soak            time.Duration
	LastAppliedHead string
	HeadSHA         string
	MergeableState  string
	// Mergeable is GitHub's mergeable boolean: true means no conflicts.
	// The conflict test is this boolean, not mergeable_state == "clean":
	// on a protected Prow branch a green PR missing lgtm/approved reads
	// `blocked`, and one waiting only on Tide reads `unstable`.
	Mergeable *bool
	// RequireMergeable is set on the fresh-read decision, where GitHub has
	// computed mergeability: the boolean must be true and the state must be
	// one of clean/unstable/blocked.
	RequireMergeable bool
	// AllowReviewPending admits stage/050-review-pending alongside
	// 080/095/100 (governor.merge_gate_self_satisfy_stage_050).
	AllowReviewPending bool
	// Verdict is the recorded aggregate for the PR. VerdictResolved is true
	// when a resolver is installed and returned a verdict for this PR; the
	// pass then decides the approval question from it instead of the stage
	// label.
	Verdict         SelfSatisfyVerdict
	VerdictResolved bool
	// LaneTakesAuthor: a merge lane admitted the PR's author for exactly
	// this head — the lane's own recorded answer (stagelabels.Record.
	// LaneAcceptsAuthor, noted when its per-PR admission accepted the author
	// of this head) or the lane author rule that trusts the author without
	// reading the pull request (Engine.MergeLaneTrustsAuthor). That is the
	// same author trust the board's rule derives, so a PR the swarm approved
	// is not left waiting for a person's labels while its row reads "In the
	// merge queue" (hivecommons/hive#28600). The repo-scoped
	// Engine.MergeLaneTakesAuthor is deliberately not read here: it counts
	// every author on a repository the contributor lane serves, wider than
	// the board's rule, so an author that lane's per-PR admission refuses
	// would be labelled while their row asks a person.
	LaneTakesAuthor bool
	// BlockedOn is the pull request this one waits on ("#N"), read from the
	// blocked sweep's memory of the PR's blocked-on markers — the same place
	// the board's row reads — so a head whose row says "it waits on #N" is
	// not labelled. Empty when nothing holds the PR on another one.
	BlockedOn string
}

// selfSatisfyAuthorEligible reports whether the rule the pass asks counts
// the PR's author as trusted: the hive's own, a trusted author's, or one a
// merge lane admitted (see LaneTakesAuthor). It is the author fact
// selfSatisfyAskFacts states, read as a boolean, so the eligibility check
// and the rule's ask are one encoding and cannot drift apart.
func selfSatisfyAuthorEligible(f selfSatisfyFacts) bool {
	return selfSatisfyAskFacts(f).Author != askpolicy.TrustUntrusted
}

// selfSatisfyAskFacts states a candidate the pass has verified — open,
// soaked, mergeable, its checks green — as the rule's facts, so the pass asks
// the same question the board's row asks (askpolicy.MergeReady,
// hivecommons/hive#28600): the author trust the board derives (the hive's
// own, a trusted author, a lane that admitted the author), the review
// evidence decided by the pass's own gates (a recorded aggregate that
// approves the current head, or the stage engine's own "reviewed, approved,
// merge-eligible" label — the same two rules selfSatisfySkipReason applies),
// the head's mechanical state, and a Depends-on hold read from the same
// blocked-sweep memory the row reads. The pass calls it only after the head's
// checks were read green, so CI is stated as green; a fact the pass cannot
// read is left zero, which never makes a head ready.
func selfSatisfyAskFacts(f selfSatisfyFacts) askpolicy.Facts {
	out := askpolicy.Facts{Kind: askpolicy.KindPR, Draft: f.Draft, CI: askpolicy.CIGreen, BlockedOn: f.BlockedOn}
	switch {
	case hasLabel(f.Labels, selfSatisfyAuthorHive):
		out.Author = askpolicy.TrustHive
	case hasLabel(f.Labels, selfSatisfyRoleTrusted), f.LaneTakesAuthor:
		out.Author = askpolicy.TrustTrusted
	default:
		out.Author = askpolicy.TrustUntrusted
	}
	// The review evidence is the decision selfSatisfySkipReason makes: a
	// recorded aggregate decides when there is one (an approving verdict on
	// this head in a stage that records no refusal of its own), else the
	// stage label rule. Stating it through the same functions keeps the
	// facts and the gate one encoding.
	if reason, resolved := selfSatisfyVerdictSkipReason(f); resolved {
		out.ReviewFinished = reason == "" && selfSatisfyStageRefusesVerdict(f.Labels) == ""
	} else {
		out.ReviewFinished = selfSatisfyStageSkipReason(f.Labels, f.AllowReviewPending) == ""
	}
	state := strings.ToLower(strings.TrimSpace(f.MergeableState))
	out.Conflicting = (f.Mergeable != nil && !*f.Mergeable) || state == "dirty"
	out.BehindBase = state == "behind"
	return out
}

// selfSatisfyBlockedOnFact folds the blocked sweep's reason for a PR —
// "blocked on owner/repo#N", the string BlockedOnSeenReason answers — into
// the rule's BlockedOn fact ("#N"), the same spelling the board's row states.
// Anything else (including "") states nothing.
func selfSatisfyBlockedOnFact(reason string) string {
	rest, ok := strings.CutPrefix(strings.TrimSpace(reason), "blocked on ")
	if !ok {
		return ""
	}
	if i := strings.LastIndex(rest, "#"); i >= 0 && i+1 < len(rest) {
		if _, err := strconv.Atoi(rest[i+1:]); err == nil {
			return rest[i:]
		}
	}
	return ""
}

// laneAdmittedAuthor reports whether a merge lane admitted the PR's author
// for exactly this head, mirroring the derivation the board's rule reads
// (stageTrackerAskFacts): the lanes' recorded per-head answer
// (stagelabels.Record.LaneAcceptsAuthor, noted when a lane's per-PR
// admission — a claim, a registry tier — accepted the author of this head)
// or the lane author rule that trusts an author without reading the pull
// request (MergeLaneTrustsAuthor, whose registry-tier and trusted-author
// checks name who may be admitted). The repo-scoped MergeLaneTakesAuthor is
// deliberately not read: it counts every author on a repository the
// contributor lane serves, so on a Tide-gated repository an author that
// lane's per-PR admission refuses (an unregistered first-time contributor,
// the author class the lane explicitly refuses) would get `lgtm`+`approved`
// on model review alone while their row asks a person
// (hivecommons/hive#28600).
func (c *Engine) laneAdmittedAuthor(owner, repo string, number int, head, author string) bool {
	if head != "" {
		if store := c.stageStoreOrShared(); store != nil {
			if rec, ok := store.Get(stageKey(owner, repo, number)); ok && rec.LaneAcceptsAuthor(head, c.clock()) {
				return true
			}
		}
	}
	// The lane author rule's trusted-author clause reads the write
	// permission the hive client already knows (KnownReviewRepoWriter, the
	// same reader the board's wiring passes); the engine reaches it through
	// its transport, which is that client in production. A transport without
	// the method leaves the clause off: the per-head and registry-tier paths
	// still admit, and the pass refuses more, never less.
	var knownWriter func(repo, login string) bool
	if kw, ok := c.transport.(interface{ KnownReviewRepoWriter(repo, login string) bool }); ok {
		knownWriter = kw.KnownReviewRepoWriter
	}
	return c.MergeLaneTrustsAuthor(owner+"/"+repo, author, knownWriter)
}

// selfSatisfyExcludedLabel returns the first label that forbids the pass, or
// "" when none does.
func selfSatisfyExcludedLabel(labels []string) string {
	for _, label := range labels {
		name := strings.ToLower(strings.TrimSpace(label))
		switch {
		case name == "":
			continue
		case selfSatisfyOversizeLabel(label):
			return label
		case strings.HasPrefix(name, selfSatisfyDoNotMergePref):
			return label
		case name == "hold", name == "needs-human",
			name == strings.ToLower(hgithub.HumanMergePathLabel),
			name == strings.ToLower(stagelabels.NeedsDecision.Label()),
			name == strings.ToLower(stagelabels.IssueNeedsDecision.Label()),
			name == "wip", name == "work-in-progress", name == "work in progress",
			strings.HasPrefix(name, "wip:"), strings.HasPrefix(name, "wip "):
			return label
		}
	}
	return ""
}

// selfSatisfyStageSkipReason returns "" when the PR's stage means the hive
// reviewed and approved its current head and nothing but the merge is left:
// 080 awaiting-merge-admission, 095 pre-merge-soak or 100 merge-queue. Any
// other stage (none yet, review pending or gated 050/060, sent back 070 to
// 074, parked 085 or a person's merge 090) is a skip, except 050
// when allowReviewPending is set (governor.merge_gate_self_satisfy_stage_050,
// hivecommons/hive#24363).
func selfSatisfyStageSkipReason(labels []string, allowReviewPending bool) string {
	switch stage := stagelabels.Current(labels); stage {
	case stagelabels.AwaitingMergeAdmission, stagelabels.PreMergeSoak, stagelabels.MergeQueue:
		return ""
	case stagelabels.ReviewPending:
		if allowReviewPending {
			return ""
		}
		return "stage:" + stage.Label()
	case stagelabels.None:
		return "stage:none"
	default:
		return "stage:" + stage.Label()
	}
}

// selfSatisfyVerdictSkipReason decides the approval question from the
// recorded aggregate. resolved is false when there is no verdict to judge (no
// resolver, or none stored for the PR), so the caller falls back to the stage
// label. When a verdict is present it is the only evidence that may authorise
// the labels, and every non-approving or off-head verdict is a refusal:
//   - an aggregate for a head the PR has since moved past (stale-head),
//   - a perspective set that is incomplete (verdict incomplete),
//   - any perspective that withheld approval (requires_human,
//     changes_requested, reject), or an advisory resolution that left the
//     aggregate approve without unanimity.
func selfSatisfyVerdictSkipReason(f selfSatisfyFacts) (reason string, resolved bool) {
	if !f.VerdictResolved {
		return "", false
	}
	v := f.Verdict
	if strings.TrimSpace(v.HeadSHA) == "" || !review.SameHeadSHA(v.HeadSHA, f.HeadSHA) {
		return "verdict:stale-head", true
	}
	if !v.Approved {
		switch verdict := strings.TrimSpace(v.Verdict); verdict {
		case "", string(review.VerdictApprove):
			return "verdict:not-unanimous", true
		default:
			return "verdict:" + verdict, true
		}
	}
	return "", true
}

// selfSatisfyStageRefusesVerdict is the part of the stage rule an approving
// aggregate may NOT override. The aggregate replaces only the review
// evidence, so it admits the stages where the review is the open question:
// none yet (a person's PR the write-back gate left unlabelled), 050
// review-pending, and the already-approved 080/095/100. Every other stage
// records a refusal the swarm's verdict does not answer, and keeps blocking
// the write exactly as before: 060 reviewed-but-gated, 070 to 074 sent back
// to an author, 085 parked on a decision, 090 a person's merge. A verdict
// recorded for the head says the code was approved; it does not say the
// gate, the hold, the owed decision or the trust rule has been satisfied.
func selfSatisfyStageRefusesVerdict(labels []string) string {
	switch stage := stagelabels.Current(labels); stage {
	case stagelabels.None, stagelabels.ReviewPending,
		stagelabels.AwaitingMergeAdmission, stagelabels.PreMergeSoak, stagelabels.MergeQueue:
		return ""
	default:
		return "stage:" + stage.Label()
	}
}

// selfSatisfySkipReason returns why the PR must not be labelled this pass, or
// "" when it is eligible. CI and the changed-file ADOPTERS guard are evaluated
// by the caller only after this cheap check.
func selfSatisfySkipReason(f selfSatisfyFacts) string {
	if !strings.EqualFold(strings.TrimSpace(f.State), "open") {
		return "not-open"
	}
	if f.Draft {
		return "draft"
	}
	base := strings.TrimSpace(f.BaseRef)
	if base == "" {
		return "missing-base"
	}
	// When the default branch is unknown the caller has only the list payload;
	// it re-checks on the fresh read, which carries base.repo.default_branch.
	if d := strings.TrimSpace(f.DefaultBranch); d != "" && !strings.EqualFold(base, d) {
		return "not-default-branch"
	}
	if !selfSatisfyAuthorEligible(f) {
		return "untrusted-author"
	}
	if label := selfSatisfyExcludedLabel(f.Labels); label != "" {
		return "label:" + strings.ToLower(label)
	}
	// A recorded aggregate decides the approval question when there is one:
	// an approving verdict is the evidence, and a non-approving verdict is a
	// refusal even where the stage label would once have admitted the PR. It
	// answers only the review question, though: a stage that records a
	// non-review refusal (gated, sent back, parked, a person's merge) keeps
	// blocking the write. A PR the artifact holds no verdict for keeps the
	// historical stage rule.
	if reason, resolved := selfSatisfyVerdictSkipReason(f); resolved {
		if reason != "" {
			return reason
		}
		if reason := selfSatisfyStageRefusesVerdict(f.Labels); reason != "" {
			return reason
		}
	} else if reason := selfSatisfyStageSkipReason(f.Labels, f.AllowReviewPending); reason != "" {
		return reason
	}
	if hasLabel(f.Labels, selfSatisfyLGTMLabel) && hasLabel(f.Labels, selfSatisfyApprovedLabel) {
		return "already-satisfied"
	}
	if f.LastAppliedHead != "" && strings.EqualFold(f.LastAppliedHead, f.HeadSHA) {
		return "applied-for-head"
	}
	soak := f.Soak
	if soak <= 0 {
		soak = DefaultSelfSatisfySoak
	}
	if !f.CreatedAt.IsZero() && f.Now.Sub(f.CreatedAt) < soak {
		return "soaking"
	}
	if !f.HeadPushedAt.IsZero() && f.Now.Sub(f.HeadPushedAt) < soak {
		return "head-soaking"
	}
	// A green protected-branch PR missing lgtm/approved is `blocked`; one
	// waiting only on Tide is `unstable`. Neither is a conflict, so the
	// conflict test is the mergeable boolean plus the states GitHub uses for
	// "cannot merge as-is" (dirty/behind/unknown).
	if f.Mergeable != nil && !*f.Mergeable {
		return "not-mergeable"
	}
	switch state := strings.ToLower(strings.TrimSpace(f.MergeableState)); state {
	case "dirty", "behind", "unknown":
		return "not-mergeable"
	}
	if f.RequireMergeable {
		if f.Mergeable == nil || !*f.Mergeable {
			return "not-mergeable"
		}
		switch strings.ToLower(strings.TrimSpace(f.MergeableState)) {
		case "clean", "unstable", "blocked":
		default:
			return "not-mergeable"
		}
	}
	return ""
}

// selfSatisfyReasonTrainInLine is the skip reason of a pull request that is
// in line for a merge train.
const selfSatisfyReasonTrainInLine = "train-pr:in-line"

// selfSatisfyRoutineSkipReasons are the skip reasons that say "not a
// candidate" rather than "a candidate the pass declined": a PR that is
// closed, a draft, on a side branch, untrusted, already labelled or already
// labelled for this head is parked for reasons an operator already
// understands, so those skips stay DEBUG-only. Every other reason — a stage
// the pass does not cover (including stage/050 with the knob off), the soak,
// mergeability, CI, Tide, a taken-back label, an ADOPTERS change, a sentinel
// alert, a writeback refusal — happens to a PR that otherwise looks
// eligible, and an operator who enabled the knob needs to see it
// (hivecommons/hive#24861).
func selfSatisfySkipReasonRecordable(reason string) bool {
	switch reason {
	case "not-open", "draft", "missing-base", "not-default-branch",
		"untrusted-author", "already-satisfied", "applied-for-head":
		return false
	}
	return true
}

// noteSelfSatisfySkip logs at INFO, once per PR head and reason, why the
// pass declined a PR that otherwise looks eligible. The mark lives in the
// shared sweep memory, so the one-shot sweep engine and the long-lived loop
// agree on what was already reported, and a new push re-arms it.
func (c *Engine) noteSelfSatisfySkip(displayRepo, owner, repo string, number int, head, reason string) {
	if !selfSatisfySkipReasonRecordable(reason) {
		return
	}
	key := "self-satisfy:" + selfSatisfyKey(owner, repo, number) + "@" + strings.ToLower(strings.TrimSpace(head)) + ":" + reason
	if !c.memory().markHoldLogged(key, c.clock()) {
		return
	}
	c.info("self-satisfy merge gate skipped PR", "repo", displayRepo, "pr", number, "head", head, "reason", reason)
}

// selfSatisfyPolicy returns the installed policy (zero = off).
func (c *Engine) selfSatisfyPolicy() SelfSatisfyPolicy {
	if c == nil || c.selfSatisfyPolicyFn == nil {
		return SelfSatisfyPolicy{}
	}
	return c.selfSatisfyPolicyFn()
}

// oneRuleSettings is the rule's settings as the board reads them
// (Options.OneRuleSettings, wired from config.Decisions.OneRuleSettings); an
// engine without the hook asks under askpolicy.DefaultSettings, which is
// what an unconfigured DecisionsConfig resolves to as well.
func (c *Engine) oneRuleSettings() askpolicy.Settings {
	if c == nil || c.oneRuleSettingsFn == nil {
		return askpolicy.DefaultSettings()
	}
	return c.oneRuleSettingsFn()
}

func (c *Engine) selfSatisfyLastApplied(owner, repo string, number int) string {
	key := selfSatisfyKey(owner, repo, number)
	c.selfSatisfyMu.Lock()
	defer c.selfSatisfyMu.Unlock()
	return c.selfSatisfyApplied[key]
}

func (c *Engine) recordSelfSatisfyApplied(owner, repo string, number int, head string) {
	key := selfSatisfyKey(owner, repo, number)
	c.selfSatisfyMu.Lock()
	defer c.selfSatisfyMu.Unlock()
	if c.selfSatisfyApplied == nil {
		c.selfSatisfyApplied = make(map[string]string)
	}
	c.selfSatisfyApplied[key] = strings.ToLower(strings.TrimSpace(head))
}

func selfSatisfyKey(owner, repo string, number int) string {
	return owner + "/" + repo + "#" + strconv.Itoa(number)
}

// selfSatisfyLabelWriter is the normal label-write path (*hgithub.Client
// AddLabels). It applies the change-request/sentinel gate, the mutation
// boundary and the forge write-through. Without it the pass falls back to the
// raw client so a fake transport can still be exercised.
type selfSatisfyLabelWriter interface {
	AddLabels(ctx context.Context, repo string, number int, labels []string) error
}

func (c *Engine) selfSatisfyWriteLabels(ctx context.Context, owner, repo string, number int, labels []string) error {
	if lw, ok := c.transport.(selfSatisfyLabelWriter); ok {
		return lw.AddLabels(ctx, owner+"/"+repo, number, labels) // writeback:gated - AddLabels applies the approval/writeback gates
	}
	_, _, err := c.gh.Issues.AddLabelsToIssue(ctx, owner, repo, number, labels) // writeback:gated - writebackAllowed ran immediately before this call
	return err
}

// protectedSelfSatisfyRepo reports whether the pass must never touch the
// repository: llm-d repos are explicitly out of scope.
func protectedSelfSatisfyRepo(owner string) bool {
	switch strings.ToLower(strings.TrimSpace(owner)) {
	case "llm-d", "llm-d-incubation":
		return true
	}
	return false
}

// selfSatisfyAdoptersPR reports whether the PR changes ADOPTERS.md/.MD: those
// stay a person's decision and are never self-approved.
func (c *Engine) selfSatisfyAdoptersPR(ctx context.Context, owner, repo string, pr *gh.PullRequest) (bool, error) {
	files, err := hgithub.ListPRChangedFiles(ctx, c.gh, owner, repo, pr)
	if err != nil {
		return false, err
	}
	return len(adoptersFiles(files)) > 0, nil
}

// noteAdoptersMergeKind records that the head's ADOPTERS change is a person's
// to approve, so the row can ask for it by name (hivecommons/hive#27747).
// Only where Tide gates the merge: elsewhere nothing waits on those labels.
func (c *Engine) noteAdoptersMergeKind(ctx context.Context, owner, repo string, number int, head string) {
	store, key := c.stageStoreOrShared(), stageKey(owner, repo, number)
	if store == nil {
		return
	}
	kind := string(askpolicy.MergeKindAdoptersFile)
	if rec, ok := store.Get(key); !ok || rec.MergeKindFor(head) == kind {
		return
	}
	if tide, err := c.selfSatisfyTideGates(ctx, owner, repo, head); err != nil || !tide {
		return
	}
	store.SetMergeKind(key, head, kind)
}

// selfSatisfyTideGates reports whether Tide reports a status on headSHA. Tide
// posts its `tide` context on every PR it considers, so its absence means the
// repository merges some other way (GitHub's merge queue, a person) and
// lgtm/approved labels would be read as approvals nobody gave.
func (c *Engine) selfSatisfyTideGates(ctx context.Context, owner, repo, headSHA string) (bool, error) {
	opts := &gh.ListOptions{PerPage: 100}
	for {
		combined, resp, err := c.gh.Repositories.GetCombinedStatus(ctx, owner, repo, headSHA, opts)
		if err != nil {
			return false, err
		}
		for _, st := range combined.Statuses {
			if st != nil && strings.EqualFold(strings.TrimSpace(st.GetContext()), prowTideContext) {
				return true, nil
			}
		}
		if resp == nil || resp.NextPage == 0 {
			return false, nil
		}
		opts.Page = resp.NextPage
	}
}

// selfSatisfyLabelsRemovedSince reports whether an account other than the App
// removed `lgtm` or `approved` after the App applied one of them at or after
// headPushedAt, i.e. on the current head. A person (or a bot such as Prow's
// lgtm-stale check) taking back the pass's labels on this head is final for
// the head; a new push re-arms the pass.
func (c *Engine) selfSatisfyLabelsRemovedSince(ctx context.Context, owner, repo string, number int, headPushedAt time.Time) (bool, error) {
	app := strings.TrimSpace(c.transport.AppBotLogin())
	if app == "" {
		return false, nil
	}
	var appliedAt time.Time
	var removals []time.Time
	opts := &gh.ListOptions{PerPage: 100}
	for {
		page, resp, err := c.gh.Issues.ListIssueEvents(ctx, owner, repo, number, opts)
		if err != nil {
			return false, err
		}
		for _, event := range page {
			if event == nil {
				continue
			}
			name := event.GetLabel().GetName()
			if !strings.EqualFold(name, selfSatisfyLGTMLabel) && !strings.EqualFold(name, selfSatisfyApprovedLabel) {
				continue
			}
			at := event.GetCreatedAt().Time
			byApp := strings.EqualFold(hgithub.SafeGetLogin(event.GetActor()), app)
			switch event.GetEvent() {
			case "labeled":
				if byApp && !at.Before(headPushedAt) && at.After(appliedAt) {
					appliedAt = at
				}
			case "unlabeled":
				if !byApp {
					removals = append(removals, at)
				}
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	if appliedAt.IsZero() {
		return false, nil
	}
	for _, at := range removals {
		if at.After(appliedAt) {
			return true, nil
		}
	}
	return false, nil
}

// SweepSelfSatisfyMergeGate is the reconciler pass: for every watched repo it
// finds open, green, clean, soaked, hive-owned or trusted PRs that are missing
// Prow's `lgtm`+`approved`, and applies the two labels through the normal
// label-write path. It never merges.
func (c *Engine) SweepSelfSatisfyMergeGate(ctx context.Context, opts AutoMergeSweepOptions) (*SelfSatisfyResult, error) {
	result := &SelfSatisfyResult{}
	if !c.ready() {
		return result, hgithub.ErrNoGitHubClient
	}
	policy := c.selfSatisfyPolicy()
	if !policy.Enabled || policy.Soak <= 0 {
		return result, nil
	}
	maxPerPass := policy.effectiveMaxPerPass()
	labels := []string{selfSatisfyLGTMLabel, selfSatisfyApprovedLabel}
	// swept / repoSkips feed the per-pass INFO line: the pass names the repos
	// it swept and the watched repos it declined to sweep, so an operator can
	// see a knob enabled on a hive that does not watch the target repository
	// (hivecommons/hive#24861).
	var swept []string
	var repoSkips []string
	for _, displayRepo := range c.activeRepos() {
		if result.Applied >= maxPerPass {
			break
		}
		owner, repo := c.transport.SplitRepo(displayRepo)
		if protectedSelfSatisfyRepo(owner) {
			c.debug("self-satisfy merge gate skipped repo", "repo", displayRepo, "reason", "protected-repo")
			repoSkips = append(repoSkips, displayRepo+":protected-repo")
			continue
		}
		if !c.repoAutoMergeAllowed(displayRepo) {
			// A person merges every PR here: the labels would stand for an
			// approval only that person can give.
			c.debug("self-satisfy merge gate skipped repo", "repo", displayRepo, "reason", "auto-merge-off")
			repoSkips = append(repoSkips, displayRepo+":auto-merge-off")
			continue
		}
		prs, skipReason, err := c.openPullRequests(ctx, owner, repo, opts.Targets)
		if err != nil {
			c.warn("self-satisfy merge gate could not list PRs", "repo", displayRepo, "error", err)
			continue
		}
		if skipReason != "" {
			c.debug("self-satisfy merge gate skipped repo", "repo", displayRepo, "reason", skipReason)
			repoSkips = append(repoSkips, displayRepo+":"+skipReason)
			continue
		}
		swept = append(swept, displayRepo)
		for _, listed := range prs {
			if result.Applied >= maxPerPass {
				break
			}
			if listed == nil {
				continue
			}
			result.Seen++
			number := listed.GetNumber()
			// The author trust the board's rule derives for this head: a
			// merge lane's own answer for exactly this head (its per-PR
			// admission — a claim, a registry tier), or the lane author rule
			// that trusts the author without reading the pull request. The
			// repo-scoped "a lane serves this repository" answer is wider
			// than the board's, so an author no lane has admitted keeps
			// waiting for a person (hivecommons/hive#28600).
			laneTakesAuthor := c.laneAdmittedAuthor(owner, repo, number, strings.TrimSpace(listed.GetHead().GetSHA()), hgithub.SafeGetLogin(listed.GetUser()))
			// A Depends-on hold, from the same blocked-sweep memory the
			// board's row reads: a head whose row says "it waits on #N" asks
			// the rule for that wait, so it is not labelled.
			blockedOn := selfSatisfyBlockedOnFact(hgithub.BlockedOnSeenReason(displayRepo, number))
			// Cheap pre-filter on the list payload; a fresh read follows for
			// every candidate that survives it.
			pre := selfSatisfyFacts{
				State:              listed.GetState(),
				Draft:              listed.GetDraft(),
				BaseRef:            listed.GetBase().GetRef(),
				Labels:             labelNames(listed.Labels),
				CreatedAt:          listed.GetCreatedAt().Time,
				HeadPushedAt:       listed.GetUpdatedAt().Time,
				Now:                c.now(),
				Soak:               policy.Soak,
				HeadSHA:            listed.GetHead().GetSHA(),
				LastAppliedHead:    c.selfSatisfyLastApplied(owner, repo, number),
				AllowReviewPending: policy.Stage050,
				LaneTakesAuthor:    laneTakesAuthor,
				BlockedOn:          blockedOn,
			}
			if d := listed.GetBase().GetRepo().GetDefaultBranch(); d != "" {
				pre.DefaultBranch = d
			}
			// The aggregate decides the approval question when the artifact
			// holds one, so the cheap pre-filter must see it too: otherwise
			// an App PR parked at review-pending is skipped before the fresh
			// read can consult its approving verdict.
			if policy.Verdict != nil {
				if v, ok := policy.Verdict(displayRepo, number, pre.HeadSHA, review.PullRequestBodyDigest(listed.GetTitle(), listed.GetBody())); ok {
					pre.Verdict, pre.VerdictResolved = v, true
				}
			}
			if reason := selfSatisfySkipReason(pre); reason != "" {
				result.Skipped++
				c.noteSelfSatisfySkip(displayRepo, owner, repo, number, pre.HeadSHA, reason)
				continue
			}
			// An open train pull request is being tested on this base. The
			// labels would have Tide merge this pull request within the
			// minute, and any merge on the base throws the train away, so the
			// pass waits for the train like the merge lanes do
			// (hivecommons/hive#27654). One that shares nothing with the
			// train lands beside it.
			if hold := c.trainPRBaseHoldReason(owner, repo, pre.BaseRef); hold != "" &&
				!c.trainPRLandsBeside(ctx, nil, owner, repo, c.trainPRSessionFor(trainPRSessionKey(owner, repo, pre.BaseRef)), listed) {
				result.Skipped++
				c.noteSelfSatisfySkip(displayRepo, owner, repo, number, pre.HeadSHA, hold)
				continue
			}
			// A pull request in line for a merge train (it wears the hive's
			// hold label) is the hive's to land: it is not handed to Tide,
			// with a train open or not. A pull request the hive did not put
			// in line keeps this path (hivecommons/hive#27720), and so does
			// one that found no partner in partner_wait.
			if hasLabel(pre.Labels, hgithub.TrainTideHoldLabel) && c.trainPRLandsBase(owner, repo, pre.BaseRef) &&
				!c.trainLineOver(owner, repo, number, pre.HeadSHA) {
				result.Skipped++
				c.noteSelfSatisfySkip(displayRepo, owner, repo, number, pre.HeadSHA, selfSatisfyReasonTrainInLine)
				continue
			}
			pr, _, err := c.gh.PullRequests.Get(ctx, owner, repo, number)
			if err != nil {
				c.warn("self-satisfy merge gate could not read PR", "repo", displayRepo, "pr", number, "error", err)
				result.Skipped++
				continue
			}
			head := strings.TrimSpace(pr.GetHead().GetSHA())
			if head == "" || !strings.EqualFold(head, strings.TrimSpace(listed.GetHead().GetSHA())) {
				// The head moved between the list and the read: re-evaluate on
				// the next pass, never label a head this pass did not inspect.
				result.Skipped++
				continue
			}
			facts := selfSatisfyFacts{
				State:              pr.GetState(),
				Draft:              pr.GetDraft(),
				BaseRef:            pr.GetBase().GetRef(),
				DefaultBranch:      pr.GetBase().GetRepo().GetDefaultBranch(),
				Labels:             labelNames(pr.Labels),
				CreatedAt:          pr.GetCreatedAt().Time,
				HeadPushedAt:       c.headPushedAt(ctx, owner, repo, number, head, pr),
				Now:                c.now(),
				Soak:               policy.Soak,
				HeadSHA:            head,
				LastAppliedHead:    c.selfSatisfyLastApplied(owner, repo, number),
				MergeableState:     pr.GetMergeableState(),
				Mergeable:          pr.Mergeable,
				RequireMergeable:   true,
				AllowReviewPending: policy.Stage050,
				LaneTakesAuthor:    laneTakesAuthor,
				BlockedOn:          blockedOn,
			}
			if policy.Verdict != nil {
				if v, ok := policy.Verdict(displayRepo, number, head, review.PullRequestBodyDigest(pr.GetTitle(), pr.GetBody())); ok {
					facts.Verdict, facts.VerdictResolved = v, true
				}
			}
			if facts.DefaultBranch == "" {
				result.Skipped++
				c.noteSelfSatisfySkip(displayRepo, owner, repo, number, head, "missing-default-branch")
				continue
			}
			if reason := selfSatisfySkipReason(facts); reason != "" {
				result.Skipped++
				c.noteSelfSatisfySkip(displayRepo, owner, repo, number, head, reason)
				continue
			}
			if c.sentinelLabelPresent(facts.Labels) {
				// The sentinel alert label blocks Hive approval by design
				// (the label gate would refuse the write); skip quietly
				// rather than attempt and fail the write every pass.
				result.Skipped++
				c.noteSelfSatisfySkip(displayRepo, owner, repo, number, head, "sentinel-alert-label")
				continue
			}
			adopters, err := c.selfSatisfyAdoptersPR(ctx, owner, repo, pr)
			if err != nil {
				c.warn("self-satisfy merge gate could not list PR files", "repo", displayRepo, "pr", number, "error", err)
				result.Skipped++
				continue
			}
			if adopters {
				result.Skipped++
				c.noteSelfSatisfySkip(displayRepo, owner, repo, number, head, "adopters-change")
				c.noteAdoptersMergeKind(ctx, owner, repo, number, head)
				continue
			}
			st, _, err := c.commitCIForPRSkipping(ctx, owner, repo, facts.BaseRef, head, number, facts.HeadPushedAt, nil, nil)
			if err != nil {
				c.warn("self-satisfy merge gate could not read CI", "repo", displayRepo, "pr", number, "head", head, "error", err)
				result.Skipped++
				continue
			}
			if !st.Green || st.Evidence == 0 || len(st.MissingRequired) > 0 {
				result.Skipped++
				c.noteSelfSatisfySkip(displayRepo, owner, repo, number, head, "ci-not-green")
				continue
			}
			// The one ready decision the board's row reads
			// (hivecommons/hive#28600): the pass states the facts it has
			// verified and asks the same rule under the same configured
			// settings the board reads (Options.OneRuleSettings), so a head
			// whose row reads "In the merge queue: it is ready" is labelled
			// and one the rule asks a person about — an author it cannot
			// place, a head that waits on another pull request — is not.
			// Called only here, after the head's checks were read green
			// above.
			if !c.oneRuleSettings().MergeReady(selfSatisfyAskFacts(facts), nil) {
				result.Skipped++
				c.noteSelfSatisfySkip(displayRepo, owner, repo, number, head, "not-ready")
				continue
			}
			tide, err := c.selfSatisfyTideGates(ctx, owner, repo, head)
			if err != nil {
				c.warn("self-satisfy merge gate could not read commit statuses", "repo", displayRepo, "pr", number, "head", head, "error", err)
				result.Skipped++
				continue
			}
			if !tide {
				c.debug("self-satisfy merge gate skipped PR", "repo", displayRepo, "pr", number, "head", head, "reason", "no-tide-status")
				result.Skipped++
				c.noteSelfSatisfySkip(displayRepo, owner, repo, number, head, "no-tide-status")
				continue
			}
			// lgtm + approved hands the merge to Tide: the same CI-awareness
			// gate every Hive lane applies at its merge step runs first.
			if reason, err := c.ciAwarenessMergeGate(ctx, owner, repo, pr, head); reason != "" || err != nil {
				c.debug("self-satisfy merge gate skipped PR", "repo", displayRepo, "pr", number, "head", head, "reason", reason, "error", err)
				result.Skipped++
				if reason != "" {
					c.noteSelfSatisfySkip(displayRepo, owner, repo, number, head, reason)
				}
				continue
			}
			// Nor is a workflow edit handed to Tide before an owner approved
			// this head: the labels would merge it.
			if reason, err := c.workflowFenceGate(ctx, displayRepo, owner, repo, pr, head); reason != "" || err != nil {
				c.debug("self-satisfy merge gate skipped PR", "repo", displayRepo, "pr", number, "head", head, "reason", reason, "error", err)
				result.Skipped++
				if reason != "" {
					c.noteSelfSatisfySkip(displayRepo, owner, repo, number, head, reason)
				}
				continue
			}
			removed, err := c.selfSatisfyLabelsRemovedSince(ctx, owner, repo, number, facts.HeadPushedAt)
			if err != nil {
				c.warn("self-satisfy merge gate could not read label events", "repo", displayRepo, "pr", number, "head", head, "error", err)
				result.Skipped++
				continue
			}
			if removed {
				c.debug("self-satisfy merge gate skipped PR", "repo", displayRepo, "pr", number, "head", head, "reason", "labels-removed-on-head")
				c.recordSelfSatisfyApplied(owner, repo, number, head)
				result.Skipped++
				c.noteSelfSatisfySkip(displayRepo, owner, repo, number, head, "labels-removed-on-head")
				continue
			}
			item := writeback.Item{Number: number, IsPR: true, Author: hgithub.SafeGetLogin(pr.GetUser()), Labels: facts.Labels, CreatedAt: facts.CreatedAt, HiveAuthored: hasLabel(facts.Labels, selfSatisfyAuthorHive)}
			if d := c.writebackAllowed(displayRepo, item, writeback.KindSelfSatisfyApproval, "apply lgtm, approved"); !d.Allowed {
				result.Skipped++
				c.noteSelfSatisfySkip(displayRepo, owner, repo, number, head, "writeback:"+d.Reason)
				continue
			}
			// Ready. Where trains land the base it stands in line for one;
			// the labels would have Tide merge it alone
			// (hivecommons/hive#28920).
			if c.trainLineAdmit(ctx, owner, repo, pr, true) {
				result.Skipped++
				c.noteSelfSatisfySkip(displayRepo, owner, repo, number, head, selfSatisfyReasonTrainInLine)
				continue
			}
			if err := c.selfSatisfyWriteLabels(ctx, owner, repo, number, labels); err != nil {
				if errors.Is(err, hgithub.ErrSentinelAlertBlocksApproval) {
					// An expected refusal (#21964), not a runtime error.
					c.debug("self-satisfy merge gate skipped: sentinel alert label blocks approval", "repo", displayRepo, "pr", number, "head", head, "error", err)
					result.Skipped++
					continue
				}
				if reason, ok := changesRequestedSkipReason(err); ok && reason != autoMergeReasonChangesRequestedUnreadable {
					// An open change request refuses the write by design:
					// the reviewer acts next, so it is a skip noted once per
					// head, not a repeated runtime error (hivecommons/hive#29322).
					c.debug("self-satisfy merge gate skipped: open change request blocks approval", "repo", displayRepo, "pr", number, "head", head, "error", err)
					result.Skipped++
					c.noteSelfSatisfySkip(displayRepo, owner, repo, number, head, reason)
					continue
				}
				// Not recorded: a failed write is retried on the next pass.
				c.warn("self-satisfy merge gate could not apply labels", "repo", displayRepo, "pr", number, "head", head, "error", err)
				result.Skipped++
				continue
			}
			c.recordSelfSatisfyApplied(owner, repo, number, head)
			event := SelfSatisfyEvent{Repo: displayRepo, Number: number, HeadSHA: head, Author: item.Author, Labels: append([]string(nil), labels...), Soak: policy.Soak, Stage: stagelabels.Current(facts.Labels).Label(), Evidence: "stage"}
			if facts.VerdictResolved {
				event.Evidence = "aggregate"
				event.Verdict = facts.Verdict.Verdict
				event.VerdictHead = facts.Verdict.HeadSHA
				event.VerdictRecordedAt = facts.Verdict.RecordedAt
				event.Perspectives = append([]string(nil), facts.Verdict.Perspectives...)
			}
			result.Applied++
			result.AppliedPRs = append(result.AppliedPRs, event)
			c.info("self-satisfy merge gate applied", "repo", displayRepo, "pr", number, "head", head, "author", item.Author, "labels", labels, "soak", policy.Soak, "stage", event.Stage, "evidence", event.Evidence, "verdict", event.Verdict, "verdict_recorded_at", event.VerdictRecordedAt.Format(time.RFC3339), "perspectives", strings.Join(event.Perspectives, ","))
			if c.selfSatisfyAudit != nil {
				c.selfSatisfyAudit(event)
			}
		}
	}
	// One line per pass the way the lanes' sweep-tick lines read, so an
	// operator who enabled the knob sees that the pass ran, what it swept and
	// what the stage-050 knob read as — the silence that let a knob enabled
	// on a hive that does not watch the repository look dead for hours
	// (hivecommons/hive#24861).
	args := []any{
		"seen", result.Seen,
		"skipped", result.Skipped,
		"applied", result.Applied,
		"repos", strings.Join(swept, " "),
		"stage_050", policy.Stage050,
	}
	if len(repoSkips) > 0 {
		args = append(args, "skipped_repos", strings.Join(repoSkips, " "))
	}
	c.info("self-satisfy merge gate pass complete", args...)
	return result, nil
}
