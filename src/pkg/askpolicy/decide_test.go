package askpolicy

import (
	"strings"
	"testing"
	"time"
)

// readyPR is a pull request with nothing mechanical left.
func readyPR(author Trust) Facts {
	return Facts{Kind: KindPR, Author: author, CI: CIGreen, ReviewFinished: true}
}

func with(f Facts, change func(*Facts)) Facts {
	change(&f)
	return f
}

// TestDecideAsksOnlyInTheFiveCases is the state table of the rule
// (hivecommons/hive#27691): one row per case that asks, and one per case named
// as never an ask.
func TestDecideAsksOnlyInTheFiveCases(t *testing.T) {
	cases := []struct {
		name  string
		facts Facts
		want  AskKind // "" means nobody is asked
	}{
		// 1. Security flag.
		{"sentinel flag on a ready hive pull request", with(readyPR(TrustHive), func(f *Facts) { f.SentinelFlag = true }), AskPRSecurity},
		{"security review wants a person", with(readyPR(TrustHive), func(f *Facts) { f.SecurityReviewRequiresPerson, f.ReviewFinished = true, false }), AskPRSecurity},
		{"sentinel flag while CI is red: fix first", with(readyPR(TrustHive), func(f *Facts) { f.SentinelFlag, f.CI = true, CIRed }), ""},
		{"sentinel flag while it conflicts: fix first", with(readyPR(TrustHive), func(f *Facts) { f.SentinelFlag, f.Conflicting = true, true }), ""},
		{"sentinel flag before the review started: review first", with(readyPR(TrustHive), func(f *Facts) { f.SentinelFlag, f.ReviewFinished = true, false }), ""},
		{"sentinel flag where no review is coming", with(readyPR(TrustHive), func(f *Facts) { f.SentinelFlag, f.ReviewFinished, f.NoReviewComing = true, false, true }), AskPRSecurity},
		{"sentinel flag on a head behind its base", with(readyPR(TrustHive), func(f *Facts) { f.SentinelFlag, f.BehindBase = true, true }), AskPRSecurity},
		// Changes are owed: nobody is asked, whatever else stands on it
		// (hivecommons/hive#28794).
		{"sentinel flag, changes requested", with(readyPR(TrustHive), func(f *Facts) { f.SentinelFlag, f.ChangesRequested = true, true }), ""},
		{"security review wants a person, changes requested", with(readyPR(TrustUntrusted), func(f *Facts) { f.SecurityReviewRequiresPerson, f.ChangesRequested = true, true }), ""},
		{"the review asks the owner a question, changes requested", with(readyPR(TrustHive), func(f *Facts) { f.ReviewOwnerQuestion, f.ChangesRequested = "Which one?", true }), ""},
		{"security review wants a person, a person requested changes", with(readyPR(TrustUntrusted), func(f *Facts) { f.SecurityReviewRequiresPerson, f.PersonChangeRequest = true, true }), ""},
		{"security review wants a person on the head pushed since", with(readyPR(TrustUntrusted), func(f *Facts) {
			f.SecurityReviewRequiresPerson, f.PersonChangeRequest, f.PushedSinceChangeRequest = true, true, true
		}), AskPRSecurity},
		{"sentinel flag on a superseded pull request", with(readyPR(TrustHive), func(f *Facts) { f.SentinelFlag, f.Superseded = true, true }), ""},
		{"security review wants a person, CI red: fix first", with(readyPR(TrustHive), func(f *Facts) { f.SecurityReviewRequiresPerson, f.CI = true, CIRed }), ""},
		{"a trust hold on the person behind the work asks at once", Facts{Kind: KindPR, Author: TrustHive, CI: CIPending, AuthorHold: true}, AskPRUntrustedAuthor},
		{"a trust hold on a draft: not yet", Facts{Kind: KindPR, Author: TrustHive, Draft: true, AuthorHold: true}, ""},
		{"unreadable files, security unknown", with(readyPR(TrustHive), func(f *Facts) { f.Unreadable, f.SecurityUnknown, f.CI = "the changed files", true, CIPending }), AskPRSecurity},
		{"unreadable files on a flagged pull request", with(readyPR(TrustHive), func(f *Facts) { f.Unreadable, f.SentinelFlag = "the changed files", true }), AskPRSecurity},
		{"unreadable files, known not security-relevant", with(readyPR(TrustHive), func(f *Facts) { f.Unreadable = "the reviews" }), ""},

		// 2. Untrusted author, otherwise ready.
		{"outside contributor, ready", readyPR(TrustUntrusted), AskPRUntrustedAuthor},
		{"author the hive cannot place, ready", readyPR(TrustUnknown), AskPRUntrustedAuthor},
		{"outside contributor, CI red", with(readyPR(TrustUntrusted), func(f *Facts) { f.CI = CIRed }), ""},
		{"outside contributor, CI running", with(readyPR(TrustUntrusted), func(f *Facts) { f.CI = CIPending }), ""},
		{"outside contributor, review unfinished", with(readyPR(TrustUntrusted), func(f *Facts) { f.ReviewFinished = false }), ""},
		{"outside contributor, changes requested", with(readyPR(TrustUntrusted), func(f *Facts) { f.ChangesRequested = true }), ""},
		{"outside contributor, conflicting", with(readyPR(TrustUntrusted), func(f *Facts) { f.Conflicting = true }), ""},
		{"outside contributor, sign-off missing", with(readyPR(TrustUntrusted), func(f *Facts) { f.SignOffMissing = true }), ""},
		{"outside contributor, draft", with(readyPR(TrustUntrusted), func(f *Facts) { f.Draft = true }), ""},
		{"outside contributor, CI waits for a run approval", with(readyPR(TrustUntrusted), func(f *Facts) { f.CI, f.ReviewFinished, f.WorkflowRunNeedsApproval = CIPending, false, true }), AskPRUntrustedAuthor},
		{"trusted author, run approval pending: not an ask", with(readyPR(TrustTrusted), func(f *Facts) { f.CI, f.WorkflowRunNeedsApproval = CIPending, true }), ""},
		{"outside contributor pushed after a maintainer's change request", with(readyPR(TrustUntrusted), func(f *Facts) { f.PersonChangeRequest, f.PushedSinceChangeRequest = true, true }), AskPRUntrustedAuthor},

		// 3. Triage.
		{"issue waiting for triage", Facts{Kind: KindIssue, TriagePending: true}, AskIssueTriage},
		{"issue with triage accepted", Facts{Kind: KindIssue}, ""},

		// 4. Options or a recommendation.
		{"issue with proposed options", Facts{Kind: KindIssue, Options: 2, ChoiceOwed: true}, AskIssueChoice},
		{"issue with a recommendation", Facts{Kind: KindIssue, Recommendation: true, ChoiceOwed: true}, AskIssueChoice},
		{"issue whose choice was made", Facts{Kind: KindIssue, Options: 2}, ""},
		{"issue with proposed options the hive's own open pull request closes", Facts{Kind: KindIssue, Options: 2, ChoiceOwed: true, OwnOpenPR: 12}, ""},
		{"untriaged issue the hive's own open pull request closes", Facts{Kind: KindIssue, TriagePending: true, OwnOpenPR: 12}, AskIssueTriage},
		{"bare 'a person must decide' with nothing proposed", Facts{Kind: KindIssue, ChoiceOwed: true}, ""},
		{"decision reserved to a maintainer, nothing proposed yet", Facts{Kind: KindIssue, ReservedToMaintainer: true, ChoiceOwed: true}, ""},

		// 5. A kind the hive may not merge.
		{"ready hive pull request on a human-merge path", with(readyPR(TrustHive), func(f *Facts) { f.MergeKind = MergeKindHumanMergePath }), AskPRHiveMayNotMerge},
		{"ready forward-merge pull request", with(readyPR(TrustHive), func(f *Facts) { f.MergeKind = MergeKindForwardMerge }), AskPRHiveMayNotMerge},
		{"human-merge kind, CI red: not yet", with(readyPR(TrustHive), func(f *Facts) { f.MergeKind, f.CI = MergeKindHumanMergePath, CIRed }), ""},
		{"a merge kind outside the fixed list", with(readyPR(TrustHive), func(f *Facts) { f.MergeKind = MergeKind("because-i-said-so") }), ""},
		{"trusted author pushed after a maintainer's change request (temporary)", with(readyPR(TrustTrusted), func(f *Facts) { f.PersonChangeRequest, f.PushedSinceChangeRequest = true, true }), AskPRHiveMayNotMerge},
		{"a repository the hive does not merge on", with(readyPR(TrustHive), func(f *Facts) { f.PersonMerges = true }), AskPRHiveMayNotMerge},
		{"a repository the hive does not merge on, a lane kind names it better", with(readyPR(TrustHive), func(f *Facts) { f.PersonMerges, f.MergeKind = true, MergeKindWorkflowFiles }), AskPRHiveMayNotMerge},
		{"an outside contributor on a repository the hive does not merge on", with(readyPR(TrustUntrusted), func(f *Facts) { f.PersonMerges = true }), AskPRUntrustedAuthor},

		// Never an ask.
		{"ready hive pull request", readyPR(TrustHive), ""},
		{"ready trusted pull request", readyPR(TrustTrusted), ""},
		{"red CI", with(readyPR(TrustHive), func(f *Facts) { f.CI = CIRed }), ""},
		{"cancelled CI", with(readyPR(TrustHive), func(f *Facts) { f.CI = CICancelled }), ""},
		{"flaky checks", with(readyPR(TrustHive), func(f *Facts) { f.CI, f.FlakyOnly = CIRed, true }), ""},
		{"merge conflict", with(readyPR(TrustHive), func(f *Facts) { f.Conflicting = true }), ""},
		{"stale base", with(readyPR(TrustHive), func(f *Facts) { f.BehindBase = true }), ""},
		{"missing sign-off", with(readyPR(TrustHive), func(f *Facts) { f.SignOffMissing = true }), ""},
		{"worker reports nothing it can change", with(readyPR(TrustHive), func(f *Facts) { f.CI, f.WorkerFailed = CIRed, true }), ""},
		{"lapsed claim", Facts{Kind: KindIssue, ClaimLapsed: true}, ""},
		{"idle draft", with(readyPR(TrustHive), func(f *Facts) { f.Draft = true }), ""},
		{"failing bot pull request", with(readyPR(TrustTrusted), func(f *Facts) { f.BotAuthor, f.CI = true, CIRed }), ""},
		{"maintainer's change request, no push yet", with(readyPR(TrustTrusted), func(f *Facts) { f.PersonChangeRequest = true }), ""},
		{"non-security perspective wants a person", with(readyPR(TrustHive), func(f *Facts) { f.ReviewRequiresPerson = true }), ""},
		{"blocked dependency", Facts{Kind: KindIssue, BlockedOn: "#12"}, ""},
		{"review not finished", with(readyPR(TrustHive), func(f *Facts) { f.ReviewFinished = false }), ""},
		{"superseded draft", with(readyPR(TrustUntrusted), func(f *Facts) { f.Superseded = true }), ""},
		{"worker failure report on an issue", Facts{Kind: KindIssue, WorkerFailed: true}, ""},
		{"finished branch with no pull request", Facts{Kind: KindIssue, BranchPushedNoPR: true, WorkerFailed: true}, ""},
		{"a repository the hive does not merge on, CI red: not yet", with(readyPR(TrustHive), func(f *Facts) { f.PersonMerges, f.CI = true, CIRed }), ""},
		{"a repository the hive does not merge on, the owner already approved", with(readyPR(TrustHive), func(f *Facts) { f.PersonMerges, f.OwnerApproved = true, true }), ""},

		// A person's hold and a finished item ask nothing.
		{"held, with a sentinel flag", with(readyPR(TrustUntrusted), func(f *Facts) { f.Held, f.SentinelFlag = true, true }), ""},
		{"finished", with(readyPR(TrustUntrusted), func(f *Facts) { f.Finished = true }), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Decide(tc.facts)
			switch {
			case tc.want == "" && got != nil:
				t.Fatalf("Decide asked %q (%s); want nobody asked", got.Kind, got.Reason)
			case tc.want != "" && got == nil:
				t.Fatalf("Decide asked nobody; want %q", tc.want)
			case tc.want != "" && got.Kind != tc.want:
				t.Fatalf("Decide asked %q; want %q", got.Kind, tc.want)
			}
			if got != nil && got.Reason == "" {
				t.Fatalf("ask %q has no reason", got.Kind)
			}
		})
	}
}

