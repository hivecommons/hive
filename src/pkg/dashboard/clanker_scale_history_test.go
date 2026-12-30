package dashboard

// Root-side tests for the per-agent scale history behind the "All agents"
// sparklines (hivecommons/hive#28700): the roster extractor that counts
// instances and busy instances per person+role, the busy-word
// classification it reads, and the endpoint handler that serves the window
// from the deps-held store. The series store's own tests (step compression,
// pruning, the PVC round-trip, the served window) live with it in
// pkg/dashboard/scalehist.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard/scalehist"
)

func TestClankerScaleRowBusy(t *testing.T) {
	busy := []string{
		clankerStateProducing, clankerStateReviewing, codeStateRemediating,
		clankerStateWorking, clankerStateClaiming, clankerStateDelivering,
	}
	for _, state := range busy {
		if !clankerScaleRowBusy(state) {
			t.Errorf("clankerScaleRowBusy(%q) = false, want true: it is one of the six busy words", state)
		}
	}
	for _, state := range []string{clankerStateIdle, clankerStateConnecting, ""} {
		if clankerScaleRowBusy(state) {
			t.Errorf("clankerScaleRowBusy(%q) = true, want false: idle and connecting are not work", state)
		}
	}
}

func TestClankerScaleGroupsCountsInstancesAndBusy(t *testing.T) {
	s := presenceTestServer(t, []string{"reviewer", "scanner"},
		[]config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}, {Login: "alice", Role: "scanner"}})
	// Three presence workers of one person+role: one reviewing (busy), two
	// idle. The roster is the same read the endpoint serves.
	rosterBeat(t, s, `{"role":"reviewer","instance":"worker-1","items":[],"ttl_s":90}`)
	rosterBeat(t, s, `{"role":"reviewer","instance":"worker-2","items":[],"ttl_s":90}`)
	rosterBeat(t, s, `{"role":"reviewer","instance":"worker-3","phase":"reviewing","ttl_s":90,
		"items":[{"repo":"acme/widgets","number":1,"kind":"review","state":"working"}]}`)

	groups := NewClankerScaleRoster(s).ScaleGroups(time.Now())
	key := scalehist.Key("reviewer", "alice")
	got, ok := groups[key]
	if !ok {
		t.Fatalf("group %q missing from %+v", key, groups)
	}
	if got.N != 3 {
		t.Fatalf("instances = %d, want 3", got.N)
	}
	if got.B != 1 {
		t.Fatalf("busy = %d, want 1 (the reviewing worker only)", got.B)
	}
}

func TestHandleClankerScaleHistory(t *testing.T) {
	s := rosterTestServer(t)
	rosterBeat(t, s, `{"role":"reviewer","instance":"worker-1","items":[],"ttl_s":90}`)
	rosterBeat(t, s, `{"role":"reviewer","instance":"worker-2","phase":"reviewing","ttl_s":90,
		"items":[{"repo":"acme/widgets","number":1,"kind":"review","state":"working"}]}`)

	// The sampler's first sample, exactly as scalehist.Run takes it, folded
	// into the store the daemon wires through the Dependencies. The store
	// points at a temp dir so the test never touches a live hive's /data.
	store := scalehist.New(filepath.Join(t.TempDir(), "scale.json"), nil)
	s.deps.ClankerScaleHistory = store
	now := time.Now()
	store.Record(now, NewClankerScaleRoster(s).ScaleGroups(now))

	rec := httptest.NewRecorder()
	clankerScaleHistoryHandler(clankerScaleRoster{s})(rec, httptest.NewRequest(http.MethodGet, "/api/clankers/scale-history", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	var resp scalehist.Response
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body.String())
	}
	if !resp.OK || resp.WindowHours != 24 {
		t.Fatalf("ok/window = %v/%d, want true/24", resp.OK, resp.WindowHours)
	}
	key := scalehist.Key("reviewer", "alice")
	hist, ok := resp.Groups[key]
	if !ok {
		t.Fatalf("group %q not served: %s", key, rec.Body.String())
	}
	if hist.Current != 2 || hist.Min != 2 || hist.Max != 2 {
		t.Fatalf("current/min/max = %d/%d/%d, want 2/2/2: the live roster feeds Current", hist.Current, hist.Min, hist.Max)
	}
	if len(hist.Points) != 1 || hist.Points[0].B != 1 {
		t.Fatalf("points = %+v, want one step with 1 busy of 2", hist.Points)
	}
}

func TestHandleClankerScaleHistoryWithoutStoreServesEmptyWindow(t *testing.T) {
	// A server built without the dependency (tests, stripped-down hives)
	// must answer an honest empty window, not fail.
	s := rosterTestServer(t)
	rec := httptest.NewRecorder()
	clankerScaleHistoryHandler(clankerScaleRoster{s})(rec, httptest.NewRequest(http.MethodGet, "/api/clankers/scale-history", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var resp scalehist.Response
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body.String())
	}
	if !resp.OK || resp.WindowHours != 24 || resp.Groups != nil {
		t.Fatalf("no-store response = %+v, want ok/24h/no groups", resp)
	}
}
