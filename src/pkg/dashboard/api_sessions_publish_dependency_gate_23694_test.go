package dashboard

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// A dependent feature child is filed with `hold` and its own blocked-by
// links are made right after it is filed, before the next child; the hold
// comes off only once every edge exists. A later child failing to file does
// not lose an earlier child's edges (hivecommons/hive#23694).
func TestSessionPublishFeatureGatesADependentChildUntilItsEdgeExists(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	gh.failOn = "[spektacular] Task C"
	id := e.create(t, callerRW, "spec")
	taskA := map[string]any{"id": "a", "title": "Task A", "body": "Do A."}
	taskB := map[string]any{"id": "b", "title": "Task B", "body": "Do B.", "depends_on": []string{"a"}}
	taskC := map[string]any{"id": "c", "title": "Task C", "body": "Do C."}
	rec := e.publishReq(t, callerRW, id, revisionFeatureBody("Widget", taskA, taskB, taskC), nil)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("publish with C failing = %d %s, want 502", rec.Code, rec.Body.String())
	}

	gh.mu.Lock()
	defer gh.mu.Unlock()
	// The parent is #101, A #102, B #103; C's create failed.
	if len(gh.creates) != 4 {
		t.Fatalf("creates = %d, want parent, A, B and the failed C", len(gh.creates))
	}
	if github.HasHoldLabel(gh.creates[0].Labels) || github.HasHoldLabel(gh.creates[1].Labels) {
		t.Errorf("the parent and A (no dependencies) must not be held: %v / %v", gh.creates[0].Labels, gh.creates[1].Labels)
	}
	if !github.HasHoldLabel(gh.creates[2].Labels) {
		t.Errorf("B was filed with %v; a dependent child must be filed held", gh.creates[2].Labels)
	}
	want := []string{
		"create [spektacular] Task B",
		"blocked 103 by 9102 held=true",
		"unlabel 103 hold",
		"create [spektacular] Task C",
	}
	got := strings.Join(gh.calls, "\n")
	at := 0
	for _, w := range want {
		i := strings.Index(got[at:], w)
		if i < 0 {
			t.Fatalf("calls are missing %q after position %d, or out of order:\n%s", w, at, got)
		}
		at += i + len(w)
	}
	if len(gh.blockedBy) != 1 || gh.blockedBy[0] != [2]int64{103, 9102} {
		t.Errorf("blocked_by = %v, want B (#103) blocked by A (id 9102) even though C failed", gh.blockedBy)
	}
	if github.HasHoldLabel(gh.stored[102].labels) || github.HasHoldLabel(gh.stored[103].labels) {
		t.Errorf("after its edge B must be released and A never held: A %v, B %v", gh.stored[102].labels, gh.stored[103].labels)
	}
}

// When a dependent child's edge fails it keeps its hold and the result says
// so; publishing again links the edge on the same issue, never twice, and
// leaves a reused issue's labels alone (hivecommons/hive#23694).
func TestSessionPublishFeatureKeepsAChildHeldWhenItsEdgeFails(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	gh.failBlockedBy = map[int64]error{9102: errors.New("boom")}
	id := e.create(t, callerRW, "spec")
	taskA := map[string]any{"id": "a", "title": "Task A", "body": "Do A."}
	taskB := map[string]any{"id": "b", "title": "Task B", "body": "Do B.", "depends_on": []string{"a"}}

	rec := e.publishReq(t, callerRW, id, revisionFeatureBody("Widget", taskA, taskB), nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("publish with a failed edge = %d %s, want 201", rec.Code, rec.Body.String())
	}
	kids, _ := decodeSessionJSON(t, rec)["publish"].(map[string]any)["children"].([]any)
	if len(kids) != 2 {
		t.Fatalf("children = %v, want A and B", kids)
	}
	b, _ := kids[1].(map[string]any)
	if b["number"] != float64(103) || b["held"] != true {
		t.Errorf("B = %v, want #103 reported held", b)
	}
	if errs, _ := b["blocked_by_errors"].([]any); len(errs) != 1 {
		t.Errorf("B blocked_by_errors = %v, want the failed edge", b["blocked_by_errors"])
	}
	if a, _ := kids[0].(map[string]any); a["held"] != nil {
		t.Errorf("A = %v, want it not held", a)
	}
	gh.mu.Lock()
	if !github.HasHoldLabel(gh.stored[103].labels) || len(gh.removed) != 0 {
		t.Errorf("B labels %v, removed %v: B must stay held while its edge is missing", gh.stored[103].labels, gh.removed)
	}
	if github.HasHoldLabel(gh.stored[102].labels) {
		t.Errorf("A labels %v: A must stay workable", gh.stored[102].labels)
	}
	gh.failBlockedBy = nil
	gh.existing = map[string]int{}
	for n, is := range gh.stored {
		gh.existing[is.title] = n
	}
	stored := len(gh.stored)
	gh.mu.Unlock()

	for attempt := 1; attempt <= 2; attempt++ {
		rec = e.publishReq(t, callerRW, id, revisionFeatureBody("Widget", taskA, taskB), nil)
		if rec.Code != http.StatusCreated {
			t.Fatalf("retry %d = %d %s, want 201", attempt, rec.Code, rec.Body.String())
		}
		kids, _ = decodeSessionJSON(t, rec)["publish"].(map[string]any)["children"].([]any)
		b, _ = kids[1].(map[string]any)
		if b["number"] != float64(103) || b["existed"] != true {
			t.Fatalf("retry %d B = %v, want the same #103 reused", attempt, b)
		}
		if linked, _ := b["blocked_by_linked"].([]any); len(linked) != 1 || linked[0] != float64(102) {
			t.Errorf("retry %d B blocked_by_linked = %v, want [102]", attempt, b["blocked_by_linked"])
		}
		if b["held"] != true {
			t.Errorf("retry %d B = %v, want it still reported held (a reused issue's hold is left alone)", attempt, b)
		}
	}
	gh.mu.Lock()
	defer gh.mu.Unlock()
	if len(gh.stored) != stored {
		t.Errorf("retries filed new issues: %d stored, want %d", len(gh.stored), stored)
	}
	if len(gh.blockedBy) != 1 || gh.blockedBy[0] != [2]int64{103, 9102} {
		t.Errorf("blocked_by = %v, want exactly one B<-A edge after two retries", gh.blockedBy)
	}
	if len(gh.removed) != 0 {
		t.Errorf("removed = %v, want no label taken off a reused issue", gh.removed)
	}
}
