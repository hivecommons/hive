package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// recordInitialEnumerationGaps swaps initialEnumerationAfter for a recorder
// that returns an already-satisfied channel, so a paced first pass completes
// instantly while the test observes the gaps it would have taken.
func recordInitialEnumerationGaps(t *testing.T) *[]time.Duration {
	t.Helper()
	gaps := &[]time.Duration{}
	prev := initialEnumerationAfter
	initialEnumerationAfter = func(d time.Duration) <-chan time.Time {
		*gaps = append(*gaps, d)
		ch := make(chan time.Time, 1)
		ch <- time.Now()
		return ch
	}
	t.Cleanup(func() { initialEnumerationAfter = prev })
	return gaps
}

// newEmptyRepoServer serves "[]" for every endpoint under each repo, so an
// enumeration pass over many repos completes without fixtures.
func newEmptyRepoServer(t *testing.T, org string, repos []string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	for _, repo := range repos {
		mux.HandleFunc("/repos/"+org+"/"+repo+"/", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("[]"))
		})
	}
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func TestEnumerateActionableFirstPassStaggered(t *testing.T) {
	org := "testorg"
	repos := []string{"r1", "r2", "r3", "r4", "r5"}
	server := newEmptyRepoServer(t, org, repos)
	// The claim is process-level (a rebuilt client must not re-arm the
	// stagger), so this test claims the process's first pass itself: any
	// earlier enumeration in the test binary has spent it.
	resetInitialEnumerationForTest()
	c := newTestClient(t, server, org, repos)
	gaps := recordInitialEnumerationGaps(t)

	// First pass: a gap before every repo but the first. The pass result is
	// not asserted — the empty server answers [] to everything, and the
	// point under test is the pacing of the walk, not its findings.
	if _, err := c.EnumerateActionable(context.Background()); err != nil {
		t.Logf("first EnumerateActionable: %v (not under test)", err)
	}
	if len(*gaps) != len(repos)-1 {
		t.Fatalf("first pass gaps = %d, want %d (one before every repo but the first)", len(*gaps), len(repos)-1)
	}
	for i, g := range *gaps {
		if g < initialEnumerationGap || g > initialEnumerationGap+initialEnumerationJitter {
			t.Errorf("gap %d = %v, want within [%v, %v]", i, g, initialEnumerationGap, initialEnumerationGap+initialEnumerationJitter)
		}
	}

	// Second pass: the stagger is a bringup rule, not a steady-state tax.
	before := len(*gaps)
	if _, err := c.EnumerateActionable(context.Background()); err != nil {
		t.Logf("second EnumerateActionable: %v (not under test)", err)
	}
	if len(*gaps) != before {
		t.Errorf("second pass added %d gaps, want 0", len(*gaps)-before)
	}

	// A rebuilt client must not re-arm it either (#26772 review): every
	// rebuild path (credential rotation, the config watcher, heartbeat
	// credential delivery) constructs a fresh Client, and the claim lives
	// at process level, so the replacement's first pass is not the
	// process's first pass.
	rebuilt := newTestClient(t, server, org, repos)
	if _, err := rebuilt.EnumerateActionable(context.Background()); err != nil {
		t.Logf("rebuilt client EnumerateActionable: %v (not under test)", err)
	}
	if len(*gaps) != before {
		t.Errorf("rebuilt client's first pass added %d gaps, want 0 (the stagger must not re-arm on a client rebuild)", len(*gaps)-before)
	}
}

func TestEnumerateActionableSmallRepoListNotPaced(t *testing.T) {
	// A repo list at or below the threshold is not a bringup burst; its
	// first pass must not be delayed (this is also what keeps the existing
	// small-fixture enumeration tests fast).
	org := "testorg"
	repos := []string{"r1", "r2"}
	server := newEmptyRepoServer(t, org, repos)
	c := newTestClient(t, server, org, repos)
	gaps := recordInitialEnumerationGaps(t)

	if _, err := c.EnumerateActionable(context.Background()); err != nil {
		t.Logf("EnumerateActionable: %v (not under test)", err)
	}
	if len(*gaps) != 0 {
		t.Errorf("gaps = %d, want 0 for a %d-repo list (threshold %d)", len(*gaps), len(repos), initialEnumerationMinRepos)
	}
}

func TestPaceInitialEnumerationYieldsOnCancel(t *testing.T) {
	c := &Client{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	c.paceInitialEnumeration(ctx)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("cancelled context took %v to yield, want immediate", elapsed)
	}
}
