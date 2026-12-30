package policies

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A finished draft owes its results section and "ready for review". Neither
// needs a push, but a worker that may not push knew only not_writable, and that
// report parks the pull request for everybody (hivecommons/hive#27582).
func TestScannerWorkerFinishesADraftWithoutAPush(t *testing.T) {
	const rule = "A finished draft needs no push"
	const script = `set -euo pipefail
eval "$(sed -n "/^build_prompt() {/,/^}/p" "$1")"
ROLE=scanner POLICY=policy.md OUTCOME_FILE=outcome
ADJUDICATION_SOURCE=adjudication_queue YOUR_TURN_SOURCE=your_turn CI_SOURCE=ci_queue REVIEW_SOURCE=review_queue TURN_SOURCE=cadence
build_prompt acme/widget 8 "a title" "" scanner rework_author_owned`
	worker := filepath.Join("..", "..", "..", "bin", "scanner-worker.sh")
	out, err := exec.Command("bash", "-c", script, "bash", worker).CombinedOutput()
	if err != nil {
		t.Fatalf("build_prompt: %v\n%s", err, out)
	}
	prompt := strings.Join(strings.Fields(string(out)), " ")
	for _, want := range []string{rule, "Then write not_writable and a short sentence", "pull request: write not_writable and a short sentence"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the worker's prompt does not say %q", want)
		}
	}
	// Only the hive's or the worker's own draft; never one a person holds.
	limits := []string{"another author's draft", "sentinel-alert", "needs-human", "hive:draft-first", "hive:factcheck"}
	for _, want := range limits {
		if !strings.Contains(prompt, want) {
			t.Errorf("the worker's prompt does not name the limit %q", want)
		}
	}
	if strings.Contains(prompt, "command not found") {
		t.Error("the prompt text is run as a shell command")
	}
	for _, path := range []string{filepath.Join(policySourceDir, "scanner.md"), filepath.Join("defaults", "scanner.md")} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if !strings.Contains(string(data), rule) {
			t.Errorf("%s does not say %q", path, rule)
		}
		for _, want := range limits {
			if !strings.Contains(string(data), want) {
				t.Errorf("%s does not name the limit %q", path, want)
			}
		}
	}
}
