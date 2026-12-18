package inbox

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// User-created Inbox folders, Apple Mail style: every item sits in at most
// one folder, and unfiled items are the Inbox itself. Folder state is a
// sidecar store in the shape of delete.go's per-item state: it is keyed by
// (Source, ID) for memberships and never mutates upstream facts or
// connectors. Folders and filings are shared; mailbox state is per identity.
//
// Deleting a folder returns its items to the Inbox; it never deletes items.

// Folder bounds and storage.
const (
	// MaxFoldersPerUser bounds how many folders one identity may see before creating another.
	MaxFoldersPerUser = 100
	// MaxFolderNameRunes bounds a folder's display name.
	MaxFolderNameRunes = 80
	// folderIDPrefix starts every folder id, keeping ids stable across
	// renames (the id is never derived from the name).
	folderIDPrefix = "fld-"
)

// Folder errors.
var (
	// ErrFolderNotFound is returned for a folder the identity does not have.
	ErrFolderNotFound = errors.New("no such folder")
	// ErrFolderNameRequired refuses an empty folder name.
	ErrFolderNameRequired = errors.New("a folder needs a name")
	// ErrFolderDuplicateName refuses a create or rename that would give two
	// folders the same name: the rail would show two rows the user cannot
	// tell apart, so the second one is rejected with a clear message instead.
	ErrFolderDuplicateName = errors.New("a folder with that name already exists")
	// ErrTooManyFolders refuses a create past MaxFoldersPerUser.
	ErrTooManyFolders = fmt.Errorf("at most %d folders", MaxFoldersPerUser)
)

// Folder is one mailbox folder: a stable id plus a display name. Folders are
// hive-scoped, not per identity: the owner and every read-write identity see
// the same rail, subject to the visibility rules in privacy.go.
type Folder struct {
	ID string `json:"id"`
	// Name is the display name; renames keep the id.
	Name string `json:"name"`
	// CreatedAt orders the folder list (oldest first), and is real: the
	// store's now, never a made-up stamp.
	CreatedAt time.Time `json:"created_at"`
	// Kind is root (the Inbox), archive, trash or custom (privacy.go). A
	// folder loaded from an older sidecar (no kind) is custom.
	Kind string `json:"kind,omitempty"`
	// Private marks a folder whose access list replaces its kind default.
	Private bool `json:"private,omitempty"`
	// Access is the explicit identity list for a private folder.
	Access []string `json:"access,omitempty"`
}

// folderUserState is one identity's folders, item memberships and per-item
// mailbox state (mailbox.go).
type folderUserState struct {
	// Folders are the identity's folders in creation order.
	Folders []Folder `json:"folders,omitempty"`
	// Items maps Key(source, id) to the id of the folder holding it. An
	// unfiled item (the Inbox) has no entry, and an entry whose folder was
	// deleted is removed with the folder.
	Items map[string]string `json:"items,omitempty"`
	// States are the identity's per-item mailbox states (read/unread,
	// flags, Archive/Trash), keyed by Key(source, id).
	States map[string]*MailItemState `json:"states,omitempty"`
}

// FolderStore persists per-identity folder state as one JSON file next to
// the item state store. It holds no item content: only folder definitions
// and which (Source, ID) sits in which folder.
type FolderStore struct {
	Path string
	Now  func() time.Time
	// Privacy holds per-folder and per-item access. Nil means folders have no
	// privacy controls (an older boot path); visibility then follows the
	// kind defaults and items are visible to every admitted reader.
	Privacy *PrivacyStore

	mu     sync.Mutex
	users  map[string]*folderUserState
	loaded bool
}

// sharedFolderOwner is the reserved identities key holding hive-scoped folder
// definitions and memberships. It can never equal a real login (it carries a
// NUL byte), so it never collides with per-identity mailbox state.
const sharedFolderOwner = "\x00hive-shared"

// NewFolderStore returns a store backed by path (created on first save). Its
// privacy sidecar sits beside it as <path>.privacy.json; a path of "" keeps
// privacy in memory.
func NewFolderStore(path string) *FolderStore {
	privacyPath := ""
	if path != "" {
		privacyPath = path + ".privacy.json"
	}
	return &FolderStore{Path: path, Privacy: NewPrivacyStore(privacyPath)}
}

