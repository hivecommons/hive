package testutil

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// sleepBaseline is the number of `time.Sleep(` occurrences in *_test.go files
// under src/pkg and src/cmd at the commit that introduced this ratchet
// (measured with the same substring count TestSleepRatchet uses, so comments
// count too — exactly like `grep -o 'time\.Sleep(' | wc -l`).
//
// It is a ratchet, not a target: the count may go DOWN freely — lower this
// constant when you remove sleeps so the ratchet keeps biting — but it must
// never go UP. A new wait in a test should be testutil.Eventually (or a
// channel / WaitGroup when a goroutine you own can signal directly); a fixed
// sleep is only acceptable for a deliberate "nothing happens during this
// window" negative wait, and that still needs a comment saying so.
// v5→v6 union adds existing test sleeps from the merged trees (#10738).
// +1 for the one-second fallback-hold wait in model_limit_headroom_test.go
// (#26668), which has no signal to wait on.
// +1 for the your-turn listing hold-open wait in your_turn_lane_test.go
// (#28793): the ask has to land after the listing starts holding it open and
// the handler exposes no hook for that, so there is no signal to wait on.
// Lowered to the actual 203 count: the v6 tip this branch merged (94d9f007,
// #26367 rework) already measures 203 — the count dropped upstream of this
// branch while the constant still read 204 there — so the ratchet is
// lowered here to keep biting.
// +7 for the crux agent/sessionbackend port (#29505, the #29050 slice): the
// package's test files come over verbatim from hivecommons/crux so the next
// drift report counts the package identical, and crux — a separate module
// that cannot import this repo's testutil — polls with its own 20ms
// eventually loop and holds deliberate negative windows (a cut connection,
// a flooded retry loop, a stuck app) with fixed sleeps. Rewriting them here
// would break the byte parity the port exists to establish, so the union
// carries crux's existing waits the way the v5→v6 union carried v5's
// (#10738).
// +4 for the crux agent/tmuxcompat port (#29527, the #29050 slice): the
// package's test files come over verbatim from hivecommons/crux so the next
// drift report counts the package identical. Three are the package's own
// 10–20ms poll loops (waitContains, host.eventually, term.wait) — crux is a
// separate module that cannot import this repo's testutil, so it polls with
// its own loop — and one holds the deliberate negative window that floods a
// dead-server retry loop before the listener closes (server_log_test.go).
// Rewriting them here would break the byte parity the port exists to
// establish, so the union carries crux's existing waits the way the
// sessionbackend slice did (#29505).
const sleepBaseline = 215

// sleepCall is the literal the ratchet counts. Kept as a constant so the
// message and the count cannot drift apart.
const sleepCall = "time.Sleep("

// sleepRatchetRoots are the trees the ratchet walks, relative to this
// package's directory (src/internal/testutil): the root module's pkg and cmd
// trees and the nested Crux module (src/crux, hivecommons/hive#13536), whose
// agent tests hold most of the count. src/test is the integration suite,
// which is not part of the PR gate and is deliberately excluded.
var sleepRatchetRoots = []string{
	filepath.Join("..", "..", "pkg"),
	filepath.Join("..", "..", "cmd"),
	filepath.Join("..", "..", "crux"),
}

// TestSleepRatchet fails when the number of time.Sleep calls in the unit-test
// trees exceeds sleepBaseline. Fixed sleeps are timing margins: they add wall
// clock to every PR-gate run and are still the first thing to flake on a
// loaded runner (9 of 21 flaky-test tickets before this ratchet were exactly
// that). Runs in well under a second: it is a file walk and a substring count.
func TestSleepRatchet(t *testing.T) {
	perFile := map[string]int{}
	total, files := 0, 0
	for _, root := range sleepRatchetRoots {
		err := filepath.WalkDir(root, ratchetWalk(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			files++
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if n := strings.Count(string(data), sleepCall); n > 0 {
				perFile[filepath.ToSlash(path)] = n
				total += n
			}
			return nil
		}))
		if err != nil {
			t.Fatalf("walking %s: %v", root, err)
		}
	}
	// Fail closed: a walk that saw no test files at all means the ratchet is
	// running from the wrong directory and would otherwise pass vacuously.
	if files == 0 {
		t.Fatalf("no _test.go files found under %v — is the test running from src/internal/testutil?", sleepRatchetRoots)
	}

	switch {
	case total > sleepBaseline:
		t.Fatalf("%d %q calls in *_test.go under %v, above the baseline of %d.\n"+
			"Do not add fixed sleeps to tests: wait on the observable condition with "+
			"testutil.Eventually (or close a channel / sync.WaitGroup when the goroutine is yours). "+
			"If the sleep is a deliberate negative wait, keep it, comment why, and remove another "+
			"sleep so the total does not grow.\n%s",
			total, sleepCall, sleepRatchetRoots, sleepBaseline, topSleepFiles(perFile))
	case total < sleepBaseline:
		t.Logf("%d %q calls, below the baseline of %d — lower sleepBaseline in "+
			"internal/testutil/sleep_ratchet_test.go to %d so the ratchet keeps biting",
			total, sleepCall, sleepBaseline, total)
	}
}

// topSleepFiles renders the files with the most sleeps, most first, so the
// failure message points at where to look rather than just at a number.
func topSleepFiles(perFile map[string]int) string {
	const show = 10
	type entry struct {
		path string
		n    int
	}
	entries := make([]entry, 0, len(perFile))
	for p, n := range perFile {
		entries = append(entries, entry{p, n})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].n != entries[j].n {
			return entries[i].n > entries[j].n
		}
		return entries[i].path < entries[j].path
	})
	if len(entries) > show {
		entries = entries[:show]
	}
	var b strings.Builder
	b.WriteString("files with the most sleeps:\n")
	for _, e := range entries {
		fmt.Fprintf(&b, "  %3d  %s\n", e.n, e.path)
	}
	return b.String()
}
