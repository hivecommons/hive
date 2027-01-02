package kindtuning

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Every bound of hivecommons/hive#28821 gets its own test here: a bound that
// moves without the issue moving fails one of these.

// tuningNow is the clock every test stands still at.
var tuningNow = time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

// plainKind is one counted kind: a change that asks one question.
var plainKind = Kind{Type: "change", Ask: "CI is red on a trusted author's change", Repo: "testorg/testrepo", AuthorTrust: "trusted", Size: "S", Area: "code"}

// aCase is one decided case: author a, decided by the owner, n days before
// tuningNow, agreeing when agree is true.
func aCase(kind Kind, author string, daysAgo int, agree bool) Case {
	rec, decision := "hold", "approve"
	if agree {
		decision = "hold"
	}
	return Case{Kind: kind, Author: author, Decider: "owner", DeciderTrusted: true,
		Recommendation: rec, Decision: decision, At: tuningNow.Add(-time.Duration(daysAgo) * 24 * time.Hour)}
}

// manyCases builds n decided cases with distinct authors, agreeing agree.
func manyCases(kind Kind, n int, agree bool) []Case {
	out := make([]Case, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, aCase(kind, "author-"+string(rune('a'+i%26))+string(rune('0'+i/26)), i%7, agree))
	}
	return out
}

func TestWindowCountsOnlyTheLastThirtyDays(t *testing.T) {
	// Twenty agreeing cases inside the window move nothing (they already
	// agree); the same twenty pushed outside the window leave too small a
	// sample to move anything at all.
	kind := plainKind
	inside := manyCases(kind, 35, true)
	if moves := New("").Scan(tuningNow, inside); len(moves) != 1 || moves[0].To != PostureConfident {
		t.Fatalf("a 30-of-30 kind inside the window moved %+v", moves)
	}
	for i := range inside {
		inside[i].At = inside[i].At.Add(-Window)
	}
	if moves := New("").Scan(tuningNow, inside); len(moves) != 0 {
		t.Fatalf("cases outside the 30-day window moved %+v", moves)
	}
}

func TestSmallestSampleIsTwentyDecidedCases(t *testing.T) {
	kind := plainKind
	disagree := func(n int) []Case {
		out := manyCases(kind, n, false)
		// Ten of twenty disagree; below the sample, nothing moves.
		for i := 0; i < n/2 && i < len(out); i++ {
			out[i].Decision = out[i].Recommendation
		}
		return out
	}
	if moves := New("").Scan(tuningNow, disagree(MinSample-1)); len(moves) != 0 {
		t.Fatalf("%d cases moved something; the smallest sample is %d", MinSample-1, MinSample)
	}
	moves := New("").Scan(tuningNow, disagree(MinSample))
	if len(moves) != 1 || moves[0].To != PostureCautious {
		t.Fatalf("twenty decided cases with half disagreeing moved %+v", moves)
	}
}

func TestCautionWhenTheLowEndIsUnderSeventyPercent(t *testing.T) {
	// 14 of 20 agree: the Wilson low end of 0.70 agreement sits far under
	// 70%, so the kind says "needs the owner" instead of guessing.
	cases := manyCases(plainKind, MinSample, true)
	for i := 0; i < 6; i++ {
		cases[i].Decision = "close"
	}
	moves := New("").Scan(tuningNow, cases)
	if len(moves) != 1 || moves[0].To != PostureCautious {
		t.Fatalf("a kind people often decide otherwise moved %+v", moves)
	}
	// 20 of 20 agree: the low end is 0.84, over 70% and under 90%, so the
	// kind stays standard — no move either way.
	cases = manyCases(plainKind, MinSample, true)
	if moves := New("").Scan(tuningNow, cases); len(moves) != 0 {
		t.Fatalf("an agreeing-but-not-decisive kind moved %+v", moves)
	}
	// 18 of 20 agree: low end 0.699... under 70%? Wilson(0.9, 20) = 0.699+
	// — right at the line; use 17 of 20 (0.85) whose low end is 0.65.
	cases = manyCases(plainKind, MinSample, true)
	for i := 0; i < 3; i++ {
		cases[i].Decision = "close"
	}
	if e := evidenceOf(&group{cases: cases}, false); e.LowEnd >= CautionBelow {
		t.Fatalf("17 of 20 low end = %v, want under %v", e.LowEnd, CautionBelow)
	}
}

