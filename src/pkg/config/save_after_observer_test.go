package config

import (
	"path/filepath"
	"testing"
	"time"
)

// The after-save observer is how the running hive learns that an in-process
// change (a dashboard or admin MCP save, a hub heartbeat adoption, a pause)
// reached hive.yaml, so it can republish what it copies from the config. It
// must run for every saver that goes through saveMu, only once the save lock
// is free again (the observer reads the config), and never for a save that
// was refused: a handler that rolls its change back after a failed save must
// not have the rolled-back value published first.
func TestAfterSaveObserverRunsAfterEverySuccessfulSave(t *testing.T) {
	dir := t.TempDir()
	origRuntime := RuntimeConfigFile
	RuntimeConfigFile = filepath.Join(dir, "hive.yaml.runtime")
	t.Cleanup(func() { RuntimeConfigFile = origRuntime })
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Cleanup(SetSATokenFileForTest(filepath.Join(dir, "no-such-sa-token")))

	calls := 0
	heldDuringCall := false
	SetAfterSaveObserver(func() {
		calls++
		if !saveMu.mu.TryLock() {
			heldDuringCall = true
			return
		}
		saveMu.mu.Unlock()
	})
	t.Cleanup(func() { SetAfterSaveObserver(nil) })

	cfg := &Config{SourcePath: filepath.Join(dir, "hive.yaml")}
	cfg.Project.Org = "acme"
	cfg.Project.Repos = []string{"widgets"}
	cfg.Agents = map[string]AgentConfig{"worker": {Backend: "claude", Enabled: true}}

	if err := cfg.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if calls != 1 {
		t.Fatalf("after Save the observer ran %d times, want 1", calls)
	}

	// The per-repository setters save under the same lock.
	off := false
	if changed, err := cfg.SetRepoAutoMergeForRepoAndSave("widgets", &off); err != nil || !changed {
		t.Fatalf("SetRepoAutoMergeForRepoAndSave = %v, %v; want a saved change", changed, err)
	}
	if calls != 2 {
		t.Fatalf("after SetRepoAutoMergeForRepoAndSave the observer ran %d times, want 2", calls)
	}
	if heldDuringCall {
		t.Fatal("the observer ran while the save lock was still held")
	}

	// A save the guard refuses writes nothing, so nothing is reported.
	cfg.Project.Org = ""
	if err := cfg.Save(); err == nil {
		t.Fatal("a save with no project.org was not refused")
	}
	if calls != 2 {
		t.Fatalf("after a refused save the observer ran %d times in all, want still 2", calls)
	}
}

// SnapshotForPublish is the copy the hive takes right after a save, on the
// saving goroutine. It must wait for the save lock, or it ranges over
// cfg.Agents while the next SetAgentPausedAndSave writes it.
func TestSnapshotForPublishWaitsForTheSaveLock(t *testing.T) {
	cfg := &Config{}
	cfg.Project.Org = "acme"
	cfg.Agents = map[string]AgentConfig{"worker": {Backend: "claude", Enabled: true}}

	saveMu.Lock()
	done := make(chan *Config, 1)
	go func() {
		snap, err := cfg.SnapshotForPublish()
		if err != nil {
			t.Errorf("SnapshotForPublish: %v", err)
		}
		done <- snap
	}()
	select {
	case <-done:
		saveMu.Unlock()
		t.Fatal("SnapshotForPublish returned while the save lock was held")
	case <-time.After(100 * time.Millisecond):
	}
	saveMu.Unlock()
	select {
	case snap := <-done:
		if snap == nil || snap.Project.Org != "acme" || len(snap.Agents) != 1 {
			t.Fatalf("snapshot after the lock was released = %+v, want a copy of the config", snap)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SnapshotForPublish did not return after the save lock was released")
	}
}
