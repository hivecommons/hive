package github

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// --------------------------------------------------------------------------
// hivecommons/hive#26304 — a failed digest scan must not fall through to
// CREATE.
//
// The bug: when findDigestCommentDetail's LIST read failed — on the reported
// hive, refused below the GitHub API critical reserve — PostAdvisoryDigest
// warned "could not search for existing digest comment, creating new" and
// created a fresh comment anyway, 7 times in 10 minutes. The unread pages may
// hold this hive's own digest, so creating blind is the duplicate-per-cycle
// mechanism of #5507/#5522 again; and while the refusal lasted, the CREATE it
// announced was refused too, so the warn was pure noise. The cycle must fail
// instead and let the next one re-run the scan after the (seconds-away)
// budget reset.
// --------------------------------------------------------------------------

// TestPostAdvisoryDigest_ScanFailureDoesNotCreate is the direct regression
// test: the comment LIST fails outright (a 500 here — any scan failure where
// the partial scan found nothing behaves the same), and the POST that would
// create a replacement digest must never be attempted. Against the old code
// this fails twice: PostAdvisoryDigest returned nil and creates == 1.
func TestPostAdvisoryDigest_ScanFailureDoesNotCreate(t *testing.T) {
	org, repo := "testorg", "testrepo"
	var creates atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/testorg/testrepo/issues/10/comments", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"Server Error"}`))
		case http.MethodPost:
			creates.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 9001})
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv, org, []string{repo})

	err := c.PostAdvisoryDigest(context.Background(), repo, 10, "digest findings for this cycle")
	if err == nil {
		t.Fatal("PostAdvisoryDigest returned nil after the digest scan failed, want the cycle to fail")
	}
	if !strings.Contains(err.Error(), "searching for existing advisory digest comment") {
		t.Fatalf("error = %q, want it to name the failed digest scan", err)
	}
	if n := creates.Load(); n != 0 {
		t.Fatalf("create attempts = %d, want 0 — a failed scan must not fall through to creating a new digest comment", n)
	}
}

// TestPostAdvisoryDigest_ReserveRefusalFailsCycleWithoutForgeWrites
// reproduces the reported conditions (#26304): 148 core calls left, critical
// reserve 250, reset in 4s, caller hive:eval_cycle. The transport refuses the
// scan's LIST read below the reserve, so the cycle must fail with the pacing
// refusal itself (so the caller's rate-limit classification sees it) and no
// request may reach GitHub.
func TestPostAdvisoryDigest_ReserveRefusalFailsCycleWithoutForgeWrites(t *testing.T) {
	now := time.Now()
	resetRESTAccountingForTest(t, now)
	armAPIBudgetFloorsForTest(t, 800, 250)
	RecordRESTRequest("hive:eval_cycle", http.MethodGet, "/repos/projectbluefin/common/issues", http.StatusOK,
		coreRateLimitHeader(148, 7200, now.Add(4*time.Second)))

	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
	}))
	t.Cleanup(srv.Close)
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	c := NewClientForTest(srv.URL, "projectbluefin", []string{"common"}, logger)

	ctx := WithRESTCaller(context.Background(), "hive:eval_cycle")
	err := c.PostAdvisoryDigest(ctx, "common", 1648, "digest findings for this cycle")
	if err == nil {
		t.Fatal("PostAdvisoryDigest returned nil below the critical reserve, want the cycle to fail")
	}
	if !errors.Is(err, ErrPacingShed) {
		t.Fatalf("error = %v, want it to carry the pacing refusal (ErrAPIBudgetReserve matches ErrPacingShed) so the caller classifies it as a rate limit", err)
	}
	if !strings.Contains(err.Error(), "searching for existing advisory digest comment") {
		t.Fatalf("error = %q, want the failed scan named — not a create attempt on a refused write path", err)
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("requests reached GitHub = %d, want 0 — below the critical reserve nothing may spend", n)
	}
}
