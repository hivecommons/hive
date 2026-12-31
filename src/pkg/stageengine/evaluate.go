package stageengine

import (
	"fmt"
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// TriState represents a boolean fact that a forge may not report.
// Unknown never counts as yes (passed, approved, or mergeable).
type TriState int

const (
	TriUnknown TriState = iota
	TriYes
	TriNo
)

// ChecksState is the forge-neutral state of checks/statuses on the head commit.
type ChecksState int

const (
	ChecksUnknown ChecksState = iota
	ChecksPassed
	ChecksPending
	ChecksFailed
	ChecksCancelled
)

// OpenerClass is the forge-neutral classification of who opened an item.
// The adapter resolves it from the forge's identity (app, bot account, or
// token user); Evaluate never compares against an app login.
type OpenerClass string

const (
	OpenerUnknown     OpenerClass = ""
	OpenerHive        OpenerClass = "hive"
	OpenerContributor OpenerClass = "contributor"
	OpenerPerson      OpenerClass = "person"
	OpenerAutomation  OpenerClass = "automation"
)

// Opener describes who opened the item and any lane-level restrictions.
type Opener struct {
	Class      OpenerClass
	Agent      string // authenticated hive agent name when Class == OpenerHive
	Role       string // agent role when known (e.g., "redteam")
	OwnsRepo   bool   // true when the opening agent manages the target repository
	AlwaysHold bool   // true for lanes held at every level (e.g., redteam)
	Trusted    bool   // true when the opener is trusted by repository policy
}

// Cap is the ACMM level and opener restriction cap laid over a workflow.
// The cap always wins over the bundle.
type Cap struct {
	Level              int    // effective ACMM level for the repository (1..6; <=0 fails closed to 1)
	Opener             Opener // who opened the item
	RepoAutoMergeKnown bool   // true when the repository auto-merge switch was supplied
	RepoAutoMerge      bool   // repository's own auto-merge switch
}

// EffectiveACMMLevel resolves the ACMM level in force for a repository using
// one rule: a repository override may hold a repository lower than the hive's
// level, never higher. Values outside 1..6 fail closed to 1 (or 6 if > 6).
func EffectiveACMMLevel(hiveLevel int, repoOverride *int) int {
	lvl := clampACMMLevel(hiveLevel)
	if repoOverride != nil {
		if ov := clampACMMLevel(*repoOverride); ov < lvl {
			lvl = ov
		}
	}
	return lvl
}

func clampACMMLevel(lvl int) int {
	if lvl < 1 {
		return 1
	}
	if lvl > 6 {
		return 6
	}
	return lvl
}

// CapForRepo builds a Cap for a repository using EffectiveACMMLevel.
func CapForRepo(hiveLevel int, repoOverride *int, opener Opener) Cap {
	return Cap{
		Level:  EffectiveACMMLevel(hiveLevel, repoOverride),
		Opener: opener,
	}
}

// ShouldHoldOpener reports whether the opener cap requires holding a
// hive-opened pull request for review (L3-L5, red-team at every level,
// or cross-repo outreach at every level).
func ShouldHoldOpener(cap Cap) bool {
	if cap.Opener.Class != OpenerHive {
		return false
	}
	if cap.Opener.AlwaysHold || strings.EqualFold(strings.TrimSpace(cap.Opener.Role), "redteam") || strings.EqualFold(strings.TrimSpace(cap.Opener.Agent), "redteam") {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(cap.Opener.Agent), "outreach") && !cap.Opener.OwnsRepo {
		return true
	}
	lvl := clampACMMLevel(cap.Level)
	return lvl >= 3 && lvl <= 5
}

// EvalFacts holds the forge-neutral facts for one issue or change request.
// No pkg/github type, check-run name, app login, or merge-bot label is read.
type EvalFacts struct {
	Kind         stagelabels.Item
	Open         bool
	Merged       bool
	Draft        bool
	TargetBranch string
	HeadCommit   string
	Labels       []string
	PathsChanged []string

	HeldByPerson     bool
	HoldReason       string
	HoldLabel        string
	Blocked          bool
	BlockedReason    string
	NeedsHuman       bool
	NeedsHumanReason string

	DecisionRequested  bool
	DecisionQuestion   string
	DecisionAnswered   bool
	DecisionDirective  string
	DecisionSuperseded bool
	OptionsCount       int
	HasRecommendation  bool

	SentinelFlag                 bool
	SecurityReviewRequiresPerson bool
	SecurityUnknown              bool
	Unreadable                   string

	Issue *EvalIssueFacts
	PR    *EvalPRFacts
}

// EvalIssueFacts holds the forge-neutral issue facts.
type EvalIssueFacts struct {
	Bucket                IssueBucket
	FilteredReason        string
	TriagePending         bool
	TriageReason          string
	Claimed               bool
	ClaimHolder           string
	ClaimKind             claims.Kind
	PRStarted             bool
	CoveredByPR           bool
	CoveringPRNumber      int
	CoveringPRStage       stagelabels.Stage
	CoveringPRPartial     bool
	CoveringPRNeverMerges bool
	RemainderCovered      bool
	LikelyDone            bool
	StandingDirection     bool
	OpenChildren          int
	DiscussionLabel       string
	UmbrellaLabel         string
	OperationalAlert      bool
	PossiblyExists        bool
	Stalled               bool
	ApprovedDirection     bool
	Blocker               string
	BlockerShort          string
}

// EvalPRFacts holds the forge-neutral change request facts.
type EvalPRFacts struct {
	Checks                   ChecksState
	Approved                 TriState
	ApprovalsByRole          map[string]int
	ChangesRequested         bool
	HumanChangesRequested    bool
	PushedSinceChangeRequest bool
	RequestedChangesChecked  bool
	HumanApproved            bool
	HumanApprover            string
	Conflicting              TriState
	BehindBase               TriState
	Mergeable                TriState
	WorkflowRunNeedsApproval bool
	WorkflowRunIsPersons     bool
	AuthorUpdateLapsed       bool
	AdoptionLive             bool
	AuthorsTurn              bool
	DraftTakeover            bool
	FixingWorker             string // from #28120: who is fixing this PR, "" if none
	FixExhausted             bool
	MergeKind                askpolicy.MergeKind
	SoakRemaining            bool
	MergeQueued              bool
	MergeTrainsEnabled       bool
	BaseBranchRed            bool
	SharedCIIncident         bool
	ForkGuard                bool
	Superseded               bool
	SupersededBy             int
	HumanOnlyReason          string
	BaseRefresh              bool
	BaseRefreshReason        string
	FiledForHelpReason       string
	EscalationReason         string
	ForkEscalationReason     string
	AuthorRepliedReason      string
}

// StageInfo is the stage portion of Verdict.
type StageInfo struct {
	Stage         stagelabels.Stage
	State         string
	Label         string
	Terminal      bool
	Abstain       bool
	AbstainReason string
}

// EvalAsk is the human ask portion of Verdict.
type EvalAsk struct {
	Kind        askpolicy.AskKind   `json:"kind"`
	Who         string              `json:"who"`
	Question    string              `json:"question"`
	Buttons     []string            `json:"buttons,omitempty"`
	RunApproval bool                `json:"run_approval,omitempty"`
	Temporary   bool                `json:"temporary,omitempty"`
	MergeKind   askpolicy.MergeKind `json:"merge_kind,omitempty"`
}

// EvalHold is the hold portion of Verdict.
type EvalHold struct {
	By     string `json:"by"`
	Reason string `json:"reason"`
	Label  string `json:"label,omitempty"`
}

// ActionKind names the next step for the item.
type ActionKind string

const (
	ActionNone         ActionKind = ""
	ActionDone         ActionKind = "done"
	ActionLabel        ActionKind = "label"
	ActionMerge        ActionKind = "merge"
	ActionHandToWorker ActionKind = "hand-to-worker"
	ActionWait         ActionKind = "wait"
	ActionAsk          ActionKind = "ask"
	ActionStuck        ActionKind = "stuck"
)

// EvalAction is the next action portion of Verdict.
type EvalAction struct {
	Kind    ActionKind `json:"kind"`
	Worker  string     `json:"worker,omitempty"`
	WaitFor string     `json:"wait_for,omitempty"`
	Reason  string     `json:"reason"`
}

// RowText is the presentation text portion of Verdict.
type RowText struct {
	Stage string `json:"stage"`
	Fact  string `json:"fact"`
	Why   string `json:"why"`
}

// Verdict is the complete, single-source evaluation of an item.
type Verdict struct {
	Stage StageInfo
	Ask   *EvalAsk
	Hold  *EvalHold
	Ready bool
	Next  EvalAction
	Row   RowText
}

// Evaluate computes the whole Verdict for an item from the workflow bundle,
// forge-neutral facts, and the ACMM/opener Cap. It performs no I/O.
func Evaluate(bundle *workflowmodel.Profile, facts EvalFacts, cap Cap) Verdict {
	if bundle == nil {
		return abstainVerdict("no workflow bundle")
	}
	if why := bundle.Stopped(); why != "" {
		return abstainVerdict(fmt.Sprintf("workflow %s@%s is stopped: %s", bundle.Name, bundle.Version, why))
	}
	cap.Level = clampACMMLevel(cap.Level)

	if facts.Kind == stagelabels.IssueItem {
		return evaluateIssue(bundle, facts, cap)
	}
	if facts.Kind == stagelabels.PRItem {
		return evaluatePR(bundle, facts, cap)
	}
	return abstainVerdict("unknown item kind")
}

func abstainVerdict(reason string) Verdict {
	return Verdict{
		Stage: StageInfo{Abstain: true, AbstainReason: reason},
		Row:   RowText{Why: reason},
	}
}

func resolveBundleStage(bundle *workflowmodel.Profile, stage stagelabels.Stage, terminal bool) StageInfo {
	info := StageInfo{Stage: stage, Terminal: terminal}
	if terminal || stage == stagelabels.None || stage == stagelabels.Excluded {
		return info
	}
	state, ok := bundle.StateForNumber(stage.Number())
	if !ok {
		return StageInfo{
			Abstain:       true,
			AbstainReason: fmt.Sprintf("%s: %s@%s has no state for stage %s", ReasonNotCovered, bundle.Name, bundle.Version, stage),
		}
	}
	if !bundle.BuiltIn {
		info.State = state
		if st := bundle.States[state]; st != nil {
			info.Label = st.Lifecycle.StageLabel
		}
	}
	return info
}

func evaluateIssue(bundle *workflowmodel.Profile, f EvalFacts, cap Cap) Verdict {
	if !f.Open || f.Merged {
		return Verdict{
			Stage: StageInfo{Stage: stagelabels.None, Terminal: true},
			Next:  EvalAction{Kind: ActionDone, Reason: reasonIssueClosed},
			Row:   RowText{Stage: "closed", Fact: "closed", Why: reasonIssueClosed},
		}
	}
	if f.Issue == nil {
		return abstainVerdict(reasonIssueNotIssue)
	}
	iss := f.Issue

	if iss.Bucket == BucketDependencyDashboard || iss.Bucket == BucketHiveAdvisory {
		why := reasonIssueStandingMeta + string(iss.Bucket)
		return Verdict{
			Stage: StageInfo{Stage: stagelabels.Excluded},
			Hold:  &EvalHold{By: "hive", Reason: why},
			Next:  EvalAction{Kind: ActionNone, Reason: why},
			Row:   RowText{Stage: stagelabels.Excluded.String(), Fact: "meta issue", Why: why},
		}
	}

	if f.HeldByPerson || iss.HoldLabel != "" {
		why := strings.TrimSpace(f.HoldReason)
		if why == "" {
			if iss.HoldLabel != "" {
				why = "held: " + iss.HoldLabel
			} else {
				why = "held by a person"
			}
		}
		return Verdict{
			Stage: StageInfo{Stage: stagelabels.Excluded},
			Hold:  &EvalHold{By: "person", Reason: why, Label: f.HoldLabel},
			Next:  EvalAction{Kind: ActionWait, WaitFor: "unhold", Reason: why},
			Row:   RowText{Stage: stagelabels.Excluded.String(), Fact: "held", Why: why},
		}
	}

	if f.Blocked || iss.BlockedReason != "" {
		why := strings.TrimSpace(f.BlockedReason)
		if why == "" {
			why = "blocked"
		}
		return Verdict{
			Stage: StageInfo{Stage: stagelabels.Excluded},
			Hold:  &EvalHold{By: "blocked", Reason: why},
			Next:  EvalAction{Kind: ActionWait, WaitFor: "blocker", Reason: why},
			Row:   RowText{Stage: stagelabels.Excluded.String(), Fact: "blocked", Why: why},
		}
	}

	// Operational alerts stay actionable and never park at 045.
	if !iss.OperationalAlert && (f.NeedsHuman || f.DecisionRequested || iss.PossiblyExists) {
		if iss.ApprovedDirection && !f.DecisionSuperseded && iss.Blocker == "" {
			why := reasonIssueDecidedHumanWork + strings.TrimSpace(f.NeedsHumanReason)
			return Verdict{
				Stage: StageInfo{Stage: stagelabels.Excluded},
				Hold:  &EvalHold{By: "person", Reason: why},
				Next:  EvalAction{Kind: ActionWait, WaitFor: "person", Reason: why},
				Row:   RowText{Stage: stagelabels.Excluded.String(), Fact: "decided", Why: why},
			}
		}
		why := strings.TrimSpace(f.NeedsHumanReason)
		if why == "" && iss.BlockerShort != "" {
			why = "blocked: " + iss.BlockerShort
		}
		if why == "" && f.DecisionQuestion != "" {
			why = f.DecisionQuestion
		}
		if why == "" {
			why = "needs a person"
		}
		stage := stagelabels.IssueNeedsDecision
		if iss.PossiblyExists {
			stage = stagelabels.PossibleExisting
		}
		st := resolveBundleStage(bundle, stage, false)
		var ask *EvalAsk
		if f.OptionsCount > 0 || f.HasRecommendation || f.DecisionRequested {
			q := strings.TrimSpace(f.DecisionQuestion)
			if q == "" {
				q = "The hive proposed a way forward and needs your choice."
			}
			ask = &EvalAsk{
				Kind:     askpolicy.AskIssueChoice,
				Who:      "maintainer",
				Question: q,
				Buttons:  []string{"Approve", "Hold", "Close"},
			}
		}
		next := EvalAction{Kind: ActionWait, WaitFor: "person", Reason: why}
		if ask != nil {
			next = EvalAction{Kind: ActionAsk, Reason: ask.Question}
		}
		return Verdict{
			Stage: st,
			Ask:   ask,
			Hold:  &EvalHold{By: "hive", Reason: why},
			Next:  next,
			Row:   RowText{Stage: stage.String(), Fact: "needs decision", Why: why},
		}
	}

	// Active covering PR (040) unless never-merges.
	if (iss.CoveredByPR || iss.Bucket == BucketCoveredByPR) && !iss.CoveringPRNeverMerges {
		why := reasonIssueOpenPR
		if iss.CoveringPRPartial {
			why = reasonIssueOpenPRPartial
		}
		if iss.CoveringPRNumber > 0 && iss.CoveringPRStage != stagelabels.None {
			if iss.CoveringPRPartial {
				why = fmt.Sprintf("open PR #%d addresses part of it (PR at %s)", iss.CoveringPRNumber, iss.CoveringPRStage)
			} else {
				why = fmt.Sprintf("open PR #%d covers it (PR at %s)", iss.CoveringPRNumber, iss.CoveringPRStage)
			}
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.CoveredByPR, false),
			Next:  EvalAction{Kind: ActionWait, WaitFor: "covering-pr", Reason: why},
			Row:   RowText{Stage: stagelabels.CoveredByPR.String(), Fact: "covered by PR", Why: why},
		}
	}

	// Live claim: 030 (PR in progress) or 020 (claimed). Nothing asks a person in 030.
	if iss.Claimed || iss.Bucket == BucketClaimed || iss.Bucket == BucketInProgress {
		if iss.UmbrellaLabel != "" {
			why := "umbrella issue: " + iss.UmbrellaLabel
			return Verdict{
				Stage: StageInfo{Stage: stagelabels.Excluded},
				Next:  EvalAction{Kind: ActionNone, Reason: why},
				Row:   RowText{Stage: stagelabels.Excluded.String(), Fact: "umbrella", Why: why},
			}
		}
		if iss.PRStarted {
			why := "live claim with a PR under way"
			return Verdict{
				Stage: resolveBundleStage(bundle, stagelabels.PRInProgress, false),
				Next:  EvalAction{Kind: ActionWait, WaitFor: "pr", Reason: why},
				Row:   RowText{Stage: stagelabels.PRInProgress.String(), Fact: "PR in progress", Why: why},
			}
		}
		why := "live issue claim"
		if iss.ClaimKind == claims.KindAgent {
			why = "live agent claim (no PR yet)"
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.Claimed, false),
			Next:  EvalAction{Kind: ActionWait, WaitFor: "claimant", Reason: why},
			Row:   RowText{Stage: stagelabels.Claimed.String(), Fact: "claimed", Why: why},
		}
	}

	if iss.Bucket == BucketFiltered {
		why := "outside the pipeline: filtered"
		if iss.FilteredReason != "" {
			why = "outside the pipeline: " + iss.FilteredReason
		}
		return Verdict{
			Stage: StageInfo{Stage: stagelabels.Excluded},
			Next:  EvalAction{Kind: ActionNone, Reason: why},
			Row:   RowText{Stage: stagelabels.Excluded.String(), Fact: "filtered", Why: why},
		}
	}

	if iss.TriagePending || iss.Bucket == BucketReporterTriage {
		why := "triage needed"
		if iss.TriageReason != "" {
			why = "triage needed: " + iss.TriageReason
		}
		ask := &EvalAsk{
			Kind:     askpolicy.AskIssueTriage,
			Who:      "maintainer",
			Question: "This issue waits for triage to be accepted before any work starts.",
			Buttons:  []string{"Accept triage", "Close"},
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.TriageNeeded, false),
			Ask:   ask,
			Next:  EvalAction{Kind: ActionAsk, Reason: ask.Question},
			Row:   RowText{Stage: stagelabels.TriageNeeded.String(), Fact: "triage needed", Why: why},
		}
	}

	if iss.DiscussionLabel != "" {
		why := reasonIssueOpenForDiscussion + iss.DiscussionLabel
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.OpenForDiscussion, false),
			Next:  EvalAction{Kind: ActionWait, WaitFor: "discussion", Reason: why},
			Row:   RowText{Stage: stagelabels.OpenForDiscussion.String(), Fact: "open for discussion", Why: why},
		}
	}

	if iss.LikelyDone && !iss.StandingDirection {
		return Verdict{
			Stage: StageInfo{Stage: stagelabels.None},
			Next:  EvalAction{Kind: ActionWait, WaitFor: "confirmation", Reason: reasonIssueLikelyDone},
			Row:   RowText{Stage: "done", Fact: "likely done", Why: reasonIssueLikelyDone},
		}
	}

	if iss.RemainderCovered && !iss.StandingDirection {
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.CoveredByPR, false),
			Next:  EvalAction{Kind: ActionWait, WaitFor: "remainder", Reason: reasonIssueRemainderCovered},
			Row:   RowText{Stage: stagelabels.CoveredByPR.String(), Fact: "remainder covered", Why: reasonIssueRemainderCovered},
		}
	}

	if iss.UmbrellaLabel != "" {
		why := "umbrella issue: " + iss.UmbrellaLabel
		return Verdict{
			Stage: StageInfo{Stage: stagelabels.Excluded},
			Next:  EvalAction{Kind: ActionNone, Reason: why},
			Row:   RowText{Stage: stagelabels.Excluded.String(), Fact: "umbrella", Why: why},
		}
	}

	// Actionable (010). Check cap level for whether agents can pick it up.
	why := reasonIssueActionable
	if iss.StandingDirection {
		why = reasonIssueOwnerDirection
	} else if iss.OperationalAlert {
		why = reasonIssueOperationalAlert
	}
	if iss.OpenChildren > 0 {
		why = fmt.Sprintf("%s; waiting on %d open child issue(s)", why, iss.OpenChildren)
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.Actionable, false),
			Next:  EvalAction{Kind: ActionWait, WaitFor: "child-issues", Reason: why},
			Row:   RowText{Stage: stagelabels.Actionable.String(), Fact: "actionable", Why: why},
		}
	}
	next := EvalAction{Kind: ActionHandToWorker, Worker: "contributor", Reason: why}
	if cap.Level < 3 {
		next = EvalAction{Kind: ActionWait, WaitFor: "person", Reason: fmt.Sprintf("actionable (repository at L%d: agents do not open PRs)", cap.Level)}
	}
	return Verdict{
		Stage: resolveBundleStage(bundle, stagelabels.Actionable, false),
		Next:  next,
		Row:   RowText{Stage: stagelabels.Actionable.String(), Fact: "actionable", Why: why},
	}
}

