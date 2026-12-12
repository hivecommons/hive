package panes

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/tui/client"
)

func queueOf(items ...client.ReviewQueueItem) client.ReviewQueue {
	return client.ReviewQueue{Total: len(items), Items: items}
}

func rqItem(pos int, repo string, n int) client.ReviewQueueItem {
	return client.ReviewQueueItem{Position: pos, Repo: repo, Number: n, Title: "t", Reasons: []string{"reason " + repo}}
}

// TestReviewQueueEmptyAndUnavailableRenderDifferently is the acceptance
// criterion: an empty queue and a queue that could not be read must not look
// alike.
func TestReviewQueueEmptyAndUnavailableRenderDifferently(t *testing.T) {
	empty := NewReviewQueueOverlay().SetQueue(queueOf()).View(100)
	if !strings.Contains(empty, "queue is empty") || strings.Contains(empty, "unavailable") {
		t.Errorf("empty queue view wrong:\n%s", empty)
	}
	cases := map[string]error{
		"forbidden": &client.APIError{StatusCode: http.StatusForbidden},
		"5xx":       &client.APIError{StatusCode: http.StatusInternalServerError, Body: "boom"},
		"transport": errors.New("connection refused"),
	}
	for name, err := range cases {
		got := NewReviewQueueOverlay().SetQueue(queueOf(rqItem(1, "o/r", 1))).SetError(err).View(100)
		if !strings.Contains(got, "Review queue unavailable") || strings.Contains(got, "queue is empty") {
			t.Errorf("%s: unavailable view wrong:\n%s", name, got)
		}
		if strings.Contains(got, "o/r#1") {
			t.Errorf("%s: stale rows survived a failed read:\n%s", name, got)
		}
	}
	if got := NewReviewQueueOverlay().SetError(cases["forbidden"]).View(100); !strings.Contains(got, "access denied") {
		t.Errorf("403 not phrased as access denied:\n%s", got)
	}
}

func TestReviewQueueShowsRefActionAndWhyInAPIOrder(t *testing.T) {
	held := rqItem(2, "o/b", 7)
	held.Held = true
	held.Reasons = []string{"first", "second"}
	view := NewReviewQueueOverlay().SetQueue(queueOf(rqItem(1, "o/a", 3), held)).View(120)
	a, b := strings.Index(view, "o/a#3"), strings.Index(view, "o/b#7")
	if a < 0 || b < 0 || a > b {
		t.Fatalf("items missing or out of API order:\n%s", view)
	}
	for _, want := range []string{"do:  Resolve the hold", "why: first; second", "do:  Review: no verdict yet"} {
		if !strings.Contains(view, want) {
			t.Errorf("view lacks %q:\n%s", want, view)
		}
	}
}

func TestReviewQueueCursorFollowsRefAcrossRefresh(t *testing.T) {
	o := NewReviewQueueOverlay().SetQueue(queueOf(rqItem(1, "o/a", 1), rqItem(2, "o/b", 2))).Move(1)
	o = o.Move(5) // clamped
	if it, _ := o.Selected(); it.Ref() != "o/b#2" {
		t.Fatalf("selected %q, want o/b#2", it.Ref())
	}
	o = o.Reload().SetQueue(queueOf(rqItem(1, "o/c", 3), rqItem(2, "o/b", 2)))
	if it, _ := o.Selected(); it.Ref() != "o/b#2" {
		t.Errorf("cursor moved to %q after re-rank, want o/b#2", it.Ref())
	}
	o = o.SetQueue(queueOf(rqItem(1, "o/c", 3)))
	if it, _ := o.Selected(); it.Ref() != "o/c#3" {
		t.Errorf("cursor %q after its item left, want top", it.Ref())
	}
}
