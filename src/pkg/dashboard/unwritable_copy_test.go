package dashboard

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// unwritableRound is a hive with a trusted author's pull request on a branch of
// the repository, red on check, on a clock of its own.
func unwritableRound(t *testing.T, check string) *retryRounds {
	t.Helper()
	r := newRetryRounds(t)
	r.it.Reason, r.it.baseConflict, r.it.Modifiers = "check-failing:"+check, false, nil
	r.it.Author, r.it.AuthorKind, r.it.authorTrusted = "kay", authorKindClanker, true
	r.it.CIActivity = &StageTrackerActivity{State: "failing", Head: r.it.Head, ChecksFailed: 1, ChecksFailing: []string{check}}
	r.s.rerouteCandidates = func(string) []RerouteCandidate { return nil }
	return r
}

// cannotPush is a worker's claim release "I may not push to this branch".
func (r *retryRounds) cannotPush(t *testing.T, login string) {
	t.Helper()
	if !r.s.clankerLaneClaims().recordNoWork(r.it.Repo, r.it.Number, clankerLaneNoWork{HeadSHA: r.it.Head, Outcome: clankerLaneOutcomeNotWritable, Holder: login + "#1", Reason: "only the author may rewrite the messages"}) {
		t.Fatal("report refused")
	}
	r.sweep()
}

func (r *retryRounds) copyAsked() bool {
	rec, _ := r.s.stageStore.Get(r.key)
	by, _ := rec.AdoptionForced()
	return by == stagelabels.AdoptForcedByUnwritable
}

// hivecommons/hive#28620: four workers in thirteen hours reported that they may
// not push, and each time the same branch went back on offer. One report is
// enough: the head is offered to nobody again, its author gets a little time,
// and then the hive carries it on.
func TestAnUnpushableBranchIsNeverOfferedAgainButCopied(t *testing.T) {
	for _, check := range []string{ghpkg.SquashSignoffCheck, ghpkg.AICreditCheck} {
		t.Run(check, func(t *testing.T) {
			r := unwritableRound(t, check)
			if !r.offered() {
				t.Fatal("setup: the head is not on offer before a worker looked")
			}
			reported := r.at
			r.cannotPush(t, "ada")
			for r.at.Before(reported.Add(config.DefaultPRCopyAfter)) {
				if r.offered() || r.copyAsked() {
					t.Fatalf("%s after the report: offered = %v, copied = %v; want neither while the author has time", r.at.Sub(reported), r.offered(), r.copyAsked())
				}
				r.at = r.at.Add(5 * time.Minute)
				r.sweep()
			}
			if !r.copyAsked() || r.offered() {
				t.Fatalf("after %s: copied = %v, offered = %v; want the hive's own copy asked for and the branch offered to nobody", config.DefaultPRCopyAfter, r.copyAsked(), r.offered())
			}
			if got := r.fake.record(); !slices.Equal(got, []string{"labels"}) {
				t.Fatalf("forge writes = %v, want the request label only: no needs-human, no comment", got)
			}
			// The copy is open: the original stays off the lanes for good.
			r.s.stageStore.MarkAdopted(r.key, r.it.Head, 99, r.at)
			for range 6 {
				r.at = r.at.Add(3 * time.Hour)
				if r.sweep(); r.offered() {
					t.Fatal("the branch went back on offer while its copy is open")
				}
			}
		})
	}
}

// The row says who has it and what happens next, not "fix owed".
func TestAnUnpushableRowSaysWhatHappensNext(t *testing.T) {
	r := unwritableRound(t, ghpkg.SquashSignoffCheck)
	r.cannotPush(t, "ada")
	row := r.row()
	w := row.PRWait
	if row.Simple.NeedsDecision || w == nil || w.Owner != "kay" || !strings.Contains(w.For, "rewrite the commit messages") || w.Deadline == nil || !strings.Contains(w.Then, "pull request of its own") {
		t.Fatalf("pr_wait = %+v, want the author, the rewrite, a time and the next step", w)
	}
	if said, until := w.words(); said != prWaitWordsTakeover+"kay" || until == nil {
		t.Fatalf("the chevron says %q until %v", said, until)
	}
}

