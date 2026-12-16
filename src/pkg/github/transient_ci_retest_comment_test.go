package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/writeback"
)

// The /retest fallback for external-CI reds (hivecommons/hive#24307): one
// comment per head, through the ci_rerun write-back gate, with the command
// on its own line for the external CI's command parser.

// retestFake serves one repository's PR comment endpoint.
type retestFake struct {
	mu    sync.Mutex
	posts []string
}

func newRetestServer(t *testing.T, f *retestFake) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/issues/7/comments") {
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.posts = append(f.posts, body["body"])
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 9001})
			return
		}
		t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestPostTransientRetestComment(t *testing.T) {
	f := &retestFake{}
	srv := newRetestServer(t, f)
	c := newTestClient(t, srv, "org", []string{"repo"})
	c.SetAppBotLogin("hive[bot]")
	pr := PullRequest{Repo: "org/repo", Number: 7, Author: "hive[bot]", HeadSHA: "abc123def456abc123def456abc123def456abc1", CreatedAt: time.Now().Add(-48 * time.Hour)}

	posted, skipped, err := c.PostTransientRetestComment(context.Background(), pr)
	if err != nil || !posted || skipped != "" {
		t.Fatalf("posted=%v skipped=%q err=%v; want posted", posted, skipped, err)
	}
	if len(f.posts) != 1 {
		t.Fatalf("posts = %d, want 1", len(f.posts))
	}
	body := f.posts[0]
	if !strings.HasPrefix(body, "/retest\n") {
		t.Fatalf("comment must lead with the command on its own line:\n%s", body)
	}
	if !strings.Contains(body, transientRetestMarker) {
		t.Fatalf("comment must carry the hive's retest marker:\n%s", body)
	}
	for _, want := range []string{"CI triage", "no test step ran", "one retest", "audit log"} {
		if !strings.Contains(body, want) {
			t.Fatalf("comment missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "—") {
		t.Fatalf("comment must use plain dashes:\n%s", body)
	}

	// A write-back gate refusal reaches GitHub not at all and names the
	// reason instead. The gate's own-item path never holds a hive-authored
	// PR, so the withheld case is a foreign PR below the kind's level.
	gate := writeback.New(writeback.Config{}, writeback.Deps{LevelFor: func(string) int { return 1 }}, "")
	c.SetWritebackGate(gate)
	foreign := pr
	foreign.Author = "dependabot[bot]"
	posted, skipped, err = c.PostTransientRetestComment(context.Background(), foreign)
	if err != nil || posted || skipped == "" {
		t.Fatalf("posted=%v skipped=%q err=%v; want withheld with a reason", posted, skipped, err)
	}
	if len(f.posts) != 1 {
		t.Fatalf("a withheld retest still posted: %q", f.posts)
	}
}
