package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A fix pushed before the first review is still a fix: such a PR did not pass
// on the first try. Work done while the PR was a draft is not a fix.
func TestFirstPassCountsFixesBeforeTheFirstReview(t *testing.T) {
	isolateReworkState(t)
	opened := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	at := func(minutes int) string { return opened.Add(time.Duration(minutes) * time.Minute).Format(time.RFC3339) }
	commit := func(minutes int, login string, parents int) map[string]any {
		who := map[string]any{"name": login, "date": at(minutes)}
		return map[string]any{
			"sha": "c", "author": map[string]any{"login": login}, "parents": []map[string]any{{"sha": "p"}, {"sha": "q"}}[:parents],
			"commit": map[string]any{"message": "change", "author": who, "committer": who},
		}
	}
	event := func(name string, minutes int) map[string]any {
		return map[string]any{"event": name, "created_at": at(minutes)}
	}
	first := commit(-5, "alice", 1)
	cases := []struct {
		name    string
		commits []map[string]any
		events  []map[string]any
		want    bool
	}{
		{"no later commit", []map[string]any{first}, nil, true},
		{"fix after opening", []map[string]any{first, commit(60, "alice", 1)}, nil, false},
		{"work while a draft", []map[string]any{first, commit(60, "alice", 1)}, []map[string]any{event("ready_for_review", 90)}, true},
		{"fix after leaving draft", []map[string]any{first, commit(120, "alice", 1)}, []map[string]any{event("ready_for_review", 90)}, false},
		{"opened ready, fixed as a draft", []map[string]any{first, commit(60, "alice", 1)}, []map[string]any{event("convert_to_draft", 30), event("ready_for_review", 90)}, false},
		{"changelog bot and merge from base", []map[string]any{first, commit(60, "github-actions[bot]", 1), commit(70, "alice", 2)}, nil, true},
		{"pushed with the PR", []map[string]any{first, commit(1, "alice", 1)}, nil, true},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				var out any = []map[string]any{}
				switch {
				case strings.HasSuffix(r.URL.Path, "/commits"):
					out = tc.commits
				case strings.HasSuffix(r.URL.Path, "/events") && tc.events != nil:
					out = tc.events
				}
				_ = json.NewEncoder(w).Encode(out)
			}))
			defer srv.Close()
			c := newTestClient(t, srv, "acme", []string{"widget"})
			got, err := c.fetchPRRework(context.Background(), PullRequest{
				Repo: "acme/widget", Number: i + 1, Author: "alice", CreatedAt: opened, MergedAt: opened.Add(4 * time.Hour),
			})
			if err != nil {
				t.Fatal(err)
			}
			if got.FirstPass != tc.want {
				t.Errorf("first pass = %v, want %v", got.FirstPass, tc.want)
			}
		})
	}
}

// Without a creation time the check cannot run, so the result stays unchecked
// and recheckStoredFirstPass can check it later.
func TestFirstPassStaysUncheckedWithoutCreationTime(t *testing.T) {
	isolateReworkState(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, []map[string]any{})
	}))
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	got, err := c.fetchPRRework(context.Background(), PullRequest{Repo: "acme/widget", Number: 1, MergedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if !got.FirstPass || got.FirstPassChecked {
		t.Errorf("first pass = %v, checked = %v, want true and unchecked", got.FirstPass, got.FirstPassChecked)
	}
}

// First-try results stored before the rule counted those fixes are checked
// again, in the store and in the rework cache, once per PR and only for PRs
// opened within the backfill lookback.
func TestStoredFirstPassIsCheckedAgain(t *testing.T) {
	useTempReworkCache(t)
	now := time.Now().UTC()
	resetRESTAccountingForTest(t, now)
	opened := now.Add(-5 * 24 * time.Hour).Truncate(time.Second)
	commit := func(minutes int) map[string]any {
		who := map[string]any{"name": "alice", "date": opened.Add(time.Duration(minutes) * time.Minute).Format(time.RFC3339)}
		return map[string]any{
			"sha": "c", "author": map[string]any{"login": "alice"}, "parents": []map[string]any{{"sha": "p"}},
			"commit": map[string]any{"message": "change", "author": who, "committer": who},
		}
	}
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/repos/o/r/pulls/1/commits":
			writeJSON(t, w, []map[string]any{commit(-5), commit(60)})
		case "/repos/o/r/issues/1/events":
			writeJSON(t, w, []map[string]any{})
		case "/repos/o/r/pulls/2/commits":
			writeJSON(t, w, []map[string]any{commit(-5)})
		case "/repos/o/r/pulls/3/commits":
			http.NotFound(w, r)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), AttributedPRHistoryFile)
	c := NewClientForTest(srv.URL, "o", []string{"r"}, historyTestLogger())
	h := useHistoryAt(c, path)
	h.repoLocked("r").Backfill.Done = true
	var prs []PullRequest
	cache := map[string]PRReworkStats{}
	// #1 was fixed, #2 was not, #3 cannot be read, #4 is too old to check.
	for n, created := range map[int]time.Time{1: opened, 2: opened, 3: opened, 4: now.Add(-40 * 24 * time.Hour)} {
		prs = append(prs, PullRequest{
			Repo: "r", Number: n, Author: "alice", HiveAttributed: true, State: "closed", Labels: []string{}, DiffSizeKnown: true,
			CreatedAt: created, ClosedAt: created.Add(4 * time.Hour), MergedAt: created.Add(4 * time.Hour),
		})
		cache[ReviewLinkKey("r", n)] = PRReworkStats{FirstPass: true, TimeToMergeMinutes: 240}
	}
	storePRReworkCache(cache)
	h.upsert(prs, cache, now)
	c.syncAttributedPRHistory(context.Background(), []string{"r"})

	// A restart reads both files again.
	useHistoryAt(c, path)
	stored, _ := c.AttributedPRHistory()
	if len(stored) != 4 {
		t.Fatalf("stored PRs = %v, want 4", historyNumbers(stored))
	}
	cached := loadPRReworkCache()
	for _, pr := range stored {
		want := pr.Number != 1
		if pr.Rework.FirstPass != want {
			t.Errorf("stored #%d first pass = %v, want %v", pr.Number, pr.Rework.FirstPass, want)
		}
		if got := cached[ReviewLinkKey("r", pr.Number)]; got.FirstPass != want || got.TimeToMergeMinutes != 240 {
			t.Errorf("cached #%d = %+v, want first pass %v and the other values kept", pr.Number, got, want)
		}
	}
	before := calls.Load()
	c.syncAttributedPRHistory(context.Background(), []string{"r"})
	if after := calls.Load(); after != before {
		t.Errorf("second pass made %d more GitHub calls, want none", after-before)
	}
}
