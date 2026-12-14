package improve

import (
	"strings"
	"testing"
)

func TestNormalizeQuestionBoundsAndCollapses(t *testing.T) {
	got := NormalizeQuestion("  What IS   the deploy\tprocess??  ")
	if want := "what is the deploy process"; got != want {
		t.Fatalf("NormalizeQuestion = %q, want %q", got, want)
	}
	long := strings.Repeat("a", MaxQuestionRunes+50)
	if n := len([]rune(NormalizeQuestion(long))); n > MaxQuestionRunes {
		t.Fatalf("normalized question is %d runes, want <= %d", n, MaxQuestionRunes)
	}
}

func TestThemeKeyIsOrderIndependent(t *testing.T) {
	a := ThemeKey("how do I deploy the operator")
	b := ThemeKey("the operator deploy how I")
	if a != b {
		t.Fatalf("theme keys differ: %q vs %q", a, b)
	}
	if ThemeKey("") != "" {
		t.Fatal("empty question has no theme")
	}
}

func TestNormalizeDropsSurroundingPunctuation(t *testing.T) {
	for _, in := range []string{"What is a bee?", "\"what is a bee\"", "(what is a bee)"} {
		if got := NormalizeQuestion(in); got != "what is a bee" {
			t.Fatalf("NormalizeQuestion(%q) = %q", in, got)
		}
	}
}
