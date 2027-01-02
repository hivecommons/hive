package ioscan

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/logscrub"
)

// TestSecretRulesCoveredByLogscrub pins every credential shape secretRules
// masks in untrusted input to the master scrubber table: each sample must be
// redacted by logscrub.ScrubString and — outside the documented exception
// below — reported by logscrub.FindSecret, so a shape added to secretRules can
// never be silently missing from logscrub (the gap hivecommons/hive#29516
// found; the importer list got the same pin in hivecommons/hive#29369).
// Samples are assembled at runtime so no literal resembles a real credential.
func TestSecretRulesCoveredByLogscrub(t *testing.T) {
	// One sample per secretRules entry, in table order.
	samples := []string{
		// secret.aws_access_key_id
		"AKIA" + strings.Repeat("A", 16),
		// secret.private_key_header: a full block, because logscrub redacts
		// the whole PEM span rather than the header line alone.
		"-----BEGIN RSA PRIVATE KEY-----\nMIIE\n-----END RSA PRIVATE KEY-----",
		// secret.slack_token
		"xox" + "b-1234567890-abcdef",
		// secret.google_api_key
		"AIza" + strings.Repeat("A", 35),
		// secret.openai_key
		"sk-" + strings.Repeat("a", 20),
		// secret.gitlab_token
		"glp" + "at-" + strings.Repeat("a", 20),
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

	// FindSecret gates text about to leave the estate (pushbroker's outgoing
	// diff) and skips heuristic shapes by design: logscrub's api-key category
	// masks sk-… values in logs but never blocks a push on one, so the
	// openai key is the one secretRules shape it deliberately does not
	// report. Every other shape must be reported.
	findSecretExempt := map[string]bool{
		"secret.openai_key": true,
	}
	for i, sample := range samples {
		if findSecretExempt[secretRules[i].name] {
			continue
		}
		if _, found := logscrub.FindSecret(sample); !found {
			t.Fatalf("logscrub.FindSecret(%q) = false, want true (ioscan secret shape %s must be reported by logscrub)", sample, secretRules[i].name)
		}
	}
}
