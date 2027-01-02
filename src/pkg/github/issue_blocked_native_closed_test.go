package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const nativeBlockerTestRepo = "acme/widgets"

// nativeBlockerServer is acme/widgets with one open issue, #80: `blocked`
// applied by the hive's bot at 2026-10-29T04:17:25Z, no blocked-on marker.
// It serves #80's native "blocked by" list and keeps the calls and the notes
// posted on it.
type nativeBlockerServer struct {
	mu       sync.Mutex
	calls    []string
	status   int    // of the blocked_by read; 0 is 200
	blockers string // the blocked_by payload
	notes    []string
}

func (f *nativeBlockerServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const issues = "/repos/" + nativeBlockerTestRepo + "/issues"
	const issue = issues + "/80"
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == "GET" && r.URL.Path == issues && strings.Contains(r.URL.RawQuery, "labels=blocked"):
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"number": 80, "state": "open", "created_at": "2026-07-01T09:00:00Z",
			"user":   map[string]any{"login": "maintainer"},
			"labels": []any{map[string]any{"name": "blocked"}},
			"body":   "Upgrade the client once the upstream API ships.",
		}})
	case r.Method == "GET" && r.URL.Path == issue+"/comments":
		_, _ = io.WriteString(w, `[]`)
	case r.Method == "GET" && r.URL.Path == issue+"/timeline":
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"event": "labeled", "created_at": "2026-10-29T04:17:25Z",
			"label": map[string]any{"name": "blocked"}, "actor": map[string]any{"login": testBot},
		}})
	case r.Method == "GET" && r.URL.Path == issue+"/dependencies/blocked_by":
		if f.status != 0 {
			w.WriteHeader(f.status)
		}
		_, _ = io.WriteString(w, f.blockers)
	case r.Method == "DELETE" && r.URL.Path == issue+"/labels/blocked":
		_, _ = io.WriteString(w, `[]`)
	case r.Method == "POST" && r.URL.Path == issue+"/comments":
		var body struct {
			Body string `json:"body"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.notes = append(f.notes, body.Body)
		_, _ = io.WriteString(w, `{"id":9}`)
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintf(w, `{"path":%q}`, r.URL.Path)
	}
}

// wrote reports the calls that change the issue.
func (f *nativeBlockerServer) wrote() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "GET ") {
			out = append(out, c)
		}
	}
	return out
}

func sweepNativeBlockers(t *testing.T, status int, blockers string) (*nativeBlockerServer, BlockedIssueResult) {
	t.Helper()
	f := &nativeBlockerServer{status: status, blockers: blockers}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c := NewClientForTest(srv.URL, "acme", []string{"widgets"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	c.appBotLogin = testBot
	res, err := c.SweepBlockedIssues(context.Background(), BlockedSweepOptions{Repos: []string{nativeBlockerTestRepo}})
	if err != nil {
		t.Fatalf("SweepBlockedIssues: %v", err)
	}
	return f, res
}

const nativeBlockerRepoURL = `"repository_url":"https://api.github.com/repos/acme/widgets"`

// The incident of hivecommons/hive#26779: the only thing an issue waited on
// was its GitHub "blocked by" link, that blocker closed, and the sweep asked a
// maintainer what the issue was waiting for. The hive takes its own label off
// and records when the blocker closed.
func TestBlockedSweepLiftsWhenNativeBlockerCloses(t *testing.T) {
	f, res := sweepNativeBlockers(t, 0, `[{"number":79,"state":"closed","closed_at":"2026-10-30T06:29:09Z",`+nativeBlockerRepoURL+`}]`)
	if res.Unblocked != 1 || res.Errors != 0 {
		t.Fatalf("Unblocked=%d Errors=%d, want 1 0: the native blocker closed after the block", res.Unblocked, res.Errors)
	}
	want := "DELETE /repos/acme/widgets/issues/80/labels/blocked\nPOST /repos/acme/widgets/issues/80/comments"
	if got := strings.Join(f.wrote(), "\n"); got != want {
		t.Fatalf("writes =\n%s\nwant only the lift and its note:\n%s", got, want)
	}
	if len(f.notes) != 1 || !strings.Contains(f.notes[0], "acme/widgets#79") {
		t.Fatalf("notes = %q, want one that names acme/widgets#79", f.notes)
	}
}

// A blocker that was closed before the hive blocked the issue does not explain
// the block, and the block names nothing else the hive can check: it blocks
// nothing (hivecommons/hive#29179), so the sweep writes nothing and asks
// nobody.
func TestBlockedSweepLeavesBlockWhenNativeBlockerClosedBeforeTheBlock(t *testing.T) {
	f, res := sweepNativeBlockers(t, 0, `[{"number":79,"state":"closed","closed_at":"2026-10-28T06:29:09Z",`+nativeBlockerRepoURL+`}]`)
	if res.Unblocked != 0 || res.Errors != 0 {
		t.Fatalf("Unblocked=%d Errors=%d, want 0 0", res.Unblocked, res.Errors)
	}
	if w := f.wrote(); len(w) != 0 {
		t.Fatalf("writes = %v, want none", w)
	}
}

// One blocker still open, or a list that cannot be read, keeps the block and
// writes nothing.
func TestBlockedSweepKeepsBlockWhileNativeBlockerOpenOrUnread(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		blockers string
		errors   int
	}{
		{"one of two still open", 0, `[{"number":79,"state":"closed","closed_at":"2026-10-30T06:29:09Z",` + nativeBlockerRepoURL + `},{"number":78,"state":"open",` + nativeBlockerRepoURL + `}]`, 0},
		{"unreadable", http.StatusUnprocessableEntity, `{"message":"cannot read"}`, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, res := sweepNativeBlockers(t, tc.status, tc.blockers)
			if res.Unblocked != 0 || res.Errors != tc.errors {
				t.Fatalf("Unblocked=%d Errors=%d, want 0 %d", res.Unblocked, res.Errors, tc.errors)
			}
			if w := f.wrote(); len(w) != 0 {
				t.Fatalf("writes = %v, want none", w)
			}
		})
	}
}