func (s *FolderStore) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *FolderStore) load() {
	if s.loaded {
		return
	}
	s.loaded = true
	s.users = map[string]*folderUserState{}
	if s.Path == "" {
		return
	}
	data, err := os.ReadFile(s.Path)
	if err != nil {
		return
	}
	_ = json.Unmarshal(data, &s.users)
	if s.users == nil {
		s.users = map[string]*folderUserState{}
	}
	if s.state(sharedFolderOwner) == nil {
		s.migrateFolders()
	}
}

func (s *FolderStore) migrateFolders() {
	var users []string
	for user, st := range s.users {
		if user != sharedFolderOwner && st != nil && len(st.Folders) > 0 {
			users = append(users, user)
		}
	}
	sort.Strings(users)
	if len(users) == 0 {
		return
	}
	shared := s.shared()
	shared.Items = map[string]string{}
	for _, user := range users {
		st := s.users[user]
		ids := make(map[string]string, len(st.Folders))
		for _, f := range st.Folders {
			oldID := f.ID
			for suffix := 2; ; suffix++ {
				if _, exists := findFolder(shared, f.ID); !exists {
					break
				}
				f.ID = fmt.Sprintf("%s-%d", oldID, suffix)
			}
			ids[oldID] = f.ID
			// Migrated folders are shared, not private to their creator.
			// Before folders were shared every read-writer saw every item,
			// filed or not, and a private folder hides the items filed in
			// it (ItemVisible): private-to-creator would hide another
			// person's filings from the owner, and on a hive with no
			// allowlist from everyone, creator included (ListedPrivate
			// denies an empty live access map). An owner can make a folder
			// private afterwards.
			f.Private, f.Access = false, nil
			shared.Folders = append(shared.Folders, f)
		}
		for key, id := range st.Items {
			// A shared item can be filed only once. Prefer the first
			// identity in sorted order when legacy filings disagree.
			if migratedID := ids[id]; migratedID != "" && shared.Items[key] == "" {
				shared.Items[key] = migratedID
			}
		}
	}
}

func (s *FolderStore) save() error {
	if s.Path == "" {
		return nil
	}
	data, err := json.MarshalIndent(s.users, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o755); err != nil {
		return err
	}
	tmp := s.Path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.Path)
}

// user returns (creating when needed) one identity's mailbox state.
func (s *FolderStore) user(user string) *folderUserState {
	if s.users[user] == nil {
		s.users[user] = &folderUserState{}
	}
	return s.users[user]
}

// shared returns the hive-scoped state holding folder definitions and item
// memberships. Folders are shared by the hive; only mailbox state (read,
// flagged, archive/trash) stays per identity.
func (s *FolderStore) shared() *folderUserState {
	return s.user(sharedFolderOwner)
}

// attachPrivacy layers a folder's stored privacy onto it.
func (s *FolderStore) attachPrivacy(f Folder) Folder {
	p := s.Privacy.folderPrivacy(folderPrivacyID(f.ID), Privacy{Private: f.Private, Access: f.Access})
	f.Private, f.Access = p.Private, p.Access
	return f
}

// folderPrivacyID maps a folder to the id its privacy is stored under. The
// Inbox root is the empty folder id in item state and "inbox" for privacy.
func folderPrivacyID(id string) string {
	if id == "" {
		return FolderIDRoot
	}
	return id
}

// systemFolder returns the synthetic Folder for a system id.
func systemFolder(id string) (Folder, bool) {
	switch id {
	case FolderIDRoot, "":
		return Folder{ID: id, Name: "Inbox", Kind: FolderKindRoot}, true
	case FolderIDArchive:
		return Folder{ID: FolderIDArchive, Name: "Archive", Kind: FolderKindArchive}, true
	case FolderIDTrash:
		return Folder{ID: FolderIDTrash, Name: "Trash", Kind: FolderKindTrash}, true
	}
	return Folder{}, false
}

// normalizeFolderKind fills an older sidecar's empty kind as custom.
func normalizeFolderKind(kind string) string {
	if kind == "" {
		return FolderKindCustom
	}
	return kind
}

// state returns the identity's state without creating one.
func (s *FolderStore) state(user string) *folderUserState {
	return s.users[user]
}

// find locates a folder in st by id.
func findFolder(st *folderUserState, id string) (*Folder, bool) {
	for i := range st.Folders {
		if st.Folders[i].ID == id {
			return &st.Folders[i], true
		}
	}
	return nil, false
}

// cleanFolderName bounds and trims a display name.
func cleanFolderName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", ErrFolderNameRequired
	}
	if utf8.RuneCountInString(name) > MaxFolderNameRunes {
		name = string([]rune(name)[:MaxFolderNameRunes])
	}
	return name, nil
}

