package inbox

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// CleanItemName trims, refuses an empty or control-laden name, and refuses
// one over the bound rather than truncating it.
func TestCleanItemName(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr error
	}{
		{"  Weekly sync  ", "Weekly sync", nil},
		{"\t\n", "", ErrItemNameRequired},
		{"", "", ErrItemNameRequired},
		{"   ", "", ErrItemNameRequired},
		{"line\nbreak", "", ErrItemNameInvalid},
		{"tab\there", "", ErrItemNameInvalid},
		{strings.Repeat("a", MaxItemNameRunes), strings.Repeat("a", MaxItemNameRunes), nil},
		{strings.Repeat("a", MaxItemNameRunes+1), "", ErrItemNameTooLong},
		// The bound counts runes, not bytes: a 200-rune name of 3-byte
		// characters is accepted.
		{strings.Repeat("é", MaxItemNameRunes), strings.Repeat("é", MaxItemNameRunes), nil},
	}
	for _, c := range cases {
		got, err := CleanItemName(c.in)
		if !errors.Is(err, c.wantErr) {
			t.Fatalf("CleanItemName(%q) err = %v, want %v", c.in, err, c.wantErr)
		}
		if got != c.want {
			t.Fatalf("CleanItemName(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// A rename survives a reload of the store (a new Store over the same file),
// so the name is not lost when the hive restarts.
func TestStoreRenamePersistsAcrossReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inbox.json")
	s := NewStore(path)
	s.Now = func() time.Time { return time.Date(2026, 12, 15, 9, 41, 13, 0, time.UTC) }
	if err := s.Rename("plaud/f_1", "  Board review  ", "ana@example.com"); err != nil {
		t.Fatal(err)
	}
	loaded := NewStore(path)
	name, ok := loaded.Name("plaud/f_1")
	if !ok || name != "  Board review  " {
		t.Fatalf("after reload Name = %q, %v", name, ok)
	}
	items := []Item{{Source: "plaud", ID: "f_1", Title: "2026-12-15 09:41:13"}}
	loaded.Apply(items)
	if items[0].DisplayName != "  Board review  " || items[0].RenamedBy != "ana@example.com" || items[0].RenamedAt.IsZero() {
		t.Fatalf("Apply = %+v", items[0])
	}
	// The source's own title is never overwritten.
	if items[0].Title != "2026-12-15 09:41:13" {
		t.Fatalf("the source title was lost: %+v", items[0])
	}
}

// A name written over a delete tombstone would recreate the entry without
// the tombstone and bring a deleted item back, so the store refuses it.
func TestStoreRenameRefusesTombstonedItem(t *testing.T) {
	s := NewStore(filepath.Join(t.TempDir(), "inbox.json"))
	if _, err := s.Tombstone("plaud/f_1", "ana"); err != nil {
		t.Fatal(err)
	}
	if err := s.Rename("plaud/f_1", "ghost", "ana"); !errors.Is(err, ErrItemNotFound) {
		t.Fatalf("Rename over a tombstone = %v, want ErrItemNotFound", err)
	}
	if !s.Deleted("plaud/f_1") {
		t.Fatal("the tombstone was cleared")
	}
	if _, ok := s.Name("plaud/f_1"); ok {
		t.Fatal("a name was stored for a deleted item")
	}
}

// ClearName drops the name (an empty entry is not a name) and reports
// whether there was one.
func TestStoreClearName(t *testing.T) {
	s := NewStore(filepath.Join(t.TempDir(), "inbox.json"))
	if err := s.Rename("upload/u1", "Launch plan", "ana"); err != nil {
		t.Fatal(err)
	}
	had, err := s.ClearName("upload/u1")
	if err != nil || !had {
		t.Fatalf("ClearName = %v, %v", had, err)
	}
	if _, ok := s.Name("upload/u1"); ok {
		t.Fatal("the name survived ClearName")
	}
	had, err = s.ClearName("upload/u1")
	if err != nil || had {
		t.Fatalf("second ClearName = %v, %v", had, err)
	}
}

// Any item kind can be renamed, including one whose file name was a bare
// timestamp. The rename changes only the display name; it never routes,
// dismisses or deletes anything, and the source's own title stays.
func TestServiceRenameAnyItem(t *testing.T) {
	e := newUploadEnv(t, config.InboxConfig{})
	ctx := context.Background()
	now := time.Date(2026, 12, 15, 9, 41, 13, 0, time.UTC)
	e.src.Now = func() time.Time { return now }
	it, err := e.svc.AddUpload(ctx, UploadInput{Filename: "2026-12-15 09:41:13.md", Data: readUploadFixture(t, "notes.md"), AddedBy: "ana@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	originalTitle := it.Title
	res, err := e.svc.Rename(ctx, it.Source, it.ID, "  Board review  ", "bob@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if res.DisplayName != "Board review" || res.Title != originalTitle || res.RenamedBy != "bob@example.com" {
		t.Fatalf("Renamed = %+v", res)
	}
	items, err := e.svc.Items(ctx)
	if err != nil || len(items) != 1 {
		t.Fatalf("Items = %+v, %v", items, err)
	}
	if items[0].DisplayName != "Board review" || items[0].Title != originalTitle || items[0].RenamedBy != "bob@example.com" {
		t.Fatalf("listed item = %+v", items[0])
	}
	if items[0].Processed || items[0].Dismissed || len(items[0].Routes) != 0 {
		t.Fatalf("a rename changed the item's state: %+v", items[0])
	}
}

func TestServiceRenameValidationAndUnknownItem(t *testing.T) {
	e := newUploadEnv(t, config.InboxConfig{})
	ctx := context.Background()
	it, err := e.svc.AddUpload(ctx, UploadInput{Filename: "notes.md", Data: readUploadFixture(t, "notes.md"), AddedBy: "ana@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Rename(ctx, it.Source, it.ID, "   ", "ana"); !errors.Is(err, ErrItemNameRequired) {
		t.Fatalf("blank name = %v, want ErrItemNameRequired", err)
	}
	if _, err := e.svc.Rename(ctx, it.Source, it.ID, strings.Repeat("x", MaxItemNameRunes+1), "ana"); !errors.Is(err, ErrItemNameTooLong) {
		t.Fatalf("long name = %v, want ErrItemNameTooLong", err)
	}
	if _, err := e.svc.Rename(ctx, "plaud", "f_nope", "x", "ana"); !errors.Is(err, ErrItemNotFound) {
		t.Fatalf("unknown item = %v, want ErrItemNotFound", err)
	}
	if _, ok := e.svc.Store.Name(it.Key()); ok {
		t.Fatal("a refused rename stored a name")
	}
}

// A deleted item is not listed, so it cannot be renamed (no resurrection).
func TestServiceRenameDeletedItem(t *testing.T) {
	e := newUploadEnv(t, config.InboxConfig{})
	ctx := context.Background()
	it, err := e.svc.AddUpload(ctx, UploadInput{Filename: "notes.md", Data: readUploadFixture(t, "notes.md"), AddedBy: "ana@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.DeleteItem(ctx, it.Source, it.ID, DeleteOptions{Actor: "ana"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Rename(ctx, it.Source, it.ID, "ghost", "ana"); !errors.Is(err, ErrItemNotFound) {
		t.Fatalf("rename after delete = %v, want ErrItemNotFound", err)
	}
	if !e.svc.Store.Deleted(it.Key()) {
		t.Fatal("the rename cleared the delete tombstone")
	}
}

// ResetName puts the item back under the source's own title.
func TestServiceResetName(t *testing.T) {
	e := newUploadEnv(t, config.InboxConfig{})
	ctx := context.Background()
	it, err := e.svc.AddUpload(ctx, UploadInput{Filename: "notes.md", Data: readUploadFixture(t, "notes.md"), AddedBy: "ana@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Rename(ctx, it.Source, it.ID, "Board review", "ana"); err != nil {
		t.Fatal(err)
	}
	reset, err := e.svc.ResetName(ctx, it.Source, it.ID)
	if err != nil || !reset {
		t.Fatalf("ResetName = %v, %v", reset, err)
	}
	items, err := e.svc.Items(ctx)
	if err != nil || len(items) != 1 || items[0].DisplayName != "" || items[0].Title != "Launch plan" {
		t.Fatalf("after reset = %+v, %v", items, err)
	}
	if _, err := e.svc.ResetName(ctx, "plaud", "f_nope"); !errors.Is(err, ErrItemNotFound) {
		t.Fatalf("reset of unknown item = %v, want ErrItemNotFound", err)
	}
}
