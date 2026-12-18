package forge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGiteaCombinedStatus(t *testing.T) {
	bodies := map[string]string{
		"green":   `{"state":"success","total_count":2}`,
		"running": `{"state":"pending","total_count":1}`,
		"bare":    `{"state":"","total_count":0}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "token gt" {
			t.Errorf("Authorization = %q", got)
		}
		if r.Method != http.MethodGet {
			t.Errorf("method = %s", r.Method)
		}
		for sha, body := range bodies {
			if r.URL.Path == "/api/v1/repos/acme/widgets/commits/"+sha+"/status" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(body))
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	f, err := NewForge(KindGitea, "gt", Options{BaseURL: srv.URL, Org: "acme"})
	if err != nil {
		t.Fatalf("NewForge: %v", err)
	}
	reader, ok := f.(CommitStatusReader)
	if !ok {
		t.Fatal("Gitea adapter does not implement CommitStatusReader")
	}
	ctx := context.Background()
	for _, tc := range []struct {
		sha, state string
		total      int
	}{
		{"green", "success", 2},
		{"running", "pending", 1},
		{"bare", "", 0},
	} {
		state, total, err := reader.CombinedStatus(ctx, "widgets", tc.sha)
		if err != nil || state != tc.state || total != tc.total {
			t.Errorf("CombinedStatus(%s) = %q %d %v, want %q %d", tc.sha, state, total, err, tc.state, tc.total)
		}
	}
	if _, _, err := reader.CombinedStatus(ctx, "widgets", " "); err == nil {
		t.Error("CombinedStatus with no sha: want an error")
	}
	if _, _, err := reader.CombinedStatus(ctx, "widgets", "missing"); err == nil {
		t.Error("CombinedStatus on a 404: want an error")
	}
}

func TestForgejoImplementsCommitStatusReader(t *testing.T) {
	f, err := NewForge(KindForgejo, "fj", Options{BaseURL: "https://git.example"})
	if err != nil {
		t.Fatalf("NewForge: %v", err)
	}
	if _, ok := f.(CommitStatusReader); !ok {
		t.Error("Forgejo adapter does not implement CommitStatusReader")
	}
}
