package inbox

import (
	"sync"
	"time"
)

// DateSourceIngest marks an item whose RecordedAt is not the source's own
// recording time but the time this hive first had the item (see
// firstSeenDates for the resolution chain). An empty DateSource means
// RecordedAt is the item's own date; only the ingest fallbacks set this, so
// the dashboard never presents an ingest time as a recording time.
const DateSourceIngest = "ingest"

// hasOwnRecordedAt reports whether it.RecordedAt is the source's own recording
// time. Durable renderers (a dibs idea, a spek seed file) state a "Recorded"
// time only when this holds, so an ingest stamp never reads as the moment the
// item was recorded.
func hasOwnRecordedAt(it Item) bool {
	return !it.RecordedAt.IsZero() && it.DateSource != DateSourceIngest
}

// firstSeenDates is the last link of the date resolution chain: it dates
// every item that reached a list without a timestamp of its own with the
// first time this hive listed it, and guarantees the invariant the dashboard
// relies on: no item is ever rendered without a date.
//
// The date stays put for the life of the process: an entry is never dropped,
// so an item that is missing from one listing (a partial source answer, a
// transient error on their side) keeps its original date when it comes back
// instead of being re-stamped with the later poll. A restart re-dates items
// that are still undated.
//
// Every listed item carries a date. The resolver runs the chain below and a
// source that genuinely has no timestamp of its own is dated by its ingest
// time (DateSourceIngest), which the dashboard labels as such rather than
// showing a date that claims to be a recording time:
//
//  1. the source's real recorded time (Plaud start time, then created, then
//     modified, then the timestamp Plaud put in the recording name; a
//     connector fact's attr_recorded_at; an email's received time; an
//     upload's added time; a hive recording's created time);
//  2. the connector fact's synthesized time (the source's updated time, or
//     the synthesis time when the source has none);
//  3. the fact file's modification time on this hive (when the hive last
//     ingested the item);
//  4. the first time this hive listed the item.
//
// The zero value is ready to use. PlaudSource keeps its own instance so a
// direct listing is dated before mergeDirect folds it into the fact view;
// Service keeps the one that covers every other source.
type firstSeenDates struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

// stamp dates the undated items in place. now is the time of this listing;
// zero means the wall clock.
func (f *firstSeenDates) stamp(items []Item, now time.Time) {
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.seen == nil {
		f.seen = make(map[string]time.Time)
	}
	for i := range items {
		if !items[i].RecordedAt.IsZero() {
			continue
		}
		seen, ok := f.seen[items[i].Key()]
		if !ok {
			seen = now
			f.seen[items[i].Key()] = seen
		}
		items[i].RecordedAt = seen
		items[i].DateSource = DateSourceIngest
	}
}
