package hivectl

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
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

// `just contribute-hive openhands` stages ONLY the saved setup, never the
// directory: ~/.openhands/conversations is a full JSON transcript of every
// session the contributor has run on this machine, and an --always-approve
// agent working on third-party repositories could read it (#27282) — the
// same exposure #7836 closed for ~/.claude. The test runs the launcher's
// own openhands branch.
func TestContributeHiveStagesOnlyTheOpenHandsSavedSetup(t *testing.T) {
	justfile, err := os.ReadFile(filepath.Join("..", "..", "..", "Justfile"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)\n        openhands\)\n(.*?)\n          ;;\n`).FindSubmatch(justfile)
	if m == nil {
		t.Fatal("Justfile no longer has its openhands staging branch")
	}
	home := t.TempDir()
	persist := filepath.Join(home, "oh")
	writeRelayTestFile(t, filepath.Join(persist, "agent_settings.json"), `{"llm":{"api_key":"SECRET"}}`)
	writeRelayTestFile(t, filepath.Join(persist, "conversations", "c1", "events", "event-0-abc.json"), `{"observation":"SECRET"}`)
	cliStage := t.TempDir()
	script := string(m[1]) + "\nprintf 'MOUNT=%s' \"${CLI_MOUNTS:-none}\"\n"
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "OPENHANDS_PERSISTENCE_DIR=" + persist, "CLI_STAGE=" + cliStage, "VOLSUF=:Z"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("running the Justfile openhands branch: %v\n%s", err, out)
	}
	if want := "MOUNT=-v " + cliStage + "/.openhands:/home/dev/.openhands:Z"; !strings.Contains(string(out), want) {
		t.Errorf("openhands branch output = %q, want the staged copy mounted at %q", out, want)
	}
	if got, err := os.ReadFile(filepath.Join(cliStage, ".openhands", "agent_settings.json")); err != nil || string(got) != `{"llm":{"api_key":"SECRET"}}` {
		t.Errorf("the saved setup was not staged: %v", err)
	}
	if relayFileExists(filepath.Join(cliStage, ".openhands", "conversations", "c1", "events", "event-0-abc.json")) {
		t.Errorf("conversations/ was staged into the container (#27282)")
	}
}
