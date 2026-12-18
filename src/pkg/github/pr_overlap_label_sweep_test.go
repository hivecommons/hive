package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// #21222: on #21136 a green PR was labelled conflicts-with-open-pr because of
// #21195, which was itself DIRTY. The label was only recomputed on #21136's
// next push, so it outlived the (unmeetable) condition it described.

func TestDecideOverlapLabel(t *testing.T) {
	cases := []struct {
		name         string
		facts        OverlapLabelFacts
		wantClear    bool
		wantInReason string
		wantBlocker  int
		wantState    OverlapSiblingState
	}{
		{
			name:      "not labelled keeps",
			facts:     OverlapLabelFacts{Labeled: false},
			wantClear: false,
		},
		{
			// The #21136 shape: green PR, one sibling DIRTY, label must not persist.
			name:         "single dirty sibling clears",
			facts:        OverlapLabelFacts{Labeled: true, Siblings: []OverlapSibling{{Number: 21195, State: OverlapSiblingDirty}}},
			wantClear:    true,
			wantInReason: "#21195(dirty)",
			wantBlocker:  21195,
			wantState:    OverlapSiblingDirty,
		},
		{
			name:         "closed sibling clears",
			facts:        OverlapLabelFacts{Labeled: true, Siblings: []OverlapSibling{{Number: 7, State: OverlapSiblingClosed}}},
			wantClear:    true,
			wantInReason: "#7(closed)",
			wantBlocker:  7,
			wantState:    OverlapSiblingClosed,
		},
		{
			name:         "merged sibling clears",
			facts:        OverlapLabelFacts{Labeled: true, Siblings: []OverlapSibling{{Number: 7, State: OverlapSiblingMerged}}},
			wantClear:    true,
			wantInReason: "#7(merged)",
			wantBlocker:  7,
			wantState:    OverlapSiblingMerged,
		},
		{
			name:         "open sibling keeps and is named",
			facts:        OverlapLabelFacts{Labeled: true, Siblings: []OverlapSibling{{Number: 9, State: OverlapSiblingOpen}}},
			wantClear:    false,
			wantInReason: "blocked-by:#9(open)",
			wantBlocker:  9,
			wantState:    OverlapSiblingOpen,
		},
		{
			name: "one landable sibling is enough to keep",
			facts: OverlapLabelFacts{Labeled: true, Siblings: []OverlapSibling{
				{Number: 1, State: OverlapSiblingDirty},
				{Number: 2, State: OverlapSiblingOpen},
			}},
			wantClear:    false,
			wantInReason: "blocked-by:#2(open)",
			wantBlocker:  2,
			wantState:    OverlapSiblingOpen,
		},
		{
			name: "unknown state is conservative and keeps",
			facts: OverlapLabelFacts{Labeled: true, Siblings: []OverlapSibling{
				{Number: 3, State: OverlapSiblingUnknown},
			}},
			wantClear:    false,
			wantInReason: "blocked-by:#3(unknown)",
			wantBlocker:  3,
			wantState:    OverlapSiblingUnknown,
		},
		{
			name:         "label without siblings clears",
			facts:        OverlapLabelFacts{Labeled: true},
			wantClear:    true,
			wantInReason: "labeled-without-referenced-siblings",
		},
		{
			name: "several unmeetable siblings are all named",
			facts: OverlapLabelFacts{Labeled: true, Siblings: []OverlapSibling{
				{Number: 4, State: OverlapSiblingDirty},
				{Number: 5, State: OverlapSiblingMerged},
			}},
			wantClear:    true,
			wantInReason: "#4(dirty),#5(merged)",
			wantBlocker:  4,
			wantState:    OverlapSiblingDirty,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := DecideOverlapLabel(tc.facts)
			if d.Clear != tc.wantClear {
				t.Fatalf("Clear = %v, want %v (reason %q)", d.Clear, tc.wantClear, d.Reason)
			}
			if !strings.Contains(d.Reason, tc.wantInReason) {
				t.Fatalf("Reason = %q, want it to contain %q", d.Reason, tc.wantInReason)
			}
			if d.Blocker != tc.wantBlocker || d.BlockerState != tc.wantState {
				t.Fatalf("blocker = #%d(%s), want #%d(%s)", d.Blocker, d.BlockerState, tc.wantBlocker, tc.wantState)
			}
		})
	}
}

type overlapLabelRecorder struct {
	mu      sync.Mutex
	removed []string
}

