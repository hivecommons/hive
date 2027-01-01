package scheduler

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// Tests for the kick's self-tuning sections (hivecommons/hive#28821,
// #28823). The load-bearing one is the issue's byte-for-byte bound: the
// guardrail text — the whole contract the kick already carries — is
// identical with and without the sections, because the sections are
// appended after it and never woven into it.

// TestReviewerLaneSelfTuningSectionsAppendAfterTheContract is the
// byte-for-byte proof. A section the dashboard hands over may only follow
// the finished message; anything that changed a line of the contract would
// fail here.
func TestReviewerLaneSelfTuningSectionsAppendAfterTheContract(t *testing.T) {
	s := reviewerTestScheduler(t, reviewerCloseACMMLevel, reviewerFixture)
	if s.buildReviewerWorkList() == "" {
		t.Fatal("fixture produced no work list")
	}
	bare, _ := s.buildReviewerLaneMessageFor("adjudicator", &github.ActionableResult{}, nil)
	if bare == "" || !strings.Contains(bare, "RECOMMENDATION CONTRACT") {
		t.Fatal("the fixture built no contract to guard")
	}
	section := "PAST CASES — the adjudicator's own recent cases.\n  overridden — testorg/repo#1: quoted data only."
	SetReviewerLaneSelfTuning(func() string { return section })
	t.Cleanup(func() { SetReviewerLaneSelfTuning(nil) })
	with, _ := s.buildReviewerLaneMessageFor("adjudicator", &github.ActionableResult{}, nil)
	if want := bare + "\n\n" + section + "\n"; with != want {
		t.Fatalf("the sections are not a pure suffix of the kick:\n got: %q\nwant: %q", with, want)
	}
}

// TestReviewerLaneSelfTuningSectionNilIsNothing checks the install and
// remove halves of the seam: nil (or a section that renders empty) leaves
// the kick byte-identical to a hive that never turned self-tuning on.
func TestReviewerLaneSelfTuningSectionNilIsNothing(t *testing.T) {
	s := reviewerTestScheduler(t, reviewerCloseACMMLevel, reviewerFixture)
	bare, _ := s.buildReviewerLaneMessageFor("adjudicator", &github.ActionableResult{}, nil)
	SetReviewerLaneSelfTuning(func() string { return "" })
	t.Cleanup(func() { SetReviewerLaneSelfTuning(nil) })
	if got, _ := s.buildReviewerLaneMessageFor("adjudicator", &github.ActionableResult{}, nil); got != bare {
		t.Fatal("an empty section changed the kick")
	}
	SetReviewerLaneSelfTuning(nil)
	if got, _ := s.buildReviewerLaneMessageFor("adjudicator", &github.ActionableResult{}, nil); got != bare {
		t.Fatal("removing the seam changed the kick")
	}
	if reviewerLaneSelfTuningSection() != "" {
		t.Fatal("a removed seam still rendered a section")
	}
}
