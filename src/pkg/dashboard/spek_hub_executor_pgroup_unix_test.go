//go:build !windows

package dashboard

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// The kill for another user's group runs in `sh`, which is dash on the image.
// The fake su-exec drops the user spec and runs that shell command under dash.
func TestSpekHubKillGroupThroughSuExecUnderDash(t *testing.T) {
	dash, err := exec.LookPath("dash")
	if err != nil {
		t.Skip("no dash")
	}
	bin := t.TempDir()
	shim := "#!/bin/sh\nshift 2\nexec " + dash + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "su-exec"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	child := exec.Command(dash, "-c", "sleep 300 & echo ready; wait")
	child.Stdout = w
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	err = child.Start()
	w.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-child.Process.Pid, syscall.SIGKILL)
		_ = child.Wait()
	})
	if err := r.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(r, make([]byte, len("ready\n"))); err != nil {
		t.Fatalf("child never became ready: %v", err)
	}
	if err := spekHubKillGroup(child.Process.Pid, "hive-spek"); err != nil {
		t.Fatalf("spekHubKillGroup: %v", err)
	}
	// EOF only once every holder of the pipe, leader and grandchild, is dead.
	if _, err := io.ReadAll(r); err != nil {
		t.Fatalf("process group survived the kill: %v", err)
	}
}

// A `sh -c` stage that forks a grandchild holding the output pipe: without
// group kill + WaitDelay, cancelling the context kills only sh and Wait blocks
// until the grandchild exits on its own.
func TestSpekHubRunStageCommandKillsGrandchildrenOnCancel(t *testing.T) {
	_, s, _, _ := spekHub(t)
	e := NewSpekHubExecutor(s, config.RunsConfig{Spektacular: config.SpektacularConfig{Enabled: true}}, "copilot", "", nil, nil)
	worktree := t.TempDir()
	pidFile := filepath.Join(worktree, "grandchild.pid")
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	var pid int
	go func() {
		defer close(done)
		_, pid, _ = e.runStageCommand(ctx, worktree, os.Environ(), spekHubStage{runKey: "myorg/repo1#57", stage: StageSpec, gen: 1},
			[]string{"sh", "-c", "sleep 300 & echo $! > " + pidFile + "; wait"})
	}()
	select {
	case <-done:
	case <-time.After(spekHubWaitDelay + 5*time.Second):
		t.Fatal("runStageCommand still blocked after cancel + WaitDelay")
	}
	if pid == 0 {
		t.Fatal("stage process never started")
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("grandchild pid not recorded: %v", err)
	}
	var gpid int
	if _, err := fmt.Sscan(string(raw), &gpid); err != nil || gpid <= 0 {
		t.Fatalf("bad grandchild pid %q: %v", raw, err)
	}
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	timeout := time.After(3 * time.Second)
	for {
		if err := syscall.Kill(gpid, 0); err != nil {
			return
		}
		select {
		case <-tick.C:
		case <-timeout:
			_ = exec.Command("kill", "-9", string(raw)).Run()
			t.Fatalf("grandchild %d survived stage cancellation", gpid)
		}
	}
}

// A stage that exits 0 but leaves a background child holding the output pipe
// must be recorded as a clean exit, and the orphan must not outlive it (it
// would otherwise keep the inherited fence flock).
func TestSpekHubRunStageCommandOrphanHoldingPipeIsCleanExit(t *testing.T) {
	_, s, _, _ := spekHub(t)
	e := NewSpekHubExecutor(s, config.RunsConfig{Spektacular: config.SpektacularConfig{Enabled: true}}, "copilot", "", nil, nil)
	worktree := t.TempDir()
	pidFile := filepath.Join(worktree, "orphan.pid")
	type result struct {
		out []byte
		err error
	}
	resc := make(chan result, 1)
	go func() {
		out, _, err := e.runStageCommand(context.Background(), worktree, os.Environ(), spekHubStage{runKey: "myorg/repo1#58", stage: StageSpec, gen: 1},
			[]string{"sh", "-c", "sleep 300 & echo $! > " + pidFile + "; echo done; exit 0"})
		resc <- result{out, err}
	}()
	var res result
	select {
	case res = <-resc:
	case <-time.After(spekHubWaitDelay + 5*time.Second):
		t.Fatal("runStageCommand blocked on orphan")
	}
	if res.err != nil {
		t.Fatalf("exit 0 with orphan must not fail: %v", res.err)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("orphan pid not recorded: %v", err)
	}
	var opid int
	if _, err := fmt.Sscan(string(raw), &opid); err != nil || opid <= 0 {
		t.Fatalf("bad orphan pid %q: %v", raw, err)
	}
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	timeout := time.After(3 * time.Second)
	for {
		if err := syscall.Kill(opid, 0); err != nil {
			return
		}
		select {
		case <-tick.C:
		case <-timeout:
			_ = syscall.Kill(opid, syscall.SIGKILL)
			t.Fatalf("orphan %d survived stage exit", opid)
		}
	}
}
