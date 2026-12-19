package inbox

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/knowledge/connector"
)

// The date chain: an item's own recorded time, then its fact's synthesis
// time, then the fact file's modification time on this hive. The last two
// are marked as ingest times so the dashboard labels them instead of passing
// them off as a recording date.

func TestFactSourceDateFallsBackToSynthesized(t *testing.T) {
	dir := t.TempDir()
	fact := `---
title: Renamed note
source: plaud
connector: plaud
source_id: rec-renamed
status: active
attr_plaud_file_id: rec-renamed
synthesized: 2026-11-10T08:58:00Z
synced_at: 2026-12-01T00:00:00Z
---

# Renamed note
`
	writeFact(t, dir, "personal", "plaud-plaud-rec-renamed.md", fact)
	items, err := (&FactSource{ConnectorsDir: dir, SourceType: plaudTypeName}).List(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatalf("items = %+v, err = %v", items, err)
	}
	got := items[0]
	want := time.Date(2026, 11, 10, 8, 58, 0, 0, time.UTC)
	if !got.RecordedAt.Equal(want) {
		t.Fatalf("RecordedAt = %v, want the fact's synthesized time %v", got.RecordedAt, want)
	}
	if got.DateSource != DateSourceIngest {
		t.Fatalf("DateSource = %q, want %q: the synthesized time is an ingest fallback", got.DateSource, DateSourceIngest)
	}
}

func TestFactSourceDateFallsBackToFactFileModTime(t *testing.T) {
	dir := t.TempDir()
	fact := `---
title: Renamed note
source: plaud
connector: plaud
source_id: rec-renamed
status: active
attr_plaud_file_id: rec-renamed
---

# Renamed note
`
	path := writeFact(t, dir, "personal", "plaud-plaud-rec-renamed.md", fact)
	// A fact whose front matter carries no timestamp at all: the file's own
	// modification time is the hive's ingest time.
	mod := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, mod, mod); err != nil {
		t.Fatal(err)
	}
	items, err := (&FactSource{ConnectorsDir: dir, SourceType: plaudTypeName}).List(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatalf("items = %+v, err = %v", items, err)
	}
	got := items[0]
	if got.RecordedAt.IsZero() || !got.RecordedAt.Equal(mod) {
		t.Fatalf("RecordedAt = %v, want the fact file's modification time %v", got.RecordedAt, mod)
	}
	if got.DateSource != DateSourceIngest {
		t.Fatalf("DateSource = %q, want %q", got.DateSource, DateSourceIngest)
	}
}

func TestFactSourceKeepsItsOwnRecordedTime(t *testing.T) {
	dir := t.TempDir()
	writeFact(t, dir, "personal", "plaud-plaud-rec-1.md", plaudFact)
	items, err := (&FactSource{ConnectorsDir: dir, SourceType: plaudTypeName}).List(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatalf("items = %+v, err = %v", items, err)
	}
	if got := items[0]; got.DateSource != "" {
		t.Fatalf("DateSource = %q, want empty for a source-recorded time", got.DateSource)
	}
}

