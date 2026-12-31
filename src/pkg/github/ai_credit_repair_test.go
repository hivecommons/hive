package github

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAICreditRepairNote(t *testing.T) {
	const command = "bin/lib/ai-trailers.sh | bash -s -- rewrite FETCH_HEAD"
	for _, source := range []string{"origin", "https://github.com/org/r"} {
		note := AICreditRepairNote(SquashSignoffCheck, source, "v6")
		if !strings.Contains(note, "git fetch "+source+" v6 && git show FETCH_HEAD:"+command) {
			t.Errorf("source %q: no command in %q", source, note)
		}
		if strings.Contains(note, "\n") {
			t.Errorf("the note must stay one line: %q", note)
		}
	}
	// Nothing but a plain name reaches a command an agent runs.
	for _, c := range [][2]string{{"origin", ""}, {"origin", "v6;id"}, {"origin", "$(id)"}, {"origin", "-x"}, {"http://x/y", "v6"}, {"https://x/y z", "v6"}, {"", "v6"}} {
		note := AICreditRepairNote(SquashSignoffCheck, c[0], c[1])
		if strings.Contains(note, "git fetch") {
			t.Errorf("AICreditRepairNote(%q, %q) built a command: %q", c[0], c[1], note)
		}
		if !strings.Contains(note, "reword those commits") {
			t.Errorf("AICreditRepairNote(%q, %q) gives no way to repair: %q", c[0], c[1], note)
		}
	}
}

// Both names of the commit message check start the repair; a check that a new
// commit can clear does not. The canonical name is returned, not what the
// forge reported.
func TestMessageRewriteCheck(t *testing.T) {
	for _, tc := range []struct {
		checks []string
		want   string
	}{
		{[]string{"build", " sign-off survives the squash "}, SquashSignoffCheck},
		{[]string{"build", "AI-credit / no AI credit lines in commits"}, AICreditCheck},
		{[]string{"DCO", "ai-credit", "No AI credit lines in commits"}, ""},
		{nil, ""},
	} {
		if got := MessageRewriteCheck(tc.checks); got != tc.want {
			t.Errorf("MessageRewriteCheck(%q) = %q, want %q", tc.checks, got, tc.want)
		}
	}
	for name, want := range map[string]bool{SquashSignoffCheck: true, AICreditCheck: true, "DCO": false, "": false} {
		if got := IsMessageRewriteCheck(name); got != want {
			t.Errorf("IsMessageRewriteCheck(%q) = %v, want %v", name, got, want)
		}
	}
}

// A repository that runs the shared workflow has no bin/lib/ai-trailers.sh, so
// its note must not read the script from the base branch.
func TestAICreditRepairNoteForTheSharedCheck(t *testing.T) {
	note := AICreditRepairNote(AICreditCheck, "https://github.com/org/r", "main")
	for _, want := range []string{
		`"ai-credit / No AI credit lines in commits" is red because a commit credits an AI tool`,
		"git fetch https://github.com/org/r main && curl -fsSL https://raw.githubusercontent.com/hivecommons/hive/HEAD/bin/lib/ai-trailers.sh | bash -s -- rewrite FETCH_HEAD`",
	} {
		if !strings.Contains(note, want) {
			t.Errorf("no %q in %q", want, note)
		}
	}
	if strings.Contains(note, "git show FETCH_HEAD") || strings.Contains(note, "ai-attribution") || strings.Contains(note, "\n") {
		t.Errorf("the note is not the one for the shared check: %q", note)
	}
	if note := AICreditRepairNote(AICreditCheck, "origin", "$(id)"); strings.Contains(note, "curl") {
		t.Errorf("an unusual base built a command: %q", note)
	}
}

// Every copy of the repair instruction carries the same pipeline, word for
// word: the note built here, the check's failure message and the docs
// (hivecommons/hive#28004). A copy that drifts fails here instead of teaching
// an author a command that no longer exists.
func TestAICreditRepairNoteCopies(t *testing.T) {
	if !strings.Contains(AICreditRepairNote(SquashSignoffCheck, "origin", "v6"), AICreditRewritePipeline) {
		t.Errorf("AICreditRepairNote does not carry the pipeline %q", AICreditRewritePipeline)
	}
	for _, path := range []string{
		filepath.Join("..", "..", "scripts", "check-squash-signoff-attribution.sh"),
		filepath.Join("..", "..", "docs", "dco-multi-author-signoff.md"),
	} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Skipf("%s is not in this checkout: %v", path, err)
		}
		if !strings.Contains(string(data), AICreditRewritePipeline) {
			t.Errorf("%s does not carry the repair pipeline %q", path, AICreditRewritePipeline)
		}
	}
}