func TestLessHedgingNeedsNinetyPercentAndNothingTakenBack(t *testing.T) {
	// "About 35 of 35": the Wilson low end of 35/35 is 0.901, of 34/34 is
	// 0.898.
	if low := wilsonLow(35, 35); low < ConfidentAt {
		t.Fatalf("wilsonLow(35,35) = %v, want at least %v", low, ConfidentAt)
	}
	if low := wilsonLow(34, 34); low >= ConfidentAt {
		t.Fatalf("wilsonLow(34,34) = %v, want under %v", low, ConfidentAt)
	}
	cases := manyCases(plainKind, 35, true)
	moves := New("").Scan(tuningNow, cases)
	if len(moves) != 1 || moves[0].To != PostureConfident {
		t.Fatalf("35 of 35 agreeing moved %+v", moves)
	}
	// 20 of 20 agrees at 0.84 low end: not enough to hedge less.
	if low := wilsonLow(20, 20); low >= ConfidentAt {
		t.Fatalf("wilsonLow(20,20) = %v, want under %v", low, ConfidentAt)
	}
	// A reversal in the window keeps the kind from hedging less, whatever
	// the rate says.
	reversed := manyCases(plainKind, 35, true)
	reversed = append(reversed, Case{Kind: plainKind, Author: "author-r", Decider: "owner", DeciderTrusted: true,
		Recommendation: "hold", Decision: "hold", At: tuningNow.Add(-24 * time.Hour), Reversed: true})
	if moves := New("").Scan(tuningNow, reversed); len(moves) != 0 {
		t.Fatalf("a taken-back decision still allowed hedging less: %+v", moves)
	}
}

func TestOneStepPerKindAtMostOnceInSevenDays(t *testing.T) {
	st := New("")
	cases := manyCases(plainKind, MinSample, false)
	first, err := st.Tune(tuningNow, cases)
	if err != nil || len(first) != 1 || first[0].To != PostureCautious {
		t.Fatalf("first tune: %+v err=%v", first, err)
	}
	// New evidence for the opposite direction arrives at once; the kind
	// may not take its next step for seven days.
	agreeing := manyCases(plainKind, 35, true)
	if moves, err := st.Tune(tuningNow.Add(24*time.Hour), agreeing); err != nil || len(moves) != 0 {
		t.Fatalf("a kind stepped twice inside seven days: %+v err=%v", moves, err)
	}
	// After the cooldown it takes exactly one step: cautious to standard,
	// not straight to confident.
	moves, err := st.Tune(tuningNow.Add(StepCooldown), agreeing)
	if err != nil || len(moves) != 1 || moves[0].From != PostureCautious || moves[0].To != PostureStandard {
		t.Fatalf("the step after the cooldown = %+v err=%v, want cautious to standard", moves, err)
	}
	moves, err = st.Tune(tuningNow.Add(2*StepCooldown), agreeing)
	if err != nil || len(moves) != 1 || moves[0].To != PostureConfident {
		t.Fatalf("the second step = %+v err=%v, want confident", moves, err)
	}
	// Already confident: nothing further that way.
	if moves, err := st.Tune(tuningNow.Add(3*StepCooldown), agreeing); err != nil || len(moves) != 0 {
		t.Fatalf("a confident kind stepped further: %+v err=%v", moves, err)
	}
}

func TestAtMostThreeCasesPerAuthorKindAndWindow(t *testing.T) {
	// Twenty cases from one author: the cap keeps three, under the smallest
	// sample, so nothing moves — one author cannot teach a posture.
	one := plainKind
	cases := make([]Case, 0, MinSample)
	for i := 0; i < MinSample; i++ {
		cases = append(cases, aCase(one, "the-same-author", i%7, false))
	}
	if moves := New("").Scan(tuningNow, cases); len(moves) != 0 {
		t.Fatalf("one author's %d cases moved %+v", MinSample, moves)
	}
	// The same cases spread over twelve authors, three each, count in
	// full: thirty-six agreeing cases reach the 90% low end.
	mixed := make([]Case, 0, 36)
	for i := 0; i < 36; i++ {
		mixed = append(mixed, aCase(one, "author-"+string(rune('a'+i/3)), i%7, true))
	}
	moves := New("").Scan(tuningNow, mixed)
	if len(moves) != 1 || moves[0].To != PostureConfident {
		t.Fatalf("capped authors' cases moved %+v", moves)
	}
	// Cases with no author login share one bucket, so records from before
	// the author was written fail closed.
	unknown := manyCases(plainKind, MinSample, true)
	for i := range unknown {
		unknown[i].Author = ""
	}
	if moves := New("").Scan(tuningNow, unknown); len(moves) != 0 {
		t.Fatalf("unknown-author cases escaped the per-author cap: %+v", moves)
	}
}

