package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// Mail-action API (api_inbox_mail.go): per-identity read/flag/mailbox
// state, drafts, the honest Send refusal, and server-side search. Writes
// are owner/read-write like the other Inbox item writes; the route-level
// role gate is asserted in api_inbox_access_test.go.

func TestInboxMailStateAPI(t *testing.T) {
	s, _ := newInboxFolderTestServer(t)
	// Flag and mark read through the API, as a read-write user.
	rec := doFolderPost(s, "/api/inbox/mail/state", "read-write", "ana", map[string]any{
		"items": []map[string]string{{"source": "plaud", "item_id": "rec-1"}}, "read": true, "flagged": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("state = %d: %s", rec.Code, rec.Body.String())
	}
	resp := doGetInboxAs(s, "ana")
	var filed *int
	_ = filed
	for i := range resp.Items {
		if resp.Items[i].Source == "plaud" && resp.Items[i].ID == "rec-1" {
			if !resp.Items[i].Read || !resp.Items[i].Flagged {
				t.Fatalf("item state after write = %+v", resp.Items[i])
			}
			filed = &i
		}
	}
	if filed == nil {
		t.Fatal("plaud/rec-1 not listed")
	}
	// Trash and restore.
	if rec := doFolderPost(s, "/api/inbox/mail/state", "read-write", "ana", map[string]any{
		"items": []map[string]string{{"source": "plaud", "item_id": "rec-1"}}, "mailbox": "trash",
	}); rec.Code != http.StatusOK {
		t.Fatalf("trash = %d: %s", rec.Code, rec.Body.String())
	}
	resp = doGetInboxAs(s, "ana")
	for _, it := range resp.Items {
		if it.Source == "plaud" && it.ID == "rec-1" && it.Mailbox != "trash" {
			t.Fatalf("item mailbox = %q, want trash", it.Mailbox)
		}
	}
	// Another identity sees none of Ana's state.
	bole := doGetInboxAs(s, "bole")
	for _, it := range bole.Items {
		if it.Source == "plaud" && it.ID == "rec-1" && (it.Read || it.Flagged || it.Mailbox != "") {
			t.Fatalf("bole sees ana's mail state: %+v", it)
		}
	}
	// An unknown mailbox is refused, not silently treated as the Inbox.
	if rec := doFolderPost(s, "/api/inbox/mail/state", "read-write", "ana", map[string]any{
		"items": []map[string]string{{"source": "plaud", "item_id": "rec-1"}}, "mailbox": "circular-file",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown mailbox = %d, want 400", rec.Code)
	}
	// A state write with no field to set is refused.
	if rec := doFolderPost(s, "/api/inbox/mail/state", "read-write", "ana", map[string]any{
		"items": []map[string]string{{"source": "plaud", "item_id": "rec-1"}},
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty state write = %d, want 400", rec.Code)
	}
}

// Send is honest: with no outbound transport in the tree it answers 501,
// names the reason, and the draft is still there afterwards. It never
// fakes a sent message.
func TestInboxDraftSaveAndHonestSendRefusal(t *testing.T) {
	s, _ := newInboxFolderTestServer(t)
	var created InboxDraftResponse
	rec := doFolderPost(s, "/api/inbox/drafts", "read-write", "ana", map[string]string{"to": "bob@example.com", "subject": "Spec reply", "body": "words"})
	if rec.Code != http.StatusOK {
		t.Fatalf("save draft = %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Draft.ID == "" || created.Draft.Subject != "Spec reply" {
		t.Fatalf("draft = %+v", created.Draft)
	}
	// The listing carries the identity's drafts, and only theirs.
	resp := doGetInboxAs(s, "ana")
	if len(resp.Drafts) != 1 || resp.Drafts[0].ID != created.Draft.ID {
		t.Fatalf("drafts in listing = %+v", resp.Drafts)
	}
	if bole := doGetInboxAs(s, "bole"); len(bole.Drafts) != 0 {
		t.Fatalf("bole sees ana's drafts: %+v", bole.Drafts)
	}
	// Send refuses honestly and keeps the draft.
	sendRec := doFolderPost(s, "/api/inbox/drafts/"+created.Draft.ID+"/send", "read-write", "ana", map[string]string{})
	if sendRec.Code != http.StatusNotImplemented {
		t.Fatalf("send = %d: %s", sendRec.Code, sendRec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(sendRec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if msg, _ := body["error"].(string); msg == "" || !strings.Contains(msg, "outbound mail is not configured") {
		t.Fatalf("send error = %q, want the explicit not-configured refusal", msg)
	}
	resp = doGetInboxAs(s, "ana")
	if len(resp.Drafts) != 1 || resp.Drafts[0].ID != created.Draft.ID {
		t.Fatalf("draft after refused send = %+v, want it kept", resp.Drafts)
	}
	// A draft of another identity cannot be sent or deleted.
	if rec := doFolderPost(s, "/api/inbox/drafts/"+created.Draft.ID+"/send", "read-write", "bole", map[string]string{}); rec.Code != http.StatusNotFound {
		t.Fatalf("bole send = %d, want 404", rec.Code)
	}
	if rec := doFolderPost(s, "/api/inbox/drafts/"+created.Draft.ID+"/delete", "read-write", "ana", map[string]string{}); rec.Code != http.StatusOK {
		t.Fatalf("delete draft = %d: %s", rec.Code, rec.Body.String())
	}
	if resp = doGetInboxAs(s, "ana"); len(resp.Drafts) != 0 {
		t.Fatalf("drafts after delete = %+v", resp.Drafts)
	}
}

func TestInboxSearchAPI(t *testing.T) {
	s, _ := newInboxFolderTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/inbox/search?q=ship", nil)
	req.Header.Set("X-Hive-Role", "read-write")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("search = %d: %s", rec.Code, rec.Body.String())
	}
	var resp InboxSearchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Query != "ship" || len(resp.Items) != 1 || resp.Items[0].ID != "rec-1" {
		t.Fatalf("search = %+v", resp)
	}
	// An empty query is refused rather than returning everything.
	req = httptest.NewRequest(http.MethodGet, "/api/inbox/search?q=", nil)
	req.Header.Set("X-Hive-Role", "read-write")
	rec = httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty q = %d, want 400", rec.Code)
	}
	// Operators reach the server-side parser.
	req = httptest.NewRequest(http.MethodGet, "/api/inbox/search?q="+url.QueryEscape("subject:Voice inbox"), nil)
	req.Header.Set("X-Hive-Role", "read-write")
	rec = httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("operator search = %d: %s", rec.Code, rec.Body.String())
	}
	var op InboxSearchResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &op)
	if len(op.Items) != 1 || op.Items[0].ID != "rec-1" {
		t.Fatalf("operator search = %+v", op)
	}
}
