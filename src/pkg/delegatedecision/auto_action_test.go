package delegatedecision

import "testing"

// The closed list: a plan that only hands a rebase, a red CI or the hive's own
// fix list back is the hive's to carry out. Every other plan asks a person.
func TestAutoAction(t *testing.T) {
	hive := Input{Kind: KindPR, Number: 8, HiveAuthored: true, TrustedAuthor: true}
	person := Input{Kind: KindPR, Number: 8, HumanAuthor: true, Author: "alice"}
	contributor := Input{Kind: KindPR, Number: 8, Author: "bob", ContributorOnline: true}
	adopted := Input{Kind: KindPR, Number: 8, Author: "bob", AdoptedByHive: true}
	with := func(in Input, edit func(*Input)) Input {
		edit(&in)
		return in
	}
	for _, tc := range []struct {
		name string
		in   Input
		rule string
		kind AutoActionKind
	}{
		{"the hive's own, CI red", hive, "fix-then-merge", AutoActionCIGreen},
		{"the hive's own, conflicting", with(hive, func(in *Input) { in.Conflicting, in.CIGreen = true, true }), "fix-then-merge", AutoActionRebase},
		{"the hive's own, conflicting and red", with(hive, func(in *Input) { in.Conflicting = true }), "fix-then-merge", AutoActionCIGreen},
		{"the hive's own, sign-off missing", with(hive, func(in *Input) { in.DCOMissing, in.CIGreen = true, true }), "fix-then-merge", AutoActionFixLane},
		{"the hive's own, its review asked for changes", with(hive, func(in *Input) { in.HeadReviewVerdict, in.CIGreen = "changes_requested", true }), "fix-then-merge", AutoActionFixLane},
		{"a person's, conflicting", with(person, func(in *Input) { in.Conflicting, in.CIGreen = true, true }), RuleReturnToAuthor, AutoActionRebase},
		{"a person's, CI red", person, RuleReturnToAuthor, AutoActionCIGreen},
		{"a connected contributor's, CI red", contributor, RuleReturnToContributor, AutoActionCIGreen},
		{"adopted in place, CI red", adopted, RuleAdoptedFixer, AutoActionCIGreen},

		{"a person's, with a reviewer's question open", with(person, func(in *Input) { in.Question = "is the timeout intended?" }), RuleReturnToAuthor, ""},
		{"a person's, a maintainer asked for changes", with(person, func(in *Input) { in.ChangesRequestedBy, in.CIGreen = []string{"carol"}, true }), RuleReturnToAuthor, ""},
		{"an offline contributor's: adoption is a person's to allow", with(contributor, func(in *Input) { in.ContributorOnline = false }), RuleContributorOffline, ""},
		{"green and small: an approval is never automatic", with(hive, func(in *Input) { in.CIGreen, in.Small = true, true }), "small-low-risk", ""},
		{"CI still running", with(hive, func(in *Input) { in.CIPending = true }), RuleCIPending, ""},
		{"routed to a person", with(hive, func(in *Input) { in.HumanOnly = HumanOnlySecurityReview }), RuleHumanOnly, ""},
		{"a sentinel flag", with(hive, func(in *Input) { in.SentinelAlert = true }), "sentinel-trusted", ""},
		{"adopted, the review asks a person", with(adopted, func(in *Input) { in.ReviewerRequiresHuman, in.ReviewerFinding = true, "high risk" }), RuleAdoptedFixer, ""},
		{"a person's hold", with(hive, func(in *Input) { in.Labels = []string{"hold"} }), RuleHold, ""},
		{"needs-human is on", with(hive, func(in *Input) { in.Labels = []string{"needs-human"} }), "fix-then-merge", ""},
		{"a do-not-merge label", with(hive, func(in *Input) { in.Labels = []string{"do-not-merge/work-in-progress"} }), "fix-then-merge", ""},
		{"needs-owner is on", with(hive, func(in *Input) { in.Labels = []string{LabelNeedsOwner} }), "fix-then-merge", ""},
		{"the repository is paused", with(hive, func(in *Input) { in.RepoPaused = true }), "fix-then-merge", ""},
	} {
		d := Run(tc.in)
		if d.Rule != tc.rule {
			t.Errorf("%s: plan rule = %q (%s), want %q", tc.name, d.Rule, d.Verdict, tc.rule)
			continue
		}
		kind, ok := AutoAction(tc.in, d)
		if kind != tc.kind || ok != (tc.kind != "") {
			t.Errorf("%s: automatic step = %q, %v, want %q", tc.name, kind, ok, tc.kind)
		}
	}
}

// A plan is automatic only as the planner made it: one with an action beyond
// the decision comment, one that keeps the park, and an issue's are not.
func TestAutoActionReadsThePlanItIsGiven(t *testing.T) {
	in := Input{Kind: KindPR, Number: 8, HiveAuthored: true, TrustedAuthor: true}
	d := Run(in)
	if _, ok := AutoAction(in, d); !ok {
		t.Fatalf("setup: plan %+v is not automatic", d)
	}
	approving := d
	approving.Actions = append([]Action{}, d.Actions...)
	approving.Actions = append(approving.Actions, Action{Kind: ActionApproveReview})
	keeps := d
	keeps.KeepsPark = true
	refused := d
	refused.Refusals = []string{"labels-remove hold: the delegate never lifts a hold"}
	approve := d
	approve.Verdict = VerdictApprove
	for name, plan := range map[string]Decision{"an approval beside the comment": approving, "keeps the park": keeps, "a refused action": refused, "an approve verdict": approve, "no actions": {Verdict: VerdictDirection, Rule: d.Rule}} {
		if kind, ok := AutoAction(in, plan); ok {
			t.Errorf("%s: automatic step = %q, want none", name, kind)
		}
	}
	// A needs-decision park is a person's: recording a direction would take
	// its label off, whatever plan is handed in.
	for _, label := range []string{LabelNeedsDecision, "Stage/085-Needs-Decision"} {
		parked := in
		parked.Labels = []string{label}
		if kind, ok := AutoAction(parked, d); ok {
			t.Errorf("parked with %s: automatic step = %q, want none", label, kind)
		}
	}
	issue := in
	issue.Kind = KindIssue
	if kind, ok := AutoAction(issue, d); ok {
		t.Errorf("an issue: automatic step = %q, want none", kind)
	}
	for _, kind := range AutoActionKinds {
		if kind == "" {
			t.Error("the closed list holds an empty kind")
		}
	}
}
