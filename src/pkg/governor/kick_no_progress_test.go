package governor

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

func noProgressKey(prompt, head string) KickKey {
	return KickKey{PromptHash: prompt, HeadSHA: head}
}

// deliverKeyedKick records a kick with key and then its turn-end outcome,
// which is the sequence the ledger observes.
func deliverKeyedKick(g *Governor, agent, repo string, key KickKey, kind string, at time.Time) {
	g.RecordKickWithKey(agent, repo, key, []string{repo + "#7"}, at)
	g.RecordKickOutcome(agent, kind, "nothing visible", at, at.Add(time.Second))
}

func TestKickNoProgressEscalatesOnceAfterThreeIdenticalNoOps(t *testing.T) {
	cfg, agents := standardConfig("scanner")
	g := New(cfg, agents, testLogger())
	var got []NoProgressEscalation
	g.SetKickNoProgressObserver(func(e NoProgressEscalation) { got = append(got, e) })

	at := time.Unix(1700000000, 0)
	key := noProgressKey("prompt-1", "head-1")
	for i := 0; i < 5; i++ {
		deliverKeyedKick(g, "scanner", "org/repo", key, KickOutcomeNoOp, at.Add(time.Duration(i)*time.Minute))
	}

	if len(got) != 1 {
		t.Fatalf("observer fired %d times, want exactly 1", len(got))
	}
	if got[0].Agent != "scanner" || got[0].Count != 3 || got[0].Outcome != KickOutcomeNoOp {
		t.Fatalf("escalation = %+v, want scanner/no-op count 3", got[0])
	}
	if len(got[0].Refs) != 1 || got[0].Refs[0] != "org/repo#7" {
		t.Fatalf("refs = %v, want the kick's item ref", got[0].Refs)
	}
	state, ok := g.NoProgressState("scanner")
	if !ok || state.Count != 3 {
		t.Fatalf("NoProgressState = %+v, %v; want a parked key", state, ok)
	}
}

func TestKickNoProgressHeadChangeNeverEscalates(t *testing.T) {
	cfg, agents := standardConfig("scanner")
	g := New(cfg, agents, testLogger())
	var got []NoProgressEscalation
	g.SetKickNoProgressObserver(func(e NoProgressEscalation) { got = append(got, e) })

	at := time.Unix(1700000000, 0)
	for i := 0; i < 6; i++ {
		key := noProgressKey("prompt-1", "head-"+string(rune('a'+i)))
		deliverKeyedKick(g, "scanner", "org/repo", key, KickOutcomeNoOp, at.Add(time.Duration(i)*time.Minute))
	}
	if len(got) != 0 {
		t.Fatalf("observer fired %d times across changing heads, want 0", len(got))
	}
	if _, ok := g.NoProgressState("scanner"); ok {
		t.Fatal("an agent with a changing head was parked")
	}
}

func TestKickNoProgressPromptChangeNeverEscalates(t *testing.T) {
	cfg, agents := standardConfig("scanner")
	g := New(cfg, agents, testLogger())
	var got []NoProgressEscalation
	g.SetKickNoProgressObserver(func(e NoProgressEscalation) { got = append(got, e) })

	at := time.Unix(1700000000, 0)
	for i := 0; i < 6; i++ {
		key := noProgressKey("prompt-"+string(rune('a'+i)), "head-1")
		deliverKeyedKick(g, "scanner", "org/repo", key, KickOutcomeNoOp, at.Add(time.Duration(i)*time.Minute))
	}
	if len(got) != 0 {
		t.Fatalf("observer fired %d times across changing prompts, want 0", len(got))
	}
}

func TestKickNoProgressProgressingOutcomeResetsTheRun(t *testing.T) {
	cfg, agents := standardConfig("scanner")
	g := New(cfg, agents, testLogger())
	var got []NoProgressEscalation
	g.SetKickNoProgressObserver(func(e NoProgressEscalation) { got = append(got, e) })

	at := time.Unix(1700000000, 0)
	key := noProgressKey("prompt-1", "head-1")
	// Two no-ops, then a turn that opened a PR, then two more no-ops: the run
	// never reaches three.
	deliverKeyedKick(g, "scanner", "org/repo", key, KickOutcomeNoOp, at)
	deliverKeyedKick(g, "scanner", "org/repo", key, KickOutcomeNoOp, at.Add(time.Minute))
	deliverKeyedKick(g, "scanner", "org/repo", key, "opened_pr", at.Add(2*time.Minute))
	deliverKeyedKick(g, "scanner", "org/repo", key, KickOutcomeNoOp, at.Add(3*time.Minute))
	deliverKeyedKick(g, "scanner", "org/repo", key, KickOutcomeNoOp, at.Add(4*time.Minute))
	if len(got) != 0 {
		t.Fatalf("observer fired %d times; a progressing outcome must reset the run", len(got))
	}
	// A third consecutive no-op after the reset escalates.
	deliverKeyedKick(g, "scanner", "org/repo", key, KickOutcomeNoOp, at.Add(5*time.Minute))
	if len(got) != 1 {
		t.Fatalf("observer fired %d times after a fresh run of three, want 1", len(got))
	}
}

