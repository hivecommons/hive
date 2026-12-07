package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/agentlimits"
)

// TestEnsureTmuxSessionPutsThePaneUnderAMemoryLimit is #22206's acceptance
// test: launching an agent leaves its pane process in a cgroup whose
// memory.max is a number, not "max". It runs against a fake cgroupfs.
func TestEnsureTmuxSessionPutsThePaneUnderAMemoryLimit(t *testing.T) {
	root, proc := t.TempDir(), t.TempDir()
	mk := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mk(filepath.Join(proc, "self", "cgroup"), "0::/\n")
	mk(filepath.Join(proc, "meminfo"), "MemTotal:       16777216 kB\n")
	mk(filepath.Join(proc, "4242", "stat"), "4242 (bash) S 1 1 1\n")
	mk(filepath.Join(root, "cgroup.controllers"), "cpu memory pids\n")
	mk(filepath.Join(root, "cgroup.subtree_control"), "cpu memory pids\n")
	mk(filepath.Join(root, "memory.max"), "max\n")
	agentCg := filepath.Join(root, agentlimits.AgentPrefix+"scanner")
	for _, f := range []string{"cgroup.procs", "memory.max", "memory.high", "memory.swap.max", "cpu.max"} {
		mk(filepath.Join(agentCg, f), "max\n")
	}

	origCtl, origPIDs, origExists := newAgentLimitsController, tmuxPanePIDs, tmuxSessionExists
	t.Cleanup(func() { newAgentLimitsController, tmuxPanePIDs, tmuxSessionExists = origCtl, origPIDs, origExists })
	newAgentLimitsController = func() *agentlimits.Controller { return &agentlimits.Controller{Root: root, Proc: proc} }
	tmuxPanePIDs = func(*Manager, *AgentProcess) ([]int, error) { return []int{4242}, nil }
	tmuxSessionExists = func(*Manager, *AgentProcess) bool { return true }
	t.Setenv(agentlimits.EnvEnabled, "")
	t.Setenv(agentlimits.EnvMemoryMax, "")

	m := testManager(0)
	agent := &AgentProcess{Name: "scanner", tmuxSession: "hive-scanner"}
	m.agents["scanner"] = agent
	if err := m.ensureTmuxSession(agent); err != nil {
		t.Fatal(err)
	}

	read := func(f string) string {
		b, err := os.ReadFile(filepath.Join(agentCg, f))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	if got := read("cgroup.procs"); got != "4242" {
		t.Fatalf("pane pid not moved into the agent cgroup: cgroup.procs = %q", got)
	}
	if got := read("memory.max"); got == "max" || got == "" {
		t.Fatalf("agent cgroup memory.max = %q, want a finite limit", got)
	}

	// The operator's off switch leaves the pane where it was.
	mk(filepath.Join(agentCg, "cgroup.procs"), "")
	m2 := testManager(0)
	m2.agents["scanner"] = agent
	t.Setenv(agentlimits.EnvEnabled, "off")
	if err := m2.ensureTmuxSession(agent); err != nil {
		t.Fatal(err)
	}
	if got := read("cgroup.procs"); got != "" {
		t.Fatalf("limits off still moved pid %q", got)
	}
}
