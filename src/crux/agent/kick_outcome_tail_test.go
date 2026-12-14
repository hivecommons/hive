package agent

import (
	"strconv"
	"strings"
	"testing"
)

// The tail kept on a settled outcome (hivecommons/hive#20877) is what the
// agent last showed: no box rules, no CLI key hints, no echo of the kick,
// no credential, and bounded.
func TestTurnTailExcerpt(t *testing.T) {
	token := "ghp_" + strings.Repeat("Z9y8", 9)
	pane := []string{
		"> Hand-off: open a draft pull request for cncf/techdocs#335",
		"⏺ I drafted the assessment in docs/assessment.md.",
		"⏺ git push needs a token: GH_TOKEN=" + token,
		"⏺ I did not open the pull request.",
		"╭──────────────────────────────╮",
		"│ >                            │",
		"╰──────────────────────────────╯",
		"  ? for shortcuts",
	}
	got := turnTailExcerpt(pane)
	for _, want := range []string{"I drafted the assessment in docs/assessment.md.", "I did not open the pull request."} {
		if !strings.Contains(got, want) {
			t.Errorf("tail missing %q:\n%s", want, got)
		}
	}
	for _, bad := range []string{token, "Hand-off: open a draft", "╭", "│", "for shortcuts"} {
		if strings.Contains(got, bad) {
			t.Errorf("tail kept %q:\n%s", bad, got)
		}
	}

	var long []string
	for i := 0; i < 3*kickOutcomeTailLines; i++ {
		long = append(long, "⏺ line "+strconv.Itoa(i)+" "+strings.Repeat("w", 100))
	}
	long = append(long, "⏺ the last line")
	got = turnTailExcerpt(long)
	if r := []rune(got); len(r) > kickOutcomeTailMaxRunes || !strings.HasSuffix(got, "the last line") {
		t.Fatalf("bounded tail = %d runes, ends %q", len(r), got[len(got)-20:])
	}
	if n := strings.Count(got, "\n") + 1; n > kickOutcomeTailLines {
		t.Fatalf("tail kept %d lines, want at most %d", n, kickOutcomeTailLines)
	}
	if turnTailExcerpt(nil) != "" {
		t.Fatal("an empty pane has a tail")
	}
}
