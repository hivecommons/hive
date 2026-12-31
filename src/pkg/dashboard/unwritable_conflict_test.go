package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// conflictRound is a hive with a trusted contributor's pull request on a branch
// of the repository that conflicts with its base, on a clock of its own. The
// hive did not write the branch, so no worker may push the merge to it.
func conflictRound(t *testing.T) *retryRounds {
	t.Helper()
	r := newRetryRounds(t)
	r.it.Author, r.it.AuthorKind, r.it.authorTrusted = "kay", authorKindClanker, true
	r.setConflict(true)
	r.s.rerouteCandidates = func(string) []RerouteCandidate { return nil }
	return r
}

func (r *retryRounds) setConflict(on bool) {
	r.it.baseConflict, r.it.ConflictsWithBase = on, on
	if on {
		r.it.Reason, r.it.Modifiers = stagelabels.LaneReasonConflicting, []string{modNeedsRebase}
	} else {
		r.it.Reason, r.it.Modifiers = "", nil
	}
}

// push is the author's push of head.
func (r *retryRounds) push(head string) {
	r.it.Head = head
	r.s.stageStore.ObserveHead(r.key, head, stagelabels.ReturnedToContributor, r.it.Reason)
}

// waitsThenCopies sweeps every five minutes until wait from since has passed and
// fails when the copy is asked for before then, or is not asked for after.
func (r *retryRounds) waitsThenCopies(t *testing.T, since time.Time, wait time.Duration) {
	t.Helper()
	for r.at.Before(since.Add(wait - time.Minute)) {
		if r.sweep(); r.copyAsked() {
			t.Fatalf("copied %s after the conflict began, before its %s", r.at.Sub(since), wait)
		}
		r.at = r.at.Add(5 * time.Minute)
	}
	r.at = since.Add(wait)
	if r.sweep(); !r.copyAsked() {
		t.Fatalf("%s after the conflict began nothing was carried on", r.at.Sub(since))
	}
}

// hivecommons/hive#29180: a conflict on a branch nobody may push to waited for
// hours, because no worker reported "not writable". The conflict counts as that
// report: after hub.pr_copy_after the hive carries the change on.
func TestAConflictNobodyMayPushIsCopiedWithoutAReport(t *testing.T) {
	r := conflictRound(t)
	r.sweep()
	began := r.at
	if how, at := r.s.simpleTakeoverComing(r.it, r.s.clankerLaneClaims()); how != takeoverAuthorFirst || !at.Equal(began.Add(config.DefaultPRCopyAfter)) {
		t.Fatalf("takeover = %d at %v, want the author's time until %v", how, at, began.Add(config.DefaultPRCopyAfter))
	}
	r.waitsThenCopies(t, began, config.DefaultPRCopyAfter)
	if r.offered() {
		t.Fatal("the branch is still offered while the hive carries it on")
	}
}

// A push that leaves the conflict does not start the clock again.
func TestAPushThatLeavesTheConflictKeepsItsClock(t *testing.T) {
	r := conflictRound(t)
	r.sweep()
	began := r.at
	r.at = r.at.Add(20 * time.Minute)
	r.push("def456")
	r.waitsThenCopies(t, began, config.DefaultPRCopyAfter)
}

// A push that solves the conflict ends its clock; a conflict back within a day
// goes on from the earlier time, and one back later starts a new one.
func TestAPushThatSolvesTheConflictEndsItsClock(t *testing.T) {
	r := conflictRound(t)
	r.sweep()
	began := r.at
	r.at = r.at.Add(20 * time.Minute)
	r.push("def456")
	r.setConflict(false)
	for range 12 {
		r.at = r.at.Add(10 * time.Minute)
		if r.sweep(); r.copyAsked() {
			t.Fatal("a branch that no longer conflicts was carried on")
		}
	}
	// Back within the day: it is long past the author's time.
	r.push("aaa111")
	r.setConflict(true)
	if r.sweep(); !r.copyAsked() {
		t.Fatalf("a conflict back %s after it began went on from scratch", r.at.Sub(began))
	}

	r = conflictRound(t)
	r.sweep()
	r.push("def456")
	r.setConflict(false)
	r.sweep()
	r.at = r.at.Add(stagelabels.ConflictReturnWithin + time.Hour)
	r.sweep()
	r.push("bbb222")
	r.setConflict(true)
	r.sweep()
	r.waitsThenCopies(t, r.at, config.DefaultPRCopyAfter)
}

// While its author is online the hive waits for them.
func TestAConflictWaitsForAnAuthorWhoIsThere(t *testing.T) {
	r := conflictRound(t)
	r.it.Presence = &StageTrackerPresence{Login: "kay", State: presenceStateOnline}
	r.sweep()
	for range 8 {
		r.at = r.at.Add(30 * time.Minute)
		if r.sweep(); r.copyAsked() {
			t.Fatal("the hive carried the branch on while its author was at it")
		}
	}
	if how, at := r.s.simpleTakeoverComing(r.it, r.s.clankerLaneClaims()); how != takeoverAuthorFirst || !at.After(r.at) {
		t.Fatalf("takeover = %d at %v, want the author's time", how, at)
	}
	r.it.Presence.State = presenceStateOffline
	if r.sweep(); !r.copyAsked() {
		t.Fatal("the author left and nothing was carried on")
	}
}

// The guards stay: no person's own pull request, no hold, no security flag, and
// no branch the hive's workers may push to.
func TestWhatConflictIsNotCopied(t *testing.T) {
	for name, edit := range map[string]func(*retryRounds){
		"a person's own pull request": func(r *retryRounds) { r.it.AuthorKind = authorKindHuman },
		"a security flag":             func(r *retryRounds) { r.it.SentinelAlert = true },
		"a hold":                      func(r *retryRounds) { r.it.OnHold = true },
		"the hive's own branch":       func(r *retryRounds) { r.it.AuthorKind = authorKindHive },
		"a fork":                      func(r *retryRounds) { r.it.FromFork = true },
	} {
		t.Run(name, func(t *testing.T) {
			r := conflictRound(t)
			edit(r)
			for range 8 {
				r.at = r.at.Add(time.Hour)
				if r.sweep(); r.copyAsked() {
					t.Fatal("the hive copied it")
				}
			}
		})
	}
}