func TestOnlyATrustedPersonsDecisionCounts(t *testing.T) {
	cases := manyCases(plainKind, MinSample, false)
	for i := range cases {
		cases[i].Decider, cases[i].DeciderTrusted = "anyone", false
	}
	if moves := New("").Scan(tuningNow, cases); len(moves) != 0 {
		t.Fatalf("an untrusted person's decisions taught a posture: %+v", moves)
	}
	// A needs-owner recommendation is nothing to agree with, and a decision
	// that amounts to none of the recommendations compares with nothing.
	cases = manyCases(plainKind, MinSample, true)
	for i := range cases {
		cases[i].Recommendation = "needs-owner"
	}
	if moves := New("").Scan(tuningNow, cases); len(moves) != 0 {
		t.Fatalf("needs-owner recommendations were counted: %+v", moves)
	}
	cases = manyCases(plainKind, MinSample, true)
	for i := range cases {
		cases[i].Decision = ""
	}
	if moves := New("").Scan(tuningNow, cases); len(moves) != 0 {
		t.Fatalf("decisions that compare with nothing were counted: %+v", moves)
	}
}

func TestUntrustedAuthorsNeverCountAndAreNeverConfident(t *testing.T) {
	untrusted := plainKind
	untrusted.AuthorTrust = "untrusted"
	if moves := New("").Scan(tuningNow, manyCases(untrusted, MinSample, true)); len(moves) != 0 {
		t.Fatalf("an untrusted author's items taught a posture: %+v", moves)
	}
	// A kind pooled at type and ask may be confident; the lookup refuses it
	// for a kind the hive does not trust, because an untrusted author
	// always needs the owner whatever the pooled rate says.
	st := New("")
	if _, err := st.Tune(tuningNow, manyCases(plainKind, 35, true)); err != nil {
		t.Fatalf("tune: %v", err)
	}
	if st.Posture(plainKind) != PostureConfident {
		t.Fatalf("a trusted kind was not confident")
	}
	if got := st.Posture(untrusted); got != PostureStandard {
		t.Fatalf("an untrusted kind's posture = %q, want standard (never confident)", got)
	}
	if advice := st.Advice(untrusted); strings.Contains(advice, "without hedging") {
		t.Fatalf("an untrusted kind was told to hedge less: %q", advice)
	}
}

func TestASmallKindFallsBackToTypeAndAsk(t *testing.T) {
	// Two kinds of ten cases each, too small alone, sharing type and ask:
	// the pooled twenty support one move at the fallback level, and the
	// posture of each small kind reads through it.
	one, two := plainKind, plainKind
	one.Size, two.Size = "S", "M"
	cases := append(manyCases(one, 10, false), manyCases(two, 10, false)...)
	moves := New("").Scan(tuningNow, cases)
	if len(moves) != 1 || moves[0].Level != LevelFallback || moves[0].Evidence.Fallback != true {
		t.Fatalf("two small kinds did not pool at type and ask: %+v", moves)
	}
	st := New("")
	if _, err := st.Tune(tuningNow, cases); err != nil {
		t.Fatalf("tune: %v", err)
	}
	if st.Posture(one) != PostureCautious || st.Posture(two) != PostureCautious {
		t.Fatalf("small kinds did not read the pooled posture: %q %q", st.Posture(one), st.Posture(two))
	}
	// A kind with its own posture wins over the fallback.
	st = New("")
	if _, err := st.Tune(tuningNow, append(manyCases(one, MinSample, false), manyCases(two, 10, true)...)); err != nil {
		t.Fatalf("tune: %v", err)
	}
	if st.Posture(one) != PostureCautious {
		t.Fatalf("the kind's own posture was lost to the fallback")
	}
}

