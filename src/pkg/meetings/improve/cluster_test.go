package improve

import (
	"testing"
	"time"
)

func sig(at time.Time, q, intent, outcome string) Signal {
	return Signal{At: at, Intent: intent, Outcome: outcome, Question: NormalizeQuestion(q)}
}

func TestClusterExcludesTransportFailuresAndFallbacks(t *testing.T) {
	now := time.Now()
	signals := []Signal{
		sig(now, "how do I deploy the operator", IntentQuestion, OutcomeTransportFailure),
		sig(now, "how do I deploy the operator", IntentQuestion, OutcomeAnswered),
		{At: now, Intent: IntentQuestion, Outcome: OutcomeAnswered, Question: "how do I deploy the operator", Source: SourceFallback},
	}
	got := Cluster(signals, 1, DefaultSlowMS)
	if len(got) != 0 {
		t.Fatalf("transport failures and fallbacks must not cluster, got %+v", got)
	}
}

func TestClusterRanksRepeatsAboveUnsourced(t *testing.T) {
	now := time.Now()
	signals := []Signal{
		{At: now, Intent: IntentQuestion, Outcome: OutcomeAnswered, Question: "how do I deploy the operator", Repeated: true},
		{At: now, Intent: IntentQuestion, Outcome: OutcomeAnswered, Question: "how do I deploy the operator", Repeated: true},
		{At: now, Intent: IntentQuestion, Outcome: OutcomeAnswered, Question: "what is the release schedule", Unsourced: true},
	}
	got := Cluster(signals, 1, DefaultSlowMS)
	if len(got) != 2 {
		t.Fatalf("want two clusters, got %+v", got)
	}
	if got[0].Counts[KindRepeated] != 2 {
		t.Fatalf("repeat cluster should rank first: %+v", got)
	}
	if got[0].Recommendation == FixLatency {
		t.Fatal("repeats are not a latency problem")
	}
}

func TestClusterSlowLatencyRecommendsLatencyWork(t *testing.T) {
	now := time.Now()
	signals := []Signal{
		{At: now, Intent: IntentQuestion, Outcome: OutcomeAnswered, Question: "summarise the roadmap", AnswerMS: 20000},
		{At: now, Intent: IntentQuestion, Outcome: OutcomeAnswered, Question: "summarise the roadmap", AnswerMS: 21000},
	}
	got := Cluster(signals, 1, DefaultSlowMS)
	if len(got) != 1 || got[0].Recommendation != FixLatency {
		t.Fatalf("want latency recommendation, got %+v", got)
	}
}

func TestClusterDirectSourceRecommendation(t *testing.T) {
	now := time.Now()
	for _, q := range []string{"what is the weather in Berlin", "what is the latest release of kubernetes"} {
		signals := []Signal{
			sig(now, q, IntentQuestion, OutcomeGap),
			sig(now, q, IntentQuestion, OutcomeGap),
		}
		got := Cluster(signals, 1, DefaultSlowMS)
		if len(got) != 1 || got[0].Recommendation != FixAddDirectSource {
			t.Fatalf("%q: want a direct-source recommendation, got %+v", q, got)
		}
	}
}

func TestClusterMinEvidence(t *testing.T) {
	now := time.Now()
	signals := []Signal{
		{At: now, Intent: IntentQuestion, Outcome: OutcomeAnswered, Question: "one off question here", Repeated: true},
	}
	if got := Cluster(signals, 2, DefaultSlowMS); len(got) != 0 {
		t.Fatalf("one signal is below min evidence, got %+v", got)
	}
	if got := Cluster(signals, 1, DefaultSlowMS); len(got) != 1 {
		t.Fatalf("min evidence 1 should cluster, got %+v", got)
	}
}

func TestClusterKeepsChatAndVoiceApart(t *testing.T) {
	now := time.Now()
	signals := []Signal{
		{At: now, Intent: IntentQuestion, Outcome: OutcomeAnswered, Question: "summarise the roadmap", Mode: ModeChat, AnswerMS: 9000},
		{At: now, Intent: IntentQuestion, Outcome: OutcomeAnswered, Question: "summarise the roadmap", Mode: ModeChat, AnswerMS: 9500},
		{At: now, Intent: IntentQuestion, Outcome: OutcomeAnswered, Question: "summarise the roadmap", Mode: ModeVoice, AnswerMS: 9000},
		{At: now, Intent: IntentQuestion, Outcome: OutcomeAnswered, Question: "summarise the roadmap", Mode: ModeVoice, AnswerMS: 9500},
	}
	got := Cluster(signals, 1, DefaultSlowMS)
	if len(got) != 2 {
		t.Fatalf("chat and voice must be separate clusters, got %+v", got)
	}
	if got[0].Mode == got[1].Mode {
		t.Fatalf("clusters share a mode: %+v", got)
	}
}