// A direct Plaud listing carries no date after an upstream rename, but the
// fact still does: merging must keep the fact's date rather than listing the
// item as undated. A direct date always wins over the fact's.
func TestMergeDirectKeepsFactDate(t *testing.T) {
	factAt := time.Date(2026, 11, 10, 8, 58, 0, 0, time.UTC)
	directAt := time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)
	direct := []Item{
		{Source: PlaudType, ID: "renamed", Title: "Renamed note"},
		// The direct listing already stamped this one with its ingest time;
		// the fact still knows the recording's own date.
		{Source: PlaudType, ID: "stamped", Title: "Renamed note", RecordedAt: directAt, DateSource: DateSourceIngest},
		{Source: PlaudType, ID: "dated", Title: "Dated note", RecordedAt: directAt},
	}
	facts := []Item{
		{Source: PlaudType, ID: "renamed", RecordedAt: factAt, DateSource: DateSourceIngest, FactPath: "/tmp/x.md"},
		{Source: PlaudType, ID: "stamped", RecordedAt: factAt, FactPath: "/tmp/y.md"},
		{Source: PlaudType, ID: "dated", RecordedAt: factAt.Add(-time.Hour)},
	}
	got := mergeDirect(direct, facts)
	if len(got) != 3 {
		t.Fatalf("merged = %+v", got)
	}
	byID := map[string]Item{}
	for _, it := range got {
		byID[it.ID] = it
	}
	if !byID["renamed"].RecordedAt.Equal(factAt) || byID["renamed"].DateSource != DateSourceIngest {
		t.Fatalf("renamed = %+v, want the fact's date %v marked ingest", byID["renamed"], factAt)
	}
	if !byID["stamped"].RecordedAt.Equal(factAt) || byID["stamped"].DateSource != "" {
		t.Fatalf("stamped = %+v, want the fact's own date %v to replace the direct ingest stamp", byID["stamped"], factAt)
	}
	if !byID["dated"].RecordedAt.Equal(directAt) || byID["dated"].DateSource != "" {
		t.Fatalf("dated = %+v, want the source's own date %v", byID["dated"], directAt)
	}
}

// Nothing that reaches the list stays zero: the service dates it by ingest
// time, so sorting, grouping and the row use one resolved value.
func TestServiceItemsNeverUndated(t *testing.T) {
	src := &fakeSource{items: []Item{
		{Source: "plaud", ID: "undated", Title: "Renamed note"},
		{Source: "plaud", ID: "dated", Title: "Dated note", RecordedAt: time.Date(2026, 11, 10, 8, 0, 0, 0, time.UTC)},
	}}
	svc := newTestService(t, config.InboxConfig{Sources: []string{"plaud"}}, src)
	items, err := svc.Items(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if it.RecordedAt.IsZero() {
			t.Fatalf("item %s has no date", it.ID)
		}
	}
	var undated Item
	for _, it := range items {
		if it.ID == "undated" {
			undated = it
		}
	}
	if undated.DateSource != DateSourceIngest {
		t.Fatalf("undated.DateSource = %q, want %q", undated.DateSource, DateSourceIngest)
	}
	// The list order is the resolved one: newest first.
	if items[0].RecordedAt.Before(items[1].RecordedAt) {
		t.Fatalf("items not ordered by the resolved date: %+v", items)
	}
}

func TestFirstSeenDatesFillsOnlyMissingDates(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	dated := time.Date(2026, 11, 10, 8, 0, 0, 0, time.UTC)
	items := []Item{
		{ID: "a", RecordedAt: dated},
		{ID: "b"},
	}
	var fs firstSeenDates
	fs.stamp(items, now)
	if !items[0].RecordedAt.Equal(dated) || items[0].DateSource != "" {
		t.Fatalf("dated item was rewritten: %+v", items[0])
	}
	if !items[1].RecordedAt.Equal(now) || items[1].DateSource != DateSourceIngest {
		t.Fatalf("undated item = %+v, want the ingest time %v", items[1], now)
	}
	// A later poll keeps the first-seen date; the same id under another
	// source is a different item and gets its own.
	later := now.Add(time.Hour)
	again := []Item{{ID: "b"}, {Source: "email", ID: "b"}}
	fs.stamp(again, later)
	if !again[0].RecordedAt.Equal(now) {
		t.Fatalf("ingest date moved between polls: %v then %v", now, again[0].RecordedAt)
	}
	if !again[1].RecordedAt.Equal(later) {
		t.Fatalf("other source's item = %v, want its own first-seen time %v", again[1].RecordedAt, later)
	}
}

