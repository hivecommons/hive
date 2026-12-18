package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// Mail-action API (api_inbox_mail.go): per-identity read/flag/mailbox
// state and server-side search. Writes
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
	// A read-writer cannot move an item into an inaccessible Trash.
	trash := map[string]any{"items": []map[string]string{{"source": "plaud", "item_id": "rec-1"}}, "mailbox": "trash"}
	if rec := doFolderPost(s, "/api/inbox/mail/state", "read-write", "ana", trash); rec.Code != http.StatusForbidden {
		t.Fatalf("read-writer trash = %d: %s", rec.Code, rec.Body)
	}
	if !hasItem(doGetInboxAs(s, "ana"), "plaud", "rec-1") {
		t.Fatal("item disappeared after refused trash")
	}
	if rec := doFolderPost(s, "/api/inbox/mail/state", "owner", "ana", trash); rec.Code != http.StatusOK {
		t.Fatalf("owner trash = %d: %s", rec.Code, rec.Body)
	}
	resp = listAs(s, "owner", "ana")
	if !hasItem(resp, "plaud", "rec-1") {
		t.Fatal("owner cannot see trashed item")
	}
	for _, it := range resp.Items {
		if it.Source == "plaud" && it.ID == "rec-1" && it.Mailbox != "trash" {
			t.Fatalf("item mailbox = %q, want trash", it.Mailbox)
		}
	}
	trash["mailbox"] = ""
	if rec := doFolderPost(s, "/api/inbox/mail/state", "owner", "ana", trash); rec.Code != http.StatusOK {
		t.Fatalf("owner restore = %d: %s", rec.Code, rec.Body)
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

// The wire reference is {source, item_id}. A body that names the id as "id"
// decodes to an empty item_id for every entry; that used to answer
// 200 changed:0, so the dashboard showed a star that vanished on the next
// listing. It is refused now instead of looking like a saved write.
func TestInboxMailStateRefusesUnaddressableItems(t *testing.T) {
	s, _ := newInboxFolderTestServer(t)
	rec := doFolderPost(s, "/api/inbox/mail/state", "read-write", "ana", map[string]any{
		"items": []map[string]string{{"source": "plaud", "id": "rec-1"}}, "flagged": true,
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("short-id write = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	// Nothing was written, so the item is still unflagged.
	for _, it := range doGetInboxAs(s, "ana").Items {
		if it.Source == "plaud" && it.ID == "rec-1" && it.Flagged {
			t.Fatal("an unaddressable write flagged the item anyway")
		}
	}
	// An entry list with no usable reference is refused the same way.
	rec = doFolderPost(s, "/api/inbox/mail/state", "read-write", "ana", map[string]any{
		"items": []map[string]string{{"source": "", "item_id": ""}}, "flagged": true,
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty reference = %d, want 400", rec.Code)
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
