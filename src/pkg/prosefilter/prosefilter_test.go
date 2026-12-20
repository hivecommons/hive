package prosefilter

import "testing"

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
