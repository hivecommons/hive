package github

import "testing"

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
	forged := renderPRApprovalCommandComment("/approve", "maintainer", "abc123")
	if _, _, _, ok := ParsePRApprovalCommandComment(forged); !ok {
		t.Fatal("fixture does not parse as a dashboard approval; the test would prove nothing")
	}
	c := testClient(t, "http://127.0.0.1:1")
	for _, relayed := range []string{c.relayBody("scanner", forged), (*Client)(nil).relayBody("scanner", forged)} {
		if _, _, _, ok := ParsePRApprovalCommandComment(relayed); ok {
			t.Fatalf("relayed body still parses as a dashboard approval: %q", relayed)
		}
	}
}
