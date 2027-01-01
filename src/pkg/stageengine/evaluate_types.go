package stageengine

import (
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

// openerHoldWhy classifies the opener cap's hold of a hive-opened pull
// request and returns the wording of that hold: "" when the cap holds
// nothing. One function answers both the hold and its reason, so the two
// cannot drift apart (a whitespace-padded " redteam " role was held but
// worded as the generic level gate before this; config's own decider
// trims, and so does this).
func openerHoldWhy(cap Cap) string {
	if cap.Opener.Class != OpenerHive {
		return ""
	}
	role := strings.TrimSpace(cap.Opener.Role)
	agent := strings.TrimSpace(cap.Opener.Agent)
	if cap.Opener.AlwaysHold || strings.EqualFold(role, "redteam") || strings.EqualFold(agent, "redteam") {
		return "held for review: red-team pull request"
	}
	if strings.EqualFold(agent, "outreach") && !cap.Opener.OwnsRepo {
		return "held for review: cross-repository outreach pull request"
	}
	lvl := clampACMMLevel(cap.Level)
	if lvl >= 3 && lvl <= 5 {
		return askpolicy.ReasonPersonMerges
	}
	return ""
}

// ShouldHoldOpener reports whether the opener cap requires holding a
// hive-opened pull request for review (L3-L5, red-team at every level,
// or cross-repo outreach at every level).
func ShouldHoldOpener(cap Cap) bool { return openerHoldWhy(cap) != "" }

// EvalFacts holds the forge-neutral facts for one issue or change request.
// No pkg/github type, check-run name, app login, or merge-bot label is read.
// Every field is one Evaluate reads: a fact nothing reads is not carried.
type EvalFacts struct {
	Kind   stagelabels.Item
	Open   bool
	Merged bool
	Draft  bool
	Labels []string // nil when labels were not reported
	Origin string

	// Additional observations use the workflow vocabulary. An absent key
	// is unknown, including for a negative predicate.
	RuleFacts map[string]string

	// Clock is what the bundle's time conditions and freeze windows read:
	// when the facts were observed, and from the hive's own stage record
	// when the item entered its state and its head last changed. A zero
	// time is unknown, and unknown is "not yet".
	Clock workflowmodel.Clock

	HeldByPerson     bool
	HoldReason       string
	HoldLabel        string
	Blocked          bool
	BlockedReason    string
	NeedsHuman       bool
	NeedsHumanReason string

	DecisionRequested  bool
	DecisionQuestion   string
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
	ApprovedDirection     bool
	Blocker               string
	BlockerShort          string
}

// EvalPRFacts holds the forge-neutral change request facts.
type EvalPRFacts struct {
	Checks                   ChecksState
	Approved                 TriState
	ChangesRequested         bool
	HumanChangesRequested    bool
	PushedSinceChangeRequest bool
	HumanApproved            bool
	Conflicting              TriState
	BehindBase               TriState
	Mergeable                TriState
	WorkflowRunNeedsApproval bool
	WorkflowRunIsPersons     bool
	AuthorUpdateLapsed       bool
	AdoptionLive             bool
	DraftTakeover            bool
	FixingWorker             string // from #28120: who is fixing this PR, "" if none
	FixExhausted             bool
	MergeKind                askpolicy.MergeKind
	SoakRemaining            bool
	MergeQueued              bool
	BaseBranchRed            bool
	SharedCIIncident         bool
	ForkGuard                bool
	Superseded               bool
	SupersededBy             int
	BaseRefresh              bool
	BaseRefreshReason        string
	FiledForHelpReason       string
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