func TestKickNoProgressQuestionCountsAsNoProgress(t *testing.T) {
	cfg, agents := standardConfig("scanner")
	g := New(cfg, agents, testLogger())
	var got []NoProgressEscalation
	g.SetKickNoProgressObserver(func(e NoProgressEscalation) { got = append(got, e) })

	at := time.Unix(1700000000, 0)
	key := noProgressKey("prompt-1", "head-1")
	for i := 0; i < 3; i++ {
		deliverKeyedKick(g, "scanner", "org/repo", key, KickOutcomeQuestion, at.Add(time.Duration(i)*time.Minute))
	}
	if len(got) != 1 {
		t.Fatalf("observer fired %d times for repeated questions, want 1", len(got))
	}
}

func TestKickNoProgressDisabledByKnob(t *testing.T) {
	cfg, agents := standardConfig("scanner")
	off := false
	cfg.KickNoProgress = config.KickNoProgressConfig{Enabled: &off}
	g := New(cfg, agents, testLogger())
	var got []NoProgressEscalation
	g.SetKickNoProgressObserver(func(e NoProgressEscalation) { got = append(got, e) })

	at := time.Unix(1700000000, 0)
	key := noProgressKey("prompt-1", "head-1")
	for i := 0; i < 5; i++ {
		deliverKeyedKick(g, "scanner", "org/repo", key, KickOutcomeNoOp, at.Add(time.Duration(i)*time.Minute))
	}
	if len(got) != 0 {
		t.Fatalf("observer fired %d times with the knob off, want 0", len(got))
	}
	if _, ok := g.NoProgressState("scanner"); ok {
		t.Fatal("an agent was parked with the knob off")
	}
	if reason, suppressed := g.KickNoProgressSuppressed("scanner", key); suppressed {
		t.Fatalf("kick suppressed with the knob off: %s", reason)
	}
}

func TestKickNoProgressSuppressesOnlyTheParkedKey(t *testing.T) {
	cfg, agents := standardConfig("scanner")
	g := New(cfg, agents, testLogger())

	at := time.Unix(1700000000, 0)
	key := noProgressKey("prompt-1", "head-1")
	for i := 0; i < 3; i++ {
		deliverKeyedKick(g, "scanner", "org/repo", key, KickOutcomeNoOp, at.Add(time.Duration(i)*time.Minute))
	}
	if reason, suppressed := g.KickNoProgressSuppressed("scanner", key); !suppressed || reason == "" {
		t.Fatalf("same key not suppressed after escalation (reason %q)", reason)
	}
	if _, suppressed := g.KickNoProgressSuppressed("scanner", noProgressKey("prompt-1", "head-2")); suppressed {
		t.Fatal("a new head was suppressed")
	}
	if _, suppressed := g.KickNoProgressSuppressed("scanner", noProgressKey("prompt-2", "head-1")); suppressed {
		t.Fatal("a new prompt was suppressed")
	}
	if _, suppressed := g.KickNoProgressSuppressed("reviewer", key); suppressed {
		t.Fatal("another agent's kick was suppressed")
	}
}

func TestKickNoProgressNewKeyClearsThePark(t *testing.T) {
	cfg, agents := standardConfig("scanner")
	g := New(cfg, agents, testLogger())

	at := time.Unix(1700000000, 0)
	key := noProgressKey("prompt-1", "head-1")
	for i := 0; i < 3; i++ {
		deliverKeyedKick(g, "scanner", "org/repo", key, KickOutcomeNoOp, at.Add(time.Duration(i)*time.Minute))
	}
	if _, ok := g.NoProgressState("scanner"); !ok {
		t.Fatal("agent was not parked")
	}
	// A differing prompt is delivered (the dispatcher let it through because
	// it was not suppressed), so the park must lift.
	g.RecordKickWithKey("scanner", "org/repo", noProgressKey("prompt-2", "head-1"), nil, at.Add(4*time.Minute))
	if _, ok := g.NoProgressState("scanner"); ok {
		t.Fatal("park survived a new key")
	}
}

func TestKickNoProgressThresholdKnob(t *testing.T) {
	cfg, agents := standardConfig("scanner")
	cfg.KickNoProgress = config.KickNoProgressConfig{EscalateAfter: 2}
	g := New(cfg, agents, testLogger())
	var got []NoProgressEscalation
	g.SetKickNoProgressObserver(func(e NoProgressEscalation) { got = append(got, e) })

	at := time.Unix(1700000000, 0)
	key := noProgressKey("prompt-1", "head-1")
	deliverKeyedKick(g, "scanner", "org/repo", key, KickOutcomeNoOp, at)
	if len(got) != 0 {
		t.Fatal("escalated after one observation with escalate_after: 2")
	}
	deliverKeyedKick(g, "scanner", "org/repo", key, KickOutcomeNoOp, at.Add(time.Minute))
	if len(got) != 1 || got[0].Count != 2 {
		t.Fatalf("escalation = %+v, want one escalation at count 2", got)
	}
}

