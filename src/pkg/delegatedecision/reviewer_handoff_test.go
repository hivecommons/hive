package delegatedecision

import (
	"strings"
	"testing"
)

// hivecommons/hive#28783: "Let hive decide" answered a pull request the
// adjudicator had handed to a maintainer with fix-then-merge ("make CI
// green"), although the hand-off had just explained why no worker can make
// that head green. A standing hand-off is now answered in the verdict's own
// terms: the named step is shown and left to a person, and the park stays —
// unless the step is the confirmation of the adjudicator's own repair and
// nothing else is owed, which the delegate carries out itself.

// A standing hand-off on a head a worker cannot fix is never a worker's fix
// list: the step is shown, the park stays, no direction is recorded.
func TestDecideReviewerHandoffDefersToTheMaintainer(t *testing.T) {
	base := Input{
		Kind: KindPR, Number: 130, HiveAuthored: true, TrustedAuthor: true,
		HeadSHA: "0123456789abcdef", Labels: []string{"needs-human", "reviewer-handoff"},
		ReviewerHandoff:     true,
		ReviewerHandoffStep: "re-run the failed timing job, because the hive was refused",
	}
	// The head is red, exactly the shape fix-then-merge used to answer.
	in := base
	in.RedChecks = []string{"timing"}

	d := Run(in)
	if d.Rule != RuleReviewerHandoff || d.Verdict != VerdictRecommendOnly || !d.KeepsPark {
		t.Fatalf("decision = %s/%s keepsPark=%v, want a parked recommendation", d.Rule, d.Verdict, d.KeepsPark)
	}
	if d.Rule == "fix-then-merge" || d.Verdict == VerdictDirection {
		t.Fatalf("a standing hand-off must never become a worker direction: %+v", d)
	}
	for _, want := range []string{"#130", "re-run the failed timing job, because the hive was refused"} {
		if !strings.Contains(d.Text, want) {
			t.Errorf("text %q lacks %q", d.Text, want)
		}
	}
	if strings.Contains(d.Text, "make CI green") {
		t.Errorf("text %q sends a worker to make CI green", d.Text)
	}
	for _, a := range d.Actions {
		if a.Kind == ActionApproveReview {
			t.Errorf("a deferred hand-off must not approve: %+v", d.Actions)
		}
	}

	// A confirmable ruling on a head that still owes work defers the same
	// way: the confirmation is earned only when nothing else is owed.
	confirm := base
	confirm.ReviewerHandoffConfirm = true
	if d := Run(confirm); d.Rule != RuleReviewerHandoff || !d.KeepsPark {
		t.Fatalf("confirmable but red: decision = %s/%s, want the deferred recommendation", d.Rule, d.Verdict)
	}

	// A record that predates the step being recorded still names where the
	// step lives.
	noStep := base
	noStep.ReviewerHandoffStep = ""
	if d := Run(noStep); !strings.Contains(d.Text, "Next step for a maintainer") {
		t.Errorf("text %q lacks the fallback step words", d.Text)
	}

	// The hold rail still wins over the hand-off branch.
	held := base
	held.Labels = append([]string{"hold"}, held.Labels...)
	if d := Run(held); d.Verdict != VerdictRefused || d.Rule != RuleHold {
		t.Fatalf("held: decision = %s/%s, want the hold refusal", d.Rule, d.Verdict)
	}
}

// The one hand-off step the hive can carry out itself: the maintainer's
// confirmation of the adjudicator's own repair, on a green head with
// nothing else owed, releases the head with the /hive approve transition.
func TestDecideReviewerHandoffCarriesTheConfirmationOut(t *testing.T) {
	base := Input{
		Kind: KindPR, Number: 125, HiveAuthored: true, TrustedAuthor: true, CIGreen: true,
		HeadSHA: "0123456789abcdef", Labels: []string{"needs-human", "reviewer-handoff"},
		ReviewerHandoff:        true,
		ReviewerHandoffConfirm: true,
		ReviewerHandoffStep:    "confirm the adjudicator's REPAIR below, then reply /hive approve",
	}

	d := Run(base)
	if d.Rule != RuleReviewerHandoffConfirmed || d.Verdict != VerdictApprove || d.KeepsPark {
		t.Fatalf("decision = %s/%s keepsPark=%v, want a release", d.Rule, d.Verdict, d.KeepsPark)
	}
	var added, removed []string
	var approved bool
	for _, a := range d.Actions {
		switch a.Kind {
		case ActionLabelsAdd:
			added = append(added, a.Labels...)
		case ActionLabelsRemove:
			removed = append(removed, a.Labels...)
		case ActionApproveReview:
			approved = true
		}
	}
	if !approved || len(added) != 1 || added[0] != LabelReviewerPassed || len(removed) != 1 || removed[0] != LabelReviewerHandoff {
		t.Fatalf("actions = %+v, want reviewer-passed on, reviewer-handoff off and the approval", d.Actions)
	}

	// Anything else owed on the head keeps the confirmation with the person.
	for name, change := range map[string]func(*Input){
		"CI red":          func(in *Input) { in.CIGreen = false },
		"CI pending":      func(in *Input) { in.CIGreen, in.CIPending = false, true },
		"conflicting":     func(in *Input) { in.Conflicting = true },
		"sign-off owed":   func(in *Input) { in.DCOMissing = true },
		"changes owed":    func(in *Input) { in.ChangesRequestedBy = []string{"carol"} },
		"sentinel alert":  func(in *Input) { in.SentinelAlert = true },
		"not confirmable": func(in *Input) { in.ReviewerHandoffConfirm = false },
	} {
		in := base
		change(&in)
		if d := Run(in); d.Rule != RuleReviewerHandoff || !d.KeepsPark {
			t.Errorf("%s: decision = %s/%s, want the deferred recommendation", name, d.Rule, d.Verdict)
		}
	}
}

