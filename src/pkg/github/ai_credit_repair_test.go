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
		note := AICreditRepairNote(source, "v6")
		if !strings.Contains(note, "git fetch "+source+" v6 && git show FETCH_HEAD:"+command) {
			t.Errorf("source %q: no command in %q", source, note)
		}
		if strings.Contains(note, "\n") {
			t.Errorf("the note must stay one line: %q", note)
		}
	}
	// Nothing but a plain name reaches a command an agent runs.
	for _, c := range [][2]string{{"origin", ""}, {"origin", "v6;id"}, {"origin", "$(id)"}, {"origin", "-x"}, {"http://x/y", "v6"}, {"https://x/y z", "v6"}, {"", "v6"}} {
		note := AICreditRepairNote(c[0], c[1])
		if strings.Contains(note, "git fetch") {
			t.Errorf("AICreditRepairNote(%q, %q) built a command: %q", c[0], c[1], note)
		}
		if !strings.Contains(note, "reword those commits") {
			t.Errorf("AICreditRepairNote(%q, %q) gives no way to repair: %q", c[0], c[1], note)
		}
	}
	if !HasSquashSignoffCheck([]string{"build", "sign-off survives the squash"}) || HasSquashSignoffCheck([]string{"DCO"}) {
		t.Error("HasSquashSignoffCheck names the wrong check")
	}
}

// Every copy of the repair instruction carries the same pipeline, word for
// word: the note built here, the check's failure message and the docs
// (hivecommons/hive#28004). A copy that drifts fails here instead of teaching
// an author a command that no longer exists.
func TestAICreditRepairNoteCopies(t *testing.T) {
	if !strings.Contains(AICreditRepairNote("origin", "v6"), AICreditRewritePipeline) {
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