func overlapLabelServer(t *testing.T, prNumber, sibling int, siblingJSON, comment string) (*httptest.Server, *overlapLabelRecorder) {
	t.Helper()
	rec := &overlapLabelRecorder{}
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/o/r/pulls", func(w http.ResponseWriter, r *http.Request) {
		out := []map[string]any{{
			"number": prNumber, "state": "open", "title": "fix thing",
			"updated_at": "2026-10-27T01:00:00Z",
			"head":       map[string]any{"sha": "abc"},
			"labels":     []map[string]any{{"name": OverlapConflictLabel}},
		}}
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc(fmt.Sprintf("/repos/o/r/pulls/%d", sibling), func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(siblingJSON))
	})
	mux.HandleFunc(fmt.Sprintf("/repos/o/r/issues/%d/comments", prNumber), func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 1, "body": comment}})
	})
	mux.HandleFunc(fmt.Sprintf("/repos/o/r/issues/%d/labels/", prNumber), func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			rec.mu.Lock()
			rec.removed = append(rec.removed, strings.TrimPrefix(r.URL.Path, fmt.Sprintf("/repos/o/r/issues/%d/labels/", prNumber)))
			rec.mu.Unlock()
		}
		_, _ = w.Write([]byte(`[]`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	})
	return httptest.NewServer(mux), rec
}

const overlapComment = "<!-- hive-pr-overlap -->\n\n" +
	"| PR | Title | Relation | Files | State |\n| --- | --- | --- | --- | --- |\n" +
	"| #21195 | fix the same files | CONFLICT | `pkg/egress.go` (conflict) | dirty |\n"

func TestSweepOverlapLabels_DirtySiblingClearsLabel(t *testing.T) {
	srv, rec := overlapLabelServer(t, 21136, 21195, `{"number":21195,"state":"open","mergeable":false,"mergeable_state":"dirty"}`, overlapComment)
	defer srv.Close()
	c := newTestClient(t, srv, "o", []string{"r"})

	var audited []OverlapLabelEvent
	res, err := c.SweepOverlapLabels(context.Background(), OverlapLabelSweepOptions{
		Audit: func(e OverlapLabelEvent) { audited = append(audited, e) },
	})
	if err != nil {
		t.Fatalf("SweepOverlapLabels: %v", err)
	}
	if res.Scanned != 1 || len(res.Cleared) != 1 || res.Kept != 0 {
		t.Fatalf("result = %+v, want one cleared", res)
	}
	if len(rec.removed) != 1 || rec.removed[0] != OverlapConflictLabel {
		t.Fatalf("removed = %v, want [%s]", rec.removed, OverlapConflictLabel)
	}
	if res.Cleared[0].Number != 21136 || !strings.Contains(res.Cleared[0].Reason, "#21195(dirty)") {
		t.Fatalf("cleared event = %+v, want #21195(dirty) named", res.Cleared[0])
	}
	if len(audited) != 1 || audited[0].Action != OverlapLabelActionCleared {
		t.Fatalf("audit = %+v, want one cleared event", audited)
	}
}

func TestSweepOverlapLabels_OpenSiblingKeepsLabel(t *testing.T) {
	srv, rec := overlapLabelServer(t, 21136, 21195, `{"number":21195,"state":"open","mergeable":true,"mergeable_state":"clean"}`, overlapComment)
	defer srv.Close()
	c := newTestClient(t, srv, "o", []string{"r"})

	res, err := c.SweepOverlapLabels(context.Background(), OverlapLabelSweepOptions{})
	if err != nil {
		t.Fatalf("SweepOverlapLabels: %v", err)
	}
	if len(rec.removed) != 0 {
		t.Fatalf("removed = %v, want nothing while the sibling can land", rec.removed)
	}
	if res.Kept != 1 || len(res.Cleared) != 0 {
		t.Fatalf("result = %+v, want one kept", res)
	}
}

func TestSweepOverlapLabels_ClosedSiblingClearsLabel(t *testing.T) {
	srv, rec := overlapLabelServer(t, 21136, 21195, `{"number":21195,"state":"closed","merged":false}`, overlapComment)
	defer srv.Close()
	c := newTestClient(t, srv, "o", []string{"r"})

	if _, err := c.SweepOverlapLabels(context.Background(), OverlapLabelSweepOptions{}); err != nil {
		t.Fatalf("SweepOverlapLabels: %v", err)
	}
	if len(rec.removed) != 1 {
		t.Fatalf("removed = %v, want the stale label cleared", rec.removed)
	}
}

// The sweep only examines PRs already carrying the label; an unlabelled PR
// costs nothing beyond the listing.
func TestSweepOverlapLabels_IgnoresUnlabelledPRs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/o/r/pulls" {
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"number": 5, "state": "open", "updated_at": time.Now().UTC().Format(time.RFC3339),
			}})
			return
		}
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
	}))
	defer srv.Close()
	c := newTestClient(t, srv, "o", []string{"r"})
	res, err := c.SweepOverlapLabels(context.Background(), OverlapLabelSweepOptions{})
	if err != nil {
		t.Fatalf("SweepOverlapLabels: %v", err)
	}
	if res.Scanned != 0 || res.Actions() != 0 {
		t.Fatalf("result = %+v, want nothing scanned", res)
	}
}
