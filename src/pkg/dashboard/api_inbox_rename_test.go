package dashboard

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/inbox"
)

func inboxRenameBody(name string) map[string]any {
	return map[string]any{"source": "plaud", "item_id": "rec-1", "name": name}
}

// Rename is open to owner and read-write; read and anonymous get 403 and
// change nothing.
func TestInboxRenameRoleMatrix(t *testing.T) {
	s, deps := apiServer(t)
	deps.Inbox = newInboxTestService(t, config.InboxConfig{})
	for _, role := range []string{"", "read-only", "read"} {
		if rec := doShareRolePost(s, "/api/inbox/rename", role, inboxRenameBody("Board review")); rec.Code != http.StatusForbidden {
			t.Fatalf("role %q rename = %d, want 403: %s", role, rec.Code, rec.Body.String())
		}
		if rec := doShareRolePost(s, "/api/inbox/rename/reset", role, map[string]string{"source": "plaud", "item_id": "rec-1"}); rec.Code != http.StatusForbidden {
			t.Fatalf("role %q reset = %d, want 403", role, rec.Code)
		}
	}
	items, _ := deps.Inbox.Items(t.Context())
	if len(items) != 1 || items[0].DisplayName != "" {
		t.Fatalf("a refused rename changed the item: %+v", items)
	}
	for _, role := range []string{"read-write", "owner"} {
		rec := doShareRolePost(s, "/api/inbox/rename", role, inboxRenameBody("Board review"))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s rename = %d, want 200: %s", role, rec.Code, rec.Body.String())
		}
	}
}

// A rename is persisted: GET /api/inbox lists the new name, keeps the
// source's own title, and records who renamed the item. The audit log gets
// an inbox_item_rename entry.
func TestInboxRenamePersistedAndAudited(t *testing.T) {
	s, deps := apiServer(t)
	deps.Inbox = newInboxTestService(t, config.InboxConfig{})
	before := decodeInboxList(t, doGetInbox(s, "/api/inbox").Body.Bytes())
	if len(before.Items) != 1 || before.Items[0].Title == "" {
		t.Fatalf("fixture = %+v", before.Items)
	}
	originalTitle := before.Items[0].Title

	rec := doPost(s, "/api/inbox/rename", inboxRenameBody("  Board review  "))
	if rec.Code != http.StatusOK {
		t.Fatalf("rename = %d: %s", rec.Code, rec.Body.String())
	}
	var resp InboxRenameResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Rename.DisplayName != "Board review" || resp.Rename.Title != originalTitle || resp.Rename.ItemID != "rec-1" || resp.Rename.RenamedAt.IsZero() {
		t.Fatalf("response = %+v", resp.Rename)
	}

	after := decodeInboxList(t, doGetInbox(s, "/api/inbox").Body.Bytes())
	if len(after.Items) != 1 {
		t.Fatalf("after rename = %+v", after.Items)
	}
	item := after.Items[0]
	if item.DisplayName != "Board review" {
		t.Fatalf("display_name = %q, want the stored name", item.DisplayName)
	}
	if item.Title != originalTitle {
		t.Fatalf("title = %q, want the source title %q kept", item.Title, originalTitle)
	}
	if item.RenamedBy != resp.Rename.RenamedBy {
		t.Fatalf("listed renamed_by = %q, want the rename's %q", item.RenamedBy, resp.Rename.RenamedBy)
	}

	if s.audit != nil {
		found := false
		for _, e := range s.audit.Recent(50) {
			if e.Action == "inbox_item_rename" {
				found = true
			}
		}
		if !found {
			t.Error("no inbox_item_rename audit entry")
		}
	}

	// Reset drops the name; the source title is listed again.
	if rec := doPost(s, "/api/inbox/rename/reset", map[string]string{"source": "plaud", "item_id": "rec-1"}); rec.Code != http.StatusOK {
		t.Fatalf("reset = %d: %s", rec.Code, rec.Body.String())
	}
	reset := decodeInboxList(t, doGetInbox(s, "/api/inbox").Body.Bytes())
	if len(reset.Items) != 1 || reset.Items[0].DisplayName != "" || reset.Items[0].Title != originalTitle {
		t.Fatalf("after reset = %+v", reset.Items)
	}
}

// Validation: a blank name, one over the bound and one with a control
// character are 400s; an unknown item is a 404; a missing pair is a 400.
func TestInboxRenameValidation(t *testing.T) {
	s, deps := apiServer(t)
	deps.Inbox = newInboxTestService(t, config.InboxConfig{})
	cases := []struct {
		name string
		body map[string]any
		want int
	}{
		{"blank", inboxRenameBody("   "), http.StatusBadRequest},
		{"too long", inboxRenameBody(strings.Repeat("x", inbox.MaxItemNameRunes+1)), http.StatusBadRequest},
		{"control character", inboxRenameBody("line\nbreak"), http.StatusBadRequest},
		{"unknown item", map[string]any{"source": "plaud", "item_id": "rec-nope", "name": "x"}, http.StatusNotFound},
		{"missing item_id", map[string]any{"source": "plaud", "name": "x"}, http.StatusBadRequest},
	}
	for _, c := range cases {
		if rec := doPost(s, "/api/inbox/rename", c.body); rec.Code != c.want {
			t.Fatalf("%s: rename = %d, want %d: %s", c.name, rec.Code, c.want, rec.Body.String())
		}
	}
	items, _ := deps.Inbox.Items(t.Context())
	if len(items) != 1 || items[0].DisplayName != "" {
		t.Fatalf("a refused rename changed the item: %+v", items)
	}
	// The reset of an unknown item is a 404.
	if rec := doPost(s, "/api/inbox/rename/reset", map[string]string{"source": "plaud", "item_id": "rec-nope"}); rec.Code != http.StatusNotFound {
		t.Fatalf("reset of unknown item = %d, want 404", rec.Code)
	}
}
