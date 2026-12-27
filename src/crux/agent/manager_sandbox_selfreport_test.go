package agent

import (
	"errors"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/relaystats"
)

func TestClassifySandboxFailure(t *testing.T) {
	cases := []struct {
		name, err string
		timedOut  bool
		want      string
	}{
		{"timed out kick", "kick timed out", true, crux.ClassSandboxJobDeadlineExceeded},
		{"job deadline in verify", "verify failed (1/2): sh -c 'pytest': kubejob: job hive-x failed: DeadlineExceeded", false, crux.ClassSandboxJobDeadlineExceeded},
		{"verify exit", "verify failed (2/2): sh -c 'pytest' (exit 1)", false, crux.ClassSandboxVerifyFailed},
		{"verify test failures", "verify failed (2/2): sh -c 'pytest': kubejob: BackoffLimitExceeded\n=== short test summary info ===\nFAILED tests/test_x.py::test_a\n3 failed, 120 passed", false, ""},
		{"agent reported failure", "agent report status=failed", false, ""},
		// hivecommons/hive#26710: the clone-token mint has its own short
		// bound and runs before any Job exists, so its deadline is the GitHub
		// host not answering — a forge-reachability fault, not a Job
		// terminated at its deadline.
		{"clone token mint deadline", "minting clone token: creating scoped token for tier contributor: context deadline exceeded", false, crux.ClassForgeUnreachable},
		{"clone token mint deadline compact", "minting clone token: creating scoped token for tier contributor: POST https://api.github.com/app/installations/1/access_tokens: context DeadlineExceeded", false, crux.ClassForgeUnreachable},
		// A mint refused by GitHub (permissions, installation) is a different
		// fault and stays unclassified, exactly as before.
		{"clone token mint refused", "minting clone token: creating scoped token for tier contributor: 403 Forbidden", false, ""},
		// A genuine run deadline wins even if the joined text names a mint.
		{"timed out with mint text", "sandbox kick timed out after 30m0s in phase \"running agent\"; minting clone token: context deadline exceeded", true, crux.ClassSandboxJobDeadlineExceeded},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			class, msg := classifySandboxFailure(tc.err, tc.timedOut)
			if class != tc.want {
				t.Fatalf("class = %q, want %q", class, tc.want)
			}
			if (class == "") != (msg == "") {
				t.Fatalf("message %q does not match class %q", msg, class)
			}
		})
	}
}

// TestClassifySandboxFailureMintMessageStable pins the forge-unreachable
// message: it feeds the report fingerprint, so every hive hitting the same
// mint deadline must file under one issue, and it must carry a
// ClassForgeUnreachable keyword so the join-first issue search finds it.
func TestClassifySandboxFailureMintMessageStable(t *testing.T) {
	class, msg := classifySandboxFailure("minting clone token: creating scoped token for tier contributor: context deadline exceeded", false)
	if class != crux.ClassForgeUnreachable {
		t.Fatalf("class = %q, want %q", class, crux.ClassForgeUnreachable)
	}
	// The keyword is pinned on the consumer side by
	// pkg/fleetreport TestForgeUnreachableKeywordMatchesSandboxMintMessage;
	// crux may not import pkg/fleetreport (the Crux outbound ratchet).
	if !strings.Contains(strings.ToLower(msg), forgeUnreachableMessageKeyword) {
		t.Fatalf("message %q lacks keyword %q", msg, forgeUnreachableMessageKeyword)
	}
}

const forgeUnreachableMessageKeyword = "github host unreachable"

// TestAuditSandboxFailedForgeKeyPrefixStable pins the condition key a failed
// sandbox kick observes for a clone-token mint deadline:
// "forge_unreachable|repo|phase" (empty phase — the mint fails before any
// timeout phase exists). pkg/fleetreport scopes the class's idle clear, which
// keeps a single such blip from being filed as a sustained outage an hour
// later (hivecommons/hive#27365), to exactly that prefix
// (TestForgeUnreachableIdleClearPrefixMatchesSandboxKey); crux may not import
// pkg/fleetreport, so the key half of the contract is pinned here.
func TestAuditSandboxFailedForgeKeyPrefixStable(t *testing.T) {
	relaystats.Reset()
	t.Cleanup(relaystats.Reset)
	t.Setenv("HIVE_WORK_DIR", t.TempDir())
	m := NewManager(map[string]config.AgentConfig{
		"worker": makeAgentConfig("claude", "sonnet"),
	}, discardLogger(), ProjectContext{})
	rec := recordConditions(t, m)
	m.auditSandboxFailed("worker", errors.New("minting clone token: creating scoped token for tier reviewer: context deadline exceeded"), false, "", "torch-spyre/spyre-inference")
	obs := rec.observations(crux.ClassForgeUnreachable)
	if len(obs) != 1 {
		t.Fatalf("forge_unreachable observations = %+v, want one", obs)
	}
	if !strings.HasPrefix(obs[0].Key, "forge_unreachable|") {
		t.Fatalf("key %q lacks the prefix fleetreport's idle clear is scoped to", obs[0].Key)
	}
	if obs[0].Key != "forge_unreachable|torch-spyre/spyre-inference|" {
		t.Fatalf("key = %q, want class|repo|phase with an empty phase for a mint failure", obs[0].Key)
	}
}

func TestSandboxFailureDiagnosticsCarriesRelayCountsAndBoundsTail(t *testing.T) {
	relaystats.Reset()
	t.Cleanup(relaystats.Reset)
	relaystats.Record(407, "proxy authentication required")
	out := sandboxFailureDiagnostics(strings.Repeat("x", 2*sandboxFailureTailMax))
	if !strings.Contains(out, "407=1") {
		t.Fatalf("diagnostics lack the relay counts: %q", out)
	}
	if len(out) > sandboxFailureTailMax+400 {
		t.Fatalf("diagnostics not bounded: %d bytes", len(out))
	}
}