// TestAPersonMergesItBelowTheMergeLevel: a ready pull request on a repository
// the hive may not merge on asks for its merge by name instead of joining a
// merge queue no lane would ever take (hivecommons/hive#28678).
func TestAPersonMergesItBelowTheMergeLevel(t *testing.T) {
	f := with(readyPR(TrustHive), func(f *Facts) { f.PersonMerges = true })
	ask := Decide(f)
	if ask == nil || ask.Kind != AskPRHiveMayNotMerge || ask.MergeKind != MergeKindAutoMergeOff {
		t.Fatalf("ask = %+v, want %q with kind %q", ask, AskPRHiveMayNotMerge, MergeKindAutoMergeOff)
	}
	if !strings.Contains(ask.Reason, "a person merges it") || !strings.Contains(ask.Reason, "ACMM L6") {
		t.Fatalf("the ask must say a person merges it and why: %q", ask.Reason)
	}
	if o := Resolve(f, nil); o.State != StateAsks {
		t.Fatalf("state = %q (%s), want asks", o.State, o.Line())
	}
	if step := DefaultSettings().NextStep(f, nil); step.Kind != StepNone {
		t.Fatalf("step = %q, want none: no merge lane is coming for it", step.Kind)
	}
	// The same pull request where the hive may merge waits its turn instead.
	if o := Resolve(readyPR(TrustHive), nil); o.State != StateMoving || o.Step == nil || o.Step.Kind != StepMerge {
		t.Fatalf("without the fact: state = %q (%s), want the merge queue", o.State, o.Line())
	}
}

