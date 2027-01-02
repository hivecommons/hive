package dashboard

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#26500: a row's wording and its controls came from two
// separate rule ladders that could disagree. This file pins the agreement
// the issue asks for: a test runs every ownership reason code through the
// decision and gate builders and fails when they disagree.

// ownershipAgreementNow is the fixed clock the agreement rows read.
var ownershipAgreementNow = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

// TestOwnershipReasonCodesAgreeWithGateAndDecisionBuilders runs every
// ownership reason code the server can emit through the gate and decision
// builders on a row carrying that your-turn decision, for both kinds. The
// contract (#26500): every row that is a person's turn has at least one
// enabled control, and every row with an enabled decision shows it — a row
// the ownership pass marks your turn must leave the gate with an action,
// whatever the code, so a reason code neither ladder answers fails here.
func TestOwnershipReasonCodesAgreeWithGateAndDecisionBuilders(t *testing.T) {
	codes := slices.Sorted(maps.Keys(ownershipReasonVerbs))
	if len(codes) == 0 {
		t.Fatal("no ownership reason codes registered")
	}
	if !slices.Contains(codes, OwnershipReasonBlockedOwnerAction) {
		t.Fatalf("%q (the owner-action block) is missing from ownershipReasonVerbs", OwnershipReasonBlockedOwnerAction)
	}
	for _, code := range codes {
		for _, kind := range []string{"issue", "pr"} {
			it := StageTrackerItem{
				Kind: kind, Repo: "hivecommons/hive", Number: 42, Title: "the row under test",
				Ownership: &Ownership{YourTurn: true, Verb: ownershipReasonVerbs[code], ReasonCode: code, Reason: "the ownership pass marked this row"},
			}
			if kind == "pr" {
				it.Head = "aaa4242"
			}
			t.Run(code+"/"+kind, func(t *testing.T) {
				g := stageTrackerHumanGateFor(it, ownershipAgreementNow)
				if g == nil {
					t.Fatal("a your-turn row carries no gate")
				}
				if len(g.Reasons) == 0 {
					t.Fatalf("a your-turn row (%s) shows no gate reason", code)
				}
				if len(g.Actions) == 0 {
					t.Errorf("a your-turn row (%s) offers no control: reasons %v", code, g.Reasons)
				}
				d := stageTrackerDecisionForRow(it, nil, "", ownershipAgreementNow, blockerOptionsContext{})
				if d == nil {
					return
				}
				if !stageTrackerDecisionHasEnabledOption(d) {
					return
				}
				if len(g.Reasons) == 0 {
					t.Errorf("the row (%s) has an enabled decision but the gate hides it", code)
				}
			})
		}
	}
}

// TestBlockedOwnerActionIsTheOwnersTurn pins the ownership rule: a `blocked`
// issue whose enumeration reason is an owner-action block is the owner's
// turn, with the reason line the tracker row already prints.
func TestBlockedOwnerActionIsTheOwnersTurn(t *testing.T) {
	in := issueOwnershipInput{
		repo: "hivecommons/hive", number: 25484,
		labels:       []string{blockedWorkflowLabel},
		bucket:       repoWorkBucketFiltered,
		bucketReason: "blocked owner-action: grant the App workflows: write",
	}
	o := decideIssueOwnershipGated(in, ownershipEnv{})
	if !o.YourTurn {
		t.Fatalf("ownership = %+v, want the owner's turn", o)
	}
	if o.ReasonCode != OwnershipReasonBlockedOwnerAction {
		t.Fatalf("reason code = %q, want %q", o.ReasonCode, OwnershipReasonBlockedOwnerAction)
	}
	if o.Reason != "needs an owner action: grant the App workflows: write" {
		t.Fatalf("reason = %q, want the blocked-owner reason line", o.Reason)
	}
	if o.Verb != OwnershipVerbReview {
		t.Fatalf("verb = %q, want %q", o.Verb, OwnershipVerbReview)
	}
	// A block on an open PR is someone else's move, and an unexplained
	// block keeps the stale rule: neither is the owner's turn here.
	other := in
	other.bucketReason = "blocked on hivecommons/hive#26537"
	if o := decideIssueOwnershipGated(other, ownershipEnv{}); o.YourTurn {
		t.Fatalf("a block on an open PR is your turn: %+v", o)
	}
	unexplained := in
	unexplained.bucketReason = ""
	if o := decideIssueOwnershipGated(unexplained, ownershipEnv{}); o.YourTurn {
		t.Fatalf("a fresh unexplained block is your turn: %+v", o)
	}
	noLabel := in
	noLabel.labels = nil
	if o := decideIssueOwnershipGated(noLabel, ownershipEnv{}); o.YourTurn {
		t.Fatalf("the filtered reason alone, without the blocked label, is your turn: %+v", o)
	}
}