// The service-level fallback remembers the first time it listed an undated
// item, so a source that returns no timestamp at all (a meeting with a zero
// StartedAt) does not read "ingested just now" on every refresh.
func TestServiceItemsIngestDateStableAcrossPolls(t *testing.T) {
	src := &fakeSource{items: []Item{{Source: "plaud", ID: "undated", Title: "Renamed note"}}}
	svc := newTestService(t, config.InboxConfig{Sources: []string{"plaud"}}, src)
	first := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	svc.Now = func() time.Time { return first }
	items, err := svc.Items(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatalf("items = %+v, err = %v", items, err)
	}
	if !items[0].RecordedAt.Equal(first) || items[0].DateSource != DateSourceIngest {
		t.Fatalf("item = %+v, want the first listing time %v marked ingest", items[0], first)
	}
	svc.Now = func() time.Time { return first.Add(time.Hour) }
	items, err = svc.Items(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatalf("second items = %+v, err = %v", items, err)
	}
	if !items[0].RecordedAt.Equal(first) {
		t.Fatalf("the ingest date moved between polls: %v then %v", first, items[0].RecordedAt)
	}
}

// plaudTypeName keeps the test readable without repeating the constant.
const plaudTypeName = PlaudType

// A direct Plaud listing whose payload carries no timestamp at all is dated
// by the first time this hive listed it, and the date stays put across polls.
func TestPlaudSourceDatesUndatedByFirstSeen(t *testing.T) {
	fp := &fakePlaud{recs: []connector.PlaudRecording{{ID: "rec-x", Title: "Renamed note"}}}
	src := &PlaudSource{Name: "plaud", Reader: fp}
	ctx := context.Background()
	first, err := src.List(ctx)
	if err != nil || len(first) != 1 {
		t.Fatalf("items = %+v, err = %v", first, err)
	}
	if first[0].RecordedAt.IsZero() || first[0].DateSource != DateSourceIngest {
		t.Fatalf("item = %+v, want the first seen time marked ingest", first[0])
	}
	second, err := src.List(ctx)
	if err != nil || len(second) != 1 {
		t.Fatalf("second items = %+v, err = %v", second, err)
	}
	if !second[0].RecordedAt.Equal(first[0].RecordedAt) {
		t.Fatalf("the ingest date moved between polls: %v then %v", first[0].RecordedAt, second[0].RecordedAt)
	}
	// A listing that omits the recording (a partial Plaud answer) must not
	// forget its date: when it comes back it keeps the first-seen time.
	fp.recs = nil
	if gone, err := src.List(ctx); err != nil || len(gone) != 0 {
		t.Fatalf("empty listing: items = %+v, err = %v", gone, err)
	}
	fp.recs = []connector.PlaudRecording{{ID: "rec-x", Title: "Renamed note"}}
	third, err := src.List(ctx)
	if err != nil || len(third) != 1 {
		t.Fatalf("third items = %+v, err = %v", third, err)
	}
	if !third[0].RecordedAt.Equal(first[0].RecordedAt) {
		t.Fatalf("the ingest date was lost while the recording was absent: %v then %v", first[0].RecordedAt, third[0].RecordedAt)
	}
}

// TestDurableRenderersOmitIngestRecordedAt pins that a dibs idea and a spek
// seed file state a "Recorded" time only for the source's own date: an
// ingest stamp from the date resolver is not a recording time.
func TestDurableRenderersOmitIngestRecordedAt(t *testing.T) {
	at := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	own := Item{Source: "plaud", ID: "rec-1", RecordedAt: at}
	ingest := own
	ingest.DateSource = DateSourceIngest
	c := Content{Summary: "sum", Provenance: "plaud://recordings/rec-1"}

	if out := DibsBody(own, c); !strings.Contains(out, "_Recorded: 2026-11-15T09:00:00Z_") {
		t.Errorf("dibs body drops the source's own date:\n%s", out)
	}
	if out := DibsBody(ingest, c); strings.Contains(out, "Recorded:") {
		t.Errorf("dibs body presents an ingest stamp as the recording time:\n%s", out)
	}
	if out := string(RenderSessionFile(own, c, SessionFileOptions{})); !strings.Contains(out, "- Recorded: ") {
		t.Errorf("session file drops the source's own date:\n%s", out)
	}
	if out := string(RenderSessionFile(ingest, c, SessionFileOptions{})); strings.Contains(out, "- Recorded: ") {
		t.Errorf("session file presents an ingest stamp as the recording time:\n%s", out)
	}
}
