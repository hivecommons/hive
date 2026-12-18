package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

// blockedRereadServer serves org/repo#40 reporting openBlockers open "blocked
// by" links, and its blocker list: #39 while a link is open, or status 500.
func blockedRereadServer(t *testing.T, openBlockers *int, listFails *bool) *Client {
	t.Helper()
	resetRESTAccountingForTest(t, time.Date(2026, 12, 16, 19, 35, 0, 0, time.UTC))
	ResetRateLimitPacingForTest()
	t.Cleanup(ResetRateLimitPacingForTest)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/org/repo/issues/40":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 40, "title": "Child task", "state": "open", "body": "steps",
				"user":                       map[string]any{"login": "alice"},
				"labels":                     []map[string]any{{"name": "stage/010-actionable"}},
				"updated_at":                 "2026-12-16T19:35:08Z",
				"issue_dependencies_summary": map[string]any{"blocked_by": *openBlockers, "total_blocked_by": 1},
			})
		case "/repos/org/repo/issues/40/dependencies/blocked_by":
			if *openBlockers == 0 {
				t.Error("an issue with no open blocker must not cost a second read")
			}
			if *listFails {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"number": 39, "state": "open", "repository_url": "https://api.github.com/repos/org/repo",
			}})
		default:
			t.Errorf("unexpected GitHub call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)
	return newTestClient(t, srv, "org", []string{"repo"})
}

func issueRow(t *testing.T, r *ActionableResult, number int) Issue {
	t.Helper()
	for _, issue := range r.Issues.Items {
		if issue.Number == number {
			return issue
		}
	}
	t.Fatalf("#%d is not listed: %+v", number, r.Issues.Items)
	return Issue{}
}

// A webhook re-read replaces the whole actionable row, so it must bring the
// issue's "blocked by" links with it: without them a blocked issue read as
// ready work until the next enumeration (hivecommons/hive#24527).
func TestWebhookRereadKeepsOpenBlockers(t *testing.T) {
	openBlockers, listFails := 1, false
	c := blockedRereadServer(t, &openBlockers, &listFails)
	ctx := context.Background()
	want := []string{"repo#39"}

	snap, err := c.FetchWebhookItemSnapshot(ctx, "repo", 40, false)
	if err != nil {
		t.Fatal(err)
	}

	// Never listed: the row is first seen through the re-read.
	fresh := &ActionableResult{TotalByRepo: map[string]RepoCounts{"repo": {}}}
	fresh.ApplyWebhookItem(snap)
	if got := issueRow(t, fresh, 40).OpenBlockers(); !reflect.DeepEqual(got, want) {
		t.Fatalf("new row open blockers = %v, want %v", got, want)
	}

	// Listed as blocked: a label change must not make it ready.
	listed := &ActionableResult{
		TotalByRepo: map[string]RepoCounts{"repo": {Issues: 1}},
		Issues: IssueResultFromItems([]Issue{{Repo: "repo", Number: 40, Title: "Child task",
			DependsOn: []IssueDependency{{Key: "repo#39"}}}}),
	}
	listed.ApplyWebhookItem(snap)
	if got := issueRow(t, listed, 40).OpenBlockers(); !reflect.DeepEqual(got, want) {
		t.Fatalf("re-read row open blockers = %v, want %v", got, want)
	}

	// The blocker closed: the old link must not keep the issue back.
	openBlockers = 0
	snap, err = c.FetchWebhookItemSnapshot(ctx, "repo", 40, false)
	if err != nil {
		t.Fatal(err)
	}
	listed.ApplyWebhookItem(snap)
	if issueRow(t, listed, 40).IsBlocked() {
		t.Fatal("an issue GitHub reports no open blocker on must be ready")
	}
}

// GitHub says the issue is blocked but the list cannot be read: the re-read
// fails like any other failed GET instead of offering the issue as ready.
func TestWebhookRereadFailsWhenBlockersAreUnreadable(t *testing.T) {
	openBlockers, listFails := 1, true
	c := blockedRereadServer(t, &openBlockers, &listFails)
	if snap, err := c.FetchWebhookItemSnapshot(context.Background(), "repo", 40, false); err == nil {
		t.Fatalf("want an error, got patch %+v", snap.Patch)
	}
}

// The hive links a child after creating it, and the `opened` re-read can land
// in between. The link asks for another read, under the configured spelling
// the snapshot rows use; a failed link does not.
func TestAddBlockedByFiresItemRefreshHook(t *testing.T) {
	status := http.StatusCreated
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/repos/org/repo/issues/40/dependencies/blocked_by" {
			t.Errorf("unexpected GitHub call %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv, "org", []string{"repo"})

	type call struct {
		repo   string
		number int
		isPR   bool
	}
	var calls []call
	previous := itemRefreshHook()
	SetItemRefreshHook(func(repo string, number int, isPR bool) { calls = append(calls, call{repo, number, isPR}) })
	t.Cleanup(func() { SetItemRefreshHook(previous) })

	if err := c.AddBlockedBy(context.Background(), "org/repo", 40, 1039); err != nil {
		t.Fatal(err)
	}
	if want := []call{{"repo", 40, false}}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("hook calls = %+v, want %+v", calls, want)
	}
	status = http.StatusUnprocessableEntity
	if err := c.AddBlockedBy(context.Background(), "org/repo", 40, 1041); err == nil {
		t.Fatal("a refused link must surface")
	}
	if len(calls) != 1 {
		t.Fatalf("a failed link must not fire the hook, calls = %+v", calls)
	}
}
