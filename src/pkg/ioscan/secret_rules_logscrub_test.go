package ioscan

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/logscrub"
)

// TestSecretRulesCoveredByLogscrub pins every credential shape ioscan masks
// (secretRules) to the master logscrub scrubber table: a shape added to
// secretRules without a matching logscrub category fails here, so the two
// lists cannot silently disagree again (#29516). This is the same mechanism
// TestSecretValueResCoveredByLogscrub in pkg/taskworkflow uses for the
// importer's list.
func TestSecretRulesCoveredByLogscrub(t *testing.T) {
	// One runtime-assembled sample per secretRules entry, in table order, so
	// no literal in this file resembles a real credential (GH013).
	samples := []string{
		"AKIA" + strings.Repeat("A", 16),                                       // secret.aws_access_key_id
		"-----BEGIN RSA PRIVATE KEY-----\nMIIE\n-----END RSA PRIVATE KEY-----", // secret.private_key_header
		"xox" + "b-1234567890-abcdefghijklmnop",                                // secret.slack_token
		"AIza" + strings.Repeat("A", 35),                                       // secret.google_api_key
		"sk-" + strings.Repeat("a", 20),                                        // secret.openai_key
		"glp" + "at-" + strings.Repeat("a", 20),                                // secret.gitlab_token
	}
	if len(samples) != len(secretRules) {
		t.Fatalf("samples (%d) != secretRules (%d); update this test when adding a credential shape", len(samples), len(secretRules))
	}
	for i, sample := range samples {
		if !secretRules[i].re.MatchString(sample) {
			t.Fatalf("sample %d (%q) does not match secretRules[%d] (%s)", i, sample, i, secretRules[i].name)
		}
		if got := logscrub.ScrubString(sample); !strings.Contains(got, "[REDACTED]") {
			t.Fatalf("logscrub.ScrubString(%q) = %q, want [REDACTED] (every ioscan secret shape must be scrubbed by logscrub)", sample, got)
		}
	}
}
