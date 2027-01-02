package adjudication

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// Self-tuning (hivecommons/hive#28821): the track record moves a kind's
// threshold one step at a time, from decisions the hive can trust only, and
// never touches the fact check, what always needs the owner, what the
// adjudicator may write, or shadow mode.

// tuneTrack is a record holding exactly these cases.
func tuneTrack(cases ...Case) *Track {
	tr, err := OpenTrack("")
	if err != nil {
		panic(err)
	}
	tr.state.Cases = cases
	return tr
}

// tuneCase is one decided case of a kind: author wrote the item, the
// adjudicator said rec, and by decided means at trackStart.
func tuneCase(k Kind, author string, rec, means Recommendation, by string) Case {
	return Case{Record: Record{Repo: k.Repo, ID: "1", Type: k.Type, Recommendation: rec, Revision: "r1", Author: author, At: trackStart},
		Kind: k, Outcome: &Outcome{By: by, Decision: "x", Means: means, At: trackStart}}
}

// tuneKind is the kind every counting test uses unless it says otherwise.
func tuneKind() Kind {
	return Kind{Type: TypeChange, Ask: "Approve?", Repo: "o/r", Author: "trusted", Size: "XS", Area: "code"}
}

// tuneAll is a predicate that trusts everybody.
func tuneAll(string, string) bool { return true }

// tuneFill adds n decided cases of one kind, each by its own author so the
// per-author cap never bites unless a test builds its own authors, agreed
// when accepted is true.
var tuneFillSeq int

func tuneFill(k Kind, n int, accepted bool) []Case {
	cases := make([]Case, 0, n)
	for i := range n {
		means := SendBack
		if accepted {
			means = Approve
		}
		cases = append(cases, tuneCase(k, fmt.Sprintf("w%d", tuneFillSeq+i), Approve, means, "sam"))
	}
	tuneFillSeq += n
	return cases
}

// The low end of the 95% range: 20 of 20 agreed is 0.84, 35 of 35 is 0.90 —
// "about 35 of 35" is what less hedging asks — and 10 of 20 is well under the
// 70% that says "needs the owner".
func TestTuneWilsonLowEnd(t *testing.T) {
	for _, c := range []struct {
		agreed, n int
		want      float64
	}{
		{20, 20, 0.839},
		{35, 35, 0.901},
		{10, 20, 0.299},
		{0, 20, 0.0},
		{1, 1, 0.206},
	} {
		if got := wilsonLow(c.agreed, c.n); got < c.want-0.001 || got > c.want+0.001 {
			t.Fatalf("wilsonLow(%d, %d) = %.4f, want about %.3f", c.agreed, c.n, got, c.want)
		}
	}
}

// Where people often decide otherwise, the kind steps to cautious and says
// "needs the owner"; observe, the default, returns the step without taking
// it.
func TestTuneCautious(t *testing.T) {
	k := tuneKind()
	tr := tuneTrack(tuneFill(k, 20, false)...)
	if steps := tr.Tune(trackStart, TuningObserve, tuneAll); len(steps) != 1 {
		t.Fatalf("observe proposed %v, want one step", steps)
	} else if steps[0].To != StanceCautious || steps[0].From != StanceNeutral {
		t.Fatalf("proposed %+v, want neutral to cautious", steps[0])
	}
	if got := tr.Stance(k); got != StanceNeutral {
		t.Fatalf("observe changed the stance to %q", got)
	}
	steps := tr.Tune(trackStart, TuningOn, tuneAll)
	if len(steps) != 1 || steps[0].Evidence.Cases != 20 || steps[0].Evidence.Accepted != 0 || steps[0].Evidence.Overridden != 20 {
		t.Fatalf("steps = %+v, want twenty overridden cases", steps)
	}
	if steps[0].Evidence.LowEnd >= tuneCautionBelow {
		t.Fatalf("low end = %v, want under %v", steps[0].Evidence.LowEnd, tuneCautionBelow)
	}
	if got := tr.Stance(k); got != StanceCautious {
		t.Fatalf("stance = %q, want cautious", got)
	}
	if again := tr.Tune(trackStart, TuningOn, tuneAll); len(again) != 0 {
		t.Fatalf("a kind at its target stepped again: %+v", again)
	}
}

