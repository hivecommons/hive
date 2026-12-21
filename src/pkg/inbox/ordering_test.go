package inbox

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// The Inbox list is newest first under a total order (ordering.go): items
// with no timestamp sort last, never first, and never interleave with dated
// items; equal RecordedAt falls back to a real activity timestamp and then
// to (Source, ID), so the order never depends on source or map order.

func orderingItem(source, id string, at time.Time) Item {
	return Item{Source: source, ID: id, RecordedAt: at}
}

func orderingKeys(items []Item) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Key())
	}
	return out
}

func TestSortItemsNewestFirstAcrossMixedSources(t *testing.T) {
	base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	items := []Item{
		orderingItem("plaud", "old", base),
		orderingItem("zoom", "newest", base.Add(3*time.Hour)),
		orderingItem("wisprflow", "middle", base.Add(time.Hour)),
		orderingItem("upload", "older", base.Add(-time.Hour)),
	}
	sortItems(items)
	got := orderingKeys(items)
	want := []string{"zoom/newest", "wisprflow/middle", "plaud/old", "upload/older"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}

func TestSortItemsZeroTimestampsSortLastNeverFirst(t *testing.T) {
	dated := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	items := []Item{
		orderingItem("plaud", "undated-b", time.Time{}),
		orderingItem("plaud", "dated", dated),
		orderingItem("zoom", "undated-a", time.Time{}),
		orderingItem("upload", "also-undated", time.Time{}),
	}
	sortItems(items)
	got := orderingKeys(items)
	if got[0] != "plaud/dated" {
		t.Fatalf("first = %q, want the only dated item first", got[0])
	}
	for _, k := range got[1:] {
		if k == "plaud/dated" {
			t.Fatalf("dated item interleaved: %v", got)
		}
	}
	// Undated items still have a deterministic order (here: no activity
	// timestamps either, so the (Source, ID) tiebreak decides).
	want := []string{"plaud/dated", "plaud/undated-b", "upload/also-undated", "zoom/undated-a"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}

func TestSortItemsTiesBreakOnRealActivityThenKey(t *testing.T) {
	at := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	later := at.Add(2 * time.Hour)
	// Same RecordedAt: the item with a later real route update sorts first.
	act := orderingItem("plaud", "acted", at)
	act.Routes = map[string]*RouteState{DestSpekRFC: {Status: StatusFiled, UpdatedAt: later}}
	quiet := orderingItem("plaud", "quiet", at)
	// Same RecordedAt and no activity state at all: (Source, ID) decides.
	b := orderingItem("zoom", "b", at)
	a := orderingItem("zoom", "a", at)
	items := []Item{quiet, b, a, act}
	sortItems(items)
	got := orderingKeys(items)
	want := []string{"plaud/acted", "plaud/quiet", "zoom/a", "zoom/b"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}

// The order must not depend on the input order (aggregation order varies
// across sources and poll cycles).
func TestSortItemsIsTotalAcrossInputOrders(t *testing.T) {
	base := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	mk := func() []Item {
		return []Item{
			orderingItem("plaud", "tie-b", base),
			orderingItem("plaud", "tie-a", base),
			orderingItem("zoom", "newer", base.Add(time.Minute)),
			orderingItem("teams", "undated", time.Time{}),
		}
	}
	var first []string
	for i := 0; i < 8; i++ {
		items := mk()
		// Rotate the input so a partial (RecordedAt-only) sort would land
		// the ties differently across runs.
		if i%2 == 1 {
			items = append(items[1:], items[0])
		}
		sortItems(items)
		got := orderingKeys(items)
		if i == 0 {
			first = got
			continue
		}
		for j := range first {
			if got[j] != first[j] {
				t.Fatalf("run %d order = %v, want %v", i, got, first)
			}
		}
	}
	want := []string{"zoom/newer", "plaud/tie-a", "plaud/tie-b", "teams/undated"}
	for i := range want {
		if first[i] != want[i] {
			t.Fatalf("order = %v, want %v", first, want)
		}
	}
}

// orderingFakeSource is one source type with a fixed item set, for the
// service-level ordering regression below.
type orderingFakeSource struct {
	typ   string
	items []Item
}

func (f *orderingFakeSource) Type() string                                 { return f.typ }
func (f *orderingFakeSource) List(context.Context) ([]Item, error)         { return f.items, nil }
func (f *orderingFakeSource) Fetch(context.Context, Item) (Content, error) { return Content{}, nil }

// A Plaud note the connector never dated used to land mid-list, because the
// old insertion sort never moved a zero-timestamp item. Since the date chain
// (dates.go) the service dates such an item by its ingest time before the
// sort, so the list holds no zero date at all: the note is the newest item, it
// carries date_source=ingest so the row says "ingested" instead of claiming a
// recording time, and its position agrees with the date the row shows. The
// zero-date tail sortItems still pins last is covered directly by
// TestSortItemsZeroTimestampsSortLastNeverFirst and
// TestReverseOldestKeepsUndatedLast. Re-reading the same set must yield the
// identical order.
func TestItemsUndatedPlaudNoteIsIngestDatedAndSortsNewest(t *testing.T) {
	dated := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	newer := dated.Add(2 * time.Hour)
	sources := []Source{
		&orderingFakeSource{typ: "plaud", items: []Item{
			orderingItem("plaud", "fresh-note-no-timestamp", time.Time{}),
			orderingItem("plaud", "older-note", dated.Add(-time.Hour)),
		}},
		&orderingFakeSource{typ: "zoom", items: []Item{
			orderingItem("zoom", "newest-meeting", newer),
		}},
		&orderingFakeSource{typ: "wisprflow", items: []Item{
			orderingItem("wisprflow", "middle-dictation", dated),
		}},
	}
	cfg := config.InboxConfig{Sources: []string{"plaud", "zoom", "wisprflow"}}
	store := NewStore(filepath.Join(t.TempDir(), "inbox.json"))
	svc := NewService(cfg, store, sources, nil, nil)

	var first []string
	for round := 0; round < 3; round++ {
		items, err := svc.Items(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		got := orderingKeys(items)
		if len(got) != 4 {
			t.Fatalf("round %d listed %d items: %v", round, len(got), got)
		}
		// The note is dated (never zero) and marked as an ingest date, so the
		// row can label it instead of showing a recording time it does not
		// have.
		for _, it := range items {
			if it.RecordedAt.IsZero() {
				t.Fatalf("round %d listed an undated item: %+v", round, it)
			}
			if it.Key() == "plaud/fresh-note-no-timestamp" && it.DateSource != DateSourceIngest {
				t.Fatalf("round %d date_source = %q, want %q", round, it.DateSource, DateSourceIngest)
			}
		}
		// The ingest date is now, so it is the newest entry, and every row's
		// position agrees with the date it displays (the client groups by it).
		if got[0] != "plaud/fresh-note-no-timestamp" {
			t.Fatalf("round %d order = %v, want the ingest-dated note first", round, got)
		}
		for i := 1; i < len(items); i++ {
			if items[i-1].RecordedAt.Before(items[i].RecordedAt) {
				t.Fatalf("round %d order is not by the resolved date at %d: %v", round, i, got)
			}
		}
		if round == 0 {
			first = got
			continue
		}
		for i := range first {
			if got[i] != first[i] {
				t.Fatalf("round %d order = %v, want the identical order %v", round, got, first)
			}
		}
	}
	want := []string{"plaud/fresh-note-no-timestamp", "zoom/newest-meeting", "wisprflow/middle-dictation", "plaud/older-note"}
	for i := range want {
		if first[i] != want[i] {
			t.Fatalf("order = %v, want %v", first, want)
		}
	}
}

// One total order across every source, in both directions. The fixture has
// one item per source - a Plaud recording dated only by its file-created
// time (the connector's fallback), a Plaud item with no timestamp at all,
// an upload, a fact and an email - and asserts the exact sequences for
// Newest and Oldest: no source gets its own ordering, the item with no
// source timestamp is dated by the hive's ingest time (dates.go) so Newest
// opens with it, and (this is what the client's date groups are derived
// from) each item's position is consistent with its own RecordedAt, which is
// the same value the row displays.
func TestItemsOneTotalOrderAcrossSourcesNewestAndOldest(t *testing.T) {
	nov14 := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	nov16 := time.Date(2026, 11, 16, 8, 0, 0, 0, time.UTC)
	nov17 := time.Date(2026, 11, 17, 9, 30, 0, 0, time.UTC)
	nov17Later := time.Date(2026, 11, 17, 11, 0, 0, 0, time.UTC)
	sources := []Source{
		&orderingFakeSource{typ: "plaud", items: []Item{
			// A note whose only real timestamp is the file's created time.
			orderingItem("plaud", "created-only", nov14),
			// A note with no timestamp anywhere: dated by ingest time, newest.
			orderingItem("plaud", "no-date", time.Time{}),
		}},
		&orderingFakeSource{typ: "upload", items: []Item{
			orderingItem("upload", "rfc-draft", nov16),
		}},
		&orderingFakeSource{typ: "email", items: []Item{
			orderingItem("email", "mailed-note", nov17),
		}},
		&orderingFakeSource{typ: "fact", items: []Item{
			orderingItem("fact", "knowledge-fact", nov17Later),
		}},
	}
	cfg := config.InboxConfig{Sources: []string{"plaud", "upload", "email", "fact"}}
	store := NewStore(filepath.Join(t.TempDir(), "inbox.json"))
	svc := NewService(cfg, store, sources, nil, nil)

	items, err := svc.Items(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	newest := orderingKeys(items)
	wantNewest := []string{"plaud/no-date", "fact/knowledge-fact", "email/mailed-note", "upload/rfc-draft", "plaud/created-only"}
	for i := range wantNewest {
		if newest[i] != wantNewest[i] {
			t.Fatalf("newest order = %v, want %v", newest, wantNewest)
		}
	}
	// Every dated item's own timestamp is non-increasing down the list, so a
	// row can never appear in a date group that contradicts its position.
	for i := 1; i < len(items); i++ {
		if items[i-1].RecordedAt.Before(items[i].RecordedAt) && !items[i].RecordedAt.IsZero() {
			t.Fatalf("newest order is not by date at %d: %v", i, newest)
		}
	}

	// Oldest is the dated sequence reversed, with the undated item still
	// pinned last: "No date" never opens the list in either direction.
	oldestItems, err := svc.Items(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ReverseOldest(oldestItems)
	oldest := orderingKeys(oldestItems)
	wantOldest := []string{"plaud/created-only", "upload/rfc-draft", "email/mailed-note", "fact/knowledge-fact", "plaud/no-date"}
	for i := range wantOldest {
		if oldest[i] != wantOldest[i] {
			t.Fatalf("oldest order = %v, want %v", oldest, wantOldest)
		}
	}
	for i := 1; i < len(oldestItems); i++ {
		if oldestItems[i-1].RecordedAt.After(oldestItems[i].RecordedAt) && !oldestItems[i].RecordedAt.IsZero() {
			t.Fatalf("oldest order is not by date at %d: %v", i, oldest)
		}
	}
}

// ReverseOldest reverses only the dated items; the undated tail stays last
// (and keeps its own deterministic order) so the oldest view never opens
// with "No date".
func TestReverseOldestKeepsUndatedLast(t *testing.T) {
	base := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	items := []Item{
		orderingItem("zoom", "newest", base.Add(2*time.Hour)),
		orderingItem("plaud", "middle", base.Add(time.Hour)),
		orderingItem("upload", "oldest-dated", base),
		orderingItem("plaud", "undated-b", time.Time{}),
		orderingItem("plaud", "undated-a", time.Time{}),
	}
	sortItems(items)
	ReverseOldest(items)
	got := orderingKeys(items)
	want := []string{"upload/oldest-dated", "plaud/middle", "zoom/newest", "plaud/undated-a", "plaud/undated-b"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("oldest order = %v, want %v", got, want)
		}
	}
}
