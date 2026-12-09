package inbox

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// newCompleteService builds a service whose store-only operations
// (CompleteLinked) can be exercised without any source.
func newCompleteService(t *testing.T) *Service {
	t.Helper()
	svc := NewService(testCompleteConfig(), NewStore(filepath.Join(t.TempDir(), "inbox.json")), nil, nil, nil)
	svc.Now = func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) }
	svc.Run = func(fn func()) { fn() }
	return svc
}

func testCompleteConfig() (c config.InboxConfig) { return }

const completeIssueURL = "https://github.com/o/r/issues/50"

func completeItems(t *testing.T, svc *Service) []Item {
	t.Helper()
	items := []Item{{Source: "plaud", ID: "rec-1"}}
	svc.Store.Apply(items)
	return items
}

// CompleteLinked files the route with the issue URL and children (the shape
// the RFC finder records), clears a dismissal and makes the item processed.
func TestCompleteLinkedRecordsRouteAndHistory(t *testing.T) {
	svc := newCompleteService(t)
	if err := svc.DismissBy("andy", "plaud", "rec-1", true); err != nil {
		t.Fatal(err)
	}
	st, linked, err := svc.CompleteLinked("plaud", "rec-1", Result{
		URL:      completeIssueURL,
		Children: []string{"https://github.com/o/r/issues/51", completeIssueURL, " https://github.com/o/r/issues/52 "},
	}, "andy")
	if err != nil || !linked {
		t.Fatalf("complete = (%+v, %v, %v)", st, linked, err)
	}
	if st.Status != StatusFiled || st.URL != completeIssueURL {
		t.Fatalf("route state = %+v", st)
	}
	items := completeItems(t, svc)
	if !items[0].Processed || items[0].Dismissed {
		t.Fatalf("item = %+v, want processed and not dismissed", items[0])
	}
	rt := items[0].Routes[DestSpekRFC]
	if rt == nil || rt.Status != StatusFiled || rt.URL != completeIssueURL || len(rt.Children) != 2 || rt.Children[0] != "https://github.com/o/r/issues/51" {
		t.Fatalf("route = %+v", rt)
	}
	h := svc.Store.History("plaud/rec-1")
	// The dismissal's knowledge record stays; the linked issue appends.
	if len(h) != 2 || h[0].Destination != ShareDestKnowledge {
		t.Fatalf("history = %+v", h)
	}
	r := h[1]
	if r.Destination != ShareDestRFC || r.Actor != "andy" || r.Status != ShareDone || r.FinishedAt == nil {
		t.Fatalf("linked record = %+v", r)
	}
	if r.Ref == nil || r.Ref.URL != completeIssueURL || r.Ref.Number != 50 {
		t.Fatalf("ref = %+v", r.Ref)
	}
}

// Repeating the call with the same issue adds nothing; a different issue
// appends another record.
func TestCompleteLinkedIdempotentPerIssue(t *testing.T) {
	svc := newCompleteService(t)
	for i := 0; i < 2; i++ {
		_, linked, err := svc.CompleteLinked("plaud", "rec-1", Result{URL: completeIssueURL}, "andy")
		if err != nil {
			t.Fatal(err)
		}
		if want := i == 0; linked != want {
			t.Fatalf("call %d linked = %v, want %v", i, linked, want)
		}
	}
	if h := svc.Store.History("plaud/rec-1"); len(h) != 1 {
		t.Fatalf("history after repeat = %+v", h)
	}
	if _, linked, err := svc.CompleteLinked("plaud", "rec-1", Result{URL: "https://github.com/o/r/issues/99"}, "ana"); err != nil || !linked {
		t.Fatalf("other issue = (%v, %v)", linked, err)
	}
	if h := svc.Store.History("plaud/rec-1"); len(h) != 2 || h[1].Ref.Number != 99 || h[1].Actor != "ana" {
		t.Fatalf("history after other issue = %+v", h)
	}
}

// An RFC share still in progress (an agent was kicked, the issue was filed
// outside before it replied) is finished as done with the linked issue,
// like RecordRFCPublished completes it.
func TestCompleteLinkedFinishesDelegatedShare(t *testing.T) {
	svc := newCompleteService(t)
	if _, err := svc.RecordShare("plaud/rec-1", ShareRecord{Destination: ShareDestRFC, Actor: "andy", Status: ShareInProgress}); err != nil {
		t.Fatal(err)
	}
	if _, linked, err := svc.CompleteLinked("plaud", "rec-1", Result{URL: completeIssueURL}, "ana"); err != nil || !linked {
		t.Fatalf("complete = (%v, %v)", linked, err)
	}
	h := svc.Store.History("plaud/rec-1")
	if len(h) != 1 || h[0].Status != ShareDone || h[0].Actor != "andy" || h[0].Ref == nil || h[0].Ref.URL != completeIssueURL {
		t.Fatalf("history = %+v", h)
	}
}

func TestCompleteLinkedRequiresIssueURL(t *testing.T) {
	svc := newCompleteService(t)
	if _, _, err := svc.CompleteLinked("plaud", "rec-1", Result{}, "andy"); !errors.Is(err, ErrNoIssueURL) {
		t.Fatalf("err = %v, want ErrNoIssueURL", err)
	}
}

// The persisted state survives a store reload (another Service instance
// reading the same file), so GET /api/inbox keeps showing the link.
func TestCompleteLinkedPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inbox.json")
	svc := NewService(testCompleteConfig(), NewStore(path), nil, nil, nil)
	if _, _, err := svc.CompleteLinked("plaud", "rec-1", Result{URL: completeIssueURL}, "andy"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("store file: %v", err)
	}
	reloaded := NewService(testCompleteConfig(), NewStore(path), nil, nil, nil)
	items := completeItems(t, reloaded)
	if !items[0].Processed || items[0].Routes[DestSpekRFC] == nil || len(items[0].ShareHistory) != 1 {
		t.Fatalf("reloaded item = %+v", items[0])
	}
}