// TestSecurityReviewAskIsOneSetting: the security perspective's verdict is an
// ask only while its setting is on; off, it is a send-back like any other.
func TestSecurityReviewAskIsOneSetting(t *testing.T) {
	f := with(readyPR(TrustHive), func(f *Facts) { f.SecurityReviewRequiresPerson = true })
	if got := Decide(f); got == nil || got.Kind != AskPRSecurity {
		t.Fatalf("default settings: got %+v, want %q", got, AskPRSecurity)
	}
	off := DefaultSettings()
	off.SecurityReviewAsks = false
	if got := off.Decide(f); got != nil {
		t.Fatalf("security_review_asks off: got %+v, want nobody asked", got)
	}
}

// TestRunApprovalAsksEarlyAndAgain: the one case that asks twice. The early
// ask approves the run only; once the head is ready the ordinary ask follows.
func TestRunApprovalAsksEarlyAndAgain(t *testing.T) {
	early := Decide(Facts{Kind: KindPR, Author: TrustUntrusted, CI: CIPending, WorkflowRunNeedsApproval: true})
	if early == nil || early.Kind != AskPRUntrustedAuthor || !early.RunApproval {
		t.Fatalf("early ask = %+v, want a run approval", early)
	}
	if Delegable(early) {
		t.Fatal("the hive must never allow an outside contributor's workflow run itself")
	}
	later := Decide(readyPR(TrustUntrusted))
	if later == nil || later.Kind != AskPRUntrustedAuthor || later.RunApproval {
		t.Fatalf("later ask = %+v, want the ordinary outside-contributor ask", later)
	}
	if !Delegable(later) {
		t.Fatal("'Let hive decide' must be able to carry a ready outside contributor's pull request through")
	}
}

// A push alone never clears the re-review ask.
func TestTemporaryFixPushedAsk(t *testing.T) {
	f := with(readyPR(TrustHive), func(f *Facts) { f.PersonChangeRequest, f.PushedSinceChangeRequest = true, true })
	got := Decide(f)
	if got == nil || !got.Temporary || got.MergeKind != MergeKindChangeRequest {
		t.Fatalf("got %+v, want the temporary fix-pushed ask", got)
	}
	on := DefaultSettings()
	on.DismissStaleChangeRequest = true
	if got := on.Decide(f); got == nil || !got.Temporary {
		t.Fatalf("a push without a complete check must keep the re-review ask: %+v", got)
	}
	f.RequestedChangesChecked = true
	if got := on.Decide(f); got != nil {
		t.Fatalf("dismissal on: got %+v, want nobody asked", got)
	}
	if result := on.Resolve(f, nil); result.Step == nil || result.Step.Kind != StepDismissStaleReview {
		t.Fatalf("checked trusted head: %+v", result)
	}
	f.Author = TrustUntrusted
	if got := on.Decide(f); got == nil || got.Kind != AskPRUntrustedAuthor {
		t.Fatalf("outside author: %+v", got)
	}
	f.ChangesRequested = true
	if got := on.Decide(f); got != nil {
		t.Fatalf("an outstanding change must go back to the author: %+v", got)
	}
	if DefaultSettings().DismissStaleChangeRequest {
		t.Fatal("dismissing a person's review must be off by default")
	}
}

func TestOwnerWaitIsNotADecision(t *testing.T) {
	cases := []struct {
		name  string
		facts Facts
		want  OwnerWaitKind
	}{
		{"only a person can do it", Facts{Kind: KindIssue, OwnerOnlyStep: "create the signing certificate"}, WaitOwnerOnlyStep},
		{"private security report", Facts{Kind: KindIssue, PrivateSecurityReport: true}, WaitPrivateSecurityReport},
		{"direct question", Facts{Kind: KindIssue, OwnerQuestion: "https://example.test/c/1"}, WaitOwnerQuestion},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if ask := Decide(tc.facts); ask != nil {
				t.Fatalf("a plain wait must not be a decision, got %+v", ask)
			}
			o := Resolve(tc.facts, nil)
			if o.State != StateOwnerWait || o.Wait == nil || o.Wait.Kind != tc.want {
				t.Fatalf("Resolve = %+v, want a %q wait", o, tc.want)
			}
			if line := o.Line(); len(line) <= len(OwnerWaitPrefix) || line[:len(OwnerWaitPrefix)] != OwnerWaitPrefix {
				t.Fatalf("line %q does not start with %q", line, OwnerWaitPrefix)
			}
		})
	}
	if o := Resolve(Facts{Kind: KindIssue, TriagePending: true, OwnerOnlyStep: "x"}, nil); !o.Asks() {
		t.Fatalf("a decision outranks a plain wait, got %+v", o)
	}
}

