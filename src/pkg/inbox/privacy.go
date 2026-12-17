package inbox

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/hivecommons/hive/pkg/config"
)

// Per-item and per-folder privacy for the Inbox.
//
// Default visibility is a property of the folder KIND, encoded once here as
// data so a future system folder must state its default rather than inherit
// one silently:
//
//   - root (the Inbox) and custom folders: owner and read-write identities.
//   - archive and trash: owner only.
//
// A folder may be marked private with an explicit access list of identities
// chosen from the hive's own access list (dashboard.authorized_users). When a
// folder is private the list REPLACES the kind default; it is intersected with
// live hive access, so an identity that lost access stops seeing the folder
// even if it is still named in the list. The owner is subject to the list too:
// a private folder is visible only to the identities on its effective list.
// This is stated plainly because it means an owner can omit themselves.
//
// Items follow the same shape: an item is visible to owner and read-write
// identities by default, and when private only to the identities on its
// effective access list (owner included only when listed). An item also
// inherits the visibility floor of the folder it sits in: a public item in a
// private folder the viewer cannot see is hidden, so folder privacy is never
// widened by an item's flag.

// Folder kinds. The Inbox root is kind root; Archive and Trash are the two
// system mailboxes; everything a person creates is kind custom.
const (
	FolderKindRoot    = "root"
	FolderKindArchive = "archive"
	FolderKindTrash   = "trash"
	FolderKindCustom  = "custom"
)

// System folder ids used by the privacy endpoints. They are stable and never
// collide with a generated "fld-" id.
const (
	FolderIDRoot    = "inbox"
	FolderIDArchive = "archive"
	FolderIDTrash   = "trash"
)

// FolderKindDefaultRoles is the default visibility of each folder kind as
// data, not a scattered conditional. Unknown kinds get no default and so no
// visibility until a kind is added here.
var FolderKindDefaultRoles = map[string][]string{
	FolderKindRoot:    []string{config.RoleOwner, config.RoleReadWrite},
	FolderKindArchive: []string{config.RoleOwner},
	FolderKindTrash:   []string{config.RoleOwner},
	FolderKindCustom:  []string{config.RoleOwner, config.RoleReadWrite},
}

// FolderKindDefaultAllows reports whether role sees a non-private folder of
// kind by default. An unknown kind is denied.
func FolderKindDefaultAllows(kind, role string) bool {
	for _, r := range FolderKindDefaultRoles[kind] {
		if config.RoleAtLeast(role, r) {
			return true
		}
	}
	return false
}

// Privacy is one item's or folder's privacy: whether it is private and, when
// so, the identities allowed to see it.
type Privacy struct {
	Private bool     `json:"private,omitempty"`
	Access  []string `json:"access,omitempty"`
}

// PrivacyStore persists item and folder privacy as one JSON sidecar next to
// the folder store. It holds no item content and never mutates upstream facts
// or connectors.
type PrivacyStore struct {
	Path string

	mu      sync.Mutex
	items   map[string]Privacy
	folders map[string]Privacy
	loaded  bool
}

// NewPrivacyStore returns a store backed by path (created on first save).
func NewPrivacyStore(path string) *PrivacyStore {
	return &PrivacyStore{Path: path}
}

type privacyFile struct {
	Items   map[string]Privacy `json:"items,omitempty"`
	Folders map[string]Privacy `json:"folders,omitempty"`
}

func (s *PrivacyStore) load() {
	if s.loaded {
		return
	}
	s.loaded = true
	s.items = map[string]Privacy{}
	s.folders = map[string]Privacy{}
	if s.Path == "" {
		return
	}
	data, err := os.ReadFile(s.Path)
	if err != nil {
		return
	}
	var f privacyFile
	if json.Unmarshal(data, &f) != nil {
		return
	}
	if f.Items != nil {
		s.items = f.Items
	}
	if f.Folders != nil {
		s.folders = f.Folders
	}
}

