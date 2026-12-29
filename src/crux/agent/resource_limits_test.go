package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/agentlimits"
	"github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/sandbox"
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
	tmuxSessionExists = func(*Manager, *AgentProcess) (bool, error) { return true, nil }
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

// TestSandboxKickSizesLimitsForTheWholeFleet: every sandbox kick runs with
// m.mu write-locked, so the container's --memory must come from the real
// agent count, not a cached count that a sandbox-only hive never fills in
// (which sized each container as if it were the only agent).
func TestSandboxKickSizesLimitsForTheWholeFleet(t *testing.T) {
	proc := t.TempDir()
	if err := os.MkdirAll(filepath.Join(proc, "self"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proc, "self", "cgroup"), []byte("0::/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proc, "meminfo"), []byte("MemTotal:       16777216 kB\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	origCtl := newAgentLimitsController
	t.Cleanup(func() { newAgentLimitsController = origCtl })
	newAgentLimitsController = func() *agentlimits.Controller { return &agentlimits.Controller{Root: root, Proc: proc} }
	t.Setenv(agentlimits.EnvEnabled, "")
	t.Setenv(agentlimits.EnvMemoryMax, "")
	t.Setenv(agentlimits.EnvCPUMax, "")

	yes := true
	agents := map[string]config.AgentConfig{}
	for _, name := range []string{"scanner", "fixer", "reviewer", "architect", "outreach"} {
		agents[name] = config.AgentConfig{Backend: "claude", Sandbox: &config.AgentSandboxOverride{Enabled: &yes}}
	}
	m := NewManager(agents, quietTestLogger(), ProjectContext{Org: "kubestellar", Repos: []string{"hive"}})
	m.SetSandboxConfig(config.AgentSandboxConfig{Enabled: true, Image: "agent-image", WorkspaceDir: t.TempDir()})
	captured := make(chan sandbox.LaunchSpec, 1)
	m.SetSandboxLauncher(clineCapturingLauncher{captured: captured})
	m.setSandboxRunnerForTest(&sandboxFakeRunner{})
	if err := m.Start(context.Background(), "scanner"); err != nil {
		t.Fatal(err)
	}
	if err := m.SendKick("scanner", "task"); err != nil {
		t.Fatal(err)
	}

	var spec sandbox.LaunchSpec
	select {
	case spec = <-captured:
	case <-time.After(sandboxStateTransitionTimeout):
		t.Fatal("launcher not reached")
	}
	pollUntil(t, "the kick to finish", func() bool {
		p := m.AllStatuses()["scanner"]
		return p.SandboxLastRun != nil && p.State != StateRunning
	})
	// 16 GiB host, 5 agents: 3/4 of memory over ceil(5/2) = 4 GiB each.
	if want := int64(4 << 30); spec.MemoryLimit != want {
		t.Fatalf("--memory = %d, want %d (sized for the 5-agent fleet)", spec.MemoryLimit, want)
	}
	if want := int64(5 << 30); spec.MemorySwap != want {
		t.Fatalf("--memory-swap = %d, want %d", spec.MemorySwap, want)
	}
	if spec.CPUs <= 0 {
		t.Fatalf("--cpus = %v, want a limit", spec.CPUs)
	}
}
