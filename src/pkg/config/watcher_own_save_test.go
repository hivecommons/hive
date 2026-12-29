package config

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// TestWatcherWaitsForASaveInProgress reproduces the silent revert of
// hivecommons/hive#27780. A save is half way through: the record of what
// this process last wrote already names the new content, and the config file
// still holds the previous save. The watcher fires in that moment. It used
// to take the half-finished save for someone else's edit and load the
// previous values as a reload, which was later applied over the save. It
// must wait for the save to finish and then see its own write.
func TestWatcherWaitsForASaveInProgress(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hive.yaml")
	previous := []byte(minimalValidYAML("previous-save", "ghp_tok"))
	next := []byte(minimalValidYAML("save-in-progress", "ghp_tok"))
	if err := os.WriteFile(path, previous, 0o600); err != nil {
		t.Fatal(err)
	}

	var reloads atomic.Int32
	var reloadedOrg atomic.Value
	w := NewWatcher(path, func(cfg *Config) {
		reloads.Add(1)
		reloadedOrg.Store(cfg.Project.Org)
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	// The save begins: it holds the save lock and has recorded the content
	// it is about to write, as writeLocked does before it writes.
	saveMu.Lock()
	recordProcessWrite(path, sumBytes(next))

	done := make(chan struct{})
	go func() {
		defer close(done)
		w.reload()
	}()

	const settle = 300 * time.Millisecond
	select {
	case <-done:
		saveMu.Unlock()
		t.Fatalf("the watcher did not wait for the save in progress (reloads=%d, org=%v): it read the files half way through the save", reloads.Load(), reloadedOrg.Load())
	case <-time.After(settle):
	}

	// The save finishes.
	if err := os.WriteFile(path, next, 0o600); err != nil {
		saveMu.Unlock()
		t.Fatal(err)
	}
	saveMu.Unlock()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the watcher never finished after the save ended")
	}
	if n := reloads.Load(); n != 0 {
		t.Fatalf("the watcher reloaded %d time(s) with org %v: this process's own save was taken for someone else's edit, and the stale reload would later be applied over it", n, reloadedOrg.Load())
	}
}

// TestWatcherStillReloadsAnOutsideEdit: waiting for the save lock must not
// stop a real outside edit from being loaded.
func TestWatcherStillReloadsAnOutsideEdit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hive.yaml")
	if err := os.WriteFile(path, []byte(minimalValidYAML("ours", "ghp_tok")), 0o600); err != nil {
		t.Fatal(err)
	}
	recordProcessWrite(path, sumBytes([]byte(minimalValidYAML("ours", "ghp_tok"))))
	var got atomic.Value
	w := NewWatcher(path, func(cfg *Config) { got.Store(cfg.Project.Org) }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.reload()
	if got.Load() != nil {
		t.Fatalf("a file holding this process's own save was reloaded as %v", got.Load())
	}
	if err := os.WriteFile(path, []byte(minimalValidYAML("edited-outside", "ghp_tok")), 0o600); err != nil {
		t.Fatal(err)
	}
	w.reload()
	if got.Load() != "edited-outside" {
		t.Fatalf("an outside edit was not reloaded: got %v", got.Load())
	}
}

// TestSupersededByOwnSave: a config read from disk before this process's
// later save is a snapshot of the past, and says so.
func TestSupersededByOwnSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hive.yaml")
	if err := os.WriteFile(path, []byte(minimalValidYAML("first", "ghp_tok")), 0o600); err != nil {
		t.Fatal(err)
	}
	early, err := Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if early.SupersededByOwnSave() {
		t.Fatal("a config just loaded reports it was saved over")
	}
	live, err := Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	live.Project.Name = "changed by a save"
	if err := live.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	if !early.SupersededByOwnSave() {
		t.Error("a config read before this process's save does not report it was saved over")
	}
	if live.SupersededByOwnSave() {
		t.Error("the config that made the save reports it was saved over")
	}
	// An edit from outside is not this process's save.
	if err := os.WriteFile(path, []byte(minimalValidYAML("edited-outside", "ghp_tok")), 0o600); err != nil {
		t.Fatal(err)
	}
	if early.SupersededByOwnSave() {
		t.Error("an outside edit was reported as this process's own save")
	}
}
