package improve

import (
	"context"
	"strings"
	"testing"
	"time"
)

type fakeFiler struct {
	next        int
	refs        []Ref
	reqs        []FileRequest
	state       map[Ref]string
	notes       []string
	err         error
	stateErr    error
	annotateErr error
}

func newFakeFiler() *fakeFiler { return &fakeFiler{state: map[Ref]string{}} }

func (f *fakeFiler) File(_ context.Context, req FileRequest) (Ref, error) {
	if f.err != nil {
		return Ref{}, f.err
	}
	f.next++
	ref := Ref{Repo: "o/r", Number: f.next}
	f.refs = append(f.refs, ref)
	f.reqs = append(f.reqs, req)
	return ref, nil
}

func (f *fakeFiler) State(_ context.Context, ref Ref) (string, error) {
	if f.stateErr != nil {
		return StateUnknown, f.stateErr
	}
	if s := f.state[ref]; s != "" {
		return s, nil
	}
	return StateOpen, nil
}

func (f *fakeFiler) Annotate(_ context.Context, _ Ref, note string) error {
	if f.annotateErr != nil {
		return f.annotateErr
	}
	f.notes = append(f.notes, note)
	return nil
}

type fakeGapFeed struct{ gaps []Gap }

func (f fakeGapFeed) RecentGaps(time.Time) []Gap { return f.gaps }

func newTestStore(now *time.Time) *Store {
	st, _ := NewStore("", StoreOptions{Now: func() time.Time { return *now }})
	return st
}

func addSignals(st *Store, at time.Time, question string, neg int) {
	for i := 0; i < neg; i++ {
		st.RecordTurn(Signal{At: at, Intent: IntentQuestion, Outcome: OutcomeGap, Question: question})
	}
}

func TestPassFilesAtMostMaxPerPass(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	st := newTestStore(&now)
	addSignals(st, now.Add(-time.Hour), "how do I deploy the operator", 2)
	addSignals(st, now.Add(-time.Hour), "where is the release schedule", 2)
	addSignals(st, now.Add(-time.Hour), "what is the meeting retention", 2)
	f := newFakeFiler()
	p := NewPass(Options{Store: st, Filer: f, Repo: "o/r", MinEvidence: 1, MaxPerPass: 2, MaxPerDay: 10,
		Window: time.Hour, Backoff: time.Hour, Now: func() time.Time { return now }})
	res := p.Run(context.Background())
	if len(res.Filed) != 2 || f.next != 2 {
		t.Fatalf("want 2 filed, got %d (%v)", len(res.Filed), res.Errors)
	}
}

func TestPassRespectsDailyCap(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	st := newTestStore(&now)
	for i := 0; i < 3; i++ {
		st.AddFiled(Filed{Ref: Ref{Repo: "o/r", Number: i + 1}, Theme: "old", FiledAt: now.Add(-time.Hour)})
	}
	addSignals(st, now.Add(-time.Hour), "how do I deploy the operator", 2)
	f := newFakeFiler()
	p := NewPass(Options{Store: st, Filer: f, Repo: "o/r", MinEvidence: 1, MaxPerPass: 2, MaxPerDay: 3,
		Window: time.Hour, Backoff: time.Hour, Now: func() time.Time { return now }})
	res := p.Run(context.Background())
	if len(res.Filed) != 0 || f.next != 0 {
		t.Fatalf("daily cap reached: want 0 filed, got %d", len(res.Filed))
	}
}

func TestPassDedupesAndBacksOff(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	st := newTestStore(&now)
	addSignals(st, now.Add(-time.Hour), "how do I deploy the operator", 2)
	theme := ThemeKey("how do I deploy the operator")
	// A still-open item for the theme blocks a second filing.
	st.AddFiled(Filed{Ref: Ref{Repo: "o/r", Number: 7}, Theme: theme, FiledAt: now.Add(-48 * time.Hour)})
	f := newFakeFiler()
	p := NewPass(Options{Store: st, Filer: f, Repo: "o/r", MinEvidence: 1, MaxPerPass: 2, MaxPerDay: 10,
		Window: time.Hour, Backoff: 2 * time.Hour, Now: func() time.Time { return now }})
	res := p.Run(context.Background())
	if len(res.Filed) != 0 {
		t.Fatalf("open item should block refiling, got %+v", res.Filed)
	}
	// A recently closed item backs off too: its result is still being
	// measured.
	st.UpdateFiled(Filed{Ref: Ref{Repo: "o/r", Number: 7}, Theme: theme, FiledAt: now.Add(-time.Hour), ClosedAt: ptr(now.Add(-time.Minute))})
	res = p.Run(context.Background())
	if len(res.Filed) != 0 {
		t.Fatalf("backoff should block refiling, got %+v", res.Filed)
	}
}

