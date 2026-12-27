package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestUncheckedTaskBoxes(t *testing.T) {
	for body, want := range map[string]int{
		"":                               0,
		"- [x] done\n- [X] also done":    0,
		"- [ ] one\n* [ ] two\n1. [ ] 3": 3,
		"  - [ ] nested\n> - [ ] quoted": 2,
		"text with [ ] in a sentence":    0,
		"- [x] rationguard\n- [ ] promptargs\n- [ ] pluk": 2,
	} {
		if got := UncheckedTaskBoxes(body); got != want {
			t.Errorf("UncheckedTaskBoxes(%q) = %d, want %d", body, got, want)
		}
	}
}

func TestCitedItemAndIssueCloseFacts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/issues/5": // a merged pull request
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 5, "state": "closed", "pull_request": map[string]any{"url": "x"}})
		case "/repos/o/r/pulls/5":
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 5, "state": "closed", "merged": true,
				"merged_at": "2026-12-27T00:00:00Z", "user": map[string]any{"login": "alice"}, "html_url": "https://example.test/pr/5"})
		case "/repos/o/r/issues/6": // closed without merging
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 6, "state": "closed", "pull_request": map[string]any{"url": "x"}})
		case "/repos/o/r/pulls/6":
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 6, "state": "closed", "merged": false})
		case "/repos/o/r/issues/7": // an issue
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "state": "open", "title": "T", "body": "- [ ] left",
				"labels": []map[string]any{{"name": "bug"}, {"name": "needs-human"}}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	ctx := context.Background()
	for _, tc := range []struct {
		number                 int
		found, isPR, wantMerge bool
	}{{5, true, true, true}, {6, true, true, false}, {7, true, false, false}, {8, false, false, false}} {
		got, err := c.CitedItem(ctx, "o/r", tc.number)
		if err != nil || got.Found != tc.found || got.PullRequest != tc.isPR || got.Merged != tc.wantMerge || got.String() != "o/r#"+string(rune('0'+tc.number)) {
			t.Errorf("CitedItem(%d) = %+v, %v", tc.number, got, err)
		}
	}
	merged, err := c.CitedItem(ctx, "o/r", 5)
	if err != nil || merged.PRAuthor != "alice" || merged.PRURL != "https://example.test/pr/5" || merged.MergedAt.IsZero() {
		t.Fatalf("CitedItem(5) = %+v, %v, want the merge time, author and URL read", merged, err)
	}
	facts, err := c.IssueCloseFacts(ctx, "o/r", 7)
	if err != nil || facts.State != "open" || facts.Title != "T" || UncheckedTaskBoxes(facts.Body) != 1 || len(facts.Labels) != 2 || facts.PullRequest {
		t.Fatalf("IssueCloseFacts = %+v, %v", facts, err)
	}
	if _, err := c.IssueCloseFacts(ctx, "o/r", 8); err == nil {
		t.Fatal("an unreadable issue returned no error")
	}
	var none *Client
	if _, err := none.CitedItem(ctx, "o/r", 5); err != ErrNoGitHubClient {
		t.Fatalf("nil client: %v", err)
	}
	if _, err := none.IssueCloseFacts(ctx, "o/r", 5); err != ErrNoGitHubClient {
		t.Fatalf("nil client: %v", err)
	}
}
