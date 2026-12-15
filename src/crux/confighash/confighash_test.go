package confighash

import (
	"log/slog"
	"strings"
	"testing"
)

type auditRec struct {
	agent, action, detail string
	n                     int
}

func (a *auditRec) sink(agent, action, detail string) {
	a.agent, a.action, a.detail = agent, action, detail
	a.n++
}

func TestSumIsStableAndPrefixed(t *testing.T) {
	a := Sum([]byte("hello"))
	if !strings.HasPrefix(a, "sha256:") || len(a) != len("sha256:")+64 {
		t.Fatalf("Sum = %q, want sha256:<64 hex>", a)
	}
	if b := Sum([]byte("hello")); a != b {
		t.Errorf("Sum is not stable: %q vs %q", a, b)
	}
	if c := Sum([]byte("hello!")); c == a {
		t.Error("distinct content produced the same hash")
	}
}

func TestObserveRecordsBaselineAndChangeOnce(t *testing.T) {
	Reset()
	rec := &auditRec{}
	Configure(slog.Default(), rec.sink)
	t.Cleanup(func() { Configure(nil, nil); Reset() })

	first := Observe("agentsmd", "o/r", []byte("rule A"))
	if rec.n != 1 || rec.action != ActionChanged || !strings.Contains(rec.detail, first) {
		t.Fatalf("baseline audit = %+v, want one entry carrying %q", rec, first)
	}
	// An unchanged artifact records nothing more.
	Observe("agentsmd", "o/r", []byte("rule A"))
	if rec.n != 1 {
		t.Errorf("audit entries = %d after an unchanged observation, want 1", rec.n)
	}

	second := Observe("agentsmd", "o/r", []byte("rule B"))
	if rec.n != 2 {
		t.Fatalf("audit entries = %d after a change, want 2", rec.n)
	}
	if !strings.Contains(rec.detail, second) || !strings.Contains(rec.detail, first) {
		t.Errorf("change detail = %q, want new and previous hashes", rec.detail)
	}
	if rec.agent != auditAgent {
		t.Errorf("audit agent = %q, want %q", rec.agent, auditAgent)
	}
}

func TestObserveDistinguishesNames(t *testing.T) {
	Reset()
	defer Reset()
	var n int
	Configure(nil, func(_, _, _ string) { n++ })
	Observe("skills", "agent-a@o/r", []byte("same"))
	Observe("skills", "agent-b@o/r", []byte("same"))
	if n != 2 {
		t.Errorf("audit entries = %d, want one baseline per name", n)
	}
}

func TestObserveBlankKindOrNameRecordsNothing(t *testing.T) {
	Reset()
	defer Reset()
	var n int
	Configure(nil, func(_, _, _ string) { n++ })
	if got := Observe("", "o/r", []byte("x")); got == "" {
		t.Error("Sum must still be returned for a blank kind")
	}
	Observe("agentsmd", "  ", []byte("x"))
	if n != 0 {
		t.Errorf("audit entries = %d for blank kind/name, want 0", n)
	}
}

// A nil sink and nil logger must not panic.
func TestObserveWithNoSink(t *testing.T) {
	Reset()
	defer Reset()
	Configure(nil, nil)
	if got := Observe("mcp-tools", "a/claude", []byte("{}")); got == "" {
		t.Fatal("Observe returned an empty hash")
	}
}
