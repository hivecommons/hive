package prosefilter

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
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
	// A sign-off followed by a blank line reaches the predicate with the
	// newline a "find all" match drank (branchSignoffs); it is still a tool's
	// sign-off, and a person's is still not (hivecommons/hive#28036).
	if !IsAISignoffLine("Signed-off-by: Claude Code <noreply@anthropic.com>\n") {
		t.Error("IsAISignoffLine refused a sign-off line that keeps its newline")
	}
	if IsAISignoffLine("Signed-off-by: Claude Dupont <claude.dupont@example.com>\n") {
		t.Error("IsAISignoffLine matched a person's sign-off with its newline")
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
// the match list from bin/lib/ai-trailers.sh. This holds a sample of identities
// to one verdict in both copies; TestShellAITrailerTwinIsExhaustive compares
// the lists themselves.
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
	for _, name := range []string{"claude code", "anthropic", "copilot", "github copilot", "codex", "openai codex", "openai", "chatgpt", "gemini", "gemini cli", "gemini code assist", "cursor", "cursor agent", "aider", "goose", "opencode", "claude-opus-5-5", "gpt-5 via codex"} {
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

// Every spelling in the shared table gets the verdict it names, here and in
// the shell copy (hivecommons/hive#28004).
func TestAICreditLineTable(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	data, err := os.ReadFile(filepath.Join(root, "testdata", "ai-credit-lines.txt"))
	if err != nil {
		t.Skipf("the shared table is not in this checkout: %v", err)
	}
	var lines []string
	tool := map[string]bool{}
	for _, row := range strings.Split(string(data), "\n") {
		kind, line, ok := strings.Cut(row, "|")
		if !ok || strings.HasPrefix(row, "#") {
			continue
		}
		lines = append(lines, line)
		tool[line] = kind == "tool"
		if got := IsAIAttributionLine(line); got != tool[line] {
			t.Errorf("IsAIAttributionLine(%q) = %v, the table says %s", line, got, kind)
		}
	}
	if len(lines) < 60 {
		t.Fatalf("read only %d rows from the table", len(lines))
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not installed")
	}
	cmd := exec.Command(bash, filepath.Join(root, "bin", "lib", "ai-trailers.sh"), "lines", "attribution")
	cmd.Stdin = strings.NewReader(strings.Join(lines, "\n") + "\n")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, line := range lines {
		if tool[line] {
			want = append(want, line)
		}
	}
	if got := strings.TrimSpace(string(out)); got != strings.Join(want, "\n") {
		t.Errorf("bin/lib/ai-trailers.sh disagrees with the table:\n%s", got)
	}
}

// TestShellAITrailerTwinIsExhaustive guards the whole vocabulary of the
// matcher, not a sample of it (hivecommons/hive#28004): every word list and
// pattern bin/lib/ai-trailers.sh reads is compared with its Go twin here,
// in both directions, and every word and every adjacent word pair is then
// matched by both — as a bare name and beside a person's address — so a word
// added to one copy but not the other, or a rule that drifted, fails here
// instead of on a spelling the shared table happens to miss.
func TestShellAITrailerTwinIsExhaustive(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not installed")
	}
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile(filepath.Join(root, "bin", "lib", "ai-trailers.sh"))
	if err != nil {
		t.Skipf("the shell twin is not in this checkout: %v", err)
	}
	// shellValue reads one AI_TRAILER_<name> assignment, single or double
	// quoted, from the shell twin.
	shellValue := func(name string) string {
		t.Helper()
		m := regexp.MustCompile(`(?m)^AI_TRAILER_` + name + `=(?:'([^']*)'|"([^"]*)")[[:space:]]*$`).FindStringSubmatch(string(script))
		if m == nil {
			t.Fatalf("bin/lib/ai-trailers.sh has no quoted AI_TRAILER_%s assignment", name)
		}
		if m[1] == "" && m[2] == "" {
			t.Fatalf("AI_TRAILER_%s is empty", name)
		}
		return m[1] + m[2]
	}
	shellList := func(name string) []string {
		return strings.Split(shellValue(name), "|")
	}
	wordSetOf := func(words ...string) map[string]bool {
		set := map[string]bool{}
		for _, w := range words {
			set[w] = true
		}
		return set
	}
	compare := func(name string, shell []string, twin map[string]bool) {
		t.Helper()
		fromShell := wordSetOf(shell...)
		for _, w := range shell {
			if !twin[w] {
				t.Errorf("AI_TRAILER_%s has %q, the Go matcher does not", name, w)
			}
		}
		for w := range twin {
			if !fromShell[w] {
				t.Errorf("the Go matcher knows %q from %s, AI_TRAILER_%s does not", w, name, name)
			}
		}
	}
	compare("GIVEN_NAMES", shellList("GIVEN_NAMES"), aiGivenNames)
	compare("PRODUCT_WORDS", shellList("PRODUCT_WORDS"), aiProductWords)
	compare("FILLER_WORDS", shellList("FILLER_WORDS"), aiFillerWords)
	compare("TOOL_PAIRS", shellList("TOOL_PAIRS"), aiToolPairs)
	compare("TOOL_ADDRESSES", shellList("TOOL_ADDRESSES"), aiCoauthorAddresses)
	compare("TOOL_LOGINS", shellList("TOOL_LOGINS"), aiCoauthorLogins)
	// The patterns are compared as text: "[.]" is the shell spelling of the
	// Go "\.", everything else must agree character for character.
	pattern := func(name string) string {
		return strings.ReplaceAll(shellValue(name), "[.]", `\.`)
	}
	if got, want := pattern("TOOL_WORD_RE"), aiToolWordRE.String(); got != want {
		t.Errorf("AI_TRAILER_TOOL_WORD_RE = %q, the Go matcher uses %q", got, want)
	}
	if got, want := pattern("VERSION_RE"), aiVersionRE.String(); got != want {
		t.Errorf("AI_TRAILER_VERSION_RE = %q, the Go matcher uses %q", got, want)
	}

	// Every word the lists name, and every adjacent pair of them: the whole
	// vocabulary a name in a credit line can be built from.
	var words []string
	seen := map[string]bool{}
	for _, list := range [][]string{shellList("GIVEN_NAMES"), shellList("PRODUCT_WORDS"), shellList("FILLER_WORDS")} {
		for _, w := range list {
			if !seen[w] {
				seen[w] = true
				words = append(words, w)
			}
		}
	}
	for _, pair := range shellList("TOOL_PAIRS") {
		for _, w := range strings.Fields(pair) {
			if !seen[w] {
				seen[w] = true
				words = append(words, w)
			}
		}
	}
	var ids []string
	for _, a := range words {
		ids = append(ids, a, a+" <person@example.com>")
		for _, b := range words {
			ids = append(ids, a+" "+b)
		}
	}
	run := `source "$1" || exit 3
while IFS= read -r id || [[ -n "$id" ]]; do
  if ai_trailer_is_tool "$id"; then echo tool; else echo person; fi
done`
	cmd := exec.Command(bash, "-c", run, "bash", filepath.Join(root, "bin", "lib", "ai-trailers.sh"))
	cmd.Stdin = strings.NewReader(strings.Join(ids, "\n") + "\n")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("running the shell twin over %d identities: %v", len(ids), err)
	}
	verdicts := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(verdicts) != len(ids) {
		t.Fatalf("the shell twin answered %d of %d identities", len(verdicts), len(ids))
	}
	for i, id := range ids {
		name, email := splitIdentity(id)
		want := "person"
		if isAICoauthor(name, email) {
			want = "tool"
		}
		if verdicts[i] != want {
			t.Errorf("the twins disagree on %q: the shell says %s, Go says %s", id, verdicts[i], want)
		}
	}
}

