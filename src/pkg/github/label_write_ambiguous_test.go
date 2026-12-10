package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// ambiguousLabelServer answers every label write with a 500. applyFirst
// decides whether the write lands anyway (GitHub applied it, then failed the
// response) or not at all.
func ambiguousLabelServer(t *testing.T, applyFirst bool, initial ...string) (*Client, func() []string) {
	t.Helper()
	var mu sync.Mutex
	labels := append([]string(nil), initial...)
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/acme/widgets/issues/7", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		out := []map[string]string{}
		for _, l := range labels {
			out = append(out, map[string]string{"name": l})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "updated_at": "2026-12-10T17:00:00Z", "labels": out})
	})
	mux.HandleFunc("/repos/acme/widgets/issues/7/labels", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if applyFirst {
			var body []string
			_ = json.NewDecoder(r.Body).Decode(&body)
			labels = append(labels, body...)
		}
		w.WriteHeader(http.StatusInternalServerError)
	})
	mux.HandleFunc("/repos/acme/widgets/issues/7/labels/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if applyFirst {
			name := strings.TrimPrefix(r.URL.Path, "/repos/acme/widgets/issues/7/labels/")
			var keep []string
			for _, l := range labels {
				if l != name {
					keep = append(keep, l)
				}
			}
			labels = keep
		}
		w.WriteHeader(http.StatusInternalServerError)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c := NewClientForTest(srv.URL, "acme", []string{"widgets"}, testLogger())
	c.SetMutationBoundary(replayTestBoundary(t))
	return c, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), labels...)
	}
}

// A label remove GitHub applied but answered 500 is applied, not "effect
// outcome uncertain" (hivecommons/hive#22817): the stuck claim failed on
// exactly this DELETE of stage/010-actionable.
func TestRemoveLabel_500ButAppliedSucceeds(t *testing.T) {
	c, labels := ambiguousLabelServer(t, true, "bug", "stage/010-actionable")
	if err := c.RemoveLabel(context.Background(), "acme/widgets", 7, "stage/010-actionable"); err != nil {
		t.Fatalf("RemoveLabel = %v, want the read-back to settle the 500 as applied", err)
	}
	if labelsAllPresent(labels(), []string{"stage/010-actionable"}) {
		t.Fatalf("label still present: %v", labels())
	}
}

// A 500 that left the label in place still fails, so the request retries.
func TestRemoveLabel_500NotAppliedStillFails(t *testing.T) {
	c, _ := ambiguousLabelServer(t, false, "bug", "stage/010-actionable")
	if err := c.RemoveLabel(context.Background(), "acme/widgets", 7, "stage/010-actionable"); err == nil {
		t.Fatal("RemoveLabel = nil, want the 500 to stand when the label is still on the item")
	}
}

// The add side settles the same way.
func TestAddLabels_500ButAppliedSucceeds(t *testing.T) {
	c, _ := ambiguousLabelServer(t, true, "bug")
	if err := c.AddLabels(context.Background(), "acme/widgets", 7, []string{"stage/020-claimed"}); err != nil {
		t.Fatalf("AddLabels = %v, want the read-back to settle the 500 as applied", err)
	}
	c2, _ := ambiguousLabelServer(t, false, "bug")
	if err := c2.AddLabels(context.Background(), "acme/widgets", 7, []string{"stage/020-claimed"}); err == nil {
		t.Fatal("AddLabels = nil, want the 500 to stand when the label never landed")
	}
}
