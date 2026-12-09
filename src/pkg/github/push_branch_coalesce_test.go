package github

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

func withPushCIState(t *testing.T, st pushBranchCIState, err error) {
	t.Helper()
	old := pushBranchCIStateFunc
	pushBranchCIStateFunc = func(*Client, context.Context, string, string, string) (pushBranchCIState, error) {
		return st, err
	}
	t.Cleanup(func() { pushBranchCIStateFunc = old })
}

func TestParkPushBranchRequest(t *testing.T) {
	c := pushTestClient(t, "http://127.0.0.1:1")
	path := t.TempDir() + "/req.json"
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return time.Now() }
	cases := []struct {
		name string
		st   pushBranchCIState
		err  error
		want bool
	}{
		{"run in flight parks", pushBranchCIState{HasPR: true, RunInFlight: true}, nil, true},
		{"run completed releases", pushBranchCIState{HasPR: true}, nil, false},
		{"no PR never parks", pushBranchCIState{RunInFlight: true}, nil, false},
		{"answering a failure is exempt", pushBranchCIState{HasPR: true, RunInFlight: true, RunFailed: true}, nil, false},
		{"answering a review ask is exempt", pushBranchCIState{HasPR: true, RunInFlight: true, ReviewAsk: true}, nil, false},
		{"lookup error fails open", pushBranchCIState{HasPR: true, RunInFlight: true}, errors.New("boom"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withPushCIState(t, tc.st, tc.err)
			got := c.parkPushBranchRequest(context.Background(), path, PushBranchRequest{Repo: "o/r"}, "o", "r", "b", now)
			if got != tc.want {
				t.Errorf("parked = %v, want %v", got, tc.want)
			}
		})
	}
	t.Run("park limit releases", func(t *testing.T) {
		withPushCIState(t, pushBranchCIState{HasPR: true, RunInFlight: true}, nil)
		late := func() time.Time { return time.Now().Add(pushBranchParkMax + time.Minute) }
		if c.parkPushBranchRequest(context.Background(), path, PushBranchRequest{Repo: "o/r"}, "o", "r", "b", late) {
			t.Error("request past the park limit was still parked")
		}
	})
}

// A parked request stays in the queue untouched, then pushes once the run ends.
func TestPushBranchRequestWatcher_ParksThenReleases(t *testing.T) {
	c := pushTestClient(t, "http://127.0.0.1:1")
	calls := withPushExec(t, "cafe1234", nil, "")
	dir := withPushDir(t)
	reqPath, err := WritePushBranchRequest(dir, PushBranchRequest{Repo: "o/r", Branch: "scanner/x", Dir: t.TempDir(), Agent: "scanner"})
	if err != nil {
		t.Fatal(err)
	}
	withPushCIState(t, pushBranchCIState{HasPR: true, RunInFlight: true}, nil)
	c.ProcessPushBranchRequestsOnce(context.Background())
	if _, err := os.Stat(reqPath); err != nil {
		t.Fatalf("parked request should stay queued: %v", err)
	}
	for _, call := range *calls {
		if len(call.args) > 1 && call.args[1] == "push" {
			t.Fatal("pushed while the run was in flight")
		}
	}
	withPushCIState(t, pushBranchCIState{HasPR: true}, nil)
	c.ProcessPushBranchRequestsOnce(context.Background())
	if resp := readPushBranchResult(t, reqPath); !resp.OK {
		t.Errorf("released request did not push: %+v", resp)
	}
}
