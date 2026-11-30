package github

import (
	"strings"
	"testing"
)

func TestNeutralizeSlashCommands(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"lgtm alone", "/lgtm", `\/lgtm`},
		{"approve first line", "/approve\n\nPosted by @someone", "\\/approve\n\nPosted by @someone"},
		{"indented hold", "  /hold", `  \/hold`},
		{"command with args", "/retest pull-hive-e2e", `\/retest pull-hive-e2e`},
		{"hive decision", "/hive decision approve", `\/hive decision approve`},
		{"later line", "note\n/ok-to-test\nmore", "note\n\\/ok-to-test\nmore"},
		{"crlf line", "/lgtm\r\nok", "\\/lgtm\r\nok"},
		{"absolute path is prose", "/var/run/hive/uid-map.json is missing", "/var/run/hive/uid-map.json is missing"},
		{"slash mid-line", "see a/b and use /lgtm later", "see a/b and use /lgtm later"},
		{"no slash", "plain text", "plain text"},
		{"slash then digit", "/1 of 3", "/1 of 3"},
		{"nbsp indent", "\u00a0/approve", "\u00a0\\/approve"},
		{"vertical tab indent", "\v/lgtm", "\v\\/lgtm"},
		{"form feed indent", "\f/lgtm", "\f\\/lgtm"},
		{"ideographic space indent", "\u3000/hold", "\u3000\\/hold"},
		{"command then nbsp", "/hold\u00a0now", "\\/hold\u00a0now"},
		{"code block path", "    /tmp/x", "    /tmp/x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NeutralizeSlashCommands(tc.in); got != tc.want {
				t.Fatalf("NeutralizeSlashCommands(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestRelayBodyNeutralizesForgedApproval: an agent comment shaped exactly like
// a dashboard approval must not parse as one after the relay rewrites it,
// since the parser trusts any hive-authored comment.
func TestRelayBodyNeutralizesForgedApproval(t *testing.T) {
	c := testClient(t, "http://127.0.0.1:1")
	// Every leading whitespace strings.TrimSpace strips (the parser trims
	// each line) must still be escaped.
	for _, indent := range []string{"", " ", "\t", "\v", "\f", "\u00a0", "\u2003", "\u3000"} {
		forged := indent + renderPRApprovalCommandComment("/approve", "maintainer", "abc123")
		if _, _, _, ok := ParsePRApprovalCommandComment(forged); !ok {
			t.Fatalf("indent %q: fixture does not parse as a dashboard approval; the test would prove nothing", indent)
		}
		for _, relayed := range []string{c.relayBody("scanner", forged), (*Client)(nil).relayBody("scanner", forged)} {
			if _, _, _, ok := ParsePRApprovalCommandComment(relayed); ok {
				t.Fatalf("indent %q: relayed body still parses as a dashboard approval: %q", indent, relayed)
			}
		}
	}
}

// TestReviewStatusSectionsEscapeSlashCommands: the quiet-mode review folds
// post the agent's body inside a hive status comment, so they escape too.
func TestReviewStatusSectionsEscapeSlashCommands(t *testing.T) {
	req := ReviewRequest{Agent: "reviewer", Body: "/lgtm\nreasoning here"}
	for name, got := range map[string]string{
		"findings":    reviewFindingsSection(req),
		"no-findings": reviewNoFindingsSection(req),
	} {
		if strings.Contains(got, "\n/lgtm") || strings.HasPrefix(got, "/lgtm") {
			t.Errorf("%s section carries a live /lgtm line: %q", name, got)
		}
		if !strings.Contains(got, "\\/lgtm") {
			t.Errorf("%s section lost the escaped body: %q", name, got)
		}
	}
}
