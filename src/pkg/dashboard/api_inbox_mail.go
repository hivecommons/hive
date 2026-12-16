package dashboard

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/inbox"
)

// Inbox mail actions (hivecommons/hive#24422), on top of the folder API:
// per-identity read/unread and flags, the Archive and Trash mailboxes, the
// composer's drafts, and server-side search. Writes take the same
// owner/read-write admission as the other Inbox item writes; a read-only
// viewer still reads state, folders and search results.
//
// Honesty on Send: this tree has no outbound mail transport (the email API
// is inbound email-in), so POST /api/inbox/drafts/{id}/send answers 501
// with an explicit "outbound mail is not configured on this hive" and keeps
// the draft. It never fakes a sent message. The transport itself is
// hivecommons/hive#24423.

// maxInboxMailStateItems bounds one bulk state write.
const maxInboxMailStateItems = 500

func (s *Server) registerInboxMailRoutes() {
	s.mux.HandleFunc("POST /api/inbox/mail/state", s.handleInboxMailState)
	s.mux.HandleFunc("GET /api/inbox/search", s.handleInboxSearch)
	s.mux.HandleFunc("POST /api/inbox/drafts", s.handleInboxDraftSave)
	s.mux.HandleFunc("POST /api/inbox/drafts/{id}/delete", s.handleInboxDraftDelete)
	s.mux.HandleFunc("POST /api/inbox/drafts/{id}/send", s.handleInboxDraftSend)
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
		if err := fs.SetMailbox(user, keys, strings.TrimSpace(*req.Mailbox)); err != nil {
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
	items, err := svc.Search(r.Context(), requestUser(r), q)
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

type inboxDraftRequest struct {
	ID        string `json:"id,omitempty"`
	To        string `json:"to,omitempty"`
	Subject   string `json:"subject,omitempty"`
	Body      string `json:"body,omitempty"`
	InReplyTo string `json:"in_reply_to,omitempty"`
}

// InboxDraftResponse is POST /api/inbox/drafts.
type InboxDraftResponse struct {
	Draft inbox.Draft `json:"draft"`
}

// handleInboxDraftSave (owner or read-write) creates or updates one draft
// of the requesting identity (an empty id is assigned one). Audited as
// inbox_draft_save.
func (s *Server) handleInboxDraftSave(w http.ResponseWriter, r *http.Request) {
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
	var req inboxDraftRequest
	if err := decodeBody(r, &req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	user := requestUser(r)
	d, err := fs.SaveDraft(user, inbox.Draft{ID: strings.TrimSpace(req.ID), To: req.To, Subject: req.Subject, Body: req.Body, InReplyTo: req.InReplyTo})
	if err != nil {
		s.inboxFolderWriteError(w, err)
		return
	}
	s.auditFromRequest(r, "inbox_draft_save", auditDetail("draft", d.ID, "actor", user, "in_reply_to", d.InReplyTo), "")
	jsonResponse(w, InboxDraftResponse{Draft: d})
}

// handleInboxDraftDelete (owner or read-write) removes one draft. Audited
// as inbox_draft_delete.
func (s *Server) handleInboxDraftDelete(w http.ResponseWriter, r *http.Request) {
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
	user, id := requestUser(r), strings.TrimSpace(r.PathValue("id"))
	if err := fs.DeleteDraft(user, id); err != nil {
		if errors.Is(err, inbox.ErrDraftNotFound) {
			jsonError(w, err.Error(), http.StatusNotFound)
			return
		}
		jsonError(w, "delete draft failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	s.auditFromRequest(r, "inbox_draft_delete", auditDetail("draft", id, "actor", user), "")
	jsonResponse(w, map[string]bool{"deleted": true})
}

// handleInboxDraftSend (owner or read-write) is the composer's Send, and it
// refuses honestly: this hive has no outbound mail transport, so it answers
// 501, keeps the draft and never records a sent message. The transport is
// hivecommons/hive#24423; until it exists the client shows the same
// refusal in the composer.
func (s *Server) handleInboxDraftSend(w http.ResponseWriter, r *http.Request) {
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
	user, id := requestUser(r), strings.TrimSpace(r.PathValue("id"))
	if _, found := fs.Draft(user, id); !found {
		jsonError(w, inbox.ErrDraftNotFound.Error(), http.StatusNotFound)
		return
	}
	s.auditFromRequest(r, "inbox_draft_send_refused", auditDetail("draft", id, "actor", user), "")
	jsonError(w, "outbound mail is not configured on this hive; the draft is kept (hivecommons/hive#24423)", http.StatusNotImplemented)
}