// Another login may still push to an ordinary branch, so the others go first.
// When none of them can either, or nobody takes it for hub.pr_stuck_after, the
// hive takes the next step and the branch is not offered a third time.
func TestABranchOthersCannotPushEitherIsCopied(t *testing.T) {
	t.Run("a second worker cannot push", func(t *testing.T) {
		r := unwritableRound(t, "unit")
		r.cannotPush(t, "ada")
		if !r.offered() || r.s.ownCannotPushRefusal(r.it.Repo, r.it.Number, r.it.Head, "ada") == "" {
			t.Fatal("after one report the branch is for the others, not for ada")
		}
		r.cannotPush(t, "bob")
		r.at = r.at.Add(config.DefaultPRCopyAfter)
		if r.sweep(); !r.copyAsked() || r.offered() {
			t.Fatalf("copied = %v, offered = %v; want the copy", r.copyAsked(), r.offered())
		}
	})
	t.Run("nobody takes it", func(t *testing.T) {
		r := unwritableRound(t, "unit")
		r.cannotPush(t, "ada")
		r.at = r.at.Add(config.DefaultPRStuckAfter - 5*time.Minute)
		if r.sweep(); !r.offered() || r.copyAsked() {
			t.Fatal("the others lost their time")
		}
		r.at = r.at.Add(10 * time.Minute)
		if r.sweep(); !r.copyAsked() || r.offered() {
			t.Fatalf("copied = %v, offered = %v; want the stuck row carried on", r.copyAsked(), r.offered())
		}
	})
	t.Run("nobody even looked", func(t *testing.T) {
		r := unwritableRound(t, ghpkg.AICreditCheck)
		moved := r.at
		r.it.UpdatedAt = &moved
		r.at = r.at.Add(config.DefaultPRStuckAfter + time.Minute)
		if r.sweep(); !r.copyAsked() || r.offered() {
			t.Fatalf("copied = %v, offered = %v; want the stuck row carried on", r.copyAsked(), r.offered())
		}
	})
}

// Whoever can push it carries it on: where the hive may not, a worker that can.
func TestAnUnpushableWorkflowChangeGoesToAWorkerThatCan(t *testing.T) {
	r := unwritableRound(t, ghpkg.AICreditCheck)
	r.it.WorkflowPath = true
	r.cannotPush(t, "ada")
	r.at = r.at.Add(config.DefaultPRCopyAfter)
	r.s.rerouteCandidates = func(string) []RerouteCandidate { return []RerouteCandidate{{Login: "bee2", Capable: true}} }
	if how, to := unwritableStepFor(r.s, r.it, r.at); how != takeoverReroute || to != "bee2" {
		t.Fatalf("step = %d to %q, want bee2", how, to)
	}
	if title := carryOnTitle(r.it); !strings.Contains(title, "do not push to the author's branch") {
		t.Fatalf("the worker is told %q", title)
	}
	if got, _ := r.s.simpleTakeoverComing(r.it, r.s.clankerLaneClaims()); got != takeoverReroute {
		t.Fatalf("takeover = %d, want the hand-out", got)
	}
}

// What the hive must not carry on by itself, and the two switches.
func TestWhatIsNotCopied(t *testing.T) {
	for name, edit := range map[string]func(*retryRounds){
		"an author the lanes do not trust": func(r *retryRounds) { r.it.authorTrusted = false },
		"a person's own pull request":      func(r *retryRounds) { r.it.AuthorKind = authorKindHuman },
		"a security flag":                  func(r *retryRounds) { r.it.SentinelAlert = true },
		"a hold":                           func(r *retryRounds) { r.it.OnHold = true },
		"adoption asks first": func(r *retryRounds) {
			r.s.deps.Config.Governor.Labels.Stage.Adoption.MaintainerPolicy = config.AdoptionMaintainerPolicyAsk
		},
		"switched off":       func(r *retryRounds) { r.s.deps.Config.Hub.PRCopyAfter = "off" },
		"every takeover off": func(r *retryRounds) { off := -1; r.s.deps.Config.Hub.PRTakeoverLimit = &off },
	} {
		t.Run(name, func(t *testing.T) {
			r := unwritableRound(t, ghpkg.AICreditCheck)
			edit(r)
			r.s.clankerLaneClaims().recordNoWork(r.it.Repo, r.it.Number, clankerLaneNoWork{HeadSHA: r.it.Head, Outcome: clankerLaneOutcomeNotWritable, Holder: "ada#1"})
			for range 8 {
				r.at = r.at.Add(time.Hour)
				if how, _ := r.s.simpleTakeoverComing(r.it, r.s.clankerLaneClaims()); how == takeoverAuthorFirst || how == takeoverCopy {
					t.Fatalf("takeover = %d, want none of the new steps", how)
				}
				r.s.applyStallFallbackItems(context.Background(), []StageTrackerItem{r.it}, r.s.stageStore, r.at)
			}
			if r.copyAsked() {
				t.Fatal("the hive copied it")
			}
		})
	}
	r := unwritableRound(t, "unit")
	r.s.deps.Config.Hub.PRStuckAfter = "off"
	r.cannotPush(t, "ada")
	r.at = r.at.Add(48 * time.Hour)
	if r.sweep(); r.copyAsked() || !r.offered() {
		t.Fatal("with hub.pr_stuck_after off the head stays on offer to the others")
	}
}
