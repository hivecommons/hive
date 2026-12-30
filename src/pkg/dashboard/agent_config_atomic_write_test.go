package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// The agent-config section writers used to stage their saves through a fixed
// "<path>.tmp" (#28635): a stale directory squatting that name blocked the
// save entirely, and two concurrent saves could rename each other's temp
// file away (#16629 class). They now write through pkg/atomicfile, like the
// sibling section handlers, under agentConfigMu.

// redirectAgentStatsDataDir points the per-agent files root at a temp dir for
// the test's lifetime and returns the dir.
func redirectAgentStatsDataDir(t *testing.T) string {
	t.Helper()
	prev := agentStatsDataDir
	dir := t.TempDir()
	agentStatsDataDir = dir
	t.Cleanup(func() { agentStatsDataDir = prev })
	return dir
}

func putRestrictions(t *testing.T, srv *Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/agents/scanner/restrictions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("name", "scanner")
	markOwnerRequest(req)
	w := httptest.NewRecorder()
	srv.handleAgentConfigRestrictions(w, req)
	return w
}

// A directory squatting the pre-atomicfile fixed temp path must not block the
// restrictions save: the unique temp name never collides with it.
func TestHandleAgentConfigRestrictions_SquattedTmpPathDoesNotBlock(t *testing.T) {
	dir := redirectAgentStatsDataDir(t)
	srv := newFullServer(t)

	restFile := filepath.Join(dir, "scanner", "restrictions.conf")
	if err := os.MkdirAll(restFile+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}

	w := putRestrictions(t, srv, `{"agent":[{"pattern":"*.log","reason":"keep out"}]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, body=%s", w.Code, w.Body.String())
	}
	got, err := os.ReadFile(restFile)
	if err != nil {
		t.Fatalf("restrictions file not written: %v", err)
	}
	if !strings.Contains(string(got), "*.log|keep out") {
		t.Fatalf("restrictions file = %q", got)
	}
}

func putStats(t *testing.T, srv *Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/agents/scanner/stats", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("name", "scanner")
	markOwnerRequest(req)
	w := httptest.NewRecorder()
	srv.handleAgentConfigStats(w, req)
	return w
}

// A directory squatting the pre-atomicfile fixed temp path must not block the
// stats save either.
func TestHandleAgentConfigStats_SquattedTmpPathDoesNotBlock(t *testing.T) {
	dir := redirectAgentStatsDataDir(t)
	srv := newFullServer(t)

	statsFile := filepath.Join(dir, "scanner", "stats.json")
	if err := os.MkdirAll(statsFile+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}

	w := putStats(t, srv, `{"stats":[{"label":"merged","value":1}]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, body=%s", w.Code, w.Body.String())
	}
	raw, err := os.ReadFile(statsFile)
	if err != nil {
		t.Fatalf("stats file not written: %v", err)
	}
	var back struct {
		Stats []map[string]any `json:"stats"`
	}
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("stats file corrupt: %v (%s)", err, raw)
	}
	if len(back.Stats) != 1 || back.Stats[0]["label"] != "merged" {
		t.Fatalf("stats file = %s", raw)
	}
}

// Concurrent restrictions saves must leave a complete file and no temp
// leftovers: the handlers serialize on agentConfigMu and each save stages
// through its own uniquely named temp file.
func TestHandleAgentConfigRestrictions_ConcurrentSaves(t *testing.T) {
	dir := redirectAgentStatsDataDir(t)
	srv := newFullServer(t)

	const n = 32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			w := putRestrictions(t, srv, `{"agent":[{"pattern":"*.log","reason":"racing"}]}`)
			if w.Code != http.StatusOK {
				t.Errorf("concurrent save returned %d: %s", w.Code, w.Body.String())
			}
		}()
	}
	close(start)
	wg.Wait()

	restFile := filepath.Join(dir, "scanner", "restrictions.conf")
	got, err := os.ReadFile(restFile)
	if err != nil {
		t.Fatalf("restrictions file not written: %v", err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(got)), "\n") {
		if line != "*.log|racing" {
			t.Fatalf("restrictions file torn or wrong: %q", got)
		}
	}
	left, _ := filepath.Glob(filepath.Join(dir, "scanner", "*.tmp*"))
	if len(left) != 0 {
		t.Fatalf("leftover temp files: %v", left)
	}
}

// The remaining per-agent/auxiliary writers that moved off the fixed-tmp
// idiom must all ignore a stale directory squatting that name.
func TestAuxiliaryWriters_SquattedTmpPathDoesNotBlock(t *testing.T) {
	t.Run("consolidator counters", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "consolidator-counters.json")
		if err := os.MkdirAll(path+".tmp", 0o755); err != nil {
			t.Fatal(err)
		}
		writeConsolidatorCounters(path, []byte(`{"bundle_grouped":1}`))
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("counters not written: %v", err)
		}
		if string(got) != `{"bundle_grouped":1}` {
			t.Fatalf("counters = %s", got)
		}
	})

	t.Run("ci recovery rollup", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "ci-recovery-rollup.json")
		if err := os.MkdirAll(path+".tmp", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := saveCIRecoveryRollup(path, CIRecoveryRollup{FetchedAt: time.Now()}); err != nil {
			t.Fatalf("rollup save failed: %v", err)
		}
		if _, err := os.ReadFile(path); err != nil {
			t.Fatalf("rollup not written: %v", err)
		}
	})

	t.Run("bulk models snapshot", func(t *testing.T) {
		prev := bulkModelsSnapshotPath
		path := filepath.Join(t.TempDir(), "bulk-models-last.json")
		bulkModelsSnapshotPath = path
		t.Cleanup(func() { bulkModelsSnapshotPath = prev })
		if err := os.MkdirAll(path+".tmp", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := saveBulkModelsSnapshot(bulkModelsSnapshot{At: time.Now(), Agents: map[string]bulkAssignment{"scanner": {Backend: "claude", Model: "sonnet"}}}); err != nil {
			t.Fatalf("snapshot save failed: %v", err)
		}
		if _, err := os.ReadFile(path); err != nil {
			t.Fatalf("snapshot not written: %v", err)
		}
	})

	t.Run("clanker mode entries", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "clanker-mode-entries.json")
		if err := os.MkdirAll(path+".tmp", 0o755); err != nil {
			t.Fatal(err)
		}
		m := newClankerModeEntries(path)
		m.Reconcile(map[string]config.ClankerAction{"org/a": config.ClankerActionClose}, time.Now())
		if _, ok := m.EnteredAt("org/a", config.ClankerActionClose); !ok {
			t.Fatal("entry missing after persist")
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("entries not written: %v", err)
		}
	})

	t.Run("sidebar", func(t *testing.T) {
		prev := sidebarFile
		path := filepath.Join(t.TempDir(), "sidebar.json")
		sidebarFile = path
		t.Cleanup(func() { sidebarFile = prev })
		if err := os.MkdirAll(path+".tmp", 0o755); err != nil {
			t.Fatal(err)
		}
		srv := newFullServer(t)
		srv.saveSidebarToDisk(map[string]any{"order": []any{"overview"}})
		if _, err := os.ReadFile(path); err != nil {
			t.Fatalf("sidebar not written: %v", err)
		}
	})
}
