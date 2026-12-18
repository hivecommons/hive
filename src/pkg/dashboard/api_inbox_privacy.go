package dashboard

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/inbox"
)

// errInboxPrivacyUnavailable is returned when the hive has no folder/privacy
// sidecar (an older boot path). The write is refused, never silently dropped.
var errInboxPrivacyUnavailable = errors.New("inbox privacy is not available on this hive")

// Inbox item and folder privacy (operator requirement, 2026-12).
//
// Default visibility: an item or folder is visible to owner and read-write
// identities. Archive and Trash are owner-only by default; a private flag
// with an explicit access list narrows (and, for Archive/Trash, replaces) the
// default. The access list is chosen from the hive's own access list
// (dashboard.authorized_users), the same source the access and contributor
// screens use, and is intersected with live hive access on every read.
//
// A read-only viewer is refused by requireInboxAccess before any of this runs.
// Enforcement lives in the query/response path (api_inbox.go, search.go and
// the folder/rename/delete handlers), never in the browser alone.

// InboxPerson is one person who can access this hive, as the privacy selector
// lists them.
type InboxPerson struct {
	// Identity is the allowlist entry's user part, used in access lists.
	Identity string `json:"identity"`
	// Name is the display name when the hive knows one.
	Name string `json:"name,omitempty"`
	// Role is the person's hive access role.
	Role string `json:"role"`
}

// inboxAccessPeople returns the identities that hold owner or read-write on
// this hive, sorted for a stable dropdown. Read-only viewers are not offered:
// private access must never widen an item to a role the default excludes.
func (s *Server) inboxAccessPeople() []InboxPerson {
	out := []InboxPerson{}
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return out
	}
	d := s.deps.Config.Dashboard
	seen := map[string]bool{}
	for i, entry := range d.AuthorizedUsers {
		name, role := splitDashboardAccessEntry(entry)
		if name == "" {
			continue
		}
		if role == "" {
			// Same rule as config.AuthorizedRole: the FIRST allowlist entry
			// defaults to owner, every later roleless entry defaults to read.
			// The index, not the count of accepted entries, decides.
			if i == 0 {
				role = config.RoleOwner
			} else {
				role = config.RoleRead
			}
		}
		if !config.RoleAtLeast(role, config.RoleReadWrite) {
			continue
		}
		key := config.IdentityMatchKey(name)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, InboxPerson{Identity: name, Name: strings.TrimSpace(d.AuthorizedUserNames[name]), Role: role})
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].Name, out[j].Name
		if a == "" {
			a = out[i].Identity
		}
		if b == "" {
			b = out[j].Identity
		}
		return strings.ToLower(a) < strings.ToLower(b)
	})
	return out
}

// splitDashboardAccessEntry splits an authorized_users entry into its user
// and explicit role. It mirrors config.AuthorizedRole's parsing (which is
// unexported) for the role suffix.
func splitDashboardAccessEntry(entry string) (string, string) {
	entry = strings.TrimSpace(entry)
	if entry == "" {
		return "", ""
	}
	if i := strings.LastIndex(entry, ":"); i > 0 {
		if role := entry[i+1:]; config.ValidRole(role) {
			return strings.TrimSpace(entry[:i]), strings.ToLower(role)
		}
	}
	return entry, ""
}

// inboxViewer builds the requesting identity's viewer, including the live
// hive access map used to intersect private access lists.
func (s *Server) inboxViewer(r *http.Request) inbox.Viewer {
	v := inbox.Viewer{Identity: requestUser(r), Role: r.Header.Get("X-Hive-Role")}
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return v
	}
	v.Access = map[string]string{}
	for _, p := range s.inboxAccessPeople() {
		v.Access[config.IdentityMatchKey(p.Identity)] = p.Role
	}
	return v
}

