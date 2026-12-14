package betty

import (
	"strings"
	"testing"
	"time"
)

var directNow = time.Date(2026, 12, 4, 15, 4, 0, 0, time.FixedZone("PST", -8*3600))

func TestDirectLocal(t *testing.T) {
	cases := []struct {
		text string
		want string
	}{
		{"Betty, what time is it?", "It's 3:04 PM PST."},
		{"Betty, quick one: what's the date?", "Today is Friday, December 4, 2026."},
		{"Betty, what's 12 times 7?", "12 times 7 is 84."},
		{"hey betty, could you tell me what is 3 plus 4", "3 plus 4 is 7."},
		{"Betty, what is 15% of 80?", "15 percent of 80 is 12."},
		{"Betty, convert 5 kilometers to miles.", "5 kilometers is 3.1069 miles."},
		{"Betty, how many miles in 5 kilometers?", "5 kilometers is 3.1069 miles."},
		{"Betty, what is 100 fahrenheit in celsius?", "100 fahrenheit is 37.7778 celsius."},
	}
	for _, c := range cases {
		a, ok := DirectLocal(c.text, directNow)
		if !ok || a.Answer != c.want {
			t.Errorf("DirectLocal(%q) = %q, %v; want %q", c.text, a.Answer, ok, c.want)
		}
	}
	for _, text := range []string{
		"we closed 3 of 5 issues",
		"Betty, how many open issues are there?",
		"Betty, what is the capital of France?",
		"Betty, what is blocking the deploy?",
		"Betty, what's the weather in Boston?",
		"Betty, tell me about 3 agents",
		"Betty, what is 3 plus 4 times 2?",
	} {
		if a, ok := DirectLocal(text, directNow); ok {
			t.Errorf("DirectLocal(%q) = %q, want no direct answer", text, a.Answer)
		}
	}
}

// A chatty preamble cannot hide the question from the gate: the same
// anchored expression is found however many filler words come before it.
func TestDirectGateIgnoresPreamble(t *testing.T) {
	for _, text := range []string{
		"Betty, before we start, quick housekeeping, what's 12 times 7?",
		"Sorry to interrupt, and I know we are short on time, but what is 15% of 80?",
	} {
		if _, ok := DirectLocal(text, directNow); !ok {
			t.Errorf("%q: no direct answer", text)
		}
	}
}

// The gate's 50 ms budget is a property of its construction (Go's RE2
// regexps run in time linear in the input, over a short utterance), not
// something a wall-clock assertion can check: a loaded or -race CI runner
// stalled the old "200 checks under 500 ms" assertion (#22209). The cost is
// tracked here instead, where a regression shows in `go test -bench`.
func BenchmarkDirectGate(b *testing.B) {
	for i := 0; i < b.N; i++ {
		DirectLocal("hey betty, quick question, what's 12 times 7 and the weather in Boston", directNow)
	}
}

func TestCompactSnippets(t *testing.T) {
	long := strings.Repeat("word ", 400)
	var snips []Snippet
	for i := 0; i < 10; i++ {
		snips = append(snips, Snippet{Source: "knowledge", Title: "t" + strings.Repeat("x", i), Text: long})
	}
	snips = append(snips, snips[0]) // duplicate
	got := compactSnippets(snips)
	if len(got) > maxPromptSnippets {
		t.Fatalf("%d snippets kept", len(got))
	}
	total := 0
	for _, s := range got {
		if n := len([]rune(s.Text)); n > maxSnippetPromptRunes {
			t.Fatalf("snippet %d runes over the cap", n)
		}
		total += len([]rune(s.Title)) + len([]rune(s.Text))
	}
	if total > maxPromptContextRunes {
		t.Fatalf("context %d runes over the cap", total)
	}
	if compactSnippets(nil) != nil {
		t.Fatal("nil in, nil out")
	}
}
