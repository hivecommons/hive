package hivectl

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
)

// The relay has no interactive support for openhands, so a container started
// without CONTRIBUTOR_MODE must run it headless.
func TestPrepareRelayLaunchRunsOpenHandsHeadless(t *testing.T) {
	h := newRelayLaunchHarness(t, "openhands")
	t.Setenv("CONTRIBUTOR_MODE", "")
	plan, err := prepareRelayLaunch(context.Background(), RelayLaunchConfig{
		Name: "acme-relay", Root: h.store, Instance: h.store.InstanceStore("acme-relay"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := plan.env.value("CONTRIBUTOR_MODE"); got != "headless" {
		t.Fatalf("CONTRIBUTOR_MODE = %q, want headless: openhands runs headless only", got)
	}
}

// The container's entrypoint makes the same choice for the Justfile launcher,
// which passes no mode. The test runs the entrypoint's own lines.
func TestContributorAgentRunsOpenHandsHeadless(t *testing.T) {
	script, err := os.ReadFile(filepath.Join("..", "..", "..", "bin", "contributor-agent.sh"))
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`(?s)\nCONTRIBUTOR_MODE="\$\{CONTRIBUTOR_MODE:-interactive\}"\n.*?\nexport CONTRIBUTOR_MODE\n`).Find(script)
	if block == nil {
		t.Fatal("contributor-agent.sh no longer has its CONTRIBUTOR_MODE block")
	}
	for backend, want := range map[string]string{"openhands": "headless", "opencode": "headless", "claude": "interactive"} {
		cmd := exec.Command("bash", "-c", string(block)+`printf %s "$CONTRIBUTOR_MODE"`)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "AGENT_BACKEND=" + backend}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", backend, err, out)
		}
		if string(out) != want {
			t.Errorf("%s runs in %q mode, want %s", backend, out, want)
		}
	}
}

// The Justfile launcher (`just contribute-hive openhands`) passes no mode, so
// it must export headless itself: the host side has to agree with the
// entrypoint, or it offers a `tmux attach` to a container with no session and
// takes the interactive krun branch. The test runs the launcher's own lines.
func TestContributeHiveRunsOpenHandsHeadless(t *testing.T) {
	justfile, err := os.ReadFile(filepath.Join("..", "..", "..", "Justfile"))
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`(?s)\n    if \[\[ "\$BACKEND" == "opencode".*?\n      export CONTRIBUTOR_MODE=headless\n    fi\n`).Find(justfile)
	if block == nil {
		t.Fatal("Justfile no longer exports CONTRIBUTOR_MODE=headless for its headless-only backends")
	}
	for backend, want := range map[string]string{"openhands": "headless", "opencode": "headless", "claude": "interactive"} {
		cmd := exec.Command("bash", "-c", string(block)+`printf %s "${CONTRIBUTOR_MODE:-interactive}"`)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "BACKEND=" + backend}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", backend, err, out)
		}
		if string(out) != want {
			t.Errorf("%s runs in %q mode, want %s", backend, out, want)
		}
	}
}