// newFolderID mints a stable id for a new folder.
func (s *FolderStore) newFolderID() string {
	return folderIDPrefix + rand.Text()
}

// Folders returns the identity's folders in creation order, never nil: an
// identity that has never created a folder gets an empty list, not a missing
// one, so the listing payload always carries the folders field and the
// client always renders the rail (with its New folder control).
func (s *FolderStore) Folders(user string) []Folder {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	out := []Folder{}
	if st := s.state(sharedFolderOwner); st != nil {
		for _, f := range st.Folders {
			f.Kind = normalizeFolderKind(f.Kind)
			out = append(out, s.attachPrivacy(f))
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// VisibleFolders returns the user-created folders the viewer may see. The
// viewer's role and each folder's privacy decide it: a private folder is
// listed only to the identities on its access list, so an unlisted viewer
// never receives its name, and a listed viewer sees it even while empty.
func (s *FolderStore) VisibleFolders(v Viewer) []Folder {
	out := []Folder{}
	for _, f := range s.Folders("") {
		if v.CanSeeFolder(f.Kind, Privacy{Private: f.Private, Access: f.Access}) {
			out = append(out, f)
		}
	}
	return out
}

// VisibleSystemFolders returns the visible Inbox root, Archive and Trash in
// that order, under their stable privacy ids (inbox, archive, trash). They
// are separate from the custom-folder list so the existing rail contract
// (folders = user-created folders) is unchanged.
func (s *FolderStore) VisibleSystemFolders(v Viewer) []Folder {
	out := []Folder{}
	for _, id := range []string{FolderIDRoot, FolderIDArchive, FolderIDTrash} {
		f, _ := systemFolder(id)
		f = s.attachPrivacy(f)
		if v.CanSeeFolder(f.Kind, Privacy{Private: f.Private, Access: f.Access}) {
			out = append(out, f)
		}
	}
	return out
}

// ItemVisible reports whether the viewer may see one item, combining the
// item's own privacy with the visibility of the folder it sits in (or the
// mailbox it is archived/trashed into). A hidden folder hides its items; an
// item's own flag never widens a folder.
func (s *FolderStore) ItemVisible(v Viewer, it Item) bool {
	if !v.HasReadWrite() {
		return false
	}
	// Mailbox state (Archive/Trash) follows its system folder's visibility.
	switch it.Mailbox {
	case MailboxArchive:
		if s.Privacy == nil {
			if !v.CanSeeFolder(FolderKindArchive, Privacy{}) {
				return false
			}
		} else if p := s.Privacy.FolderPrivacy(FolderIDArchive); !v.CanSeeFolder(FolderKindArchive, p) {
			return false
		}
	case MailboxTrash:
		if s.Privacy == nil {
			if !v.CanSeeFolder(FolderKindTrash, Privacy{}) {
				return false
			}
		} else if p := s.Privacy.FolderPrivacy(FolderIDTrash); !v.CanSeeFolder(FolderKindTrash, p) {
			return false
		}
	}
	// The containing folder.
	if it.FolderID == "" {
		var p Privacy
		if s.Privacy != nil {
			p = s.Privacy.FolderPrivacy(FolderIDRoot)
		}
		if !v.CanSeeFolder(FolderKindRoot, p) {
			return false
		}
	} else if f, ok := s.Folder("", it.FolderID); ok {
		if !v.CanSeeFolder(f.Kind, Privacy{Private: f.Private, Access: f.Access}) {
			return false
		}
	} else {
		// A membership pointing at a folder the store cannot resolve fails
		// closed rather than leaking the item through the Inbox.
		return false
	}
	// The item's own flag is the final gate.
	var ip Privacy
	if s.Privacy != nil {
		ip = s.Privacy.ItemPrivacy(it.Key())
	}
	return v.CanSeeItem(ip)
}

// VisibleItems filters items to those the viewer may see. applyFolderState
// must already have run so FolderID and Mailbox are populated.
func (s *FolderStore) VisibleItems(v Viewer, items []Item) []Item {
	out := make([]Item, 0, len(items))
	for _, it := range items {
		if s.ItemVisible(v, it) {
			out = append(out, it)
		}
	}
	return out
}

// Folder returns one folder by id, including the system folders. It does not
// apply visibility; callers that serve a person use VisibleFolders.
func (s *FolderStore) Folder(user, id string) (Folder, bool) {
	if f, ok := systemFolder(id); ok {
		return s.attachPrivacy(f), true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	st := s.state(sharedFolderOwner)
	if st == nil {
		return Folder{}, false
	}
	f, ok := findFolder(st, id)
	if !ok {
		return Folder{}, false
	}
	f.Kind = normalizeFolderKind(f.Kind)
	return s.attachPrivacy(*f), true
}

// checkFolderName uses only visible folders so neither the name nor cap can
// reveal a hidden folder.
func (s *FolderStore) checkFolderName(st *folderUserState, v Viewer, name, skip string) error {
	count := 0
	for _, f := range st.Folders {
		f = s.attachPrivacy(f)
		if !v.CanSeeFolder(normalizeFolderKind(f.Kind), Privacy{Private: f.Private, Access: f.Access}) {
			continue
		}
		count++
		if f.ID != skip && f.Name == name {
			return ErrFolderDuplicateName
		}
	}
	if skip == "" && count >= MaxFoldersPerUser {
		return ErrTooManyFolders
	}
	return nil
}

// CreateFolder adds a folder for the identity.
func (s *FolderStore) CreateFolder(v Viewer, name string) (Folder, error) {
	name, err := cleanFolderName(name)
	if err != nil {
		return Folder{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.Privacy.Check(); err != nil {
		return Folder{}, err
	}
	s.load()
	st := s.shared()
	if err := s.checkFolderName(st, v, name, ""); err != nil {
		return Folder{}, err
	}
	f := Folder{ID: s.newFolderID(), Name: name, CreatedAt: s.now(), Kind: FolderKindCustom}
	st.Folders = append(st.Folders, f)
	return s.attachPrivacy(f), s.save()
}

// RenameFolder changes a folder's display name, keeping its id (and so every
// membership) stable.
func (s *FolderStore) RenameFolder(v Viewer, id, name string) error {
	name, err := cleanFolderName(name)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.Privacy.Check(); err != nil {
		return err
	}
	s.load()
	st := s.shared()
	f, ok := findFolder(st, id)
	if !ok {
		return ErrFolderNotFound
	}
	if err := s.checkFolderName(st, v, name, id); err != nil {
		return err
	}
	f.Name = name
	return s.save()
}

// DeleteFolder removes a folder and returns its items to the Inbox: every
// membership pointing at it is dropped, no item is deleted, and other
// folders are untouched. It reports how many items went back to the Inbox.
func (s *FolderStore) DeleteFolder(user, id string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.Privacy.Check(); err != nil {
		return 0, err
	}
	s.load()
	st := s.shared()
	idx := -1
	for i := range st.Folders {
		if st.Folders[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return 0, ErrFolderNotFound
	}
	st.Folders = append(st.Folders[:idx], st.Folders[idx+1:]...)
	returned := 0
	for key, fid := range st.Items {
		if fid == id {
			delete(st.Items, key)
			returned++
		}
	}
	err := s.save()
	if err == nil && s.Privacy != nil {
		_ = s.Privacy.setFolderPrivacy(id, nil)
	}
	return returned, err
}

// MoveItem files key in folderID; an empty folderID returns it to the Inbox.
// Each item is in at most one folder: a move replaces any earlier membership.
func (s *FolderStore) MoveItem(user, key, folderID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.Privacy.Check(); err != nil {
		return err
	}
	s.load()
	st := s.shared()
	if folderID != "" {
		if _, ok := findFolder(st, folderID); !ok {
			return ErrFolderNotFound
		}
	}
	if folderID == "" {
		if st.Items != nil {
			delete(st.Items, key)
		}
	} else {
		if st.Items == nil {
			st.Items = map[string]string{}
		}
		st.Items[key] = folderID
	}
	return s.save()
}

// FolderOf returns the folder id holding key ("" = Inbox). Memberships are
// hive-scoped, so every admitted viewer sees the same filing.
func (s *FolderStore) FolderOf(user, key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	if st := s.state(sharedFolderOwner); st != nil {
		return st.Items[key]
	}
	return ""
}

// ApplyTo layers the hive's folder memberships onto a listed item set,
// setting FolderID (empty for the Inbox). Items the store has never seen stay
// in the Inbox.
func (s *FolderStore) ApplyTo(items []Item, user string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	st := s.state(sharedFolderOwner)
	if st == nil {
		return
	}
	for i := range items {
		items[i].FolderID = st.Items[items[i].Key()]
	}
}
