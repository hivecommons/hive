package github

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// ReviewRepoWriter reads collaborators/{login}/permission once per login and
// repo, counts write/maintain/admin as a writer, and never caches a failure
// (hivecommons/hive#22716).
func TestReviewRepoWriter(t *testing.T) {
	var calls atomic.Int32
	mux := http.NewServeMux()
	perm := map[string]string{"reader": "read", "writer": "write", "boss": "admin"}
	mux.HandleFunc("/repos/acme/app/collaborators/", func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		login := r.URL.Path[len("/repos/acme/app/collaborators/"):]
		login = login[:len(login)-len("/permission")]
		p, ok := perm[login]
		if !ok {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"permission":%q,"role_name":%q,"user":{"login":%q}}`, p, p, login)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	c := newTestClient(t, server, "acme", []string{"app"})
	ctx := context.Background()

	for _, tc := range []struct {
		login         string
		writer, known bool
	}{
		{"reader", false, true},
		{"writer", true, true},
		{"@boss", true, true},
		{"ghost", false, false},
	} {
		w, k := c.ReviewRepoWriter(ctx, "acme/app", tc.login)
		if w != tc.writer || k != tc.known {
			t.Errorf("%s: got writer=%v known=%v, want %v %v", tc.login, w, k, tc.writer, tc.known)
		}
	}
	before := calls.Load()
	c.ReviewRepoWriter(ctx, "acme/app", "reader")
	c.ReviewRepoWriter(ctx, "ACME/app", "Writer")
	if got := calls.Load(); got != before {
		t.Errorf("cached answers re-read GitHub: %d extra calls", got-before)
	}
	c.ReviewRepoWriter(ctx, "acme/app", "ghost")
	if calls.Load() == before {
		t.Error("a failed read was cached")
	}
}
