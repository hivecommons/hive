package stageengine

import (
	"strings"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// EvalFactsFromEngine adapts stageengine.Facts (the engine's existing fact
// corpus) into forge-neutral EvalFacts and Cap.
func EvalFactsFromEngine(f Facts, hiveLevel int, repoOverride *int) (EvalFacts, Cap) {
	opener := openerFromEngine(f.Author)
	cap := CapForRepo(hiveLevel, repoOverride, opener)

	ef := EvalFacts{
		Kind:               f.Ref.Kind,
		Open:               f.Open,
		Merged:             f.Merged,
		Draft:              f.Draft,
		Labels:             append([]string(nil), f.Labels...),
		HeldByPerson:       len(f.Park.Holds) > 0,
		NeedsHuman:         f.Park.NeedsHuman || f.Park.DecisionLabel != "",
		DecisionRequested:  f.Park.DecisionLabel != "",
		DecisionQuestion:   f.Park.DecisionQuestion,
		DecisionSuperseded: f.Park.DecisionSuperseded,
		SentinelFlag:       f.Park.Sentinel,
	}
	if len(f.Park.Holds) > 0 {
		ef.HoldLabel = f.Park.Holds[0]
		ef.HoldReason = "held: " + strings.Join(f.Park.Holds, ", ")
	}

	if f.Issue != nil {
		iss := f.Issue
		if iss.HoldLabel != "" {
			ef.HeldByPerson = true
			ef.HoldLabel = iss.HoldLabel
			ef.HoldReason = "held: " + iss.HoldLabel
		}
		if iss.BlockedReason != "" {
			ef.Blocked = true
			ef.BlockedReason = iss.BlockedReason
		}
		if iss.NeedsHumanLabel != "" && f.Park.NeedsHuman {
			ef.NeedsHumanReason = "held for a person: " + iss.NeedsHumanLabel
		} else if f.Park.DecisionLabel != "" {
			ef.NeedsHumanReason = "parked on a person: " + f.Park.DecisionLabel
		}
		coveringNum := 0
		if iss.CoveringPR != nil {
			coveringNum = iss.CoveringPR.Number
		}
		partial := iss.Claim != nil && iss.Claim.Partial
		claimed := iss.Claim != nil || iss.Bucket == BucketClaimed || iss.Bucket == BucketInProgress
		prStarted := iss.Claim != nil && iss.Claim.PRStarted
		var claimHolder string
		if iss.Claim != nil {
			claimHolder = iss.Claim.Holder
		}
		if ef.Issue == nil {
			ef.Issue = &EvalIssueFacts{}
		}
		ef.Issue.Bucket = iss.Bucket
		ef.Issue.FilteredReason = iss.FilteredReason
		ef.Issue.TriagePending = iss.TriageAwaiting != "" || iss.Bucket == BucketReporterTriage
		ef.Issue.TriageReason = iss.TriageAwaiting
		ef.Issue.Claimed = claimed
		ef.Issue.ClaimHolder = claimHolder
		if iss.Claim != nil {
			ef.Issue.ClaimKind = iss.Claim.Kind
		}
		ef.Issue.PRStarted = prStarted
		ef.Issue.CoveredByPR = iss.Bucket == BucketCoveredByPR || iss.CoveringPR != nil
		ef.Issue.CoveringPRNumber = coveringNum
		ef.Issue.CoveringPRStage = iss.CoveringPRStage
		ef.Issue.CoveringPRPartial = partial
		ef.Issue.CoveringPRNeverMerges = iss.CoveringPRNeverMerges
		ef.Issue.RemainderCovered = iss.RemainderCovered
		ef.Issue.LikelyDone = iss.LikelyDone
		ef.Issue.StandingDirection = iss.StandingDirection
		ef.Issue.OpenChildren = iss.OpenChildren
		ef.Issue.DiscussionLabel = iss.DiscussionLabel
		ef.Issue.UmbrellaLabel = iss.UmbrellaLabel
		ef.Issue.OperationalAlert = iss.OperationalAlert
		ef.Issue.PossiblyExists = f.Park.PossiblyExists
		ef.Issue.Stalled = iss.Stalled
		ef.Issue.ApprovedDirection = iss.ApprovedDirectionLabel != "" || f.Park.ApprovedDirection
		ef.Issue.Blocker = iss.Blocker
		ef.Issue.BlockerShort = iss.BlockerShort
	}

	if f.PR != nil {
		pr := f.PR
		ep := &EvalPRFacts{
			Checks:                   checksFromEngine(pr.Checks),
			Approved:                 reviewFromEngine(pr.Review.State),
			ChangesRequested:         pr.ChangesRequested || pr.Review.State == stagelabels.VerdictChangesRequested,
			HumanApproved:            pr.Review.HumanApprover != "",
			HumanApprover:            pr.Review.HumanApprover,
			HumanChangesRequested:    pr.Review.HumanChangeRequester != "",
			Conflicting:              boolToTri(pr.Conflicting),
			BehindBase:               TriUnknown,
			Mergeable:                TriYes,
			BaseBranchRed:            len(pr.BaseRedChecks) > 0,
			SharedCIIncident:         pr.SharedCIIncident > 0,
			ForkGuard:                len(pr.ForkGuardChecks) > 0,
			WorkflowRunNeedsApproval: len(pr.HeldWorkflowRuns) > 0,
			HumanOnlyReason:          f.Park.HumanOnlyReason,
		}
		if pr.Conflicting {
			ep.Conflicting = TriYes
			ep.Mergeable = TriNo
		} else {
			ep.Conflicting = TriNo
		}
		// The engine's fact corpus carries CI through lane reasons when no
		// forge read filled PRFacts.Checks (the golden corpus is exactly
		// that shape): classify the lane vocabulary with the package's own
		// CI classifier so Evaluate sees red and pending, not unknown.
		if ep.Checks == ChecksUnknown {
			for _, lane := range pr.Lanes {
				switch ClassifyCIReason(lane.Reason) {
				case CIReasonRed:
					ep.Checks = ChecksFailed
				case CIReasonPending:
					if ep.Checks != ChecksFailed {
						ep.Checks = ChecksPending
					}
				}
			}
			// The human-route evidence gathers the head's check digest when
			// the lane observations could not; it is the same CheckSummary
			// a forge read would have filled in.
			if pr.Pass != nil && pr.Pass.Route != nil && pr.Pass.Route.Checks.Known {
				ep.Checks = checksFromEngine(pr.Pass.Route.Checks)
			}
		}
		if pr.Review.DecisionRequested && !pr.Review.DecisionAnswered {
			ef.DecisionRequested = true
			ef.DecisionQuestion = pr.Review.Verdict
		}
		if pr.Review.State == stagelabels.VerdictRequiresHuman {
			ef.SecurityReviewRequiresPerson = true
		}
		if pr.Soak > 0 && pr.SoakElapsed < pr.Soak {
			ep.SoakRemaining = true
		}
		for _, lane := range pr.Lanes {
			if lane.Reason == prstage.AutoMergeReasonMergeQueueRequired {
				ep.MergeQueued = true
			}
			if strings.HasPrefix(lane.Reason, prstage.MergeTrainReasonPrefix) {
				if train, ok := prstage.ParseMergeTrain(lane.Reason); ok {
					switch train.State {
					case prstage.MergeTrainStateRebasing:
						ep.Conflicting = TriYes
						ep.Mergeable = TriNo
					case prstage.MergeTrainStateRebaseExhausted:
						ep.Conflicting = TriYes
						ep.FixExhausted = true
					case prstage.MergeTrainStateClaimConflict:
						ep.FiledForHelpReason = "claim conflict"
					case prstage.MergeTrainStateDuplicateOf:
						ep.Superseded = true
					case prstage.MergeTrainStateAdmitted, prstage.MergeTrainStateQueuedBehind, prstage.MergeTrainStateFront:
						ep.MergeQueued = true
					}
				}
			}
			if strings.HasPrefix(lane.Reason, "base-refresh:") {
				ep.BaseRefresh = true
				ep.BaseRefreshReason = lane.Reason
				ep.BehindBase = TriYes
			}
			if strings.HasPrefix(lane.Reason, prstage.FiledForHelpReasonPrefix) {
				ep.FiledForHelpReason = lane.Reason
			}
			if lane.Reason == prstage.AutoMergeReasonBehindBudgetExhausted {
				ep.FiledForHelpReason = lane.Reason
			}
			if lane.Reason == prstage.AutoMergeReasonHumanMergePath {
				ep.MergeKind = askpolicy.MergeKindHumanMergePath
			}
			if lane.Reason == prstage.AutoMergeReasonWorkflowPermission || lane.Reason == prstage.ContributorLaneReasonWorkflowPath {
				ep.MergeKind = askpolicy.MergeKindWorkflowFiles
			}
			if lane.Reason == prstage.ContributorLaneReasonTestsRemoved {
				ep.MergeKind = askpolicy.MergeKindTestsRemoved
			}
			if lane.Reason == prstage.AutoMergeReasonSentinelDecision {
				ef.SentinelFlag = true
			}
		}
		if pr.Pass != nil {
			if pr.Pass.AuthorKind != authorkind.Unknown && opener.Class == OpenerUnknown {
				a := f.Author
				a.Kind = pr.Pass.AuthorKind
				a.SelfAuthored = pr.Pass.AuthorIsApp
				cap.Opener = openerFromEngine(a)
			}
			ep.AuthorUpdateLapsed = pr.Pass.AuthorUpdateLapsed
			ep.AdoptionLive = pr.Pass.AdoptionLive
			ep.AuthorsTurn = pr.Pass.AuthorsTurn
			ep.DraftTakeover = pr.Pass.DraftTakeover
			ep.EscalationReason = pr.Pass.EscalationReason
			ep.ForkEscalationReason = pr.Pass.ForkEscalationReason
			ep.AuthorRepliedReason = pr.Pass.AuthorRepliedReason
			if pr.Pass.SentinelAlert {
				ef.SentinelFlag = true
			}
		}
		ef.PR = ep
	}

	return ef, cap
}

func openerFromEngine(a AuthorFacts) Opener {
	op := Opener{
		Trusted: a.Role == stagelabels.RoleTrusted,
	}
	if a.SelfAuthored || a.Kind == authorkind.Hive {
		op.Class = OpenerHive
		op.Trusted = true
		return op
	}
	switch a.Kind {
	case authorkind.Clanker:
		op.Class = OpenerContributor
	case authorkind.Human:
		op.Class = OpenerPerson
	default:
		op.Class = OpenerUnknown
	}
	return op
}

// checksFromEngine maps the engine's CheckSummary into the forge-neutral
// ChecksState, mirroring checksName: an unreadable head is unknown, a red or
// missing required check is never green, and pending means still owed.
func checksFromEngine(c stagelabels.CheckSummary) ChecksState {
	switch {
	case !c.Known:
		return ChecksUnknown
	case len(c.Red) > 0:
		return ChecksFailed
	case len(c.Missing) > 0, c.Pending > 0:
		return ChecksPending
	}
	return ChecksPassed
}

func reviewFromEngine(r stagelabels.VerdictState) TriState {
	switch r {
	case stagelabels.VerdictApproved:
		return TriYes
	case stagelabels.VerdictChangesRequested, stagelabels.VerdictRequiresHuman, stagelabels.VerdictUnavailable:
		return TriNo
	default:
		return TriUnknown
	}
}

func boolToTri(b bool) TriState {
	if b {
		return TriYes
	}
	return TriNo
}

// NonGitHubForgeInput represents a non-GitHub forge adapter's neutral inputs:
// token-user identity (no GitHub App), commit statuses only (no check runs),
// and no native merge queue.
type NonGitHubForgeInput struct {
	TokenUser        string // the hive's token user login on this forge
	AuthorLogin      string // who opened the change request
	AuthorTrusted    bool
	Open             bool
	Merged           bool
	Draft            bool
	TargetBranch     string
	HeadCommit       string
	CommitStatuses   []string // "success", "pending", "failure", "error", or empty
	Approved         TriState
	ChangesRequested bool
	Conflicting      TriState
	Mergeable        TriState
	HiveLevel        int
	RepoLevel        *int
}

// EvalFactsFromNonGitHubAdapter turns a non-GitHub forge's observations into
// the same forge-neutral EvalFacts and Cap that Evaluate consumes.
func EvalFactsFromNonGitHubAdapter(in NonGitHubForgeInput) (EvalFacts, Cap) {
	op := Opener{Class: OpenerPerson, Trusted: in.AuthorTrusted}
	if in.TokenUser != "" && strings.EqualFold(strings.TrimSpace(in.AuthorLogin), strings.TrimSpace(in.TokenUser)) {
		op = Opener{Class: OpenerHive, Trusted: true}
	} else if strings.TrimSpace(in.AuthorLogin) == "" {
		op = Opener{Class: OpenerUnknown}
	}
	cap := CapForRepo(in.HiveLevel, in.RepoLevel, op)

	checks := ChecksUnknown
	if len(in.CommitStatuses) > 0 {
		checks = ChecksPassed
		for _, s := range in.CommitStatuses {
			switch strings.ToLower(strings.TrimSpace(s)) {
			case "failure", "error":
				checks = ChecksFailed
			case "pending":
				if checks != ChecksFailed {
					checks = ChecksPending
				}
			case "success":
				// keep
			default:
				if checks == ChecksPassed {
					checks = ChecksUnknown
				}
			}
		}
	}

	return EvalFacts{
		Kind:         stagelabels.PRItem,
		Open:         in.Open,
		Merged:       in.Merged,
		Draft:        in.Draft,
		TargetBranch: in.TargetBranch,
		HeadCommit:   in.HeadCommit,
		PR: &EvalPRFacts{
			Checks:           checks,
			Approved:         in.Approved,
			ChangesRequested: in.ChangesRequested,
			Conflicting:      in.Conflicting,
			Mergeable:        in.Mergeable,
		},
	}, cap
}