// TestBlockedOwnerActionDecisionKeepsLetHiveDecideOff pins the popover: an
// owner-action block offers the person's own moves and never an enabled
// "Let hive decide" — a delegated decision would un-park the issue and send
// it to an agent that cannot take the step (quorum-companion#247 looped
// exactly that way), and the row shows the control.
func TestBlockedOwnerActionDecisionKeepsLetHiveDecideOff(t *testing.T) {
	it := StageTrackerItem{
		Kind: "issue", Repo: "hivecommons/quorum-companion", Number: 247, Stage: 0,
		Modifiers:          []string{modBlocked},
		BlockedOwnerReason: "needs an owner action: grant the App workflows: write",
		Ownership:          &Ownership{YourTurn: true, Verb: OwnershipVerbReview, ReasonCode: OwnershipReasonBlockedOwnerAction, Reason: "needs an owner action: grant the App workflows: write"},
	}
	d := stageTrackerDecisionNeededWith(it, nil, "", ownershipAgreementNow, blockerOptionsContext{})
	if d == nil {
		t.Fatal("an owner-action block carries no decision")
	}
	var delegate *StageTrackerDecisionOption
	enabled := 0
	for i, o := range d.Options {
		if o.Action == decisionActionDelegate {
			delegate = &d.Options[i]
			continue
		}
		if o.Enabled {
			enabled++
		}
	}
	if delegate == nil {
		t.Fatal("the popover does not explain why the hive cannot decide this")
	}
	if delegate.Enabled {
		t.Errorf("Let hive decide is enabled on an owner-action block: %+v", *delegate)
	}
	if !strings.Contains(delegate.ReasonIfDisabled, decisionWhyPersonOnly) {
		t.Errorf("Let hive decide's disabled reason = %q, want %q", delegate.ReasonIfDisabled, decisionWhyPersonOnly)
	}
	if enabled == 0 {
		t.Errorf("the popover offers no enabled option: %+v", d.Options)
	}
	g := stageTrackerHumanGateFor(it, ownershipAgreementNow)
	if g == nil || len(g.Actions) == 0 {
		t.Fatalf("an owner-action block draws no control: %+v", g)
	}
}