func TestNextStepAndStuck(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		facts Facts
		tried Tried
		want  StepKind
		state State
	}{
		{"red CI on the hive's head goes to the fix lane", with(readyPR(TrustHive), func(f *Facts) { f.CI = CIRed }), nil, StepSendToFixLane, StateMoving},
		{"cancelled CI is re-run", with(readyPR(TrustHive), func(f *Facts) { f.CI = CICancelled }), nil, StepRerunCI, StateMoving},
		{"a no-change head is re-run", with(readyPR(TrustHive), func(f *Facts) { f.CI, f.FlakyOnly = CIRed, true }), nil, StepRerunCI, StateMoving},
		{"re-runs spent: the fix lane", with(readyPR(TrustHive), func(f *Facts) { f.CI, f.FlakyOnly = CIRed, true }), Tried{StepRerunCI: DefaultRerunCILimit}, StepSendToFixLane, StateMoving},
		{"conflict is rebased", with(readyPR(TrustHive), func(f *Facts) { f.Conflicting = true }), nil, StepRebase, StateMoving},
		{"contributor's conflict: rebase, then the author", with(readyPR(TrustUntrusted), func(f *Facts) { f.Conflicting = true }), Tried{StepRebase: DefaultRebaseLimit}, StepAskAuthor, StateMoving},
		{"contributor silent: adopt", with(readyPR(TrustUntrusted), func(f *Facts) { f.CI = CIRed }), Tried{StepAskAuthor: DefaultAskAuthorLimit}, StepAdopt, StateMoving},
		{"missing sign-off on the hive's head", with(readyPR(TrustHive), func(f *Facts) { f.SignOffMissing = true }), nil, StepSendToFixLane, StateMoving},
		{"maintainer's change request: the author is told", with(readyPR(TrustTrusted), func(f *Facts) { f.PersonChangeRequest = true }), nil, StepAskAuthor, StateMoving},
		{"non-security perspective: sent back", with(readyPR(TrustHive), func(f *Facts) { f.ReviewRequiresPerson = true }), nil, StepSendToFixLane, StateMoving},
		{"CI running: a wait the hive owns", with(readyPR(TrustHive), func(f *Facts) { f.CI = CIPending }), nil, StepWait, StateMoving},
		{"base branch red: an outside wait", with(readyPR(TrustHive), func(f *Facts) { f.CI, f.BaseRed = CIRed, true }), nil, StepWait, StateOutsideWait},
		{"superseded: closed", with(readyPR(TrustHive), func(f *Facts) { f.Superseded = true }), nil, StepCloseSuperseded, StateMoving},
		{"ready hive pull request: the merge queue", readyPR(TrustHive), nil, StepMerge, StateMoving},
		{"blocked issue inside its limit", Facts{Kind: KindIssue, BlockedOn: "#12", WaitingSince: now.Add(-24 * time.Hour), Now: now}, nil, StepWait, StateOutsideWait},
		{"blocked issue past 14 days", Facts{Kind: KindIssue, BlockedOn: "#12", WaitingSince: now.Add(-15 * 24 * time.Hour), Now: now}, nil, StepRecheckDependency, StateMoving},
		{"outside event inside 60 days", Facts{Kind: KindIssue, BlockedOn: "a release", OutsideEvent: true, WaitingSince: now.Add(-15 * 24 * time.Hour), Now: now}, nil, StepWait, StateOutsideWait},
		{"outside event past 60 days", Facts{Kind: KindIssue, BlockedOn: "a release", OutsideEvent: true, WaitingSince: now.Add(-61 * 24 * time.Hour), Now: now}, nil, StepRecheckDependency, StateMoving},
		{"lapsed claim is released", Facts{Kind: KindIssue, ClaimLapsed: true}, nil, StepReleaseClaim, StateMoving},
		{"lapsed claim with a working holder is kept", Facts{Kind: KindIssue, ClaimLapsed: true, ClaimHolderActive: true}, nil, StepExtendClaim, StateMoving},
		{"finished branch with no pull request", Facts{Kind: KindIssue, BranchPushedNoPR: true, WorkerFailed: true, ClaimLapsed: true}, nil, StepOpenPRFromBranch, StateMoving},
		{"reserved to a maintainer: propose", Facts{Kind: KindIssue, ReservedToMaintainer: true}, nil, StepProposeChoice, StateMoving},
		{"worker failed: offered again", Facts{Kind: KindIssue, WorkerFailed: true}, nil, StepRedispatch, StateMoving},
		{"plain issue: on offer", Facts{Kind: KindIssue}, nil, StepDispatch, StateMoving},
		{"steps spent: the adjudicator first", with(readyPR(TrustHive), func(f *Facts) { f.CI = CIRed }), Tried{StepSendToFixLane: DefaultFixRoundLimit}, StepEscalate, StateMoving},
		{"adjudicator spent too: stuck", with(readyPR(TrustHive), func(f *Facts) { f.CI = CIRed }), Tried{StepSendToFixLane: DefaultFixRoundLimit, StepEscalate: DefaultEscalateLimit}, StepNone, StateStuck},
		{"issue nobody could move, the hive's own pull request open: a wait on it", Facts{Kind: KindIssue, WorkerFailed: true, OwnOpenPR: 12}, Tried{StepRedispatch: DefaultRedispatchLimit, StepEscalate: DefaultEscalateLimit}, StepWait, StateMoving},
		{"issue nobody could move: stuck", Facts{Kind: KindIssue, WorkerFailed: true}, Tried{StepRedispatch: DefaultRedispatchLimit, StepEscalate: DefaultEscalateLimit}, StepNone, StateStuck},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NextStep(tc.facts, tc.tried); got.Kind != tc.want {
				t.Fatalf("NextStep = %q (%s); want %q", got.Kind, got.Why, tc.want)
			}
			o := Resolve(tc.facts, tc.tried)
			if o.State != tc.state {
				t.Fatalf("Resolve state = %q; want %q", o.State, tc.state)
			}
			stuck := StuckOf(tc.facts, tc.tried)
			if (stuck != nil) != (tc.state == StateStuck) {
				t.Fatalf("StuckOf = %+v with state %q", stuck, tc.state)
			}
			if stuck != nil && (stuck.Obstacle == "" || len(stuck.Tried) == 0) {
				t.Fatalf("a stuck item must say what stood in the way and what was tried: %+v", stuck)
			}
			if o.Asks() {
				t.Fatalf("an item with an automatic step, or a stuck one, must not ask: %+v", o.Ask)
			}
		})
	}
}

// TestStuckNeverAsks: whatever was tried, an item the rule does not ask about
// never becomes an ask by running out of steps.
func TestStuckNeverAsks(t *testing.T) {
	spent := Tried{}
	for _, k := range StepKinds {
		spent[k] = 1000
	}
	for _, f := range []Facts{
		with(readyPR(TrustHive), func(f *Facts) { f.CI = CIRed }),
		with(readyPR(TrustUntrusted), func(f *Facts) { f.Conflicting = true }),
		with(readyPR(TrustTrusted), func(f *Facts) { f.SignOffMissing = true }),
		{Kind: KindIssue, WorkerFailed: true},
		{Kind: KindIssue, ClaimLapsed: true},
	} {
		o := Resolve(f, spent)
		if o.Asks() || o.State != StateStuck {
			t.Fatalf("facts %+v with every step spent: %+v, want stuck and no ask", f, o)
		}
	}
}

// TestResolveIsExactlyOneThing: an outcome carries exactly the part its state
// names.
func TestResolveIsExactlyOneThing(t *testing.T) {
	for _, f := range []Facts{
		readyPR(TrustUntrusted), readyPR(TrustHive), {Kind: KindIssue, TriagePending: true},
		{Kind: KindIssue, OwnerOnlyStep: "set the secret"}, {Kind: KindIssue, Finished: true}, {Kind: KindPR, Held: true},
	} {
		o := Resolve(f, nil)
		set := 0
		for _, present := range []bool{o.Ask != nil, o.Wait != nil, o.Step != nil, o.Stuck != nil} {
			if present {
				set++
			}
		}
		want := 1
		if o.State == StateDone || o.State == StateHeld {
			want = 0
		}
		if set != want {
			t.Fatalf("facts %+v: outcome %+v carries %d parts, want %d", f, o, set, want)
		}
	}
}

