package inbox

import (
	"errors"
	"path/filepath"
	"testing"
)

// Folder state (folders.go): a per-identity sidecar store of folder
// definitions and (Source, ID) memberships. Deleting a folder returns its
// items to the Inbox and deletes nothing; one identity's folders are
// invisible to another.

func newFolderTestStore(t *testing.T) *FolderStore {
	t.Helper()
	return NewFolderStore(filepath.Join(t.TempDir(), "folders.json"))
}

func TestFolderCRUD(t *testing.T) {
	fs := newFolderTestStore(t)
	f, err := fs.CreateFolder("ana", "Specs")
	if err != nil {
		t.Fatal(err)
	}
	if f.ID == "" || f.Name != "Specs" {
		t.Fatalf("created %+v", f)
	}
	// A rename keeps the id, so memberships stay stable.
	if err := fs.RenameFolder("ana", f.ID, "RFC specs"); err != nil {
		t.Fatal(err)
	}
	got, ok := fs.Folder("ana", f.ID)
	if !ok || got.Name != "RFC specs" || got.ID != f.ID {
		t.Fatalf("after rename %+v ok=%v", got, ok)
	}
	// An empty name is refused, and so is an unknown folder.
	if _, err := fs.CreateFolder("ana", "  "); !errors.Is(err, ErrFolderNameRequired) {
		t.Fatalf("empty name err = %v, want ErrFolderNameRequired", err)
	}
	if err := fs.RenameFolder("ana", "fld-nope", "x"); !errors.Is(err, ErrFolderNotFound) {
		t.Fatalf("unknown rename err = %v, want ErrFolderNotFound", err)
	}
	if _, err := fs.DeleteFolder("ana", "fld-nope"); !errors.Is(err, ErrFolderNotFound) {
		t.Fatalf("unknown delete err = %v, want ErrFolderNotFound", err)
	}
	// Deleting the folder leaves the identity with none.
	if _, err := fs.DeleteFolder("ana", f.ID); err != nil {
		t.Fatal(err)
	}
	if folders := fs.Folders("ana"); len(folders) != 0 {
		t.Fatalf("folders after delete = %v", folders)
	}
}

// A duplicate name is refused with a clear error, on create and on rename
// (renaming a folder to its own name is not a clash); two folders with one
// name would be indistinguishable in the rail.
func TestFolderDuplicateNamesRefused(t *testing.T) {
	fs := newFolderTestStore(t)
	specs, err := fs.CreateFolder("ana", "Specs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.CreateFolder("ana", "Specs"); !errors.Is(err, ErrFolderDuplicateName) {
		t.Fatalf("duplicate create err = %v, want ErrFolderDuplicateName", err)
	}
	later, err := fs.CreateFolder("ana", "Later")
	if err != nil {
		t.Fatal(err)
	}
	if err := fs.RenameFolder("ana", later.ID, "Specs"); !errors.Is(err, ErrFolderDuplicateName) {
		t.Fatalf("duplicate rename err = %v, want ErrFolderDuplicateName", err)
	}
	if err := fs.RenameFolder("ana", specs.ID, "Specs"); err != nil {
		t.Fatalf("rename to own name err = %v, want nil", err)
	}
	// Another identity may use the same name: folders are per identity.
	if _, err := fs.CreateFolder("bole", "Specs"); err != nil {
		t.Fatalf("cross-identity duplicate err = %v, want nil", err)
	}
}

// Folders never returns nil: an identity that has never created a folder
// gets an empty list, so the listing payload always carries the folders
// field and the client always renders the rail with its New folder control.
func TestFoldersNeverNilForFreshIdentity(t *testing.T) {
	fs := newFolderTestStore(t)
	if got := fs.Folders("never-seen"); got == nil || len(got) != 0 {
		t.Fatalf("folders for a fresh identity = %v, want an empty non-nil list", got)
	}
}

func TestFolderMovePreservesItemAndAtMostOneFolder(t *testing.T) {
	fs := newFolderTestStore(t)
	specs, err := fs.CreateFolder("ana", "Specs")
	if err != nil {
		t.Fatal(err)
	}
	later, err := fs.CreateFolder("ana", "Later")
	if err != nil {
		t.Fatal(err)
	}
	key := Key("plaud", "rec-1")
	// File the item, then move it elsewhere: it is in at most one folder.
	if err := fs.MoveItem("ana", key, specs.ID); err != nil {
		t.Fatal(err)
	}
	if got := fs.FolderOf("ana", key); got != specs.ID {
		t.Fatalf("folder of %s = %q, want %q", key, got, specs.ID)
	}
	if err := fs.MoveItem("ana", key, later.ID); err != nil {
		t.Fatal(err)
	}
	if got := fs.FolderOf("ana", key); got != later.ID {
		t.Fatalf("item sits in two folders: %q", got)
	}
	// Moving to the empty folder id returns it to the Inbox.
	if err := fs.MoveItem("ana", key, ""); err != nil {
		t.Fatal(err)
	}
	if got := fs.FolderOf("ana", key); got != "" {
		t.Fatalf("folder of returned item = %q, want the Inbox", got)
	}
	// Moving to an unknown folder is refused.
	if err := fs.MoveItem("ana", key, "fld-nope"); !errors.Is(err, ErrFolderNotFound) {
		t.Fatalf("move to unknown err = %v, want ErrFolderNotFound", err)
	}
}

