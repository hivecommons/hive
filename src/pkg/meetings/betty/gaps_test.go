package betty

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestClassifyUnansweredSignals covers each detection signal: no source, an
// unsourced model answer, the generic unsure fallback, and the outage cases
// that must NOT become a knowledge gap.
func TestClassifyUnansweredSignals(t *testing.T) {
	miss := []SourceOutcome{{Source: "knowledge", Outcome: OutcomeMiss}, {Source: "docs", Outcome: OutcomeSkipped}}
	down := []SourceOutcome{{Source: "docs", Outcome: OutcomeUnavailable}}
	mixed := []SourceOutcome{{Source: "docs", Outcome: OutcomeUnavailable}, {Source: "knowledge", Outcome: OutcomeMiss}}

	tests := []struct {
		name   string
		turn   Turn
		want   GapReason
		gap    bool
		record bool
	}{
		{"no source", Turn{HasContext: false, Outcomes: miss}, ReasonNoSource, true, true},
		{"no retrievers at all", Turn{HasContext: false}, ReasonNoSource, true, true},
		{"unsourced answer", Turn{HasContext: true, Answered: true}, ReasonUnsourced, true, true},
		{"answered from a cited source", Turn{HasContext: true, Answered: true, UsedSources: []string{"1"}}, "", false, false},
		{"answered from the hive state", Turn{HasContext: true, Answered: true, LocalAnswer: true}, "", false, false},
		{"generic unsure", Turn{HasContext: false, FellBackUnsure: true}, ReasonUnsure, true, true},
		{"clarifying question", Turn{HasContext: false, Clarify: true}, "", false, false},
		{"deep dive dispatched", Turn{HasContext: false, Researching: true}, "", false, false},
		{"every source down", Turn{HasContext: false, Outcomes: down}, ReasonOutage, false, false},
		{"model outage", Turn{HasContext: true, ModelErr: errors.New("500")}, ReasonProviderFailure, false, true},
		{"model outage with no context", Turn{HasContext: false, ModelErr: errors.New("timeout")}, ReasonProviderFailure, false, true},
		{"a miss beside an outage is still an outage", Turn{HasContext: false, Outcomes: mixed}, ReasonOutage, false, false},
		{"research truncated", Turn{ResearchTruncated: true}, ReasonResearchTruncated, true, true},
		{"wrong-place direct answer", Turn{HasContext: true, Answered: true, UsedSources: []string{"1"}, DirectSourceDefect: true}, ReasonDirectSourceDefect, false, true},
		{"hedged but sourced answer", Turn{HasContext: true, Answered: true, UsedSources: []string{"1"}, Hedged: true}, ReasonHedgeMisuse, false, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyUnanswered(tc.turn)
			if got.Reason != tc.want {
				t.Fatalf("reason = %q, want %q", got.Reason, tc.want)
			}
			if got.IsGap() != tc.gap {
				t.Fatalf("IsGap = %v, want %v (reason %q)", got.IsGap(), tc.gap, got.Reason)
			}
			if got.Record() != tc.record {
				t.Fatalf("Record = %v, want %v (reason %q)", got.Record(), tc.record, got.Reason)
			}
		})
	}
}

func TestAnyUnavailable(t *testing.T) {
	if anyUnavailable(nil) {
		t.Fatal("no outcomes is not an outage")
	}
	if !anyUnavailable([]SourceOutcome{{Outcome: OutcomeUnavailable}, {Outcome: OutcomeSkipped}}) {
		t.Fatal("an unavailable applicable source is an outage")
	}
	if !anyUnavailable([]SourceOutcome{{Outcome: OutcomeUnavailable}, {Outcome: OutcomeMiss}}) {
		t.Fatal("a failing source beside a miss is still an outage")
	}
	if anyUnavailable([]SourceOutcome{{Outcome: OutcomeMiss}, {Outcome: OutcomeSkipped}}) {
		t.Fatal("misses and skips are not an outage")
	}
}

func TestNormalizeRequestReused(t *testing.T) {
	if got := normalizeRequest("  How many OPEN issues?!  "); got != "how many open issues" {
		t.Fatalf("normalizeRequest = %q", got)
	}
	// The same question phrased with different whitespace/punctuation is one
	// key.
	if normalizeRequest("How many open issues?") != normalizeRequest("how many   open issues") {
		t.Fatal("normalization does not collapse to one key")
	}
}

