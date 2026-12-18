package betty

import (
	"strings"
	"testing"
)

// The live 1:1 design battery (2026-12-04) heard spoken answers cut
// mid-word with an ellipsis: "so permissio…", "react to po…",
// "acknowledgeme…". A spoken clip now ends at a word boundary with a full
// word and a period.
func TestClipSpokenNeverCutsMidWord(t *testing.T) {
	cases := []struct {
		name  string
		text  string
		word  string // the word the old clip cut inside
		split int    // runes of word kept by the old clip
	}{
		{
			name:  "permissions",
			text:  "Good — that means we need a shared claim handler both paths call into, so permissions and the trust tier must be checked in one place.",
			word:  "permissions",
			split: 9, // "permissio"
		},
		{
			name:  "posts",
			text:  "That's not in our notes yet — likely they'd run a slash command or react to posts in a claims channel.",
			word:  "posts",
			split: 2, // "po"
		},
		{
			name:  "acknowledgement",
			text:  "Should the confirmation reply in Discord show the ClankeR trust tier and task type, or just a simple claim acknowledgement?",
			word:  "acknowledgement",
			split: 14, // "acknowledgeme"
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			idx := strings.Index(c.text, c.word)
			if idx < 0 {
				t.Fatalf("%q not in the seeded line", c.word)
			}
			limit := len([]rune(c.text[:idx])) + c.split
			got := clipWords(c.text, limit)
			if strings.Contains(got, "…") {
				t.Fatalf("mid-word ellipsis: %q", got)
			}
			if !strings.HasSuffix(got, ".") {
				t.Fatalf("want a closing period: %q", got)
			}
			if len([]rune(got)) > limit {
				t.Fatalf("clip kept %d runes, limit %d: %q", len([]rune(got)), limit, got)
			}
			fields := strings.Fields(strings.TrimSuffix(got, "."))
			if len(fields) == 0 {
				t.Fatalf("empty clip: %q", got)
			}
			last := strings.Trim(fields[len(fields)-1], ".,!?;:")
			if !strings.Contains(strings.ToLower(c.text), strings.ToLower(last)) {
				t.Fatalf("clip ends inside %q: %q", last, got)
			}
			// The cut word must not survive as a prefix.
			if strings.HasSuffix(strings.ToLower(got), strings.ToLower(c.word[:c.split])+".") {
				t.Fatalf("clip kept the cut prefix: %q", got)
			}
		})
	}
}

// ClipVoice over its character cap clips at a word boundary too, and never
// speaks a partial word.
func TestClipVoiceLongAnswerEndsOnAWord(t *testing.T) {
	in := "On Discord issue claim design: Good — that means we need a shared claim handler both paths call into, so permissions and the trust tier have to be checked in one place before either path confirms a claim."
	out := ClipVoice(in)
	if strings.Contains(out, "…") || !strings.HasSuffix(out, ".") {
		t.Fatalf("clip %q", out)
	}
	if len([]rune(out)) > VoiceMaxChars {
		t.Fatalf("clip over the cap: %d runes", len([]rune(out)))
	}
	fields := strings.Fields(strings.TrimSuffix(out, "."))
	last := strings.Trim(fields[len(fields)-1], ".,!?;:")
	if !strings.Contains(strings.ToLower(in), strings.ToLower(last)) {
		t.Fatalf("clip ends inside %q: %q", last, out)
	}
}

func TestBriefVoice(t *testing.T) {
	first := "Board pressure is twenty open issues and fifteen open PRs across fourteen repos."
	long := first + " Of those, eighteen are actionable right now and two are blocked."
	got, ok := BriefVoice(long)
	if !ok || got != first {
		t.Fatalf("long answer: %q, %v", got, ok)
	}
	for name, in := range map[string]string{
		"short":              "It ships Friday. Really.",
		"one long sentence":  strings.Repeat("word ", 40) + "end.",
		"no sentence breaks": strings.Repeat("m", 150),
	} {
		if out, ok := BriefVoice(in); ok {
			t.Fatalf("%s: briefed to %q", name, out)
		}
	}
	// A first sentence too long for the brief is cut at a word boundary
	// and closed with a period, never mid-word with an ellipsis.
	briefed, ok := BriefVoice(strings.Repeat("word ", 30) + "end. Second sentence here.")
	if !ok {
		t.Fatal("a long first sentence with word boundaries is briefed")
	}
	if strings.Contains(briefed, "…") || !strings.HasSuffix(briefed, ".") {
		t.Fatalf("mid-word clip %q", briefed)
	}
	if len([]rune(briefed)) > VoiceBriefMaxChars {
		t.Fatalf("brief over the cap: %q", briefed)
	}
}