// Deleting a folder must move its items back to the Inbox and delete
// nothing: no membership survives, no other folder loses an item.
func TestFolderDeleteReturnsItemsToInboxAndDeletesNothing(t *testing.T) {
	fs := newFolderTestStore(t)
	specs, err := fs.CreateFolder("ana", "Specs")
	if err != nil {
		t.Fatal(err)
	}
	keep, err := fs.CreateFolder("ana", "Keep")
	if err != nil {
		t.Fatal(err)
	}
	inSpecs := []string{Key("plaud", "rec-1"), Key("zoom", "rec-2"), Key("upload", "note.md")}
	for _, k := range inSpecs {
		if err := fs.MoveItem("ana", k, specs.ID); err != nil {
			t.Fatal(err)
		}
	}
	stays := Key("plaud", "rec-3")
	if err := fs.MoveItem("ana", stays, keep.ID); err != nil {
		t.Fatal(err)
	}
	returned, err := fs.DeleteFolder("ana", specs.ID)
	if err != nil {
		t.Fatal(err)
	}
	if returned != len(inSpecs) {
		t.Fatalf("returned %d items, want %d", returned, len(inSpecs))
	}
	// Every item still exists as a membership-free Inbox item.
	for _, k := range inSpecs {
		if got := fs.FolderOf("ana", k); got != "" {
			t.Fatalf("%s still filed in %q after its folder was deleted", k, got)
		}
	}
	// The other folder and its item are untouched.
	if got := fs.FolderOf("ana", stays); got != keep.ID {
		t.Fatalf("unrelated membership changed: %q", got)
	}
	if folders := fs.Folders("ana"); len(folders) != 1 || folders[0].ID != keep.ID {
		t.Fatalf("folders after delete = %v", folders)
	}
}

// Folder state is scoped per identity: one login's folders and filings are
// invisible to another on the same hive.
func TestFolderStateIsPerIdentity(t *testing.T) {
	fs := newFolderTestStore(t)
	ana, err := fs.CreateFolder("ana", "Ana's specs")
	if err != nil {
		t.Fatal(err)
	}
	key := Key("plaud", "rec-1")
	if err := fs.MoveItem("ana", key, ana.ID); err != nil {
		t.Fatal(err)
	}
	// Bole sees no folder of Ana's, and the item is unfiled for Bole.
	if folders := fs.Folders("bole"); len(folders) != 0 {
		t.Fatalf("bole sees ana's folders: %v", folders)
	}
	if _, ok := fs.Folder("bole", ana.ID); ok {
		t.Fatal("bole resolves ana's folder")
	}
	if got := fs.FolderOf("bole", key); got != "" {
		t.Fatalf("bole sees ana's filing: %q", got)
	}
	// Bole cannot move into a folder that is not theirs.
	if err := fs.MoveItem("bole", key, ana.ID); !errors.Is(err, ErrFolderNotFound) {
		t.Fatalf("bole moving into ana's folder err = %v, want ErrFolderNotFound", err)
	}
	// ApplyTo layers only the requesting identity's memberships.
	items := []Item{{Source: "plaud", ID: "rec-1"}, {Source: "plaud", ID: "rec-2"}}
	fs.ApplyTo(items, "bole")
	for i, it := range items {
		if it.FolderID != "" {
			t.Fatalf("items[%d].FolderID = %q for bole, want the Inbox", i, it.FolderID)
		}
	}
	fs.ApplyTo(items, "ana")
	if items[0].FolderID != ana.ID || items[1].FolderID != "" {
		t.Fatalf("ana's memberships = %q, %q", items[0].FolderID, items[1].FolderID)
	}
}

// Folder state survives a reopen of the store (the sidecar file).
func TestFolderStatePersistsAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "folders.json")
	fs := NewFolderStore(path)
	f, err := fs.CreateFolder("ana", "Specs")
	if err != nil {
		t.Fatal(err)
	}
	if err := fs.MoveItem("ana", Key("plaud", "rec-1"), f.ID); err != nil {
		t.Fatal(err)
	}
	reopened := NewFolderStore(path)
	if got := reopened.FolderOf("ana", Key("plaud", "rec-1")); got != f.ID {
		t.Fatalf("membership after reopen = %q, want %q", got, f.ID)
	}
	if folders := reopened.Folders("ana"); len(folders) != 1 || folders[0].Name != "Specs" {
		t.Fatalf("folders after reopen = %v", folders)
	}
}
