package gate

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type hookFunc struct {
	name    string
	verdict Verdict
	err     error
	calls   *int
}

func (h hookFunc) Name() string { return h.name }

func (h hookFunc) Check(context.Context, Operation) (Verdict, error) {
	if h.calls != nil {
		*h.calls++
	}
	return h.verdict, h.err
}

func allow(name string) hookFunc { return hookFunc{name: name, verdict: Verdict{Decision: Allow}} }

func TestDecisionValid(t *testing.T) {
	for _, d := range []Decision{Allow, Deny, Hold} {
		if !d.Valid() {
			t.Fatalf("%q is not valid", d)
		}
	}
	for _, d := range []Decision{"", "allow", "nope"} {
		if d.Valid() {
			t.Fatalf("%q reported valid", d)
		}
	}
}

func TestPipelineComposition(t *testing.T) {
	reason := func(s string) Verdict { return Verdict{Decision: Deny, Reason: s} }
	tests := []struct {
		name     string
		hooks    []Hook
		want     Decision
		contains string
	}{
		{"empty allows", nil, Allow, "no hooks"},
		{"all allow", []Hook{allow("a"), allow("b")}, Allow, "allowed by all hooks"},
		{"deny wins", []Hook{allow("a"), hookFunc{name: "b", verdict: reason("bad")}, allow("c")}, Deny, "b: bad"},
		{"hold survives", []Hook{allow("a"), hookFunc{name: "b", verdict: Verdict{Decision: Hold, Reason: "ask"}}, allow("c")}, Hold, "b: ask"},
		{"deny beats hold", []Hook{hookFunc{name: "a", verdict: Verdict{Decision: Hold, Reason: "ask"}}, hookFunc{name: "b", verdict: reason("bad")}}, Deny, "b: bad"},
		{"empty reason is filled", []Hook{hookFunc{name: "a", verdict: Verdict{Decision: Hold}}}, Hold, "a: hold"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := New(tt.hooks...).Evaluate(context.Background(), Operation{Kind: "k", Target: "t"})
			if err != nil {
				t.Fatalf("Evaluate: %v", err)
			}
			if got.Decision != tt.want || !strings.Contains(got.Reason, tt.contains) {
				t.Fatalf("verdict = %+v, want %s containing %q", got, tt.want, tt.contains)
			}
		})
	}
}

func TestPipelineStopsAtDeny(t *testing.T) {
	later := 0
	hooks := []Hook{
		hookFunc{name: "a", verdict: Verdict{Decision: Deny, Reason: "no"}},
		hookFunc{name: "b", verdict: Verdict{Decision: Allow}, calls: &later},
	}
	got, err := New(hooks...).Evaluate(context.Background(), Operation{})
	if err != nil || got.Decision != Deny {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	if later != 0 {
		t.Fatalf("hook after deny ran %d times", later)
	}
}

func TestPipelineHookErrorDeniesByDefault(t *testing.T) {
	got, err := New(allow("a"), hookFunc{name: "b", err: errors.New("boom")}).Evaluate(context.Background(), Operation{})
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if got.Decision != Deny || !strings.Contains(got.Reason, "b: hook error: boom") {
		t.Fatalf("verdict = %+v", got)
	}
}

func TestPipelineHookErrorCanAllow(t *testing.T) {
	p := New(allow("a"), hookFunc{name: "b", err: errors.New("boom")})
	p.AllowOnHookError = true
	var seen []Observation
	p.OnVerdict = func(o Observation) { seen = append(seen, o) }
	got, err := p.Evaluate(context.Background(), Operation{})
	if err != nil || got.Decision != Allow {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	if len(seen) != 2 || !strings.Contains(seen[1].Verdict.Reason, "hook error allowed") || seen[1].Verdict.Decision != Allow {
		t.Fatalf("observations = %+v", seen)
	}
}

func TestPipelineInvalidDecisionDenies(t *testing.T) {
	got, err := New(hookFunc{name: "a", verdict: Verdict{Decision: "maybe", Reason: "hmm"}}).Evaluate(context.Background(), Operation{})
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if got.Decision != Deny || !strings.Contains(got.Reason, "invalid decision") {
		t.Fatalf("verdict = %+v", got)
	}
}

func TestPipelineInvalidHooks(t *testing.T) {
	for _, hooks := range [][]Hook{
		{nil},
		{allow("  ")},
	} {
		got, err := New(hooks...).Evaluate(context.Background(), Operation{})
		if !errors.Is(err, ErrInvalidPipeline) || got.Decision != Deny {
			t.Fatalf("got=%+v err=%v", got, err)
		}
	}
	var nilPipeline *Pipeline
	if got, err := nilPipeline.Evaluate(context.Background(), Operation{}); !errors.Is(err, ErrInvalidPipeline) || got.Decision != Deny {
		t.Fatalf("nil pipeline got=%+v err=%v", got, err)
	}
}

func TestPipelineContextCancellationDenies(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls := 0
	got, err := New(hookFunc{name: "a", verdict: Verdict{Decision: Allow}, calls: &calls}).Evaluate(ctx, Operation{})
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if got.Decision != Deny || !strings.Contains(got.Reason, "context ended") {
		t.Fatalf("verdict = %+v", got)
	}
	if calls != 0 {
		t.Fatalf("hook ran under an ended context")
	}
}

func TestPipelineObservesEachHookInOrder(t *testing.T) {
	var seen []Observation
	op := Operation{Kind: "write", Target: "thing/1", Meta: map[string]string{"why": "test"}}
	p := New(
		allow("a"),
		hookFunc{name: "b", err: errors.New("boom")},
	)
	p.OnVerdict = func(o Observation) { seen = append(seen, o) }
	got, err := p.Evaluate(context.Background(), op)
	if err != nil || got.Decision != Deny {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	if len(seen) != 2 {
		t.Fatalf("observations = %d", len(seen))
	}
	if seen[0].Hook != "a" || seen[0].Verdict.Decision != Allow || seen[0].Operation.Meta["why"] != "test" {
		t.Fatalf("first observation = %+v", seen[0])
	}
	if seen[1].Hook != "b" || seen[1].Err == nil || seen[1].Verdict.Decision != Deny {
		t.Fatalf("second observation = %+v", seen[1])
	}
}

func TestPipelineObservesInvalidHook(t *testing.T) {
	var seen []Observation
	p := New(nil)
	p.OnVerdict = func(o Observation) { seen = append(seen, o) }
	if _, err := p.Evaluate(context.Background(), Operation{}); !errors.Is(err, ErrInvalidPipeline) {
		t.Fatalf("Evaluate: %v", err)
	}
	if len(seen) != 1 || !errors.Is(seen[0].Err, ErrInvalidPipeline) {
		t.Fatalf("observations = %+v", seen)
	}
}

func TestPipelineDenyReasonKeepsFirst(t *testing.T) {
	got, err := New(
		hookFunc{name: "a", verdict: Verdict{Decision: Deny, Reason: "first"}},
		hookFunc{name: "b", verdict: Verdict{Decision: Deny, Reason: "second"}},
	).Evaluate(context.Background(), Operation{})
	if err != nil || !strings.Contains(got.Reason, "first") || strings.Contains(got.Reason, "second") {
		t.Fatalf("verdict = %+v err=%v", got, err)
	}
}
