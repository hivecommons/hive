package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/config"
)

// sparsePatterns is the non-cone pattern set Config.RepoSparseCheckoutPatterns
// builds for a repo whose ignore_paths is ["docs/"] (abridged: the root
// metadata re-includes are irrelevant to the command stream these tests
// pin, so only the head is kept).
var sparsePatterns = []string{"/*", "!docs/", "/.github/"}

func plainCloneSpec(workspaceDir string) SandboxKickSpec {
	return SandboxKickSpec{
		Agent:        "scanner",
		Org:          "kubestellar",
		Repo:         "hive",
		WorkspaceDir: workspaceDir,
		Branch:       "work",
		BaseRef:      "main",
	}
}

// TestPrepareWorkspaceSparseCheckoutRunsBeforeCheckout pins where the opt-in
// sparse checkout sits in the plain clone path (#22197): right after
// `git clone --no-checkout` and before the checkout that populates the
// working tree, so the ignore paths are never written to disk. The call runs
// inside the freshly cloned workspace.
func TestPrepareWorkspaceSparseCheckoutRunsBeforeCheckout(t *testing.T) {
	runner := &runStageRunner{}
	spec := plainCloneSpec(t.TempDir())
	spec.SparseCheckout = sparsePatterns
	path, _, err := newRunStageExecutor(runner).prepareWorkspace(context.Background(), &spec)
	if err != nil {
		t.Fatalf("prepareWorkspace: %v", err)
	}
	commands := runner.commands()
	sparseAt, checkoutAt := -1, -1
	for i, c := range commands {
		if strings.HasPrefix(c, "sparse-checkout set ") && sparseAt == -1 {
			sparseAt = i
		}
		if strings.HasPrefix(c, "checkout -B ") && checkoutAt == -1 {
			checkoutAt = i
		}
	}
	if sparseAt == -1 {
		t.Fatalf("sparse-checkout set never ran; commands: %v", commands)
	}
	if checkoutAt == -1 {
		t.Fatalf("checkout -B never ran; commands: %v", commands)
	}
	if sparseAt > checkoutAt {
		t.Fatalf("sparse-checkout set (index %d) must precede checkout (index %d); commands: %v", sparseAt, checkoutAt, commands)
	}
	if sparseAt != 1 {
		t.Fatalf("sparse-checkout set is command %d, want 1 (immediately after the clone); commands: %v", sparseAt, commands)
	}
	want := "sparse-checkout set --no-cone -- " + strings.Join(sparsePatterns, " ")
	if commands[sparseAt] != want {
		t.Fatalf("sparse command = %q, want %q", commands[sparseAt], want)
	}
	if runner.calls[sparseAt].dir != path {
		t.Fatalf("sparse-checkout set ran in %q, want the cloned workspace %q", runner.calls[sparseAt].dir, path)
	}
}

// TestPrepareWorkspaceWithoutSparseCheckoutIsUnchanged pins that a kick with
// no patterns (the default, and every excluded lane) runs exactly the
// commands a hive without the feature runs: no sparse-checkout call at all.
func TestPrepareWorkspaceWithoutSparseCheckoutIsUnchanged(t *testing.T) {
	runner := &runStageRunner{}
	spec := plainCloneSpec(t.TempDir())
	path, _, err := newRunStageExecutor(runner).prepareWorkspace(context.Background(), &spec)
	if err != nil {
		t.Fatalf("prepareWorkspace: %v", err)
	}
	want := []string{
		"clone --no-checkout https://github.com/kubestellar/hive.git " + path,
		"fetch origin main",
		"checkout -B work FETCH_HEAD",
		"rev-parse HEAD",
	}
	got := runner.commands()
	if len(got) != len(want) {
		t.Fatalf("commands = %v, want exactly %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("command %d = %q, want %q (full stream: %v)", i, got[i], want[i], got)
		}
	}
}

// TestPrepareWorkspaceSparseCheckoutFailureFailsKick proves a failed
// sparse-checkout set fails the kick instead of silently checking out the
// full tree the operator asked to keep out of scope.
func TestPrepareWorkspaceSparseCheckoutFailureFailsKick(t *testing.T) {
	runner := &runStageRunner{sparseErr: errors.New("exit status 128")}
	spec := plainCloneSpec(t.TempDir())
	spec.SparseCheckout = sparsePatterns
	_, _, err := newRunStageExecutor(runner).prepareWorkspace(context.Background(), &spec)
	if err == nil || !strings.Contains(err.Error(), "git sparse-checkout set") {
		t.Fatalf("err = %v, want the sparse-checkout failure", err)
	}
	for _, c := range runner.commands() {
		if strings.HasPrefix(c, "checkout -B ") {
			t.Fatalf("checkout must not run after a failed sparse-checkout set; commands: %v", runner.commands())
		}
	}
}

