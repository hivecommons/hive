package sessionprune

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDiskPressureRunbookCleanupKeepsLiveState runs the manual cleanup block
// from the DiskPressure runbook against a scratch /data tree. Operators paste
// it on a full volume, so it must remove only idle session directories.
func TestDiskPressureRunbookCleanupKeepsLiveState(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "diskpressure-recovery-runbook.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, after, found := strings.Cut(string(doc), "Stale agent-CLI session-state dirs")
	if !found {
		t.Fatal("session-state cleanup step not found")
	}
	_, after, found = strings.Cut(after, "```bash\n")
	if !found {
		t.Fatal("cleanup code block not found")
	}
	script, _, found := strings.Cut(after, "```")
	if !found {
		t.Fatal("cleanup code block is not closed")
	}

	data := t.TempDir()
	old := time.Now().Add(-30 * 24 * time.Hour)
	const idle = "11111111-1111-1111-1111-111111111111"
	const live = "22222222-2222-2222-2222-222222222222"
	var removed, kept []string
	for _, copilot := range []string{"home/.copilot", "home/agents/scanner/.copilot"} {
		sessions := filepath.Join(data, copilot, "session-state")
		removed = append(removed, filepath.Join(sessions, idle))
		kept = append(kept,
			filepath.Join(data, copilot, "config.json"),
			filepath.Join(data, copilot, "installed-plugins", "plugin"),
			filepath.Join(sessions, live, "events.jsonl"),
		)
	}
	for _, path := range append(append([]string{}, kept...), filepath.Join(removed[0], "events.jsonl"), filepath.Join(removed[1], "events.jsonl")) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Age everything, then freshen only the live session's log: its directory
	// mtime stays old, as it does for a long-running session.
	var paths []string
	if err := filepath.WalkDir(data, func(path string, _ os.DirEntry, err error) error {
		paths = append(paths, path)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		mtime := old
		if filepath.Base(filepath.Dir(path)) == live {
			mtime = time.Now()
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}

	scratch := strings.ReplaceAll(script, "/data/", data+"/")
	if out, err := exec.Command("sh", "-c", scratch).CombinedOutput(); err != nil {
		t.Fatalf("cleanup block failed: %v\n%s", err, out)
	}

	for _, path := range removed {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("idle session %s was not removed (err=%v)", path, err)
		}
	}
	for _, path := range kept {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("cleanup removed live state %s: %v", path, err)
		}
	}
}
