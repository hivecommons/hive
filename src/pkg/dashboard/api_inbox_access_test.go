package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/inbox"
)

// Inbox access control: only owner (verified), merger and read-write may
// see ANY inbox data. Read-only, view-only and anonymous callers get 403 on
// every inbox route - the list included, which used to be open - and the
// refusal body carries no inbox data (no counts, item ids, titles or source
// names). A read-write viewer must not be locked out: a false deny is as
// bad as a leak.

// inboxRouteCase is one route every disallowed role must be refused on.
type inboxRouteCase struct {
	method string
	path   string
	body   string
}

func inboxRouteCases() []inboxRouteCase {
	return []inboxRouteCase{
		{http.MethodGet, "/api/inbox", ""},
		{http.MethodGet, "/api/inbox/settings", ""},
		{http.MethodGet, "/api/inbox/plaud/rec-1/content", ""},
		{http.MethodGet, "/api/inbox/plaud/rec-1/audio", ""},
		{http.MethodGet, "/api/inbox/plaud/rec-1/audio/stream", ""},
		{http.MethodGet, "/api/inbox/transcriptions", ""},
		{http.MethodGet, "/api/inbox/search?q=ship", ""},
		{http.MethodGet, "/api/inbox/email/recent", ""},
		{http.MethodPost, "/api/inbox/route", `{"source":"plaud","item_id":"rec-1","destination":"dismiss"}`},
		{http.MethodPost, "/api/inbox/dismiss", `{"items":[{"source":"plaud","item_id":"rec-1"}]}`},
		{http.MethodPost, "/api/inbox/complete", `{"source":"plaud","item_id":"rec-1","url":"https://github.com/o/r/issues/1"}`},
		{http.MethodPost, "/api/inbox/delete", `{"items":[{"source":"plaud","item_id":"rec-1"}]}`},
		{http.MethodPost, "/api/inbox/rename", `{"source":"plaud","item_id":"rec-1","name":"Board review"}`},
		{http.MethodPost, "/api/inbox/rename/reset", `{"source":"plaud","item_id":"rec-1"}`},
		{http.MethodPost, "/api/inbox/folders", `{"name":"Specs"}`},
		{http.MethodPost, "/api/inbox/folders/fld-1/rename", `{"name":"x"}`},
		{http.MethodPost, "/api/inbox/folders/fld-1/delete", `{}`},
		{http.MethodPost, "/api/inbox/folders/move", `{"items":[{"source":"plaud","item_id":"rec-1"}],"folder_id":""}`},
		{http.MethodPost, "/api/inbox/mail/state", `{"items":[{"source":"plaud","item_id":"rec-1"}],"read":true}`},
		{http.MethodPost, "/api/inbox/plaud/rec-1/transcribe", `{}`},
		{http.MethodPost, "/api/inbox/privacy/item", `{"source":"plaud","item_id":"rec-1","private":true}`},
		{http.MethodPost, "/api/inbox/privacy/folder", `{"folder_id":"inbox","private":true}`},
	}
}

func doInboxRoute(s *Server, method, path, body, role string, verified bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if role != "" {
		req.Header.Set("X-Hive-Role", role)
	}
	if verified {
		req.Header.Set(ownerRoleVerifiedHeader, "true")
	}
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	return rec
}

func newInboxAccessTestServer(t *testing.T) *Server {
	t.Helper()
	s, deps := apiServer(t)
	deps.Config.Inbox = config.InboxConfig{Spek: config.InboxSpek{Repo: "myorg/rfcs"}}
	deps.Inbox = newInboxTestService(t, deps.Config.Inbox)
	deps.Inbox.EnableFolders(inbox.NewFolderStore(filepath.Join(t.TempDir(), "folders.json")))
	return s
}

// Every inbox route refuses read-only, view-only (unknown) and anonymous
// callers with 403, and the body leaks nothing.
func TestInboxAccessRefusesReadOnlyOnEveryRoute(t *testing.T) {
	s := newInboxAccessTestServer(t)
	for _, role := range []string{"read", "read-only", "view-only", ""} {
		for _, c := range inboxRouteCases() {
			rec := doInboxRoute(s, c.method, c.path, c.body, role, false)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("role %q %s %s = %d, want 403", role, c.method, c.path, rec.Code)
			}
			var body map[string]any
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			for _, leak := range []string{"items", "unprocessed", "sources", "folders", "settings"} {
				if _, ok := body[leak]; ok {
					t.Fatalf("role %q %s %s body leaks %q: %s", role, c.method, c.path, leak, rec.Body.String())
				}
			}
			// The one field a refusal may carry is the fixed error sentence.
			if msg, _ := body["error"].(string); msg != "owner or read-write access required" {
				t.Fatalf("role %q %s %s error = %q, want the fixed refusal", role, c.method, c.path, msg)
			}
		}
	}
	// An unverified owner header is not trusted either.
	for _, c := range inboxRouteCases() {
		if rec := doInboxRoute(s, c.method, c.path, c.body, "owner", false); rec.Code != http.StatusForbidden {
			t.Fatalf("unverified owner %s %s = %d, want 403", c.method, c.path, rec.Code)
		}
	}
}

// Read-write, merger and verified owner still get the list and content: the
// gate must not false-deny.
func TestInboxAccessAdmitsReadWriteMergerOwner(t *testing.T) {
	s := newInboxAccessTestServer(t)
	for _, c := range []struct {
		role     string
		verified bool
	}{{"read-write", false}, {"merger", false}, {"owner", true}} {
		rec := doInboxRoute(s, http.MethodGet, "/api/inbox", "", c.role, c.verified)
		if rec.Code != http.StatusOK {
			t.Fatalf("role %q list = %d: %s", c.role, rec.Code, rec.Body.String())
		}
		var resp InboxListResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if len(resp.Items) == 0 {
			t.Fatalf("role %q list is empty; the item must still be there", c.role)
		}
		rec = doInboxRoute(s, http.MethodGet, "/api/inbox/plaud/rec-1/content", "", c.role, c.verified)
		if rec.Code != http.StatusOK {
			t.Fatalf("role %q content = %d: %s", c.role, rec.Code, rec.Body.String())
		}
		rec = doInboxRoute(s, http.MethodGet, "/api/inbox/search?q=ship", "", c.role, c.verified)
		if rec.Code != http.StatusOK {
			t.Fatalf("role %q search = %d: %s", c.role, rec.Code, rec.Body.String())
		}
	}
}