// Where people agreed on 35 of 35 and nothing was taken back, the kind steps
// to confident; a case taken back within the week keeps it neutral.
func TestTuneConfident(t *testing.T) {
	k := tuneKind()
	tr := tuneTrack(tuneFill(k, 35, true)...)
	if steps := tr.Tune(trackStart, TuningOn, tuneAll); len(steps) != 1 || steps[0].To != StanceConfident {
		t.Fatalf("steps = %+v, want one step to confident", steps)
	}
	if got := tr.Stance(k); got != StanceConfident {
		t.Fatalf("stance = %q, want confident", got)
	}
	reversed := tuneFill(k, 35, true)
	reversed[0].ReversedAt = trackStart.Add(time.Hour)
	tr = tuneTrack(reversed...)
	if steps := tr.Tune(trackStart, TuningOn, tuneAll); len(steps) != 0 {
		t.Fatalf("a taken-back case still stepped: %+v", steps)
	}
	if got := tr.Stance(k); got != StanceNeutral {
		t.Fatalf("stance = %q, want neutral with a reversal counted", got)
	}
}

// Below 20 decided cases nothing moves.
func TestTuneSmallestSample(t *testing.T) {
	k := tuneKind()
	tr := tuneTrack(tuneFill(k, 19, false)...)
	if steps := tr.Tune(trackStart, TuningOn, tuneAll); len(steps) != 0 {
		t.Fatalf("nineteen cases moved a threshold: %+v", steps)
	}
	if got := tr.Stance(k); got != StanceNeutral {
		t.Fatalf("stance = %q, want neutral", got)
	}
}

// A kind with too few cases of its own falls back to its type and ask: the
// evidence is that pool's, the threshold still the kind's own, and a kind
// with enough cases of its own uses them instead.
func TestTuneFallsBackToTypeAndAsk(t *testing.T) {
	k := tuneKind()
	sibling := tuneKind()
	sibling.Repo = "o/sib"
	// Two kinds too small on their own; the type-and-ask pool they share
	// with k reaches the sample.
	a := tuneFill(Kind{Type: k.Type, Ask: k.Ask, Repo: "o/a"}, 12, false)
	b := tuneFill(Kind{Type: k.Type, Ask: k.Ask, Repo: "o/b"}, 12, false)
	tr := tuneTrack(append(append(a, b...), tuneFill(k, 5, false)...)...)
	steps := tr.Tune(trackStart, TuningOn, tuneAll)
	if len(steps) != 3 {
		t.Fatalf("steps = %+v, want one per kind that fell back", steps)
	}
	for _, s := range steps {
		if !s.Evidence.FellBack || s.To != StanceCautious || s.Evidence.Cases != 29 {
			t.Fatalf("step = %+v, want the shared pool's 29 cases, cautious", s)
		}
	}
	if got := tr.Stance(k); got != StanceCautious {
		t.Fatalf("the kind did not read the fallback evidence: %q", got)
	}
	if got := tr.Stance(sibling); got != StanceNeutral {
		t.Fatalf("a kind with no cases of its own was tuned: %q", got)
	}
	// A kind's own evidence wins over the fallback.
	own := tuneTrack(append(append(tuneFill(k, 35, true), a...), b...)...)
	steps = own.Tune(trackStart, TuningOn, tuneAll)
	if len(steps) != 3 {
		t.Fatalf("steps = %+v, want one per kind", steps)
	}
	for _, s := range steps {
		if s.Kind == k {
			if s.Evidence.FellBack || s.To != StanceConfident || s.Evidence.Cases != 35 {
				t.Fatalf("the kind's own step = %+v, want its 35 cases, confident", s)
			}
		} else if !s.Evidence.FellBack || s.Evidence.Cases != 59 {
			t.Fatalf("a sibling's step = %+v, want the fallback's 59 cases", s)
		}
	}
	if got := own.Stance(k); got != StanceConfident {
		t.Fatalf("the kind's own stance = %q, want confident", got)
	}
}

// One step at a time: a confident kind whose record turned bad steps back to
// neutral first, and a cautious kind whose record turned good steps up to
// neutral first.
func TestTuneOneStepAtATime(t *testing.T) {
	k := tuneKind()
	tr := tuneTrack(tuneFill(k, 35, true)...)
	tr.Tune(trackStart, TuningOn, tuneAll)
	if got := tr.Stance(k); got != StanceConfident {
		t.Fatalf("setup: stance = %q, want confident", got)
	}
	bad := tuneTrack(tuneFill(k, 35, false)...)
	bad.state.Tuning = tr.state.Tuning
	if steps := bad.Tune(trackStart.Add(tuneStepEvery), TuningOn, tuneAll); len(steps) != 1 || steps[0].To != StanceNeutral {
		t.Fatalf("steps = %+v, want one step back to neutral", steps)
	}
	if got := bad.Stance(k); got != StanceNeutral {
		t.Fatalf("stance = %q, want neutral after one step back", got)
	}
	good := tuneTrack(tuneFill(k, 35, true)...)
	cautious := tuneTrack(tuneFill(k, 20, false)...)
	cautious.Tune(trackStart, TuningOn, tuneAll)
	good.state.Tuning = cautious.state.Tuning
	if steps := good.Tune(trackStart.Add(tuneStepEvery), TuningOn, tuneAll); len(steps) != 1 || steps[0].To != StanceNeutral {
		t.Fatalf("steps = %+v, want one step up to neutral", steps)
	}
}