func TestEachChangeIsStoredAndOneCallPutsItBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kind-tuning.json")
	st := New(path)
	moves, err := st.Tune(tuningNow, manyCases(plainKind, MinSample, false))
	if err != nil || len(moves) != 1 {
		t.Fatalf("tune: %+v err=%v", moves, err)
	}
	change := moves[0]
	if change.From != PostureStandard || change.To != PostureCautious || change.Evidence.Counted != MinSample {
		t.Fatalf("the stored change = %+v", change)
	}
	// A restart keeps the posture and the change.
	st = New(path)
	if st.Posture(plainKind) != PostureCautious {
		t.Fatalf("the posture did not survive a restart")
	}
	history := st.History()
	if len(history) != 1 || history[0].ID != change.ID {
		t.Fatalf("history after restart = %+v", history)
	}
	if _, err := st.Revert("kt-none", "owner", tuningNow); err != ErrUnknownChange {
		t.Fatalf("reverting an unknown change: %v", err)
	}
	back, err := st.Revert(change.ID, "owner", tuningNow.Add(time.Hour))
	if err != nil || back.RevertedBy != "owner" {
		t.Fatalf("revert: %+v err=%v", back, err)
	}
	if st.Posture(plainKind) != PostureStandard {
		t.Fatalf("the revert did not put the posture back: %q", st.Posture(plainKind))
	}
	if _, err := st.Revert(change.ID, "owner", tuningNow); err != ErrAlreadyReverted {
		t.Fatalf("reverting twice: %v", err)
	}
}

func TestScanWritesNothing(t *testing.T) {
	// Observe mode: the bounds are scanned and nothing changes.
	path := filepath.Join(t.TempDir(), "kind-tuning.json")
	st := New(path)
	if moves := st.Scan(tuningNow, manyCases(plainKind, MinSample, false)); len(moves) != 1 {
		t.Fatalf("scan found nothing to log: %+v", moves)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("observe mode wrote the store: %v", err)
	}
	if st.Posture(plainKind) != PostureStandard {
		t.Fatalf("observe mode changed a posture: %q", st.Posture(plainKind))
	}
}

func TestAdviceIsWordingOnly(t *testing.T) {
	st := New("")
	if advice := st.Advice(plainKind); advice != "" {
		t.Fatalf("a standard kind got advice: %q", advice)
	}
	if _, err := st.Tune(tuningNow, manyCases(plainKind, MinSample, false)); err != nil {
		t.Fatalf("tune: %v", err)
	}
	cautious := st.Advice(plainKind)
	if !strings.Contains(cautious, "needs-owner") || strings.Contains(cautious, "approve it") {
		t.Fatalf("cautious advice = %q, want the needs-owner sentence", cautious)
	}
	// The advice never names an item, never quotes an item's words, and
	// never overrides the recommendation contract: it is one fixed
	// sentence about the kind.
	if strings.Contains(cautious, "#") {
		t.Fatalf("cautious advice named an item: %q", cautious)
	}
}

func TestADamagedStoreIsSetAsideNotReset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kind-tuning.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := New(path)
	if moves, err := st.Tune(tuningNow, manyCases(plainKind, MinSample, false)); err != nil || len(moves) != 1 {
		t.Fatalf("tune on a damaged store: %+v err=%v", moves, err)
	}
	if !strings.Contains(st.Notice(), "set aside") {
		t.Fatalf("notice = %q, want the damaged-file notice", st.Notice())
	}
	if _, err := os.Stat(path + ".corrupt"); err != nil {
		t.Fatalf("the damaged store was not set aside: %v", err)
	}
	if st.Posture(plainKind) != PostureCautious {
		t.Fatalf("the damaged store's replacement did not take: %q", st.Posture(plainKind))
	}
}

// A store whose file cannot be read is never written over: the moves are
// kept in memory and the error says why.
func TestAnUnreadableStoreIsNotOverwritten(t *testing.T) {
	st := New(t.TempDir())
	if moves, err := st.Tune(tuningNow, manyCases(plainKind, MinSample, false)); err == nil {
		t.Fatalf("tune on an unreadable store: %+v err=%v", moves, err)
	}
	if !strings.Contains(st.Notice(), "unreadable") {
		t.Fatalf("notice = %q, want the unreadable-file notice", st.Notice())
	}
}

