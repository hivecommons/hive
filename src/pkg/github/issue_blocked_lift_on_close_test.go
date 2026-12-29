package github

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// The merge of the pull request an issue waits on lifts `blocked` from that
// issue, and reads no other (hivecommons/hive#27827 on #27822).
func TestReconcileBlockedOnLiftsWhatWaitedOnIt(t *testing.T) {
	var merged atomic.Bool
	var lifted, listed atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		issue := `{"number":10,"state":"open","labels":[{"name":"blocked"}],"body":"text"}`
		switch path := r.URL.Path; {
		case r.Method == "GET" && path == "/repos/o/lift/issues" && strings.Contains(r.URL.RawQuery, "labels=blocked"):
			listed.Add(1)
			_, _ = io.WriteString(w, "["+issue+"]")
		case r.Method == "GET" && path == "/repos/o/lift/issues/10":
			_, _ = io.WriteString(w, issue)
		case r.Method == "GET" && path == "/repos/o/lift/issues/10/comments":
			_, _ = fmt.Fprintf(w, `[{"id":5,"user":{"login":"sam"},"author_association":"MEMBER","body":%q}]`, BlockedOnMarker("o/lift", 1))
		case r.Method == "GET" && strings.HasSuffix(path, "/dependencies/blocked_by"):
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "GET" && path == "/repos/o/lift/pulls/1":
			state := "open"
			if merged.Load() {
				state = "closed"
			}
			_, _ = fmt.Fprintf(w, `{"number":1,"state":%q,"merged":%v}`, state, merged.Load())
		case r.Method == "DELETE" && path == "/repos/o/lift/issues/10/labels/blocked":
			lifted.Add(1)
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "POST" || r.Method == "PATCH":
			_, _ = io.WriteString(w, `{"id":1}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	if res := c.ReconcileBlockedOn(context.Background(), "o/lift", 1); res.Items != 0 {
		t.Fatalf("nothing is known to wait yet: %+v", res)
	}
	if _, err := c.SweepBlockedIssues(context.Background(), BlockedSweepOptions{Repos: []string{"o/lift"}}); err != nil || lifted.Load() != 0 {
		t.Fatalf("the sweep while the pull request is open: err=%v lifted=%d", err, lifted.Load())
	}
	merged.Store(true)
	if res := c.ReconcileBlockedOn(context.Background(), "o/lift", 2); res.Items != 0 || lifted.Load() != 0 {
		t.Fatalf("another pull request lifts nothing: %+v", res)
	}
	if res := c.ReconcileBlockedOn(context.Background(), "o/lift", 1); res.Unblocked != 1 || res.Errors != 0 || lifted.Load() != 1 || listed.Load() != 1 {
		t.Fatalf("res = %+v, lifted %d, listings %d; want one lift and no new listing", res, lifted.Load(), listed.Load())
	}
}
