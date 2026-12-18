package dashboard

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/inbox"
)

// Inbox folders, Apple Mail style (hivecommons/hive#24421): user-created
// folders with a stable id and a display name, per-identity sidecar state
// (pkg/inbox/folders.go), each item in at most one folder, unfiled items
// being the Inbox. Creating a folder and filing items among public folders
// are owner/read-write; renaming, deleting and changing folder privacy, and
// any move into or out of a private folder, are owner-only, so a listed
// non-owner cannot dissolve a private folder into the public root. Deleting a
// folder returns its items to the Inbox and deletes nothing.

// maxInboxFolderMoveItems bounds one bulk move.
const maxInboxFolderMoveItems = 500

func (s *Server) registerInboxFolderRoutes() {
	s.mux.HandleFunc("POST /api/inbox/folders", s.handleInboxFolderCreate)
	s.mux.HandleFunc("POST /api/inbox/folders/{id}/rename", s.handleInboxFolderRename)
	s.mux.HandleFunc("POST /api/inbox/folders/{id}/delete", s.handleInboxFolderDelete)
	s.mux.HandleFunc("POST /api/inbox/folders/move", s.handleInboxFolderMove)
}

// inboxFolderStore returns the folder store, or refuses the request when
// folders are not enabled on this hive.
func (s *Server) inboxFolderStore(w http.ResponseWriter, svc *inbox.Service) (*inbox.FolderStore, bool) {
	fs := svc.Folders()
	if fs == nil {
		jsonError(w, "folders are not available on this hive", http.StatusNotFound)
		return nil, false
	}
	return fs, true
}

// InboxFolderResponse is POST /api/inbox/folders (create) and
// POST /api/inbox/folders/{id}/rename.
type InboxFolderResponse struct {
	Folder inbox.Folder `json:"folder"`
}

