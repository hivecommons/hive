package github

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
)

// The GitHub request watchers on a mixed hive (hivecommons/hive#22102). Every
// case runs its watcher with a nil authorizer, so a request the watcher
// serves is denied (.denied plus a result file) before any API call, and a
// request it leaves for the forge relay is untouched.

const forgeTestRepo = "o/forge"

func onGitHubUnlessForgeRepo(repo string) bool { return repo != forgeTestRepo }

// assertRequestLeft fails unless the request at reqPath is exactly as it was
// dropped: still in place, with no result and no quarantine sibling.
func assertRequestLeft(t *testing.T, reqPath string) {
	t.Helper()
	if _, err := os.Stat(reqPath); err != nil {
		t.Fatalf("request was not left in place: %v", err)
	}
	if _, err := os.Stat(strings.TrimSuffix(reqPath, ".json") + ".result.json"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a result was written for a request left for the forge relay: %v", err)
	}
	for _, suffix := range []string{".denied", ".bad", ".rejected", ".failed"} {
		if _, err := os.Stat(reqPath + suffix); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("request left for the forge relay was renamed %s", suffix)
		}
	}
}

// assertRequestServed fails unless the watcher consumed the request: with a
// nil authorizer it is denied or quarantined, never left in place.
func assertRequestServed(t *testing.T, reqPath string) {
	t.Helper()
	if _, err := os.Stat(reqPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("request was not served, it is still in place: %v", err)
	}
	if _, err := os.Stat(strings.TrimSuffix(reqPath, ".json") + ".result.json"); err != nil {
		t.Errorf("served request has no result: %v", err)
	}
}

// repoCheckCases runs drop for each repo-check setup: nil (today's
// behaviour), and the mixed-hive check with a forge repo and a GitHub repo.
// drop installs check on its client, drops a request for repo, runs one
// watcher pass and returns the request's path.
func repoCheckCases(t *testing.T, drop func(t *testing.T, check RequestRepoOnGitHub, repo string) string) {
	t.Helper()
	t.Run("nil check serves a forge repo as before", func(t *testing.T) {
		assertRequestServed(t, drop(t, nil, forgeTestRepo))
	})
	t.Run("forge repo is left for the forge relay", func(t *testing.T) {
		assertRequestLeft(t, drop(t, onGitHubUnlessForgeRepo, forgeTestRepo))
	})
	t.Run("GitHub repo is served", func(t *testing.T) {
		assertRequestServed(t, drop(t, onGitHubUnlessForgeRepo, "o/r"))
	})
}

func TestRequestRepoOnGitHub_PRWatcher(t *testing.T) {
	created := 0
	srv := newPRMockServer(t, "", &created)
	defer srv.Close()
	repoCheckCases(t, func(t *testing.T, check RequestRepoOnGitHub, repo string) string {
		c := testClient(t, srv.URL)
		c.prAuthz = nil
		c.SetRequestRepoOnGitHub(check)
		dir := t.TempDir()
		old := prRequestDirForTest
		prRequestDirForTest = dir
		t.Cleanup(func() { prRequestDirForTest = old })
		reqPath, err := WritePRRequest(dir, PRRequest{Repo: repo, Head: "scanner/fix-1", Title: "[scanner] fix: thing", Body: "Fixes #1", Agent: "scanner"})
		if err != nil {
			t.Fatal(err)
		}
		c.ProcessPRRequestsOnce(context.Background())
		return reqPath
	})
	if created != 0 {
		t.Fatalf("PRs created = %d, want 0", created)
	}
}

func TestRequestRepoOnGitHub_IssueWatcher(t *testing.T) {
	created := 0
	srv := newIssueMockServer(t, "", &created, nil, nil)
	defer srv.Close()
	repoCheckCases(t, func(t *testing.T, check RequestRepoOnGitHub, repo string) string {
		dir := withIssueDir(t)
		c := testClient(t, srv.URL)
		c.issueAuthz = nil
		c.SetRequestRepoOnGitHub(check)
		reqPath, err := WriteIssueRequest(dir, IssueRequest{Repo: repo, Title: "a valid finding", Body: "A detailed report of the observed defect.", Agent: "a"})
		if err != nil {
			t.Fatal(err)
		}
		c.ProcessIssueRequestsOnce(context.Background())
		return reqPath
	})
	if created != 0 {
		t.Fatalf("issues created = %d, want 0", created)
	}
}

