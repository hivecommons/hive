package dashboard

import (
	"context"
	"net/http"

	"github.com/hivecommons/hive/pkg/inbox"
)

// InboxHiddenEntry is one item or folder whose own privacy hides it from the
// caller. Kind is "item" or "folder".
type InboxHiddenEntry struct {
	Kind     string   `json:"kind"`
	Source   string   `json:"source,omitempty"`
	ItemID   string   `json:"item_id,omitempty"`
	FolderID string   `json:"folder_id,omitempty"`
	Name     string   `json:"name"`
	Access   []string `json:"access"`
}

// InboxHiddenResponse is GET /api/inbox/privacy/hidden.
type InboxHiddenResponse struct {
	Entries []InboxHiddenEntry `json:"entries"`
	// Partial is true when an inbox source failed, so the list of hidden
	// items may be incomplete (hidden folders are always complete).
	Partial bool `json:"partial,omitempty"`
}

// handleInboxPrivacyHidden (owner only) lists the folders and items whose own
// privacy list leaves the caller out. It is the way back from an access list
// that omitted the owner (privacy.go): the owner can then reopen the privacy
// dialog for each entry. Items hidden only because their folder is hidden are
// not listed; fixing the folder brings them back. Only names and access lists
// are returned, never an item's body, summary or transcript.
func (s *Server) handleInboxPrivacyHidden(w http.ResponseWriter, r *http.Request) {
	if !requireInboxShareRole(w, r) {
		return
	}
	if !isOwnerRole(r.Header.Get("X-Hive-Role")) {
		jsonError(w, "owner access required", http.StatusForbidden)
		return
	}
	svc, ok := s.inboxService(w)
	if !ok {
		return
	}
	fs := svc.Folders()
	out := InboxHiddenResponse{Entries: []InboxHiddenEntry{}}
	if fs == nil || fs.Privacy == nil {
		jsonResponse(w, out)
		return
	}
	viewer := s.inboxViewer(r)
	out.Entries = append(out.Entries, hiddenFolders(fs, viewer)...)
	ctx, cancel := context.WithTimeout(r.Context(), inboxListTimeout)
	defer cancel()
	items, err := svc.Items(ctx)
	if err != nil {
		if len(items) == 0 {
			// Nothing could be read: say so rather than return a list that
			// looks complete.
			jsonError(w, "inbox sources unavailable", http.StatusServiceUnavailable)
			return
		}
		out.Partial = true
	}
	out.Entries = append(out.Entries, hiddenItems(fs, viewer, items)...)
	jsonResponse(w, out)
}

// builtinFolderNames are the display names of the built-in folders, which are
// otherwise known only by id.
var builtinFolderNames = map[string]string{
	inbox.FolderIDRoot:    "Inbox",
	inbox.FolderIDArchive: "Archive",
	inbox.FolderIDTrash:   "Trash",
}

// hiddenFolders returns the built-in and custom folders whose own privacy
// leaves the viewer out.
func hiddenFolders(fs *inbox.FolderStore, viewer inbox.Viewer) []InboxHiddenEntry {
	var out []InboxHiddenEntry
	// CanSeeFolder takes a folder kind, but for a private folder the kind is
	// not consulted (it returns ListedPrivate first), so the id is passed.
	for _, id := range []string{inbox.FolderIDRoot, inbox.FolderIDArchive, inbox.FolderIDTrash} {
		p := fs.Privacy.FolderPrivacy(id)
		if p.Private && !viewer.CanSeeFolder(id, p) {
			out = append(out, InboxHiddenEntry{Kind: "folder", FolderID: id, Name: builtinFolderNames[id], Access: p.Access})
		}
	}
	for _, f := range fs.Folders("") {
		p := inbox.Privacy{Private: f.Private, Access: f.Access}
		if p.Private && !viewer.CanSeeFolder(f.Kind, p) {
			out = append(out, InboxHiddenEntry{Kind: "folder", FolderID: f.ID, Name: f.Name, Access: p.Access})
		}
	}
	return out
}

// hiddenItems returns the items whose own privacy leaves the viewer out.
func hiddenItems(fs *inbox.FolderStore, viewer inbox.Viewer, items []inbox.Item) []InboxHiddenEntry {
	var out []InboxHiddenEntry
	for _, it := range items {
		p := fs.Privacy.ItemPrivacy(it.Key())
		if !p.Private || viewer.CanSeeItem(p) {
			continue
		}
		name := it.DisplayName
		if name == "" {
			name = it.Title
		}
		out = append(out, InboxHiddenEntry{Kind: "item", Source: it.Source, ItemID: it.ID, Name: name, Access: p.Access})
	}
	return out
}
