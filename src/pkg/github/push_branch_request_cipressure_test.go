package github

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/cipressure"
)

func TestAdmitPushBranchRequestsUnderCIPressure(t *testing.T) {
	gate := &cipressure.Gate{}
	gate.SetAgeBoost(time.Hour)
	old := pushPressureGate
	pushPressureGate = gate
	t.Cleanup(func() { pushPressureGate = old })

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	write := func(name, repo, branch string, age time.Duration) string {
		t.Helper()
		p := filepath.Join(dir, name)
		data, _ := json.Marshal(PushBranchRequest{Repo: repo, Branch: branch, Dir: "/x"})
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		at := now.Add(-age)
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// The rest-tier request backdates its mtime: the agent controls it, so
	// it must not earn an age boost.
	rest := write("a-rest.json", "o/r", "rest", 3*time.Hour)
	front := write("b-front.json", "o/r", "front", time.Minute)
	approved := write("c-approved.json", "o/r", "refs/heads/approved", time.Minute)
	other := write("d-other.json", "o/other", "rest", time.Minute)
	bad := filepath.Join(dir, "e-bad.json")
	if err := os.WriteFile(bad, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	aged := write("f-aged.json", "o/r", "aged", 3*time.Hour)
	paths := []string{rest, front, approved, other, bad, aged}

	c := NewClientForTest("http://127.0.0.1:1", "o", []string{"r"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	c.SetPushCloseness(func(repo, branch string) cipressure.Closeness {
		switch branch {
		case "approved":
			return cipressure.Closeness{Approved: true, RedChecks: 1}
		case "front":
			return cipressure.Closeness{QueueFront: true}
		}
		return cipressure.Closeness{}
	})

	// The watcher listed the aged request three hours ago; the age boost
	// counts from then.
	c.admitPushBranchRequests([]string{aged}, now.Add(-3*time.Hour))

	// Not saturated: every request in directory order.
	admitted, parked := c.admitPushBranchRequests(paths, now)
	if !reflect.DeepEqual(admitted, paths) || parked != nil {
		t.Fatalf("normal: admitted %v parked %v", admitted, parked)
	}

	gate.SetLevel("o/r", cipressure.LevelSaturated, true)
	admitted, parked = c.admitPushBranchRequests(paths, now)
	// Unsaturated repo and unreadable file first, then closeness order. Three
	// hours since the watcher first saw it lift the aged rest-tier push to the closest tier,
	// where its longer wait puts it ahead of the approved one.
	if want := []string{other, bad, aged, approved, front}; !reflect.DeepEqual(admitted, want) {
		t.Fatalf("saturated admitted %v, want %v", admitted, want)
	}
	if want := []string{rest}; !reflect.DeepEqual(parked, want) {
		t.Fatalf("saturated parked %v, want %v (a backdated mtime earns no boost)", parked, want)
	}

	// A file that leaves the directory loses its first-seen time: one that
	// reappears at the same path waits from scratch.
	c.admitPushBranchRequests([]string{rest, front, approved, other, bad}, now)
	if admitted, _ = c.admitPushBranchRequests(paths, now.Add(time.Minute)); !reflect.DeepEqual(admitted, []string{other, bad, approved, front}) {
		t.Fatalf("re-listed aged request kept its old first-seen time: admitted %v", admitted)
	}

	// The level drops: the parked request is released.
	gate.SetLevel("o/r", cipressure.LevelBusy, true)
	if _, parked = c.admitPushBranchRequests(paths, now); parked != nil {
		t.Fatalf("parked after the level dropped: %v", parked)
	}
}
