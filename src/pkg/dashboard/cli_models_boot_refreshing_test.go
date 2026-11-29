package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// bootBackendEntry is the slice of one /api/config/backends entry the
// boot-refresh tests read. Discovery is a pointer so "absent" is testable.
type bootBackendEntry struct {
	ID         string `json:"id"`
	Fallback   bool   `json:"fallback"`
	Stale      bool   `json:"stale"`
	StaleAt    string `json:"stale_at"`
	Refreshing bool   `json:"refreshing"`
	Discovery  *struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
		Stale bool   `json:"stale"`
	} `json:"discovery"`
}

// bootBackendsEntry serves /api/config/backends and returns the entry for
// backend. Every other CLI backend is pre-cached so the handler starts no
// background probe for them.
func bootBackendsEntry(t *testing.T, s *Server, backend string) bootBackendEntry {
	t.Helper()
	for _, b := range []string{"claude", "copilot", "gemini", "goose", "codex", agyBackendID, ompBackendID, bobBackendID} {
		if b == backend {
			continue
		}
		s.cliModels.set(b, cliModelResult{models: []string{"placeholder"}, fallback: true})
	}
	w := httptest.NewRecorder()
	s.handleBackends(w, httptest.NewRequest("GET", "/api/config/backends", nil))
	var backends []bootBackendEntry
	if err := json.Unmarshal(w.Body.Bytes(), &backends); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, b := range backends {
		if b.ID == backend {
			return b
		}
	}
	t.Fatalf("%s entry missing from /api/config/backends", backend)
	return bootBackendEntry{}
}

// blockingCopilotHelper swaps the SDK helper for one that holds every probe
// until release is closed, then answers with a clean catalog. started closes
// when the first probe is running, so a test can look at the boot response
// while the background refresh is genuinely in flight.
func blockingCopilotHelper(t *testing.T) (started, release chan struct{}) {
	t.Helper()
	started = make(chan struct{})
	release = make(chan struct{})
	var once sync.Once
	swapSDKHelper(t, func(ctx context.Context, token string) ([]byte, error) {
		once.Do(func() { close(started) })
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return []byte(`{"models":[{"id":"gpt-5.4","policyState":"enabled"},{"id":"claude-opus-5.5","policyState":"enabled"}]}`), nil
	})
	return started, release
}

// waitRefreshDone blocks until the background refresh for backend has
// finished, so the test ends with no goroutine still using the seams.
func waitRefreshDone(t *testing.T, c *cliModelCache, backend string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		busy := c.refreshing[backend]
		c.mu.Unlock()
		if !busy {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("background refresh for %s never finished", backend)
}

// TestQueryCLIModelsForBoot_LastGoodReplayIsRefreshingNotFailed: just after a
// restart the dashboard replays the persisted last-good catalog while the
// first background probe runs. Nothing has failed, so the result must read
// as refreshing: no discovery error, no "discovery" failure block on the
// wire, no audit row. Before the fix the replay carried "discovery refresh
// running in background" as its discoveryErr, so failed() was true, the
// handler emitted discovery {ok:false}, and the picker labelled a healthy
// hive "cached CLI catalog, 12m ago, refresh failing" after every restart.
func TestQueryCLIModelsForBoot_LastGoodReplayIsRefreshingNotFailed(t *testing.T) {
	t.Setenv("COPILOT_GITHUB_TOKEN", "")
	now := time.Date(2026, 10, 14, 13, 11, 0, 0, time.UTC)
	seed := newLastGoodTestCache(t, &now)
	seed.set("copilot", cliModelResult{models: []string{"gpt-5.4"}})

	started, release := blockingCopilotHelper(t)
	c := newCLIModelCacheAt(func() time.Time { return now.Add(12 * time.Minute) })
	s := &Server{cliModels: c, logger: testLogger(), audit: &AuditLog{lastAction: map[string]time.Time{}}}
	since := time.Now().Add(-time.Minute)
	released := false
	defer func() {
		if !released {
			close(release)
		}
		waitRefreshDone(t, c, "copilot")
	}()

	r := s.queryCLIModelsForBoot("copilot")
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("background refresh never reached the SDK probe")
	}
	if r.failed() || r.discoveryErr != "" {
		t.Fatalf("a boot replay while the first refresh runs is not a failure: discoveryErr=%q", r.discoveryErr)
	}
	if !r.refreshing || !r.stale || r.fallback || !equalStrings(r.models, []string{"gpt-5.4"}) {
		t.Fatalf("boot must replay the persisted catalog as refreshing: %+v", r)
	}
	if !r.staleAt.Equal(now) {
		t.Fatalf("staleAt = %v, want %v", r.staleAt, now)
	}

	b := bootBackendsEntry(t, s, "copilot")
	if b.Discovery != nil {
		t.Fatalf("refreshing replay must not carry a discovery failure block: %+v", *b.Discovery)
	}
	if !b.Refreshing || !b.Stale || b.Fallback || b.StaleAt != "2026-10-14T13:11:00Z" {
		t.Fatalf("copilot entry = %+v", b)
	}
	if got := s.audit.RecentWithPrefixSince(since, "model_discovery"); len(got) != 0 {
		t.Fatalf("a boot replay must not be audited: %+v", got)
	}

	// The refresh answers cleanly: the next request is live and plain.
	close(release)
	released = true
	waitRefreshDone(t, c, "copilot")
	live := s.queryCLIModelsForBoot("copilot")
	if live.refreshing || live.stale || live.failed() || live.fallback {
		t.Fatalf("after the refresh the list must be live: %+v", live)
	}
	if got := s.audit.RecentWithPrefixSince(since, "model_discovery"); len(got) != 0 {
		t.Fatalf("a clean first probe after boot is not a recovery: %+v", got)
	}
}

