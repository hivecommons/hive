package inbox

import (
	"sort"
	"time"
)

// The Inbox list order (newest first, deterministically). The listing
// aggregates items from several sources, so an order keyed on RecordedAt
// alone is not total: items can share a timestamp, and a source that bypassed
// the date resolver (dates.go) can produce a zero RecordedAt that must never
// sort ahead of a dated item. A listed item is dated before it gets here, so
// the zero case is defensive. sortItems therefore applies this total order:
//
//  1. RecordedAt descending. Items with no timestamp at all sort last,
//     never first, and never interleave with dated items.
//  2. Equal RecordedAt (or both without one) falls back to a second real
//     timestamp when the items have one: the newest activity timestamp
//     persisted for the item (a route update or a share). No timestamp is
//     invented; items without any activity state keep falling through.
//  3. The final tiebreak is (Source, ID) ascending, so the order is the
//     same across sources, restarts and poll cycles.
//
// The client renders the list in exactly this order (its grouping only
// adds date headers between items); only the server re-orders it.
func sortItems(items []Item) {
	sort.SliceStable(items, func(i, j int) bool { return itemBefore(items[i], items[j]) })
}

// ReverseOldest turns the newest-first total order into the oldest-first one
// in place. It reverses only the dated items: a tail still missing a date (a
// source that bypassed dates.go) stays pinned last, in both directions. The order
// stays one total order across every source; the client's date groups are
// derived from the same RecordedAt that drove the sort.
func ReverseOldest(items []Item) {
	dated := len(items)
	for dated > 0 && items[dated-1].RecordedAt.IsZero() {
		dated--
	}
	for i, j := 0, dated-1; i < j; i, j = i+1, j-1 {
		items[i], items[j] = items[j], items[i]
	}
}

// itemBefore reports whether a sorts before b in the list.
func itemBefore(a, b Item) bool {
	switch {
	case a.RecordedAt.IsZero() && !b.RecordedAt.IsZero():
		return false // no timestamp sorts last, never first
	case !a.RecordedAt.IsZero() && b.RecordedAt.IsZero():
		return true
	case !a.RecordedAt.IsZero() && !a.RecordedAt.Equal(b.RecordedAt):
		return a.RecordedAt.After(b.RecordedAt)
	}
	// Equal RecordedAt (or neither item has one): a second real timestamp,
	// when one exists, still breaks the tie deterministically.
	if as, bs := itemActivityTime(a), itemActivityTime(b); !as.Equal(bs) {
		switch {
		case as.IsZero():
			return false
		case bs.IsZero():
			return true
		default:
			return as.After(bs)
		}
	}
	// Final deterministic tiebreak on the item key.
	if a.Source != b.Source {
		return a.Source < b.Source
	}
	return a.ID < b.ID
}

// itemActivityTime is the newest real timestamp persisted for an item: the
// last route update, waiting share intent update, or share start/finish.
// It is zero for an item no route or share has touched; nothing is made up.
func itemActivityTime(it Item) time.Time {
	var latest time.Time
	consider := func(t time.Time) {
		if t.After(latest) {
			latest = t
		}
	}
	for _, r := range it.Routes {
		if r != nil {
			consider(r.UpdatedAt)
		}
	}
	for _, in := range it.ShareIntents {
		if in != nil {
			consider(in.UpdatedAt)
		}
	}
	for _, h := range it.ShareHistory {
		if h == nil {
			continue
		}
		consider(h.StartedAt)
		if h.FinishedAt != nil {
			consider(*h.FinishedAt)
		}
	}
	return latest
}