func TestKickNoProgressWithoutAKeyIsIgnored(t *testing.T) {
	cfg, agents := standardConfig("scanner")
	g := New(cfg, agents, testLogger())
	var got []NoProgressEscalation
	g.SetKickNoProgressObserver(func(e NoProgressEscalation) { got = append(got, e) })

	at := time.Unix(1700000000, 0)
	for i := 0; i < 5; i++ {
		g.RecordKickForRepoAt("scanner", "org/repo", at.Add(time.Duration(i)*time.Minute))
		g.RecordKickOutcome("scanner", KickOutcomeNoOp, "", at.Add(time.Duration(i)*time.Minute), at.Add(time.Duration(i)*time.Minute+time.Second))
	}
	if len(got) != 0 {
		t.Fatalf("observer fired %d times for kicks with no key, want 0", len(got))
	}
}

// TestKickNoProgressTable is the compact behavior table: one row per rule the
// ledger promises. Each step is a delivered kick and its turn-end outcome.
func TestKickNoProgressTable(t *testing.T) {
	type step struct {
		prompt  string
		head    string
		outcome string
	}
	noop := step{"p1", "h1", KickOutcomeNoOp}
	cases := []struct {
		name      string
		enabled   *bool
		steps     []step
		wantEscal int
	}{
		{
			name:      "escalate once after three identical no-ops",
			steps:     []step{noop, noop, noop, noop, noop},
			wantEscal: 1,
		},
		{
			name: "head change resets the run",
			steps: []step{
				{"p1", "h1", KickOutcomeNoOp}, {"p1", "h2", KickOutcomeNoOp},
				{"p1", "h3", KickOutcomeNoOp}, {"p1", "h4", KickOutcomeNoOp},
			},
			wantEscal: 0,
		},
		{
			name: "prompt change resets the run",
			steps: []step{
				{"p1", "h1", KickOutcomeNoOp}, {"p2", "h1", KickOutcomeNoOp},
				{"p3", "h1", KickOutcomeNoOp}, {"p4", "h1", KickOutcomeNoOp},
			},
			wantEscal: 0,
		},
		{
			name: "progressing outcome resets the run",
			steps: []step{
				{"p1", "h1", KickOutcomeNoOp}, {"p1", "h1", KickOutcomeNoOp},
				{"p1", "h1", "opened_pr"},
				{"p1", "h1", KickOutcomeNoOp}, {"p1", "h1", KickOutcomeNoOp},
			},
			wantEscal: 0,
		},
		{
			name: "a neutral ended outcome neither extends nor resets",
			steps: []step{
				{"p1", "h1", KickOutcomeNoOp}, {"p1", "h1", KickOutcomeNoOp},
				{"p1", "h1", KickOutcomeEnded},
				{"p1", "h1", KickOutcomeNoOp},
			},
			wantEscal: 1,
		},
		{
			name:      "knob off never escalates",
			enabled:   boolPtr(false),
			steps:     []step{noop, noop, noop, noop},
			wantEscal: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, agents := standardConfig("scanner")
			cfg.KickNoProgress = config.KickNoProgressConfig{Enabled: tc.enabled}
			g := New(cfg, agents, testLogger())
			var got []NoProgressEscalation
			g.SetKickNoProgressObserver(func(e NoProgressEscalation) { got = append(got, e) })
			at := time.Unix(1700000000, 0)
			for i, s := range tc.steps {
				moment := at.Add(time.Duration(i) * time.Minute)
				deliverKeyedKick(g, "scanner", "org/repo", noProgressKey(s.prompt, s.head), s.outcome, moment)
			}
			if len(got) != tc.wantEscal {
				t.Fatalf("escalations = %d, want %d", len(got), tc.wantEscal)
			}
		})
	}
}

func boolPtr(v bool) *bool { return &v }

func TestKickNoProgressDuplicateOutcomeCountsOnce(t *testing.T) {
	cfg, agents := standardConfig("scanner")
	g := New(cfg, agents, testLogger())
	var got []NoProgressEscalation
	g.SetKickNoProgressObserver(func(e NoProgressEscalation) { got = append(got, e) })

	at := time.Unix(1700000000, 0)
	key := noProgressKey("prompt-1", "head-1")
	g.RecordKickWithKey("scanner", "org/repo", key, nil, at)
	for i := 0; i < 5; i++ {
		g.RecordKickOutcome("scanner", KickOutcomeNoOp, "nothing", at, at.Add(time.Second))
	}
	if len(got) != 0 {
		t.Fatalf("a repeated report of one turn end counted as %d kicks", len(got))
	}
}
