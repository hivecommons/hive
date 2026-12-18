package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// hivecommons/hive#24445, T2 criterion 4 (honest credential detection):
// `bob --version` exits 0 with no key at all, so detect_cli must not answer
// OK on the bare version probe. The bob case probes the credential the
// entrypoint itself requires (BOB_API_KEY, or the 1.x BOBSHELL_API_KEY
// alias that backend_bob_prepare_env fills in both directions), the same
// discipline as the openhands, muse and qwen cases. These tests run the
// PRODUCTION detect_cli from bin/contributor-agent.sh against a stub bob
// binary, the same shell-out approach as contribute_local_mode_backend_
// matrix_test.go uses for backends.conf.

// detectCliSource extracts the detect_cli function body from
// bin/contributor-agent.sh so the test always exercises the real probe
// rather than a restatement of it.
func detectCliSource(t *testing.T) string {
	t.Helper()
	src := fileSource(t, "bin/contributor-agent.sh")
	start := strings.Index(src, "detect_cli() {")
	if start < 0 {
		t.Fatal("detect_cli() not found in bin/contributor-agent.sh")
	}
	end := strings.Index(src[start:], "\n}\n")
	if end < 0 {
		t.Fatal("end of detect_cli() not found in bin/contributor-agent.sh")
	}
	return src[start : start+end+3]
}

// runDetectCliBob runs the production detect_cli for backend bob with a
// stubbed bob binary on PATH and the given extra environment, and returns
// its answer (OK / NOT_AUTHED). The bob credential variables are never
// inherited from the test process, so each case controls them exactly.
func runDetectCliBob(t *testing.T, extraEnv ...string) string {
	t.Helper()
	dir := t.TempDir()
	stub := filepath.Join(dir, "bob")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write bob stub: %v", err)
	}
	script := "source ../../../config/backends.conf\n" + detectCliSource(t) + "\ndetect_cli bob\n"
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = append([]string{
		"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + dir,
	}, extraEnv...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("running detect_cli bob: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// TestDetectCliBobRefusesBareVersionProbe pins the fix itself: a present
// binary with no credential answers NOT_AUTHED, because `bob --version`
// proves nothing about authentication.
func TestDetectCliBobRefusesBareVersionProbe(t *testing.T) {
	if got := runDetectCliBob(t); got != "NOT_AUTHED" {
		t.Fatalf("detect_cli bob with no credential = %q, want NOT_AUTHED (the version probe alone must not answer OK, #24445 criterion 4)", got)
	}
}

// TestDetectCliBobAcceptsTheEnvCredential covers both key names: the 2.x
// BOB_API_KEY and the 1.x BOBSHELL_API_KEY alias.
func TestDetectCliBobAcceptsTheEnvCredential(t *testing.T) {
	if got := runDetectCliBob(t, "BOB_API_KEY=test-key"); got != "OK" {
		t.Fatalf("detect_cli bob with BOB_API_KEY = %q, want OK", got)
	}
	if got := runDetectCliBob(t, "BOBSHELL_API_KEY=test-key"); got != "OK" {
		t.Fatalf("detect_cli bob with BOBSHELL_API_KEY = %q, want OK", got)
	}
}
