package scheduler

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// hivecommons/hive#26253: scanner workers are offered the hive's own PRs, so
// a worker can hold a branch the hive opened. The busy guard exempts
// App-authored and adopted rows from the claims ledger and the push window,
// but a worker's hold must keep every hive agent off the branch all the same.
func TestBusyBranchWorkerHoldCoversAppAuthoredRows(t *testing.T) {
	s := &Scheduler{cfg: &config.Config{}}
	asked := map[int]int{}
	s.SetPRWorkerHoldLookup(func(repo string, number int) (string, bool) {
		asked[number]++
		if number == 7 {
			return "danathar#relay-1", true
		}
		return "", false
	})
	busy := s.busyBranchChecker("scanner")

	held := busy(busyBranchRow{Repo: "hivecommons/hive", Number: 7, AppAuthored: true})
	if !strings.Contains(held, "scanner worker") || !strings.Contains(held, "danathar#relay-1") {
		t.Fatalf("an App-authored row a worker holds = %q, want busy naming the worker", held)
	}
	if got := busy(busyBranchRow{Repo: "hivecommons/hive", Number: 7, Adopted: true}); got == "" {
		t.Fatal("an adopted row a worker holds is not busy")
	}
	if got := busy(busyBranchRow{Repo: "hivecommons/hive", Number: 8, AppAuthored: true}); got != "" {
		t.Fatalf("an App-authored row nobody holds = %q, want free as before", got)
	}
	if asked[7] != 2 || asked[8] != 1 {
		t.Fatalf("lookups = %v, want every row asked once", asked)
	}

	// Removing the lookup restores the guard exactly as it was.
	s.SetPRWorkerHoldLookup(nil)
	if got := s.busyBranchChecker("scanner")(busyBranchRow{Repo: "hivecommons/hive", Number: 7, AppAuthored: true}); got != "" {
		t.Fatalf("with no worker-hold lookup an App-authored row = %q, want free", got)
	}
	if got := busyBranchWorkerHeld(""); got == "" {
		t.Fatal("a hold with no holder name still needs a reason")
	}
}
