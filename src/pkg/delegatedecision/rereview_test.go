package delegatedecision

import (
	"strings"
	"testing"
)

// A green head that waits only for its reviewers to look again is answered
// with their names, never with a fix for a worker and never with an approval.
func TestDecideReReview(t *testing.T) {
	base := Input{
		Kind: KindPR, Number: 7, CIGreen: true, HiveAuthored: true,
		HeadSHA:            "0123456789abcdef",
		ChangesRequestedBy: []string{"alice", "bob"},
		ReReviewFrom:       []string{"alice", "bob"},
	}

	d := Decide(base)
	if d.Rule != RuleReReviewPending || d.Verdict != VerdictRecommendOnly || !d.KeepsPark {
		t.Fatalf("decision = %+v, want a parked re-review recommendation", d)
	}
	for _, want := range []string{"#7", "alice, bob", "`" + shortSHA(base.HeadSHA) + "`"} {
		if !strings.Contains(d.Text, want) {
			t.Errorf("text %q lacks %q", d.Text, want)
		}
	}

	noSHA := base
	noSHA.HeadSHA = ""
	if d, ok := decideReReview(noSHA, "#7"); !ok || !strings.Contains(d.Text, "the current head") {
		t.Errorf("without a head SHA: ok=%v text=%q", ok, d.Text)
	}

	for name, change := range map[string]func(*Input){
		"an issue":           func(in *Input) { in.Kind = KindIssue },
		"nobody pending":     func(in *Input) { in.ReReviewFrom = nil },
		"CI not green":       func(in *Input) { in.CIGreen = false },
		"conflict to fix":    func(in *Input) { in.Conflicting = true },
		"sign-off to add":    func(in *Input) { in.DCOMissing = true },
		"already superseded": func(in *Input) { in.HiveAuthored, in.SupersededBy = false, &MergedCloser{PR: 3} },
		"question for the person who wrote it": func(in *Input) {
			in.HiveAuthored, in.HumanAuthor, in.Question = false, true, "why this default?"
		},
	} {
		in := base
		change(&in)
		if d, ok := decideReReview(in, "#7"); ok {
			t.Errorf("%s: matched with %q", name, d.Text)
		}
	}
}

// The pending reviewers' request stops being work for a fixer, but it still
// blocks approval.
func TestChangeRequestOwed(t *testing.T) {
	in := Input{ChangesRequestedBy: []string{"alice"}}
	if got := in.changeRequestOwed(); !strings.Contains(got, "alice") || strings.Contains(got, "@") {
		t.Errorf("owed with no re-review pending = %q, want it to name alice", got)
	}
	in.ReReviewFrom = []string{"alice"}
	if got := in.changeRequestOwed(); got != "" {
		t.Errorf("owed with re-review pending = %q, want none", got)
	}
	if got := in.ChangeRequest(); !strings.Contains(got, "alice") || strings.Contains(got, "@") {
		t.Errorf("ChangeRequest = %q, want it to keep naming alice", got)
	}
}