func TestGapStoreDedupe(t *testing.T) {
	var now time.Time = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	s, err := NewGapStore(GapStoreOptions{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	first, needs, err := s.Record(GapRecord{Question: "How do I configure the governor?", Reason: ReasonNoSource, File: true})
	if err != nil || !needs || first.Seen != 1 {
		t.Fatalf("first record: %+v needs=%v err=%v", first, needs, err)
	}
	if err := s.MarkFiled(first.ID, "https://github.com/o/r/issues/1"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	second, needs, err := s.Record(GapRecord{Question: "how do i configure the governor", Reason: ReasonNoSource, File: true})
	if err != nil {
		t.Fatal(err)
	}
	if needs {
		t.Fatal("a filed gap is not filed twice")
	}
	if second.ID != first.ID || second.Seen != 2 {
		t.Fatalf("dedupe failed: first %+v second %+v", first, second)
	}
	// A near-identical paraphrase is the same gap too.
	third, _, err := s.Record(GapRecord{Question: "how to configure governor", Reason: ReasonNoSource, File: true})
	if err != nil {
		t.Fatal(err)
	}
	if third.ID != first.ID || third.Seen != 3 {
		t.Fatalf("near-duplicate not deduped: %+v", third)
	}
	if n := len(s.List()); n != 1 {
		t.Fatalf("%d rows, want 1", n)
	}
}

func TestGapStoreFilingIdempotency(t *testing.T) {
	s, err := NewGapStore(GapStoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	g, needs, err := s.Record(GapRecord{Question: "what is the rollout plan", File: true})
	if err != nil || !needs {
		t.Fatalf("record needs=%v err=%v", needs, err)
	}
	if err := s.MarkFiled(g.ID, "act_1"); err != nil {
		t.Fatal(err)
	}
	again, needs, err := s.Record(GapRecord{Question: "what is the rollout plan", File: true})
	if err != nil {
		t.Fatal(err)
	}
	if needs {
		t.Fatal("a filed gap must not be filed again")
	}
	if again.Status != GapFiled || again.ItemRef != "act_1" {
		t.Fatalf("filed gap changed: %+v", again)
	}
}

func TestGapStoreResolutionReopens(t *testing.T) {
	s, err := NewGapStore(GapStoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	g, _, err := s.Record(GapRecord{Question: "who owns the release train", File: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MarkFiled(g.ID, "act_9"); err != nil {
		t.Fatal(err)
	}
	if err := s.ResolveByItem("act_9"); err != nil {
		t.Fatal(err)
	}
	got := s.List()
	if len(got) != 1 || got[0].Status != GapResolved {
		t.Fatalf("not resolved: %+v", got)
	}
	// Asked again after resolution: the gap reopens and needs filing.
	reopened, needs, err := s.Record(GapRecord{Question: "who owns the release train", File: true})
	if err != nil {
		t.Fatal(err)
	}
	if !needs || reopened.Status != GapOpen || reopened.Seen != 2 {
		t.Fatalf("resolved gap not reopened: %+v needs=%v", reopened, needs)
	}
}

func TestGapStorePrune(t *testing.T) {
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	s, err := NewGapStore(GapStoreOptions{MaxRows: 2, Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"alpha beta gamma", "delta epsilon zeta", "eta theta iota", "kappa lambda mu",
	} {
		now = now.Add(time.Second)
		if _, _, err := s.Record(GapRecord{Question: q, File: true}); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(s.List()); n != 2 {
		t.Fatalf("%d rows after prune, want 2", n)
	}
}

func TestGapStoreStaleThenPruned(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s, err := NewGapStore(GapStoreOptions{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	g, _, err := s.Record(GapRecord{Question: "old unanswered question", File: true})
	if err != nil {
		t.Fatal(err)
	}
	if g.Status != GapOpen {
		t.Fatalf("new gap status %q", g.Status)
	}
	// Past the stale window, another record prunes and marks it stale.
	now = now.Add(DefaultGapStaleAfter + time.Hour)
	if _, _, err := s.Record(GapRecord{Question: "a newer question", File: true}); err != nil {
		t.Fatal(err)
	}
	for _, got := range s.List() {
		if got.ID == g.ID && got.Status != GapStale {
			t.Fatalf("old gap status %q, want stale", got.Status)
		}
	}
}

// TestGatherWithOutcomes checks a source that reports an outage is recorded
// as unavailable, not as a miss.
func TestGatherWithOutcomes(t *testing.T) {
	rs := []Retriever{
		fakeOutcomeRetriever{name: "docs", outcome: OutcomeUnavailable},
		fakeOutcomeRetriever{name: "knowledge", outcome: OutcomeMiss},
		plainRetriever{name: "beads"},
	}
	_, outcomes := GatherWithOutcomes(context.Background(), rs, "q", []string{"q"}, time.Second)
	bySource := map[string]Outcome{}
	for _, o := range outcomes {
		bySource[o.Source] = o.Outcome
	}
	if bySource["docs"] != OutcomeUnavailable || bySource["knowledge"] != OutcomeMiss || bySource["beads"] != OutcomeMiss {
		t.Fatalf("outcomes = %+v", bySource)
	}
}

type fakeOutcomeRetriever struct {
	name    string
	outcome Outcome
}

func (f fakeOutcomeRetriever) Name() string { return f.name }
func (f fakeOutcomeRetriever) Retrieve(context.Context, string, []string, int) []Snippet {
	return nil
}
func (f fakeOutcomeRetriever) RetrieveOutcome(context.Context, string, []string, int) ([]Snippet, Outcome) {
	return nil, f.outcome
}

type plainRetriever struct{ name string }

func (p plainRetriever) Name() string { return p.name }
func (p plainRetriever) Retrieve(context.Context, string, []string, int) []Snippet {
	return nil
}

// gapFixture is one real meeting artifact from hive's hive, reduced to the
// signals the classifier reads. The files live in testdata/gaps.
type gapFixture struct {
	Name              string          `json:"name"`
	MeetingID         string          `json:"meeting_id"`
	Platform          string          `json:"platform"`
	Question          string          `json:"question"`
	Answer            string          `json:"answer"`
	Kind              string          `json:"kind"`
	Answered          bool            `json:"answered"`
	HasContext        bool            `json:"has_context"`
	ModelFailed       bool            `json:"model_failed"`
	Outcomes          []SourceOutcome `json:"outcomes"`
	UsedSources       []string        `json:"used_sources"`
	LocalAnswer       bool            `json:"local_answer"`
	FellBackUnsure    bool            `json:"fell_back_unsure"`
	Hedged            bool            `json:"hedged"`
	WrongLocation     bool            `json:"wrong_location"`
	ResearchTruncated bool            `json:"research_truncated"`
	ResearchSummary   string          `json:"research_summary"`
	ExpectedReason    GapReason       `json:"expected_reason"`
	ExpectedRecord    bool            `json:"expected_record"`
	ExpectedFile      bool            `json:"expected_file"`
}

// TestGapFixtures validates the classifier against real meeting artifacts:
// two true gaps, a research truncation, two provider failures, a
// wrong-place weather answer and a hedged-but-correct answer.
func TestGapFixtures(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "gaps", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no gap fixtures: %v", err)
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		var fx gapFixture
		if err := json.Unmarshal(data, &fx); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		t.Run(filepath.Base(file), func(t *testing.T) {
			if fx.Answer == "" {
				t.Fatalf("%s: fixture has no answer text", fx.Name)
			}
			t.Logf("%s: %s (%s, %s, %s)", fx.Name, fx.Question, fx.Platform, fx.Kind, fx.MeetingID)
			var modelErr error
			if fx.ModelFailed {
				modelErr = errors.New("provider failed")
			}
			got := ClassifyUnanswered(Turn{
				HasContext: fx.HasContext, Outcomes: fx.Outcomes, ModelErr: modelErr,
				Answered: fx.Answered, UsedSources: fx.UsedSources, LocalAnswer: fx.LocalAnswer,
				FellBackUnsure: fx.FellBackUnsure, Hedged: fx.Hedged,
				DirectSourceDefect: fx.WrongLocation, ResearchTruncated: fx.ResearchTruncated,
			})
			if got.Reason != fx.ExpectedReason {
				t.Fatalf("reason = %q, want %q (%s)", got.Reason, fx.ExpectedReason, fx.Name)
			}
			if got.Record() != fx.ExpectedRecord {
				t.Fatalf("Record = %v, want %v (%s)", got.Record(), fx.ExpectedRecord, fx.Name)
			}
			if got.IsGap() != fx.ExpectedFile {
				t.Fatalf("IsGap = %v, want %v (%s)", got.IsGap(), fx.ExpectedFile, fx.Name)
			}
			if fx.ResearchSummary != "" {
				if r := researchGapReason(fx.ResearchSummary); r != fx.ExpectedReason {
					t.Fatalf("researchGapReason = %q, want %q (%s)", r, fx.ExpectedReason, fx.Name)
				}
			}
		})
	}
}

// TestGapIssueBodySanitized asserts a meeting line carrying PII lands on a
// public issue scrubbed: no email, phone, URL, path, mention, token or
// meeting id, and the verbatim question is dropped for its topic.
func TestGapIssueBodySanitized(t *testing.T) {
	g := Gap{
		Question:  "email bob@example.com or call +1 555 123 4567, see https://x.test/a?token=abc and /Users/andy/secret @alice ghp_abcdefghijklmnop",
		Topic:     "billing",
		Reason:    ReasonNoSource,
		Platform:  "discord",
		Kind:      "chat",
		HiveID:    "hive-1",
		MeetingID: "mtg-secret",
		Sources:   []SourceOutcome{{Source: "knowledge", Outcome: OutcomeMiss}},
	}
	body := GapIssueBody(g)
	for _, bad := range []string{
		"bob@example.com", "555 123 4567", "https://x.test", "/Users/andy", "@alice", "ghp_", "mtg-secret",
	} {
		if strings.Contains(body, bad) {
			t.Errorf("issue body leaks %q:\n%s", bad, body)
		}
	}
	if !strings.Contains(body, "a question about billing") {
		t.Errorf("sanitized question is not generic: %s", body)
	}
	// Safe context survives.
	for _, want := range []string{"Platform: discord", "Hive: hive-1", "Reason: no_source", "knowledge: miss"} {
		if !strings.Contains(body, want) {
			t.Errorf("issue body lacks %q:\n%s", want, body)
		}
	}
}

func TestGapIssueTitleStable(t *testing.T) {
	g := Gap{Question: "How do I configure the governor?", Topic: "governor configure", Reason: ReasonNoSource}
	first := GapIssueTitle(g)
	g.Seen = 5
	if again := GapIssueTitle(g); again != first {
		t.Fatalf("title changed with seen count: %q vs %q", again, first)
	}
	if !strings.HasPrefix(first, "betty-gap: ") {
		t.Fatalf("knowledge title = %q", first)
	}
	if k := GapIssueKind(Gap{Reason: ReasonResearchTruncated}); k != "pipeline" {
		t.Fatalf("pipeline kind = %q", k)
	}
	if k := GapIssueKind(Gap{Reason: ReasonProviderFailure}); k != "reliability" {
		t.Fatalf("reliability kind = %q", k)
	}
}

func TestWeatherLocationMismatch(t *testing.T) {
	indiana := []Snippet{{Source: SourceOpenMeteo, Title: "Weather in Carmel, Indiana, United States"}}
	newYork := []Snippet{{Source: SourceOpenMeteo, Title: "Weather in Carmel, New York, United States"}}
	if !weatherLocationMismatch("what is the weather in Carmel ny", indiana) {
		t.Fatal("carmel ny resolved to Indiana was not flagged")
	}
	if weatherLocationMismatch("what is the weather in Carmel ny", newYork) {
		t.Fatal("carmel ny resolved to New York was flagged")
	}
	if weatherLocationMismatch("what is the weather", indiana) {
		t.Fatal("a question with no place was flagged")
	}
}

func TestHasUnsurePhrase(t *testing.T) {
	for _, s := range []string{"I'm not sure, but the docs say X.", "Sorry, I don't know."} {
		if !hasUnsurePhrase(s) {
			t.Errorf("%q was not detected", s)
		}
	}
	if hasUnsurePhrase("The release train runs weekly.") {
		t.Fatal("a plain answer was called unsure")
	}
}

// TestGapStorePersistsAndReloads covers the file-backed store: write, mark
// filed, reload, and the snapshot view.
func TestGapStorePersistsAndReloads(t *testing.T) {
	dir := t.TempDir()
	s, err := NewGapStore(GapStoreOptions{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	g, needs, err := s.Record(GapRecord{Question: "how do we deploy the hub", Reason: ReasonNoSource, File: true})
	if err != nil || !needs {
		t.Fatalf("record needs=%v err=%v", needs, err)
	}
	if err := s.MarkFiled(g.ID, "https://github.com/o/r/issues/7"); err != nil {
		t.Fatal(err)
	}
	s2, err := NewGapStore(GapStoreOptions{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	got := s2.List()
	if len(got) != 1 || got[0].ID != g.ID || got[0].Status != GapFiled || got[0].ItemRef != "https://github.com/o/r/issues/7" {
		t.Fatalf("reloaded %+v", got)
	}
	if sum := s2.Snapshot(1); sum.Total != 1 || sum.Filed != 1 || len(sum.Gaps) != 1 {
		t.Fatalf("snapshot %+v", sum)
	}
	if note := GapSeenNote(Gap{Seen: 2, LastSeen: time.Now()}); note == "" {
		t.Fatal("empty seen note")
	}
}
