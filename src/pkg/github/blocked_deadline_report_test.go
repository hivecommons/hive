package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// When a recheck date lifts `blocked`, a worker's "blocked" report from before
// that date is answered (hivecommons/hive#27483). The dashboard reads that from
// BlockerClosedAt, so the lift records the date there.
func TestLiftingABlockOnItsRecheckDateAnswersTheReport(t *testing.T) {
	oldWaits := HoldSourcesPath
	HoldSourcesPath = filepath.Join(t.TempDir(), HoldSourcesFile)
	t.Cleanup(func() { HoldSourcesPath = oldWaits })
	past := time.Date(2026, 12, 24, 13, 1, 37, 0, time.UTC)
	future := time.Now().Add(10 * 24 * time.Hour).UTC().Truncate(time.Second)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/9602/comments":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 1, "user": map[string]any{"login": "worker"}, "body": BlockedOutsideEventMarker("an upstream release", past)}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/9603/comments":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 1, "user": map[string]any{"login": "worker"}, "body": BlockedOutsideEventMarker("an upstream release", future)}})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/timeline"):
			// The move reads who applied `blocked` before it claims the
			// label is the hive's: the relay applied this one.
			_, _ = io.WriteString(w, `[{"event":"labeled","created_at":"2026-12-23T10:00:00Z","label":{"name":"blocked"},"actor":{"login":"`+testBot+`","type":"Bot"}}]`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/labels/hold":
			_, _ = io.WriteString(w, `{"name":"hold"}`)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/comments"):
			_, _ = io.WriteString(w, `[]`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
			_, _ = io.WriteString(w, `{"id":9}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels"):
			_, _ = io.WriteString(w, `[]`)
		case r.Method == http.MethodDelete:
			_, _ = io.WriteString(w, `[]`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	// The move onto the hold label reads who applied `blocked` (the relay,
	// through the hive bot) and only a hive-applied label moves, so the
	// worker's markers must count as a known contributor's.
	c.appBotLogin = testBot
	c.SetParkTextContributor(func(login string) bool { return login == "worker" })
	rows := []RepoWorkIssue{
		// The date is in the issue body's marker.
		{Repo: "o/r", Number: 9601, Labels: []string{"blocked"}, Bucket: workBucketFiltered, Reason: blockedFilterReason(BlockedOutsideEventMarker("an upstream release", past)), RecheckAfter: past},
		// The date is only in a comment's marker, as a worker writes it.
		{Repo: "o/r", Number: 9602, Labels: []string{"blocked"}, Bucket: workBucketFiltered, Reason: "blocked"},
		// Not due yet: the wait moves onto the hold label, and no
		// BlockerClosedAt is recorded for it.
		{Repo: "o/r", Number: 9603, Labels: []string{"blocked"}, Bucket: workBucketFiltered, Reason: "blocked"},
	}
	res := ReconcileBlockedIssues(context.Background(), c, &ActionableResult{WorkDetailsByRepo: map[string]RepoWorkDetails{"o/r": {Issues: rows}}}, nil)
	if res.Unblocked != 2 || res.Errors != 0 {
		t.Fatalf("result = %+v, want Unblocked=2 Errors=0", res)
	}
	for _, n := range []int{9601, 9602} {
		if got := blockerClosedAt(t, "o/r", n); !got.Equal(past) {
			t.Errorf("o/r#%d: BlockerClosedAt = %v, want %v", n, got, past)
		}
	}
	if got := blockerClosedAt(t, "o/r", 9603); !got.IsZero() {
		t.Errorf("o/r#9603: BlockerClosedAt = %v on a wait that is not due, want zero", got)
	}
}