// A kind steps at most once in 7 days, and a revert starts that clock again.
func TestTuneStepRate(t *testing.T) {
	k := tuneKind()
	tr := tuneTrack(tuneFill(k, 20, false)...)
	if steps := tr.Tune(trackStart, TuningOn, tuneAll); len(steps) != 1 {
		t.Fatalf("setup: steps = %+v", steps)
	}
	// Same evidence, more of it, six days later: nothing.
	more := append(tuneFill(k, 20, false), tuneFill(k, 10, false)...)
	tr.state.Cases = more
	if steps := tr.Tune(trackStart.Add(6*24*time.Hour), TuningOn, tuneAll); len(steps) != 0 {
		t.Fatalf("a kind stepped twice in 7 days: %+v", steps)
	}
	if steps := tr.Tune(trackStart.Add(tuneStepEvery), TuningOn, tuneAll); len(steps) != 0 {
		t.Fatalf("a kind at its target stepped: %+v", steps)
	}
	if reverted, err := tr.RevertTuning(k, trackStart.Add(time.Hour)); err != nil || len(reverted) != 1 {
		t.Fatalf("revert = %v, %v", reverted, err)
	}
	if got := tr.Stance(k); got != StanceNeutral {
		t.Fatalf("after the revert stance = %q, want neutral", got)
	}
	// The evidence still says cautious, but the revert bought a week of quiet.
	if steps := tr.Tune(trackStart.Add(2*time.Hour), TuningOn, tuneAll); len(steps) != 0 {
		t.Fatalf("a reverted kind stepped at once: %+v", steps)
	}
	if steps := tr.Tune(trackStart.Add(time.Hour+tuneStepEvery), TuningOn, tuneAll); len(steps) != 1 {
		t.Fatalf("a reverted kind never stepped again: %+v", steps)
	}
}

// At most 3 cases per author count in one pool and window, so one author
// cannot teach a threshold alone.
func TestTunePerAuthorCap(t *testing.T) {
	k := tuneKind()
	one := make([]Case, 20)
	for i := range one {
		one[i] = tuneCase(k, "flooder", Approve, SendBack, "sam")
	}
	tr := tuneTrack(one...)
	if steps := tr.Tune(trackStart, TuningOn, tuneAll); len(steps) != 0 {
		t.Fatalf("one author's twenty cases moved a threshold: %+v", steps)
	}
	// Twenty authors, three cases each: all sixty count.
	many := make([]Case, 60)
	for i := range many {
		many[i] = tuneCase(k, string(rune('a'+i%20))+string(rune('a'+i/20)), Approve, SendBack, "sam")
	}
	tr = tuneTrack(many...)
	if steps := tr.Tune(trackStart, TuningOn, tuneAll); len(steps) != 1 || steps[0].Evidence.Cases != 60 {
		t.Fatalf("steps = %+v, want sixty cases from twenty authors", steps)
	}
}

// Items by untrusted authors never count, decisions by people the caller does
// not trust never count, and no trust rule at all counts nobody.
func TestTuneOnlyTrustedTeach(t *testing.T) {
	k := tuneKind()
	untrusted := tuneKind()
	untrusted.Author = "untrusted"
	cases := append(tuneFill(k, 10, false), tuneFill(untrusted, 30, false)...)
	tr := tuneTrack(cases...)
	if steps := tr.Tune(trackStart, TuningOn, tuneAll); len(steps) != 0 {
		t.Fatalf("untrusted authors' items counted: %+v", steps)
	}
	byStranger := make([]Case, 25)
	for i := range byStranger {
		byStranger[i] = tuneCase(k, string(rune('a'+i%5))+"-w", Approve, SendBack, "stranger")
	}
	tr = tuneTrack(byStranger...)
	if steps := tr.Tune(trackStart, TuningOn, func(_, login string) bool { return login == "sam" }); len(steps) != 0 {
		t.Fatalf("a stranger's decision counted: %+v", steps)
	}
	if steps := tr.Tune(trackStart, TuningOn, nil); len(steps) != 0 {
		t.Fatalf("with no trust rule anything counted: %+v", steps)
	}
	// A recommendation that says "needs the owner" has nothing to agree with,
	// and a decision that means nothing compares with nothing.
	skipped := make([]Case, 25)
	for i := range skipped {
		skipped[i] = tuneCase(k, string(rune('a'+i%5))+"-w", NeedsOwner, Approve, "sam")
		skipped[i].Outcome.Means = ""
	}
	tr = tuneTrack(skipped...)
	if steps := tr.Tune(trackStart, TuningOn, tuneAll); len(steps) != 0 {
		t.Fatalf("left-to-owner and no-decision cases counted: %+v", steps)
	}
}

