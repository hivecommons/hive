package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Two agents asking for one issue at the same instant open one pull request
// (hivecommons/hive#26367): the duplicate check and the create are one step.
// The fake forge answers the listing slowly, so without the lock both checks
// run before either create.
func TestCreatePR_ConcurrentRequestsForOneIssueOpenOnePR(t *testing.T) {
	const listDelay = 50 * time.Millisecond
	var mu sync.Mutex
	open := []map[string]any{}
	creates := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/repos/o/r")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case path == "/pulls" && r.Method == http.MethodGet:
			mu.Lock()
			out := []map[string]any{}
			head := r.URL.Query().Get("head")
			for _, pr := range open {
				ref := pr["head"].(map[string]any)["ref"].(string)
				if r.URL.Query().Get("state") == "open" && (head == "" || strings.HasSuffix(head, ":"+ref)) {
					out = append(out, pr)
				}
			}
			mu.Unlock()
			time.Sleep(listDelay)
			_ = json.NewEncoder(w).Encode(out)
		case path == "/pulls" && r.Method == http.MethodPost:
			var in struct{ Head, Base, Body string }
			_ = json.NewDecoder(r.Body).Decode(&in)
			mu.Lock()
			creates++
			n := 100 + creates
			pr := map[string]any{"number": n, "state": "open", "body": in.Body, "html_url": fmt.Sprintf("https://github.com/o/r/pull/%d", n),
				"head": map[string]any{"ref": in.Head, "sha": "sha-" + in.Head}, "base": map[string]any{"ref": in.Base},
				"user": map[string]any{"login": "hive-app[bot]"}}
			open = append(open, pr)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(pr)
		case strings.HasPrefix(path, "/git/commits/"):
			sha := strings.TrimPrefix(path, "/git/commits/")
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": sha, "tree": map[string]any{"sha": "tree-" + sha}})
		case strings.HasPrefix(path, "/commits/"), strings.HasPrefix(path, "/branches/"):
			ref := path[strings.LastIndex(path, "/")+1:]
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": "sha-" + ref, "commit": map[string]any{"sha": "sha-" + ref}})
		case strings.HasPrefix(path, "/issues/") && r.Method == http.MethodGet && strings.HasSuffix(path, "/comments"):
			_, _ = io.WriteString(w, `[]`)
		case strings.HasPrefix(path, "/issues/"):
			_, _ = io.WriteString(w, `{"number":1,"state":"open"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	defer srv.Close()

	results := make([]CreatePRResult, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range results {
		// Separate clients: the hive builds more than one in a process.
		c := newTestClient(t, srv, "o", []string{"r"})
		c.SetAppBotLogin("hive-app[bot]")
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = c.CreatePR(context.Background(), "o/r", fmt.Sprintf("agent-%d", i), "main", "fix it", "Fixes #7")
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if creates != 1 || results[0].Number != results[1].Number {
		t.Fatalf("creates = %d, results = %+v; want one pull request for the issue", creates, results)
	}
	if results[0].DuplicateReason != DuplicateReasonClosesIssue && results[1].DuplicateReason != DuplicateReasonClosesIssue {
		t.Fatalf("results = %+v, want the second request redirected", results)
	}
}
