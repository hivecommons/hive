package dashboard

import (
	"errors"
	"net/http"
	"strings"

	"github.com/hivecommons/hive/pkg/inbox"
)

// Renaming an Inbox item. POST /api/inbox/rename sets one item's display
// name; POST /api/inbox/rename/reset puts it back under its source's own
// title. Every kind of item can be renamed, from a Plaud recording listed as
// its timestamp to a dropped file or a mailed-in attachment. The name is
// hive-wide state (pkg/inbox/rename.go), so it survives a reload and every
// viewer of this hive sees it; the source's own title is kept on the item
// for provenance.
//
// Owner or read-write, like the other Inbox actions that change an item.

func (s *Server) registerInboxRenameRoutes() {
	s.mux.HandleFunc("POST /api/inbox/rename", s.handleInboxRename)
	s.mux.HandleFunc("POST /api/inbox/rename/reset", s.handleInboxRenameReset)
}

type inboxRenameRequest struct {
	Source string `json:"source"`
	ItemID string `json:"item_id"`
	Name   string `json:"name"`
}

// inboxRenameItemRef is the (source, item_id) pair the reset endpoint takes.
type inboxRenameItemRef struct {
	Source string `json:"source"`
	ItemID string `json:"item_id"`
}

// InboxRenameResponse is POST /api/inbox/rename.
type InboxRenameResponse struct {
	Rename inbox.Renamed `json:"rename"`
}

// InboxRenameResetResponse is POST /api/inbox/rename/reset.
type InboxRenameResetResponse struct {
	// Reset is false when the item carried no custom name.
	Reset bool `json:"reset"`
}

// inboxRenameRef validates the (source, item_id) pair, answering the request
// itself when either is missing.
func inboxRenameRef(w http.ResponseWriter, rawSource, rawItemID string) (string, string, bool) {
	source, id := strings.TrimSpace(rawSource), strings.TrimSpace(rawItemID)
	if source == "" || id == "" {
		jsonError(w, "source and item_id are required", http.StatusBadRequest)
		return "", "", false
	}
	return source, id, true
}

// handleInboxRename (owner or read-write) sets one item's display name. An
// empty or whitespace-only name is refused (400), as is one over
// inbox.MaxItemNameRunes characters or one with control characters. Audited
// as inbox_item_rename.
func (s *Server) handleInboxRename(w http.ResponseWriter, r *http.Request) {
	if !requireInboxShareRole(w, r) {
		return
	}
	svc, ok := s.inboxService(w)
	if !ok {
		return
	}
	var req inboxRenameRequest
	if err := decodeBody(r, &req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	source, id, ok := inboxRenameRef(w, req.Source, req.ItemID)
	if !ok {
		return
	}
	if !s.inboxItemVisibleToRequest(r, svc, source, id) {
		// An item the caller cannot see answers like an unknown one.
		jsonError(w, inbox.ErrItemNotFound.Error(), http.StatusNotFound)
		return
	}
	actor := requestUser(r)
	res, err := svc.Rename(r.Context(), source, id, req.Name, actor)
	if err != nil {
		inboxRenameError(w, err)
		return
	}
	s.auditFromRequest(r, "inbox_item_rename", auditDetail("source", source, "item", id, "name", res.DisplayName, "actor", actor), "")
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, InboxRenameResponse{Rename: res})
}

// handleInboxRenameReset (owner or read-write) drops an item's custom name,
// so it is listed under its source's own title again. Audited as
// inbox_item_rename_reset only when a name was set.
func (s *Server) handleInboxRenameReset(w http.ResponseWriter, r *http.Request) {
	if !requireInboxShareRole(w, r) {
		return
	}
	svc, ok := s.inboxService(w)
	if !ok {
		return
	}
	var req inboxRenameItemRef
	if err := decodeBody(r, &req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	source, id, ok := inboxRenameRef(w, req.Source, req.ItemID)
	if !ok {
		return
	}
	if !s.inboxItemVisibleToRequest(r, svc, source, id) {
		jsonError(w, inbox.ErrItemNotFound.Error(), http.StatusNotFound)
		return
	}
	reset, err := svc.ResetName(r.Context(), source, id)
	if err != nil {
		inboxRenameError(w, err)
		return
	}
	if reset {
		s.auditFromRequest(r, "inbox_item_rename_reset", auditDetail("source", source, "item", id, "actor", requestUser(r)), "")
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, InboxRenameResetResponse{Reset: reset})
}

// inboxRenameError maps rename errors to response codes.
func inboxRenameError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, inbox.ErrItemNotFound):
		jsonError(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, inbox.ErrItemNameRequired),
		errors.Is(err, inbox.ErrItemNameTooLong),
		errors.Is(err, inbox.ErrItemNameInvalid):
		jsonError(w, err.Error(), http.StatusBadRequest)
	default:
		jsonError(w, "could not rename the item: "+err.Error(), http.StatusInternalServerError)
	}
}
