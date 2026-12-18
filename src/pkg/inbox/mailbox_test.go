package inbox

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// Mailbox state (mailbox.go): per-identity read/unread, flags and the
// Archive/Trash mailboxes. All of it is
// sidecar state; one login's state never appears for another.

func newMailTestStore(t *testing.T) *FolderStore {
	t.Helper()
	return NewFolderStore(filepath.Join(t.TempDir(), "mailbox.json"))
}

func TestMailboxStateReadFlagMailbox(t *testing.T) {
	fs := newMailTestStore(t)
	keys := []string{Key("plaud", "rec-1"), Key("zoom", "rec-2")}
	if err := fs.SetRead("ana", keys, true); err != nil {
		t.Fatal(err)
	}
	if err := fs.SetFlagged("ana", keys[:1], true); err != nil {
		t.Fatal(err)
	}
	if err := fs.SetMailbox("ana", keys[1:], MailboxArchive); err != nil {
		t.Fatal(err)
	}
	items := []Item{
		{Source: "plaud", ID: "rec-1", Processed: false},
		{Source: "zoom", ID: "rec-2", Processed: true},
		{Source: "upload", ID: "note.md", Processed: true},
	}
	fs.ApplyMailState(items, "ana")
	// Explicit state wins; an item without state inherits read from its
	// triaged state; mailbox defaults to the Inbox.
	if !items[0].Read || !items[0].Flagged || items[0].Mailbox != MailboxInbox {
		t.Fatalf("rec-1 = %+v", items[0])
	}
	if !items[1].Read || items[1].Flagged || items[1].Mailbox != MailboxArchive {
		t.Fatalf("rec-2 = %+v", items[1])
	}
	if !items[2].Read || items[2].Flagged || items[2].Mailbox != MailboxInbox {
		t.Fatalf("note.md = %+v", items[2])
	}
	// Trash and restore.
	if err := fs.SetMailbox("ana", keys[:1], MailboxTrash); err != nil {
		t.Fatal(err)
	}
	fs.ApplyMailState(items, "ana")
	if items[0].Mailbox != MailboxTrash {
		t.Fatalf("rec-1 mailbox = %q, want trash", items[0].Mailbox)
	}
	if err := fs.SetMailbox("ana", keys[:1], MailboxInbox); err != nil {
		t.Fatal(err)
	}
	fs.ApplyMailState(items, "ana")
	if items[0].Mailbox != MailboxInbox {
		t.Fatalf("rec-1 mailbox = %q, want restored to the Inbox", items[0].Mailbox)
	}
	// An unknown mailbox is refused, never silently treated as the Inbox.
	if err := fs.SetMailbox("ana", keys, "circular-file"); err == nil {
		t.Fatal("unknown mailbox accepted")
	}
}

// A flag is on disk, not only in memory: a new store on the same path (the
// hive's next read, or the next process) lists the item as flagged, and an
// unflag survives a reload too. This is the read-back a dashboard refresh
// does through GET /api/inbox.
func TestMailboxFlagPersistsAcrossReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mailbox.json")
	key := Key("plaud", "rec-1")
	if err := NewFolderStore(path).SetFlagged("ana", []string{key}, true); err != nil {
		t.Fatal(err)
	}
	items := []Item{{Source: "plaud", ID: "rec-1", Processed: false}}
	NewFolderStore(path).ApplyMailState(items, "ana")
	if !items[0].Flagged {
		t.Fatalf("flag lost across a reload: %+v", items[0])
	}
	// Unflagging is a write too: the star must be removable after a reload.
	if err := NewFolderStore(path).SetFlagged("ana", []string{key}, false); err != nil {
		t.Fatal(err)
	}
	items = []Item{{Source: "plaud", ID: "rec-1", Processed: false}}
	NewFolderStore(path).ApplyMailState(items, "ana")
	if items[0].Flagged {
		t.Fatalf("unflag lost across a reload: %+v", items[0])
	}
}

