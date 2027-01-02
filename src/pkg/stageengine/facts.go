package stageengine

import (
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// Ref identifies one forge item. Key() equals stagelabels.Key(owner/repo, number)
// so Store records keep their identity.
type Ref struct {
	Owner, Repo string
	Number      int
	Kind        stagelabels.Item // stagelabels.IssueItem | stagelabels.PRItem | stagelabels.CandidateItem
	// Digest is the image digest or tag a candidate record is for, set
	// when Kind is CandidateItem (hivecommons/hive#28730). A candidate is
	// not a forge item: it has no number, and its identity is the digest
	// or tag the registry or the forge names.
	Digest string
	// Source names the forge the item lives on. The zero value means
	// DefaultSource ("github"), so every Ref built today is a GitHub one.
	Source string
}

// DefaultSource is the forge a Ref with no Source belongs to.
const DefaultSource = "github"

// IsDefaultSource reports whether the Ref is on the default forge (empty or
// "github", compared case-insensitively).
func (r Ref) IsDefaultSource() bool {
	return r.Source == "" || strings.EqualFold(strings.TrimSpace(r.Source), DefaultSource)
}

// Key is the stagelabels.Store key for the item. GitHub items keep the
// existing "owner/repo#n" key unchanged; another forge prefixes its name
// ("source:owner/repo#n") so items on two forges never collide. A
// candidate is keyed by its digest or tag ("owner/repo@digest"), so two
// candidates of one repository never collide with each other or with a
// forge item.
func (r Ref) Key() string {
	var k string
	if r.Kind == stagelabels.CandidateItem {
		k = strings.ToLower(strings.TrimSpace(r.Owner+"/"+r.Repo)) + "@" + strings.ToLower(strings.TrimSpace(r.Digest))
	} else {
		k = stagelabels.Key(r.Owner+"/"+r.Repo, r.Number)
	}
	if r.IsDefaultSource() {
		return k
	}
	return strings.ToLower(strings.TrimSpace(r.Source)) + ":" + k
}

// FullRepo is "owner/repo".
func (r Ref) FullRepo() string { return r.Owner + "/" + r.Repo }

// String renders "owner/repo#number", or "owner/repo@digest" for a
// candidate.
func (r Ref) String() string {
	if r.Kind == stagelabels.CandidateItem {
		return r.FullRepo() + "@" + r.Digest
	}
	return r.FullRepo() + "#" + strconv.Itoa(r.Number)
}

// Facts is everything a Deriver may look at. Derivers do no forge I/O.
// Fields common to both kinds live here once; kind-specific evidence is the
// one non-nil pointer.
type Facts struct {
	Ref        Ref
	ObservedAt time.Time
	Labels     []string // list payload or fresh read; includes non-hive labels
	// Title is the item's title when the producer had it, "" otherwise.
	// Derivers do not read it; pkg/github resolves an issue's RFC-title
	// discussion signal from it (hivecommons/hive#18141).
	Title    string
	Open     bool
	Merged   bool
	Draft    bool
	Author   AuthorFacts
	Park     ParkFacts
	Adoption AdoptionFacts
	Origin   string // the origin/<source> label, "" for a human filing
	Issue    *IssueFacts
	PR       *PRFacts
	// Clock is what a workflow's time conditions read
	// (hivecommons/hive#28728). Clock.Now falls back to ObservedAt; the
	// reconciler fills EnteredAt and HeadAt from the hive's own stage
	// record. A zero time is unknown, and unknown is "not yet".
	Clock workflowmodel.Clock
	// Candidate is the release-candidate evidence, set when Ref.Kind is
	// CandidateItem (hivecommons/hive#28730).
	Candidate *CandidateFacts
}

// clock is f.Clock with Now defaulted to ObservedAt.
func (f Facts) clock() workflowmodel.Clock {
	c := f.Clock
	if c.Now.IsZero() {
		c.Now = f.ObservedAt
	}
	return c
}

// AuthorFacts is who wrote the item.
type AuthorFacts struct {
	Login        string
	Kind         authorkind.Kind // Hive | Clanker | Human | Unknown
	SelfAuthored bool            // this App wrote it (selects 070 over 071/072)
	Role         stagelabels.Role
}

// ParkFacts: why the item is (or is not) waiting on a person.
type ParkFacts struct {
	Holds             []string // stagelabels.Holds(labels), lower-cased
	NeedsHuman        bool
	DecisionLabel     string // configured issue park label present, or 085 on a PR
	PossiblyExists    bool   // prior-art gate park: stage/017-possible-existing (#13575)
	Sentinel          bool
	HumanOnlyReason   string // lane rule unrelated to trust (workflow edits, tests removed, …)
	ApprovedDirection bool   // /hive approve|decision recorded; un-park keeps needs-human (#12715)
	DecisionQuestion  string
	// DecisionSuperseded says a newer `/hive decision` with different text
	// is on the timeline after the recorded one: direction is changing, so
	// the `approved-direction` the issue still wears is stale and a
	// `needs-human` park re-derives 045 with the ack cleared instead of
	// standing down on it (FactSink.ReparkedOnNewDecision;
	// hivecommons/hive#16579).
	DecisionSuperseded bool
}

// AdoptionFacts is the stage-074 ownership state of a contributor PR.
type AdoptionFacts struct {
	Adopted bool
	Head    string // adopted head SHA; stale when PR.HeadSHA differs
	InPlace bool
	Live    bool // superseder still open / hive still pushing
	Yielded bool
	// SupersededBy is the superseding App PR of a supersede-mode adoption
	// (0 in place).
	SupersededBy int
}

// IssueBucket is the enumeration cycle's work bucket for an issue. The
// string values are the legacy work-detail bucket names so the adapter
// round-trips them losslessly; a bucket the engine does not know is carried
// as-is and derives to "outside the pipeline".
type IssueBucket string

const (
	BucketActionable  IssueBucket = "actionable"
	BucketClaimed     IssueBucket = "claimed"
	BucketInProgress  IssueBucket = "in_progress"
	BucketCoveredByPR IssueBucket = "claimed_by_pr"
	BucketFiltered    IssueBucket = "filtered"
	// BucketReporterTriage is a human-filed issue the reporter-trust gate
	// (#9665) holds out until a maintainer adds the triage label; it
	// derives 015-triage-needed.
	BucketReporterTriage IssueBucket = "reporter_triage"
	// BucketDependencyDashboard and BucketHiveAdvisory are the standing meta
	// issues (a bot's Dependency Dashboard, the hive's own advisory report):
	// structurally not work, so they derive no stage at all — not even 045
	// from a `needs-human` a triage bot put on them.
	BucketDependencyDashboard IssueBucket = "dependency_dashboard"
	BucketHiveAdvisory        IssueBucket = "hive_advisory"
)

// IssueFacts is the issue-side evidence.
type IssueFacts struct {
	Bucket         IssueBucket // Actionable | Claimed | InProgress | CoveredByPR | Filtered(reason) | ReporterTriage
	FilteredReason string
	Claim          *ClaimFact
	LikelyDone     bool
	// Stalled is the dwell verdict: the sweep's stagelabels.Stalled over
	// the Store record, or, for an out-of-cycle fact, the `stage/stalled`
	// the issue already wears. The deriver keeps it only while the stage
	// stands still — a stage change restarts the clock.
	Stalled         bool
	CoveringPR      *Ref
	CoveringPRStage stagelabels.Stage // from the Store; None when unknown
	// CoveringPRNeverMerges says the covering pull request can never
	// deliver the work: it is a draft, or it carries a never-merge marker
	// (a do-not-merge label). Such a PR references the issue without being
	// able to land, so it is not a cover (hivecommons/hive#25907): the
	// issue derives its unclaimed stage — 010, not 040 — and stays
	// workable. The enumeration reads it off the claiming PR (draft flag
	// or label), and it clears itself the moment the PR is marked ready
	// and the label comes off.
	CoveringPRNeverMerges bool
	// ClosedPR is the pull request whose unmerged close an Uncovered fact
	// reports. The sink's enrichment never re-reads it as a still-open
	// cover (stagelabels.Record.CoveringPR) for the issue.
	ClosedPR *Ref
	// OpenChildren is the number of still-open sub-issues of a decomposed
	// parent (hivecommons/hive#12857). A parent waiting on children keeps
	// its stage with the wait named in the reason and is never stalled.
	OpenChildren int
	// The label-family verdicts below are resolved by the enumeration
	// (pkg/github reads the hive's configured hold, park, umbrella and
	// reporter-trust labels); the deriver only reads them, so it stays
	// free of configuration. Each is "" when the family is absent.
	//
	// HoldLabel is the hold-class label that pauses the issue (hold,
	// on-hold, do-not-merge/*, hive-pause/<id>, …; hivecommons/hive#13012).
	HoldLabel string
	// BlockedReason is set when the issue wears `blocked`: the
	// enumeration's reason ("blocked on owner/repo#N", "blocked until …")
	// or the bare label (hivecommons/hive#13093).
	BlockedReason string
	// NeedsHumanLabel names the needs-human label when Park.NeedsHuman is
	// set (the reason cites it).
	NeedsHumanLabel string
	// Blocker is the structured blocker kind recorded on the issue
	// (pkg/blocker: "capability:workflows-permission", …), "" when none.
	// A parked issue with a blocker stays 045 whatever direction a person
	// gave: no decision grants the App a permission
	// (hivecommons/hive#15099).
	Blocker string
	// BlockerShort is the blocker's pill text ("App lacks workflows
	// permission") for the reason.
	BlockerShort string
	// ApprovedDirectionLabel is the `approved-direction` label the issue
	// wears (a recorded /hive approve|decision), "" when absent. Next to
	// `needs-human` and a structured Blocker it is the stale one and the
	// writer clears it (hivecommons/hive#15099); next to a plain
	// `needs-human` the decision stands and the remainder is held for a
	// person out of the pipeline, not re-parked at 045
	// (hivecommons/hive#16579) — unless Park.DecisionSuperseded says a
	// newer, different decision is pending, when the ack is stale again
	// and the park re-derives 045 with it cleared.
	ApprovedDirectionLabel string
	// UmbrellaLabel is the never-claim label the issue carries
	// (governor.claims.never_claim_labels, default `epic`).
	UmbrellaLabel string
	// DiscussionLabel is the discussion signal the issue carries: the
	// proposal / design label (`proposal`, `kind/design`, `architecture
	// discussion`) or `rfc title` for an unlabelled issue whose title opens
	// with "[RFC]" / "RFC:"; "" when it carries none. An unclaimed issue
	// with one derives 018-open-for-discussion instead of 010/015; a live
	// claim or covering PR stages it as on any issue
	// (hivecommons/hive#17150, hivecommons/hive#18141).
	DiscussionLabel string
	// OperationalAlert is set when the issue is an infrastructure alert the
	// operations-family lanes file ("Workflow failure: …", "Startup Failure
	// Patrol"). Such an alert is operational work, not a question for a
	// person: it derives 010-actionable and a `needs-human` /
	// `needs-decision` label added later never parks it at 045.
	OperationalAlert bool
	// TriageAwaiting is why an actionable issue is still untriaged (015):
	// the reporter-trust awaiting label an untrusted author's issue carries
	// or the gate's reporter_triage bucket.
	TriageAwaiting string
	// AuthorTrusted is the enumeration's precomputed verdict that the
	// issue's author is trusted (one of the hive's own accounts, or an
	// author the reporter-trust predicate trusts; false when unknown). pkg/github reads
	// it when it resolves TriageAwaiting: a trusted author's issue carrying
	// the awaiting label is not untriaged (hivecommons/hive#13298), since a
	// triage bot such as Prow labels every new issue. The deriver itself
	// does not read it.
	AuthorTrusted bool
	// TriageAwaitingLabel is the reporter-trust awaiting label the issue
	// actually wears (`needs-triage` / `reporter_trust.awaiting_label`),
	// "" when it carries none. Separate from TriageAwaiting because a
	// claimed issue still wearing it derives 020, not 015, and the deriver
	// then asks the writer to clear the stale label in the same write
	// (hivecommons/hive#14586).
	TriageAwaitingLabel string
	// TriageClearYielded is set when the label came back after the hive
	// removed it once (stagelabels.Record.TriageClearYielded): another
	// writer owns it on this issue, so the deriver no longer asks for it
	// to be cleared (hivecommons/hive#18387).
	TriageClearYielded bool
	// StaleOpenPRLabel is the `has-open-pr` label the issue wears when the
	// issue sweep found, on a successful open-PR listing, that no open PR
	// links the issue any more; "" otherwise. The deriver asks the writer
	// to clear it in the same label write as the stage. Only the sweep sets
	// it: the evidence is its listing, so an out-of-cycle fact keeps the
	// label as found.
	StaleOpenPRLabel string
	// RemainderCovered says the workable remainder is empty: every item the
	// issue tracks is delivered, closed or brought by an open or merged
	// pull request (a release or port tracker fully picked up,
	// hivecommons/hive#22571). Such an issue rests at 040-covered-by-pr -
	// waiting on its items, offering no work - instead of falling back to
	// 010-actionable when the covering PRs merge, where it flapped between
	// the two stages, agents claimed it with nothing to do, and one was
	// advertised as a good first issue. The enumeration sets it from the
	// tracker evidence reads (pkg/github's withTrackerRemainderCovered); a
	// live claim still stages 020/030, so the fact only changes where an
	// unclaimed issue rests.
	RemainderCovered bool
	// StandingDirection says the owner gave a direction on the issue (the
	// hive's accepted `/hive decision` / `/hive approve` reply, the
	// `approved-direction` state) and no pull request opened after it has
	// covered the issue yet (hivecommons/hive#25980). A direction is an
	// instruction to do work, so it outranks the two "nothing left to do
	// here" rests an unclaimed issue can derive: the covered remainder of a
	// tracker (RemainderCovered) and a merged pull request awaiting
	// confirmation (LikelyDone), both of which describe evidence older than
	// the direction. The issue derives 010 / 015 naming the direction, so
	// the board and the scanner lane agree it is work. The enumeration
	// resolves it (pkg/github's withStandingDirection, from the stage
	// store's Record.StandingDirectionAt); holds, blocks, parks and a
	// covering open pull request still outrank it.
	StandingDirection bool
}

// ClaimFact is the live claim on an issue.
type ClaimFact struct {
	Holder string
	Kind   claims.Kind
	Until  time.Time
	// PRStarted is PR evidence behind the claim — the holder's PR request
	// named the issue, or its start marker named a branch / PR. Only a
	// claim with it derives 030-pr-in-progress; any other live claim,
	// an agent's included, derives 020-claimed (hivecommons/hive#13069).
	PRStarted bool
	PRRepo    string
	PRNumber  int
	// Partial says the covering PR references the issue without a closing
	// keyword ("Refs #N", "Part of #N") — it works the issue but does not
	// claim to finish it (hivecommons/hive#15008). The deriver still stages
	// 040 (the hive is on it; dispatch is withheld, #13747) but the reason
	// and the activity monitor say "addresses part of", never "covers".
	Partial bool
}

// PRFacts is the pull-request-side evidence.
type PRFacts struct {
	HeadSHA   string
	HeadFresh bool // nothing has reported on the head yet
	BaseRef   string
	// BackportOf names the item this change request is a backport of
	// ("owner/repo#number"), "" when it is none (#28729). A backport
	// follows the stream of its base branch like any item and names the
	// item it comes from, so a stream's gates can be read against the
	// origin's evidence once the evaluator enforces merge rules from the
	// bundle (#28660). The fact is pr.backport_of in the rules
	// vocabulary; the simulate surface fills it by hand until the
	// enumeration reads it from the item's text.
	BackportOf        string
	Conflicting       bool
	ChangesRequested  bool
	Checks            stagelabels.CheckSummary
	DCO               stagelabels.DCOState
	DCOGate           bool // repo enforces DCO on this head
	Review            ReviewFacts
	Soak, SoakElapsed time.Duration
	SharedCIIncident  int
	OneRuleEnforced   bool // decisions.one_rule.mode: enforce
	// BaseRedChecks are the head's failing checks that are also red on the
	// base branch tip; non-empty only when every failing check is (the PR
	// is then kept out of the repair stages with reason base-branch-red).
	BaseRedChecks []string
	// ForkGuardChecks are the head's failing checks that refuse the PR only
	// because it is from a fork; non-empty only when every failing check
	// does (the PR is then parked for a maintainer with reason fork-guard).
	ForkGuardChecks []string
	// HeldWorkflowRuns are the head's workflow runs GitHub holds for
	// approval that the hive did not approve (the PR is then parked for a
	// maintainer with reason workflow-approval-required:held-runs).
	HeldWorkflowRuns []int64
	Lanes            []LaneFact // automerge lane opinions, precedence order (self > trusted > contributor)
	// PostMerge is the observed post-merge pipeline status of a merged PR
	// (pipeline.status); nil when no observer reported on it.
	PostMerge *PostMergeFacts
	// Pass is what the sweep's own pass learned after the lanes spoke and
	// before the stage was written: the inputs of ApplyStageLabels' pure
	// post-steps (author-kind split, normalized-fixing guard, human route,
	// DCO override, adoption yield). Additive to the ADR-0025 shape; nil
	// when the sweep ran none of them. DerivePR reproduces the written
	// stage only from Facts, so the shadow comparison is written vs derived.
	Pass *PRPassFacts
}

// PRPassFacts carries the per-PR evidence the automerge stage pass gathers
// after resolveStage (forge reads, store state and live policy the lanes
// never see). Each field is one post-step's input, recorded as the pass
// read it; the deriver applies the same pure steps in the same order.
type PRPassFacts struct {
	// AuthorKind is stageAuthorKind's detection. The lanes record no kind,
	// so resolveStage classifies with it unknown and the pass splits the
	// 07x outcome by it afterwards; Facts.Author.Kind stays the lanes' view.
	AuthorKind authorkind.Kind
	// Prior is the store record before this pass (the normalized-fixing
	// guard reads Stage, Reason and ActivityHead).
	Prior *PriorStage
	// SentinelAlert says the PR wears the configured sentinel alert label;
	// AuthorKindByRegistry that AuthorKind is Clanker only through the
	// contributor registry (authorkind.RuleRegistry), a read that can fail;
	// HeadChecksGreen that the pass read the head's check digest and it
	// reports checks, none red, pending or missing, DCO not failing.
	// SplitByAuthorKind sends an agent's fork-workflow-update back to it
	// only when the head is green, no alert stands and the kind does not
	// rest on the registry. AuthorUpdateLapsed says that branch update went
	// unpushed for the 072 dwell spent at 072 on this head, so the PR goes
	// back to the 085 hand-off (AuthorUpdateLapsedStage).
	//
	// The first three are left out of JSON, and so of stageWriteEvidence:
	// a sentinel label or a check digest is not flap evidence today.
	// AuthorUpdateLapsed is evidence, but only when set (omitempty), so the
	// serialised evidence of every other PR is byte for byte what it was.
	// It must count: the lapse moves a head off 072 on the same head with
	// the same verdict and checks, which is new evidence (the dwell ran
	// out), not a flap. Left out, suppressStageFlap read it as the reversal
	// of the 085 to 072 write that started the clock whenever that write
	// was inside stageFlapWindow, and held the PR at 072.
	SentinelAlert        bool `json:"-"`
	AuthorKindByRegistry bool `json:"-"`
	HeadChecksGreen      bool `json:"-"`
	AuthorUpdateLapsed   bool `json:",omitempty"`
	// DraftTakeover says the takeover clock ran out on a contributor's draft
	// at this head, so the draft is staged at 072 for the adoption to act on
	// (SplitByAuthorKind) instead of having no stage. Evidence only when set,
	// like AuthorUpdateLapsed (hivecommons/hive#27329).
	DraftTakeover bool `json:",omitempty"`
	// Route is the human-route evidence (stagelabels.RouteHuman's input)
	// when the resolved opinion was a hand-off (085/090); nil otherwise.
	Route *stagelabels.Evidence
	// DCO is the pass's own commit check for the head and whether the repo
	// enforces it (the 07x override); SquashUnsafeHive counts hive commits a
	// squash merge would misattribute; AuthorIsApp says the author is this
	// App (the attribution override applies only when it is not).
	DCO              stagelabels.DCOState
	DCOKnown         bool
	DCORequired      bool
	SquashUnsafeHive int
	AuthorIsApp      bool
	// MergeCommit is the pass's merge-method verdict for the head:
	// MergeCommitWanted when it elected a merge commit (mixed authorship,
	// each commit self-signed, role/trusted, repo not squash-only), in
	// which case the attribution override does not apply and the writer
	// puts `merge-method/merge` on; NotWanted takes it off; Unknown (commit
	// check not read) leaves it as found.
	MergeCommit stagelabels.MergeCommitState
	// SignoffHiveCaused says the hive, not the author, put the squash-unsafe
	// commits on the head (mixed authorship, or a head the hive pushed) and
	// no merge commit was elected: the attribution override parks the PR at
	// 085 for a maintainer instead of returning it to its author.
	SignoffHiveCaused bool
	// AdoptionLive is prev.AdoptionLive(head): the hive owns the PR, so a
	// stage that yields to adoption reads 074. EscalationReason is set when
	// the stalled-adoption escape moved it to 085 instead, or when the pass
	// held that escalation against a weak opinion (HoldsEscalation).
	AdoptionLive     bool
	EscalationReason string
	// AuthorsTurn is set when a person returned a live adoption's head to
	// its author and the hive cannot push it (a fork it declined to
	// re-home): every stage that would yield to the adoption reads the
	// author's fixing stage (071/072) instead, so the PR holds one stage
	// for the 072 dwell from the decision whatever the lane read, with the
	// decision's reason (human-changes-requested). It is set only with
	// AdoptionLive false.
	AuthorsTurn bool
	// ForkEscalationReason is set when a fork PR the hive declined to adopt
	// waited at 072 past the stage dwell and the pass moved it to 085, or
	// held that escalation against a weak opinion.
	ForkEscalationReason string
	// AuthorRepliedReason is the 085 reason (stagelabels.AuthorRepliedReason)
	// when the hive held this head's automatic adoption because the PR's
	// author replied on the PR after the nudge, and no person has answered
	// since: whatever stage the lanes read, short of a terminal one or a
	// live adoption, the head stays at 085 so a maintainer decides instead
	// of the hive taking the PR over, and the park does not flap while
	// checks re-run on the head. "" otherwise.
	AuthorRepliedReason string
	// AdoptionRefusedReason is set when the record holds a terminal
	// refusal of a delegated supersede at this head
	// (stagelabels.AdoptBlockedSupersedeConflict): the PR keeps its lane's
	// fixing stage but the reason names the failed replay, not the
	// generic conflict, so the owner sees why the copy never opened.
	AdoptionRefusedReason string
	// RebaseFailedTwice is set on the hive's own adoption copy when it
	// still conflicts after the fixer's two rebase-resolve attempts: the
	// PR reads 085 with stagelabels.LaneReasonRebaseFailedTwice so a
	// person decides (hivecommons/hive#15307).
	RebaseFailedTwice bool
	// BotAuthorFinding is the PR author's login when another bot opened
	// the PR and the reviewer asked for changes on its head: the PR reads
	// 085 with stagelabels.LaneReasonBotAuthorFinding instead of returning
	// to an author that cannot act on a review.
	BotAuthorFinding string
	// BotAuthorOptionalRed is the 085 reason
	// (stagelabels.BotAuthorOptionalRedReason) when another bot opened the
	// PR, a lane handed it to a person because only a person merges it, and
	// the only red checks on its head failed and are ones the base branch
	// does not require; or the prior reason, kept while those checks re-run
	// on the same head. The person has to merge it, the merge-request relay
	// refuses a PR with any failed check, and the hive does not fix a bot's
	// branch, so a person decides instead of the PR waiting on a fixing
	// stage nobody works. It applies only where BotAuthorOptionalRedApplies
	// holds for the route's evidence. "" otherwise.
	BotAuthorOptionalRed string
	// FixerExhausted is the attempt count when the review fix dispatcher
	// refuses another fix for this hive-authored PR, or for a contributor's
	// PR the hive adopted in place, because the re-engagement cap is spent:
	// the PR reads 085 with stagelabels.FixerExhaustedReason(n) so a person
	// decides instead of the row claiming "Fixing" (or 074 adopted-by-hive)
	// with nobody on it (hivecommons/hive#15744).
	FixerExhausted int
	// HumanDecisionBlocked is set when the PR's fixer is exhausted but
	// what holds the PR is a person's decision (a requires_human verdict,
	// a decision question, a decision lane reason, or a needs-decision
	// label): the spent attempts do not count, so the PR parks at 085 for
	// the decision instead of being re-authored or closed as superseded
	// (hivecommons/hive#21806).
	HumanDecisionBlocked bool
	// Reauthoring is the issue the hive is re-authoring this PR for after
	// its fixer gave up: the PR is closed as superseded and a fresh hive
	// PR opens for that issue from the current base, so the PR stays on
	// its fixing stage with stagelabels.ReauthoringReason(issue) rather
	// than parking at 085 (a hive agent's PR needs no re-author pill).
	// Zero when no re-author is under way.
	Reauthoring int
	// RecoveryUnauthorized is an observed exact-head CI recovery permission
	// refusal. It parks the item without treating infrastructure as source work.
	RecoveryUnauthorized string
	// CIRerunParked is the 085 reason for a head whose bounded CI re-run was
	// refused (unauthorized:rerun-ci), is spent (ci-rerun-exhausted:<runs>) or
	// has only cancelled runs left (ci-rerun-cancelled:<runs>);
	// "" when neither.
	CIRerunParked string
	// FixerExcluded is true when no fix job is active and the dispatcher
	// bars one for any reason (exhausted, no enabled fixer, …): a stale
	// answered decision on the same head must not pull the PR back from
	// 085 to 070 and strip stage/stalled (hivecommons/hive#15744).
	FixerExcluded bool
	// Stalled is the pass's dwell verdict (stagelabels.StalledWith over the
	// store record after this pass's Observe); KindLabels are the
	// configured author/<kind> names. Both are outputs of the pass the
	// writer needs on the Desired, so the Decision carries them through;
	// before they were recorded here an enforce-mode pass never wrote
	// stage/stalled on a PR and ignored custom author-kind names.
	Stalled    bool
	KindLabels authorkind.Names
}

// PriorStage is the store record a pass started from.
type PriorStage struct {
	Stage        stagelabels.Stage
	Reason       string
	ActivityHead string
	// AdmittedHead is the head a trusted person admitted (`/hive decision
	// approve`); it releases a same-head 085 hold (#16974).
	AdmittedHead string
	// AuthorUpdateOwedHead is the head the record's owed branch-update
	// clock is set for (stagelabels.Record.AuthorUpdateOwedHead): an
	// agent's fork-workflow-update head already sent back at 072, which a
	// pass that lost the verdict keeps there (SplitByAuthorKind).
	AuthorUpdateOwedHead string
}

// ReviewFacts is THE "what counts as reviewed" fact (ADR-0025 Decision §6).
type ReviewFacts struct {
	ReviewPaused  bool
	State         stagelabels.VerdictState // folded for HeadSHA
	Verdict       string                   // raw swarm verdict, "" when none
	VerdictKnown  bool
	HumanApprover string // trusted human whose APPROVED review matches HeadSHA
	// HumanChangeRequester is the trusted human whose change request
	// (review or `/hive decision <text>`) stands against HeadSHA; it
	// outranks a requires_human verdict on the same head (#14679).
	HumanChangeRequester string
	HumanReviews         int // review submissions by people on this head
	HumanReviewsKnown    bool
	// DecisionRequested is set when the swarm's requires_human verdict was a
	// maintainer decision request (recorded reason
	// contributor-lane:decision-requested rather than
	// reviewer-verdict:requires_human). Additive to the ADR-0025 shape: the
	// legacy verdict carries it as a separate flag the deriver reads.
	DecisionRequested bool
	// DecisionAnswered is set when a trusted human answered the verdict on
	// HeadSHA (`/hive decision` or a change-request review); DecisionDirective
	// is approve or changes_requested. The answer is what keeps a
	// decision-requested head out of 085 on every later derivation
	// (hivecommons/hive#14679).
	DecisionAnswered  bool
	DecisionDirective string
	// BundleHead / BundleComplete / BundleVerdict are the verified review
	// evidence bundle's own reading for the head (not review-verdicts.json):
	// the head it covers, whether every configured perspective posted for
	// it, and its aggregate approve / changes_requested / requires_human.
	// A complete changes_requested bundle is a decision, so the deriver
	// sends the head to its fixing stage instead of leaving it at 050
	// (hivecommons/hive#25460). BundleHead must equal HeadSHA.
	BundleHead     string
	BundleComplete bool
	BundleVerdict  string
}

// LaneFact is one automerge lane's view of the PR this cycle. It is the
// typed form of today's stageObservation + stageDetail; the automerge adapter
// fills it, the PR deriver reads it.
type LaneFact struct {
	Lane          string // "self-authored" | "trusted-author" | <contributor tier>
	Reason        string // lane skip/admission reason (today's reason constants)
	Err           bool
	Merged        bool
	Role          stagelabels.Role
	RedChecks     []string // completed-red non-required checks on RedChecksHead
	RedChecksHead string
}
