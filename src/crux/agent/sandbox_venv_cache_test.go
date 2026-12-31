package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/sandbox"
)

// venvFakeRunner is sandboxFakeRunner plus a lockfile in the clone, so the
// workspace looks like a Python repo and gets a shared venv entry.
type venvFakeRunner struct {
	sandboxFakeRunner
	lockfile string
}

func (r *venvFakeRunner) Run(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error) {
	effective := stripGitConfigArgs(args)
	out, err := r.sandboxFakeRunner.Run(ctx, dir, env, name, args...)
	if name == "git" && len(effective) >= 4 && effective[0] == "clone" && err == nil {
		workspace := effective[len(effective)-1]
		_ = os.WriteFile(filepath.Join(workspace, r.lockfile), []byte("version = 1\n"), 0o660)
	}
	return out, err
}

// venvFakeLauncher writes a small "installed environment" through the
// workspace's .venv symlink, mimicking a dependency install.
type venvFakeLauncher struct {
	files int
	fail  bool
}

func (l venvFakeLauncher) Run(ctx context.Context, spec sandbox.LaunchSpec) (sandbox.Result, error) {
	if l.fail {
		return sandbox.Result{Stdout: "install failed\n", ExitCode: 2}, nil
	}
	lib := filepath.Join(spec.Workspace, sandbox.VenvDirName, "lib")
	if err := os.MkdirAll(lib, 0o770); err != nil {
		return sandbox.Result{}, err
	}
	for i := 0; i < l.files; i++ {
		name := filepath.Join(lib, "pkg-"+itoa(i)+".py")
		if err := os.WriteFile(name, []byte("x"), 0o660); err != nil {
			return sandbox.Result{}, err
		}
	}
	return sandbox.Result{Stdout: "done\n"}, nil
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func countFiles(t *testing.T, root string) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(root, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			n++
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return n
}

func venvKickSpec(root, cache string, teardown bool) SandboxKickSpec {
	return SandboxKickSpec{
		Agent:             "deps-quality",
		AgentConfig:       configSnapshot{Backend: "claude"},
		Message:           "install deps",
		Org:               "hivecommons",
		Repo:              "python-app",
		Branch:            "hive/deps-quality/20261204120000",
		WorkspaceDir:      root,
		Image:             "agent-image",
		TeardownOnSuccess: teardown,
		VenvCacheDir:      cache,
	}
}

// TestSequentialKicksDoNotGrowSandboxTree is the acceptance test for
// hivecommons/hive#21499: N successful kicks sharing one repo+lockfile must
// leave a bounded sandbox tree, not N copies of a ~53k-file .venv.
func TestSequentialKicksDoNotGrowSandboxTree(t *testing.T) {
	root := t.TempDir()
	cache := filepath.Join(t.TempDir(), "venvs")
	const filesPerVenv = 200
	const kicks = 6

	for i := 0; i < kicks; i++ {
		exec := &SandboxExecutor{
			Runner:      &venvFakeRunner{sandboxFakeRunner: sandboxFakeRunner{}, lockfile: "uv.lock"},
			Launcher:    venvFakeLauncher{files: filesPerVenv},
			PushEnabled: false,
		}
		if _, err := exec.Run(context.Background(), venvKickSpec(root, cache, true)); err != nil {
			t.Fatalf("kick %d: %v", i, err)
		}
	}

	// Every successful workspace is gone; only retained transcripts (capped
	// at retainedTranscriptsKeep) may remain under the workspace root.
	if got := countFiles(t, root); got > sandbox.RetainedTranscriptsKeep() {
		t.Fatalf("sandbox tree holds %d files after %d kicks, want <= %d", got, kicks, sandbox.RetainedTranscriptsKeep())
	}
	entries := listDirs(t, cache)
	if len(entries) != 1 {
		t.Fatalf("venv cache entries = %d (%v), want 1 for one repo+lockfile", len(entries), entries)
	}
	if got := countFiles(t, entries[0]); got != filesPerVenv {
		t.Fatalf("cache entry files = %d, want %d", got, filesPerVenv)
	}
}

func listDirs(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, filepath.Join(root, e.Name()))
		}
	}
	return out
}

