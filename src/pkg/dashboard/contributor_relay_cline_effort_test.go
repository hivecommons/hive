package dashboard

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/hivecommons/hive/internal/testutil"
	"github.com/hivecommons/hive/pkg/config"
)

// TestRelayClineEffortIsOneTheRunnerTakes runs the relay's own
// buildHeadlessArgv for every effort a relay may record. cline-turn ends the
// task on a --thinking value it does not know, so the relay may only pass one
// that config.ReasoningEffortsByBackend lists for cline.
func TestRelayClineEffortIsOneTheRunnerTakes(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		testutil.SkipfUnlessRequired(t, "node unavailable: the relay code was not run")
	}
	relay := fileSource(t, "bin/contributor-relay.js")
	script := "const BACKEND = 'cline', MODEL = 'openrouter/x', detectedEffort = '';\n" +
		"const HEADLESS_BACKENDS = { cline: {} };\n" +
		"const REASONING_EFFORT = process.argv[1];\n" +
		jsFunc(t, relay, "requestedReasoningEffort") + "\n" +
		jsFunc(t, relay, "buildHeadlessArgv") + "\n" +
		"console.log(buildHeadlessArgv('p').args.join(' '));\n"
	for _, effort := range []string{"", "none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"} {
		out, err := exec.Command(node, "-e", script, effort).CombinedOutput()
		if err != nil {
			t.Fatalf("effort %q: %v\n%s", effort, err, out)
		}
		want := "cline-turn --model openrouter/x"
		if config.ValidEffort("cline", effort) {
			want += " --thinking " + effort
		}
		if got := strings.TrimSpace(string(out)); got != want {
			t.Errorf("effort %q: relay runs %q, want %q", effort, got, want)
		}
	}
}
