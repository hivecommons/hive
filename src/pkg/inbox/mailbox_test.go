package inbox

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// Mailbox state (mailbox.go): per-identity read/unread, flags and the
// Archive/Trash mailboxes, plus the composer's drafts. All of it is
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

func TestDraftsCRUDAndPerIdentity(t *testing.T) {
	fs := newMailTestStore(t)
	d, err := fs.SaveDraft("ana", Draft{Subject: "Spec reply", Body: "words", InReplyTo: Key("plaud", "rec-1")})
	if err != nil {
		t.Fatal(err)
	}
	if d.ID == "" || d.Subject != "Spec reply" {
		t.Fatalf("saved = %+v", d)
	}
	// An update keeps the id and bumps the timestamp.
	up, err := fs.SaveDraft("ana", Draft{ID: d.ID, Subject: "Spec reply, better", Body: "more words"})
	if err != nil {
		t.Fatal(err)
	}
	if up.ID != d.ID {
		t.Fatalf("update changed the id: %q -> %q", d.ID, up.ID)
	}
	// Another draft lands newest in the list.
	if _, err := fs.SaveDraft("ana", Draft{Subject: "Second"}); err != nil {
		t.Fatal(err)
	}
	drafts := fs.Drafts("ana")
	if len(drafts) != 2 || drafts[0].Subject != "Second" || drafts[1].ID != d.ID || drafts[1].Subject != "Spec reply, better" {
		t.Fatalf("drafts = %+v", drafts)
	}
	// A foreign id prefix is refused; drafts are per identity.
	if _, err := fs.SaveDraft("ana", Draft{ID: "not-a-draft", Subject: "x"}); err == nil {
		t.Fatal("foreign id accepted")
	}
	if got := fs.Drafts("bole"); len(got) != 0 {
		t.Fatalf("bole sees ana's drafts: %+v", got)
	}
	if _, ok := fs.Draft("bole", d.ID); ok {
		t.Fatal("bole resolves ana's draft")
	}
	// Delete removes exactly that draft.
	if err := fs.DeleteDraft("ana", d.ID); err != nil {
		t.Fatal(err)
	}
	if err := fs.DeleteDraft("ana", d.ID); err == nil {
		t.Fatal("deleting a deleted draft succeeded")
	}
	if got := fs.Drafts("ana"); len(got) != 1 || got[0].Subject != "Second" {
		t.Fatalf("drafts after delete = %+v", got)
	}
}

// Search (search.go): operators and plain terms, run on the hive so it
// spans every folder; Trash is not searched.
func TestSearchQueryOperators(t *testing.T) {
	fs := newMailTestStore(t)
	folder, err := fs.CreateFolder("ana", "Specs")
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