// Only the last 30 days of decisions count.
func TestTuneWindow(t *testing.T) {
	k := tuneKind()
	old := tuneFill(k, 20, false)
	for i := range old {
		old[i].Outcome.At = trackStart.Add(-tuneWindow - time.Hour)
	}
	tr := tuneTrack(old...)
	if steps := tr.Tune(trackStart, TuningOn, tuneAll); len(steps) != 0 {
		t.Fatalf("old decisions counted: %+v", steps)
	}
	fresh := tuneFill(k, 20, false)
	for i := range fresh {
		fresh[i].Outcome.At = trackStart.Add(-tuneWindow + time.Hour)
	}
	tr = tuneTrack(fresh...)
	if steps := tr.Tune(trackStart, TuningOn, tuneAll); len(steps) != 1 {
		t.Fatalf("fresh decisions did not count: %+v", steps)
	}
}

// Off computes nothing, and a step is stored: what, from, to, the evidence
// and when.
func TestTuneOffAndStoredStep(t *testing.T) {
	k := tuneKind()
	tr := tuneTrack(tuneFill(k, 20, false)...)
	if steps := tr.Tune(trackStart, TuningOff, tuneAll); len(steps) != 0 {
		t.Fatalf("off proposed %+v", steps)
	}
	if steps := tr.Tune(trackStart, "nonsense", tuneAll); len(steps) != 0 {
		t.Fatalf("an unknown mode proposed %+v", steps)
	}
	steps := tr.Tune(trackStart, TuningOn, tuneAll)
	if len(steps) != 1 {
		t.Fatalf("steps = %+v", steps)
	}
	step := steps[0]
	if step.Kind != k || step.From != StanceNeutral || step.To != StanceCautious || !step.At.Equal(trackStart) ||
		step.Evidence.Cases != 20 || step.Evidence.Accepted != 0 || step.Evidence.Overridden != 20 {
		t.Fatalf("the stored step = %+v", step)
	}
	if report := tr.TuningReport(); len(report) != 1 || report[0].Stance != StanceCautious || report[0].Step == nil || report[0].Kind != k {
		t.Fatalf("report = %+v", report)
	}
}

// One call puts it back: the kind's own newest step, and every kind's when
// the kind is zero.
func TestTuneRevert(t *testing.T) {
	k := tuneKind()
	other := tuneKind()
	other.Repo = "o/other"
	tr := tuneTrack(append(tuneFill(k, 20, false), tuneFill(other, 20, false)...)...)
	if steps := tr.Tune(trackStart, TuningOn, tuneAll); len(steps) != 2 {
		t.Fatalf("setup: steps = %+v", steps)
	}
	reverted, err := tr.RevertTuning(other, trackStart.Add(time.Hour))
	if err != nil || len(reverted) != 1 || reverted[0].Kind != other {
		t.Fatalf("revert = %+v, %v", reverted, err)
	}
	if tr.Stance(k) != StanceCautious || tr.Stance(other) != StanceNeutral {
		t.Fatalf("after one revert: %q %q", tr.Stance(k), tr.Stance(other))
	}
	if again, err := tr.RevertTuning(other, trackStart.Add(2*time.Hour)); err != nil || len(again) != 0 {
		t.Fatalf("a stood step was reverted twice: %+v, %v", again, err)
	}
	all, err := tr.RevertTuning(Kind{}, trackStart.Add(3*time.Hour))
	if err != nil || len(all) != 1 || all[0].Kind != k {
		t.Fatalf("revert all = %+v, %v", all, err)
	}
	if tr.Stance(k) != StanceNeutral {
		t.Fatalf("after revert all stance = %q", tr.Stance(k))
	}
	if none, err := tr.RevertTuning(Kind{}, trackStart.Add(4*time.Hour)); err != nil || len(none) != 0 {
		t.Fatalf("revert of nothing = %+v, %v", none, err)
	}
}