// Read/unread, flags, archive and trash are per identity: Bole's marks never
// appear for Ana, and the same item can be unread for one and read for the
// other.
func TestMailboxStateIsPerIdentity(t *testing.T) {
	fs := newMailTestStore(t)
	key := Key("plaud", "rec-1")
	if err := fs.SetRead("ana", []string{key}, true); err != nil {
		t.Fatal(err)
	}
	if err := fs.SetMailbox("ana", []string{key}, MailboxTrash); err != nil {
		t.Fatal(err)
	}
	items := []Item{{Source: "plaud", ID: "rec-1", Processed: false}}
	fs.ApplyMailState(items, "bole")
	if items[0].Read || items[0].Flagged || items[0].Mailbox != MailboxInbox {
		t.Fatalf("bole sees ana's state: %+v", items[0])
	}
	fs.ApplyMailState(items, "ana")
	if !items[0].Read || items[0].Mailbox != MailboxTrash {
		t.Fatalf("ana lost her state: %+v", items[0])
	}
}

// Search (search.go): operators and plain terms, run on the hive so it
// spans every folder; Trash is not searched.
func TestSearchQueryOperators(t *testing.T) {
	fs := newMailTestStore(t)
	folder, err := fs.CreateFolder(folderTestOwner, "Specs")
	if err != nil {
		t.Fatal(err)
	}
	items := []Item{
		{Source: "email", ID: "m1", Title: "Invoice question", Sender: "bob@vendor.example", RecordedAt: parseTestTime("2026-12-14T09:00:00Z"), Read: true, FolderID: folder.ID},
		{Source: "plaud", ID: "p1", Title: "Walk idea: ship the inbox", Excerpt: "notes about the inbox", RecordedAt: parseTestTime("2026-12-15T09:00:00Z")},
		{Source: "upload", ID: "u1", Title: "Trashed note", RecordedAt: parseTestTime("2026-12-13T09:00:00Z"), Read: true, Mailbox: MailboxTrash},
	}
	match := func(q string, want []string) {
		t.Helper()
		query := ParseSearchQuery(q)
		var got []string
		for _, it := range items {
			if query.Matches(it, fs, "ana") {
				got = append(got, it.Source+"/"+it.ID)
			}
		}
		if len(got) != len(want) {
			t.Fatalf("q=%q got %v, want %v", q, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("q=%q got %v, want %v", q, got, want)
			}
		}
	}
	match("inbox", []string{"plaud/p1"})
	match(`"ship the inbox"`, []string{"plaud/p1"})
	match("from:bob", []string{"email/m1"})
	match("subject:invoice", []string{"email/m1"})
	match("has:attachment", []string{"email/m1", "upload/u1"})
	match("is:unread", []string{"plaud/p1"})
	match("in:specs", []string{"email/m1"})
	match("in:inbox", []string{"plaud/p1"})
	match("after:2026-12-14", []string{"email/m1", "plaud/p1"})
	match("before:2026-12-14", []string{"upload/u1"})
	match("from:bob is:read", []string{"email/m1"})
	match("nothing-matches-this", nil)
	// Trash is excluded at the service level (below), and its items never
	// match a folder or plain query through Matches either when filtered.
}

func parseTestTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

// Service-level search: aggregation order, per-identity state applied, and
// Trash excluded.
func TestServiceSearchExcludesTrashAndAppliesIdentity(t *testing.T) {
	fs := newMailTestStore(t)
	dated := parseTestTime("2026-12-15T09:00:00Z")
	sources := []Source{
		&orderingFakeSource{typ: "plaud", items: []Item{
			{Source: "plaud", ID: "p1", Title: "Ship the inbox", RecordedAt: dated},
			{Source: "plaud", ID: "p2", Title: "Unrelated", RecordedAt: dated.Add(time.Hour)},
		}},
		&orderingFakeSource{typ: "email", items: []Item{
			{Source: "email", ID: "m1", Title: "Also about the inbox", Sender: "bob@example.com", RecordedAt: dated.Add(-time.Hour)},
		}},
	}
	cfg := config.InboxConfig{Sources: []string{"plaud", "email"}}
	svc := NewService(cfg, NewStore(filepath.Join(t.TempDir(), "inbox.json")), sources, nil, nil)
	svc.EnableFolders(fs)
	if err := fs.SetMailbox("ana", []string{Key("email", "m1")}, MailboxTrash); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Search(context.Background(), "ana", "inbox")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "p1" {
		t.Fatalf("search = %+v, want only the non-trashed match", got)
	}
	// Bole has no trash: the emailed item matches for them.
	got, err = svc.Search(context.Background(), "bole", "inbox")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("bole's search = %+v, want both matches", got)
	}
}