// inboxEffectiveAccess cleans a requested access list: normalized, deduped,
// and intersected with live hive access at owner or read-write. An empty
// allowlist grants nobody.
func (s *Server) inboxEffectiveAccess(requested []string) []string {
	live := map[string]bool{}
	for _, p := range s.inboxAccessPeople() {
		live[config.IdentityMatchKey(p.Identity)] = true
	}
	// No owner or read-write identity to intersect against: a private list
	// cannot be resolved, so it is empty and nobody is granted.
	if len(live) == 0 {
		return []string{}
	}
	out := []string{}
	seen := map[string]bool{}
	for _, raw := range requested {
		key := config.IdentityMatchKey(raw)
		if key == "" || seen[key] || !live[key] {
			continue
		}
		seen[key] = true
		out = append(out, strings.TrimSpace(raw))
	}
	sort.Strings(out)
	return out
}

func accessListDetail(access []string) string {
	if len(access) == 0 {
		return ""
	}
	return strings.Join(access, ",")
}

type inboxItemPrivacyRequest struct {
	Source  string   `json:"source"`
	ItemID  string   `json:"item_id"`
	Private bool     `json:"private"`
	Access  []string `json:"access,omitempty"`
}

// InboxItemPrivacyResponse is POST /api/inbox/privacy/item.
type InboxItemPrivacyResponse struct {
	Source  string   `json:"source"`
	ItemID  string   `json:"item_id"`
	Private bool     `json:"private"`
	Access  []string `json:"access"`
}

