package inbox

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/knowledge/connector"
)

// Deleting an item from a source that keeps its own copy (Plaud, a meeting
// platform, a dictation connector) must be permanent: the tombstone is keyed
// on the connector's stable source id, and every listing consults it, so a
// later sync - even one that rewrites the fact under a new slug, or that only
// becomes visible once the vendor is reachable again - never restores it.
// These tests pin that, including the sync pass after the delete and a
// restart, so a refactor cannot quietly reintroduce restoration.

// syncedFact renders one connector fact the way a sync writes it: the
// front matter carries the source id the Inbox keys the item on.
func syncedFact(typ, sourceID, title, recordedAt, summary string) string {
	return "---\n" +
		"title: " + title + "\n" +
		"type: reference\n" +
		"layer: personal\n" +
		"status: active\n" +
		"source: " + typ + "\n" +
		"connector: calls\n" +
		"source_id: " + sourceID + "\n" +
		"attr_" + typ + "_content: ready\n" +
		"synthesized: " + recordedAt + "\n" +
		"synced_at: " + recordedAt + "\n" +
		"---\n\n# " + title + "\n\n## Summary\n\n" + summary + "\n"
}

func itemIDs(items []Item) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.ID)
	}
	return out
}

func wantIDs(t *testing.T, items []Item, want ...string) {
	t.Helper()
	got := itemIDs(items)
	if len(got) != len(want) {
		t.Fatalf("items = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("items = %v, want %v", got, want)
		}
	}
}

// A deleted synced item stays gone after the next sync rewrites its fact
// under a new slug with the same source_id, after a restart, and while a
// genuinely new recording still appears.
func TestDeletedSyncedItemSurvivesResyncAndRestart(t *testing.T) {
	for _, typ := range []string{PlaudType, ZoomType, OtterType, "wisprflow"} {
		t.Run(typ, func(t *testing.T) {
			dir := t.TempDir()
			// The sync writes facts as <type>-<connector>-<source id>.md.
			writeFact(t, dir, "personal", typ+"-calls-rec-1.md", syncedFact(typ, "rec-1", "one", "2026-12-01T10:00:00Z", "first"))
			writeFact(t, dir, "personal", typ+"-calls-rec-2.md", syncedFact(typ, "rec-2", "two", "2026-12-02T10:00:00Z", "second"))

			statePath := filepath.Join(dir, "connector-state", "_inbox.json")
			newService := func() *Service {
				facts := &FactSource{ConnectorsDir: dir, SourceType: typ}
				svc := NewService(config.InboxConfig{Sources: []string{typ}}, NewStore(statePath), []Source{facts}, nil, nil)
				svc.Run = func(fn func()) { fn() }
				return svc
			}
			ctx := context.Background()
			svc := newService()
			items, err := svc.Items(ctx)
			if err != nil {
				t.Fatal(err)
			}
			wantIDs(t, items, "rec-2", "rec-1")

			if _, err := svc.DeleteItem(ctx, typ, "rec-1", DeleteOptions{Actor: "ana"}); err != nil {
				t.Fatal(err)
			}

			// The next sync: rec-1 is written again, now under a different
			// slug (as a renamed connector would) but with the same source_id,
			// and a genuinely new recording rec-3 arrives.
			if err := os.Remove(filepath.Join(dir, "personal", typ+"-calls-rec-1.md")); err != nil {
				t.Fatal(err)
			}
			writeFact(t, dir, "personal", typ+"-renamed-rec-1.md", syncedFact(typ, "rec-1", "one", "2026-12-03T09:00:00Z", "rewritten by the sync"))
			writeFact(t, dir, "personal", typ+"-renamed-rec-3.md", syncedFact(typ, "rec-3", "three", "2026-12-03T10:00:00Z", "new"))

			items, err = svc.Items(ctx)
			if err != nil {
				t.Fatal(err)
			}
			wantIDs(t, items, "rec-3", "rec-2")
			if !svc.Store.Deleted(Key(typ, "rec-1")) {
				t.Fatalf("tombstone for %s/rec-1 was lost by the sync", typ)
			}

			// A restart loads the tombstone back from the state file.
			restarted := newService()
			items, err = restarted.Items(ctx)
			if err != nil {
				t.Fatal(err)
			}
			wantIDs(t, items, "rec-3", "rec-2")
			if !restarted.Store.Deleted(Key(typ, "rec-1")) || restarted.Store.Deleted(Key(typ, "rec-3")) {
				t.Fatalf("%s: tombstone did not survive the restart", typ)
			}
		})
	}
}