func TestHealthLineCountsEveryState(t *testing.T) {
	outsider, triage := Resolve(readyPR(TrustUntrusted), nil), Resolve(Facts{Kind: KindIssue, TriagePending: true}, nil)
	h := Summarise([]Row{
		{Outcome: Resolve(readyPR(TrustHive), nil)},
		{Checking: true},
		{Outcome: outsider, YourTurn: true},
		{Outcome: triage, YourTurn: true},
		{Outcome: Resolve(Facts{Kind: KindIssue, OwnerOnlyStep: "set the secret"}, nil)},
		{Outcome: Resolve(Facts{Kind: KindIssue, BlockedOn: "#3"}, nil)},
		{Outcome: Resolve(Facts{Kind: KindIssue, WorkerFailed: true}, Tried{StepRedispatch: DefaultRedispatchLimit, StepEscalate: DefaultEscalateLimit})},
		{Outcome: Resolve(Facts{Kind: KindPR, Held: true}, nil)},
	}, []Outcome{outsider, triage})
	if h.Moving != 2 || h.Checking != 1 || h.YourTurn != 2 || h.WaitingOutside != 2 || h.Stuck != 1 || h.Held != 1 {
		t.Fatalf("health = %+v", h)
	}
	if h.Decisions[AskPRUntrustedAuthor] != 1 || h.Decisions[AskIssueTriage] != 1 || h.OwnerWaits[WaitOwnerOnlyStep] != 1 {
		t.Fatalf("health breakdown = %+v", h)
	}
	if len(h.Decisions) != len(AskKinds) {
		t.Fatalf("every decision kind must be present, got %v", h.Decisions)
	}
	const want = "Moving 2 · Your turn 2 · Waiting on something else 2 · Stuck 1"
	if h.Line != want {
		t.Fatalf("line = %q\nwant   %q", h.Line, want)
	}
}

// TestRowActionsAreTheWholeSurface: two buttons on a row that asks, one menu
// of three entries on every row, and nothing else.
func TestRowActionsAreTheWholeSurface(t *testing.T) {
	menu := []RowVerb{VerbSendBack, VerbClose, VerbHold}
	for _, kind := range []ItemKind{KindPR, KindIssue} {
		for _, asking := range []bool{true, false} {
			set := RowActions(kind, asking)
			if len(set.Menu) != len(menu) {
				t.Fatalf("%s asking=%v: menu has %d entries, want %d", kind, asking, len(set.Menu), len(menu))
			}
			for i, verb := range menu {
				if set.Menu[i].Verb != verb {
					t.Fatalf("%s menu[%d] = %q, want %q", kind, i, set.Menu[i].Verb, verb)
				}
			}
			if !asking {
				if len(set.Buttons) != 0 {
					t.Fatalf("%s: a row that does not ask shows no buttons, got %v", kind, set.Buttons)
				}
				continue
			}
			if len(set.Buttons) != 2 || set.Buttons[0].Verb != VerbApprove || set.Buttons[1].Verb != VerbDelegate {
				t.Fatalf("%s: buttons = %v, want approve and delegate", kind, set.Buttons)
			}
		}
	}
	if got := RowActions(KindPR, true).Buttons[0].Label; got != LabelApproveAndMerge {
		t.Fatalf("pull request approve label = %q", got)
	}
	if got := RowActions(KindIssue, true).Buttons[0].Label; got != LabelApprove {
		t.Fatalf("issue approve label = %q", got)
	}
	seen := map[string]bool{}
	for _, verb := range RowVerbs {
		for _, id := range ActionIDs(verb) {
			if seen[id] {
				t.Fatalf("action %q is listed twice", id)
			}
			seen[id] = true
			if got, ok := VerbOf(id); !ok || got != verb {
				t.Fatalf("VerbOf(%q) = %q, %v", id, got, ok)
			}
		}
	}
	for _, id := range DeprecatedRowActions {
		if _, ok := VerbOf(id); ok {
			t.Fatalf("deprecated action %q is still offered", id)
		}
	}
}

func TestReasonsStateFactsNeverAsks(t *testing.T) {
	cases := []struct {
		reason string
		parks  bool
		check  func(Facts) bool
	}{
		{"sentinel-decision", true, func(f Facts) bool { return f.SentinelFlag }},
		{"author-permission-missing", true, func(f Facts) bool { return f.Author == TrustUntrusted }},
		{"human-merge-path", true, func(f Facts) bool { return f.MergeKind == MergeKindHumanMergePath }},
		{"contributor-lane:workflow-path", true, func(f Facts) bool { return f.MergeKind == MergeKindWorkflowFiles }},
		{"workflow-approval-required:untrusted-commenter:build", true, func(f Facts) bool { return f.WorkflowRunNeedsApproval }},
		{"contributor-lane:files-evidence", true, func(f Facts) bool { return f.Unreadable != "" && f.SecurityUnknown }},
		{"reviewer-verdict:requires_human", false, func(f Facts) bool { return f.ReviewRequiresPerson }},
		{"human-changes-requested", true, func(f Facts) bool { return f.PersonChangeRequest }},
		{"conflicting", false, func(f Facts) bool { return f.Conflicting }},
		{"dco-missing", false, func(f Facts) bool { return f.SignOffMissing }},
		{"ci-rerun-exhausted:build", false, func(f Facts) bool { return f.CI == CIRed }},
		{"fixer-exhausted:3", false, func(f Facts) bool { return f.WorkerFailed }},
		{"contributor-lane:reporter-trust-hold", true, func(f Facts) bool { return f.AuthorHold }},
		{"self-authorization-hold-released", true, func(f Facts) bool { return f.AuthorHold }},
		{"native-merge-queue-rejected-repeatedly", false, func(f Facts) bool { return f.CI == CIRed }},
	}
	for _, tc := range cases {
		if !ReasonKnown(tc.reason) {
			t.Fatalf("reason %q is unknown", tc.reason)
		}
		if got := ReasonParksPR(tc.reason); got != tc.parks {
			t.Fatalf("ReasonParksPR(%q) = %v, want %v", tc.reason, got, tc.parks)
		}
		if f := ApplyReason(Facts{Kind: KindPR}, tc.reason); !tc.check(f) {
			t.Fatalf("ApplyReason(%q) = %+v", tc.reason, f)
		}
	}
	if ReasonKnown("") || ReasonKnown("something nobody wrote down") {
		t.Fatal("an unknown reason must be unknown")
	}
	if f := ApplyReason(readyPR(TrustHive), "something nobody wrote down"); Decide(f) != nil {
		t.Fatal("an unknown reason must never produce an ask")
	}
	// A reason alone never asks: the head must be ready.
	if ask := Decide(ApplyReason(Facts{Kind: KindPR, Author: TrustHive, CI: CIRed}, "human-merge-path")); ask != nil {
		t.Fatalf("a red head asked on its reason alone: %+v", ask)
	}
}

