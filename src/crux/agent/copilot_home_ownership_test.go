package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/crux/config"
)

// stubCopilotHomeChown replaces chownTreeAsRoot (su-exec exists only in the
// hive image) and records each call's directory and owner spec.
func stubCopilotHomeChown(t *testing.T, ok bool) *[]string {
	t.Helper()
	orig := chownTreeAsRoot
	t.Cleanup(func() { chownTreeAsRoot = orig })
	calls := &[]string{}
	chownTreeAsRoot = func(dir, spec string) error {
		*calls = append(*calls, dir+" "+spec)
		if !ok {
			return fmt.Errorf("stub: chown refused")
		}
		return nil
	}
	return calls
}

func copilotHomeTestManager() *Manager {
	return NewManager(map[string]config.AgentConfig{"cpa": {Backend: "copilot"}}, discardLogger(), ProjectContext{})
}

func mkCopilotTree(t *testing.T, sessionMode os.FileMode) string {
	t.Helper()
	home := t.TempDir()
	state := filepath.Join(home, copilotHomeDirName, copilotSessionStateDirName)
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(state, sessionMode); err != nil {
		t.Fatal(err)
	}
	return home
}

// TestHealCopilotHomeOwnership_ForeignTreeReowned is the #27754 regression:
// a session-state tree owned by another UID (the test's own UID stands in for
// it) must be re-owned in place to the agent, recursively, from ~/.copilot.
func TestHealCopilotHomeOwnership_ForeignTreeReowned(t *testing.T) {
	calls := stubCopilotHomeChown(t, true)
	home := mkCopilotTree(t, 0o755)
	agentUID := os.Getuid() + 12345
	copilotHomeTestManager().healCopilotHomeOwnership("cpa", home, agentUID)
	want := fmt.Sprintf("%s %d:%d", filepath.Join(home, copilotHomeDirName), agentUID, os.Getgid())
	if len(*calls) != 1 || (*calls)[0] != want {
		t.Fatalf("chown calls = %q, want [%q]", *calls, want)
	}
	if _, err := os.Stat(filepath.Join(home, copilotHomeDirName, copilotSessionStateDirName)); err != nil {
		t.Errorf("session state must be kept, stat err=%v", err)
	}
}

// TestHealCopilotHomeOwnership_OwnTreeUntouched pins the steady state: an
// agent that owns its tree costs two Lstats and no exec.
func TestHealCopilotHomeOwnership_OwnTreeUntouched(t *testing.T) {
	calls := stubCopilotHomeChown(t, true)
	home := mkCopilotTree(t, 0o700)
	copilotHomeTestManager().healCopilotHomeOwnership("cpa", home, os.Getuid())
	if len(*calls) != 0 {
		t.Errorf("own tree must not be chowned, got %q", *calls)
	}
}

// TestHealCopilotHomeOwnership_SkipsAbsentWorldWritableAndRoot covers the
// cases that are not wedged: no tree yet, the unprivileged world-writable
// fallback, and a UID-0 (shared-home) agent.
func TestHealCopilotHomeOwnership_SkipsAbsentWorldWritableAndRoot(t *testing.T) {
	calls := stubCopilotHomeChown(t, true)
	m := copilotHomeTestManager()
	foreign := os.Getuid() + 12345

	m.healCopilotHomeOwnership("cpa", t.TempDir(), foreign)

	open := t.TempDir()
	dir := filepath.Join(open, copilotHomeDirName)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, interactiveHomeSharedDirMode); err != nil {
		t.Fatal(err)
	}
	m.healCopilotHomeOwnership("cpa", open, foreign)

	m.healCopilotHomeOwnership("cpa", mkCopilotTree(t, 0o755), 0)

	if len(*calls) != 0 {
		t.Errorf("no case here is wedged, got chown calls %q", *calls)
	}
}

// TestHealCopilotHomeOwnership_SymlinkNotFollowed pins that a session-state
// symlink (legacy shared layout or a planted link) is never treated as the
// agent's tree.
func TestHealCopilotHomeOwnership_SymlinkNotFollowed(t *testing.T) {
	calls := stubCopilotHomeChown(t, true)
	home := t.TempDir()
	dir := filepath.Join(home, copilotHomeDirName)
	if err := os.Mkdir(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, copilotSessionStateDirName)); err != nil {
		t.Fatal(err)
	}
	copilotHomeTestManager().healCopilotHomeOwnership("cpa", home, os.Getuid()+12345)
	if len(*calls) != 0 {
		t.Errorf("symlinked session-state must not trigger a chown, got %q", *calls)
	}
}

// TestHealCopilotHomeOwnership_ChownFailureLeavesTree pins that a failed
// re-own is reported and nothing is removed.
func TestHealCopilotHomeOwnership_ChownFailureLeavesTree(t *testing.T) {
	calls := stubCopilotHomeChown(t, false)
	home := mkCopilotTree(t, 0o755)
	copilotHomeTestManager().healCopilotHomeOwnership("cpa", home, os.Getuid()+12345)
	if len(*calls) != 1 {
		t.Fatalf("want one chown attempt, got %q", *calls)
	}
	if _, err := os.Stat(filepath.Join(home, copilotHomeDirName, copilotSessionStateDirName)); err != nil {
		t.Errorf("a failed re-own must leave the tree in place, stat err=%v", err)
	}
}
