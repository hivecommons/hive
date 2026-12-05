package datajanitor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func stubStatfs(t *testing.T, st fsStat) {
	t.Helper()
	old := statfs
	t.Cleanup(func() { statfs = old })
	statfs = func(string) (fsStat, error) { return st, nil }
}

// When /data is a directory on a shared host disk, statfs inodes are the whole
// filesystem's. The guard must count the data tree and must not talk about
// pod-start relabeling (nerd: 4.9M host inodes vs a 150k guard).
func TestMeasureUsageSharedFSCountsDataTree(t *testing.T) {
	stubStatfs(t, fsStat{TotalBytes: 1000, UsedBytes: 250, UsedInodes: 4_918_077, Shared: true})
	root := t.TempDir()
	write(t, filepath.Join(root, "a", "b"), "x")
	u, err := MeasureUsage(root, 0, 0, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if u.Files != 3 || u.Source != SourceStatfsWalk || !u.SharedFS || u.RelabelApplies || u.Bytes != 250 {
		t.Fatalf("usage = %+v", u)
	}
	msg := GuardMessage(Usage{Files: 200_000}, 0, 150_000)
	if strings.Contains(msg, "relabel") {
		t.Fatalf("shared-fs message mentions relabeling: %q", msg)
	}
}

// A dedicated network mount keeps the relabel wording; an own local mount does
// only under Kubernetes.
func TestRelabelWordingOnlyWhereRelevant(t *testing.T) {
	oldK := inKubernetes
	t.Cleanup(func() { inKubernetes = oldK })
	root := t.TempDir()

	stubStatfs(t, fsStat{UsedInodes: 1, Network: true})
	u, _ := MeasureUsage(root, 0, 0, testNow)
	if !u.RelabelApplies || !strings.Contains(GuardMessage(Usage{Files: 9, RelabelApplies: true}, 0, 1), "relabels each file") {
		t.Fatalf("network mount should keep the relabel wording: %+v", u)
	}
	stubStatfs(t, fsStat{UsedInodes: 1})
	inKubernetes = func() bool { return false }
	if u, _ = MeasureUsage(root, 0, 0, testNow); u.RelabelApplies {
		t.Fatalf("own mount off Kubernetes: %+v", u)
	}
	inKubernetes = func() bool { return true }
	if u, _ = MeasureUsage(root, 0, 0, testNow); !u.RelabelApplies {
		t.Fatalf("own mount on Kubernetes: %+v", u)
	}
}

// CRI-O does not SELinux-relabel NFS volumes, so an NFS mount must not warn
// about pod restarts, on or off its own mount, even under Kubernetes.
func TestNoRelabelWordingOnNFS(t *testing.T) {
	oldK := inKubernetes
	t.Cleanup(func() { inKubernetes = oldK })
	inKubernetes = func() bool { return true }
	root := t.TempDir()

	if !isNFS(unix.NFS_SUPER_MAGIC) || isNFS(unix.SMB2_SUPER_MAGIC) {
		t.Fatal("isNFS must match NFS only")
	}
	for _, shared := range []bool{false, true} {
		stubStatfs(t, fsStat{UsedInodes: 1, Network: true, NFS: true, Shared: shared})
		u, err := MeasureUsage(root, 0, 0, testNow)
		if err != nil {
			t.Fatal(err)
		}
		if u.RelabelApplies || strings.Contains(GuardMessage(u, 0, 1), "relabel") {
			t.Fatalf("NFS (shared=%v) must not mention relabeling: %+v", shared, u)
		}
	}
}

// If the data tree cannot be counted on a shared filesystem, the file guard is
// skipped rather than tripped by the host-wide inode count.
func TestSharedFSUnreadableTreeSkipsFileGuard(t *testing.T) {
	stubStatfs(t, fsStat{UsedInodes: 4_918_077, Shared: true})
	u, err := MeasureUsage(filepath.Join(t.TempDir(), "missing"), 0, 0, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if u.FileGuard != FileGuardNotApplicable || u.Files != 0 {
		t.Fatalf("usage = %+v", u)
	}
	j := New(Settings{SizeGuardFiles: 150_000}, nil)
	if r := j.guardReason(u); r != "" {
		t.Fatalf("guard tripped on a skipped file guard: %q", r)
	}
}

// uncheckedGit adds the unpushed check to the scripted git.
type uncheckedGit struct {
	*fakeGit
	unpushed map[string]bool
}

func (g uncheckedGit) Unpushed(_ context.Context, repo string) (bool, error) {
	return g.unpushed[repo], nil
}

func newRulesSettings(t *testing.T) (Settings, string, func(...string) string) {
	root := t.TempDir()
	j := func(p ...string) string { return filepath.Join(append([]string{root}, p...)...) }
	return DefaultSettings(root), root, j
}

func project(t *testing.T, dir string, lock bool, when time.Time) {
	t.Helper()
	write(t, filepath.Join(dir, "package.json"), "{}")
	write(t, filepath.Join(dir, "src.js"), "x")
	write(t, filepath.Join(dir, "node_modules", "dep", "index.js"), "x")
	if lock {
		write(t, filepath.Join(dir, "package-lock.json"), "{}")
	}
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	age(t, dir, when)
}

func TestNodeModulesRuleRespectsIdleLockfileAndDryRun(t *testing.T) {
	s, _, j := newRulesSettings(t)
	idle, noLock, busy := j("agents", "a", "idle"), j("agents", "a", "nolock"), j("agents", "a", "busy")
	project(t, idle, true, ancient)
	project(t, noLock, false, ancient)
	project(t, busy, true, ancient)
	write(t, filepath.Join(busy, "src.js"), "edited just now")
	// An idle project in a protected tree is refused whatever the rule picks.
	protected := j("agents", "sandbox", "p")
	project(t, protected, true, ancient)

	s.DryRun = true
	jn := New(s, nil, WithGit(&fakeGit{}), WithClock(func() time.Time { return testNow }))
	rep := jn.RunOnce(context.Background(), TriggerManual)
	if rr := rep.Rules[RuleNodeModules]; rr == nil || rr.Selected != 2 || rr.Refused != 1 || rr.Removed != 1 {
		t.Fatalf("dry run report = %+v", rep.Rules[RuleNodeModules])
	}
	if !exists(filepath.Join(idle, "node_modules")) {
		t.Fatal("dry run removed node_modules")
	}

	s.DryRun = false
	jn = New(s, nil, WithGit(&fakeGit{}), WithClock(func() time.Time { return testNow }))
	jn.RunOnce(context.Background(), TriggerManual)
	if exists(filepath.Join(idle, "node_modules")) {
		t.Fatal("idle node_modules kept")
	}
	for _, keep := range []string{filepath.Join(idle, "src.js"), filepath.Join(noLock, "node_modules"), filepath.Join(busy, "node_modules"), filepath.Join(protected, "node_modules")} {
		if !exists(keep) {
			t.Fatalf("%s was removed", keep)
		}
	}
}

func TestCodexSessionsRuleKeepsAuthAndHonorsRetention(t *testing.T) {
	s, _, j := newRulesSettings(t)
	oldLog := j("home", ".codex", "sessions", "2026", "01", "02", "old.jsonl")
	newLog := j("home", ".codex", "sessions", "2026", "11", "30", "new.jsonl")
	auth, history := j("home", ".codex", "auth.json"), j("home", ".codex", "history.jsonl")
	write(t, oldLog, "x")
	write(t, newLog, "x")
	write(t, auth, "{}")
	write(t, history, "x")
	for _, p := range []string{oldLog, auth, history} {
		age(t, p, ancient)
	}

	s.DryRun = true
	New(s, nil, WithGit(&fakeGit{}), WithClock(func() time.Time { return testNow })).RunOnce(context.Background(), TriggerManual)
	if !exists(oldLog) {
		t.Fatal("dry run removed a session log")
	}
	s.DryRun = false
	rep := New(s, nil, WithGit(&fakeGit{}), WithClock(func() time.Time { return testNow })).RunOnce(context.Background(), TriggerManual)
	if rr := rep.Rules[RuleCodex]; rr == nil || rr.Removed != 1 {
		t.Fatalf("codex report = %+v", rep.Rules)
	}
	if exists(oldLog) {
		t.Fatal("old session log kept")
	}
	for _, keep := range []string{newLog, auth, history} {
		if !exists(keep) {
			t.Fatalf("%s was removed", keep)
		}
	}

	// Retention 0 turns the rule off.
	old2 := j("home", ".codex", "sessions", "x.jsonl")
	write(t, old2, "x")
	age(t, old2, ancient)
	s.CodexSessionRetention = 0
	New(s, nil, WithGit(&fakeGit{}), WithClock(func() time.Time { return testNow })).RunOnce(context.Background(), TriggerManual)
	if !exists(old2) {
		t.Fatal("rule ran with retention 0")
	}
}

func TestIdleCloneRuleIsOptInAndKeepsUnpushedOrDirty(t *testing.T) {
	s, _, j := newRulesSettings(t)
	clean, unpushed, dirty := j("agents", "a", "clean"), j("agents", "a", "unpushed"), j("agents", "a", "dirty")
	for _, d := range []string{clean, unpushed, dirty} {
		project(t, d, true, ancient)
	}
	g := uncheckedGit{fakeGit: &fakeGit{dirty: map[string]bool{dirty: true}, worktrees: map[string][]Worktree{}}, unpushed: map[string]bool{unpushed: true}}
	run := func() {
		New(s, nil, WithGit(g), WithClock(func() time.Time { return testNow })).RunOnce(context.Background(), TriggerManual)
	}

	s.NodeModulesRetention = 0 // removing node_modules would make the clone look active
	run()                      // default: off
	if !exists(clean) {
		t.Fatal("idle clone removed without opt-in")
	}
	s.IdleCloneRetention = Days(30)
	run()
	if exists(clean) {
		t.Fatal("idle clean pushed clone kept")
	}
	if !exists(unpushed) || !exists(dirty) {
		t.Fatal("clone with unpushed commits or uncommitted work was removed")
	}
}
