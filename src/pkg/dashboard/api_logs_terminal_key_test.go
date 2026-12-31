package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/logread"
	"github.com/hivecommons/hive/pkg/terminalassert"
)

// TestLogSecretSources_RedactLane3FallbackTerminalKey pins the #29168
// redaction gap: the log secret-scrubber must redact the LIVE terminal signing
// key — the same value setTerminalAssertionCookie mints the
// hive_terminal_assertion cookie with — on EVERY lane the resolver has,
// including the lane-3 persisted fallback a standalone, non-hub-provisioned
// spoke resolves (#6489).
//
// Before the fix this failed red: logSecretSources resolved the key through
// the old two-lane hub/spoke copy (spoke.TerminalSigningKey), which returns ""
// exactly on that deployment shape, so the live mint key was NOT redacted from
// readable logs on the very spokes lane 3 exists for — including any
// deployment where the entrypoint's eager HIVE_TERMINAL_KEY export failed
// (e.g. a read-only /data).
func TestLogSecretSources_RedactLane3FallbackTerminalKey(t *testing.T) {
	s := logTestServer(t, t.TempDir())
	// Empty every hub lane: no HIVE_TERMINAL_KEY, and no HIVE_HUB_SECRET+HIVE_ID
	// pair for the self-derive lane — the resolver must fall through to the
	// leaf's lane-3 persisted per-instance key.
	t.Setenv(terminalassert.EnvTerminalKey, "")
	t.Setenv("HIVE_HUB_SECRET", "")
	t.Setenv("HIVE_ID", "")
	t.Setenv(terminalassert.EnvFallbackKeyDir, t.TempDir())

	// The mint key (setTerminalAssertionCookie resolves terminalassert.SigningKey)
	// must be the same value the scrubber resolves, and it must actually scrub it.
	mintKey := terminalassert.SigningKey()
	if mintKey == "" {
		t.Fatal("lane-3 fallback key did not resolve; test setup is wrong")
	}

	scrubber := logread.NewSecretScrubber(logread.CollectSecretValues(s.logSecretSources()))
	line := "minted terminal assertion cookie with signing key " + mintKey
	scrubbed, n := scrubber.Replace(line)
	if n == 0 || strings.Contains(scrubbed, mintKey) {
		t.Fatalf("the live terminal signing key survived log scrubbing on a standalone spoke: %q", scrubbed)
	}
}
