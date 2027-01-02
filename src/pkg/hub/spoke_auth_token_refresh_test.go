package hub

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// slowTokenKubectl installs a kubectl that records each call in a file and
// answers the dashboard-token read with token after delay, the shape of a
// secret read on a busy cluster.
func slowTokenKubectl(t *testing.T, delay time.Duration, token string) (calls func() int) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "calls.log")
	b64 := base64.StdEncoding.EncodeToString([]byte(token))
	writeFakeKubectl(t, "#!/bin/sh\necho call >> "+log+"\nsleep "+
		strings.TrimSuffix(delay.String(), "s")+"\nprintf '%s' '"+b64+"'\n")
	return func() int {
		data, err := os.ReadFile(log)
		if err != nil {
			return 0
		}
		return strings.Count(string(data), "call")
	}
}

// waitSpokeProxyAuthLoad blocks until the hive has no token read in flight.
func waitSpokeProxyAuthLoad(t *testing.T, s *HubServer, hiveID string) {
	t.Helper()
	s.spokeProxyAuthMu.Lock()
	load := s.spokeProxyAuthLoads[hiveID]
	s.spokeProxyAuthMu.Unlock()
	if load == nil {
		return
	}
	select {
	case <-load.done:
	case <-time.After(30 * time.Second):
		t.Fatal("token read never finished")
	}
}

// hivecommons/hive#28839: once the memoized token expired, every auth-check
// nginx runs in front of a dashboard request waited for a kubectl secret read,
// and each concurrent one started its own. The auth-check now answers at once
// with the last good token and one background read refreshes it.
func TestSpokeProxyAuthTokenForCheckDoesNotWaitForRefresh(t *testing.T) {
	const readDelay = 2 * time.Second
	calls := slowTokenKubectl(t, readDelay, "new")
	s := authTokenTestHub(t)
	now := time.Now()
	s.spokeProxyAuthMu.Lock()
	s.spokeProxyAuthCache["h1"] = spokeProxyAuthEntry{
		token: "old", expires: now.Add(-time.Second), graceUntil: now.Add(time.Hour),
	}
	s.spokeProxyAuthMu.Unlock()

	const concurrent = 12 // about one board load's worth of parallel requests
	var wg sync.WaitGroup
	waits := make([]time.Duration, concurrent)
	got := make([]string, concurrent)
	for i := 0; i < concurrent; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			start := time.Now()
			got[i] = s.spokeProxyAuthTokenForCheck("h1")
			waits[i] = time.Since(start)
		}(i)
	}
	wg.Wait()
	var slowest time.Duration
	for i := range waits {
		if got[i] != "old" {
			t.Fatalf("auth-check %d got %q, want the last good token while the read runs", i, got[i])
		}
		if waits[i] > slowest {
			slowest = waits[i]
		}
	}
	t.Logf("%d concurrent auth-checks on an expired token, secret read taking %s: slowest waited %s",
		concurrent, readDelay, slowest)
	if slowest >= readDelay/2 {
		t.Fatalf("an auth-check waited %s for a %s secret read; it must not wait for the refresh", slowest, readDelay)
	}

	waitSpokeProxyAuthLoad(t, s, "h1")
	if n := calls(); n != 1 {
		t.Fatalf("kubectl ran %d times for %d concurrent auth-checks, want 1", n, concurrent)
	}
	if tok := s.spokeProxyAuthTokenForCheck("h1"); tok != "new" {
		t.Fatalf("after the background read got %q, want the refreshed token", tok)
	}
	if n := calls(); n != 1 {
		t.Fatalf("a fresh token started another read: kubectl ran %d times", n)
	}
}

// Callers that must not use a stale token (upgrade-proof verification) still
// wait for the fresh read, but concurrent ones share a single kubectl exec.
func TestSpokeProxyAuthTokenSharesOneRead(t *testing.T) {
	calls := slowTokenKubectl(t, time.Second, "fresh")
	s := authTokenTestHub(t)

	const concurrent = 8
	var wg sync.WaitGroup
	got := make([]string, concurrent)
	for i := 0; i < concurrent; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			got[i] = s.spokeProxyAuthToken("h1")
		}(i)
	}
	wg.Wait()
	for i, tok := range got {
		if tok != "fresh" {
			t.Fatalf("caller %d got %q, want fresh", i, tok)
		}
	}
	if n := calls(); n != 1 {
		t.Fatalf("kubectl ran %d times for %d concurrent cold reads, want 1", n, concurrent)
	}
}

// With no usable cached token the auth-check cannot answer early: it waits
// for the read like any other caller rather than sending identity without
// proof.
func TestSpokeProxyAuthTokenForCheckColdWaits(t *testing.T) {
	slowTokenKubectl(t, time.Second, "first")
	s := authTokenTestHub(t)
	if tok := s.spokeProxyAuthTokenForCheck("h1"); tok != "first" {
		t.Fatalf("cold auth-check got %q, want first", tok)
	}

	// Past the grace a stale token is never served: the check waits again.
	s.spokeProxyAuthMu.Lock()
	s.spokeProxyAuthCache["h1"] = spokeProxyAuthEntry{
		token: "ancient", expires: time.Now().Add(-time.Hour), graceUntil: time.Now().Add(-time.Minute),
	}
	s.spokeProxyAuthMu.Unlock()
	if tok := s.spokeProxyAuthTokenForCheck("h1"); tok != "first" {
		t.Fatalf("past-grace auth-check got %q, want the freshly read token", tok)
	}
}
