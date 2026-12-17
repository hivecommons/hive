package inbox

import (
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
// connectors. It is scoped per identity (the dashboard user), because one
// browser or hive serves several logins: one account's folders and filings
// are invisible to another.
//
// Deleting a folder returns its items to the Inbox; it never deletes items.

// Folder bounds and storage.
const (
	// MaxFoldersPerUser bounds how many folders one identity may create.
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

// Folder is one user-created folder: a stable id plus a display name.
type Folder struct {
	ID string `json:"id"`
	// Name is the display name; renames keep the id.
	Name string `json:"name"`
	// CreatedAt orders the folder list (oldest first), and is real: the
	// store's now, never a made-up stamp.
	CreatedAt time.Time `json:"created_at"`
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

	mu     sync.Mutex
	users  map[string]*folderUserState
	loaded bool
}

// NewFolderStore returns a store backed by path (created on first save).
func NewFolderStore(path string) *FolderStore {
	return &FolderStore{Path: path}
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

// user returns (creating when needed) one identity's state.
func (s *FolderStore) user(user string) *folderUserState {
	if s.users[user] == nil {
		s.users[user] = &folderUserState{}
	}
	return s.users[user]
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
	return fmt.Sprintf("%s%d", folderIDPrefix, s.now().UnixNano())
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
	if st := s.state(user); st != nil {
		out = append(out, st.Folders...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Folder returns one folder of the identity.
func (s *FolderStore) Folder(user, id string) (Folder, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	st := s.state(user)
	if st == nil {
		return Folder{}, false
	}
	f, ok := findFolder(st, id)
	if !ok {
		return Folder{}, false
	}
	return *f, true
}

// nameTaken reports whether the identity already has a folder named name,
// ignoring the folder with id skip (a rename to its own name is not a clash).
func nameTaken(st *folderUserState, name, skip string) bool {
	for i := range st.Folders {
		if st.Folders[i].ID != skip && st.Folders[i].Name == name {
			return true
		}
	}
	return false
}

// CreateFolder adds a folder for the identity.
func (s *FolderStore) CreateFolder(user, name string) (Folder, error) {
	name, err := cleanFolderName(name)
	if err != nil {
		return Folder{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	st := s.user(user)
	if len(st.Folders) >= MaxFoldersPerUser {
		return Folder{}, ErrTooManyFolders
	}
	if nameTaken(st, name, "") {
		return Folder{}, ErrFolderDuplicateName
	}
	f := Folder{ID: s.newFolderID(), Name: name, CreatedAt: s.now()}
	st.Folders = append(st.Folders, f)
	return f, s.save()
}

// RenameFolder changes a folder's display name, keeping its id (and so every
// membership) stable.
func (s *FolderStore) RenameFolder(user, id, name string) error {
	name, err := cleanFolderName(name)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	st := s.user(user)
	f, ok := findFolder(st, id)
	if !ok {
		return ErrFolderNotFound
	}
	if nameTaken(st, name, id) {
		return ErrFolderDuplicateName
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
	s.load()
	st := s.user(user)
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
	return returned, s.save()
}

// MoveItem files key in folderID; an empty folderID returns it to the Inbox.
// Each item is in at most one folder: a move replaces any earlier membership.
func (s *FolderStore) MoveItem(user, key, folderID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	st := s.user(user)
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

// FolderOf returns the folder id holding key for the identity ("" = Inbox).
func (s *FolderStore) FolderOf(user, key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	if st := s.state(user); st != nil {
		return st.Items[key]
	}
	return ""
}

// ApplyTo layers the identity's memberships onto a listed item set, setting
// FolderID (empty for the Inbox). Items the store has never seen stay in the
// Inbox.
func (s *FolderStore) ApplyTo(items []Item, user string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	st := s.state(user)
	if st == nil {
		return
	}
	for i := range items {
		items[i].FolderID = st.Items[items[i].Key()]
	}
}
