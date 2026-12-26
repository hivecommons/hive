package hivectl

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// The Justfile's container launcher runs cline, and the contributor image
// ships cline and crux, but `hivectl relay start` answered
// `unknown backend "cline"`.
func TestLaunchRelayContainerRunsCline(t *testing.T) {
	h := newRelayLaunchHarness(t, "cline")
	shortenRelayStartupGrace(t)
	t.Setenv("HIVE_CLINE_CONFIG_DIR", "")
	t.Setenv("OPENROUTER_API_KEY", "sk-or-test")
	writeRelayTestFile(t, filepath.Join(h.home, ".cline", "data", "settings", "providers.json"), "{}")

	if err := h.launch(t); err != nil {
		t.Fatalf("cline must start in a container: %v", err)
	}
	run := h.containerRunCall(t)
	if !contains(run, "-e=AGENT_BACKEND=cline") {
		t.Errorf("run = %v, want AGENT_BACKEND=cline", run)
	}
	if !hasArgWithSuffix(run, "/.cline:/home/dev/.cline:ro,Z", "hive-cli-stage.") {
		t.Errorf("run = %v, want the staged .cline mounted read-only", run)
	}
	if contains(run, "-e=OPENROUTER_API_KEY") {
		t.Error("cline signs in from its staged provider file; no provider key may reach the container")
	}
}

func TestStageClineNarrowsTheProviderInTheImage(t *testing.T) {
	p, _ := newRelayTestPlan(t, "cline")
	p.model = "openrouter/anthropic/claude-sonnet-4-6"
	config := filepath.Join(p.home, "cline-config")
	p.env.set("HIVE_CLINE_CONFIG_DIR", config)
	writeRelayTestFile(t, filepath.Join(config, "data", "settings", "providers.json"), "{}")
	runtime := stubRelayRuntimeCommand(t, nil)
	st := newRelayTestStaging(t, p)

	out, err := p.stageBackend(context.Background(), st)
	if err != nil {
		t.Fatal(err)
	}
	if want := "-v=" + filepath.Join(st.cliStage, ".cline") + ":/home/dev/.cline:ro,Z"; len(out.mounts) != 1 || out.mounts[0] != want {
		t.Fatalf("mounts = %v, want only %s", out.mounts, want)
	}
	if len(runtime.calls) != 1 {
		t.Fatalf("runtime calls = %v, want the one staging helper", runtime.calls)
	}
	call := strings.Join(runtime.calls[0], " ")
	for _, want := range []string{
		"--network=none",
		"-v=" + filepath.Join(config, "data", "settings") + ":/host-cline/data/settings:ro,Z",
		"-v=" + st.cliStage + ":/stage:Z",
		"--entrypoint crux img:tag cline-turn --config /host-cline --model openrouter/anthropic/claude-sonnet-4-6 --stage-config /stage/.cline",
	} {
		if !strings.Contains(call, want) {
			t.Errorf("staging helper = %s\nwant it to contain %s", call, want)
		}
	}
}

func TestStageClineFailures(t *testing.T) {
	p, _ := newRelayTestPlan(t, "cline")
	t.Setenv("HIVE_CLINE_CONFIG_DIR", "")
	runtime := stubRelayRuntimeCommand(t, func([]string) (string, error) {
		return "cline-turn: Cline provider \"gemini\" is not configured; run cline auth for that provider\n", errors.New("exit status 1")
	})
	st := newRelayTestStaging(t, p)

	if _, err := p.stageBackend(context.Background(), st); err == nil || !strings.Contains(err.Error(), "cline is not signed in") {
		t.Fatalf("err = %v, want it to say cline is not signed in", err)
	}
	if len(runtime.calls) != 0 {
		t.Errorf("runtime calls = %v, want none without a sign-in", runtime.calls)
	}

	writeRelayTestFile(t, filepath.Join(p.home, ".cline", "data", "settings", "providers.json"), "{}")
	if _, err := p.stageBackend(context.Background(), st); err == nil || !strings.Contains(err.Error(), `Cline provider "gemini" is not configured`) {
		t.Fatalf("err = %v, want the helper's own message", err)
	}
}
