package knowledge

import (
	"context"
	"fmt"
	"log/slog"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func freshnessGit(t *testing.T, dir string, env []string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func freshnessCommit(t *testing.T, dir, date, file, body string) {
	t.Helper()
	path := filepath.Join(dir, file)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	freshnessGit(t, dir, nil, "add", "--", file)
	freshnessGit(t, dir, []string{"GIT_AUTHOR_DATE=" + date, "GIT_COMMITTER_DATE=" + date}, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", file)
}

func wrapFreshnessGit(t *testing.T) string {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := `#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = log ]; then echo log >> "$TEST_GIT_LOG"; fi
  if [ "$arg" = --unshallow ] && [ "$TEST_FAIL_UNSHALLOW" = 1 ]; then exit 1; fi
done
exec "$TEST_REAL_GIT" "$@"
`
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_REAL_GIT", git)
	t.Setenv("TEST_GIT_LOG", log)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func TestGitSourceFreshnessReindexCachesHistory(t *testing.T) {
	repo := t.TempDir()
	freshnessGit(t, repo, nil, "init")
	freshnessCommit(t, repo, "2020-01-02T03:04:05Z", "one.md", "# One")
	freshnessCommit(t, repo, "2021-02-03T04:05:06Z", "two.md", "# Two")
	log := wrapFreshnessGit(t)
	store, err := newGitSourceFileStore(repo, repo, "test", slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	store.Reindex()
	after, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("unchanged HEAD reran file history: before %q, after %q", before, after)
	}
	assertFreshness(t, store, "one", "2020-01-02T03:04:05Z")
	freshnessCommit(t, repo, "2022-03-04T05:06:07Z", "one.md", "# Updated")
	store.Reindex()
	assertFreshness(t, store, "one", "2022-03-04T05:06:07Z")
}

func assertFreshness(t *testing.T, store *FileStore, slug, want string) {
	t.Helper()
	fact, err := store.ReadPage(slug)
	if err != nil {
		t.Fatal(err)
	}
	if want == "" {
		if !fact.Updated.IsZero() {
			t.Fatalf("%s: updated = %v, want unknown", slug, fact.Updated)
		}
		return
	}
	expected, err := time.Parse(time.RFC3339, want)
	if err != nil {
		t.Fatal(err)
	}
	if !fact.Updated.Equal(expected) {
		t.Fatalf("%s: updated = %v, want %v", slug, fact.Updated, expected)
	}
}

func TestGitSourceFreshnessCloneAndUpdates(t *testing.T) {
	remote := t.TempDir()
	freshnessGit(t, remote, nil, "init")
	freshnessCommit(t, remote, "2020-01-02T03:04:05Z", "docs/old.md", "---\nstatus: approved\nimported: 2099-01-01T00:00:00Z\n---\n# Old")
	freshnessCommit(t, remote, "2021-02-03T04:05:06Z", "docs/new.md", "# New")
	clone := filepath.Join(t.TempDir(), "clone")
	freshnessGit(t, "", nil, "clone", "--", remote, clone)
	store, err := newGitSourceFileStore(filepath.Join(clone, "docs"), clone, "docs", slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	assertFreshness(t, store, "old", "2020-01-02T03:04:05Z")
	old, err := store.ReadPage("old")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(old.ConfidenceReason, "freshness >365d") {
		t.Fatalf("confidence must use the file commit, not imported timestamp: %q", old.ConfidenceReason)
	}
	assertFreshness(t, store, "new", "2021-02-03T04:05:06Z")

	freshnessCommit(t, remote, "2022-03-04T05:06:07Z", "docs/new.md", "# New updated")
	freshnessGit(t, clone, nil, "pull", "--ff-only")
	store.Reindex()
	assertFreshness(t, store, "old", "2020-01-02T03:04:05Z")
	assertFreshness(t, store, "new", "2022-03-04T05:06:07Z")

	freshnessCommit(t, remote, "2019-01-01T00:00:00Z", "docs/new.md", "# Clock skew")
	freshnessGit(t, clone, nil, "pull", "--ff-only")
	store.Reindex()
	assertFreshness(t, store, "new", "2019-01-01T00:00:00Z")

	if err := os.WriteFile(filepath.Join(clone, "docs", "untracked.md"), []byte("# Untracked"), 0o644); err != nil {
		t.Fatal(err)
	}
	store.Reindex()
	assertFreshness(t, store, "untracked", "")
}

func TestGitSourceFreshnessShallowAndBrokenHistory(t *testing.T) {
	remote := t.TempDir()
	freshnessGit(t, remote, nil, "init")
	freshnessCommit(t, remote, "2020-01-02T03:04:05Z", "old.md", "# Old")
	freshnessCommit(t, remote, "2021-02-03T04:05:06Z", "new.md", "# New")
	clone := filepath.Join(t.TempDir(), "clone")
	freshnessGit(t, "", nil, "clone", "--depth=1", "--", "file://"+remote, clone)
	store, err := newGitSourceFileStore(clone, clone, "docs", slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	assertFreshness(t, store, "old", "")
	if err := gitSourceEnsureFullHistory(context.Background(), clone, "file://"+remote, "main"); err == nil {
		t.Fatal("unvalidated history fetch unexpectedly succeeded")
	}
	freshnessGit(t, clone, nil, "fetch", "--unshallow")
	store.Reindex()
	assertFreshness(t, store, "old", "2020-01-02T03:04:05Z")
	if err := os.RemoveAll(filepath.Join(clone, ".git")); err != nil {
		t.Fatal(err)
	}
	store.Reindex()
	assertFreshness(t, store, "old", "")
}

func TestGitSourceSyncFailureInterval(t *testing.T) {
	gs := NewGitSource(GitSourceConfig{Name: "test"}, t.TempDir(), slog.Default())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := gs.Sync(ctx); err == nil {
		t.Fatal("canceled sync succeeded")
	}
	if !gs.Info().FailureSince.IsZero() {
		t.Fatal("cancellation must not start a failure interval")
	}
	if err := gs.Sync(context.Background()); err == nil {
		t.Fatal("missing clone sync succeeded")
	}
	first := gs.Info().FailureSince
	if first.IsZero() {
		t.Fatal("failure interval was not recorded")
	}
	_ = gs.Sync(context.Background())
	if !gs.Info().FailureSince.Equal(first) {
		t.Fatal("repeated failure reset the interval")
	}
	_ = gs.Sync(ctx)
	if !gs.Info().FailureSince.Equal(first) {
		t.Fatal("canceled sync changed the failure interval")
	}
}

func TestGitSourceInitAndSyncWithCompleteHistory(t *testing.T) {
	t.Setenv("HIVE_ALLOW_PRIVATE_GIT_SOURCE", "true")
	t.Setenv("NO_PROXY", "127.0.0.1,localhost")
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	work := filepath.Join(root, "work")
	freshnessGit(t, "", nil, "init", "--bare", remote)
	freshnessGit(t, remote, nil, "symbolic-ref", "HEAD", "refs/heads/main")
	if err := os.Mkdir(work, 0o755); err != nil {
		t.Fatal(err)
	}
	freshnessGit(t, work, nil, "init")
	freshnessCommit(t, work, "2020-01-02T03:04:05Z", "docs/old.md", "# Old")
	freshnessCommit(t, work, "2021-02-03T04:05:06Z", "docs/new.md", "# New")
	freshnessGit(t, work, nil, "push", remote, "HEAD:refs/heads/main")
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(&cgi.Handler{
		Path: git,
		Args: []string{"http-backend"},
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"},
	})
	defer server.Close()
	url := server.URL + "/remote.git"
	gs := NewGitSource(GitSourceConfig{Name: "docs", URL: url, Branch: "main", Subpath: "docs"}, t.TempDir(), slog.Default())
	if err := gs.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertFreshness(t, gs.Store(), "old", "2020-01-02T03:04:05Z")
	assertFreshness(t, gs.Store(), "new", "2021-02-03T04:05:06Z")

	freshnessCommit(t, work, "2022-03-04T05:06:07Z", "docs/new.md", "# Updated")
	freshnessGit(t, work, nil, "push", remote, "HEAD:refs/heads/main")
	if err := gs.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertFreshness(t, gs.Store(), "old", "2020-01-02T03:04:05Z")
	assertFreshness(t, gs.Store(), "new", "2022-03-04T05:06:07Z")

	freshnessGit(t, gs.cloneDir, nil, "config", "remote.origin.url", server.URL+"/missing.git")
	if err := gs.Sync(context.Background()); err == nil || gs.Info().FailureSince.IsZero() {
		t.Fatal("failed sync did not start a failure interval")
	}
	if gs.Info().HistoryOnly {
		t.Fatal("pull failure reported as history-only")
	}
	freshnessGit(t, gs.cloneDir, nil, "config", "remote.origin.url", url)
	if err := gs.Sync(context.Background()); err != nil || !gs.Info().FailureSince.IsZero() {
		t.Fatalf("successful sync did not clear failure interval: %v", err)
	}

	shallow := filepath.Join(t.TempDir(), "shallow")
	freshnessGit(t, "", nil, "clone", "--depth=1", "--", "file://"+remote, shallow)
	freshnessGit(t, shallow, nil, "config", "remote.origin.url", url)
	reused := &GitSource{
		config:   GitSourceConfig{Name: "docs", URL: url, Branch: "main", Subpath: "docs"},
		cloneDir: shallow,
		indexDir: filepath.Join(shallow, "docs"),
		logger:   slog.Default(),
	}
	if err := reused.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertFreshness(t, reused.Store(), "old", "2020-01-02T03:04:05Z")

	failedUnshallow := filepath.Join(t.TempDir(), "shallow")
	freshnessGit(t, "", nil, "clone", "--depth=1", "--", "file://"+remote, failedUnshallow)
	freshnessGit(t, failedUnshallow, nil, "config", "remote.origin.url", url)
	wrapFreshnessGit(t)
	t.Setenv("TEST_FAIL_UNSHALLOW", "1")
	reused.cloneDir = failedUnshallow
	reused.indexDir = filepath.Join(failedUnshallow, "docs")
	if err := reused.Init(context.Background()); err != nil {
		t.Fatalf("init after unshallow failure: %v", err)
	}
	assertFreshness(t, reused.Store(), "old", "")
	freshnessCommit(t, work, "2023-04-05T06:07:08Z", "docs/later.md", "# Later")
	freshnessGit(t, work, nil, "push", remote, "HEAD:refs/heads/main")
	if err := reused.Sync(context.Background()); err == nil || reused.Info().FailureSince.IsZero() {
		t.Fatalf("unshallow failure did not start a failure interval: %v", err)
	}
	if !reused.Info().HistoryOnly {
		t.Fatal("unshallow-only failure not reported as history-only")
	}
	assertFreshness(t, reused.Store(), "later", "")
	t.Setenv("TEST_FAIL_UNSHALLOW", "")
	if err := reused.Sync(context.Background()); err != nil || !reused.Info().FailureSince.IsZero() {
		t.Fatalf("successful sync did not clear failure interval: %v", err)
	}
	assertFreshness(t, reused.Store(), "later", "2023-04-05T06:07:08Z")
}

func TestGitSourceHistoryFetchKeepsPartialCloneFilter(t *testing.T) {
	remote := t.TempDir()
	freshnessGit(t, remote, nil, "init", "-b", "main")
	freshnessGit(t, remote, nil, "config", "uploadpack.allowFilter", "true")
	freshnessCommit(t, remote, "2020-01-02T03:04:05Z", "docs/old.md", "# Old")
	freshnessCommit(t, remote, "2021-02-03T04:05:06Z", "big/blob.bin", strings.Repeat("x", 4096))
	historic := exec.Command("git", "rev-parse", "HEAD:big/blob.bin")
	historic.Dir = remote
	historicBlob, err := historic.Output()
	if err != nil {
		t.Fatal(err)
	}
	freshnessCommit(t, remote, "2022-03-04T05:06:07Z", "big/blob.bin", strings.Repeat("y", 4096))
	freshnessCommit(t, remote, "2023-04-05T06:07:08Z", "docs/new.md", "# New")
	url := "file://" + remote
	ctx := context.Background()

	sparse := filepath.Join(t.TempDir(), "sparse")
	freshnessGit(t, "", nil, "clone", "--depth=1", "--filter=blob:none", "--sparse", "--branch", "main", "--", url, sparse)
	args := gitSourceHistoryFetchArgs(ctx, sparse, url, "main")
	want := []string{"fetch", "--unshallow", "--filter=blob:none", "--", url, "main"}
	if strings.Join(args, " ") != strings.Join(want, " ") {
		t.Fatalf("sparse args = %v, want %v", args, want)
	}
	freshnessGit(t, sparse, nil, args...)
	if shallow, err := gitIsShallow(sparse); err != nil || shallow {
		t.Fatalf("sparse clone still shallow: %v %v", shallow, err)
	}
	cmd := exec.Command("git", "rev-list", "--objects", "--missing=print", "HEAD")
	cmd.Dir = sparse
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "?"+strings.TrimSpace(string(historicBlob))) {
		t.Fatal("unshallow fetched historical blobs; partial clone filter was dropped")
	}

	full := filepath.Join(t.TempDir(), "full")
	freshnessGit(t, "", nil, "clone", "--depth=1", "--branch", "main", "--", url, full)
	if args := gitSourceHistoryFetchArgs(ctx, full, url, "main"); strings.Contains(strings.Join(args, " "), "--filter") {
		t.Fatalf("full clone args unexpectedly filtered: %v", args)
	}
	freshnessGit(t, full, nil, "config", "remote.origin.partialclonefilter", "blob:none --upload-pack=evil")
	if args := gitSourceHistoryFetchArgs(ctx, full, url, "main"); strings.Contains(strings.Join(args, " "), "--filter") {
		t.Fatalf("untrusted filter accepted: %v", args)
	}
}

func freshnessLogCalls(t *testing.T, log string) int {
	t.Helper()
	data, err := os.ReadFile(log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Count(string(data), "log\n")
}

// A reindex at a new HEAD must run one history command for the whole tree,
// not one `git log` per file.
func TestGitSourceFreshnessOneHistoryPassPerHead(t *testing.T) {
	repo := t.TempDir()
	freshnessGit(t, repo, nil, "init")
	files := []string{"a.md", "b.md", "c.md", "docs/d.md", "docs/e.md"}
	for i, file := range files {
		freshnessCommit(t, repo, fmt.Sprintf("202%d-01-02T03:04:05Z", i), file, "# "+file)
	}
	log := wrapFreshnessGit(t)
	store, err := newGitSourceFileStore(repo, repo, "test", slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if got := freshnessLogCalls(t, log); got != 1 {
		t.Fatalf("initial index ran %d history commands for %d files, want 1", got, len(files))
	}
	assertFreshness(t, store, "a", "2020-01-02T03:04:05Z")
	assertFreshness(t, store, "docs/e", "2024-01-02T03:04:05Z")

	store.Reindex()
	if got := freshnessLogCalls(t, log); got != 1 {
		t.Fatalf("unchanged HEAD ran %d history commands in total, want 1", got)
	}

	freshnessCommit(t, repo, "2025-03-04T05:06:07Z", "b.md", "# b updated")
	store.Reindex()
	if got := freshnessLogCalls(t, log); got != 2 {
		t.Fatalf("new HEAD ran %d history commands in total, want 2", got)
	}
	assertFreshness(t, store, "b", "2025-03-04T05:06:07Z")
	assertFreshness(t, store, "a", "2020-01-02T03:04:05Z")
}

func TestParseGitHistoryTimes(t *testing.T) {
	// Newest commit first: a path named like a timestamp, a path with a
	// newline, an empty commit, then an older commit touching a.md again.
	raw := "\x00200\x00\n1795973501\x00we\nird.md\x00a.md\x00" +
		"\x00150\x00" +
		"\x00100\x00\na.md\x00old.md\x00"
	times, err := parseGitHistoryTimes(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{"1795973501": 200, "we\nird.md": 200, "a.md": 200, "old.md": 100}
	if len(times) != len(want) {
		t.Fatalf("times = %v, want %v", times, want)
	}
	for path, seconds := range want {
		if got := times[path]; !got.Equal(time.Unix(seconds, 0)) {
			t.Fatalf("%q = %v, want %d", path, got, seconds)
		}
	}
	if _, err := parseGitHistoryTimes(strings.NewReader("\x00nope\x00\na.md\x00")); err == nil {
		t.Fatal("malformed commit time accepted")
	}
}
