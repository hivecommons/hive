package main

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/github"
)

// baseRedCI is redCI with every failing check also red on the base branch
// tip (github.PullRequest.AllFailuresBaseRed).
func baseRedCI(p *github.PullRequest) {
	redCI(p)
	p.BaseRedChecks = []string{"build", "test"}
}

// TestDependencyBotHandoffRedCISkipsBaseRed is projectbluefin/utah#2284: a
// dependency-bot PR whose every failing check was also red on main was held
// as base-branch-red, then told "the bump may have broken the build; a rebase
// will not fix it" and labelled needs-human four hours later.
func TestDependencyBotHandoffRedCISkipsBaseRed(t *testing.T) {
	h := newDepBotHarness(t)
	pr := depBotPR("dependabot[bot]", "sha-1", baseRedCI)
	if got, ok := dependencyBotHandoffReason(pr, ""); ok {
		t.Errorf("dependencyBotHandoffReason = (%q, true), want no hand-off reason for a base-red PR", got)
	}
	h.passAt(depBotT0, pr)
	h.passAt(depBotT0.Add(2*depBotRedCIGrace), pr)
	if len(h.writer.comments) != 0 || len(h.writer.adds) != 0 {
		t.Fatalf("base red: %d comment(s) and %d needs-human add(s), want 0 and 0 while every failing check is also red on the base branch", len(h.writer.comments), len(h.writer.adds))
	}
}

// TestDependencyBotHandoffRedCIUndoWhenBaseRedFound: the hand-off was posted
// first, then every failing check was found red on the base branch. The
// sweep takes its own needs-human back off, and puts it back if the base
// recovers and the same head is still red.
func TestDependencyBotHandoffRedCIUndoWhenBaseRedFound(t *testing.T) {
	h := newDepBotHarness(t)
	pr := depBotPR("dependabot[bot]", "sha-1", redCI)
	h.passAt(depBotT0, pr)
	h.passAt(depBotT0.Add(depBotRedCIGrace), pr)
	if len(h.writer.adds) != 1 || len(h.writer.removes) != 0 {
		t.Fatalf("hand-off: %d needs-human add(s) and %d removal(s), want 1 and 0", len(h.writer.adds), len(h.writer.removes))
	}

	baseRed := pr
	baseRed.Labels = []string{escalation.NeedsHumanLabel}
	baseRed.BaseRedChecks = []string{"build", "test"}
	h.passAt(depBotT0.Add(depBotRedCIGrace+time.Hour), baseRed)
	if len(h.writer.removes) != 1 {
		t.Fatalf("base red found after the hand-off: %d needs-human removal(s), want 1", len(h.writer.removes))
	}

	h.passAt(depBotT0.Add(depBotRedCIGrace+2*time.Hour), pr)
	if len(h.writer.adds) != 2 || len(h.writer.comments) != 1 {
		t.Fatalf("base recovered, same head still red: %d needs-human add(s) and %d comment(s), want 2 and 1", len(h.writer.adds), len(h.writer.comments))
	}
}

// TestDependencyBotHandoffRedCIPartlyBaseRedStillHandsOff is the guard: when
// only some failing checks are red on the base, the PR has a failure of its
// own and the hand-off still happens.
func TestDependencyBotHandoffRedCIPartlyBaseRedStillHandsOff(t *testing.T) {
	h := newDepBotHarness(t)
	pr := depBotPR("dependabot[bot]", "sha-1", func(p *github.PullRequest) {
		redCI(p)
		p.BaseRedChecks = []string{"build"}
	})
	h.passAt(depBotT0, pr)
	h.passAt(depBotT0.Add(depBotRedCIGrace), pr)
	if len(h.writer.comments) != 1 || len(h.writer.adds) != 1 {
		t.Fatalf("partly base red: %d comment(s) and %d needs-human add(s), want 1 and 1", len(h.writer.comments), len(h.writer.adds))
	}
}
