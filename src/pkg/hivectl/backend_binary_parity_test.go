package hivectl

import (
	"errors"
	"os"
	"os/exec"
	"testing"

	"github.com/hivecommons/hive/internal/testutil"
)

// BackendBinary is the checkout-free copy of backend_binary in
// config/backends.conf. Both must name the same executable for every backend.
func TestBackendBinaryMatchesBackendsConf(t *testing.T) {
	const conf = "../../../config/backends.conf"
	if _, err := os.Stat(conf); err != nil {
		testutil.SkipfUnlessRequired(t, "backends.conf not reachable from the test working directory: %v", err)
	}
	for _, backend := range KnownBackends {
		out, err := exec.Command("bash", "-c", `source "$1" && printf '%s' "$(backend_binary "$2")"`, "bash", conf, backend).Output()
		if err != nil {
			t.Fatalf("backend_binary %s: %v", backend, err)
		}
		if got, want := BackendBinary(backend), string(out); got != want {
			t.Errorf("BackendBinary(%q) = %q, but config/backends.conf runs %q", backend, got, want)
		}
	}
}

// litellm runs Claude Code, so a machine with only claude installed can use it.
func TestCheckBackendFindsClaudeForLiteLLM(t *testing.T) {
	store := NewProfileStore(t.TempDir())
	onlyClaude := func(bin string) (string, error) {
		if bin == "claude" {
			return "/usr/bin/claude", nil
		}
		return "", errors.New("not found")
	}
	res, err := store.CheckBackend("litellm", true, onlyClaude)
	if err != nil || !res.Found || !res.Recorded || res.Path != "/usr/bin/claude" {
		t.Errorf("found = %t, recorded = %t, path = %q, err = %v; want claude found and litellm recorded", res.Found, res.Recorded, res.Path, err)
	}
}
