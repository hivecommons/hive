package inbox

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Privacy state (privacy.go): the per-item and per-folder access sidecar, and
// the Viewer rules that turn a stored Privacy into a yes/no. The store keeps
// no item content; a missing entry means "visible by default".

func newPrivacyTestStore(t *testing.T) *PrivacyStore {
	t.Helper()
	return NewPrivacyStore(filepath.Join(t.TempDir(), "folders.json.privacy.json"))
}

// A stored privacy reads back normalized: access identities are deduplicated
// by their comparison key (case and the legacy github: prefix fold), blank
// entries drop, and surrounding whitespace trims. Clearing privacy (not
// private, no access) removes the entry entirely so the sidecar stays small.
func TestPrivacyStoreRoundTrip(t *testing.T) {
	s := newPrivacyTestStore(t)
	if err := s.SetItemPrivacy("plaud/rec-1", Privacy{Private: true, Access: []string{" Ana ", "ana", "GitHub:ana", "  "}}); err != nil {
		t.Fatal(err)
	}
	got := s.ItemPrivacy("plaud/rec-1")
	if !got.Private || len(got.Access) != 1 || got.Access[0] != "Ana" {
		t.Fatalf("item privacy = %+v, want private with the single trimmed identity", got)
	}
	if err := s.SetFolderPrivacy("fld-1", Privacy{Private: true, Access: []string{"bole"}}); err != nil {
		t.Fatal(err)
	}
	if got := s.FolderPrivacy("fld-1"); !got.Private || len(got.Access) != 1 || got.Access[0] != "bole" {
		t.Fatalf("folder privacy = %+v, want private with bole", got)
	}
	// An unset key reads as the zero value, never an error.
	if got := s.ItemPrivacy("plaud/never-seen"); got.Private || got.Access != nil {
		t.Fatalf("unset item privacy = %+v, want zero", got)
	}
	// Clearing deletes the entry.
	if err := s.SetItemPrivacy("plaud/rec-1", Privacy{}); err != nil {
		t.Fatal(err)
	}
	if got := s.ItemPrivacy("plaud/rec-1"); got.Private || got.Access != nil {
		t.Fatalf("cleared item privacy = %+v, want zero", got)
	}
	if err := s.SetFolderPrivacy("fld-1", Privacy{}); err != nil {
		t.Fatal(err)
	}
	if got := s.FolderPrivacy("fld-1"); got.Private || got.Access != nil {
		t.Fatalf("cleared folder privacy = %+v, want zero", got)
	}
}

// The sidecar persists: a second store over the same path reads what the
// first wrote. An in-memory store round-trips without touching disk.
func TestPrivacyStorePersists(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "folders.json.privacy.json")
	first := NewPrivacyStore(path)
	if err := first.SetItemPrivacy("plaud/rec-1", Privacy{Private: true, Access: []string{"bole"}}); err != nil {
		t.Fatal(err)
	}
	if err := first.SetFolderPrivacy(FolderIDArchive, Privacy{Private: true, Access: []string{"bole"}}); err != nil {
		t.Fatal(err)
	}
	second := NewPrivacyStore(path)
	if got := second.ItemPrivacy("plaud/rec-1"); !got.Private || len(got.Access) != 1 {
		t.Fatalf("reloaded item privacy = %+v, want the stored entry", got)
	}
	if got := second.FolderPrivacy(FolderIDArchive); !got.Private {
		t.Fatalf("reloaded folder privacy = %+v, want the stored entry", got)
	}
	// An in-memory store keeps its entries and saves without a path.
	mem := NewPrivacyStore("")
	if err := mem.SetItemPrivacy("plaud/rec-2", Privacy{Private: true}); err != nil {
		t.Fatal(err)
	}

	if got := mem.ItemPrivacy("plaud/rec-2"); !got.Private {
		t.Fatalf("in-memory item privacy = %+v, want private", got)
	}
}

