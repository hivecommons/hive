package github

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// hiveignoreServer serves .hiveignore for acme/<repo> from files; a repo
// absent from files is a 404, and status forces an error response instead.
func hiveignoreServer(t *testing.T, files map[string]string, status int) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if status != 0 {
			http.Error(w, `{"message":"boom"}`, status)
			return
		}
		const prefix = "/repos/acme/"
		const suffix = "/contents/" + HiveignorePath
		if !strings.HasPrefix(r.URL.Path, prefix) || !strings.HasSuffix(r.URL.Path, suffix) {
			http.Error(w, `{"message":"unexpected path"}`, http.StatusBadRequest)
			return
		}
		repo := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, prefix), suffix)
		body, ok := files[repo]
		if !ok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"type":     "file",
			"name":     HiveignorePath,
			"path":     HiveignorePath,
			"encoding": "base64",
			"content":  base64.StdEncoding.EncodeToString([]byte(body)),
		})
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

// Comments and blank lines are skipped, an invalid line is skipped without
// dropping the rest, and the read is cached for the TTL.
func TestRepoHiveignorePatternsParsesAndCaches(t *testing.T) {
	srv, calls := hiveignoreServer(t, map[string]string{
		"hiveignore-parse": "# sandbox is not ours\n\napps/sandbox/**\n**\n   \npersonal-*\n.github/**\n",
	}, 0)
	c := ignoreTestClient(t, srv.URL, nil)

	got := c.RepoHiveignorePatterns("acme/hiveignore-parse")
	if want := "apps/sandbox/**,personal-*"; strings.Join(got, ",") != want {
		t.Fatalf("patterns = %q, want %q", got, want)
	}
	// Bare names resolve against the client's org and share the cache entry.
	_ = c.RepoHiveignorePatterns("hiveignore-parse")
	_ = c.RepoHiveignorePatterns("ACME/hiveignore-parse")
	if n := calls.Load(); n != 1 {
		t.Fatalf("made %d reads, want 1 (cached)", n)
	}
}

// No file is exactly today's behaviour: no patterns.
func TestRepoHiveignorePatternsMissingFile(t *testing.T) {
	srv, _ := hiveignoreServer(t, map[string]string{}, 0)
	c := ignoreTestClient(t, srv.URL, nil)
	if got := c.RepoHiveignorePatterns("acme/hiveignore-missing"); got != nil {
		t.Fatalf("missing file = %q, want nil", got)
	}
}

func TestRepoHiveignorePatternsEmptyFile(t *testing.T) {
	srv, _ := hiveignoreServer(t, map[string]string{"hiveignore-empty": "# nothing yet\n\n"}, 0)
	c := ignoreTestClient(t, srv.URL, nil)
	if got := c.RepoHiveignorePatterns("acme/hiveignore-empty"); got != nil {
		t.Fatalf("comment-only file = %q, want nil", got)
	}
}

// A read error fails open: no patterns, so only the operator list applies.
func TestRepoHiveignorePatternsReadErrorFailsOpen(t *testing.T) {
	srv, _ := hiveignoreServer(t, nil, http.StatusInternalServerError)
	c := ignoreTestClient(t, srv.URL, nil)
	if got := c.RepoHiveignorePatterns("acme/hiveignore-error"); got != nil {
		t.Fatalf("read error = %q, want nil", got)
	}
	var nilClient *Client
	if got := nilClient.RepoHiveignorePatterns("acme/x"); got != nil {
		t.Fatalf("nil client = %q, want nil", got)
	}
}
