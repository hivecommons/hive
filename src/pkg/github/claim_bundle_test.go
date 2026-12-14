package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

// Correlation-first dispatch (hivecommons/hive#22416): a `claim` on a child
// whose work bundle is formable lands on the bundle's root.

func claimBundleServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/o/r/issues/") &&
			!strings.Contains(strings.TrimPrefix(r.URL.Path, "/repos/o/r/issues/"), "/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"number":`+strings.TrimPrefix(r.URL.Path, "/repos/o/r/issues/")+`,"labels":[]}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[{"name":"hive/claimed-by-architect"}]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// claimBundleRun processes one claim of o/r#102 by architect with the given
// gate and ledger, and returns the result file and the numbers the ledger
// was asked to claim.
func claimBundleRun(t *testing.T, gate IssueClaimBundle, ledgerWins func(number int) (bool, string)) (IssueResponse, string, []int) {
	t.Helper()
	c := issueTestClient(t, claimBundleServer(t).URL)
	dir := withIssueDir(t)
	var mu sync.Mutex
	var committed []int
	c.SetIssueClaimCommit(func(_ context.Context, _ string, number int, _ string) (bool, string, error) {
		mu.Lock()
		committed = append(committed, number)
		mu.Unlock()
		won, holder := ledgerWins(number)
		return won, holder, nil
	})
	c.SetIssueClaimBundle(gate)

	reqPath, err := WriteIssueRequest(dir, IssueRequest{Kind: "claim", Repo: "o/r", Number: 102, Agent: "architect"})
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessIssueRequestsOnce(context.Background())

	raw, err := os.ReadFile(strings.TrimSuffix(reqPath, ".json") + ".result.json")
	if err != nil {
		t.Fatalf("read result: %v", err)
	}
	var resp IssueResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode result %s: %v", raw, err)
	}
	return resp, string(raw), committed
}

func bundleGate(bundle ClaimBundle) IssueClaimBundle {
	return func(_ context.Context, repo string, number int, agent string) (ClaimBundle, bool) {
		if repo != "o/r" || number != 102 || agent != "architect" {
			return ClaimBundle{}, false
		}
		return bundle, true
	}
}

func TestClaimRequest_CorrelatedChildClaimLandsOnTheBundleRoot(t *testing.T) {
	gate := bundleGate(ClaimBundle{Root: 100, Children: []int{101, 102}, Note: "ONE PR: Fixes #101, Fixes #102"})
	resp, raw, committed := claimBundleRun(t, gate, func(int) (bool, string) { return true, "" })

	if len(committed) != 1 || committed[0] != 100 {
		t.Fatalf("ledger claims = %v, want only the root #100 (the child is covered by the root's claim)", committed)
	}
	if !resp.OK || resp.Number != 100 || resp.RedirectedFrom != 102 {
		t.Fatalf("result = %s, want ok on #100 redirected from #102", raw)
	}
	if len(resp.BundleChildren) != 2 || resp.BundleChildren[0] != 101 || resp.BundleChildren[1] != 102 ||
		!strings.Contains(resp.BundleNote, "Fixes #101, Fixes #102") {
		t.Fatalf("result = %s, want the bundle's children and note", raw)
	}
}

func TestClaimRequest_RootHeldElsewhereClaimsTheChildAsAsked(t *testing.T) {
	gate := bundleGate(ClaimBundle{Root: 100, Children: []int{101, 102}, Note: "bundle"})
	resp, raw, committed := claimBundleRun(t, gate, func(number int) (bool, string) {
		if number == 100 {
			return false, "fixer"
		}
		return true, ""
	})

	if len(committed) != 2 || committed[0] != 100 || committed[1] != 102 {
		t.Fatalf("ledger claims = %v, want the root tried, then the child", committed)
	}
	if !resp.OK || resp.Number != 102 || resp.RedirectedFrom != 0 || resp.BundleNote != "" {
		t.Fatalf("result = %s, want a plain claim of #102 (hold, don't refuse)", raw)
	}
}

func TestClaimRequest_ChildHeldForAnotherBundleIsRefused(t *testing.T) {
	gate := bundleGate(ClaimBundle{HeldFor: "o/r#102 is held for the work bundle on o/r#100 (root claimed by fixer)"})
	resp, raw, committed := claimBundleRun(t, gate, func(int) (bool, string) { return true, "" })

	if len(committed) != 0 {
		t.Fatalf("ledger claims = %v, want none: the child is covered by fixer's bundle", committed)
	}
	if resp.OK || !strings.Contains(raw, "held for the work bundle on o/r#100") {
		t.Fatalf("result = %s, want a refusal naming the bundle", raw)
	}
}
