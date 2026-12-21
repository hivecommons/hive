package dashboard

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/inbox"
)

// Folder API (api_inbox_folders.go): writes are owner/read-write like the
// other Inbox actions that change an item (a read-only viewer still sees
// folders and items in the listing), folder state is scoped to the
// requesting identity, and deleting a folder returns its items to the Inbox.

func newInboxFolderTestServer(t *testing.T) (*Server, *Dependencies) {
	t.Helper()
	s, deps := apiServer(t)
	deps.Config.Inbox = config.InboxConfig{Spek: config.InboxSpek{Repo: "myorg/rfcs"}}
	deps.Inbox = newInboxTestService(t, deps.Config.Inbox)
	deps.Inbox.EnableFolders(inbox.NewFolderStore(filepath.Join(t.TempDir(), "folders.json")))
	return s, deps
}

func doFolderPost(s *Server, path, role, user string, body any) *httptest.ResponseRecorder {
	var b bytes.Buffer
	_ = json.NewEncoder(&b).Encode(body)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, &b)
	req.Header.Set("Content-Type", "application/json")
	if role != "" {
		req.Header.Set("X-Hive-Role", role)
	}
	if role == "owner" {
		req.Header.Set(ownerRoleVerifiedHeader, "true")
	}
	if user != "" {
		req.Header.Set("X-Hive-User", user)
	}
	s.mux.ServeHTTP(rec, req)
	return rec
}

func doGetInboxAs(s *Server, user string) InboxListResponse {
	req := httptest.NewRequest(http.MethodGet, "/api/inbox", nil)
	req.Header.Set("X-Hive-Role", "read-write")
	if user != "" {
		req.Header.Set("X-Hive-User", user)
	}
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		panic(fmt.Sprintf("GET /api/inbox = %d: %s", rec.Code, rec.Body.String()))
	}
	var resp InboxListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		panic(err)
	}
	return resp
}

