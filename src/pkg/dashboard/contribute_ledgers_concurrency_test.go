package dashboard

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestContributorTaskLedgerConcurrentSaves(t *testing.T) {
	tests := []struct {
		name   string
		save   func(*ContributeWSHub)
		load   func(*ContributeWSHub)
		record func(*ContributeWSHub, string, time.Time)
		has    func(*ContributeWSHub, string) bool
	}{
		{"failed-tasks", (*ContributeWSHub).saveFailedTasks, (*ContributeWSHub).loadFailedTasks,
			func(h *ContributeWSHub, key string, now time.Time) {
				h.failedTasks[key] = now
				h.consecutiveFailures[key] = 2
			}, func(h *ContributeWSHub, key string) bool {
				return !h.failedTasks[key].IsZero() && h.consecutiveFailures[key] == 2
			}},
		{"completed-tasks", (*ContributeWSHub).saveCompletedTasks, (*ContributeWSHub).loadCompletedTasks,
			func(h *ContributeWSHub, key string, now time.Time) {
				h.completedTasks[key] = now
				h.completedTaskCooldown[key] = 4 * time.Hour
			}, func(h *ContributeWSHub, key string) bool {
				return !h.completedTasks[key].IsZero() && h.completedTaskCooldown[key] == 4*time.Hour
			}},
		{"no-pr-streaks", (*ContributeWSHub).saveNoPRStreaks, (*ContributeWSHub).loadNoPRStreaks,
			func(h *ContributeWSHub, key string, now time.Time) {
				h.noPRStreaks[key] = noPRStreakRecord{Count: 2, LastAt: now}
			}, func(h *ContributeWSHub, key string) bool { return h.noPRStreaks[key].Count == 2 }},
		{"no-work-verdicts", (*ContributeWSHub).saveNoWorkVerdicts, (*ContributeWSHub).loadNoWorkVerdicts,
			func(h *ContributeWSHub, key string, now time.Time) {
				h.noWorkVerdicts[key] = noWorkVerdictRecord{RecordedAt: now, Reason: "nothing to ship"}
			}, func(h *ContributeWSHub, key string) bool { return h.noWorkVerdicts[key].Reason == "nothing to ship" }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			h := ledgerHub(dir)
			var warnings bytes.Buffer
			h.logger = slog.New(slog.NewTextHandler(&warnings, &slog.HandlerOptions{Level: slog.LevelWarn}))
			const count = 50
			var ready, saves sync.WaitGroup
			ready.Add(count)
			start := make(chan struct{})
			now := time.Now()
			for i := range count {
				saves.Go(func() {
					ready.Done()
					<-start
					h.completedMu.Lock()
					tc.record(h, fmt.Sprintf("o/r#%d", 100+i), now)
					h.completedMu.Unlock()
					tc.save(h)
				})
			}
			ready.Wait()
			close(start)
			saves.Wait()
			if warnings.Len() != 0 {
				t.Errorf("unexpected save warnings: %s", &warnings)
			}
			reloaded := ledgerHub(dir)
			tc.load(reloaded)
			for i := range count {
				key := fmt.Sprintf("o/r#%d", 100+i)
				if !tc.has(reloaded, key) {
					t.Errorf("missing or incomplete record for %s after reload", key)
				}
			}
		})
	}
}

type ledgerMarshalFunc func() ([]byte, error)

func (f ledgerMarshalFunc) MarshalJSON() ([]byte, error) { return f() }

func TestContributorTaskLedgerCannotPublishOlderSnapshotLast(t *testing.T) {
	dir := t.TempDir()
	h := ledgerHub(dir)
	path := func() string { return filepath.Join(dir, "ledger.json") }
	var saveMu sync.Mutex
	var saves sync.WaitGroup
	records := []string{"first"}
	marshalingFirst, finishFirst := make(chan struct{}), make(chan struct{})
	saves.Go(func() {
		saveContributorLedger(h, &saveMu, path, func() ledgerMarshalFunc {
			snapshot := records
			return func() ([]byte, error) {
				close(marshalingFirst)
				<-finishFirst
				return json.Marshal(snapshot)
			}
		})
	})
	<-marshalingFirst
	h.completedMu.Lock()
	records = []string{"first", "second"}
	h.completedMu.Unlock()
	saveSecond := func() {
		saveContributorLedger(h, &saveMu, path, func() []string { return records })
	}
	if saveMu.TryLock() {
		// If the first save doesn't own the lock, force the newer write to
		// finish first. The older snapshot must not overwrite it.
		saveMu.Unlock()
		saveSecond()
	} else {
		saves.Go(saveSecond)
	}
	close(finishFirst)
	saves.Wait()

	data, err := os.ReadFile(path())
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data); got != `["first","second"]` {
		t.Fatalf("latest task missing from ledger: %s", got)
	}
}

func TestContributorTaskLedgerDrainLeavesReplacementStateIntact(t *testing.T) {
	dir := t.TempDir()
	outgoing, replacement := ledgerHub(dir), ledgerHub(dir)
	// Represent deletions made by the replacement that must not be resurrected
	// by saves from the outgoing hub's stale maps.
	clear(replacement.completedTasks)
	clear(replacement.failedTasks)
	clear(replacement.noPRStreaks)
	clear(replacement.noWorkVerdicts)
	outgoing.DrainForShutdown()
	replacementSaves := ledgerSaves(replacement)
	for name, old := range ledgerSaves(outgoing) {
		if name == "activity" || name == "task-leases" {
			continue
		}
		t.Run(name, func(t *testing.T) {
			replacementSaves[name].save()
			old.save()
			data, err := os.ReadFile(old.path)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(data); got != `{}` {
				t.Fatalf("outgoing save resurrected records: %s", got)
			}
		})
	}
}