// TestQueryCLIModelsForBoot_StaticListIsRefreshingNotFailed: with no
// persisted catalog, boot serves the static list while the first refresh
// runs. That is the same "not known yet" state, not a failure: before the fix
// it carried discoveryErr "discovery refresh running in background" and the
// picker said "model discovery failed, showing fallback list".
func TestQueryCLIModelsForBoot_StaticListIsRefreshingNotFailed(t *testing.T) {
	t.Setenv("COPILOT_GITHUB_TOKEN", "")
	now := time.Date(2026, 10, 14, 13, 23, 0, 0, time.UTC)
	c := newLastGoodTestCache(t, &now)
	started, release := blockingCopilotHelper(t)
	s := &Server{cliModels: c, logger: testLogger(), audit: &AuditLog{lastAction: map[string]time.Time{}}}
	defer func() {
		close(release)
		waitRefreshDone(t, c, "copilot")
	}()

	r := s.queryCLIModelsForBoot("copilot")
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("background refresh never reached the SDK probe")
	}
	if r.failed() || r.discoveryErr != "" {
		t.Fatalf("the static list served while the first refresh runs is not a failure: discoveryErr=%q", r.discoveryErr)
	}
	if !r.refreshing || !r.fallback || r.stale || len(r.models) == 0 {
		t.Fatalf("boot must serve the static list as refreshing: %+v", r)
	}

	b := bootBackendsEntry(t, s, "copilot")
	if b.Discovery != nil {
		t.Fatalf("refreshing static list must not carry a discovery failure block: %+v", *b.Discovery)
	}
	if !b.Refreshing || !b.Fallback || b.Stale {
		t.Fatalf("copilot entry = %+v", b)
	}
	if got := s.audit.RecentWithPrefixSince(time.Now().Add(-time.Minute), "model_discovery"); len(got) != 0 {
		t.Fatalf("a boot static list must not be audited: %+v", got)
	}
}

// TestQueryCLIModelsForBoot_RealRefreshFailureStaysFailing: once a probe has
// actually failed and the last-good catalog is served because of it, the
// state is a real failure. It keeps the error, the discovery {ok:false}
// block the picker turns into "refresh failing", and its audit row, and it
// never reads as refreshing.
func TestQueryCLIModelsForBoot_RealRefreshFailureStaysFailing(t *testing.T) {
	t.Setenv("COPILOT_GITHUB_TOKEN", "")
	now := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	c := newLastGoodTestCache(t, &now)
	c.set("copilot", cliModelResult{models: []string{"gpt-5.4"}})
	swapSDKHelper(t, func(ctx context.Context, token string) ([]byte, error) {
		return nil, errors.New("sdk helper timed out after 20s and was killed")
	})
	s := &Server{cliModels: c, logger: testLogger(), audit: &AuditLog{lastAction: map[string]time.Time{}}}
	since := time.Now().Add(-time.Minute)

	now = now.Add(cliModelCacheTTL + time.Second) // expire the clean entry
	failed := s.queryCLIModels("copilot")
	if !failed.failed() || !failed.stale || failed.refreshing || !strings.Contains(failed.discoveryErr, "the refresh failed") {
		t.Fatalf("a failed probe over a last-good catalog is a stale failure: %+v", failed)
	}

	r := s.queryCLIModelsForBoot("copilot") // cache hit: the failed result
	if !r.failed() || !r.stale || r.refreshing {
		t.Fatalf("boot path must keep serving the real failure: %+v", r)
	}
	b := bootBackendsEntry(t, s, "copilot")
	if b.Refreshing || !b.Stale || b.Discovery == nil || b.Discovery.OK || !b.Discovery.Stale ||
		!strings.Contains(b.Discovery.Error, "timed out after 20s") {
		t.Fatalf("copilot entry = %+v (discovery %+v)", b, b.Discovery)
	}
	if got := s.audit.RecentWithPrefixSince(since, auditActionModelDiscoveryFailed); len(got) != 1 {
		t.Fatalf("a real refresh failure must audit once, got %+v", got)
	}
}

// TestQueryCLIModelsForBoot_BobNeverRefreshing: bob's single auto sentinel
// is authoritative and has nothing to discover, so it is never a boot
// stand-in. A persisted last-good copy of it must not turn it into a stale,
// refreshing replay, and the cache still fills for model validation.
func TestQueryCLIModelsForBoot_BobNeverRefreshing(t *testing.T) {
	now := time.Date(2026, 10, 14, 13, 23, 0, 0, time.UTC)
	seed := newLastGoodTestCache(t, &now)
	seed.set(bobBackendID, cliModelResult{models: dedupeModels(bobStaticModels)})
	if _, ok := seed.lastGoodFor(bobBackendID); !ok {
		t.Fatal("fixture: bob's sentinel must be persisted as last-good")
	}

	c := newCLIModelCacheAt(func() time.Time { return now.Add(time.Minute) })
	s := &Server{cliModels: c, logger: testLogger()}
	r := s.queryCLIModelsForBoot(bobBackendID)
	if r.refreshing || r.stale || r.fallback || r.failed() || !equalStrings(r.models, dedupeModels(bobStaticModels)) {
		t.Fatalf("bob must be served as its authoritative sentinel: %+v", r)
	}
	waitRefreshDone(t, c, bobBackendID)
	if _, ok := c.get(bobBackendID); !ok {
		t.Fatal("bob's cache entry must still be filled for model validation")
	}
	if b := bootBackendsEntry(t, s, bobBackendID); b.Refreshing || b.Stale || b.Discovery != nil {
		t.Fatalf("bob entry = %+v", b)
	}
}
