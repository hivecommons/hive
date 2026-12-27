package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// openhandsSavedSetup is the file the OpenHands CLI keeps its setup in
// (AGENT_SETTINGS_PATH in openhands_cli/locations.py, CLI 1.16.0).
const openhandsSavedSetup = "agent_settings.json"

// TestDetectCliOpenHandsReadsTheSavedSetup runs the production detect_cli from
// bin/contributor-agent.sh with a stub openhands and a saved setup.
func TestDetectCliOpenHandsReadsTheSavedSetup(t *testing.T) {
	for _, tt := range []struct{ file, want string }{
		{openhandsSavedSetup, "OK"},
		{"", "NOT_AUTHED"},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "openhands"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if tt.file != "" {
			if err := os.MkdirAll(filepath.Join(dir, ".openhands"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, ".openhands", tt.file), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		script := "source ../../../config/backends.conf\n" + detectCliSource(t) + "\ndetect_cli openhands\n"
		cmd := exec.Command("bash", "-c", script)
		cmd.Env = []string{"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + dir}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("running detect_cli openhands: %v\n%s", err, out)
		}
		if got := strings.TrimSpace(string(out)); got != tt.want {
			t.Errorf("detect_cli openhands with saved file %q = %q, want %q", tt.file, got, tt.want)
		}
	}
}

// TestOpenHandsSavedSetupHasOneName keeps the launchers and the text shown to
// contributors on the file name OpenHands writes.
func TestOpenHandsSavedSetupHasOneName(t *testing.T) {
	wrong := regexp.MustCompile(`(?i)openhands.*[^_]settings\.json`)
	for _, path := range []string{
		"Justfile", "bin/contributor-agent.sh", "config/backends.conf", "docs/backend-setup.md",
		"src/docs/contributor-relay.md", "src/pkg/dashboard/contribute_landing.go",
	} {
		src := fileSource(t, path)
		for i, line := range strings.Split(src, "\n") {
			if wrong.MatchString(line) {
				t.Errorf("%s:%d names settings.json for OpenHands, want %s", path, i+1, openhandsSavedSetup)
			}
		}
		if !strings.Contains(src, openhandsSavedSetup) {
			t.Errorf("%s does not name %s", path, openhandsSavedSetup)
		}
	}
}