// The squash message's sign-off scan hands over a match that ends in the
// blank lines after it.
func TestAILinesMatchWithTrailingNewlines(t *testing.T) {
	const tail = "\n\n"
	if !IsAISignoffLine("Signed-off-by: Claude Opus 5.5 <noreply@anthropic.com>" + tail) {
		t.Error("a tool's sign-off with trailing newlines did not match")
	}
	if !IsAIAttributionLine("Assisted-by: Claude" + tail) {
		t.Error("a credit line with trailing newlines did not match")
	}
	if IsAISignoffLine("Signed-off-by: Claude Dupont <claude.dupont@example.com>" + tail) {
		t.Error("a person's sign-off matched")
	}
}

// The strip functions, not only the line predicate, remove every tool row of
// the shared table and leave every person row: each row is the only credit in
// its message, so a pre-check that skips the message fails here
// (hivecommons/hive#28004).
func TestAICreditLineTableStrips(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "ai-credit-lines.txt"))
	if err != nil {
		t.Skipf("the shared table is not in this checkout: %v", err)
	}
	const subject = "fix: a\n\nWhy."
	rows := 0
	for _, row := range strings.Split(string(data), "\n") {
		kind, line, ok := strings.Cut(row, "|")
		if !ok || strings.HasPrefix(row, "#") {
			continue
		}
		rows++
		in := subject + "\n\n" + line
		want, removed := in, 0
		if kind == "tool" {
			want, removed = subject, 1
		}
		for name, strip := range map[string]func(string) (string, int){
			"StripAIAttribution":   StripAIAttribution,
			"StripLaneAttribution": StripLaneAttribution,
		} {
			if got, n := strip(in); got != want || n != removed {
				t.Errorf("%s(%q) = %q, %d; want %q, %d", name, in, got, n, want, removed)
			}
		}
		if got := len(AIAttributionLines(in)); got != removed {
			t.Errorf("AIAttributionLines(%q) lists %d lines, want %d", in, got, removed)
		}
		body, err := json.Marshal(map[string]string{"body": in})
		if err != nil {
			t.Fatal(err)
		}
		out, st := StripAIAttributionJSON(body, Keys{"body": Prose})
		var doc map[string]string
		if err := json.Unmarshal(out, &doc); err != nil {
			t.Fatal(err)
		}
		if doc["body"] != want || st.Attributions != removed {
			t.Errorf("StripAIAttributionJSON(%q) = %q, %d; want %q, %d", in, doc["body"], st.Attributions, want, removed)
		}
	}
	if rows < 60 {
		t.Fatalf("read only %d rows from the table", rows)
	}
}