func TestParkLabels(t *testing.T) {
	park, rest := SplitParkLabels([]string{"kind/bug", "needs-human", "Stage/085-Needs-Decision", "hold", LabelStuck})
	if len(park) != 2 || len(rest) != 3 {
		t.Fatalf("park = %v, rest = %v", park, rest)
	}
	if IsParkLabel(LabelStuck) || IsParkLabel("hold") || IsParkLabel("blocked") {
		t.Fatal("stuck, hold and blocked are not a question to a person")
	}
	if RecordLabel(KindPR) != LabelPRDecision || RecordLabel(KindIssue) != LabelIssueDecision {
		t.Fatal("record labels")
	}
}

// TestSharedCIFailureIsOneProblem: a check red on several open pull requests
// at once is waited on, never fixed once per pull request, never stuck and
// never an ask, whatever was tried.
func TestSharedCIFailureIsOneProblem(t *testing.T) {
	reds := func(checks ...string) []SharedCIFailureCheck {
		out := make([]SharedCIFailureCheck, len(checks))
		for i, check := range checks {
			out[i] = SharedCIFailureCheck{Check: check}
		}
		return out
	}
	failing := [][]SharedCIFailureCheck{reds("docker (hive)"), reds("docker (hive)", "lint"), reds("docker (hive)"), reds("unit")}
	shared := SharedCIFailures(failing, 0)
	if len(shared) != 1 || shared[sharedCIFailureKey("docker (hive)", "")] != 3 {
		t.Fatalf("shared = %v, want only docker (hive) on 3", shared)
	}
	if got := OnlySharedCIFailures(failing[0], shared); got != "docker (hive)" {
		t.Fatalf("a head red only on the shared check: %q", got)
	}
	if got := OnlySharedCIFailures(failing[1], shared); got != "" {
		t.Fatalf("a head with a red check of its own is its own to fix, got %q", got)
	}
	if got := SharedCIFailures(failing[:2], 0); len(got) != 0 {
		t.Fatalf("two pull requests are under the default of %d: %v", DefaultSharedCIFailureMinPRs, got)
	}
	f := with(readyPR(TrustHive), func(f *Facts) { f.CI, f.SharedCIFailure, f.SharedCIFixRef = CIRed, "docker (hive)", "#12" })
	spent := StepsSpent()
	spent[StepEscalate] = DefaultEscalateLimit
	for _, tried := range []Tried{nil, spent} {
		o := Resolve(f, tried)
		if o.State != StateOutsideWait || o.Step == nil || o.Step.Kind != StepWait || o.Asks() {
			t.Fatalf("shared CI failure with tried=%v: %+v, want an outside wait", tried, o)
		}
		if line := o.Line(); !strings.Contains(line, "docker (hive)") || !strings.Contains(line, "#12") {
			t.Fatalf("the wait must name the check and what tracks the fix: %q", line)
		}
	}
}

// TestSharedCIFailureSignatureTellsTwoErrorsApart: the group a head waits on
// is one error, not one check name — two different errors in one check each
// need the minimum on their own, messages differing only in numbers are one
// error, and a head with no signature counts with the largest group.
func TestSharedCIFailureSignatureTellsTwoErrorsApart(t *testing.T) {
	reds := func(check, sig string) []SharedCIFailureCheck {
		return []SharedCIFailureCheck{{Check: check, Signature: sig}}
	}
	// Two pull requests on error A, two on error B: under the default of 3
	// neither group is shared, so no head waits.
	mixed := [][]SharedCIFailureCheck{reds("docker", "a"), reds("docker", "a"), reds("docker", "b"), reds("docker", "b")}
	if got := SharedCIFailures(mixed, 0); len(got) != 0 {
		t.Fatalf("two errors of two pull requests each are not one shared failure: %v", got)
	}
	for _, head := range mixed {
		if got := OnlySharedCIFailures(head, SharedCIFailures(mixed, 0)); got != "" {
			t.Fatalf("a head whose error is shared with nobody waits on nothing: %q", got)
		}
	}
	// Three on error A, one on error B: A's heads wait, B's does not.
	mixed = [][]SharedCIFailureCheck{reds("docker", "a"), reds("docker", "a"), reds("docker", "a"), reds("docker", "b")}
	shared := SharedCIFailures(mixed, 0)
	if len(shared) != 1 || shared[sharedCIFailureKey("docker", "a")] != 3 {
		t.Fatalf("shared = %v, want only docker's error a on 3", shared)
	}
	if got := OnlySharedCIFailures(reds("docker", "a"), shared); got != "docker" {
		t.Fatalf("a head with the shared error waits on it: %q", got)
	}
	if got := OnlySharedCIFailures(reds("docker", "b"), shared); got != "" {
		t.Fatalf("a head with an error of its own is its own to fix, got %q", got)
	}
	// A head with no signature counts with the check's largest group.
	if got := OnlySharedCIFailures(reds("docker", ""), shared); got != "docker" {
		t.Fatalf("a head whose error was not read counts with the largest group: %q", got)
	}
	// Messages differing only in numbers share a signature.
	numbered := [][]SharedCIFailureCheck{
		{{Check: "coverage", Signature: FailureSignature("coverage", "coverage: Failing shard(s): test-rest. Run 12 failed.")}},
		{{Check: "coverage", Signature: FailureSignature("coverage", "coverage: Failing shard(s): test-rest. Run 4711 failed.")}},
		{{Check: "coverage", Signature: FailureSignature("coverage", "coverage: Failing shard(s): test-sliced. Run 12 failed.")}},
	}
	got := SharedCIFailures(numbered, 2)
	if len(got) != 1 || got[sharedCIFailureKey("coverage", FailureSignature("coverage", "coverage: Failing shard(s): test-rest. Run 12 failed."))] != 2 {
		t.Fatalf("numbers alone must not split a signature: %v", got)
	}
}

// TestFailureSignature: the signature is the check's first failure
// annotation without its prefix, lower-cased, digits collapsed and the
// length bounded; "" when the check printed nothing.
func TestFailureSignature(t *testing.T) {
	annotations := "docker: Building image failed (exit 42)\nlint: unused variable\nother: not asked for\ndocker: a second line"
	if got := FailureSignature("docker", annotations); got != "building image failed (exit #)" {
		t.Fatalf("signature = %q", got)
	}
	if got := FailureSignature("lint", annotations); got != "unused variable" {
		t.Fatalf("signature = %q", got)
	}
	if got := FailureSignature("other-check", annotations); got != "" {
		t.Fatalf("a check with no annotation has no signature: %q", got)
	}
	if got := FailureSignature("", annotations); got != "" {
		t.Fatalf("no check, no signature: %q", got)
	}
	if got := FailureSignature("docker", "docker:   "); got != "" {
		t.Fatalf("an empty message is no signature: %q", got)
	}
	long := strings.Repeat("x", failureSignatureMaxRunes+50)
	if got := FailureSignature("docker", "docker: "+long+"9"); len([]rune(got)) != failureSignatureMaxRunes {
		t.Fatalf("signature length = %d, want the bound %d", len([]rune(got)), failureSignatureMaxRunes)
	}
}

