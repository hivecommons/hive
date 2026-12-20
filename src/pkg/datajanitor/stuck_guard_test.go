package datajanitor

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestStuckGuardMessageReportsFailedRemovals(t *testing.T) {
	u := Usage{Files: 100}
	guard := GuardStatus{Tripped: true, Stuck: true}
	const want = "532 selected paths could not be removed"
	if got := guardStatusMessage(u, 0, 10, guard, &Report{Failed: 532}); !strings.Contains(got, want) {
		t.Fatalf("message = %q, want it to contain %q", got, want)
	}
	if got := guardStatusMessage(u, 0, 10, guard, &Report{}); strings.Contains(got, "could not be removed") {
		t.Fatalf("message = %q, want no failure sentence without failures", got)
	}
}

func TestGuardReportsStuckDirectories(t *testing.T) {
	forceWalk(t)
	root := t.TempDir()
	s := DefaultSettings(root)
	s.SizeGuardPercent = 0
	s.SizeGuardFiles = 2
	for i := range 12 {
		write(t, filepath.Join(root, "checkouts", "large", fmt.Sprint(i)), "x")
	}
	j := New(s, nil)
	if !j.CheckSize(context.Background()) {
		t.Fatal("guard did not run")
	}
	st := j.Status()
	if !st.SizeGuard.Stuck || len(st.SizeGuard.TopDirs) == 0 {
		t.Fatalf("missing stuck diagnosis: %+v", st.SizeGuard)
	}
	if !strings.Contains(st.SizeGuard.Message, "checkouts") {
		t.Fatalf("message does not name largest directory: %q", st.SizeGuard.Message)
	}
	before := st.SizeGuard.TopDirs[0].Path
	st.SizeGuard.TopDirs[0].Path = "changed"
	if j.Status().SizeGuard.TopDirs[0].Path != before {
		t.Fatal("status exposed mutable directory slice")
	}
}

func TestGuardNamesProtectedTreeAndLevers(t *testing.T) {
	forceWalk(t)
	root := t.TempDir()
	s := DefaultSettings(root)
	s.SizeGuardPercent = 0
	s.SizeGuardFiles = 2
	// agents/sandbox is on DefaultProtectedPaths: the janitor can never remove
	// it, so the message must say so and name the operator's levers.
	for i := range 12 {
		write(t, filepath.Join(root, "agents", "sandbox", "quality-1", fmt.Sprint(i)), "x")
	}
	j := New(s, nil)
	if !j.CheckSize(context.Background()) {
		t.Fatal("guard did not run")
	}
	st := j.Status()
	if !st.SizeGuard.Stuck || len(st.SizeGuard.TopDirs) == 0 {
		t.Fatalf("missing stuck diagnosis: %+v", st.SizeGuard)
	}
	if !st.SizeGuard.TopDirs[0].Protected {
		t.Fatalf("largest dir should be protected: %+v", st.SizeGuard.TopDirs[0])
	}
	if !strings.Contains(st.SizeGuard.Message, "protected") {
		t.Fatalf("message does not say protected: %q", st.SizeGuard.Message)
	}
	if !strings.Contains(st.SizeGuard.Message, "data.janitor.size_guard_files") {
		t.Fatalf("message does not name the config lever: %q", st.SizeGuard.Message)
	}
}

func TestGuardMessageUnchangedWhenNotStuck(t *testing.T) {
	u := Usage{Files: 100}
	guard := GuardStatus{Tripped: true}
	got := guardStatusMessage(u, 0, 10, guard, &Report{FreedFiles: 50})
	if want := GuardMessage(u, 0, 10); got != want {
		t.Fatalf("message = %q, want %q", got, want)
	}
}
