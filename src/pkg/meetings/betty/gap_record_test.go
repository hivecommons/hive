package betty

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/meetings/actions"
)

// countingGapFiler is a GapFiler/GapCommenter that records what it opened.
type countingGapFiler struct {
	mu       sync.Mutex
	filed    int
	comments int
	ref      string
	err      error
	filedCh  chan struct{}
}

func (f *countingGapFiler) FileGap(context.Context, Gap) (string, error) {
	f.mu.Lock()
	f.filed++
	f.mu.Unlock()
	if f.filedCh != nil {
		select {
		case f.filedCh <- struct{}{}:
		default:
		}
	}
	return f.ref, f.err
}

func (f *countingGapFiler) CommentGap(context.Context, Gap) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.comments++
	return nil
}

func (f *countingGapFiler) counts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.filed, f.comments
}

// recordingActionSink records the mirror drafts the engine submits.
type recordingActionSink struct {
	s      actions.Settings
	mu     sync.Mutex
	drafts []actions.Draft
}

func (s *recordingActionSink) Settings() actions.Settings { return s.s }
func (s *recordingActionSink) Submit(d actions.Draft) (actions.Draft, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drafts = append(s.drafts, d)
	return actions.Draft{ID: "act_1", Type: d.Type}, nil
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(2 * time.Second)
	for {
		if cond() {
			return
		}
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func unansweredPending() *pending {
	const q = "what is the release policy?"
	return &pending{line: Line{Text: q}, trig: Trigger{Rest: q}, addressed: true}
}

// A question with no source is recorded and filed through the GitHub filer.
func TestEngineFilesUnansweredQuestion(t *testing.T) {
	store, err := NewGapStore(GapStoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	filer := &countingGapFiler{ref: "https://github.com/o/r/issues/1", filedCh: make(chan struct{}, 1)}
	e := New(testSettings(), Deps{Gaps: store, GapFiler: filer, MeetingID: "m1", Platform: "discord", HiveID: "h1"})
	e.recordGapIfUnanswered(unansweredPending(), Turn{HasContext: false})
	waitFor(t, "the gap to be filed", func() bool {
		g := store.List()
		return len(g) == 1 && g[0].Status == GapFiled
	})
	g := store.List()[0]
	if g.Reason != ReasonNoSource || g.ItemRef != "https://github.com/o/r/issues/1" {
		t.Fatalf("gap %+v", g)
	}
	if g.Platform != "discord" || g.HiveID != "h1" || g.MeetingID != "m1" || g.Kind != "chat" {
		t.Fatalf("gap context %+v", g)
	}
	if filed, _ := filer.counts(); filed != 1 {
		t.Fatalf("filed %d, want 1", filed)
	}
}

// A provider failure is one reliability window, not one gap per question: the
// second failure in the same window bumps seen and comments on the issue.
func TestEngineBucketsProviderFailure(t *testing.T) {
	store, err := NewGapStore(GapStoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fixed := time.Date(2026, 12, 3, 9, 10, 0, 0, time.UTC)
	filer := &countingGapFiler{ref: "https://github.com/o/r/issues/2"}
	e := New(testSettings(), Deps{Gaps: store, GapFiler: filer, Now: func() time.Time { return fixed }})
	e.recordGapIfUnanswered(unansweredPending(), Turn{HasContext: false, ModelErr: errors.New("429 rate limited")})
	waitFor(t, "the reliability issue", func() bool {
		g := store.List()
		return len(g) == 1 && g[0].Status == GapFiled
	})
	e.recordGapIfUnanswered(unansweredPending(), Turn{HasContext: false, ModelErr: errors.New("429 rate limited")})
	waitFor(t, "the repeat to be counted and noted", func() bool {
		g := store.List()
		_, comments := filer.counts()
		return len(g) == 1 && g[0].Seen == 2 && g[0].Reason == ReasonProviderFailure && comments == 1
	})
	if filed, _ := filer.counts(); filed != 1 {
		t.Fatalf("filed %d, want 1", filed)
	}
}

// A truncated research summary is recorded as a pipeline defect.
func TestEngineRecordsResearchTruncation(t *testing.T) {
	store, err := NewGapStore(GapStoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	filer := &countingGapFiler{ref: "https://github.com/o/r/issues/3"}
	e := New(testSettings(), Deps{Gaps: store, GapFiler: filer})
	e.recordResearchGap("what sources do you have?", ResearchResult{Summary: "The research summary came through cut off"}, true)
	waitFor(t, "the pipeline gap", func() bool {
		g := store.List()
		return len(g) == 1 && g[0].Status == GapFiled
	})
	g := store.List()[0]
	if g.Reason != ReasonResearchTruncated || g.Kind != "voice" {
		t.Fatalf("gap %+v", g)
	}
}

// A result the research agent flagged as truncated is a pipeline defect even
// when its summary reads as a complete answer (hivecommons/hive#21358).
func TestEngineRecordsFlaggedResearchTruncation(t *testing.T) {
	store, err := NewGapStore(GapStoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	filer := &countingGapFiler{ref: "https://github.com/o/r/issues/4"}
	e := New(testSettings(), Deps{Gaps: store, GapFiler: filer})
	e.recordResearchGap("what sources do you have?", ResearchResult{
		Summary: "Betty can read the meeting notes and the docs.", Truncated: true, TruncatedReason: "length_ceiling", TruncatedLimit: 500,
	}, false)
	waitFor(t, "the pipeline gap", func() bool {
		g := store.List()
		return len(g) == 1 && g[0].Status == GapFiled
	})
	if g := store.List()[0]; g.Reason != ReasonResearchTruncated || g.Kind != "chat" {
		t.Fatalf("gap %+v", g)
	}
}

func TestResearchResultGapReasonFlagFirst(t *testing.T) {
	for _, tc := range []struct {
		name string
		res  ResearchResult
		want GapReason
	}{
		{"flagged, complete text", ResearchResult{Summary: "The docs list three sources.", Truncated: true, TruncatedReason: "length_ceiling"}, ReasonResearchTruncated},
		{"flagged, no text", ResearchResult{Truncated: true, TruncatedReason: "no_summary"}, ReasonResearchTruncated},
		{"unflagged, cut off mid-sentence", ResearchResult{Summary: "The research summary came through cut off at the point where the"}, ReasonResearchTruncated},
		{"unflagged, found nothing", ResearchResult{Summary: "I couldn't find anything on that."}, ReasonNoSource},
		{"unflagged, usable", ResearchResult{Summary: "The docs list three sources."}, ""},
	} {
		if got := researchResultGapReason(tc.res); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

// When no issue can be opened, the meeting action queue is the mirror.
func TestEngineGapMirrorFallsBackToActions(t *testing.T) {
	store, err := NewGapStore(GapStoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	filer := &countingGapFiler{err: errors.New("no github")}
	sink := &recordingActionSink{s: actions.Settings{Enabled: true, Types: []actions.Type{actions.TypeIssue}, DefaultRepo: "o/r"}}
	e := New(testSettings(), Deps{Gaps: store, GapFiler: filer})
	e.SetActions(sink)
	e.recordGapIfUnanswered(unansweredPending(), Turn{HasContext: false})
	waitFor(t, "the mirror draft", func() bool {
		g := store.List()
		return len(g) == 1 && g[0].Status == GapFiled
	})
	sink.mu.Lock()
	drafts := append([]actions.Draft(nil), sink.drafts...)
	sink.mu.Unlock()
	if len(drafts) != 1 || drafts[0].Type != actions.TypeIssue {
		t.Fatalf("mirror drafts %+v", drafts)
	}
	if g := store.List()[0]; g.ItemRef != "act_1" {
		t.Fatalf("mirror gap %+v", g)
	}
}

// A borderline observation is recorded but never filed.
func TestEngineBorderlineNotFiled(t *testing.T) {
	store, err := NewGapStore(GapStoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	filer := &countingGapFiler{ref: "https://github.com/o/r/issues/4"}
	e := New(testSettings(), Deps{Gaps: store, GapFiler: filer})
	e.recordGapIfUnanswered(unansweredPending(), Turn{HasContext: true, Answered: true, UsedSources: []string{"1"}, Hedged: true})
	waitFor(t, "the observation", func() bool { return len(store.List()) == 1 })
	g := store.List()[0]
	if g.Status != GapObserved || g.Reason != ReasonHedgeMisuse {
		t.Fatalf("gap %+v", g)
	}
	if filed, _ := filer.counts(); filed != 0 {
		t.Fatalf("borderline filed %d times", filed)
	}
}

// Meeting mtg-4ce67ce96257 (2026-12-04): "Hey James, how are you? I'm just-"
// was andy talking to James. A line nobody addressed to her is overheard
// conversation, not a question asked of her, so it is never a gap (#21407).
func TestEngineDoesNotFileUnaddressedLine(t *testing.T) {
	store, err := NewGapStore(GapStoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	filer := &countingGapFiler{ref: "https://github.com/o/r/issues/5"}
	e := New(testSettings(), Deps{Gaps: store, GapFiler: filer})
	p := &pending{
		line:      Line{Text: "Hey James, how are you? I'm just-", Spoken: true},
		addressed: false,
	}
	if e.gapWorthy(p) {
		t.Fatal("an overheard line is not gap-worthy")
	}
	real := &pending{line: Line{Text: "what is the release policy?"}}
	if e.gapWorthy(real) {
		t.Fatal("a question nobody asked her is not gap-worthy")
	}
	// The gate runs before the record goroutine starts, so nothing can have
	// been recorded or filed.
	e.recordGapIfUnanswered(p, Turn{HasContext: true, Answered: true})
	e.recordGapIfUnanswered(real, Turn{HasContext: true, Answered: true})
	if got := store.List(); len(got) != 0 {
		t.Fatalf("overheard lines recorded %+v", got)
	}
	if filed, _ := filer.counts(); filed != 0 {
		t.Fatalf("overheard lines filed %d times", filed)
	}
}

// The same line, misheard as addressed, is small talk (a greeting and a
// how-are-you) and still must not become a filed gap.
func TestEngineDoesNotFileAddressedSmallTalk(t *testing.T) {
	store, err := NewGapStore(GapStoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	filer := &countingGapFiler{ref: "https://github.com/o/r/issues/6"}
	e := New(testSettings(), Deps{Gaps: store, GapFiler: filer})
	p := &pending{
		line:      Line{Text: "Hey James, how are you? I'm just-", Spoken: true},
		trig:      Trigger{Rest: "hey james how are you i'm just"},
		addressed: true,
	}
	if e.gapWorthy(p) {
		t.Fatal("addressed small talk is not gap-worthy")
	}
	// The gate runs before the record goroutine starts, so nothing can have
	// been recorded or filed.
	e.recordGapIfUnanswered(p, Turn{HasContext: true, Answered: true})
	if got := store.List(); len(got) != 0 {
		t.Fatalf("small talk recorded %+v", got)
	}
	if filed, _ := filer.counts(); filed != 0 {
		t.Fatalf("small talk filed %d times", filed)
	}
}

// An addressed knowledge question with no supporting source is still a gap:
// the small-talk and unaddressed exclusions must not silence the loop.
func TestEngineStillFilesAddressedKnowledgeQuestion(t *testing.T) {
	store, err := NewGapStore(GapStoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	filer := &countingGapFiler{ref: "https://github.com/o/r/issues/7"}
	e := New(testSettings(), Deps{Gaps: store, GapFiler: filer})
	p := &pending{
		line:      Line{Text: "Betty, tell me about the Plaud integration with hive."},
		trig:      Trigger{Rest: "tell me about the plaud integration with hive"},
		addressed: true,
	}
	e.recordGapIfUnanswered(p, Turn{HasContext: true, Answered: true})
	waitFor(t, "the knowledge gap", func() bool {
		g := store.List()
		return len(g) == 1 && g[0].Status == GapFiled
	})
	if g := store.List()[0]; g.Reason != ReasonUnsourced {
		t.Fatalf("gap %+v", g)
	}
}

// Talk between people that reaches her without her name is not a gap, while
// a real question or request still is (#21617, #21618).
func TestGapWorthySkipsTalkBetweenPeople(t *testing.T) {
	e := New(testSettings(), Deps{})
	cases := []struct {
		text   string
		byName bool
		want   bool
	}{
		{text: "are hey are you seeing this", want: false},
		{text: "Are, hey, are you seeing this?", want: false},
		{text: "us east started about four minutes ago", want: false},
		{text: "what is the release policy", want: true},
		{text: "so i was wondering about the release policy", want: true},
		{text: "the release policy for hotfixes?", want: true},
		{text: "can you see this error in the release job", want: true},
		{text: "walk me through the hotfix release policy", byName: true, want: true},
	}
	for _, tc := range cases {
		p := &pending{
			line:      Line{Text: tc.text, Spoken: true},
			trig:      Trigger{Rest: strings.Join(words(tc.text), " "), ByName: tc.byName},
			addressed: true,
		}
		if got := e.gapWorthy(p); got != tc.want {
			t.Errorf("gapWorthy(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}
