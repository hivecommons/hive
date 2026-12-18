package dashboard

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/inbox"
)

// Inbox mail actions (hivecommons/hive#24422), on top of the folder API:
// per-identity read/unread and flags, the Archive and Trash mailboxes, and
// server-side search. Writes take the same owner/read-write admission as
// the other Inbox item writes; a read-only viewer is refused everywhere
// (api_inbox_access_test.go). The Inbox is a reader and organizer: there
// is no compose or send surface.

// maxInboxMailStateItems bounds one bulk state write.
const maxInboxMailStateItems = 500

func (s *Server) registerInboxMailRoutes() {
	s.mux.HandleFunc("POST /api/inbox/mail/state", s.handleInboxMailState)
	s.mux.HandleFunc("GET /api/inbox/search", s.handleInboxSearch)
}

type inboxMailStateRequest struct {
	Items []struct {
		Source string `json:"source"`
		ItemID string `json:"item_id"`
	} `json:"items"`
	// Read, Flagged and Mailbox are applied when their pointer is set, so
	// a bulk write can change any subset.
	Read    *bool   `json:"read,omitempty"`
	Flagged *bool   `json:"flagged,omitempty"`
	Mailbox *string `json:"mailbox,omitempty"`
}

// InboxMailStateResponse is POST /api/inbox/mail/state.
type InboxMailStateResponse struct {
	Changed int `json:"changed"`
}

// handleInboxMailState (owner or read-write) sets per-identity mailbox
// state on items: read/unread, flags, and moves between the Inbox, Archive
// and Trash. Trash is a holding place: nothing is deleted, and the
// permanent delete stays delete.go's explicit path. Audited as
// inbox_mail_state.
func (s *Server) handleInboxMailState(w http.ResponseWriter, r *http.Request) {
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
	var req inboxMailStateRequest
	if err := decodeBody(r, &req); err != nil || len(req.Items) == 0 {
		jsonError(w, "items[] is required", http.StatusBadRequest)
		return
	}
	if len(req.Items) > maxInboxMailStateItems {
		jsonError(w, "too many items in one change (at most "+strconv.Itoa(maxInboxMailStateItems)+")", http.StatusBadRequest)
		return
	}
	if req.Read == nil && req.Flagged == nil && req.Mailbox == nil {
		jsonError(w, "read, flagged or mailbox is required", http.StatusBadRequest)
		return
	}
	user := requestUser(r)
	keys := make([]string, 0, len(req.Items))
	for _, it := range req.Items {
		if it.Source == "" || it.ItemID == "" {
			continue
		}
		keys = append(keys, inbox.Key(it.Source, it.ItemID))
	}
	// A body whose entries all decode to an empty item_id changes nothing.
	// Refusing it keeps a client/server field-name mismatch from looking
	// like a successful write: it used to answer 200 changed:0, so a wrong
	// wire shape ({"id": ...} instead of {"item_id": ...}) silently dropped
	// every write (#24826 follow-up).
	if len(keys) == 0 {
		jsonError(w, "items[] entries need source and item_id", http.StatusBadRequest)
		return
	}
	// A malformed mailbox is refused before visibility is consulted: the 400
	// depends only on the request body, so it confirms nothing about any item.
	mailbox := inbox.MailboxInbox
	if req.Mailbox != nil {
		mailbox = strings.TrimSpace(*req.Mailbox)
		if !inbox.ValidMailbox(mailbox) {
			jsonError(w, inbox.ErrMailboxUnknown.Error(), http.StatusBadRequest)
			return
		}
		if mailbox != inbox.MailboxInbox {
			if _, visible := s.inboxFolderVisibleToRequest(r, fs, mailbox); !visible {
				jsonError(w, "mailbox access required", http.StatusForbidden)
				return
			}
		}
	}
	// A state write to an item the caller cannot see answers like an unknown
	// item, so marking read or archiving never confirms a hidden item.
	visible := s.inboxVisibleKeys(r, svc)
	for _, key := range keys {
		if !visible[key] {
			jsonError(w, "unknown inbox item", http.StatusNotFound)
			return
		}
	}
	// Each optional field is applied only when present: dereferencing a
	// nil *bool here would panic, so no eager struct literal.
	if req.Read != nil {
		if err := fs.SetRead(user, keys, *req.Read); err != nil {
			jsonError(w, "mark read failed: "+err.Error(), http.StatusInternalServerError)
			return
		}
	}
	if req.Flagged != nil {
		if err := fs.SetFlagged(user, keys, *req.Flagged); err != nil {
			jsonError(w, "mark flagged failed: "+err.Error(), http.StatusInternalServerError)
			return
		}
	}
	if req.Mailbox != nil {
		if err := fs.SetMailbox(user, keys, mailbox); err != nil {
			s.inboxFolderWriteError(w, err)
			return
		}
	}
	kv := []string{"count", strconv.Itoa(len(keys)), "actor", user}
	if req.Read != nil {
		kv = append(kv, "read", strconv.FormatBool(*req.Read))
	}
	if req.Flagged != nil {
		kv = append(kv, "flagged", strconv.FormatBool(*req.Flagged))
	}
	if req.Mailbox != nil {
		kv = append(kv, "mailbox", *req.Mailbox)
	}
	s.auditFromRequest(r, "inbox_mail_state", auditDetail(kv...), "")
	jsonResponse(w, InboxMailStateResponse{Changed: len(keys)})
}

// InboxSearchResponse is GET /api/inbox/search.
type InboxSearchResponse struct {
	Query string       `json:"query"`
	Items []inbox.Item `json:"items"`
}

// handleInboxSearch (owner, merger or read-write, like the listing) runs
// the query on the hive so it spans every folder, not just the page the
// browser loaded. Trash is not searched.
func (s *Server) handleInboxSearch(w http.ResponseWriter, r *http.Request) {
	if !requireInboxAccess(w, r) {
		return
	}
	svc, ok := s.inboxService(w)
	if !ok {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		jsonError(w, "q is required", http.StatusBadRequest)
		return
	}
	items, err := svc.SearchVisible(r.Context(), requestUser(r), q, s.inboxViewer(r))
	if err != nil {
		jsonError(w, "search failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if api := s.deps.Knowledge; api != nil {
		for i := range items {
			items[i].FactSourceLayer = string(api.VaultSourceLayerForFile(items[i].FactPath))
		}
	}
	if items == nil {
		items = []inbox.Item{}
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, InboxSearchResponse{Query: q, Items: items})
}
