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
)

// hivecommons/hive#21138: addActivity persists the feed on a fresh goroutine
// per entry, and every save used to stage through one fixed "<path>.tmp". Under
// a burst the first rename consumed the shared temp file and the others failed
// with "rename activity.json.tmp activity.json: no such file or directory".

func activitySaveHub(t *testing.T) (*ContributeWSHub, *bytes.Buffer, string) {
	t.Helper()
	var logs bytes.Buffer
	dir := t.TempDir()
	h := &ContributeWSHub{
		logger:           slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})),
		persistActivity:  true,
		activityFilePath: filepath.Join(dir, "activity.json"),
	}
	return h, &logs, dir
}

func assertNoActivityTemps(t *testing.T, dir string) {
	t.Helper()
	leftovers, err := filepath.Glob(filepath.Join(dir, "activity.json*.tmp"))
	if err != nil {
		t.Fatalf("globbing temp files: %v", err)
	}
	if len(leftovers) != 0 {
		t.Errorf("save left temp files behind: %v", leftovers)
	}
}

// TestSaveActivity_ConcurrentSavesAllCommit drives the production shape — one
// save goroutine per appended entry — and requires every save to commit with
// no warning, no temp file left behind, and the newest feed on disk.
func TestSaveActivity_ConcurrentSavesAllCommit(t *testing.T) {
	h, logs, dir := activitySaveHub(t)

	const entries = 64
	var wg sync.WaitGroup
	for i := range entries {
		h.activityMu.Lock()
		h.activity = append(h.activity, ActivityEntry{Username: fmt.Sprintf("u%d", i), Action: "joined"})
		h.activityMu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.saveActivity()
		}()
	}
	wg.Wait()

	if logs.Len() != 0 {
		t.Fatalf("concurrent saves logged warnings:\n%s", logs.String())
	}
	data, err := os.ReadFile(h.activityPath())
	if err != nil {
		t.Fatalf("reading committed feed: %v", err)
	}
	var got []ActivityEntry
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("committed feed is not valid JSON: %v", err)
	}
	if len(got) != entries {
		t.Errorf("committed feed has %d entries, want the newest snapshot's %d", len(got), entries)
	}
	assertNoActivityTemps(t, dir)
}

// TestSaveActivity_RenameFailureCleansTemp: when the commit rename fails, the
// unique temp file must not accumulate in the contributors directory.
func TestSaveActivity_RenameFailureCleansTemp(t *testing.T) {
	h, logs, dir := activitySaveHub(t)
	h.activity = []ActivityEntry{{Username: "alice", Action: "joined"}}
	if err := os.MkdirAll(filepath.Join(h.activityPath(), "occupied"), 0o755); err != nil {
		t.Fatalf("building blocking directory: %v", err)
	}

	h.saveActivity()

	if !bytes.Contains(logs.Bytes(), []byte("activity rename failed")) {
		t.Errorf("rename failure was not reported; logs:\n%s", logs.String())
	}
	assertNoActivityTemps(t, dir)
}
