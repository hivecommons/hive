package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Active-stacking counters (hivecommons/hive#22849): the counters move on
// a stacked dispatch and on a refresh head, per repository; a refused
// refresh does not move the refresh counter.

func stackCounterFor(t *testing.T, c *StackCounters, repo string) StackCounterSample {
	t.Helper()
	for _, s := range c.Snapshot() {
		if s.Repo == repo {
			return s
		}
	}
	return StackCounterSample{Repo: repo}
}

func TestStackCounters_RecordPerRepo(t *testing.T) {
	c := NewStackCounters()
	c.RecordDispatch("Acme/Widget")
	c.RecordDispatch("acme/widget")
	c.RecordRefreshHead("acme/widget")
	c.RecordDispatch("acme/other")
	c.RecordDispatch("")
	c.RecordRefreshHead("  ")

	got := c.Snapshot()
	if len(got) != 2 {
		t.Fatalf("Snapshot() = %+v, want 2 repositories", got)
	}
	if got[0] != (StackCounterSample{Repo: "acme/other", Dispatches: 1}) {
		t.Errorf("first sample = %+v, want acme/other with 1 dispatch", got[0])
	}
	if got[1] != (StackCounterSample{Repo: "acme/widget", Dispatches: 2, RefreshHeads: 1}) {
		t.Errorf("second sample = %+v, want acme/widget with 2 dispatches and 1 refresh head", got[1])
	}
}

// A successful update-branch (202 Accepted) counts one refresh head for
// the full owner/name repository; a refused one counts none.
func TestUpdateBranch_RefreshHeadCounter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || !strings.HasSuffix(r.URL.Path, "/pulls/7/update-branch") {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"message":"Updating pull request branch."}`))
	}))
	defer srv.Close()

	before := stackCounterFor(t, DefaultStackCounters(), "acme/widgets").RefreshHeads
	c := newTestClient(t, srv, "acme", []string{"widgets"})
	if err := c.UpdateBranch(context.Background(), "widgets", 7); err != nil {
		t.Fatalf("UpdateBranch on 202 Accepted = %v, want nil", err)
	}
	after := stackCounterFor(t, DefaultStackCounters(), "acme/widgets").RefreshHeads
	if after != before+1 {
		t.Fatalf("refresh heads for acme/widgets = %d, want %d after one accepted update-branch", after, before+1)
	}

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Merge conflict"}`, http.StatusUnprocessableEntity)
	}))
	defer srv2.Close()

	c2 := newTestClient(t, srv2, "acme", []string{"widgets"})
	if err := c2.UpdateBranch(context.Background(), "widgets", 7); err == nil {
		t.Fatal("UpdateBranch on 422 = nil, want an error")
	}
	afterRefused := stackCounterFor(t, DefaultStackCounters(), "acme/widgets").RefreshHeads
	if afterRefused != after {
		t.Fatalf("refresh heads for acme/widgets = %d after a refused update-branch, want %d (unchanged)", afterRefused, after)
	}
}
