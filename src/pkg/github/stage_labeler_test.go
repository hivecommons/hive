package github

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// hivecommons/hive#12443: the reconciler logged "removed stage/020-claimed"
// every cycle while GitHub kept the label, because the mutation journal had
// recorded that exact remove as applied once before and replayed it as an
// idempotent no-op. Writes through the stage labeler are journaled against
// the item's observed updated_at, so after another writer puts the label
// back (which bumps updated_at) the remove is a new effect and reaches the
// API again — while a retry within the same observed state still dedupes.
func TestStageLabeler_RemoveAgainAfterExternalReadd(t *testing.T) {
	var mu sync.Mutex
	labels := []string{"bug", "stage/010-actionable", "stage/020-claimed"}
	updated := time.Date(2026, 10, 16, 19, 0, 0, 0, time.UTC)
	var deletes []string
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/acme/widgets/issues/7", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		out := map[string]any{"number": 7, "updated_at": updated.Format(time.RFC3339), "labels": []map[string]string{}}
		for _, l := range labels {
			out["labels"] = append(out["labels"].([]map[string]string), map[string]string{"name": l})
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("/repos/acme/widgets/issues/7/labels/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		name := strings.TrimPrefix(r.URL.Path, "/repos/acme/widgets/issues/7/labels/")
		deletes = append(deletes, name)
		var keep []string
		for _, l := range labels {
			if l != name {
				keep = append(keep, l)
			}
		}
		labels = keep
		w.WriteHeader(http.StatusOK)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := NewClientForTest(srv.URL, "acme", []string{"widgets"}, testLogger())
	c.SetMutationBoundary(replayTestBoundary(t))
	ctx := context.Background()

	// The claim fact goes through the default sink: the engine derives 020
	// and the client's writer enforces it against a fresh read.
	ref := c.IssueStageRef("acme/widgets", 7)
	claim := stageengine.ClaimFact{Holder: "ann", Kind: claims.KindHuman}
	if err := c.StageFacts().Claimed(ctx, ref, claim); err != nil {
		t.Fatal(err)
	}
	// Another writer puts 010 back; GitHub bumps updated_at.
	mu.Lock()
	labels = append(labels, "stage/010-actionable")
	updated = updated.Add(time.Minute)
	mu.Unlock()
	if err := c.StageFacts().Claimed(ctx, ref, claim); err != nil {
		t.Fatal(err)
	}
	// Same state again: nothing to do, so no third delete either way.
	if err := c.StageFacts().Claimed(ctx, ref, claim); err != nil {
		t.Fatalf("idempotent pass: err=%v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(deletes) != 2 || deletes[0] != "stage/010-actionable" || deletes[1] != "stage/010-actionable" {
		t.Fatalf("deletes = %v, want the remove to reach the API both times", deletes)
	}
	if strings.Join(labels, ",") != "bug,stage/020-claimed" {
		t.Fatalf("item carries %v", labels)
	}
}

// The plain RemoveLabel keeps its crash-retry dedupe: the same remove in
// the same journal is applied once.
func TestRemoveLabel_PlainReplayDedupes(t *testing.T) {
	var mu sync.Mutex
	deletes := 0
	mux := http.NewServeMux()
	// v6 observes the item after every label write (executeIssueWrite).
	mux.HandleFunc("/repos/acme/widgets/issues/7", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "labels": []map[string]string{}})
	})
	mux.HandleFunc("/repos/acme/widgets/issues/7/labels/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		deletes++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := NewClientForTest(srv.URL, "acme", []string{"widgets"}, testLogger())
	c.SetMutationBoundary(replayTestBoundary(t))
	for i := 0; i < 2; i++ {
		if err := c.RemoveLabel(context.Background(), "acme/widgets", 7, "stage/010-actionable"); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if deletes != 1 {
		t.Fatalf("deletes = %d, want the replay deduped", deletes)
	}
}

// issueLabelFixture is one issue whose labels and updated_at the handlers
// mutate the way GitHub does: every add or remove bumps updated_at.
type issueLabelFixture struct {
	mu      sync.Mutex
	labels  []string
	updated time.Time
	adds    [][]string
	deletes []string
}

func newIssueLabelFixture(t *testing.T, labels ...string) (*issueLabelFixture, *Client) {
	t.Helper()
	f := &issueLabelFixture{labels: labels, updated: time.Date(2026, 10, 16, 19, 0, 0, 0, time.UTC)}
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/acme/widgets/issues/7", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		out := map[string]any{"number": 7, "updated_at": f.updated.Format(time.RFC3339), "labels": []map[string]string{}}
		for _, l := range f.labels {
			out["labels"] = append(out["labels"].([]map[string]string), map[string]string{"name": l})
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("/repos/acme/widgets/issues/7/labels", func(w http.ResponseWriter, r *http.Request) {
		var body []string
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.adds = append(f.adds, body)
		f.labels = append(f.labels, body...)
		f.updated = f.updated.Add(time.Minute)
		_, _ = w.Write([]byte(`[]`))
	})
	mux.HandleFunc("/repos/acme/widgets/issues/7/labels/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/repos/acme/widgets/issues/7/labels/")
		f.mu.Lock()
		defer f.mu.Unlock()
		f.deletes = append(f.deletes, name)
		var keep []string
		for _, l := range f.labels {
			if l != name {
				keep = append(keep, l)
			}
		}
		f.labels = keep
		f.updated = f.updated.Add(time.Minute)
		w.WriteHeader(http.StatusOK)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c := NewClientForTest(srv.URL, "acme", []string{"widgets"}, testLogger())
	c.SetMutationBoundary(replayTestBoundary(t))
	return f, c
}

func (f *issueLabelFixture) readd(labels ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.labels = append(f.labels, labels...)
	f.updated = f.updated.Add(time.Minute)
}

// hivecommons/hive#12560 had no stage label at all because every plain
// label write on it replayed as "already applied". The claim-release hook
// removes through a fresh read: the second lapse of a claim on the same
// issue reaches the API again, and labels the item does not carry are not
// requested.
func TestRemoveLabelsFresh_RemovesAgainAfterReadd(t *testing.T) {
	f, c := newIssueLabelFixture(t, "bug", "stage/020-claimed", "stage/030-pr-in-progress")
	ctx := context.Background()
	if err := c.RemoveLabelsFresh(ctx, "acme/widgets", 7, "stage/020-claimed", "stage/030-pr-in-progress", "hive/preempted-x"); err != nil {
		t.Fatal(err)
	}
	f.readd("stage/030-pr-in-progress")
	if err := c.RemoveLabelsFresh(ctx, "acme/widgets", 7, "stage/020-claimed", "stage/030-pr-in-progress"); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.Join(f.deletes, ",") != "stage/020-claimed,stage/030-pr-in-progress,stage/030-pr-in-progress" {
		t.Fatalf("deletes = %v", f.deletes)
	}
	if strings.Join(f.labels, ",") != "bug" {
		t.Fatalf("item carries %v", f.labels)
	}
}

// A claim request's ownership label goes on against a fresh read: a second
// claim after the first lapsed is written, not replayed, and a stage label
// handed to AddLabelsFresh is dropped — the stage is the engine's to write.
func TestAddLabelsFresh_RewritesAfterLapseAndRefusesStageLabels(t *testing.T) {
	f, c := newIssueLabelFixture(t, "bug", "stage/010-actionable")
	ctx := context.Background()
	if err := c.AddLabelsFresh(ctx, "acme/widgets", 7, "hive/claimed-by-scanner", stagelabels.PRInProgress.Label()); err != nil {
		t.Fatal(err)
	}
	// The claim lapsed: the hooks took the label off.
	f.mu.Lock()
	f.labels = []string{"bug", "stage/010-actionable"}
	f.updated = f.updated.Add(time.Hour)
	f.mu.Unlock()
	if err := c.AddLabelsFresh(ctx, "acme/widgets", 7, "hive/claimed-by-scanner"); err != nil {
		t.Fatal(err)
	}
	// Already there: nothing is written.
	if err := c.AddLabelsFresh(ctx, "acme/widgets", 7, "hive/claimed-by-scanner"); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.adds) != 2 || strings.Join(f.adds[0], ",") != "hive/claimed-by-scanner" || strings.Join(f.adds[1], ",") != "hive/claimed-by-scanner" {
		t.Fatalf("adds = %v, want one ownership-label add per claim and no stage label", f.adds)
	}
	if len(f.deletes) != 0 {
		t.Fatalf("deletes = %v, want none (the stage is not this path's)", f.deletes)
	}
	if strings.Join(f.labels, ",") != "bug,stage/010-actionable,hive/claimed-by-scanner" {
		t.Fatalf("item carries %v", f.labels)
	}
}

// The in-progress sweep's "start mark lapsed" removal is keyed to the list
// payload's updated_at (hivecommons/hive#12481 logged "label removed" while
// GitHub kept stage/030): a second lapse on the same issue, seen with a
// newer updated_at, reaches the API; the same payload twice still dedupes.
func TestRemoveInProgressLabel_ObservedKeyedPerPayload(t *testing.T) {
	f, c := newIssueLabelFixture(t, "stage/030-pr-in-progress")
	ctx := context.Background()
	at := time.Date(2026, 10, 16, 20, 0, 0, 0, time.UTC)
	first := Issue{Repo: "acme/widgets", Number: 7, Labels: []string{"stage/030-pr-in-progress"}, UpdatedAt: at}
	c.removeInProgressLabel(ctx, &first, "start mark lapsed", nil)
	retry := Issue{Repo: "acme/widgets", Number: 7, Labels: []string{"stage/030-pr-in-progress"}, UpdatedAt: at}
	c.removeInProgressLabel(ctx, &retry, "start mark lapsed", nil)
	f.readd("stage/030-pr-in-progress")
	later := Issue{Repo: "acme/widgets", Number: 7, Labels: []string{"stage/030-pr-in-progress"}, UpdatedAt: at.Add(2 * time.Hour)}
	c.removeInProgressLabel(ctx, &later, "start mark lapsed", nil)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.deletes) != 2 {
		t.Fatalf("deletes = %v, want the first and the later removal, not the retry", f.deletes)
	}
	if len(f.labels) != 0 {
		t.Fatalf("item carries %v", f.labels)
	}
}

// TestStageLabeler_PublishesDCOVerdictWhenStageLabelsSuppressed covers the
// gate exception for the hive-owned DCO pair. The stage-label gate holds
// every stage, role and ownership label off a person's PR that has not
// opted in, but the DCO pair is a factual commit-check verdict the merge
// workflow reads. Prow's dco plugin no longer publishes it for
// hivecommons, so suppressing it here left green PRs with no DCO signal at
// all (hivecommons/hive#22842).
func TestStageLabeler_PublishesDCOVerdictWhenStageLabelsSuppressed(t *testing.T) {
	now := time.Date(2026, 12, 10, 17, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	labels := []string{"bug", stagelabels.DCONo.Label()}
	updated := now
	var adds [][]string
	var deletes []string
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/acme/widgets/issues/7", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		out := map[string]any{
			"number":       7,
			"updated_at":   updated.Format(time.RFC3339),
			"pull_request": map[string]any{},
			"user":         map[string]string{"login": "visitor"},
			"created_at":   now.Add(time.Minute).Format(time.RFC3339),
			"labels":       []map[string]string{},
		}
		for _, l := range labels {
			out["labels"] = append(out["labels"].([]map[string]string), map[string]string{"name": l})
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("/repos/acme/widgets/issues/7/labels", func(w http.ResponseWriter, r *http.Request) {
		var body []string
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		defer mu.Unlock()
		adds = append(adds, body)
		labels = append(labels, body...)
		updated = updated.Add(time.Minute)
		_, _ = w.Write([]byte(`[]`))
	})
	mux.HandleFunc("/repos/acme/widgets/issues/7/labels/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/repos/acme/widgets/issues/7/labels/")
		mu.Lock()
		defer mu.Unlock()
		deletes = append(deletes, name)
		var keep []string
		for _, l := range labels {
			if l != name {
				keep = append(keep, l)
			}
		}
		labels = keep
		updated = updated.Add(time.Minute)
		w.WriteHeader(http.StatusOK)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := newTestClient(t, srv, "acme", []string{"widgets"})
	c.SetMutationBoundary(replayTestBoundary(t))
	gate := a1Gate(t, writeback.Config{}, map[string]int{"acme/widgets": 6}, &bytes.Buffer{}, now)
	gate.ObserveRepo("acme/widgets")
	c.SetWritebackGate(gate)

	l := c.StageLabeler()
	ctx := context.Background()
	if _, err := l.Labels(ctx, "acme", "widgets", 7); err != nil {
		t.Fatal(err)
	}
	// The stage pass's plan for a now-signed head: drop no-dco, add the
	// stage, role and dco labels. Every stage/role label is gated; the DCO
	// pair is not.
	if err := l.RemoveLabel(ctx, "acme", "widgets", 7, stagelabels.DCONo.Label()); err != nil {
		t.Fatal(err)
	}
	if err := l.AddLabels(ctx, "acme", "widgets", 7, []string{
		stagelabels.ReviewPending.Label(), stagelabels.RoleContributor.Label(), stagelabels.DCOYes.Label(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.AddLabels(ctx, "acme", "widgets", 7, []string{stagelabels.ReviewPending.Label()}); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if strings.Join(deletes, ",") != stagelabels.DCONo.Label() {
		t.Fatalf("deletes = %v, want the stale no-dco removed", deletes)
	}
	if len(adds) != 1 || strings.Join(adds[0], ",") != stagelabels.DCOYes.Label() {
		t.Fatalf("adds = %v, want only the dco verdict published", adds)
	}
	if got := strings.Join(labels, ","); got != "bug,dco" {
		t.Fatalf("item carries %v, want bug,dco", got)
	}
}
