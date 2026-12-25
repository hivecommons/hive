package prosefilter

import (
	"reflect"
	"testing"
)

// TestDelegatesToCrux pins that the root-module entry point applies the
// shared crux filter rather than a copy of it.
func TestDelegatesToCrux(t *testing.T) {
	in := "a " + emDash + " b `c " + emDash + " d`"
	if got, want := Sanitize(in), "a - b `c "+emDash+" d`"; got != want {
		t.Fatalf("Sanitize = %q, want %q", got, want)
	}
	if got, want := SanitizeTitle("x "+enDash+" y"), "x - y"; got != want {
		t.Fatalf("SanitizeTitle = %q, want %q", got, want)
	}
	if !HasDash(emDash) || HasDash("-") {
		t.Fatal("HasDash wrong")
	}
	out, st := SanitizeJSON([]byte(`{"body":"a `+emDash+` b"}`), Keys{"body": Prose, "title": Title})
	if string(out) != `{"body":"a - b"}` || st.Fields != 1 {
		t.Fatalf("SanitizeJSON = %s (%+v)", out, st)
	}
}

// TestStripAIAttributionDelegates pins the root-module entry point to the
// shared crux attribution filter (hivecommons/hive#20620).
func TestStripAIAttributionDelegates(t *testing.T) {
	in := "Fix\n\nSigned-off-by: A <a@example.com>\nCo-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
	got, n := StripAIAttribution(in)
	if got != "Fix\n\nSigned-off-by: A <a@example.com>" || n != 1 {
		t.Fatalf("StripAIAttribution = %q (%d)", got, n)
	}
}

func TestIsAIAttributionLineDelegates(t *testing.T) {
	cases := []struct {
		line string
		want bool
	}{
		{"Co-authored-by: Codex <codex@openai.com>", true},
		{"Generated with Claude Code", true},
		{"Co-authored-by: Jane Doe <jane@example.com>", false},
		{"Signed-off-by: Claude <noreply@anthropic.com>", false},
	}
	for _, tc := range cases {
		if got := IsAIAttributionLine(tc.line); got != tc.want {
			t.Errorf("IsAIAttributionLine(%q) = %t, want %t", tc.line, got, tc.want)
		}
	}
}

// aiTrailerMessage is a commit message carrying a model's sign-off and
// co-author trailer next to a person's, including a person whose first name
// is a tool's name (hivecommons/hive#26730).
const aiTrailerMessage = "fix: a\n\nWhy.\n\n" +
	"Signed-off-by: Claude Code <noreply@anthropic.com>\n" +
	"Signed-off-by: Claude Dupont <claude.dupont@example.com>\n" +
	"Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>\n" +
	"Co-authored-by: Jane Doe <jane@example.com>\n"

// TestIsAISignoffLineDelegates pins the root-module predicate to the crux
// one: a tool's sign-off matches, a person's never does, and a co-author
// trailer belongs to the other rule.
func TestIsAISignoffLineDelegates(t *testing.T) {
	cases := []struct {
		line string
		want bool
	}{
		{"Signed-off-by: Claude Code <noreply@anthropic.com>", true},
		{"  signed-OFF-by:  Codex <codex@openai.com>", true},
		{"Signed-off-by: Claude Dupont <claude.dupont@example.com>", false},
		{"Signed-off-by: octo <123+octo@users.noreply.github.com>", false},
		{"Co-authored-by: Claude Code <noreply@anthropic.com>", false},
		{"Signed off by Claude Code in spirit", false},
	}
	for _, tc := range cases {
		if got := IsAISignoffLine(tc.line); got != tc.want {
			t.Errorf("IsAISignoffLine(%q) = %t, want %t", tc.line, got, tc.want)
		}
	}
}

// TestStripAISignoffsDelegates pins that only the model's sign-off leaves the
// message, that the count and the reported lines agree with what was removed,
// and that the co-author trailers are left for the attribution rule.
func TestStripAISignoffsDelegates(t *testing.T) {
	wantLines := []string{"Signed-off-by: Claude Code <noreply@anthropic.com>"}
	if got := AISignoffLines(aiTrailerMessage); !reflect.DeepEqual(got, wantLines) {
		t.Fatalf("AISignoffLines = %q, want %q", got, wantLines)
	}
	got, n := StripAISignoffs(aiTrailerMessage)
	want := "fix: a\n\nWhy.\n\n" +
		"Signed-off-by: Claude Dupont <claude.dupont@example.com>\n" +
		"Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>\n" +
		"Co-authored-by: Jane Doe <jane@example.com>\n"
	if got != want || n != len(wantLines) {
		t.Fatalf("StripAISignoffs = %q (%d), want %q (%d)", got, n, want, len(wantLines))
	}
	if again, n := StripAISignoffs(got); again != got || n != 0 {
		t.Fatalf("a second pass changed the message: %q (%d)", again, n)
	}
	if lines := AISignoffLines(got); len(lines) != 0 {
		t.Fatalf("AISignoffLines after the strip = %q, want none", lines)
	}
}

// TestAIAttributionLinesDelegates pins that the reported lines are exactly the
// ones StripAIAttribution removes: the model's co-author trailer, never a
// sign-off and never a person's co-author trailer.
func TestAIAttributionLinesDelegates(t *testing.T) {
	wantLines := []string{"Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"}
	if got := AIAttributionLines(aiTrailerMessage); !reflect.DeepEqual(got, wantLines) {
		t.Fatalf("AIAttributionLines = %q, want %q", got, wantLines)
	}
	stripped, n := StripAIAttribution(aiTrailerMessage)
	if n != len(wantLines) {
		t.Fatalf("StripAIAttribution removed %d lines, AIAttributionLines reported %d", n, len(wantLines))
	}
	if lines := AIAttributionLines(stripped); len(lines) != 0 {
		t.Fatalf("AIAttributionLines after the strip = %q, want none", lines)
	}
	if lines := AIAttributionLines("fix: a\n\nSigned-off-by: A <a@example.com>\n"); len(lines) != 0 {
		t.Fatalf("AIAttributionLines on a clean message = %q, want none", lines)
	}
}

func TestNeutralizeSlashCommandsDelegates(t *testing.T) {
	in := "Summary\n/approve\n/var/run/x is missing"
	want := "Summary\n\\/approve\n/var/run/x is missing"
	if got := NeutralizeSlashCommands(in); got != want {
		t.Fatalf("NeutralizeSlashCommands(%q) = %q, want %q", in, got, want)
	}
}

func TestStripAgentAttributionHonoursTheSwitch(t *testing.T) {
	in := "Summary\n\n🤖 Generated with [Claude Code](https://claude.com/claude-code)"
	t.Setenv("HIVE_AGENT_AI_ATTRIBUTION_FILTER", "")
	if got := StripAgentAttribution(in); got != "Summary" {
		t.Fatalf("StripAgentAttribution = %q, want the footer gone", got)
	}
	t.Setenv("HIVE_AGENT_AI_ATTRIBUTION_FILTER", "false")
	if got := StripAgentAttribution(in); got != in {
		t.Fatalf("switch off must leave the text alone, got %q", got)
	}
}
