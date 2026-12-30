package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/config"
)

// inferenceEndpointAgent is unique to these tests so no other test's tmux
// call or /proc sweep can interfere.
const inferenceEndpointAgent = "endpoint-refusal"

// fakeClaudeOnPath installs a no-op claude binary so backendBinary resolves
// the inference backends' CLI (they all exec claude) without needing the real
// one — CI images do not install it (see watsonx_backend_test.go).
func fakeClaudeOnPath(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "claude")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	waitExecutable(t, path)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// TestLaunchRefusesInferenceBackendWithoutEndpoint is the regression test for
// hivecommons/hive#28487: an agent on a backend that is inference-routable by
// NAME but has no resolvable endpoint used to be launched anyway, pointed at
// the translator with no route behind it, and every request then 502ed
// "inference no route" (reason=cleared for vllm/llm-d, whose route callback
// clears the route) until something else killed the session. The launch must
// refuse instead: mark the agent failed, record an endpoint-missing start
// failure, and name the remedy in the pane — without ever firing the route
// callbacks, which is what installs the routeless 502 loop's precondition.
func TestLaunchRefusesInferenceBackendWithoutEndpoint(t *testing.T) {
	fakeClaudeOnPath(t)
	m := NewManager(map[string]config.AgentConfig{
		inferenceEndpointAgent: {Backend: "vllm", Model: "qwen"},
	}, discardLogger(), ProjectContext{})
	routed, cleared := 0, 0
	m.SetInferenceCallbacks(func(string, string, string) { routed++ }, func(string) { cleared++ })
	m.SetInferenceEndpointChecker(func(backend string) error {
		if backend != "vllm" {
			t.Errorf("checker asked about backend %q, want vllm", backend)
		}
		return errors.New("no vLLM endpoint is configured; set HIVE_VLLM_ENDPOINT on the hive pod")
	})

	m.mu.RLock()
	agent := m.agents[inferenceEndpointAgent]
	m.mu.RUnlock()

	m.mu.Lock()
	err := m.launchInTmux(context.Background(), agent)
	m.mu.Unlock()
	if err != nil {
		t.Fatalf("launchInTmux returned error, want nil so one agent never aborts the fleet: %v", err)
	}
	if agent.State != StateFailed {
		t.Errorf("State = %q, want %q", agent.State, StateFailed)
	}
	if agent.StartFailureClass != string(StartFailureEndpointMissing) {
		t.Errorf("StartFailureClass = %q, want %q", agent.StartFailureClass, StartFailureEndpointMissing)
	}
	if !strings.Contains(agent.StartFailureReason, "HIVE_VLLM_ENDPOINT") {
		t.Errorf("StartFailureReason = %q, want it to name HIVE_VLLM_ENDPOINT", agent.StartFailureReason)
	}
	if routed != 0 || cleared != 0 {
		t.Fatalf("route callbacks fired (set=%d clear=%d) although the launch was refused", routed, cleared)
	}
	if !strings.Contains(agent.lastLaunchFailureBanner, "backend vllm did not launch") {
		t.Errorf("pane banner = %q, want it to name the refused backend and the remedy", agent.lastLaunchFailureBanner)
	}
}

// TestInferenceEndpointCheckPassingKeepsLaunchPath pins the other direction:
// a checker that resolves the backend (or no checker at all — tests, bare
// setups, a sidecar runtime) must answer nil, so the launch path behaves
// exactly as before the refusal existed.
func TestInferenceEndpointCheckPassingKeepsLaunchPath(t *testing.T) {
	m := &Manager{}
	if err := m.inferenceEndpointCheck("vllm"); err != nil {
		t.Fatalf("inferenceEndpointCheck with no checker = %v, want nil", err)
	}
	m.SetInferenceEndpointChecker(nil)
	if err := m.inferenceEndpointCheck("vllm"); err != nil {
		t.Fatalf("inferenceEndpointCheck with a nil checker = %v, want nil", err)
	}
	m.SetInferenceEndpointChecker(func(string) error { return nil })
	if err := m.inferenceEndpointCheck("vllm"); err != nil {
		t.Fatalf("inferenceEndpointCheck with a resolving checker = %v, want nil", err)
	}
}
