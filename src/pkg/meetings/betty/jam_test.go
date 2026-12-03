package betty

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// jam_test.go covers the persona-side helpers of the jam relay: the address
// check the session routes meeting speech by, and the spoken summary of one
// of the session's turns.

func newJamEngine(llm LLM) *Engine {
	return New(SettingsFrom(config.MeetingsPersonaConfig{}.Resolve()), Deps{LLM: llm})
}

func TestJamAddressedMatchesTheTrigger(t *testing.T) {
	e := newJamEngine(nil)
	for _, tc := range []struct {
		line string
		want bool
	}{
		{"Betty, make the lobby timeout five minutes", true},
		{"hey betty what do you think about blue", true},
		{"make it blue", false},
		{"the betty pipeline is slow today", false},
	} {
		rest, ok := e.Addressed(tc.line)
		if ok != tc.want {
			t.Errorf("Addressed(%q) = %v, want %v", tc.line, ok, tc.want)
		}
		if ok && strings.TrimSpace(rest) == "" {
			t.Errorf("Addressed(%q) returned an empty rest", tc.line)
		}
	}
}

func TestCondenseJamUsesTheModel(t *testing.T) {
	e := newJamEngine(stubLLM{reply: "Spek drafted the onboarding spec and asks which steps to keep."})
	got := e.CondenseJam(context.Background(), "✻ Working…\n\n## Onboarding spec\n\nDrafted three steps.")
	if got != "Spek drafted the onboarding spec and asks which steps to keep." {
		t.Fatalf("CondenseJam = %q", got)
	}
}

func TestCondenseJamFallsBackToTheFirstSentences(t *testing.T) {
	output := "The spec has three sections. The first covers the lobby timeout. The second is the session handover, which Spek will draft next. More detail follows."
	for _, tc := range []struct {
		name string
		llm  LLM
	}{
		{"no model", nil},
		{"model failed", stubLLM{err: errors.New("down")}},
		{"model answered JSON", stubLLM{reply: `{"answer":"no"}`}},
	} {
		e := newJamEngine(tc.llm)
		got := e.CondenseJam(context.Background(), output)
		want := "The spec has three sections. The first covers the lobby timeout."
		if got != want {
			t.Errorf("%s: CondenseJam = %q, want %q", tc.name, got, want)
		}
	}
}

func TestCondenseJamIsBounded(t *testing.T) {
	e := newJamEngine(nil)
	long := strings.Repeat("A very long turn of pane output. ", 500)
	if got := e.CondenseJam(context.Background(), long); len([]rune(got)) > jamCondenseMaxChars {
		t.Fatalf("CondenseJam returned %d runes, want at most %d", len([]rune(got)), jamCondenseMaxChars)
	}
	if got := e.CondenseJam(context.Background(), "  \n\n "); got != "" {
		t.Fatalf("CondenseJam of blank output = %q, want empty", got)
	}
}

// stubLLM is an LLM with a fixed reply or error.
type stubLLM struct {
	reply string
	err   error
}

func (s stubLLM) Complete(context.Context, string, string) (string, error) {
	return s.reply, s.err
}

func TestFirstSentences(t *testing.T) {
	for _, tc := range []struct {
		in   string
		n    int
		want string
	}{
		{"One. Two! Three? Four.", 2, "One. Two!"},
		{"", 2, ""},
		{"\n\n  \n", 2, ""},
		{"no end", 2, "no end"},
		{"First line here\nSecond line there", 1, "First line here"},
	} {
		if got := firstSentences(tc.in, tc.n); got != tc.want {
			t.Errorf("firstSentences(%q, %d) = %q, want %q", tc.in, tc.n, got, tc.want)
		}
	}
}
