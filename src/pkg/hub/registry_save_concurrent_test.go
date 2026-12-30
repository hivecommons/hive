package hub

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// Concurrent saveRegistryNow calls must all succeed (#28635): they used to
// stage through one fixed "<path>.tmp", so the debounced save loop racing a
// synchronous handler flush (registry delete) could rename the other
// writer's temp file away and report a failed save — the #16629 class, in
// the steady-state window every accepted heartbeat arms.
func TestSaveRegistryNowConcurrentSavesSucceed(t *testing.T) {
	regDir := t.TempDir()
	srv := newHubServerForTest(t, withRegistryPath(filepath.Join(regDir, "hub-registry.json")))

	srv.mu.Lock()
	srv.registry.Hives = append(srv.registry.Hives, RegistryEntry{ID: "hive-racer"})
	srv.mu.Unlock()

	const n = 64
	var wg sync.WaitGroup
	errs := make(chan error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := srv.saveRegistryNow(); err != nil {
				errs <- err
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent save failed: %v", err)
	}

	raw, err := os.ReadFile(srv.regPath())
	if err != nil {
		t.Fatalf("read registry back: %v", err)
	}
	var reloaded Registry
	if err := json.Unmarshal(raw, &reloaded); err != nil {
		t.Fatalf("registry corrupt after concurrent saves: %v", err)
	}
	if len(reloaded.Hives) != 1 || reloaded.Hives[0].ID != "hive-racer" {
		t.Fatalf("reloaded registry = %+v, want the one hive written", reloaded)
	}
	left, _ := filepath.Glob(filepath.Join(regDir, "*.tmp*"))
	if len(left) != 0 {
		t.Fatalf("leftover temp files: %v", left)
	}
}