func TestRequestRepoOnGitHub_PushBranchWatcher(t *testing.T) {
	repoCheckCases(t, func(t *testing.T, check RequestRepoOnGitHub, repo string) string {
		c := pushTestClient(t, "http://127.0.0.1:1")
		c.pushBranchAuthz = nil
		c.SetRequestRepoOnGitHub(check)
		calls := withPushExec(t, "cafe1234", nil, "")
		dir := withPushDir(t)
		reqPath, err := WritePushBranchRequest(dir, PushBranchRequest{Repo: repo, Branch: "scanner/fix-1", Dir: t.TempDir(), Agent: "scanner"})
		if err != nil {
			t.Fatal(err)
		}
		c.ProcessPushBranchRequestsOnce(context.Background())
		if len(*calls) != 0 {
			t.Fatalf("%d git calls, want 0", len(*calls))
		}
		return reqPath
	})
}

func TestRequestRepoOnGitHub_ReviewWatcher(t *testing.T) {
	reviewed := 0
	srv := newReviewMockServer(t, &reviewed, nil)
	defer srv.Close()
	repoCheckCases(t, func(t *testing.T, check RequestRepoOnGitHub, repo string) string {
		c := testClient(t, srv.URL) // reviewAuthz stays nil
		c.SetRequestRepoOnGitHub(check)
		dir := withReviewDir(t)
		reqPath, err := WriteReviewRequest(dir, ReviewRequest{Repo: repo, Number: 5, Event: "approve", Agent: "reviewer"})
		if err != nil {
			t.Fatal(err)
		}
		c.ProcessReviewRequestsOnce(context.Background())
		return reqPath
	})
	if reviewed != 0 {
		t.Fatalf("reviews posted = %d, want 0", reviewed)
	}
}

// A sandbox spool's review request for a forge repo stays staged for the
// forge relay, which serves the same staging dir.
func TestRequestRepoOnGitHub_ReviewSandboxSpoolLeftStaged(t *testing.T) {
	reviewed := 0
	srv := newReviewMockServer(t, &reviewed, nil)
	defer srv.Close()
	c := reviewTestClient(t, srv.URL)
	authorized := false
	c.reviewAuthz = func(string, int) error { authorized = true; return nil }
	c.SetRequestRepoOnGitHub(onGitHubUnlessForgeRepo)
	withReviewDir(t)
	manifests := withSandboxSpools(t)
	spool, manifest := newSandboxSpool(t, manifests, "reviewer-spyre", false)

	writeSignedSpoolRequest(t, spool, "r.json", testSpoolKey("reviewer-spyre"), ReviewRequest{Repo: forgeTestRepo, Number: 7, Event: "comment", Body: "card run passed"})
	c.ProcessReviewRequestsOnce(context.Background())

	if reviewed != 0 || authorized {
		t.Fatalf("forge repo's spooled review was served (reviews %d, authorized %v)", reviewed, authorized)
	}
	staging := strings.TrimSuffix(manifest, ".json") + ".d"
	if !stagingHasRequest(staging) {
		t.Fatal("forge repo's spooled review is no longer staged for the forge relay")
	}
}

func TestRequestRepoOnGitHub_MergeWatcher(t *testing.T) {
	merges := 0
	srv := newMergeMockServer(t, 0, &merges)
	defer srv.Close()
	drop := func(t *testing.T, c *Client, repo string) string {
		dir := t.TempDir()
		mergeRequestDirForTest = dir
		t.Cleanup(func() { mergeRequestDirForTest = "" })
		reqPath, err := WriteMergeRequest(dir, MergeRequest{Repo: repo, Number: 42, Agent: "scanner"})
		if err != nil {
			t.Fatal(err)
		}
		c.ProcessMergeRequestsOnce(context.Background())
		return reqPath
	}
	repoCheckCases(t, func(t *testing.T, check RequestRepoOnGitHub, repo string) string {
		c := NewClientForTest(srv.URL, "o", []string{"r"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		c.SetRequestRepoOnGitHub(check) // mergeAuthz stays nil
		return drop(t, c, repo)
	})
	// A forge repo the forge merge selector lands on its own forge stays with
	// the merge watcher, as before.
	t.Run("forge repo routed by the forge merge selector is served", func(t *testing.T) {
		c := NewClientForTest(srv.URL, "o", []string{"r"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		c.SetRequestRepoOnGitHub(onGitHubUnlessForgeRepo)
		c.SetForgeMergeSelector(func(repo string) ForgeMergeFunc {
			if repo != forgeTestRepo {
				return nil
			}
			return func(context.Context, string, int, string, string) error { return nil }
		})
		assertRequestServed(t, drop(t, c, forgeTestRepo))
	})
	if merges != 0 {
		t.Fatalf("merges = %d, want 0", merges)
	}
}
