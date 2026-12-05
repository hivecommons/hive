package betty

import (
	"context"
	"testing"
)

// "Betty, what's the latest build on Maine?" (hivecommons/hive#21585): the
// transcriber heard the state for the default branch, and she answered with
// another topic's findings. The branch is repaired in a request about a
// build, and the request is a hive status question.
func TestMaineRepairedInBuildRequest(t *testing.T) {
	for _, c := range []struct{ heard, want string }{
		{"what's the latest build on Maine?", "what's the latest build on main?"},
		{"is CI green on Maine", "is CI green on main"},
		{"which commits landed in Maine today", "which commits landed in main today"},
		{"what's on the Maine branch", "what's on the main branch"},
	} {
		n := NormaliseAddressed(c.heard)
		if n.Text != c.want || n.Unsure() {
			t.Errorf("NormaliseAddressed(%q) = %q (applied %+v), want %q", c.heard, n.Text, n.Applied, c.want)
		}
	}
	for _, text := range []string{
		"what's the weather in Maine?",
		"I flew to Maine last week",
		"how many people live in Maine",
	} {
		if n := NormaliseAddressed(text); n.Changed() {
			t.Errorf("NormaliseAddressed(%q) = %q, want it untouched", text, n.Text)
		}
	}
}

func TestBuildOnMainIsHiveStatusQuestion(t *testing.T) {
	for text, want := range map[string]bool{
		"what's the latest build on main":       true,
		"is the build green on main?":           true,
		"what's the CI status of the hive?":     true,
		"are the checks passing on main branch": true,
		"what's the latest build of Chrome?":    false,
		"how do I build a birdhouse?":           false,
		"what's the main topic today?":          false,
		"who owns the deploy pipeline?":         false,
		"is the hive build green?":              true,

		"help me design how the hive should build images": false,
		"how would we build a hive plugin?":               false,
	} {
		if got := IsHiveStatusQuestion(text); got != want {
			t.Errorf("IsHiveStatusQuestion(%q) = %v, want %v", text, got, want)
		}
	}
}

// The addressed line as transcribed reaches the live status source, not
// the meeting's other topics.
func TestAddressedBuildOnMaineGetsHiveStatus(t *testing.T) {
	m := NewMatcher("Betty", []string{"betty", "betty bee", "hive"})
	got := m.Match("Betty, what's the latest build on Maine?", true)
	if !got.Addressed || got.Rest != "what's the latest build on main" || got.HeardRest == "" || got.Clarify != "" {
		t.Fatalf("addressed = %+v", got)
	}
	if !IsHiveStatusQuestion(got.Rest) {
		t.Fatalf("%q must be a hive status question", got.Rest)
	}
	h := HiveStatusRetriever{Brief: func(context.Context) (string, error) { return "Open: 3 issues, 2 PRs.", nil }}
	snips := h.Retrieve(context.Background(), got.Rest, nil, 3)
	if !hasHiveStatus(snips) {
		t.Fatalf("retrieve(%q) = %+v, want the hive live status", got.Rest, snips)
	}
}
