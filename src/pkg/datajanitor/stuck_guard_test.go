package datajanitor

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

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

func TestGuardMessageUnchangedWhenNotStuck(t *testing.T) {
	u := Usage{Files: 100}
	guard := GuardStatus{Tripped: true}
	got := guardStatusMessage(u, 0, 10, guard, &Report{FreedFiles: 50})
	if want := GuardMessage(u, 0, 10); got != want {
		t.Fatalf("message = %q, want %q", got, want)
	}
}