// A tuned threshold survives a restart, and so does its history.
func TestTuneSurvivesRestart(t *testing.T) {
	file := filepath.Join(t.TempDir(), "track.json")
	tr, err := OpenTrack(file)
	if err != nil {
		t.Fatal(err)
	}
	k := tuneKind()
	for i, c := range tuneFill(k, 20, false) {
		c.ID = string(rune('A' + i))
		if err := tr.Recommended(c.Record, c.Kind); err != nil {
			t.Fatal(err)
		}
		if err := tr.Decided(k.Repo, c.ID, *c.Outcome); err != nil {
			t.Fatal(err)
		}
	}
	if steps := tr.Tune(trackStart, TuningOn, tuneAll); len(steps) != 1 {
		t.Fatalf("steps = %+v", steps)
	}
	again, err := OpenTrack(file)
	if err != nil {
		t.Fatal(err)
	}
	if got := again.Stance(k); got != StanceCautious {
		t.Fatalf("after a restart stance = %q, want cautious", got)
	}
	if report := again.TuningReport(); len(report) != 1 || report[0].Step == nil || report[0].Step.Evidence.Cases != 20 {
		t.Fatalf("after a restart report = %+v", report)
	}
}

// A cautious kind's threshold replaces the guess with "needs the owner" and
// keeps it in Requested; it never writes over what the adjudicator said, and
// never lifts a refusal. A confident kind's threshold words the record with
// less hedging, and shadow mode stands.
func TestRecordTuneToOwner(t *testing.T) {
	rec := Record{Repo: "o/r", ID: "1", Type: TypeChange, Recommendation: Approve, Revision: "r1",
		Reason: "Green on this head.", Checked: []string{"checks"}}
	rec.TuneToOwner()
	if rec.Recommendation != NeedsOwner || rec.Requested != Approve || !rec.Tuned {
		t.Fatalf("tuned = %+v, want needs-owner with the guess kept", rec)
	}
	if rec.Reason != "Green on this head." || len(rec.Checked) != 1 {
		t.Fatalf("tuning wrote over the adjudicator's words: %+v", rec)
	}
	shown := rec.Show(true)
	if !shown.Shadow || shown.Says != "The adjudicator would recommend approve, but people often decide otherwise on items like this: the owner decides." {
		t.Fatalf("shown = %q, shadow %v", shown.Says, shown.Shadow)
	}
	if plain := rec.Show(false).Says; plain != "The adjudicator recommends approve, but people often decide otherwise on items like this: the owner decides." {
		t.Fatalf("plain = %q", plain)
	}
	// A record that already says "needs the owner" is left alone, and neither
	// stance lifts a refusal the facts returned.
	refused := rec
	refused.Refusals = []Refusal{{Fact: FactCheckFailed, Detail: "Checks failed on this commit."}}
	refused.TuneToOwner()
	if refused.Recommendation != NeedsOwner || len(refused.Refusals) != 1 {
		t.Fatalf("tuning touched a refused record: %+v", refused)
	}
	sendBack := Record{Recommendation: SendBack, Note: "Add a test."}
	sendBack.TuneToOwner()
	if sendBack.Requested != SendBack || sendBack.Recommendation != NeedsOwner || sendBack.Note != "Add a test." {
		t.Fatalf("tuned send-back = %+v", sendBack)
	}
	// A confident kind's threshold changes wording only.
	confident := Record{Recommendation: Approve, Reason: "Green on this head."}
	confident.Stance = StanceConfident
	if confident.Recommendation != Approve || confident.Tuned {
		t.Fatalf("a confident stance changed the recommendation: %+v", confident)
	}
	if says := confident.Show(false).Says; says != "The adjudicator recommends: approve. On items like this, people have agreed." {
		t.Fatalf("confident wording = %q", says)
	}
}

// A guess self-tuning replaced with "needs the owner" is not an approval the
// fact check refused: the report keeps the two apart.
func TestTallyTunedIsNotRefused(t *testing.T) {
	tr := open(t)
	observe(t, tr, after(0), "", "1")
	rec := Record{Repo: "o/r", ID: "1", Type: TypeChange, Recommendation: Approve, Revision: "r1", At: after(2)}
	rec.TuneToOwner()
	if err := tr.Recommended(rec, Kind{Type: TypeChange, Ask: "Approve?"}); err != nil {
		t.Fatal(err)
	}
	decide(t, tr, "1", Approve, after(3))
	got := tr.Report(after(4), 1).Total
	if got.Refused != 0 || got.RefusedApproved != 0 || got.LeftToOwner != 1 {
		t.Fatalf("tally = %+v, want left to the owner and nothing refused", got)
	}
}