func (s *PrivacyStore) save() error {
	if s.Path == "" {
		return nil
	}
	data, err := json.MarshalIndent(privacyFile{Items: s.items, Folders: s.folders}, "", "  ")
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

// ItemPrivacy returns the item's privacy (zero value: visible by default).
func (s *PrivacyStore) ItemPrivacy(key string) Privacy {
	if s == nil {
		return Privacy{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	return normalizePrivacy(s.items[key])
}

// SetItemPrivacy records one item's privacy. An empty access list with
// Private set is a valid, fully closed item.
func (s *PrivacyStore) SetItemPrivacy(key string, p Privacy) error {
	if s == nil {
		return errors.New("privacy store is not configured")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	p = normalizePrivacy(p)
	if !p.Private && len(p.Access) == 0 {
		delete(s.items, key)
	} else {
		s.items[key] = p
	}
	return s.save()
}

// FolderPrivacy returns a folder's privacy by id.
func (s *PrivacyStore) FolderPrivacy(id string) Privacy {
	if s == nil {
		return Privacy{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	return normalizePrivacy(s.folders[id])
}

// SetFolderPrivacy records one folder's privacy.
func (s *PrivacyStore) SetFolderPrivacy(id string, p Privacy) error {
	if s == nil {
		return errors.New("privacy store is not configured")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	p = normalizePrivacy(p)
	if !p.Private && len(p.Access) == 0 {
		delete(s.folders, id)
	} else {
		s.folders[id] = p
	}
	return s.save()
}

func normalizePrivacy(p Privacy) Privacy {
	out := Privacy{Private: p.Private}
	seen := map[string]bool{}
	for _, a := range p.Access {
		k := IdentityKey(a)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out.Access = append(out.Access, strings.TrimSpace(a))
	}
	return out
}

// IdentityKey normalizes an identity for access-list comparison. It mirrors
// config.IdentityMatchKey: lower case, with the legacy github: prefix folded
// so a bare login and its wire form match.
func IdentityKey(id string) string {
	return config.IdentityMatchKey(id)
}

// Viewer is the requesting identity as the Inbox sees it: the identity, its
// role, and the hive's live access list (identity key -> role). An empty
// Access map means no owner or read-write identity could be resolved, so a
// private list cannot be intersected and every private entry is denied.
type Viewer struct {
	Identity string
	Role     string
	Access   map[string]string
}

// HasReadWrite reports whether the viewer holds owner or read-write, the
// floor for seeing any Inbox data at all.
func (v Viewer) HasReadWrite() bool {
	return config.RoleAtLeast(v.Role, config.RoleReadWrite)
}

// ListedPrivate reports whether the viewer is on a private access list and
// still holds live hive access. A missing or unresolvable list denies.
func (v Viewer) ListedPrivate(access []string) bool {
	if v.Identity == "" || !v.HasReadWrite() {
		return false
	}
	key := IdentityKey(v.Identity)
	if key == "" {
		return false
	}
	listed := false
	for _, a := range access {
		if IdentityKey(a) == key {
			listed = true
			break
		}
	}
	if !listed {
		return false
	}
	// The list must also resolve against live hive access. An empty map means
	// no owner or read-write identity could be resolved to intersect against,
	// and the answer is deny rather than trust the stored list.
	if len(v.Access) == 0 {
		return false
	}
	role, ok := v.Access[key]
	if !ok || !config.RoleAtLeast(role, config.RoleReadWrite) {
		return false
	}
	return true
}

// CanSeeItem reports whether the viewer may see an item with privacy p.
func (v Viewer) CanSeeItem(p Privacy) bool {
	if !v.HasReadWrite() {
		return false
	}
	if p.Private {
		return v.ListedPrivate(p.Access)
	}
	return true
}

// CanSeeFolder reports whether the viewer may see a folder of kind with
// privacy p. A private folder is governed by its list alone; a non-private
// one by the kind default.
func (v Viewer) CanSeeFolder(kind string, p Privacy) bool {
	if !v.HasReadWrite() {
		return false
	}
	if p.Private {
		return v.ListedPrivate(p.Access)
	}
	return FolderKindDefaultAllows(kind, v.Role)
}
