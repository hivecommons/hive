package agent

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux"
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
