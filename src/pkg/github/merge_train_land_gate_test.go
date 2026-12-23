package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

// newLandGateMergeServer is the merge shape of
// TestMergePRViaMergesUnsignedSquashWithoutDCOGate: a pull request whose
// MergePRVia reaches the PUT, with every read the merge path makes served.
func newLandGateMergeServer(t *testing.T, merges *int) *httptest.Server {
	t.Helper()
	green := greenFixture()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/42":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 42, "state": "open", "title": "Merge the widget", "body": "",
				"user": map[string]any{"login": "alice"},
				"head": map[string]any{"sha": "abc123", "ref": "fix/widget"},
				"base": map[string]any{"ref": "main"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/42/commits":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"sha": "c0", "commit": map[string]any{"message": "Merge the widget"}, "parents": []map[string]any{{"sha": "p"}}}})
		case r.Method == http.MethodPut && r.URL.Path == "/repos/o/r/pulls/42/merge":
			if merges != nil {
				*merges++
			}
			_, _ = w.Write([]byte(`{"sha":"deadbeef","merged":true}`))
		default:
			if green.serveCI(w, r) {
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

// MergePRVia asks the merge train's last tested-tree check as the last thing
// before its merge call: a refusal sends no PUT and reaches the caller with
// the stack's reason on the error chain.
func TestMergePRViaAsksMergeTrainLastCheck(t *testing.T) {
	merges := 0
	srv := newLandGateMergeServer(t, &merges)
	defer srv.Close()
	c := testMergeClient(t, srv.URL)
	c.SetCreditIssueAuthors(func(string) bool { return false })
	var askedRepo, askedHead, askedMethod, askedAuditPath string
	var askedNumber int
	c.SetMergeTrainLandGate(func(ctx context.Context, repo string, number int, head, method, auditPath string) error {
		askedRepo, askedNumber, askedHead, askedMethod, askedAuditPath = repo, number, head, method, auditPath
		return &MergeTrainStackRefusal{Reason: "base-refresh:stack:refused:0/0::merge-result-differs-from-the-tested-tree"}
	}, nil)
	_, err := c.MergePRVia(context.Background(), "o/r", 42, "squash", "", PRAuditPathRelay)
	var refused *MergeTrainStackRefusal
	if !errors.As(err, &refused) || refused.Reason != "base-refresh:stack:refused:0/0::merge-result-differs-from-the-tested-tree" {
		t.Fatalf("MergePRVia err = %v, want a MergeTrainStackRefusal naming the tested tree", err)
	}
	if merges != 0 {
		t.Fatalf("merges = %d, want 0: a refused merge sends no PUT", merges)
	}
	if askedRepo != "o/r" || askedNumber != 42 || askedHead != "abc123" || askedMethod != "squash" || askedAuditPath != PRAuditPathRelay {
		t.Fatalf("last check asked for %s#%d %s %s %s, want o/r#42 at abc123 squash path=%s", askedRepo, askedNumber, askedHead, askedMethod, askedAuditPath, PRAuditPathRelay)
	}
}

// A merge that passes the last check lands and tells the merge train so; with
// no gate installed (a repository that did not opt in, or a test client) the
// merge behaves as before.
func TestMergePRViaTellsMergeTrainLanded(t *testing.T) {
	merges := 0
	srv := newLandGateMergeServer(t, &merges)
	defer srv.Close()
	c := testMergeClient(t, srv.URL)
	c.SetCreditIssueAuthors(func(string) bool { return false })
	var landed []string
	c.SetMergeTrainLandGate(func(context.Context, string, int, string, string, string) error { return nil },
		func(ctx context.Context, repo string, number int) { landed = append(landed, repo) })
	res, err := c.MergePRVia(context.Background(), "o/r", 42, "squash", "", PRAuditPathDashboard)
	if err != nil || !res.Merged || merges != 1 {
		t.Fatalf("MergePRVia = %+v, %v; merges = %d, want one merge", res, err, merges)
	}
	if len(landed) != 1 || landed[0] != "o/r" {
		t.Fatalf("landed = %v, want one note for o/r", landed)
	}
}

// A merge request the merge train's last check refuses is refused with the
// reason: it parks like pending CI — the request file stays queued, no
// attempt is consumed, no denial is recorded — and merges on a later poll
// once the check passes.
func TestMergeRequestWatcher_MergeTrainStackRefusalWaits(t *testing.T) {
	merges := 0
	srv := newMergeMockServer(t, 0, &merges)
	defer srv.Close()
	c := testMergeClient(t, srv.URL)
	refuse := true
	c.SetMergeTrainLandGate(func(context.Context, string, int, string, string, string) error {
		if refuse {
			return &MergeTrainStackRefusal{Reason: "base-refresh:stack:refused:0/0::not-first-in-the-stack"}
		}
		return nil
	}, nil)

	dir := t.TempDir()
	mergeRequestDirForTest = dir
	defer func() { mergeRequestDirForTest = "" }()

	reqPath, err := WriteMergeRequest(dir, MergeRequest{Repo: "o/r", Number: 100, Method: "squash", Agent: "scanner", ExpectSHA: "abc123"})
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessMergeRequestsOnce(context.Background())
	if merges != 0 {
		t.Fatalf("merges = %d, want 0: the stack refuses the merge", merges)
	}
	resp := readMergeResult(t, reqPath)
	if resp.OK || resp.Attempts != 0 || resp.Error != "base-refresh:stack:refused:0/0::not-first-in-the-stack" {
		t.Fatalf("result = %+v, want a wait carrying the stack's reason and no attempt", resp)
	}
	if _, err := os.Stat(reqPath); err != nil {
		t.Fatalf("request file must stay queued while the stack refuses: %v", err)
	}
	for _, suffix := range []string{".denied", ".exhausted", ".bad"} {
		if _, err := os.Stat(reqPath + suffix); !os.IsNotExist(err) {
			t.Fatalf("request was set aside as %s while the stack only refuses it", suffix)
		}
	}

	refuse = false
	c.ProcessMergeRequestsOnce(context.Background())
	if merges != 1 {
		t.Fatalf("merges = %d, want 1 on the next poll once the check passes", merges)
	}
	if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
		t.Fatal("request file should be consumed after the successful merge")
	}
	resp = readMergeResult(t, reqPath)
	if !resp.OK {
		t.Fatalf("result = %+v, want ok", resp)
	}
}

// The wait the watcher parks a stack refusal on has the same poll backoff as
// pending CI: the durable state carries it, so a re-request after a restart
// does not hammer the stack before its next pass.
func TestMergeRequestWatcher_MergeTrainStackRefusalPersistsWaitState(t *testing.T) {
	merges := 0
	srv := newMergeMockServer(t, 0, &merges)
	defer srv.Close()
	c := testMergeClient(t, srv.URL)
	c.SetMergeTrainLandGate(func(context.Context, string, int, string, string, string) error {
		return &MergeTrainStackRefusal{Reason: "base-refresh:stack:refused:0/0::ref-not-proven"}
	}, nil)

	dir := t.TempDir()
	mergeRequestDirForTest = dir
	defer func() { mergeRequestDirForTest = "" }()

	if _, err := WriteMergeRequest(dir, MergeRequest{Repo: "o/r", Number: 100, Method: "squash", Agent: "scanner", ExpectSHA: "abc123"}); err != nil {
		t.Fatal(err)
	}
	c.ProcessMergeRequestsOnce(context.Background())
	st, ok := c.mergeRequestState("o/r", 100, "abc123")
	if !ok {
		t.Fatal("no wait state recorded for the parked request")
	}
	if st.Exhausted {
		t.Fatalf("state = %+v, want a wait, not an exhaustion", st)
	}
	if st.Reason != "base-refresh:stack:refused:0/0::ref-not-proven" {
		t.Fatalf("state = %+v, want the stack's reason recorded", st)
	}
	if st.NextPollAt.Before(st.At) {
		t.Fatalf("state = %+v, want NextPollAt at or after the recording time", st)
	}
	if merges != 0 {
		t.Fatalf("merges = %d, want 0", merges)
	}
}