// TestSuccessfulKickDeletesWorkspaceAndRetainsTranscript covers the teardown
// half: the workspace is removed at kick end, but the dashboard can still show
// the run's transcript.
func TestSuccessfulKickDeletesWorkspaceAndRetainsTranscript(t *testing.T) {
	root := t.TempDir()
	exec := &SandboxExecutor{
		Runner:   &venvFakeRunner{sandboxFakeRunner: sandboxFakeRunner{}, lockfile: "uv.lock"},
		Launcher: venvFakeLauncher{files: 3},
	}
	res, err := exec.Run(context.Background(), venvKickSpec(root, filepath.Join(t.TempDir(), "venvs"), true))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if _, err := os.Stat(res.Workspace); !os.IsNotExist(err) {
		t.Fatalf("successful workspace still exists: stat err=%v", err)
	}
	if _, ok := sandbox.LatestTranscript(root, "deps-quality"); !ok {
		t.Fatal("retained transcript not found after teardown")
	}
	if sandbox.PathActive(res.Workspace) {
		t.Fatal("workspace remained live after the kick ended")
	}
}

// TestFailedKickKeepsWorkspaceForTTL is the debugging half: a failed kick's
// workspace survives so an operator can inspect it.
func TestFailedKickKeepsWorkspaceForTTL(t *testing.T) {
	root := t.TempDir()
	exec := &SandboxExecutor{
		Runner:   &venvFakeRunner{sandboxFakeRunner: sandboxFakeRunner{}, lockfile: "uv.lock"},
		Launcher: venvFakeLauncher{fail: true},
	}
	res, err := exec.Run(context.Background(), venvKickSpec(root, filepath.Join(t.TempDir(), "venvs"), true))
	if err == nil {
		t.Fatal("Run succeeded, want a failed kick")
	}
	if _, statErr := os.Stat(res.Workspace); statErr != nil {
		t.Fatalf("failed workspace was removed: %v", statErr)
	}
	if sandbox.PathActive(res.Workspace) {
		t.Fatal("failed workspace still marked live after the kick ended")
	}
}

func TestPrepareVenvSharesOneEntryAndLeavesRealDotVenvAlone(t *testing.T) {
	workspace := t.TempDir()
	cache := filepath.Join(t.TempDir(), "venvs")
	if err := os.WriteFile(filepath.Join(workspace, "uv.lock"), []byte("v=1\n"), 0o660); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workspace, ".git"), 0o770); err != nil {
		t.Fatal(err)
	}
	dir, ok, err := sandbox.PrepareVenv(workspace, cache, "o/r", time.Now())
	if err != nil || !ok {
		t.Fatalf("PrepareVenv = %q, %v, %v", dir, ok, err)
	}
	target, err := os.Readlink(filepath.Join(workspace, ".venv"))
	if err != nil || filepath.Clean(target) != dir {
		t.Fatalf(".venv link = %q, %v; want %q", target, err, dir)
	}
	// A second call is idempotent.
	if dir2, ok2, err := sandbox.PrepareVenv(workspace, cache, "o/r", time.Now()); err != nil || !ok2 || dir2 != dir {
		t.Fatalf("second PrepareVenv = %q, %v, %v", dir2, ok2, err)
	}

	// A repository that ships its own real .venv keeps it.
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "uv.lock"), []byte("v=1\n"), 0o660); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(other, ".venv"), 0o770); err != nil {
		t.Fatal(err)
	}
	if dir3, ok3, err := sandbox.PrepareVenv(other, cache, "o/r", time.Now()); err != nil || ok3 || dir3 != "" {
		t.Fatalf("real .venv was clobbered: %q, %v, %v", dir3, ok3, err)
	}
}