// Plaud reachable at delete time, unreachable at the next listing, then
// reachable again with the recording still upstream: the item stays gone. The
// direct listing and the fact listing agree on the source id, so the same
// tombstone covers both.
func TestDeletedPlaudItemStaysGoneAsTheListingSourceChanges(t *testing.T) {
	dir := t.TempDir()
	writeFact(t, dir, "personal", "plaud-calls-rec-1.md", syncedFact(PlaudType, "rec-1", "one", "2026-12-01T10:00:00Z", "first"))
	writeFact(t, dir, "personal", "plaud-calls-rec-2.md", syncedFact(PlaudType, "rec-2", "two", "2026-12-02T10:00:00Z", "second"))

	ready := true
	fp := &fakePlaud{recs: []connector.PlaudRecording{
		{ID: "rec-1", Title: "one", RecordedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)},
		{ID: "rec-2", Title: "two", RecordedAt: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)},
	}}
	statePath := filepath.Join(dir, "connector-state", "_inbox.json")
	newService := func() (*Service, *PreferDirect) {
		src := &PreferDirect{
			Direct: &PlaudSource{Name: "calls", Reader: fp, Ready: func(context.Context) bool { return ready }},
			Facts:  &FactSource{ConnectorsDir: dir, SourceType: PlaudType},
			TTL:    time.Hour,
		}
		svc := NewService(config.InboxConfig{Sources: []string{PlaudType}}, NewStore(statePath), []Source{src}, nil, nil)
		svc.Run = func(fn func()) { fn() }
		return svc, src
	}
	ctx := context.Background()
	svc, src := newService()
	if err := src.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	items, err := svc.Items(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, items, "rec-2", "rec-1")

	if _, err := svc.DeleteItem(ctx, PlaudType, "rec-1", DeleteOptions{Actor: "ana"}); err != nil {
		t.Fatal(err)
	}

	// The next sync lists a new recording; rec-1 is still upstream.
	fp.recs = append(fp.recs, connector.PlaudRecording{ID: "rec-3", Title: "three", RecordedAt: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)})
	writeFact(t, dir, "personal", "plaud-calls-rec-3.md", syncedFact(PlaudType, "rec-3", "three", "2026-12-03T10:00:00Z", "new"))
	if err := src.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	items, err = svc.Items(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, items, "rec-3", "rec-2")

	// Plaud is unreachable now: the listing falls back to the facts, which
	// still carry rec-1.
	ready = false
	items, err = svc.Items(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, items, "rec-3", "rec-2")

	// A restart with Plaud reachable again changes nothing.
	ready = true
	restarted, src2 := newService()
	if err := src2.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	items, err = restarted.Items(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, items, "rec-3", "rec-2")
	if !restarted.Store.Deleted(Key(PlaudType, "rec-1")) {
		t.Fatal("tombstone lost across the restart")
	}
}

// The sweep that runs after every connector sync never routes a deleted item
// again, even though its source still lists it.
func TestSweepDoesNotRerouteADeletedItem(t *testing.T) {
	src := &fakeSource{items: []Item{
		{Source: PlaudType, ID: "rec-1", Title: "RFC: one", RecordedAt: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)},
		{Source: PlaudType, ID: "rec-2", Title: "RFC: two", RecordedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
	}, body: Content{Markdown: "x"}}
	spek := &recordingDest{name: DestSpekRFC, res: Result{URL: "https://github.com/o/r/issues/1"}}
	cfg := config.InboxConfig{
		Rules: []config.InboxRule{{TitlePrefix: "RFC:", Destination: DestSpekRFC}},
		Spek:  config.InboxSpek{Repo: "o/r"},
	}
	svc := newTestService(t, cfg, src, spek)
	ctx := context.Background()
	if _, err := svc.DeleteItem(ctx, PlaudType, "rec-1", DeleteOptions{Actor: "ana"}); err != nil {
		t.Fatal(err)
	}
	// The source still lists rec-1; the sweep after the next sync runs.
	routed, err := svc.Sweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if routed != 1 || len(spek.got) != 1 {
		t.Fatalf("sweep routed %d, deliveries %+v; the deleted item must be skipped", routed, spek.got)
	}
	if _, ok := svc.Store.Route(Key(PlaudType, "rec-1"), DestSpekRFC); ok {
		t.Fatal("the sweep routed a deleted item")
	}
	if r, ok := svc.Store.Route(Key(PlaudType, "rec-2"), DestSpekRFC); !ok || r.Status != StatusFiled {
		t.Fatalf("the new item was not routed: %+v %v", r, ok)
	}
}
