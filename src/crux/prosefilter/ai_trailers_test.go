package prosefilter

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// hivecommons/hive#26730: a tool or a model does not sign off a commit; only
// the committer does. These cover the identity matcher both trailer rules
// share and the sign-off removal a hive-composed message applies.

func TestAITrailerMatcher(t *testing.T) {
	tools := []string{
		"Claude Opus 5.5 <noreply@anthropic.com>",
		"claude sonnet 4 <someone@example.com>",
		"Claude Code",
		"CLAUDE CODE <x@example.com>",
		"Claude <noreply@anthropic.com>",
		"Anthropic <team@example.com>",
		"Copilot <223556219+Copilot@users.noreply.github.com>",
		"GitHub Copilot",
		"somebody <198982749+copilot-swe-agent[bot]@users.noreply.github.com>",
		"Codex <codex@openai.com>",
		"OpenAI Codex",
		"OpenAI",
		"Gemini <gemini@example.com>",
		"Gemini CLI",
		"Goose",
		"Cursor Agent <cursoragent@cursor.com>",
	}
	people := []string{
		"Claude Dupont <claude.dupont@example.com>",
		"Claude <claude@example.com>",
		"Gemini Rossi <gemini.rossi@example.com>",
		"Dana Copilot <dana@example.com>",
		"Codex Smith <codex.smith@openai.com>",
		"Ada Goose <ada@example.com>",
		"Sam Anthropic <sam@anthropic.com>",
		"octo <123+octo@users.noreply.github.com>",
		"claudette <7+claudette@users.noreply.github.com>",
	}
	for _, kind := range []string{"Co-authored-by: ", "Signed-off-by: ", "  signed-OFF-by:  ", "CO-AUTHORED-BY:"} {
		for _, id := range tools {
			if line := kind + id; !isLaneAttributionLine(line) {
				t.Errorf("%q is not matched as an AI tool trailer", line)
			}
		}
		for _, id := range people {
			if line := kind + id; isLaneAttributionLine(line) {
				t.Errorf("%q is a person's trailer and was matched", line)
			}
		}
	}
	if IsAISignoffLine("Co-authored-by: Claude Code <noreply@anthropic.com>") {
		t.Error("IsAISignoffLine matched a Co-authored-by")
	}
	if IsAIAttributionLine("Signed-off-by: Claude Code <noreply@anthropic.com>") {
		t.Error("IsAIAttributionLine matched a Signed-off-by: only the lane and squash rules may")
	}
}

func TestStripAISignoffsKeepsPeople(t *testing.T) {
	in := "fix: a\n\nWhy.\n\n" +
		"Signed-off-by: Claude Opus 5.5 <noreply@anthropic.com>\n\n" +
		"Signed-off-by: Claude Code\n" +
		"Signed-off-by: Claude Dupont <claude.dupont@example.com>\n" +
		"Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>\n" +
		"Signed-off-by: octo <123+octo@users.noreply.github.com>\n"
	wantLines := []string{"Signed-off-by: Claude Opus 5.5 <noreply@anthropic.com>", "Signed-off-by: Claude Code"}
	if got := AISignoffLines(in); !reflect.DeepEqual(got, wantLines) {
		t.Fatalf("AISignoffLines = %q, want %q", got, wantLines)
	}
	got, n := StripAISignoffs(in)
	want := "fix: a\n\nWhy.\n\n" +
		"Signed-off-by: Claude Dupont <claude.dupont@example.com>\n" +
		"Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>\n" +
		"Signed-off-by: octo <123+octo@users.noreply.github.com>\n"
	if n != 2 || got != want {
		t.Fatalf("StripAISignoffs removed %d lines and left:\n%q\nwant:\n%q", n, got, want)
	}
	if lines := AIAttributionLines(in); !reflect.DeepEqual(lines, []string{"Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"}) {
		t.Fatalf("AIAttributionLines = %q", lines)
	}
	clean := "fix: b\n\nSigned-off-by: octo <123+octo@users.noreply.github.com>\n"
	if got, n := StripAISignoffs(clean); n != 0 || got != clean {
		t.Fatalf("a message with nothing to remove changed: %d, %q", n, got)
	}
}

// The worker git hooks, the relay's lent push and the pull request check read
// the match list from bin/lib/ai-trailers.sh. Every identity the Go lists
// name must be a tool there too, and the people must stay people.
func TestShellAITrailerListMatchesGo(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not installed")
	}
	lib, err := filepath.Abs(filepath.Join("..", "..", "..", "bin", "lib", "ai-trailers.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lib); err != nil {
		t.Skipf("%s not in this checkout: %v", lib, err)
	}

	var ids []string
	for name := range aiCoauthorNames {
		ids = append(ids, name, strings.ToUpper(name)+" <person@example.com>")
	}
	for addr := range aiCoauthorAddresses {
		ids = append(ids, "Somebody <"+addr+">")
	}
	for login := range aiCoauthorLogins {
		ids = append(ids, "Somebody <1+"+login+"@"+githubNoreplyDomain+">", "Somebody <"+login+"@"+githubNoreplyDomain+">")
	}
	ids = append(ids,
		"Claude Opus 5.5 <person@example.com>", "claude haiku 4", "Claude Fable 5 <noreply@anthropic.com>",
		"Claude Dupont <claude.dupont@example.com>", "Claude <claude@example.com>", "Claude",
		"Gemini Rossi <gemini.rossi@example.com>", "Dana Copilot <dana@example.com>",
		"Codex Smith <codex.smith@openai.com>", "Sam <sam@anthropic.com>", "Ada Goose <ada@example.com>",
		"octo <123+octo@users.noreply.github.com>", "claude <1+claude@users.noreply.github.com>",
		"Claude Opusculum <c@example.com>", "copilot fan <fan@example.com>", "")
	sort.Strings(ids)

	script := `source "$1" || exit 3
while IFS= read -r id || [[ -n "$id" ]]; do
  if ai_trailer_is_tool "$id"; then echo tool; else echo person; fi
done`
	cmd := exec.Command(bash, "-c", script, "bash", lib)
	cmd.Stdin = strings.NewReader(strings.Join(ids, "\n") + "\n")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("running %s: %v", lib, err)
	}
	verdicts := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(verdicts) != len(ids) {
		t.Fatalf("the shell list answered %d of %d identities:\n%s", len(verdicts), len(ids), out)
	}
	for i, id := range ids {
		name, email := id, ""
		if open := strings.LastIndex(id, "<"); open >= 0 && strings.HasSuffix(id, ">") {
			name, email = id[:open], id[open+1:len(id)-1]
		}
		want := "person"
		if isAICoauthor(name, email) {
			want = "tool"
		}
		if verdicts[i] != want {
			t.Errorf("%q: bin/lib/ai-trailers.sh says %s, attribution.go says %s; keep the two lists in step", id, verdicts[i], want)
		}
	}
}
