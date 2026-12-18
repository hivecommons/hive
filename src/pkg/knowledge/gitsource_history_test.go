package knowledge

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// gitHistoryRepo builds a local repo whose docs/ files have known commit
// times: a.md last touched at t2, sub/b.md at t1.
func gitHistoryRepo(t *testing.T) (dir string, t1, t2 time.Time) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir = t.TempDir()
	t1 = time.Now().Add(-400 * 24 * time.Hour).Truncate(time.Second).UTC()
	t2 = time.Now().Add(-10 * 24 * time.Hour).Truncate(time.Second).UTC()
	write := func(rel, body string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGitAt(t, dir, time.Time{}, "init", "-q")
	write("docs/a.md", "---\nstatus: published\n---\n# A\n")
	write("docs/sub/b.md", "---\nstatus: published\n---\n# B\n")
	runGitAt(t, dir, time.Time{}, "add", ".")
	runGitAt(t, dir, t1, "commit", "-q", "-m", "one")
	write("docs/a.md", "---\nstatus: published\n---\n# A two\n")
	runGitAt(t, dir, t2, "commit", "-q", "-am", "two")
	return dir, t1, t2
}

func runGitAt(t *testing.T, dir string, when time.Time, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1")
	if !when.IsZero() {
		stamp := "@" + strconv.FormatInt(when.Unix(), 10) + " +0000"
		cmd.Env = append(cmd.Env, "GIT_AUTHOR_DATE="+stamp, "GIT_COMMITTER_DATE="+stamp)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
}

// countGitLogRuns wraps gitHistoryRun and counts `git log` history passes.
func countGitLogRuns(t *testing.T) *int {
	t.Helper()
	orig := gitHistoryRun
	n := 0
	gitHistoryRun = func(ctx context.Context, dir string, args ...string) ([]byte, error) {
		if len(args) > 0 && args[0] == "log" {
			n++
		}
		return orig(ctx, dir, args...)
	}
	t.Cleanup(func() { gitHistoryRun = orig })
	return &n
}

func TestGitSourceFreshnessOneHistoryPassPerHead(t *testing.T) {
	dir, t1, t2 := gitHistoryRepo(t)
	logs := countGitLogRuns(t)

	times := newGitCommitTimes(dir, "docs")
	store, err := newFileStore(filepath.Join(dir, "docs"), "docs", slog.Default(), times.snapshot)
	if err != nil {
		t.Fatal(err)
	}
	store.Reindex()
	store.Reindex()
	if *logs != 1 {
		t.Fatalf("history passes for one HEAD = %d, want 1", *logs)
	}

	a, err := store.ReadPage("a")
	if err != nil {
		t.Fatal(err)
	}
	if !a.Updated.Equal(t2) {
		t.Fatalf("a.md freshness = %v, want last commit %v", a.Updated, t2)
	}
	if !strings.Contains(a.ConfidenceReason, "freshness <30d") {
		t.Fatalf("a.md reason = %q, want freshness <30d", a.ConfidenceReason)
	}
	b, err := store.ReadPage("sub/b")
	if err != nil {
		t.Fatal(err)
	}
	if !b.Updated.Equal(t1) {
		t.Fatalf("sub/b.md freshness = %v, want last commit %v (not clone time)", b.Updated, t1)
	}
	if !strings.Contains(b.ConfidenceReason, "freshness >365d") {
		t.Fatalf("sub/b.md reason = %q, want freshness >365d", b.ConfidenceReason)
	}

	// A new HEAD runs exactly one more pass.
	if err := os.WriteFile(filepath.Join(dir, "docs", "sub", "b.md"), []byte("# B two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitAt(t, dir, time.Time{}, "commit", "-q", "-am", "three")
	store.Reindex()
	store.Reindex()
	if *logs != 2 {
		t.Fatalf("history passes after HEAD moved = %d, want 2", *logs)
	}
}

func TestGitSourceFreshnessUnknownWithoutHistory(t *testing.T) {
	dir, _, _ := gitHistoryRepo(t)
	logs := countGitLogRuns(t)

	// A shallow clone has no usable history: no pass, freshness unknown.
	if err := os.WriteFile(filepath.Join(dir, gitDirName, "shallow"), []byte("0000000000000000000000000000000000000000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	times := newGitCommitTimes(dir, "docs")
	store, err := newFileStore(filepath.Join(dir, "docs"), "docs", slog.Default(), times.snapshot)
	if err != nil {
		t.Fatal(err)
	}
	assertUnknownFreshness(t, store)
	if *logs != 0 {
		t.Fatalf("history passes on a shallow clone = %d, want 0", *logs)
	}

	// A failing history command still indexes every page, with unknown freshness.
	if err := os.Remove(filepath.Join(dir, gitDirName, "shallow")); err != nil {
		t.Fatal(err)
	}
	gitHistoryRun = func(context.Context, string, ...string) ([]byte, error) {
		return nil, errors.New("history unavailable")
	}
	store.Reindex()
	assertUnknownFreshness(t, store)
}

func assertUnknownFreshness(t *testing.T, store *FileStore) {
	t.Helper()
	pages := store.ListPages("")
	if len(pages) != 2 {
		t.Fatalf("pages = %d, want 2 (history failure must not drop pages)", len(pages))
	}
	for _, p := range pages {
		f, err := store.ReadPage(p.Slug)
		if err != nil {
			t.Fatal(err)
		}
		if !f.Updated.IsZero() {
			t.Fatalf("%s freshness = %v, want unknown (not the clone time)", f.Slug, f.Updated)
		}
		if strings.Contains(f.ConfidenceReason, "freshness") {
			t.Fatalf("%s reason = %q, want no freshness adjustment", f.Slug, f.ConfidenceReason)
		}
	}
}

func TestParseGitLogCommitTimesFirstOccurrenceWins(t *testing.T) {
	out := []byte("\x00200\x00\ndocs/a.md\x00\x00100\x00\ndocs/a.md\x00docs/b c.md\x00other/x.md\x00")
	got := parseGitLogCommitTimes(out, "docs")
	if len(got) != 2 {
		t.Fatalf("times = %v, want 2 entries under docs/", got)
	}
	if got["a.md"].Unix() != 200 || got["b c.md"].Unix() != 100 {
		t.Fatalf("times = %v", got)
	}
}
