package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/issueclaim"
)

// TestClaimRequest_LoserBacksOffWithoutWriting pins the fix for
// hivecommons/hive#21860: a replica that loses the atomic claim race writes
// NO ownership label and no stage. Before the fix the label was written
// before the ledger check, so the loser left hive/claimed-by-scanner-4 behind
// while its sibling's claim was live, and both replicas worked the issue.
func TestClaimRequest_LoserBacksOffWithoutWriting(t *testing.T) {
	var labelPosts, stagePosts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/42":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"number":42,"labels":[]}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels"):
			atomic.AddInt32(&labelPosts, 1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[{"name":"hive/claimed-by-scanner"}]`)
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "stage"):
			atomic.AddInt32(&stagePosts, 1)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := issueTestClient(t, srv.URL)
	dir := withIssueDir(t)
	c.SetIssueClaimCommit(func(context.Context, string, int, string) (bool, string, error) {
		return false, "scanner-2", nil
	})

	reqPath, err := WriteIssueRequest(dir, IssueRequest{
		Kind: "claim", Repo: "o/r", Number: 42, Agent: "scanner-4",
	})
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessIssueRequestsOnce(context.Background())

	if got := atomic.LoadInt32(&labelPosts); got != 0 {
		t.Fatalf("losing replica wrote %d ownership label(s), want 0", got)
	}
	if got := atomic.LoadInt32(&stagePosts); got != 0 {
		t.Fatalf("losing replica wrote %d stage fact(s), want 0", got)
	}
	if _, err := os.Stat(reqPath + ".denied"); err != nil {
		t.Fatalf("losing claim should be denied terminally, not retried: %v", err)
	}
	result, err := os.ReadFile(strings.TrimSuffix(reqPath, ".json") + ".result.json")
	if err != nil {
		t.Fatalf("read result: %v", err)
	}
	if !strings.Contains(string(result), "back off") || !strings.Contains(string(result), "scanner-2") {
		t.Fatalf("result does not explain the backoff: %s", result)
	}
}

// TestClaimRequest_WinnerWritesSharedLaneLabel checks the other half: the one
// replica that wins the atomic gate writes the lane's SINGLE label
// (hive/claimed-by-scanner), not a per-replica one, and does so after the
// gate.
func TestClaimRequest_WinnerWritesSharedLaneLabel(t *testing.T) {
	var gotLabels []string
	var committed int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/42":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"number":42,"labels":[]}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels"):
			var body []string
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotLabels = append(gotLabels, body...)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[{"name":"hive/claimed-by-scanner"}]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := issueTestClient(t, srv.URL)
	dir := withIssueDir(t)
	c.SetIssueClaimLane(claims.ReplicaBase)
	c.SetIssueClaimCommit(func(_ context.Context, _ string, _ int, agent string) (bool, string, error) {
		atomic.AddInt32(&committed, 1)
		if agent != "scanner-2" {
			t.Errorf("gate called for agent %q, want the requesting replica", agent)
		}
		return true, "", nil
	})

	if _, err := WriteIssueRequest(dir, IssueRequest{
		Kind: "claim", Repo: "o/r", Number: 42, Agent: "scanner-2",
	}); err != nil {
		t.Fatal(err)
	}
	c.ProcessIssueRequestsOnce(context.Background())

	if atomic.LoadInt32(&committed) != 1 {
		t.Fatalf("atomic gate calls = %d, want 1", committed)
	}
	if strings.Join(gotLabels, ",") != "hive/claimed-by-scanner" {
		t.Fatalf("labels = %v, want the single shared lane label", gotLabels)
	}
}

// TestRemoveSiblingReplicaLabels_KeepsLaneLabel covers the in-progress sweep
// path: an issue at stage/020-claimed is skipped by the lapsed-claim sweep, so
// the live claim's sweep must remove a sibling replica's label itself while
// keeping the holder's shared lane label.
func TestRemoveSiblingReplicaLabels_KeepsLaneLabel(t *testing.T) {
	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	c.SetIssueClaimLane(claims.ReplicaBase)
	fake.mu.Lock()
	labels := []string{"stage/020-claimed", "hive/claimed-by-scanner", "hive/claimed-by-scanner-2"}
	fake.truth[1] = append([]string(nil), labels...)
	fake.mu.Unlock()

	removed := removeSiblingReplicaLabels(context.Background(), c, "acme/widgets", 1, labels,
		issueclaim.Claim{Identity: "scanner", Kind: string(claims.KindAgent)}, nil)
	if strings.Join(removed, ",") != "hive/claimed-by-scanner-2" {
		t.Fatalf("removed %v, want only the sibling replica label", removed)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if got := strings.Join(fake.removed[1], ","); got != "hive/claimed-by-scanner-2" {
		t.Fatalf("server removals = %q", got)
	}
	if got := strings.Join(fake.truth[1], ","); got != "stage/020-claimed,hive/claimed-by-scanner" {
		t.Fatalf("lane label lost: %q", got)
	}
}

// TestApplyClaimedByLabel_ReplacesSiblingReplicaLabels covers cleanup of the
// debris a lost race already left behind (open issue with both
// hive/claimed-by-scanner and hive/claimed-by-scanner-2): applying the lane's
// claim removes the sibling's label and keeps exactly one.
func TestApplyClaimedByLabel_ReplacesSiblingReplicaLabels(t *testing.T) {
	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	c.SetIssueClaimLane(claims.ReplicaBase)
	fake.mu.Lock()
	fake.truth[21903] = []string{"stage/020-claimed", "hive/claimed-by-scanner-2"}
	fake.mu.Unlock()

	claim := claims.Claim{Repo: "acme/widgets", Issue: 21903, Holder: "scanner", Kind: claims.KindAgent}
	removed, added, err := c.ApplyClaimedByLabel(context.Background(), "acme/widgets", 21903, claim)
	if err != nil {
		t.Fatal(err)
	}
	if !added || strings.Join(removed, ",") != "hive/claimed-by-scanner-2" {
		t.Fatalf("removed %v added %v, want the sibling replica label replaced by the lane label", removed, added)
	}
	fake.mu.Lock()
	if got := strings.Join(fake.added[21903], ","); got != "hive/claimed-by-scanner" {
		fake.mu.Unlock()
		t.Fatalf("added %q, want hive/claimed-by-scanner", got)
	}
	// A second replica applying its own claim is idempotent: it wants the
	// same lane label, so there is nothing to add and nothing to remove.
	fake.truth[21904] = []string{"hive/claimed-by-scanner"}
	fake.mu.Unlock()
	removed, added, err = c.ApplyClaimedByLabel(context.Background(), "acme/widgets", 21904,
		claims.Claim{Holder: "scanner-4", Kind: claims.KindAgent})
	if err != nil || added || len(removed) != 0 {
		t.Fatalf("sibling replica apply: removed %v added %v err %v, want a no-op", removed, added, err)
	}
}
