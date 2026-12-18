package inbox

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

var folderTestOwner = Viewer{Identity: "ana", Role: "owner", Access: map[string]string{"ana": "owner"}}

// Folder state (folders.go): a hive-scoped sidecar store of folder
// definitions and (Source, ID) memberships, with per-identity mailbox state
// (mailbox.go). Deleting a folder returns its items to the Inbox and deletes
// nothing. Visibility follows the privacy rules in privacy.go.

func newFolderTestStore(t *testing.T) *FolderStore {
	t.Helper()
	return NewFolderStore(filepath.Join(t.TempDir(), "folders.json"))
}

func TestFolderCRUD(t *testing.T) {
	fs := newFolderTestStore(t)
	f, err := fs.CreateFolder(folderTestOwner, "Specs")
	if err != nil {
		t.Fatal(err)
	}
	if f.ID == "" || f.Name != "Specs" {
		t.Fatalf("created %+v", f)
	}
	// A rename keeps the id, so memberships stay stable.
	if err := fs.RenameFolder(folderTestOwner, f.ID, "RFC specs"); err != nil {
		t.Fatal(err)
	}
	got, ok := fs.Folder("ana", f.ID)
	if !ok || got.Name != "RFC specs" || got.ID != f.ID {
		t.Fatalf("after rename %+v ok=%v", got, ok)
	}
	// An empty name is refused, and so is an unknown folder.
	if _, err := fs.CreateFolder(folderTestOwner, "  "); !errors.Is(err, ErrFolderNameRequired) {
		t.Fatalf("empty name err = %v, want ErrFolderNameRequired", err)
	}
	if err := fs.RenameFolder(folderTestOwner, "fld-nope", "x"); !errors.Is(err, ErrFolderNotFound) {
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
	specs, err := fs.CreateFolder(folderTestOwner, "Specs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.CreateFolder(folderTestOwner, "Specs"); !errors.Is(err, ErrFolderDuplicateName) {
		t.Fatalf("duplicate create err = %v, want ErrFolderDuplicateName", err)
	}
	later, err := fs.CreateFolder(folderTestOwner, "Later")
	if err != nil {
		t.Fatal(err)
	}
	if err := fs.RenameFolder(folderTestOwner, later.ID, "Specs"); !errors.Is(err, ErrFolderDuplicateName) {
		t.Fatalf("duplicate rename err = %v, want ErrFolderDuplicateName", err)
	}
	if err := fs.RenameFolder(folderTestOwner, specs.ID, "Specs"); err != nil {
		t.Fatalf("rename to own name err = %v, want nil", err)
	}
	// Folders are hive-scoped, so another identity may not reuse the name.
	if _, err := fs.CreateFolder(Viewer{Identity: "bole", Role: "read-write"}, "Specs"); !errors.Is(err, ErrFolderDuplicateName) {
		t.Fatalf("cross-identity duplicate err = %v, want ErrFolderDuplicateName", err)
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
	specs, err := fs.CreateFolder(folderTestOwner, "Specs")
	if err != nil {
		t.Fatal(err)
	}
	later, err := fs.CreateFolder(folderTestOwner, "Later")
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
	specs, err := fs.CreateFolder(folderTestOwner, "Specs")
	if err != nil {
		t.Fatal(err)
	}
	keep, err := fs.CreateFolder(folderTestOwner, "Keep")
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

// Folders and their filings are hive-scoped: the owner and every read-write
// identity see the same rail, subject to the privacy rules (privacy.go).
func TestFolderStateIsHiveScoped(t *testing.T) {
	fs := newFolderTestStore(t)
	ana, err := fs.CreateFolder(folderTestOwner, "Ana's specs")
	if err != nil {
		t.Fatal(err)
	}
	key := Key("plaud", "rec-1")
	if err := fs.MoveItem("ana", key, ana.ID); err != nil {
		t.Fatal(err)
	}
	// Bole sees the same folder and filing.
	if folders := fs.Folders("bole"); len(folders) != 1 || folders[0].ID != ana.ID {
		t.Fatalf("bole sees folders %v, want ana's", folders)
	}
	if _, ok := fs.Folder("bole", ana.ID); !ok {
		t.Fatal("bole does not resolve the shared folder")
	}
	if got := fs.FolderOf("bole", key); got != ana.ID {
		t.Fatalf("bole's view of the filing = %q, want %q", got, ana.ID)
	}
	// ApplyTo layers the shared membership for every identity.
	items := []Item{{Source: "plaud", ID: "rec-1"}, {Source: "plaud", ID: "rec-2"}}
	fs.ApplyTo(items, "bole")
	if items[0].FolderID != ana.ID || items[1].FolderID != "" {
		t.Fatalf("shared memberships = %q, %q", items[0].FolderID, items[1].FolderID)
	}
}

// Default folder visibility follows the kind, encoded once in
// FolderKindDefaultRoles: root and custom are owner+read-write, Archive and
// Trash are owner-only.
func TestFolderKindDefaults(t *testing.T) {
	rw := Viewer{Identity: "bole", Role: "read-write"}
	owner := Viewer{Identity: "ana", Role: "owner"}
	for _, kind := range []string{FolderKindRoot, FolderKindCustom} {
		if !rw.CanSeeFolder(kind, Privacy{}) {
			t.Errorf("read-write cannot see a non-private %s folder", kind)
		}
	}
	for _, kind := range []string{FolderKindArchive, FolderKindTrash} {
		if rw.CanSeeFolder(kind, Privacy{}) {
			t.Errorf("read-write sees a non-private %s folder, want owner-only", kind)
		}
		if !owner.CanSeeFolder(kind, Privacy{}) {
			t.Errorf("owner cannot see a non-private %s folder", kind)
		}
	}
}

// A private folder's list replaces the kind default and is intersected with
// live hive access.
func TestPrivateFolderAccess(t *testing.T) {
	fs := newFolderTestStore(t)
	if fs.Privacy == nil {
		t.Fatal("folder store has no privacy sidecar")
	}
	if err := fs.Privacy.SetFolderPrivacy(FolderIDArchive, Privacy{Private: true, Access: []string{"bole"}}); err != nil {
		t.Fatal(err)
	}
	live := map[string]string{"bole": "read-write", "cyd": "read-write"}
	listed := Viewer{Identity: "bole", Role: "read-write", Access: live}
	unlisted := Viewer{Identity: "cyd", Role: "read-write", Access: live}
	owner := Viewer{Identity: "ana", Role: "owner", Access: live}
	if !listed.CanSeeFolder(FolderKindArchive, Privacy{Private: true, Access: []string{"bole"}}) {
		t.Fatal("listed read-write cannot see the private Archive")
	}
	if unlisted.CanSeeFolder(FolderKindArchive, Privacy{Private: true, Access: []string{"bole"}}) {
		t.Fatal("unlisted read-write sees the private Archive")
	}
	if owner.CanSeeFolder(FolderKindArchive, Privacy{Private: true, Access: []string{"bole"}}) {
		t.Fatal("owner not on the list sees the private Archive; the list is authoritative")
	}
	// A listed identity that lost hive access is intersected away.
	revoked := map[string]string{"bole": "read"}
	if (Viewer{Identity: "bole", Role: "read-write", Access: revoked}).CanSeeFolder(FolderKindArchive, Privacy{Private: true, Access: []string{"bole"}}) {
		t.Fatal("a listed identity that lost hive access still sees the private folder")
	}
}

// Folder state survives a reopen of the store (the sidecar file).
func TestFolderStatePersistsAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "folders.json")
	fs := NewFolderStore(path)
	f, err := fs.CreateFolder(folderTestOwner, "Specs")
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

func TestFolderStoreMigratesLegacyFolders(t *testing.T) {
	fs := newFolderTestStore(t)
	legacy := `{"ana":{"folders":[{"id":"fld-1","name":"Ana's specs"}],"items":{"plaud/one":"fld-1"},"states":{"plaud/one":{"flagged":true}}},"bole":{"folders":[{"id":"fld-2","name":"Bole's specs"}],"items":{"plaud/two":"fld-2"}}}`
	if err := os.WriteFile(fs.Path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := fs.VisibleFolders(folderTestOwner); len(got) != 2 || got[0].ID != "fld-1" || got[1].ID != "fld-2" {
		t.Fatalf("migrated folders after upgrade: %+v", got)
	}
	if got := fs.FolderOf("ana", "plaud/one"); got != "fld-1" {
		t.Fatalf("Ana's migrated membership: %q", got)
	}
	if got := fs.FolderOf("bole", "plaud/two"); got != "fld-2" {
		t.Fatalf("Bole's migrated membership: %q", got)
	}
	// Migrated folders are shared: no legacy filing hides an item. The owner
	// still sees the item a read-writer filed into their own legacy folder,
	// and on a hive with no allowlist (an empty live access map) every
	// migrated folder and its items stay visible, creator included.
	noAllowlist := Viewer{Identity: "ana", Role: "owner"}
	for _, v := range []Viewer{folderTestOwner, noAllowlist} {
		if got := fs.VisibleFolders(v); len(got) != 2 {
			t.Fatalf("%+v sees folders %+v, want both migrated folders", v, got)
		}
		for _, id := range []string{"one", "two"} {
			items := []Item{{Source: "plaud", ID: id}}
			fs.ApplyTo(items, v.Identity)
			if items[0].FolderID == "" || !fs.ItemVisible(v, items[0]) {
				t.Fatalf("%+v cannot see legacy-filed plaud/%s (folder %q)", v, id, items[0].FolderID)
			}
		}
	}
	if err := fs.Privacy.SetFolderPrivacy("fld-1", Privacy{}); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.DeleteFolder("ana", "fld-2"); err != nil {
		t.Fatal(err)
	}
	reloaded := NewFolderStore(fs.Path)
	if got := reloaded.Folders(""); len(got) != 1 || got[0].ID != "fld-1" || got[0].Private {
		t.Fatalf("migration repeated or privacy override lost: %+v", got)
	}
	items := []Item{{Source: "plaud", ID: "one"}}
	reloaded.ApplyTo(items, "ana")
	reloaded.ApplyMailState(items, "ana")
	if items[0].FolderID != "fld-1" || !items[0].Flagged {
		t.Fatalf("legacy filing or personal mailbox state lost: %+v", items[0])
	}
}