// A store whose file cannot be written reports it: the moves are kept in
// memory and Tune says the path failed.
func TestPersistReportsAPathItCannotWrite(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "kind-tuning.json.tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	st := New(filepath.Join(dir, "kind-tuning.json"))
	if moves, err := st.Tune(tuningNow, manyCases(plainKind, MinSample, false)); err == nil {
		t.Fatalf("tune onto a blocked path: %+v err=%v", moves, err)
	}
}

// The owner's page reads the live postures and the whole history: every
// posture, key order, and every change newest first.
func TestSnapshotListsEveryLivePostureAndHistoryEveryChange(t *testing.T) {
	st := New("")
	if got := st.Snapshot(); len(got) != 0 {
		t.Fatalf("an empty store snapshots %+v", got)
	}
	other := plainKind
	other.Ask = "A person must decide"
	cases := append(manyCases(plainKind, MinSample, false), manyCases(other, 35, true)...)
	moves, err := st.Tune(tuningNow, cases)
	if err != nil || len(moves) != 2 {
		t.Fatalf("tune: %+v err=%v", moves, err)
	}
	got := st.Snapshot()
	if len(got) != 2 || got[0].Key >= got[1].Key {
		t.Fatalf("snapshot = %+v, want two postures in key order", got)
	}
	if got[0].Posture != PostureConfident || got[1].Posture != PostureCautious {
		t.Fatalf("snapshot = %+v, want the confident kind before the cautious one", got)
	}
	if got[0].Kind == "" || got[0].Level != LevelKind || !got[0].LastStep.Equal(tuningNow) {
		t.Fatalf("snapshot = %+v, want the kind, the level and the step time", got[0])
	}
	history := st.History()
	if len(history) != 2 || history[0].At.Before(history[1].At) {
		t.Fatalf("history = %+v, want every change, newest first", history)
	}
}

// The advice sentences are fixed: one for a cautious kind, one for a
// confident one, none at standard.
func TestPostureAdviceIsOneFixedSentence(t *testing.T) {
	if got := PostureAdvice(PostureStandard, "a change"); got != "" {
		t.Fatalf("standard advice = %q", got)
	}
	if got := PostureAdvice(PostureCautious, "a change"); !strings.Contains(got, "needs-owner") || !strings.Contains(got, "a change") {
		t.Fatalf("cautious advice = %q", got)
	}
	if got := PostureAdvice(PostureConfident, "a change"); !strings.Contains(got, "without hedging") || !strings.Contains(got, "a change") {
		t.Fatalf("confident advice = %q", got)
	}
}

// A kind with no facts read is still described, in plain words.
func TestAnUnreadKindIsDescribedInPlainWords(t *testing.T) {
	if got := (Kind{}).describe(); got != "an item of an unread kind" {
		t.Fatalf("an empty kind describes as %q", got)
	}
	got := Kind{Type: "issue", Ask: "Why?", Repo: "o/r", AuthorTrust: "untrusted", Size: "S", Area: "docs"}.describe()
	for _, want := range []string{"a issue", "asking: Why?", "in o/r", "by an untrusted author", "size S", "docs files"} {
		if !strings.Contains(got, want) {
			t.Fatalf("describe = %q, want %q in it", got, want)
		}
	}
}

// The Wilson bound of no sample is zero, not a divide by zero.
func TestWilsonLowOfNothingIsZero(t *testing.T) {
	if low := wilsonLow(0, 0); low != 0 {
		t.Fatalf("wilsonLow of no sample = %v", low)
	}
}

// A kind the hive does not trust is never confident, whatever the pooled
// rate at its type and ask says.
func TestAPooledConfidentPostureIsRefusedForAnUntrustedKind(t *testing.T) {
	one, two := plainKind, plainKind
	one.Size, two.Size = "S", "M"
	cases := append(manyCases(one, 18, true), manyCases(two, 17, true)...)
	st := New("")
	moves, err := st.Tune(tuningNow, cases)
	if err != nil || len(moves) != 1 || moves[0].To != PostureConfident || moves[0].Level != LevelFallback {
		t.Fatalf("pooled tune: %+v err=%v", moves, err)
	}
	if st.Posture(one) != PostureConfident {
		t.Fatalf("a trusted small kind = %q, want confident through the fallback", st.Posture(one))
	}
	untrusted := one
	untrusted.AuthorTrust = "untrusted"
	if got := st.Posture(untrusted); got != PostureStandard {
		t.Fatalf("an untrusted kind = %q, want standard", got)
	}
}