// The confirmation is never carried out over an adopted head whose reviewer
// swarm still requires a person: that call stays out of the delegate's reach
// (RuleAdoptedSecurityFinding keeps a security finding a person's outright),
// so the hand-off defers to the maintainer even on a green head with nothing
// else owed.
func TestDecideReviewerHandoffNeverConfirmsOverAnAdoptedHold(t *testing.T) {
	base := Input{
		Kind: KindPR, Number: 126, AdoptedByHive: true, CIGreen: true,
		HeadSHA: "0123456789abcdef", Labels: []string{"needs-human", "reviewer-handoff"},
		ReviewerHandoff:        true,
		ReviewerHandoffConfirm: true,
		ReviewerHandoffStep:    "confirm the adjudicator's REPAIR below, then reply /hive approve",
	}
	for name, in := range map[string]Input{
		"a withheld security approval": func() Input {
			in := base
			in.ReviewerRequiresHuman, in.SecurityFinding = true, true
			in.ReviewerFinding = "the security review withheld approval"
			return in
		}(),
		"a plain requires_human": func() Input {
			in := base
			in.ReviewerRequiresHuman = true
			return in
		}(),
	} {
		d := Run(in)
		if d.Rule != RuleReviewerHandoff || d.Verdict != VerdictRecommendOnly || !d.KeepsPark {
			t.Fatalf("%s: decision = %s/%s keepsPark=%v, want the deferred recommendation", name, d.Rule, d.Verdict, d.KeepsPark)
		}
		for _, a := range d.Actions {
			if a.Kind == ActionApproveReview {
				t.Errorf("%s: the delegate must not confirm over an adopted hold: %+v", name, d.Actions)
			}
		}
	}

	// An adopted head the reviewer swarm no longer holds still earns the
	// confirmation: the guard is the adopted hold, not the adoption.
	if d := Run(base); d.Rule != RuleReviewerHandoffConfirmed || d.Verdict != VerdictApprove {
		t.Fatalf("adopted without a hold: decision = %s/%s, want the carried-out confirmation", d.Rule, d.Verdict)
	}
}

// A new head voids the hand-off — the caller leaves the fields unset for a
// head the ruling does not cover — and the ordinary rules apply again; so
// they do for a pull request that never had one.
func TestDecideReviewerHandoffVoidOnNewHead(t *testing.T) {
	for name, in := range map[string]Input{
		"a hand-off recorded on an older head": {
			Kind: KindPR, Number: 130, HiveAuthored: true, TrustedAuthor: true,
			Labels: []string{"needs-human", "reviewer-handoff"}, RedChecks: []string{"timing"},
		},
		"no hand-off at all": {
			Kind: KindPR, Number: 130, HiveAuthored: true, TrustedAuthor: true,
			RedChecks: []string{"timing"},
		},
	} {
		d := Run(in)
		if d.Rule != "fix-then-merge" || d.Verdict != VerdictDirection {
			t.Errorf("%s: decision = %s/%s, want the ordinary fix-then-merge direction", name, d.Rule, d.Verdict)
		}
	}

	// The branch itself only answers a pull request.
	issue := Input{Kind: KindIssue, Number: 5, ReviewerHandoff: true, ReviewerHandoffStep: "x"}
	if _, ok := decideReviewerHandoff(issue, "#5"); ok {
		t.Error("an issue must not match the hand-off branch")
	}
}