func TestClusterResearchTruncationIsItsOwnFixClass(t *testing.T) {
	now := time.Now()
	signals := []Signal{
		{At: now, Intent: IntentQuestion, Outcome: OutcomeResearchTruncated, Question: "what sources do you have access to",
			Mode: ModeChat, ResearchTruncated: true, FollowUpLatencyMS: 24000},
		{At: now, Intent: IntentQuestion, Outcome: OutcomeResearchTruncated, Question: "what sources do you have access to",
			Mode: ModeChat, ResearchTruncated: true, FollowUpLatencyMS: 26000},
	}
	got := Cluster(signals, 1, DefaultSlowMS)
	if len(got) != 1 || got[0].Recommendation != FixResearchPipeline {
		t.Fatalf("want a research-pipeline candidate, got %+v", got)
	}
	if got[0].Counts[KindGap] != 0 {
		t.Fatalf("research truncation must not count as a knowledge gap: %+v", got[0].Counts)
	}
}

func TestRecommendBranches(t *testing.T) {
	cases := []struct {
		name    string
		c       Candidate
		sources map[string]int
		want    string
	}{
		{"research pipeline", Candidate{Counts: map[string]int{KindResearchTruncated: 1}, Total: 1}, nil, FixResearchPipeline},
		{"direct ambiguous", Candidate{Counts: map[string]int{KindDirectAmbiguous: 1}, Total: 1}, nil, FixAddDirectSource},
		{"weathered gap", Candidate{Question: "what is the weather in berlin", Counts: map[string]int{KindGap: 1}, Total: 1}, nil, FixAddDirectSource},
		{"slow dominates", Candidate{Counts: map[string]int{KindSlow: 2}, Total: 2}, nil, FixLatency},
		{"hedge only", Candidate{Counts: map[string]int{KindHedge: 1}, Total: 1}, map[string]int{SourceRetriever: 1}, FixPromptAck},
		{"repeats on model", Candidate{Counts: map[string]int{KindRepeated: 2}, Total: 2}, map[string]int{SourceModel: 2}, FixPromptAck},
		{"channel mismatch", Candidate{Counts: map[string]int{KindChannelMismatch: 1}, Total: 1}, nil, FixPromptAck},
		{"knowledge default", Candidate{Counts: map[string]int{KindGap: 1}, Total: 1}, map[string]int{SourceRetriever: 1}, FixAddKnowledge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Recommend(tc.c, tc.sources); got != tc.want {
				t.Fatalf("Recommend = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestClusterSamplesRepresentativeAndLabel(t *testing.T) {
	now := time.Now()
	signals := []Signal{
		{At: now, Intent: IntentQuestion, Outcome: OutcomeGap, Question: "how do I deploy the operator"},
		{At: now.Add(time.Minute), Intent: IntentQuestion, Outcome: OutcomeGap, Question: "how do I deploy an operator"},
		{At: now.Add(2 * time.Minute), Intent: IntentQuestion, Outcome: OutcomeGap, Question: "how do I deploy the operator"},
	}
	got := Cluster(signals, 1, DefaultSlowMS)
	if len(got) != 1 {
		t.Fatalf("clusters: %+v", got)
	}
	// Candidate.Question is the normalized (lowercased) question, the form
	// the gap store and the issue body use. Samples are ordered by count
	// desc, then lexically, so this is deterministic.
	wantQ := NormalizeQuestion("how do I deploy the operator")
	wantOther := NormalizeQuestion("how do I deploy an operator")
	if got[0].Question != wantQ {
		t.Fatalf("representative question = %q, want %q", got[0].Question, wantQ)
	}
	if len(got[0].Samples) != 2 || got[0].Samples[0] != wantQ || got[0].Samples[1] != wantOther {
		t.Fatalf("samples = %v, want [%q %q]", got[0].Samples, wantQ, wantOther)
	}
	if label := ThemeLabel("  A very long question that should be clipped after sixty characters for an issue title  "); len([]rune(label)) > 61 {
		t.Fatalf("label not clipped: %q", label)
	}
	if ThemeLabel("") == "" {
		t.Fatal("empty label should be named")
	}
	if FixText("unknown") == "" {
		t.Fatal("FixText must fall back")
	}
}