// recordingSandboxRunner records every command (config args stripped) around
// the full-kick fake runner, so a manager-level test can assert which git
// calls a whole sandbox kick made.
type recordingSandboxRunner struct {
	sandboxFakeRunner
	mu    sync.Mutex
	calls []string
}

func (r *recordingSandboxRunner) Run(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error) {
	effective := stripGitConfigArgs(args)
	r.mu.Lock()
	r.calls = append(r.calls, name+" "+strings.Join(effective, " "))
	r.mu.Unlock()
	return r.sandboxFakeRunner.Run(ctx, dir, env, name, args...)
}

func (r *recordingSandboxRunner) commands() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

// TestManagerSandboxKickAppliesSparsePatternsFromProjectContext wires the
// full manager kick path (#22197): the ProjectContext.SparseCheckoutPatterns
// hook is called with the kick's agent and repo, and its patterns reach the
// clone as a sparse-checkout set. A manager whose hook is nil (every hive
// without the feature) issues no sparse call at all.
func TestManagerSandboxKickAppliesSparsePatternsFromProjectContext(t *testing.T) {
	yes := true
	var hookAgent, hookRepo string
	hook := func(agent, repo string) []string {
		hookAgent, hookRepo = agent, repo
		return sparsePatterns
	}
	cfg := map[string]config.AgentConfig{
		"scanner": {Backend: "claude", Sandbox: &config.AgentSandboxOverride{Enabled: &yes}},
	}
	run := func(project ProjectContext) (*recordingSandboxRunner, string, string) {
		m := NewManager(cfg, quietTestLogger(), project)
		m.SetSandboxConfig(config.AgentSandboxConfig{Enabled: true, Image: "agent-image", WorkspaceDir: t.TempDir()})
		completed := make(chan struct{})
		var once sync.Once
		m.SetSandboxAuditCallback(func(agent, action, detail string) {
			if agent == "scanner" && action == "sandbox_complete" {
				once.Do(func() { close(completed) })
			}
		})
		m.SetSandboxLauncher(sandboxFakeLauncher{})
		runner := &recordingSandboxRunner{}
		m.setSandboxRunnerForTest(runner)
		if err := m.Start(context.Background(), "scanner"); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if err := m.SendKick("scanner", "fix"); err != nil {
			t.Fatalf("SendKick: %v", err)
		}
		select {
		case <-completed:
		case <-time.After(sandboxStateTransitionTimeout):
			t.Fatalf("sandbox completion audit did not arrive")
		}
		return runner, hookAgent, hookRepo
	}

	withHook, agent, repo := run(ProjectContext{
		Org: "kubestellar", Repos: []string{"hive"}, SparseCheckoutPatterns: hook,
	})
	if agent != "scanner" || repo != "kubestellar/hive" {
		t.Fatalf("hook saw (%q, %q), want (scanner, kubestellar/hive)", agent, repo)
	}
	found := false
	checkoutAt, sparseAt := -1, -1
	for i, c := range withHook.commands() {
		if strings.HasPrefix(c, "git sparse-checkout set --no-cone -- ") {
			if found {
				t.Fatalf("sparse-checkout set ran more than once: %v", withHook.commands())
			}
			found, sparseAt = true, i
		}
		if strings.HasPrefix(c, "git checkout -B ") && checkoutAt == -1 {
			checkoutAt = i
		}
	}
	if !found {
		t.Fatalf("no sparse-checkout set in the kick's git calls: %v", withHook.commands())
	}
	if sparseAt > checkoutAt {
		t.Fatalf("sparse-checkout set (index %d) must precede the checkout (index %d)", sparseAt, checkoutAt)
	}

	hookAgent, hookRepo = "", ""
	withoutHook, _, _ := run(ProjectContext{Org: "kubestellar", Repos: []string{"hive"}})
	if hookAgent != "" || hookRepo != "" {
		t.Fatalf("a nil hook must never be called, saw (%q, %q)", hookAgent, hookRepo)
	}
	for _, c := range withoutHook.commands() {
		if strings.Contains(c, "sparse-checkout") {
			t.Fatalf("command %q must not run without the hook", c)
		}
	}
}