func TestVenvCacheKeyChangesWithLockfile(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "uv.lock"), []byte("a=1\n"), 0o660); err != nil {
		t.Fatal(err)
	}
	k1, ok := sandbox.VenvCacheKey("o/r", ws)
	if !ok {
		t.Fatal("no key for a repo with a lockfile")
	}
	if err := os.WriteFile(filepath.Join(ws, "uv.lock"), []byte("a=2\n"), 0o660); err != nil {
		t.Fatal(err)
	}
	k2, ok := sandbox.VenvCacheKey("o/r", ws)
	if !ok || k1 == k2 {
		t.Fatalf("key did not change with the lockfile: %q vs %q", k1, k2)
	}
	if _, ok := sandbox.VenvCacheKey("o/r", t.TempDir()); ok {
		t.Fatal("a repo with no lockfile must not get a shared venv")
	}
}

func TestActivityRegistryContainment(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(root, "agent-1")
	cache := filepath.Join(root, "cache", "abc")
	sandbox.MarkActive(ws, cache)
	defer sandbox.ClearActive(ws, cache)

	if !sandbox.PathActive(ws) || !sandbox.PathActive(filepath.Join(ws, ".venv")) {
		t.Fatal("active workspace or its child not reported active")
	}
	if !sandbox.PathActive(cache) || !sandbox.PathActive(filepath.Join(cache, "lib")) {
		t.Fatal("active cache entry or its child not reported active")
	}
	if !sandbox.PathActive(root) {
		t.Fatal("a parent containing an active path must report active")
	}
	if sandbox.PathActive(filepath.Join(root, "other")) {
		t.Fatal("unrelated path reported active")
	}
	sandbox.ClearActive(ws, cache)
	if sandbox.PathActive(ws) || sandbox.PathActive(cache) {
		t.Fatal("cleared paths still reported active")
	}
}

// TestSandboxKickOverCapacityQueues proves backpressure: with the workspace
// cap reached, a new kick is queued rather than starting another tree. The
// queued record keeps the kick's own id (#28931) — the one stamped on its
// agent.send_kick span — so the record stays joinable to the kick's
// telemetry.
func TestSandboxKickOverCapacityQueues(t *testing.T) {
	yes := true
	cfg := map[string]config.AgentConfig{
		"worker": {Backend: "claude", Sandbox: &config.AgentSandboxOverride{Enabled: &yes}},
	}
	m := NewManager(cfg, quietTestLogger(), ProjectContext{Org: "hivecommons", Repos: []string{"hive"}})
	m.SetSandboxConfig(config.AgentSandboxConfig{
		Enabled: true, Image: "agent-image", WorkspaceDir: t.TempDir(), MaxConcurrent: 1,
	})
	if err := m.Start(context.Background(), "worker"); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Pretend one workspace is already running.
	m.mu.Lock()
	m.sandboxActive = 1
	m.mu.Unlock()

	if err := m.SendKickWithContext(crux.ContextWithKickID(context.Background(), "k-gov-queued"), "worker", "do work", "governor-eval"); err != nil {
		t.Fatalf("SendKick over the cap: %v", err)
	}
	if got := m.KickQueueDepth("worker"); got != 1 {
		t.Fatalf("queue depth = %d, want the over-cap kick queued", got)
	}
	m.kickQueue.mu.Lock()
	queuedID := ""
	if pending := m.kickQueue.pending["worker"]; len(pending) == 1 {
		queuedID = pending[0].id
	}
	m.kickQueue.mu.Unlock()
	if queuedID != "k-gov-queued" {
		t.Fatalf("queued kick id = %q; want the context's k-gov-queued so the queue record joins the kick's spans", queuedID)
	}

	// Stop the pump picking the kick up after the test.
	m.kickQueue.mu.Lock()
	m.kickQueue.pending["worker"] = nil
	m.kickQueue.pumping["worker"] = false
	m.kickQueue.mu.Unlock()
}