// TestVerifiedDoneOwnershipDrivesTheCloseDecision pins the verified-done
// agreement: the ownership pass reads hive/already-done, hive/likely-done
// and hive/covered-by-pr as verified done, so the decision ladder must
// answer those rows with the one-click Close the verify-close label gets,
// not stay silent while the row says a person is needed.
func TestVerifiedDoneOwnershipDrivesTheCloseDecision(t *testing.T) {
	for _, label := range []string{ownershipLabelAlreadyDone, ownershipLabelLikelyDone, ownershipLabelCoveredByPR} {
		t.Run(label, func(t *testing.T) {
			it := StageTrackerItem{
				Kind: "issue", Repo: "hivecommons/hive", Number: 495, Stage: 0, Labels: []string{label},
				Ownership: &Ownership{YourTurn: true, Verb: OwnershipVerbClose, ReasonCode: OwnershipReasonVerifiedDone, Reason: "Hive verified this is done but could not close it"},
			}
			d := stageTrackerDecisionForRow(it, nil, "", ownershipAgreementNow, blockerOptionsContext{})
			if d == nil {
				t.Fatal("a verified-done row carries no decision")
			}
			lead := false
			for _, o := range d.Options {
				if o.Action == decisionActionCloseIssue && o.Enabled {
					lead = o.Lead
				}
			}
			if !lead {
				t.Errorf("the close decision does not lead on %s: %+v", label, d.Options)
			}
			if !strings.Contains(d.Question, label) {
				t.Errorf("the question does not name the label to remove: %q", d.Question)
			}
			g := stageTrackerHumanGateFor(it, ownershipAgreementNow)
			if g == nil || len(g.Actions) == 0 {
				t.Fatalf("a verified-done row draws no control: %+v", g)
			}
		})
	}
}

// TestHeldWaitOwnership pins the your-turn rule for a hold the hive put on
// for a wait a blocked report named (hivecommons/hive#29179): an owner's
// action is the owner's turn with the exact action, and a date or an outside
// event is nobody's turn — the hive looks again on its date.
func TestHeldWaitOwnership(t *testing.T) {
	base := issueOwnershipInput{
		repo:         "hivecommons/hive",
		number:       30,
		labels:       []string{"hold"},
		held:         true,
		holdSources:  []string{github.HoldSourceBlockedWait},
		holdWaitKind: github.BlockedKindOwnerAction,
	}
	owner := base
	owner.holdWaitReason = "grant the App workflows: write"
	o := decideIssueOwnershipGated(owner, ownershipEnv{})
	if !o.YourTurn || o.ReasonCode != OwnershipReasonBlockedOwnerAction {
		t.Fatalf("ownership = %+v, want the owner's turn for an owner-action wait", o)
	}
	if o.Reason != "needs an owner action: grant the App workflows: write" {
		t.Fatalf("reason = %q, want the owner-action line with the exact action", o.Reason)
	}
	date := base
	date.holdWaitKind = github.BlockedWaitKindDate
	date.holdWaitRecheck = ownershipAgreementNow.Add(24 * time.Hour)
	if o := decideIssueOwnershipGated(date, ownershipEnv{}); o.YourTurn || !o.WaitingElsewhere || !strings.Contains(o.Reason, "waiting on a date") {
		t.Fatalf("ownership = %+v, want a held date to wait", o)
	}
	outside := base
	outside.holdWaitKind = github.BlockedKindOutsideEvent
	outside.holdWaitReason = "the first outside usage report"
	if o := decideIssueOwnershipGated(outside, ownershipEnv{}); o.YourTurn || !o.WaitingElsewhere || !strings.Contains(o.Reason, "an outside event: the first outside usage report") {
		t.Fatalf("ownership = %+v, want a held outside event to wait", o)
	}
	artifact := base
	artifact.holdWaitKind = github.BlockedKindArtifact
	artifact.holdWaitReason = "c1-real.json"
	if o := decideIssueOwnershipGated(artifact, ownershipEnv{}); o.YourTurn || !o.WaitingElsewhere ||
		!strings.Contains(o.Reason, "an attached file: c1-real.json") || !strings.Contains(o.Reason, "the hive lifts the hold once a comment links it") {
		t.Fatalf("ownership = %+v, want a held missing file to wait with its lift named", o)
	}
	// Every other hold keeps its own rules: a waitless hold is not this
	// rule's business.
	plain := base
	plain.holdWaitKind = ""
	if o := decideIssueOwnershipGated(plain, ownershipEnv{}); o.ReasonCode == OwnershipReasonBlockedOwnerAction {
		t.Fatalf("a waitless held row took the owner-action turn: %+v", o)
	}
}