// TestBaseRedWaitNamesTheTracker: a pull request red only because its base
// branch is waits for that branch, naming the tracker that holds the fix the
// same way the shared-CI wait does. While it waits the next step is never a
// re-run or a fix lane, whatever was tried, and it never counts as stuck.
func TestBaseRedWaitNamesTheTracker(t *testing.T) {
	f := with(readyPR(TrustHive), func(f *Facts) { f.CI, f.BaseRed, f.SharedCIFixRef = CIRed, true, "#12" })
	spent := StepsSpent()
	spent[StepEscalate] = DefaultEscalateLimit
	for _, tried := range []Tried{nil, spent} {
		o := Resolve(f, tried)
		if o.State != StateOutsideWait || o.Step == nil || o.Step.Kind != StepWait || o.Asks() {
			t.Fatalf("base branch red with tried=%v: %+v, want an outside wait", tried, o)
		}
		if line := o.Line(); !strings.Contains(line, "its base branch is red") || !strings.Contains(line, "#12") {
			t.Fatalf("the wait must say the base is red and name what tracks the fix: %q", line)
		}
	}
	plain := with(readyPR(TrustHive), func(f *Facts) { f.CI, f.BaseRed = CIRed, true })
	if line := Resolve(plain, nil).Line(); !strings.Contains(line, "its base branch is red") || strings.Contains(line, "#") {
		t.Fatalf("a base-red wait with no tracker named must not name one: %q", line)
	}
}

// TestStuckSaysWhatWasTriedInPlainWords: a stuck row lists steps as a person
// would say them, with a count only where the hive kept one.
func TestStuckSaysWhatWasTriedInPlainWords(t *testing.T) {
	f := with(readyPR(TrustHive), func(f *Facts) { f.CI, f.FlakyOnly = CIRed, true })
	stuck := StuckOf(f, Tried{StepRerunCI: 3, StepSendToFixLane: 3, StepEscalate: 1})
	if stuck == nil {
		t.Fatal("want stuck")
	}
	want := "re-ran CI 3 times, sent it to be fixed 3 times, handed it to the adjudicator"
	if got := strings.Join(stuck.Tried, ", "); got != want {
		t.Fatalf("tried = %q, want %q", got, want)
	}
	budget := StepsSpent()
	budget[StepEscalate] = DefaultEscalateLimit
	for _, words := range StuckOf(f, budget).Tried {
		if strings.ContainsAny(words, "0123456789") {
			t.Fatalf("a count the hive did not keep must not be shown: %q", words)
		}
	}
}

// TestATrustedAuthorsOwnPullRequestNeverAsksThem: red CI, a change request or
// a worker's note on a trusted author's pull request is the hive's to act on.
// Asking the owner to approve a note to themselves is never a decision.
func TestATrustedAuthorsOwnPullRequestNeverAsksThem(t *testing.T) {
	spent := StepsSpent()
	spent[StepEscalate] = DefaultEscalateLimit
	for _, tc := range []struct {
		name  string
		facts Facts
		tried Tried
		step  StepKind
		state State
	}{
		{"red CI and a worker's note", with(readyPR(TrustTrusted), func(f *Facts) { f.CI, f.WorkerFailed = CIRed, true }), nil, StepAskAuthor, StateMoving},
		{"the review asked for changes and a worker left a note", with(readyPR(TrustTrusted), func(f *Facts) { f.ChangesRequested, f.WorkerFailed = true, true }), nil, StepAskAuthor, StateMoving},
		{"the hive's own, changes requested", with(readyPR(TrustHive), func(f *Facts) { f.ChangesRequested, f.WorkerFailed = true, true }), nil, StepSendToFixLane, StateMoving},
		{"a draft whose CI is running is moving, never stuck", with(readyPR(TrustTrusted), func(f *Facts) { f.Draft, f.CI, f.WorkerFailed = true, CIPending, true }), spent, StepWait, StateMoving},
		{"changes requested while CI runs again: moving", with(readyPR(TrustTrusted), func(f *Facts) { f.ChangesRequested, f.CI = true, CIPending }), spent, StepWait, StateMoving},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if ask := Decide(tc.facts); ask != nil {
				t.Fatalf("asked %+v", ask)
			}
			o := Resolve(tc.facts, tc.tried)
			if o.State != tc.state || o.Step == nil || o.Step.Kind != tc.step {
				t.Fatalf("outcome = %+v (%s), want %s by %s", o, o.Line(), tc.state, tc.step)
			}
		})
	}
}

// reviewQuestion27723 is the question the hive's review put to the owner on
// hivecommons/hive#27723, as its hidden marker carried it.
const reviewQuestion27723 = "@clubanderson should every kick allow a keyword `gh search` for duplicates before filing, unless the agent's policy forbids it?"

// TestAReviewersQuestionForTheOwnerIsAChoice: a review that ends on a question
// for the owner asks the owner that question. It is never a change request
// for the author, and its text carries no at-mention.
func TestAReviewersQuestionForTheOwnerIsAChoice(t *testing.T) {
	asked := func(author Trust, edit func(*Facts)) Facts {
		f := with(readyPR(author), func(f *Facts) {
			f.ReviewFinished, f.ReviewRequiresPerson, f.ReviewOwnerQuestion = false, true, reviewQuestion27723
		})
		if edit != nil {
			edit(&f)
		}
		return f
	}
	for _, author := range []Trust{TrustHive, TrustTrusted, TrustUntrusted} {
		ask := Decide(asked(author, nil))
		if ask == nil || ask.Kind != AskIssueChoice {
			t.Fatalf("author %q: ask = %+v, want the owner asked the question", author, ask)
		}
		if strings.Contains(ask.Reason, "@") || !strings.Contains(ask.Reason, "clubanderson should every kick allow") {
			t.Fatalf("the reason must be the question with no at-mention: %q", ask.Reason)
		}
		if step := NextStep(asked(author, nil), nil); step.Kind != StepNone {
			t.Fatalf("an item that asks has no automatic step, got %+v", step)
		}
	}
	// The head must be ready first: the hive clears what is mechanical.
	if ask := Decide(asked(TrustHive, func(f *Facts) { f.CI = CIRed })); ask != nil {
		t.Fatalf("a red head asked: %+v", ask)
	}
	if step := NextStep(asked(TrustHive, func(f *Facts) { f.CI = CIRed }), nil); step.Kind != StepSendToFixLane || step.Why != whyCIRed {
		t.Fatalf("a red head with an owner question is fixed for its red CI, not sent back for the question: %+v", step)
	}
	// A security flag outranks it.
	if ask := Decide(asked(TrustHive, func(f *Facts) { f.SentinelFlag = true })); ask == nil || ask.Kind != AskPRSecurity {
		t.Fatalf("a security flag beside a question: %+v", ask)
	}
	// With no question, another perspective's "requires a person" is sent back.
	plain := with(readyPR(TrustHive), func(f *Facts) { f.ReviewRequiresPerson = true })
	if ask := Decide(plain); ask != nil {
		t.Fatalf("no owner question: %+v, want nobody asked", ask)
	}
	if step := NextStep(plain, nil); step.Kind != StepSendToFixLane {
		t.Fatalf("no owner question: %+v, want it sent back", step)
	}
}