// Read-only roles are refused on every folder write; owner and read-write
// may write, the same admission the route and dismiss writes use.
func TestInboxFolderWritesRoleMatrix(t *testing.T) {
	s, _ := newInboxFolderTestServer(t)
	move := map[string]any{"items": []map[string]string{{"source": "plaud", "item_id": "rec-1"}}, "folder_id": ""}
	for _, role := range []string{"", "read-only", "read"} {
		if rec := doFolderPost(s, "/api/inbox/folders", role, "ana", map[string]string{"name": "Specs"}); rec.Code != http.StatusForbidden {
			t.Fatalf("role %q create = %d, want 403", role, rec.Code)
		}
		if rec := doFolderPost(s, "/api/inbox/folders/fld-1/rename", role, "ana", map[string]string{"name": "x"}); rec.Code != http.StatusForbidden {
			t.Fatalf("role %q rename = %d, want 403", role, rec.Code)
		}
		if rec := doFolderPost(s, "/api/inbox/folders/fld-1/delete", role, "ana", map[string]string{}); rec.Code != http.StatusForbidden {
			t.Fatalf("role %q delete = %d, want 403", role, rec.Code)
		}
		if rec := doFolderPost(s, "/api/inbox/folders/move", role, "ana", move); rec.Code != http.StatusForbidden {
			t.Fatalf("role %q move = %d, want 403", role, rec.Code)
		}
	}
	// Nothing was created by the refused writes.
	if resp := doGetInboxAs(s, "ana"); len(resp.Folders) != 0 {
		t.Fatalf("folders after refused writes = %v", resp.Folders)
	}
	if rec := doFolderPost(s, "/api/inbox/folders", "read-write", "ana", map[string]string{"name": "Specs"}); rec.Code != http.StatusCreated {
		t.Fatalf("read-write create = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doFolderPost(s, "/api/inbox/folders/move", "owner", "ana", move); rec.Code != http.StatusOK {
		t.Fatalf("owner move = %d: %s", rec.Code, rec.Body.String())
	}
}

// Folders are hive-scoped: another read-write identity sees the same folder
// and filing (subject to privacy), unlike the old per-identity store.
func TestInboxListFoldersSharedAcrossReadWriters(t *testing.T) {
	s, _ := newInboxFolderTestServer(t)
	var created InboxFolderResponse
	rec := doFolderPost(s, "/api/inbox/folders", "read-write", "ana", map[string]string{"name": "Specs"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if rec := doFolderPost(s, "/api/inbox/folders/move", "read-write", "ana", map[string]any{
		"items":     []map[string]string{{"source": "plaud", "item_id": "rec-1"}},
		"folder_id": created.Folder.ID,
	}); rec.Code != http.StatusOK {
		t.Fatalf("move = %d: %s", rec.Code, rec.Body.String())
	}

	ana := doGetInboxAs(s, "ana")
	if len(ana.Folders) != 1 || ana.Folders[0].ID != created.Folder.ID || ana.Folders[0].Name != "Specs" {
		t.Fatalf("ana's folders = %+v", ana.Folders)
	}
	var filed *inbox.Item
	for i := range ana.Items {
		if ana.Items[i].Source == "plaud" && ana.Items[i].ID == "rec-1" {
			filed = &ana.Items[i]
		}
	}
	if filed == nil {
		t.Fatal("plaud/rec-1 not listed")
	}
	if filed.FolderID != created.Folder.ID {
		t.Fatalf("item folder_id = %q, want %q", filed.FolderID, created.Folder.ID)
	}

	// Bole, another read-write identity on the same hive: the same folder and
	// filing, because folders are hive-scoped.
	bole := doGetInboxAs(s, "bole")
	if len(bole.Folders) != 1 || bole.Folders[0].ID != created.Folder.ID {
		t.Fatalf("bole's folders = %+v, want the shared folder", bole.Folders)
	}
	filedBole := false
	for _, it := range bole.Items {
		if it.Source == "plaud" && it.ID == "rec-1" {
			filedBole = true
			if it.FolderID != created.Folder.ID {
				t.Fatalf("bole's folder_id = %q, want %q", it.FolderID, created.Folder.ID)
			}
		}
	}
	if !filedBole {
		t.Fatal("bole does not see the shared item")
	}
}

// Deleting a folder through the API returns its items to the Inbox and
// deletes nothing: the items are still listed, now unfiled.
func TestInboxFolderDeleteReturnsItemsToInbox(t *testing.T) {
	s, _ := newInboxFolderTestServer(t)
	var created InboxFolderResponse
	rec := doFolderPost(s, "/api/inbox/folders", "read-write", "ana", map[string]string{"name": "Specs"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if rec := doFolderPost(s, "/api/inbox/folders/move", "read-write", "ana", map[string]any{
		"items":     []map[string]string{{"source": "plaud", "item_id": "rec-1"}},
		"folder_id": created.Folder.ID,
	}); rec.Code != http.StatusOK {
		t.Fatalf("move = %d: %s", rec.Code, rec.Body.String())
	}
	var del InboxFolderDeleteResponse
	rec = doFolderPost(s, "/api/inbox/folders/"+created.Folder.ID+"/delete", "owner", "ana", map[string]string{})
	if rec.Code != http.StatusOK {
		t.Fatalf("delete = %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &del); err != nil {
		t.Fatal(err)
	}
	if del.Returned != 1 {
		t.Fatalf("returned = %d, want 1", del.Returned)
	}
	resp := doGetInboxAs(s, "ana")
	if len(resp.Folders) != 0 {
		t.Fatalf("folders after delete = %+v", resp.Folders)
	}
	found := false
	for _, it := range resp.Items {
		if it.Source == "plaud" && it.ID == "rec-1" {
			found = true
			if it.FolderID != "" {
				t.Fatalf("item still filed after folder delete: %q", it.FolderID)
			}
		}
	}
	if !found {
		t.Fatal("the item was deleted with the folder; deleting a folder must only return its items to the Inbox")
	}
}

// GET /api/inbox?sort=oldest is the sequence of the newest-first total
// order reversed, every item dated; the default stays newest.
func TestInboxListSortOrders(t *testing.T) {
	s, _ := newInboxFolderTestServer(t)
	newest := doGetInboxAs(s, "ana")
	if newest.Sort != "newest" {
		t.Fatalf("default sort = %q", newest.Sort)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/inbox?sort=oldest", nil)
	req.Header.Set("X-Hive-Role", "read-write")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("sort=oldest = %d", rec.Code)
	}
	var oldest InboxListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &oldest); err != nil {
		t.Fatal(err)
	}
	if oldest.Sort != "oldest" {
		t.Fatalf("sort = %q", oldest.Sort)
	}
	if len(oldest.Items) != len(newest.Items) || len(newest.Items) == 0 {
		t.Fatalf("item counts differ: %d vs %d", len(oldest.Items), len(newest.Items))
	}
	// The dated items are the exact reverse; the undated tail (if any) is
	// last in both.
	dated := 0
	for dated < len(newest.Items) && !newest.Items[dated].RecordedAt.IsZero() {
		dated++
	}
	for i := 0; i < dated; i++ {
		a, b := newest.Items[i], oldest.Items[dated-1-i]
		if a.Source != b.Source || a.ID != b.ID {
			t.Fatalf("oldest is not the reverse of newest at %d: %s/%s vs %s/%s", i, a.Source, a.ID, b.Source, b.ID)
		}
	}
	for i := dated; i < len(newest.Items); i++ {
		if !oldest.Items[i].RecordedAt.IsZero() {
			t.Fatalf("undated items are not pinned last in the oldest order: %+v", oldest.Items)
		}
	}
}

// A fact whose source never provided a timestamp is dated by the hive's
// ingest time, never left undated: it carries a real date, marked as ingest so
// the dashboard labels it, and both sort orders use that same resolved date.
func TestInboxListDatesAnUndatedFactByIngestTime(t *testing.T) {
	s, deps := apiServer(t)
	deps.Config.Inbox = config.InboxConfig{Spek: config.InboxSpek{Repo: "myorg/rfcs"}}
	base := t.TempDir()
	dir := filepath.Join(base, "connectors", "personal")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	undatedFact := "---\ntitle: Renamed note\nsource: plaud\nconnector: plaud\nsource_id: rec-undated\nstatus: active\nattr_plaud_file_id: rec-undated\n---\n\n# Renamed note\n"
	for name, fact := range map[string]string{"plaud-plaud-rec-1.md": inboxTestFact, "plaud-plaud-rec-undated.md": undatedFact} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(fact), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	src := &inbox.FactSource{ConnectorsDir: filepath.Join(base, "connectors"), SourceType: "plaud"}
	svc := inbox.NewService(deps.Config.Inbox, inbox.NewStore(filepath.Join(base, "inbox.json")), []inbox.Source{src}, nil, nil)
	svc.Run = func(fn func()) { fn() }
	deps.Inbox = svc

	newest := doGetInboxAs(s, "ana")
	if len(newest.Items) != 2 {
		t.Fatalf("newest items = %+v", newest.Items)
	}
	newestPos := -1
	for i, it := range newest.Items {
		if it.RecordedAt.IsZero() {
			t.Fatalf("an item reached the list without a date: %+v", it)
		}
		if it.ID == "rec-undated" {
			newestPos = i
			if it.DateSource != inbox.DateSourceIngest {
				t.Fatalf("undated item = %+v, want an ingest date source", it)
			}
		}
	}
	if newestPos < 0 {
		t.Fatal("the fixture's undated fact was not listed")
	}
	req := httptest.NewRequest(http.MethodGet, "/api/inbox?sort=oldest", nil)
	req.Header.Set("X-Hive-Role", "read-write")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("sort=oldest = %d", rec.Code)
	}
	oldest := decodeInboxList(t, rec.Body.Bytes())
	if len(oldest.Items) != 2 {
		t.Fatalf("oldest items = %+v", oldest.Items)
	}
	// Oldest is the same resolved date reversed: the ingest-dated item holds
	// the mirrored position, and it is still dated in this order too.
	if oldest.Items[len(oldest.Items)-1-newestPos].ID != "rec-undated" {
		t.Fatalf("oldest items = %+v, want the ingest-dated item at the reverse of its newest position", oldest.Items)
	}
	for _, it := range oldest.Items {
		if it.RecordedAt.IsZero() {
			t.Fatalf("an item reached the oldest list without a date: %+v", it)
		}
	}
}

// The listing always carries the folders field once the folder store is
// enabled, even for an identity with no folders yet: the client keys the
// whole folder rail (including its New folder control) on this field being
// an array, so a fresh user with "folders": [] must still get the rail -
// otherwise there is no way to create the first folder.
func TestInboxListCarriesEmptyFoldersForFreshIdentity(t *testing.T) {
	s, _ := newInboxFolderTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/inbox", nil)
	req.Header.Set("X-Hive-Role", "read-write")
	req.Header.Set("X-Hive-User", "fresh-user")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d: %s", rec.Code, rec.Body.String())
	}
	var raw struct {
		Folders *[]inbox.Folder `json:"folders"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if raw.Folders == nil {
		t.Fatalf("folders field is absent for a fresh identity: %s", rec.Body.String())
	}
	if len(*raw.Folders) != 0 {
		t.Fatalf("folders = %v, want an empty list", *raw.Folders)
	}
}

// A duplicate folder name is refused with 409 and a clear message; the
// dialog shows it instead of failing silently.
func TestInboxFolderDuplicateNameRefused(t *testing.T) {
	s, _ := newInboxFolderTestServer(t)
	if rec := doFolderPost(s, "/api/inbox/folders", "read-write", "ana", map[string]string{"name": "Specs"}); rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body.String())
	}
	rec := doFolderPost(s, "/api/inbox/folders", "read-write", "ana", map[string]string{"name": "Specs"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate create = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "already exists") {
		t.Fatalf("duplicate create body = %s, want a clear message", rec.Body.String())
	}
}

// A move whose entries name the id as "id" instead of "item_id" decodes to
// empty references. It used to answer 200 moved:0; it is refused now so a
// client/server field-name mismatch cannot look like a completed move.
func TestInboxFolderMoveRefusesUnaddressableItems(t *testing.T) {
	s, _ := newInboxFolderTestServer(t)
	rec := doFolderPost(s, "/api/inbox/folders/move", "read-write", "ana", map[string]any{
		"items":     []map[string]string{{"source": "plaud", "id": "rec-1"}},
		"folder_id": "",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("short-id move = %d, want 400: %s", rec.Code, rec.Body.String())
	}
}
