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

// A fork failure that begins after init (mid-pass, not at the first fork)
// must also escape Fetch: the salvage loop would otherwise swallow it, log
// per refspec, and leave the sweep forking into the same limit
// (hivecommons/hive#27260).
func TestFetchProcessStartFailureMidPassIsClassified(t *testing.T) {
	m := &TrialMerger{
		Root: t.TempDir(),
		Run: func(_ context.Context, _ string, _ []string, args ...string) (string, int, error) {
			if args[0] == "init" {
				return "", 0, nil
			}
			return "", 0, &os.PathError{Op: "fork/exec", Path: "/usr/bin/git", Err: syscall.EAGAIN}
		},
	}
	err := m.Fetch(context.Background(), "o/r", "https://example.invalid/o/r.git", []string{"main"}, map[int]string{1: "abc"})
	if !IsProcessStartFailure(err) {
		t.Fatalf("Fetch error %v, want the mid-pass fork failure to escape and classify", err)
	}
}

// A fork failure that begins mid-pass — past init and the fetch, at a head
// rev-parse — must escape Pass too: the head loop would otherwise log at
// debug, clear the sweep's episode, and keep forking into the same limit
// (hivecommons/hive#27260).
func TestPassProcessStartFailureMidPassIsClassified(t *testing.T) {
	store, err := NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	store.Observe(Head{Repo: "o/r", Number: 1, Base: "main", SHA: "abc",
		Files: []FileChange{{Path: "a.go", Ranges: []LineRange{{Start: 1, End: 2}}, RangesKnown: true}}})
	m := &TrialMerger{
		Root: t.TempDir(),
		Run: func(_ context.Context, _ string, _ []string, args ...string) (string, int, error) {
			if args[0] == "init" || args[0] == "fetch" {
				return "", 0, nil
			}
			if args[0] == "rev-parse" && args[len(args)-1] == baseRef("main") {
				return "tip\n", 0, nil
			}
			return "", 0, &os.PathError{Op: "fork/exec", Path: "/usr/bin/git", Err: syscall.EAGAIN}
		},
	}
	_, err = m.Pass(context.Background(), "o/r", "https://example.invalid/o/r.git", store, Options{}, 10)
	if !IsProcessStartFailure(err) {
		t.Fatalf("Pass error %v, want the mid-pass fork failure to escape and classify", err)
	}
}
