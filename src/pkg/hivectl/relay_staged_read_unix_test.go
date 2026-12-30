//go:build unix

package hivectl

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// #27216: the staged config dir is the container's config dir, so whatever
// sits at relay-activity.jsonl there is relay-written, not launcher-written.
// These tests assert the read invariants the hand-back relies on: a link to a
// host path must not be followed out of the stage, a FIFO must not block the
// launch's cleanup, an oversize file must be rejected, and a plain regular
// file must round-trip. They run only on unix because mkfifo/symlink
// semantics are the unix attack surface, readUntrustedFile's tests' shape.

func TestReadStagedFile_RegularFileRoundTrips(t *testing.T) {
	path := filepath.Join(t.TempDir(), relayActivityFileName)
	if err := os.WriteFile(path, []byte("{\"task_id\":\"a\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := readStagedFile(path, 1024)
	if err != nil {
		t.Fatalf("regular file rejected: %v", err)
	}
	if string(data) != "{\"task_id\":\"a\"}\n" {
		t.Fatalf("content mismatch: %q", data)
	}
}

func TestReadStagedFile_SymlinkToAHostFileIsNotFollowed(t *testing.T) {
	// The attack: the container replaces its staged activity file with a
	// link to an absolute host path, and the hand-back copies the target's
	// bytes into the instance dir — staging a host-user-readable file into
	// the next launch's container.
	secret := filepath.Join(t.TempDir(), "host-secret")
	if err := os.WriteFile(secret, []byte("host-only bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), relayActivityFileName)
	if err := os.Symlink(secret, link); err != nil {
		t.Fatal(err)
	}
	data, err := readStagedFile(link, 1024)
	if err == nil {
		t.Fatalf("symlink must be refused, got content %q", data)
	}
	if !errors.Is(err, syscall.ELOOP) {
		t.Fatalf("symlink refusal = %v, want ELOOP from the O_NOFOLLOW open", err)
	}
}

func TestReadStagedFile_FIFODoesNotBlock(t *testing.T) {
	path := filepath.Join(t.TempDir(), relayActivityFileName)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skipf("cannot create FIFO: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := readStagedFile(path, 1024)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("FIFO must be rejected, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("readStagedFile blocked on a FIFO — cleanup would hang on a planted pipe")
	}
}

func TestReadStagedFile_OversizeRejected(t *testing.T) {
	path := filepath.Join(t.TempDir(), relayActivityFileName)
	if err := os.WriteFile(path, []byte(strings.Repeat("a", 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readStagedFile(path, 99); err == nil || !strings.Contains(err.Error(), "cap") {
		t.Fatalf("oversize file must be rejected, got %v", err)
	}
}

// #28142: the auto-update watcher reads the status and control files while the
// container can replace them, and the launch waits for a pass in flight, so a
// FIFO at either name must not block the pass or lead to a restart.
func TestRelayImageUpdateOnceDoesNotBlockOnAPlantedFIFO(t *testing.T) {
	for _, name := range []string{"relay-status.json", relayControlFileName} {
		t.Run(name, func(t *testing.T) {
			h := newRelayImageUpdateTest(t)
			h.status(4242, imageUpdateTestRun, true)
			path := filepath.Join(h.store.dir, name)
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(path, 0o600); err != nil {
				t.Skipf("cannot create FIFO: %v", err)
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				h.updater.once(context.Background())
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatalf("the watcher's pass blocked on a FIFO at %s", name)
			}
			if h.plan.imageUpdateRestart.Load() || h.wasStopped() {
				t.Error("the watcher restarted the relay over a planted FIFO")
			}
		})
	}
}

// TestSyncStagedActivityBackRefusesAPlantedSymlink: a link the container
// planted at the staged activity file's name must not have its target's
// bytes laundered into the instance dir — the pre-launch rows stay, and the
// launch still cleans up with a warning.
func TestSyncStagedActivityBackRefusesAPlantedSymlink(t *testing.T) {
	instance := NewProfileStore(filepath.Join(t.TempDir(), "instance"))
	if err := os.MkdirAll(instance.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	before := "{\"task_id\":\"before-launch\",\"outcome\":\"merged\"}\n"
	if err := os.WriteFile(filepath.Join(instance.dir, relayActivityFileName), []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(t.TempDir(), "host-secret")
	if err := os.WriteFile(secret, []byte("host-only bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	stage := t.TempDir()
	if err := os.Symlink(secret, filepath.Join(stage, relayActivityFileName)); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	plan := rootlessBudgetPlan(&stderr)
	plan.cfg = RelayLaunchConfig{Instance: instance}
	plan.syncStagedActivityBack(&relayLaunchStaging{configStage: stage})

	got, err := os.ReadFile(filepath.Join(instance.dir, relayActivityFileName))
	if err != nil {
		t.Fatalf("instance activity rows after the refused hand-back: %v", err)
	}
	if string(got) != before {
		t.Fatalf("instance activity rows = %q, want the untouched %q — a planted link's target must not land in the instance dir", got, before)
	}
	if !strings.Contains(stderr.String(), "could not read the relay's staged activity rows") {
		t.Fatalf("launch log lacks the refused hand-back warning:\n%s", stderr.String())
	}
}