func TestPrivacyStoreCorruptSidecarFailsClosed(t *testing.T) {
	fs := newFolderTestStore(t)
	folder, err := fs.CreateFolder(folderTestOwner, "Specs")
	if err != nil {
		t.Fatal(err)
	}
	path := fs.Privacy.Path
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	fs = NewFolderStore(fs.Path)
	if fs.ItemVisible(folderTestOwner, Item{Source: "plaud", ID: "one"}) || len(fs.VisibleFolders(folderTestOwner)) != 0 || len(fs.VisibleSystemFolders(folderTestOwner)) != 0 {
		t.Fatal("corrupt sidecar exposed items or folders")
	}
	if err := fs.Privacy.SetItemPrivacy("plaud/one", Privacy{}); err == nil {
		t.Fatal("item write accepted with corrupt sidecar")
	}
	if err := fs.Privacy.SetFolderPrivacy(folder.ID, Privacy{}); err == nil {
		t.Fatal("folder write accepted with corrupt sidecar")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "{not json" {
		t.Fatalf("sidecar overwritten: %q, %v", got, err)
	}
	if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !fs.ItemVisible(folderTestOwner, Item{Source: "plaud", ID: "one"}) {
		t.Fatal("privacy store did not recover after repair")
	}
}

// A nil PrivacyStore is the older boot path: reads answer "no privacy" and
// writes refuse with an error rather than silently dropping the setting.
func TestPrivacyStoreNilReceiver(t *testing.T) {
	var s *PrivacyStore
	if got := s.ItemPrivacy("plaud/rec-1"); got.Private || got.Access != nil {
		t.Fatalf("nil-store item privacy = %+v, want zero", got)
	}
	if got := s.FolderPrivacy(FolderIDRoot); got.Private || got.Access != nil {
		t.Fatalf("nil-store folder privacy = %+v, want zero", got)
	}
	if err := s.SetItemPrivacy("plaud/rec-1", Privacy{Private: true}); err == nil {
		t.Fatal("nil-store SetItemPrivacy err = nil, want an error")
	}
	if err := s.SetFolderPrivacy(FolderIDRoot, Privacy{Private: true}); err == nil {
		t.Fatal("nil-store SetFolderPrivacy err = nil, want an error")
	}
}

// An item is visible to owner and read-write identities by default; when
// private, only to the identities on its effective access list — the owner
// included only when listed.
func TestViewerCanSeeItem(t *testing.T) {
	rw := Viewer{Identity: "bole", Role: "read-write", Access: map[string]string{"bole": "read-write"}}
	ro := Viewer{Identity: "bole", Role: "read"}
	owner := Viewer{Identity: "ana", Role: "owner"}
	if !rw.CanSeeItem(Privacy{}) || !owner.CanSeeItem(Privacy{}) {
		t.Fatal("a non-private item is hidden from an admitted viewer")
	}
	if ro.CanSeeItem(Privacy{}) {
		t.Fatal("a read-only viewer sees an Inbox item; read-write is the floor")
	}
	p := Privacy{Private: true, Access: []string{"bole"}}
	if !rw.CanSeeItem(p) {
		t.Fatal("a listed read-write viewer cannot see the private item")
	}
	if owner.CanSeeItem(p) {
		t.Fatal("an owner missing from the list sees the private item; the list is authoritative")
	}
	// A fully closed item: private with no one listed.
	if rw.CanSeeItem(Privacy{Private: true}) {
		t.Fatal("a private item with an empty list is visible")
	}
}

// ListedPrivate intersects the stored list with live hive access: a listed
// identity that lost hive access (or holds only read there) is denied, and a
// hive with no resolvable owner or read-write entry denies every private
// list (fail closed). Identity matching folds case and the legacy github:
// prefix.
func TestViewerListedPrivate(t *testing.T) {
	list := []string{"bole"}
	if (Viewer{Identity: "", Role: "owner"}).ListedPrivate(list) {
		t.Fatal("an empty identity passes a private list")
	}
	if (Viewer{Identity: "bole", Role: "read"}).ListedPrivate(list) {
		t.Fatal("a read-only viewer passes a private list")
	}
	if (Viewer{Identity: "cyd", Role: "owner"}).ListedPrivate(list) {
		t.Fatal("an unlisted identity passes a private list")
	}
	// Case and the github: wire form fold to the same identity.
	if !(Viewer{Identity: "GitHub:Bole", Role: "read-write", Access: map[string]string{"bole": "read-write"}}).ListedPrivate(list) {
		t.Fatal("the github: wire form of a listed login is denied")
	}
	// No resolvable hive access to intersect against: deny, do not trust the
	// stored list or the caller's own role.
	if (Viewer{Identity: "bole", Role: "read-write"}).ListedPrivate(list) {
		t.Fatal("a listed viewer passes a private list when no live hive access can be resolved")
	}
	// The live allowlist downgrades or revokes a listed identity.
	if (Viewer{Identity: "bole", Role: "read-write", Access: map[string]string{"bole": "read"}}).ListedPrivate(list) {
		t.Fatal("a listed identity downgraded to read still passes")
	}
	if (Viewer{Identity: "bole", Role: "read-write", Access: map[string]string{"cyd": "owner"}}).ListedPrivate(list) {
		t.Fatal("a listed identity missing from the live allowlist still passes")
	}
	if !(Viewer{Identity: "bole", Role: "read-write", Access: map[string]string{"bole": "owner"}}).ListedPrivate(list) {
		t.Fatal("a listed owner on the live allowlist is denied")
	}
}

// An unknown folder kind has no default visibility, so it denies everyone
// until a kind (and its default) is added to FolderKindDefaultRoles.
func TestUnknownFolderKindDenies(t *testing.T) {
	if FolderKindDefaultAllows("vault", "owner") {
		t.Fatal("an unknown kind is visible to the owner")
	}
	if (Viewer{Identity: "ana", Role: "owner"}).CanSeeFolder("vault", Privacy{}) {
		t.Fatal("an unknown kind is visible via CanSeeFolder")
	}
}

// VisibleFolders lists the user-created folders the viewer may see: a
// private folder appears only on its access list, so an unlisted viewer never
// receives its name, and a read-only viewer sees no custom folders at all.
func TestVisibleFoldersFiltersPrivate(t *testing.T) {
	fs := newFolderTestStore(t)
	open, err := fs.CreateFolder(folderTestOwner, "Open")
	if err != nil {
		t.Fatal(err)
	}
	secret, err := fs.CreateFolder(folderTestOwner, "Secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := fs.Privacy.SetFolderPrivacy(secret.ID, Privacy{Private: true, Access: []string{"bole"}}); err != nil {
		t.Fatal(err)
	}
	live := map[string]string{"bole": "read-write", "cyd": "read-write"}
	listed := Viewer{Identity: "bole", Role: "read-write", Access: live}
	unlisted := Viewer{Identity: "cyd", Role: "read-write", Access: live}
	got := fs.VisibleFolders(listed)
	if len(got) != 2 {
		t.Fatalf("listed viewer sees %d folders, want both", len(got))
	}
	got = fs.VisibleFolders(unlisted)
	if len(got) != 1 || got[0].ID != open.ID {
		t.Fatalf("unlisted viewer sees %v, want only the open folder", got)
	}
	if got := fs.VisibleFolders(Viewer{Identity: "cyd", Role: "read"}); len(got) != 0 {
		t.Fatalf("read-only viewer sees %v, want none", got)
	}
	// The listing carries the privacy so the client can badge it.
	if f, ok := fs.Folder("ana", secret.ID); !ok || !f.Private || len(f.Access) != 1 {
		t.Fatalf("Folder(%q) = %+v ok=%v, want the private folder with its list", secret.ID, f, ok)
	}
}

// VisibleSystemFolders returns the Inbox root, Archive and Trash in that
// order under their kind defaults (root: owner and read-write; Archive and
// Trash: owner only), and a private system folder follows its list alone.
func TestVisibleSystemFolders(t *testing.T) {
	fs := newFolderTestStore(t)
	owner := Viewer{Identity: "ana", Role: "owner"}
	rw := Viewer{Identity: "bole", Role: "read-write"}
	got := fs.VisibleSystemFolders(owner)
	if len(got) != 3 || got[0].Kind != FolderKindRoot || got[1].Kind != FolderKindArchive || got[2].Kind != FolderKindTrash {
		t.Fatalf("owner sees %v, want root, archive and trash in order", got)
	}
	got = fs.VisibleSystemFolders(rw)
	if len(got) != 1 || got[0].Kind != FolderKindRoot {
		t.Fatalf("read-write viewer sees %v, want only the root", got)
	}
	// A private Archive replaces the owner-only default with its list.
	if err := fs.Privacy.SetFolderPrivacy(FolderIDArchive, Privacy{Private: true, Access: []string{"bole"}}); err != nil {
		t.Fatal(err)
	}
	live := map[string]string{"bole": "read-write"}
	got = fs.VisibleSystemFolders(Viewer{Identity: "bole", Role: "read-write", Access: live})
	if len(got) != 2 || got[0].Kind != FolderKindRoot || got[1].Kind != FolderKindArchive {
		t.Fatalf("listed viewer sees %v, want root and the private archive", got)
	}
	got = fs.VisibleSystemFolders(owner)
	if len(got) != 2 || got[1].Kind != FolderKindTrash {
		t.Fatalf("owner missing from the list sees %v, want root and trash only", got)
	}
}

// ItemVisible combines the mailbox's, the containing folder's and the item's
// own visibility, failing closed throughout: an archived or trashed item
// follows its owner-only system folder, a private folder hides its items, a
// private item hides itself, and a membership the store cannot resolve never
// leaks the item into the Inbox.
func TestItemVisible(t *testing.T) {
	fs := newFolderTestStore(t)
	secret, err := fs.CreateFolder(folderTestOwner, "Secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := fs.Privacy.SetFolderPrivacy(secret.ID, Privacy{Private: true, Access: []string{"bole"}}); err != nil {
		t.Fatal(err)
	}
	live := map[string]string{"ana": "owner", "bole": "read-write", "cyd": "read-write"}
	owner := Viewer{Identity: "ana", Role: "owner", Access: live}
	listed := Viewer{Identity: "bole", Role: "read-write", Access: live}
	unlisted := Viewer{Identity: "cyd", Role: "read-write", Access: live}
	plain := Item{Source: "plaud", ID: "rec-1"}
	if !fs.ItemVisible(listed, plain) || !fs.ItemVisible(owner, plain) {
		t.Fatal("a plain Inbox item is hidden from an admitted viewer")
	}
	if fs.ItemVisible(Viewer{Identity: "cyd", Role: "read"}, plain) {
		t.Fatal("a read-only viewer sees an Inbox item; read-write is the floor")
	}
	// Archive and Trash are owner-only by default.
	archived := Item{Source: "plaud", ID: "rec-2", Mailbox: MailboxArchive}
	trashed := Item{Source: "plaud", ID: "rec-3", Mailbox: MailboxTrash}
	if fs.ItemVisible(listed, archived) || fs.ItemVisible(listed, trashed) {
		t.Fatal("a read-write viewer sees archived or trashed items")
	}
	if !fs.ItemVisible(owner, archived) || !fs.ItemVisible(owner, trashed) {
		t.Fatal("the owner cannot see their own archived or trashed items")
	}
	// A private folder hides its items from anyone not on the list.
	filed := Item{Source: "plaud", ID: "rec-4", FolderID: secret.ID}
	if fs.ItemVisible(unlisted, filed) {
		t.Fatal("an unlisted viewer sees an item filed in a private folder")
	}
	if !fs.ItemVisible(listed, filed) {
		t.Fatal("a listed viewer cannot see an item filed in a private folder")
	}
	// An item's own flag never widens its folder, and hides itself when
	// private: a public item in a hidden folder stays hidden, a private item
	// in the open Inbox hides from anyone unlisted.
	hidden := Item{Source: "plaud", ID: "rec-5", FolderID: "fld-gone"}
	if fs.ItemVisible(owner, hidden) {
		t.Fatal("an item filed in an unresolvable folder is visible; it must fail closed")
	}
	if err := fs.Privacy.SetItemPrivacy(plain.Key(), Privacy{Private: true, Access: []string{"bole"}}); err != nil {
		t.Fatal(err)
	}
	if fs.ItemVisible(unlisted, plain) || fs.ItemVisible(owner, plain) {
		t.Fatal("a private Inbox item is visible to an unlisted viewer or an unlisted owner")
	}
	if !fs.ItemVisible(listed, plain) {
		t.Fatal("a listed viewer cannot see the private Inbox item")
	}
	// A private Inbox root hides every unfiled item.
	if err := fs.Privacy.SetFolderPrivacy(FolderIDRoot, Privacy{Private: true, Access: []string{"ana"}}); err != nil {
		t.Fatal(err)
	}
	other := Item{Source: "plaud", ID: "rec-6"}
	if fs.ItemVisible(listed, other) {
		t.Fatal("a viewer missing from a private Inbox root still sees unfiled items")
	}
	if !fs.ItemVisible(owner, other) {
		t.Fatal("a listed owner cannot see unfiled items in their private Inbox root")
	}
}

// VisibleItems keeps exactly the items the viewer may see, in order.
func TestVisibleItemsFilters(t *testing.T) {
	fs := newFolderTestStore(t)
	secret, err := fs.CreateFolder(folderTestOwner, "Secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := fs.Privacy.SetItemPrivacy("plaud/rec-2", Privacy{Private: true, Access: []string{"bole"}}); err != nil {
		t.Fatal(err)
	}
	if err := fs.Privacy.SetFolderPrivacy(secret.ID, Privacy{Private: true, Access: []string{"bole"}}); err != nil {
		t.Fatal(err)
	}
	items := []Item{
		{Source: "plaud", ID: "rec-1"},
		{Source: "plaud", ID: "rec-2"},
		{Source: "plaud", ID: "rec-3", FolderID: secret.ID},
		{Source: "plaud", ID: "rec-4", Mailbox: MailboxTrash},
	}
	live := map[string]string{"ana": "owner", "bole": "read-write", "cyd": "read-write"}
	listed := Viewer{Identity: "bole", Role: "read-write", Access: live}
	got := fs.VisibleItems(listed, items)
	if len(got) != 3 || got[0].ID != "rec-1" || got[1].ID != "rec-2" || got[2].ID != "rec-3" {
		t.Fatalf("listed viewer sees %v, want rec-1, rec-2 and rec-3", got)
	}
	unlisted := Viewer{Identity: "cyd", Role: "read-write", Access: live}
	if got := fs.VisibleItems(unlisted, items); len(got) != 1 || got[0].ID != "rec-1" {
		t.Fatalf("unlisted viewer sees %v, want only rec-1", got)
	}
	owner := Viewer{Identity: "ana", Role: "owner", Access: live}
	got = fs.VisibleItems(owner, items)
	if len(got) != 2 || got[0].ID != "rec-1" || got[1].ID != "rec-4" {
		t.Fatalf("owner sees %v, want rec-1 and the trashed rec-4 (unlisted on both private lists)", got)
	}
}

// A store without the privacy sidecar (an older boot path) still enforces the
// kind defaults: Archive and Trash stay owner-only and the Inbox root stays
// open to every read-write identity.
func TestItemVisibleWithoutPrivacyStore(t *testing.T) {
	fs := &FolderStore{}
	rw := Viewer{Identity: "bole", Role: "read-write"}
	owner := Viewer{Identity: "ana", Role: "owner"}
	if !fs.ItemVisible(rw, Item{Source: "plaud", ID: "rec-1"}) {
		t.Fatal("a read-write viewer cannot see a plain Inbox item without a privacy sidecar")
	}
	if fs.ItemVisible(rw, Item{Source: "plaud", ID: "rec-2", Mailbox: MailboxArchive}) {
		t.Fatal("a read-write viewer sees an archived item without a privacy sidecar")
	}
	if fs.ItemVisible(rw, Item{Source: "plaud", ID: "rec-3", Mailbox: MailboxTrash}) {
		t.Fatal("a read-write viewer sees a trashed item without a privacy sidecar")
	}
	if !fs.ItemVisible(owner, Item{Source: "plaud", ID: "rec-2", Mailbox: MailboxArchive}) {
		t.Fatal("the owner cannot see an archived item without a privacy sidecar")
	}
	// A membership the store cannot resolve still fails closed.
	if fs.ItemVisible(owner, Item{Source: "plaud", ID: "rec-4", FolderID: "fld-gone"}) {
		t.Fatal("an unresolvable folder membership is visible without a privacy sidecar")
	}
}

// ValidMailbox is the handler-facing spelling of the mailbox check: the empty
// Inbox, archive and trash pass, anything else (including case variants) is
// refused before item state is consulted.
func TestValidMailbox(t *testing.T) {
	for _, m := range []string{MailboxInbox, MailboxArchive, MailboxTrash} {
		if !ValidMailbox(m) {
			t.Errorf("ValidMailbox(%q) = false, want true", m)
		}
	}
	for _, m := range []string{"Archive", "TRASH", "bogus", " "} {
		if ValidMailbox(m) {
			t.Errorf("ValidMailbox(%q) = true, want false", m)
		}
	}
	// The write path refuses an unknown mailbox with ErrMailboxUnknown.
	fs := newFolderTestStore(t)
	if err := fs.SetMailbox("ana", []string{"plaud/rec-1"}, "bogus"); !errors.Is(err, ErrMailboxUnknown) {
		t.Errorf("SetMailbox bogus err = %v, want ErrMailboxUnknown", err)
	}
}
