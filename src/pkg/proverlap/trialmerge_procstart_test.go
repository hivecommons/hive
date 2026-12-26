package proverlap

import (
	"context"
	"errors"
	"os"
	"syscall"
	"testing"
)

// A host that cannot fork git (EAGAIN or ENOMEM from fork/exec) surfaces
// through Fetch as an error IsProcessStartFailure recognises, so the sweep
// can back off instead of warning per repository (hivecommons/hive#27260).
// An ordinary git failure is not one.
func TestFetchProcessStartFailureIsClassified(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.EAGAIN, syscall.ENOMEM} {
		m := &TrialMerger{
			Root: t.TempDir(),
			Run: func(context.Context, string, []string, ...string) (string, int, error) {
				return "", 0, &os.PathError{Op: "fork/exec", Path: "/usr/bin/git", Err: errno}
			},
		}
		err := m.Fetch(context.Background(), "o/r", "https://example.invalid/o/r.git", []string{"main"}, map[int]string{1: "abc"})
		if !IsProcessStartFailure(err) {
			t.Fatalf("errno %v: Fetch error %v is not classified as a process-start failure", errno, err)
		}
	}

	m := &TrialMerger{
		Root: t.TempDir(),
		Run: func(context.Context, string, []string, ...string) (string, int, error) {
			return "fatal: nope", 128, nil
		},
	}
	err := m.Fetch(context.Background(), "o/r", "https://example.invalid/o/r.git", []string{"main"}, map[int]string{1: "abc"})
	if err == nil || IsProcessStartFailure(err) {
		t.Fatalf("git exit 128: Fetch error %v, want a non-process-start failure", err)
	}
	if IsProcessStartFailure(nil) || IsProcessStartFailure(errors.New("resource temporarily unavailable")) {
		t.Fatal("nil or an unwrapped string error must not classify as a process-start failure")
	}
}