// handleInboxFolderCreate (owner or read-write) adds a folder for the
// requesting identity. Audited as inbox_folder_create.
func (s *Server) handleInboxFolderCreate(w http.ResponseWriter, r *http.Request) {
	if !requireInboxShareRole(w, r) {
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
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeBody(r, &req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	user := requestUser(r)
	f, err := fs.CreateFolder(user, strings.TrimSpace(req.Name))
	if err != nil {
		s.inboxFolderWriteError(w, err)
		return
	}
	s.auditFromRequest(r, "inbox_folder_create", auditDetail("folder", f.ID, "name", f.Name, "actor", user), "")
	jsonStatusResponse(w, http.StatusCreated, InboxFolderResponse{Folder: f})
}

// handleInboxFolderRename (owner only) changes a folder's display name; the
// id, and so every membership, stays. Folder lifecycle is owner-only, so a
// read-writer cannot rename a folder. Audited as inbox_folder_rename.
func (s *Server) handleInboxFolderRename(w http.ResponseWriter, r *http.Request) {
	if !requireInboxShareRole(w, r) {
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
	if !isOwnerRole(r.Header.Get("X-Hive-Role")) {
		jsonError(w, "owner access required", http.StatusForbidden)
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeBody(r, &req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	user, id := requestUser(r), strings.TrimSpace(r.PathValue("id"))
	if _, visible := s.inboxFolderVisibleToRequest(r, fs, id); !visible {
		// Unknown and not-permitted answer the same 404.
		jsonError(w, inbox.ErrFolderNotFound.Error(), http.StatusNotFound)
		return
	}
	if err := fs.RenameFolder(user, id, strings.TrimSpace(req.Name)); err != nil {
		s.inboxFolderWriteError(w, err)
		return
	}
	f, _ := fs.Folder(user, id)
	s.auditFromRequest(r, "inbox_folder_rename", auditDetail("folder", id, "name", f.Name, "actor", user), "")
	jsonResponse(w, InboxFolderResponse{Folder: f})
}

// InboxFolderDeleteResponse is POST /api/inbox/folders/{id}/delete.
type InboxFolderDeleteResponse struct {
	// Returned is how many items went back to the Inbox; nothing was
	// deleted but the folder.
	Returned int `json:"returned"`
}

// handleInboxFolderDelete (owner only) removes a folder and returns its items
// to the Inbox. No item is ever deleted. Folder lifecycle is owner-only, so a
// listed non-owner cannot dissolve a private folder into the public root. The
// returned count names only memberships the caller can see. Audited as
// inbox_folder_delete.
func (s *Server) handleInboxFolderDelete(w http.ResponseWriter, r *http.Request) {
	if !requireInboxShareRole(w, r) {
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
	if !isOwnerRole(r.Header.Get("X-Hive-Role")) {
		jsonError(w, "owner access required", http.StatusForbidden)
		return
	}
	user, id := requestUser(r), strings.TrimSpace(r.PathValue("id"))
	if _, visible := s.inboxFolderVisibleToRequest(r, fs, id); !visible {
		jsonError(w, inbox.ErrFolderNotFound.Error(), http.StatusNotFound)
		return
	}
	// Count only the memberships the caller can already see, so the response
	// cannot reveal how many hidden items the folder held.
	visible := s.inboxVisibleKeys(r, svc)
	visibleReturned := 0
	if items, err := svc.Items(r.Context()); err == nil || len(items) > 0 {
		fs.ApplyTo(items, user)
		for _, it := range items {
			if visible[it.Key()] && it.FolderID == id {
				visibleReturned++
			}
		}
	}
	if _, err := fs.DeleteFolder(user, id); err != nil {
		s.inboxFolderWriteError(w, err)
		return
	}
	returned := visibleReturned
	s.auditFromRequest(r, "inbox_folder_delete", auditDetail("folder", id, "returned", strconv.Itoa(returned), "actor", user), "")
	jsonResponse(w, InboxFolderDeleteResponse{Returned: returned})
}

type inboxFolderMoveRequest struct {
	Items []struct {
		Source string `json:"source"`
		ItemID string `json:"item_id"`
	} `json:"items"`
	// FolderID is the target folder; empty returns the items to the Inbox.
	FolderID string `json:"folder_id"`
}

// InboxFolderMoveResponse is POST /api/inbox/folders/move.
type InboxFolderMoveResponse struct {
	Moved    int    `json:"moved"`
	FolderID string `json:"folder_id"`
}

// handleInboxFolderMove (owner or read-write) files items in a folder (or
// back in the Inbox with an empty folder_id). Audited as inbox_folder_move.
func (s *Server) handleInboxFolderMove(w http.ResponseWriter, r *http.Request) {
	if !requireInboxShareRole(w, r) {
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
	var req inboxFolderMoveRequest
	if err := decodeBody(r, &req); err != nil || len(req.Items) == 0 {
		jsonError(w, "items[] is required", http.StatusBadRequest)
		return
	}
	if len(req.Items) > maxInboxFolderMoveItems {
		jsonError(w, "too many items in one move (at most "+strconv.Itoa(maxInboxFolderMoveItems)+")", http.StatusBadRequest)
		return
	}
	user := requestUser(r)
	folderID := strings.TrimSpace(req.FolderID)
	owner := isOwnerRole(r.Header.Get("X-Hive-Role"))
	if folderID != "" {
		// Filing into a private folder is owner-only and, like folder
		// lifecycle, answers 403 to every non-owner before the visibility
		// gate, so an unlisted read-writer is refused as an owner problem
		// rather than told the folder is missing.
		if f, ok := fs.Folder("", folderID); ok && f.Private && !owner {
			jsonError(w, "owner access required", http.StatusForbidden)
			return
		}
		// A folder the caller cannot see is not a selectable destination and
		// answers the same 404 as an unknown one.
		if _, visible := s.inboxFolderVisibleToRequest(r, fs, folderID); !visible {
			s.inboxFolderWriteError(w, inbox.ErrFolderNotFound)
			return
		}
	}
	// Resolve the requested keys once, so moving an item the caller cannot
	// see fails the same way as moving an unknown one.
	ctx, cancel := context.WithTimeout(r.Context(), inboxListTimeout)
	defer cancel()
	all, err := svc.Items(ctx)
	if err != nil && len(all) == 0 {
		jsonError(w, "unknown inbox item", http.StatusNotFound)
		return
	}
	fs.ApplyTo(all, user)
	fs.ApplyMailState(all, user)
	visible := make(map[string]bool, len(all))
	byKey := make(map[string]inbox.Item, len(all))
	viewer := s.inboxViewer(r)
	for _, it := range all {
		byKey[it.Key()] = it
		if fs.ItemVisible(viewer, it) {
			visible[it.Key()] = true
		}
	}
	// Moving items into or out of a private folder is owner-only (the
	// destination side runs above, before the visibility gate). A listed
	// non-owner must not be able to dissolve a private folder into the public
	// root, or hide a public item by filing it into a private folder.
	if !owner {
		for _, it := range req.Items {
			if it.Source == "" || it.ItemID == "" {
				continue
			}
			src := byKey[inbox.Key(it.Source, it.ItemID)]
			if f, ok := fs.Folder("", src.FolderID); ok && f.Private {
				jsonError(w, "owner access required", http.StatusForbidden)
				return
			}
		}
	}
	moved := 0
	for _, it := range req.Items {
		if it.Source == "" || it.ItemID == "" {
			continue
		}
		key := inbox.Key(it.Source, it.ItemID)
		if !visible[key] {
			jsonError(w, "unknown inbox item", http.StatusNotFound)
			return
		}
		if err := fs.MoveItem(user, key, folderID); err != nil {
			s.inboxFolderWriteError(w, err)
			return
		}
		moved++
	}
	// Like the mail-state write, a move whose entries all decode to an
	// empty item_id must not report success: it would hide a client/server
	// field-name mismatch behind "moved: 0" (#24826 follow-up).
	if moved == 0 && len(req.Items) > 0 {
		jsonError(w, "items[] entries need source and item_id", http.StatusBadRequest)
		return
	}
	s.auditFromRequest(r, "inbox_folder_move", auditDetail("folder", folderID, "count", strconv.Itoa(moved), "actor", user), "")
	jsonResponse(w, InboxFolderMoveResponse{Moved: moved, FolderID: folderID})
}

// inboxFolderWriteError maps folder store errors to response codes.
func (s *Server) inboxFolderWriteError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, inbox.ErrFolderNotFound):
		jsonError(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, inbox.ErrFolderNameRequired), errors.Is(err, inbox.ErrTooManyFolders), errors.Is(err, inbox.ErrMailboxUnknown):
		jsonError(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, inbox.ErrFolderDuplicateName):
		jsonError(w, err.Error(), http.StatusConflict)
	default:
		jsonError(w, "folder action failed: "+err.Error(), http.StatusInternalServerError)
	}
}
