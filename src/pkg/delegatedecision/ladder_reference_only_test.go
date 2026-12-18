package delegatedecision

import (
	"strings"
	"testing"
)

// The already-fixed rung closes live work only when the open PR claims to
// deliver the closed issue (or a merged PR declares `Supersedes #this`). A PR
// that only references the issue (`Part of #N`) is not already fixed: on
// hivecommons/hive#24338 and #24339 the pin bumps said `Part of #8419`, the
// tracker #8430 implemented, and the ladder reported them as already fixed
// while both pins were still unmoved.
func TestAlreadyFixedRequiresAClosingClaim(t *testing.T) {
	contributor := Input{Repo: "hivecommons/hive", Kind: KindPR, Number: 24338, Title: "images: bump muse", Author: "someone",
		Labels: []string{"author/clanker", "stage/085-needs-decision"}, Conflicting: true, AuthorTooling: AuthorToolingClanker}
	person := Input{Repo: "hivecommons/hive", Kind: KindPR, Number: 24338, Title: "images: bump muse", Author: "clubanderson",
		Labels: []string{"author/human", "stage/085-needs-decision"}, CIGreen: true, OwnerAuthor: true, AuthorTooling: AuthorToolingPerson}
	reference := &MergedCloser{PR: 8430, Issue: 8419, SHA: "75f8075deadbeef", ReferenceOnly: true}
	claim := &MergedCloser{PR: 8430, Issue: 8419, SHA: "75f8075deadbeef"}

	t.Run("reference-only contributor PR is not already fixed", func(t *testing.T) {
		d := Run(with(contributor, func(i *Input) { i.SupersededBy = reference }))
		if d.Rule == RuleAlreadyFixed || d.Verdict == VerdictCloseSuperseded {
			t.Fatalf("reference-only PR decided as already fixed: %+v", d)
		}
		for _, a := range d.Actions {
			if a.Kind == ActionCloseDuplicate || strings.Contains(a.Text, "as superseded") {
				t.Fatalf("reference-only PR got a close action: %+v", a)
			}
		}
		if d.Ladder == nil || !strings.Contains(strings.Join(d.Ladder.RuledOut, "\n"), "only references #8419") {
			t.Fatalf("ladder does not record the reference-only link: %+v", d.Ladder)
		}
	})

	t.Run("closing claim on a contributor PR still closes as superseded", func(t *testing.T) {
		d := Run(with(contributor, func(i *Input) { i.SupersededBy = claim }))
		if d.Rule != RuleAlreadyFixed || d.Verdict != VerdictCloseSuperseded {
			t.Fatalf("closing claim did not close: %+v", d)
		}
	})

	t.Run("reference-only person PR never reads as already fixed", func(t *testing.T) {
		d := Run(with(person, func(i *Input) { i.SupersededBy = reference }))
		if d.Rule == RuleAlreadyFixed || d.Verdict == VerdictCloseSuperseded || d.KeepsPark {
			t.Fatalf("reference-only person PR parked or closed as already fixed: %+v", d)
		}
		for _, a := range d.Actions {
			if a.Kind == ActionRecommendOnly || strings.Contains(a.Text, "as superseded") {
				t.Fatalf("reference-only person PR got a supersede recommendation: %+v", a)
			}
		}
	})

	t.Run("closing claim on a person PR recommends and stays actionable", func(t *testing.T) {
		d := Run(with(person, func(i *Input) { i.SupersededBy = claim }))
		if d.Rule != RuleAlreadyFixed || d.Verdict != VerdictRecommendOnly || !d.KeepsPark {
			t.Fatalf("person PR closing claim = %+v, want a recommend-only decision keeping the park", d)
		}
		if !strings.Contains(d.Text, "close #24338 as superseded") {
			t.Fatalf("recommendation %q does not name the close", d.Text)
		}
	})
}