func TestPassMeasuresClosedItemBeforeAfter(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	st := newTestStore(&now)
	addSignals(st, now.Add(-2*time.Hour), "how do I deploy the operator", 3)
	f := newFakeFiler()
	p := NewPass(Options{Store: st, Filer: f, Repo: "o/r", MinEvidence: 1, MaxPerPass: 1, MaxPerDay: 10,
		Window: 24 * time.Hour, Backoff: 24 * time.Hour, Now: func() time.Time { return now }})
	res := p.Run(context.Background())
	if len(res.Filed) != 1 {
		t.Fatalf("want one filed item, got %+v", res)
	}
	// Later: the item closed; the question came back four times and only
	// one of those was still a gap.
	now = now.Add(2 * time.Hour)
	addSignals(st, now.Add(-time.Hour), "how do I deploy the operator", 1)
	for i := 0; i < 3; i++ {
		st.RecordTurn(Signal{At: now.Add(-time.Hour), Intent: IntentQuestion, Outcome: OutcomeAnswered,
			Question: "how do I deploy the operator", Source: SourceRetriever})
	}
	f.state[res.Filed[0].Ref] = StateClosed
	res = p.Run(context.Background())
	if len(res.Measurements) != 1 {
		t.Fatalf("want a before/after measurement, got %+v", res.Measurements)
	}
	m := res.Measurements[0]
	if m.BeforeAsks == 0 || m.AfterAsks == 0 || len(f.notes) != 1 {
		t.Fatalf("measurement incomplete: %+v notes=%v", m, f.notes)
	}
	if m.RateAfter >= m.RateBefore {
		t.Fatalf("want the after rate to fall, got before %v after %v", m.RateBefore, m.RateAfter)
	}
	// The measurement persisted on the item.
	filed := st.Filed()
	if len(filed) != 1 || filed[0].Measurement == nil || !filed[0].Annotated {
		t.Fatalf("measurement not persisted: %+v", filed)
	}
}

func TestPassMergesGapFeed(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	st := newTestStore(&now)
	f := newFakeFiler()
	p := NewPass(Options{Store: st, Filer: f, Repo: "o/r", MinEvidence: 1, MaxPerPass: 1, MaxPerDay: 10,
		Window: time.Hour, Backoff: time.Hour, Now: func() time.Time { return now },
		Gaps: fakeGapFeed{gaps: []Gap{{Question: "what is the release schedule", At: now.Add(-time.Minute)}}}})
	res := p.Run(context.Background())
	if len(res.Filed) != 1 {
		t.Fatalf("a fed gap should be filed, got %+v", res)
	}
}

func TestPassExcludesTransportFailures(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	st := newTestStore(&now)
	for i := 0; i < 5; i++ {
		st.RecordTurn(Signal{At: now.Add(-time.Hour), Intent: IntentQuestion, Outcome: OutcomeTransportFailure,
			Question: "how do I deploy the operator"})
	}
	f := newFakeFiler()
	p := NewPass(Options{Store: st, Filer: f, Repo: "o/r", MinEvidence: 1, MaxPerPass: 2, MaxPerDay: 10,
		Window: time.Hour, Backoff: time.Hour, Now: func() time.Time { return now }})
	res := p.Run(context.Background())
	if len(res.Filed) != 0 {
		t.Fatalf("transport failures must never be filed, got %+v", res)
	}
}

func ptr[T any](v T) *T { return &v }

func TestPassFilerErrorIsReported(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	st := newTestStore(&now)
	addSignals(st, now.Add(-time.Hour), "how do I deploy the operator", 2)
	f := newFakeFiler()
	f.err = errFile
	p := NewPass(Options{Store: st, Filer: f, Repo: "o/r", MinEvidence: 1, MaxPerPass: 2, MaxPerDay: 10,
		Window: time.Hour, Backoff: time.Hour, Now: func() time.Time { return now }})
	res := p.Run(context.Background())
	if len(res.Filed) != 0 || len(res.Errors) == 0 {
		t.Fatalf("filer error must be reported: %+v", res)
	}
}

func TestPassTitleIncludesMode(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	st := newTestStore(&now)
	for i := 0; i < 2; i++ {
		st.RecordTurn(Signal{At: now.Add(-time.Hour), Intent: IntentQuestion, Outcome: OutcomeGap,
			Question: "what is the release schedule", Mode: ModeVoice})
	}
	f := newFakeFiler()
	p := NewPass(Options{Store: st, Filer: f, Repo: "o/r", MinEvidence: 1, MaxPerPass: 1, MaxPerDay: 10,
		Window: time.Hour, Backoff: time.Hour, Now: func() time.Time { return now }})
	p.Run(context.Background())
	if len(f.reqs) != 1 || !strings.HasSuffix(f.reqs[0].Title, "(voice)") {
		t.Fatalf("title must carry the mode: %+v", f.reqs)
	}
	body := f.reqs[0].Body
	for _, want := range []string{"Failure mix", "gap: 2", "Recommended fix", "never edits"} {
		if !strings.Contains(body, want) {
			t.Errorf("evidence body missing %q: %s", want, body)
		}
	}
}

func TestPassMeasurementStateAndAnnotateErrorsAreSkipped(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	st := newTestStore(&now)
	addSignals(st, now.Add(-2*time.Hour), "how do I deploy the operator", 2)
	f := newFakeFiler()
	p := NewPass(Options{Store: st, Filer: f, Repo: "o/r", MinEvidence: 1, MaxPerPass: 1, MaxPerDay: 10,
		Window: 24 * time.Hour, Backoff: 24 * time.Hour, Now: func() time.Time { return now }})
	p.Run(context.Background())
	f.state[st.Filed()[0].Ref] = StateClosed
	f.stateErr = errFile
	if res := p.Run(context.Background()); len(res.Measurements) != 0 {
		t.Fatalf("a state read error must skip measurement: %+v", res)
	}
	f.stateErr = nil
	f.annotateErr = errFile
	if res := p.Run(context.Background()); len(res.Measurements) != 0 {
		t.Fatalf("an annotate error must skip measurement: %+v", res)
	}
	if st.Filed()[0].Measurement != nil {
		t.Fatal("an unannotated measurement must not be persisted")
	}
}

func TestMeasurementNoteWithoutNewAsks(t *testing.T) {
	m := Measurement{BeforeAsks: 3, BeforeNegatives: 2}
	if note := measurementNote(m); !strings.Contains(note, "no new asks") {
		t.Fatalf("note: %s", note)
	}
}