// handleInboxItemPrivacy (owner only) sets one item's privacy. The owner may
// change the privacy of an item that is currently hidden from them, which is
// the path back from an access list that omitted them; a read-writer cannot
// hide an item from the owner. Audited as inbox_item_privacy.
func (s *Server) handleInboxItemPrivacy(w http.ResponseWriter, r *http.Request) {
	if !requireInboxShareRole(w, r) {
		return
	}
	// Item privacy is lifecycle like folder privacy: owner only, so a listed
	// read-writer cannot hide an item from the owner.
	if !isOwnerRole(r.Header.Get("X-Hive-Role")) {
		jsonError(w, "owner access required", http.StatusForbidden)
		return
	}
	svc, ok := s.inboxService(w)
	if !ok {
		return
	}
	var req inboxItemPrivacyRequest
	if err := decodeBody(r, &req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	source, id := strings.TrimSpace(req.Source), strings.TrimSpace(req.ItemID)
	if source == "" || id == "" {
		jsonError(w, "source and item_id are required", http.StatusBadRequest)
		return
	}
	// The owner may change the privacy of an item they can no longer see:
	// that is the path back from an access list that omitted them. Existence
	// is checked without the visibility gate, and an unknown key is a 404.
	if _, found, _ := svc.Find(r.Context(), source, id); !found {
		jsonError(w, "unknown inbox item", http.StatusNotFound)
		return
	}
	access := s.inboxEffectiveAccess(req.Access)
	if req.Private && len(access) == 0 {
		jsonError(w, "a private item needs at least one person with hive access", http.StatusBadRequest)
		return
	}
	key := inbox.Key(source, id)
	if err := s.inboxSetItemPrivacy(svc, key, inbox.Privacy{Private: req.Private, Access: access}); err != nil {
		jsonError(w, "could not save item privacy: "+err.Error(), http.StatusInternalServerError)
		return
	}
	actor := requestUser(r)
	s.auditFromRequest(r, "inbox_item_privacy", auditDetail("source", source, "item", id,
		"private", boolString(req.Private), "access", accessListDetail(access), "actor", actor), "")
	jsonResponse(w, InboxItemPrivacyResponse{Source: source, ItemID: id, Private: req.Private, Access: access})
}

type inboxFolderPrivacyRequest struct {
	// FolderID is a generated folder id, or inbox/archive/trash.
	FolderID string   `json:"folder_id"`
	Private  bool     `json:"private"`
	Access   []string `json:"access,omitempty"`
}

// InboxFolderPrivacyResponse is POST /api/inbox/privacy/folder.
type InboxFolderPrivacyResponse struct {
	FolderID string   `json:"folder_id"`
	Private  bool     `json:"private"`
	Access   []string `json:"access"`
}

// handleInboxFolderPrivacy (owner only) sets one folder's privacy, including
// the Inbox root and the Archive and Trash mailboxes. The owner may change
// the privacy of a folder that is currently hidden from them, which is the
// path back from an access list that omitted them. Audited as
// inbox_folder_privacy.
func (s *Server) handleInboxFolderPrivacy(w http.ResponseWriter, r *http.Request) {
	if !requireInboxShareRole(w, r) {
		return
	}
	// Changing a folder's privacy is folder lifecycle, owner only: a listed
	// non-owner cannot widen a private folder or narrow a public one.
	if !isOwnerRole(r.Header.Get("X-Hive-Role")) {
		jsonError(w, "owner access required", http.StatusForbidden)
		return
	}
	svc, ok := s.inboxService(w)
	if !ok {
		return
	}
	fs, ok := s.inboxFolderStore(w, svc)
	if !ok {
		return
	}
	var req inboxFolderPrivacyRequest
	if err := decodeBody(r, &req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	id := strings.TrimSpace(req.FolderID)
	switch id {
	case "", inbox.FolderIDRoot:
		id = inbox.FolderIDRoot
	case inbox.FolderIDArchive, inbox.FolderIDTrash:
	default:
		if _, found := fs.Folder("", id); !found {
			jsonError(w, "no such folder", http.StatusNotFound)
			return
		}
	}
	// The owner may change the privacy of a folder they can no longer see:
	// that is the path back from an access list that omitted them. Existence
	// is checked without the visibility gate; an unknown id is a 404.
	if _, found := fs.Folder("", id); !found {
		jsonError(w, "no such folder", http.StatusNotFound)
		return
	}
	access := s.inboxEffectiveAccess(req.Access)
	if req.Private && len(access) == 0 {
		jsonError(w, "a private folder needs at least one person with hive access", http.StatusBadRequest)
		return
	}
	if err := s.inboxSetFolderPrivacy(svc, id, inbox.Privacy{Private: req.Private, Access: access}); err != nil {
		jsonError(w, "could not save folder privacy: "+err.Error(), http.StatusInternalServerError)
		return
	}
	s.auditFromRequest(r, "inbox_folder_privacy", auditDetail("folder", id,
		"private", boolString(req.Private), "access", accessListDetail(access), "actor", requestUser(r)), "")
	jsonResponse(w, InboxFolderPrivacyResponse{FolderID: id, Private: req.Private, Access: access})
}

// inboxFolderVisibleToRequest resolves a folder and reports whether the
// caller may see it. The returned bool is false for both an unknown folder
// and one hidden from the caller, so callers answer the same 404.
func (s *Server) inboxFolderVisibleToRequest(r *http.Request, fs *inbox.FolderStore, id string) (inbox.Folder, bool) {
	f, found := fs.Folder("", id)
	if !found {
		return inbox.Folder{}, false
	}
	v := s.inboxViewer(r)
	return f, v.CanSeeFolder(f.Kind, inbox.Privacy{Private: f.Private, Access: f.Access})
}

// inboxSetItemPrivacy writes through the folder store's privacy sidecar.
func (s *Server) inboxSetItemPrivacy(svc *inbox.Service, key string, p inbox.Privacy) error {
	fs := svc.Folders()
	if fs == nil || fs.Privacy == nil {
		return errInboxPrivacyUnavailable
	}
	return fs.Privacy.SetItemPrivacy(key, p)
}

func (s *Server) inboxSetFolderPrivacy(svc *inbox.Service, id string, p inbox.Privacy) error {
	fs := svc.Folders()
	if fs == nil || fs.Privacy == nil {
		return errInboxPrivacyUnavailable
	}
	return fs.Privacy.SetFolderPrivacy(id, p)
}

// inboxHiddenFactSlugs returns the Knowledge slugs of Inbox items the caller
// may not see, so the Knowledge list, search, export and MCP reads can drop
// them. A hidden item must not surface as a fact elsewhere.
func (s *Server) inboxHiddenFactSlugs(r *http.Request) (map[string]bool, bool) {
	return s.inboxHiddenFactSlugsForViewer(s.inboxViewer(r), requestUser(r), r.Context())
}

// inboxHiddenFactSlugsForViewer is the viewer-explicit form used by surfaces
// with no dashboard request, such as the public MCP projection.
//
// resolved is false when the Inbox item read fails: the caller cannot tell
// which Knowledge facts are inbox-backed, so every fact must be withheld
// rather than returning nil and letting the filter expose them. No Inbox at
// all is resolved with nothing hidden.
func (s *Server) inboxHiddenFactSlugsForViewer(viewer inbox.Viewer, user string, reqCtx context.Context) (map[string]bool, bool) {
	if s == nil || s.deps == nil || s.deps.Inbox == nil {
		return nil, true
	}
	svc := s.deps.Inbox
	fs := svc.Folders()
	if fs != nil && fs.Privacy.Check() != nil {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(reqCtx, inboxListTimeout)
	defer cancel()
	items, err := svc.Items(ctx)
	if err != nil || ctx.Err() != nil {
		// Fail closed: the caller cannot resolve inbox visibility.
		return nil, false
	}
	if fs != nil {
		fs.ApplyTo(items, user)
		fs.ApplyMailState(items, user)
	}
	hidden := map[string]bool{}
	for _, it := range items {
		slug := strings.TrimSpace(it.FactSlug)
		if slug == "" {
			continue
		}
		visible := viewer.HasReadWrite()
		if fs != nil {
			visible = fs.ItemVisible(viewer, it)
		}
		if !visible {
			hidden[slug] = true
		}
	}
	return hidden, true
}

// inboxVisibleKeys returns the set of item keys the caller may see.
func (s *Server) inboxVisibleKeys(r *http.Request, svc *inbox.Service) map[string]bool {
	ctx, cancel := context.WithTimeout(r.Context(), inboxListTimeout)
	defer cancel()
	items, err := svc.Items(ctx)
	if err != nil && len(items) == 0 {
		return map[string]bool{}
	}
	viewer := s.inboxViewer(r)
	fs := svc.Folders()
	user := requestUser(r)
	if fs != nil {
		fs.ApplyTo(items, user)
		fs.ApplyMailState(items, user)
	}
	out := make(map[string]bool, len(items))
	for _, it := range items {
		if fs == nil {
			if viewer.HasReadWrite() {
				out[it.Key()] = true
			}
			continue
		}
		if fs.ItemVisible(viewer, it) {
			out[it.Key()] = true
		}
	}
	return out
}

// inboxItemVisibleToRequest reports whether the caller may see one item. It
// treats an unknown item and a hidden one identically.
func (s *Server) inboxItemVisibleToRequest(r *http.Request, svc *inbox.Service, source, id string) bool {
	items, err := svc.Items(r.Context())
	if err != nil && items == nil {
		return false
	}
	v := s.inboxViewer(r)
	fs := svc.Folders()
	if fs != nil {
		fs.ApplyTo(items, requestUser(r))
		fs.ApplyMailState(items, requestUser(r))
	}
	for _, it := range items {
		if it.Source == source && it.ID == id {
			if fs == nil {
				return v.HasReadWrite()
			}
			return fs.ItemVisible(v, it)
		}
	}
	return false
}

// inboxLocalItemVisibleToRequest checks privacy without listing connectors.
// Local file routes resolve existence in their own store after this gate.
func (s *Server) inboxLocalItemVisibleToRequest(r *http.Request, svc *inbox.Service, source, id string) bool {
	if svc.Store.Deleted(inbox.Key(source, id)) {
		return false
	}
	v := s.inboxViewer(r)
	fs := svc.Folders()
	if fs == nil {
		return v.HasReadWrite()
	}
	items := []inbox.Item{{Source: source, ID: id}}
	user := requestUser(r)
	fs.ApplyTo(items, user)
	fs.ApplyMailState(items, user)
	return fs.ItemVisible(v, items[0])
}

// attachItemPrivacy layers each visible item's own privacy onto the payload
// so the selector can show its current state.
func attachItemPrivacy(fs *inbox.FolderStore, items []inbox.Item) []inbox.Item {
	if fs == nil || fs.Privacy == nil {
		return items
	}
	for i := range items {
		p := fs.Privacy.ItemPrivacy(items[i].Key())
		items[i].Private, items[i].Access = p.Private, p.Access
	}
	return items
}