// Checks nobody has read on the current head are not checks that passed: the
// hive says it is checking, and nobody is asked on the strength of them.
func TestUnknownCIIsCheckingNeverReady(t *testing.T) {
	s := DefaultSettings()
	for _, author := range []Trust{TrustHive, TrustTrusted, TrustUntrusted} {
		f := with(readyPR(author), func(f *Facts) { f.CI = CIUnknown })
		o := s.Resolve(f, Tried{})
		if o.Asks() || o.State != StateMoving || o.Step == nil || o.Step.Kind != StepWait {
			t.Fatalf("author %v: outcome = %+v, want the hive waiting", author, o)
		}
		if line := o.Line(); !strings.Contains(line, whyCIChecking) || strings.Contains(line, whyCIRunning) {
			t.Fatalf("author %v: line = %q, want it to say the hive is checking", author, line)
		}
	}
}

// A pull request whose issue waits on a person waits on the issue; one whose
// issue is on hold is held; a head that owes a review is the hive's work.
func TestLinkedIssueAndReviewGateReasons(t *testing.T) {
	s := DefaultSettings()
	waits := s.Resolve(ApplyReason(readyPR(TrustHive), "linked-issue:needs-decision:#12:needs-human"), Tried{})
	if waits.Asks() || waits.State != StateOutsideWait || !strings.Contains(waits.Line(), "its issue #12") {
		t.Fatalf("issue waits on a person: outcome = %+v (%q)", waits, waits.Line())
	}
	if got := ApplyReason(readyPR(TrustHive), "linked-issue:needs-decision:12").BlockedOn; got != "its issue #12" {
		t.Fatalf("a number without its sign: %q", got)
	}
	if got := ApplyReason(readyPR(TrustHive), "linked-issue:needs-decision:").BlockedOn; got != "its issue" {
		t.Fatalf("no number: %q", got)
	}
	if got := ApplyReason(readyPR(TrustHive), "linked-issue:needs-decision:#x1:label").BlockedOn; got != "its issue" {
		t.Fatalf("not a number: %q", got)
	}
	named := with(readyPR(TrustHive), func(f *Facts) { f.BlockedOn = "an upstream release" })
	if got := ApplyReason(named, "linked-issue:needs-decision:#12:x").BlockedOn; got != "an upstream release" {
		t.Fatalf("a caller's own fact is kept: %q", got)
	}
	if ReasonParksPR("linked-issue:needs-decision:#12:needs-human") || !ReasonParksPR("linked-issue:hold:#12:hold") {
		t.Fatal("only an issue on hold holds its pull request")
	}
	if held := s.Resolve(ApplyReason(readyPR(TrustHive), "linked-issue:hold:#12:hold"), Tried{}); held.State != StateOutsideWait || !strings.Contains(held.Line(), "its issue #12, which is held or blocked") {
		t.Fatalf("issue on hold: outcome = %+v, want the pull request to wait for it", held)
	}
	for _, reason := range []string{"review-gate:no-review-bundle", "review-gate:awaiting-review-approval"} {
		f := ApplyReason(with(readyPR(TrustHive), func(f *Facts) { f.ReviewFinished = false }), reason)
		if f.ReviewRequiresPerson || ReasonParksPR(reason) {
			t.Fatalf("%s: an unfinished review is the hive's work: %+v", reason, f)
		}
		if o := s.Resolve(f, Tried{}); o.Asks() || o.State != StateMoving {
			t.Fatalf("%s: outcome = %+v", reason, o)
		}
	}
}

func TestPlainLogins(t *testing.T) {
	for in, want := range map[string]string{
		"@sam should decide":           "sam should decide",
		"ask @sam-b, then (@lee)":      "ask sam-b, then (lee)",
		"mail a@b.example and `@code`": "mail a@b.example and `@code`",
		"install @types/node":          "install types/node",
		"no mention here":              "no mention here",
	} {
		if got := PlainLogins(in); got != want {
			t.Errorf("PlainLogins(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestChangeRequestStandingAsksNobody: a change request on the current head,
// the hive's or a person's, answers every open question (hivecommons/hive#28794).
func TestChangeRequestStandingAsksNobody(t *testing.T) {
	sec := func(f *Facts) { f.SecurityReviewRequiresPerson, f.ChangesRequested = true, true }
	cases := []struct {
		name  string
		facts Facts
		want  AskKind
	}{
		{"hive review: security asks beside changes", with(readyPR(TrustHive), sec), ""},
		{"hive review: sentinel flag beside changes", with(readyPR(TrustHive), func(f *Facts) { f.SentinelFlag, f.ChangesRequested = true, true }), ""},
		{"hive review: outside contributor beside changes", with(readyPR(TrustUntrusted), func(f *Facts) { f.ChangesRequested = true }), ""},
		{"person's request standing", with(readyPR(TrustHive), func(f *Facts) { f.SecurityReviewRequiresPerson, f.PersonChangeRequest = true, true }), ""},
		{"new commit passed review: security asked again", with(readyPR(TrustHive), func(f *Facts) { f.SecurityReviewRequiresPerson = true }), AskPRSecurity},
		{"new commit passed review: outside contributor asked again", readyPR(TrustUntrusted), AskPRUntrustedAuthor},
		{"owner question beside changes still asks", with(readyPR(TrustHive), func(f *Facts) {
			f.ChangesRequested, f.ReviewRequiresPerson, f.ReviewOwnerQuestion = true, true, reviewQuestion27723
		}), AskIssueChoice},
	}
	for _, c := range cases {
		got := Decide(c.facts)
		switch {
		case c.want == "" && got != nil:
			t.Errorf("%s: asked %s, want nobody", c.name, got.Kind)
		case c.want != "" && (got == nil || got.Kind != c.want):
			t.Errorf("%s: got %v, want %s", c.name, got, c.want)
		}
	}
}