func evaluatePR(bundle *workflowmodel.Profile, f EvalFacts, cap Cap) Verdict {
	if f.Merged || !f.Open {
		why := "closed"
		if f.Merged {
			why = "merged"
		}
		return Verdict{
			Stage: StageInfo{Stage: stagelabels.None, Terminal: true},
			Next:  EvalAction{Kind: ActionDone, Reason: why},
			Row:   RowText{Stage: why, Fact: why, Why: why},
		}
	}
	if f.PR == nil {
		return abstainVerdict("stage facts: not a pull request")
	}
	pr := f.PR

	if pr.Superseded {
		why := "superseded"
		if pr.SupersededBy > 0 {
			why = fmt.Sprintf("superseded by #%d", pr.SupersededBy)
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.NeedsDecision, false),
			Next:  EvalAction{Kind: ActionHandToWorker, Worker: "closer", Reason: why},
			Row:   RowText{Stage: stagelabels.NeedsDecision.String(), Fact: "superseded", Why: why},
		}
	}

	if f.HeldByPerson {
		why := strings.TrimSpace(f.HoldReason)
		if why == "" {
			why = "held by a person"
		}
		return Verdict{
			Stage: StageInfo{Stage: stagelabels.None},
			Hold:  &EvalHold{By: "person", Reason: why, Label: f.HoldLabel},
			Next:  EvalAction{Kind: ActionWait, WaitFor: "unhold", Reason: why},
			Row:   RowText{Stage: "hold", Fact: "held", Why: why},
		}
	}

	if f.Draft && !pr.DraftTakeover {
		return Verdict{
			Stage: StageInfo{Stage: stagelabels.None},
			Next:  EvalAction{Kind: ActionWait, WaitFor: "author-ready", Reason: "draft"},
			Row:   RowText{Stage: "draft", Fact: "draft", Why: "draft"},
		}
	}

	// Held CI workflow run requiring maintainer approval (only ahead of readiness).
	if pr.WorkflowRunNeedsApproval && (cap.Opener.Class != OpenerHive && !cap.Opener.Trusted || pr.WorkflowRunIsPersons) {
		ask := &EvalAsk{
			Kind:        askpolicy.AskPRUntrustedAuthor,
			Who:         "maintainer",
			Question:    askpolicy.ReasonRunApproval,
			Buttons:     []string{"Allow CI"},
			RunApproval: true,
		}
		if cap.Opener.Trusted {
			ask.Kind = askpolicy.AskPRSecurity
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.NeedsDecision, false),
			Ask:   ask,
			Hold:  &EvalHold{By: "hive", Reason: "workflow approval required"},
			Next:  EvalAction{Kind: ActionAsk, Reason: ask.Question},
			Row:   RowText{Stage: stagelabels.NeedsDecision.String(), Fact: "CI approval needed", Why: ask.Question},
		}
	}

	// Explicit security / unreadable failure.
	security := f.SentinelFlag || f.SecurityReviewRequiresPerson
	if what := strings.TrimSpace(f.Unreadable); what != "" && (security || f.SecurityUnknown) {
		q := "The hive could not read " + what + "; a person must look."
		ask := &EvalAsk{Kind: askpolicy.AskPRSecurity, Who: "maintainer", Question: q, Buttons: []string{"Approve", "Hold"}}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.NeedsDecision, false),
			Ask:   ask,
			Hold:  &EvalHold{By: "sentinel", Reason: q},
			Next:  EvalAction{Kind: ActionAsk, Reason: q},
			Row:   RowText{Stage: stagelabels.NeedsDecision.String(), Fact: "unreadable", Why: q},
		}
	}

	// Determine fixing stage by opener / adoption.
	fixingStage := prFixingStage(cap.Opener, pr)
	fixingWorker := prFixingWorker(cap.Opener, pr)

	if pr.FiledForHelpReason != "" {
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.NeedsDecision, false),
			Hold:  &EvalHold{By: "hive", Reason: pr.FiledForHelpReason},
			Next:  EvalAction{Kind: ActionStuck, Reason: pr.FiledForHelpReason},
			Row:   RowText{Stage: stagelabels.NeedsDecision.String(), Fact: "stuck", Why: pr.FiledForHelpReason},
		}
	}

	if pr.AuthorRepliedReason != "" {
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.NeedsDecision, false),
			Hold:  &EvalHold{By: "hive", Reason: pr.AuthorRepliedReason},
			Next:  EvalAction{Kind: ActionWait, WaitFor: "person", Reason: pr.AuthorRepliedReason},
			Row:   RowText{Stage: stagelabels.NeedsDecision.String(), Fact: "author replied", Why: pr.AuthorRepliedReason},
		}
	}

	// Conflict, failing CI, changes requested, or base-branch/fork guard.
	if pr.Conflicting == TriYes {
		if pr.FixExhausted {
			why := "merge conflict: fix attempts exhausted"
			return Verdict{
				Stage: resolveBundleStage(bundle, stagelabels.NeedsDecision, false),
				Hold:  &EvalHold{By: "hive", Reason: why},
				Next:  EvalAction{Kind: ActionStuck, Reason: why},
				Row:   RowText{Stage: stagelabels.NeedsDecision.String(), Fact: "conflicting", Why: why},
			}
		}
		why := "merge conflict"
		return Verdict{
			Stage: resolveBundleStage(bundle, fixingStage, false),
			Next:  EvalAction{Kind: ActionHandToWorker, Worker: fixingWorker, Reason: why},
			Row:   RowText{Stage: fixingStage.String(), Fact: "conflicting", Why: why},
		}
	}

	if pr.ForkGuard {
		why := "fork guard: failing checks require repository permissions"
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.NeedsDecision, false),
			Hold:  &EvalHold{By: "hive", Reason: why},
			Next:  EvalAction{Kind: ActionWait, WaitFor: "person", Reason: why},
			Row:   RowText{Stage: stagelabels.NeedsDecision.String(), Fact: "fork guard", Why: why},
		}
	}

	if pr.BaseBranchRed {
		why := "base branch is red"
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.ReviewPending, false),
			Next:  EvalAction{Kind: ActionWait, WaitFor: "base-ci", Reason: why},
			Row:   RowText{Stage: stagelabels.ReviewPending.String(), Fact: "base red", Why: why},
		}
	}

	if pr.SharedCIIncident {
		why := "shared CI incident"
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.ReviewPending, false),
			Next:  EvalAction{Kind: ActionWait, WaitFor: "ci-incident", Reason: why},
			Row:   RowText{Stage: stagelabels.ReviewPending.String(), Fact: "CI incident", Why: why},
		}
	}

	if pr.Checks == ChecksFailed || pr.Checks == ChecksCancelled {
		if pr.AuthorUpdateLapsed {
			why := "author update lapsed"
			return Verdict{
				Stage: resolveBundleStage(bundle, stagelabels.NeedsDecision, false),
				Hold:  &EvalHold{By: "hive", Reason: why},
				Next:  EvalAction{Kind: ActionWait, WaitFor: "person", Reason: why},
				Row:   RowText{Stage: stagelabels.NeedsDecision.String(), Fact: "update lapsed", Why: why},
			}
		}
		why := "checks failing"
		if pr.Checks == ChecksCancelled {
			why = "checks cancelled"
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, fixingStage, false),
			Next:  EvalAction{Kind: ActionHandToWorker, Worker: fixingWorker, Reason: why},
			Row:   RowText{Stage: fixingStage.String(), Fact: why, Why: why},
		}
	}

	if pr.ChangesRequested || (pr.HumanChangesRequested && !pr.PushedSinceChangeRequest) {
		why := "changes requested"
		return Verdict{
			Stage: resolveBundleStage(bundle, fixingStage, false),
			Next:  EvalAction{Kind: ActionHandToWorker, Worker: fixingWorker, Reason: why},
			Row:   RowText{Stage: fixingStage.String(), Fact: "changes requested", Why: why},
		}
	}

	if pr.Checks == ChecksPending || pr.Checks == ChecksUnknown {
		why := "checks pending"
		if pr.Checks == ChecksUnknown {
			why = "checks unknown"
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.ReviewPending, false),
			Next:  EvalAction{Kind: ActionWait, WaitFor: "checks", Reason: why},
			Row:   RowText{Stage: stagelabels.ReviewPending.String(), Fact: why, Why: why},
		}
	}

	// Checks passed, no conflicts, no standing change request. Check review.
	// Unknown review never counts as approved.
	if pr.Approved != TriYes && !pr.HumanApproved {
		// Owner question from review when review finished with a question.
		if f.DecisionRequested && strings.TrimSpace(f.DecisionQuestion) != "" {
			q := strings.TrimSpace(f.DecisionQuestion)
			ask := &EvalAsk{Kind: askpolicy.AskIssueChoice, Who: "owner", Question: q, Buttons: []string{"Approve", "Request changes"}}
			return Verdict{
				Stage: resolveBundleStage(bundle, stagelabels.NeedsDecision, false),
				Ask:   ask,
				Next:  EvalAction{Kind: ActionAsk, Reason: q},
				Row:   RowText{Stage: stagelabels.NeedsDecision.String(), Fact: "review question", Why: q},
			}
		}
		if f.SecurityReviewRequiresPerson {
			q := "The hive's security review wants a person to look before this merges."
			ask := &EvalAsk{Kind: askpolicy.AskPRSecurity, Who: "maintainer", Question: q, Buttons: []string{"Approve", "Request changes"}}
			return Verdict{
				Stage: resolveBundleStage(bundle, stagelabels.NeedsDecision, false),
				Ask:   ask,
				Hold:  &EvalHold{By: "sentinel", Reason: q},
				Next:  EvalAction{Kind: ActionAsk, Reason: q},
				Row:   RowText{Stage: stagelabels.NeedsDecision.String(), Fact: "security review", Why: q},
			}
		}
		why := "awaiting review"
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.ReviewPending, false),
			Next:  EvalAction{Kind: ActionHandToWorker, Worker: "reviewer", Reason: why},
			Row:   RowText{Stage: stagelabels.ReviewPending.String(), Fact: "awaiting review", Why: why},
		}
	}

	// Checks passed AND approved. If conflicting or mergeable is unknown,
	// unknown never counts as mergeable.
	if pr.Conflicting == TriUnknown || pr.Mergeable == TriNo || pr.Mergeable == TriUnknown {
		why := "mergeability unknown"
		if pr.Mergeable == TriNo {
			why = "not mergeable"
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.Reviewed, false),
			Next:  EvalAction{Kind: ActionWait, WaitFor: "mergeability", Reason: why},
			Row:   RowText{Stage: stagelabels.Reviewed.String(), Fact: why, Why: why},
		}
	}

	if pr.BehindBase == TriYes && !f.SentinelFlag {
		why := "behind base branch"
		if pr.BaseRefresh && pr.BaseRefreshReason != "" {
			why = pr.BaseRefreshReason
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.ReviewPending, false),
			Next:  EvalAction{Kind: ActionHandToWorker, Worker: "rebase", Reason: why},
			Row:   RowText{Stage: stagelabels.ReviewPending.String(), Fact: "behind base", Why: why},
		}
	}

	if pr.SoakRemaining {
		why := "soaking before merge"
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.Reviewed, false),
			Next:  EvalAction{Kind: ActionWait, WaitFor: "soak", Reason: why},
			Row:   RowText{Stage: stagelabels.Reviewed.String(), Fact: "soaking", Why: why},
		}
	}

	// Every technical gate is green and reviewed: Ready is true.
	// Now apply security, trust, human-only, and Cap gates.
	if security && !pr.HumanApproved {
		q := "A security flag stands on this pull request and the review found nothing to change."
		if f.SecurityReviewRequiresPerson {
			q = "The hive's security review wants a person to look before this merges."
		}
		ask := &EvalAsk{Kind: askpolicy.AskPRSecurity, Who: "maintainer", Question: q, Buttons: []string{"Approve", "Hold"}}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.NeedsDecision, false),
			Ask:   ask,
			Hold:  &EvalHold{By: "sentinel", Reason: q},
			Ready: true,
			Next:  EvalAction{Kind: ActionAsk, Reason: q},
			Row:   RowText{Stage: stagelabels.NeedsDecision.String(), Fact: "security gate", Why: q},
		}
	}

	// Cap: opener hold (L3-L5 agent PR, redteam, cross-repo outreach) when not yet human-approved.
	if ShouldHoldOpener(cap) && !pr.HumanApproved {
		why := fmt.Sprintf("a person merges it: this repository is at L%d", cap.Level)
		if cap.Opener.AlwaysHold || strings.EqualFold(cap.Opener.Role, "redteam") || strings.EqualFold(cap.Opener.Agent, "redteam") {
			why = "held for review: red-team pull request"
		} else if strings.EqualFold(cap.Opener.Agent, "outreach") && !cap.Opener.OwnsRepo {
			why = "held for review: cross-repository outreach pull request"
		}
		ask := &EvalAsk{
			Kind:      askpolicy.AskPRHiveMayNotMerge,
			Who:       "maintainer",
			Question:  why,
			Buttons:   []string{"Approve", "Merge"},
			MergeKind: askpolicy.MergeKindLevelGate,
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.ReadyForHumanMerge, false),
			Ask:   ask,
			Hold:  &EvalHold{By: "cap", Reason: why},
			Ready: true,
			Next:  EvalAction{Kind: ActionAsk, Reason: why},
			Row:   RowText{Stage: stagelabels.ReadyForHumanMerge.String(), Fact: "ready for human merge", Why: why},
		}
	}

	// Untrusted opener (outside contributor or unknown) when not yet human-approved.
	if !pr.HumanApproved && cap.Opener.Class != OpenerHive && !cap.Opener.Trusted {
		q := "An outside contributor wrote this; it passed review and CI and is ready to merge."
		ask := &EvalAsk{
			Kind:     askpolicy.AskPRUntrustedAuthor,
			Who:      "maintainer",
			Question: q,
			Buttons:  []string{"Approve", "Let hive decide"},
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.ReadyForHumanMerge, false),
			Ask:   ask,
			Ready: true,
			Next:  EvalAction{Kind: ActionAsk, Reason: q},
			Row:   RowText{Stage: stagelabels.ReadyForHumanMerge.String(), Fact: "ready for human merge", Why: q},
		}
	}

	// Human-only merge kind (workflow files, tests removed, human-merge-path, etc.).
	if pr.MergeKind != "" && !pr.HumanApproved {
		q := fmt.Sprintf("Ready: the hive may not merge this kind (%s).", pr.MergeKind)
		ask := &EvalAsk{
			Kind:      askpolicy.AskPRHiveMayNotMerge,
			Who:       "maintainer",
			Question:  q,
			Buttons:   []string{"Approve", "Merge"},
			MergeKind: pr.MergeKind,
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.ReadyForHumanMerge, false),
			Ask:   ask,
			Ready: true,
			Next:  EvalAction{Kind: ActionAsk, Reason: q},
			Row:   RowText{Stage: stagelabels.ReadyForHumanMerge.String(), Fact: "ready for human merge", Why: q},
		}
	}

	// Cap: repository ACMM level < 6 or repo auto-merge off -> a person merges it.
	if cap.Level < 6 || (cap.RepoAutoMergeKnown && !cap.RepoAutoMerge) {
		why := fmt.Sprintf("a person merges it: this repository is at L%d", cap.Level)
		if cap.Level == 6 && cap.RepoAutoMergeKnown && !cap.RepoAutoMerge {
			why = "a person merges it: auto-merge is off for this repository"
		}
		ask := &EvalAsk{
			Kind:      askpolicy.AskPRHiveMayNotMerge,
			Who:       "maintainer",
			Question:  why,
			Buttons:   []string{"Merge"},
			MergeKind: askpolicy.MergeKindAutoMergeOff,
		}
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.ReadyForHumanMerge, false),
			Ask:   ask,
			Ready: true,
			Next:  EvalAction{Kind: ActionAsk, Reason: why},
			Row:   RowText{Stage: stagelabels.ReadyForHumanMerge.String(), Fact: "ready for human merge", Why: why},
		}
	}

	// L6 + auto-merge allowed: either queued in merge queue or awaiting merge admission.
	if pr.MergeQueued {
		why := "in merge queue"
		return Verdict{
			Stage: resolveBundleStage(bundle, stagelabels.MergeQueue, false),
			Ready: true,
			Next:  EvalAction{Kind: ActionWait, WaitFor: "merge-queue", Reason: why},
			Row:   RowText{Stage: stagelabels.MergeQueue.String(), Fact: "merge queue", Why: why},
		}
	}

	why := "ready to merge"
	return Verdict{
		Stage: resolveBundleStage(bundle, stagelabels.AwaitingMergeAdmission, false),
		Ready: true,
		Next:  EvalAction{Kind: ActionMerge, Reason: why},
		Row:   RowText{Stage: stagelabels.AwaitingMergeAdmission.String(), Fact: "ready", Why: why},
	}
}

func prFixingStage(opener Opener, pr *EvalPRFacts) stagelabels.Stage {
	if pr != nil && pr.AdoptionLive {
		return stagelabels.Adopted
	}
	switch opener.Class {
	case OpenerHive:
		return stagelabels.Fixing
	case OpenerContributor:
		return stagelabels.ContributorFixing
	default:
		return stagelabels.AuthorUpdate
	}
}

func prFixingWorker(opener Opener, pr *EvalPRFacts) string {
	if pr != nil && pr.FixingWorker != "" {
		return pr.FixingWorker
	}
	if pr != nil && pr.AdoptionLive {
		return "fixer"
	}
	switch opener.Class {
	case OpenerHive:
		return "fixer"
	case OpenerContributor:
		return "contributor"
	default:
		return "author"
	}
}

func hasLabelFold(labels []string, want string) bool {
	return slices.ContainsFunc(labels, func(l string) bool {
		return strings.EqualFold(strings.TrimSpace(l), want)
	})
}
