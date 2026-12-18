package inbox

import "time"

// DateSourceIngest marks an item whose RecordedAt is not the source's own
// recording time but the time this hive first had the item: the fact's
// synthesis time, the fact file's modification time, or (for a vendor item
// with no fact yet) the first listing that carried it.
//
// Every listed item carries a date. The resolver runs the chain below and a
// source that genuinely has no timestamp of its own is dated by its ingest
// time, which the dashboard labels as such rather than showing a date that
// claims to be a recording time:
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
// An empty DateSource means RecordedAt is the item's own date. Only the
// ingest fallbacks set it, so the dashboard never presents an ingest time as
// a recording time.
const DateSourceIngest = "ingest"

// stampUndated dates every item that reached the list without a timestamp of
// its own with the time this hive listed it. It is the last link of the
// chain in DateSourceIngest and guarantees the invariant the dashboard
// relies on: no item is ever rendered without a date.
func stampUndated(items []Item, now time.Time) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	for i := range items {
		if items[i].RecordedAt.IsZero() {
			items[i].RecordedAt = now.UTC()
			items[i].DateSource = DateSourceIngest
		}
	}
}
