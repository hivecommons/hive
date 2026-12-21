package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/inbox"
	"github.com/hivecommons/hive/pkg/knowledge"
)

// Inbox privacy: default visibility (owner and read-write; Archive and Trash
// owner-only), per-item and per-folder private access lists, and the same
// enforcement on the list, item, content, audio, search and counts.

func newInboxPrivacyTestServer(t *testing.T) *Server {
	t.Helper()
	s, deps := apiServer(t)
	deps.Config.Inbox = config.InboxConfig{Spek: config.InboxSpek{Repo: "myorg/rfcs"}}
	deps.Config.Dashboard.AuthorizedUsers = []string{"ana:owner", "bole:read-write", "cyd:read-write"}
	deps.Inbox = newInboxTestService(t, deps.Config.Inbox)
	deps.Inbox.EnableFolders(inbox.NewFolderStore(filepath.Join(t.TempDir(), "folders.json")))
	return s
}

func inboxReq(s *Server, method, path string, body any, role, user string) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hive-Role", role)
	req.Header.Set("X-Hive-User", user)
	if role == config.RoleOwner {
		req.Header.Set(ownerRoleVerifiedHeader, "true")
	}
	s.mux.ServeHTTP(rec, req)
	return rec
}

func listAs(s *Server, role, user string) InboxListResponse {
	rec := inboxReq(s, http.MethodGet, "/api/inbox", nil, role, user)
	if rec.Code != http.StatusOK {
		panic("GET /api/inbox = " + rec.Body.String())
	}
	var resp InboxListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		panic(err)
	}
	return resp
}

func hasItem(resp InboxListResponse, source, id string) bool {
	for _, it := range resp.Items {
		if it.Source == source && it.ID == id {
			return true
		}
	}
	return false
}

func hasFolder(resp InboxListResponse, id string) bool {
	for _, f := range resp.Folders {
		if f.ID == id {
			return true
		}
	}
	return false
}

func hasSystemFolder(resp InboxListResponse, id string) bool {
	for _, f := range resp.SystemFolders {
		if f.ID == id {
			return true
		}
	}
	return false
}

// A normal item is visible to the owner and to a read-write identity.
func TestInboxPrivacyNormalItemVisibleToOwnerAndReadWrite(t *testing.T) {
	s := newInboxPrivacyTestServer(t)
	if !hasItem(listAs(s, config.RoleOwner, "ana"), "plaud", "rec-1") {
		t.Fatal("owner does not see the normal item")
	}
	if !hasItem(listAs(s, config.RoleReadWrite, "bole"), "plaud", "rec-1") {
		t.Fatal("read-write does not see the normal item")
	}
}

// A private item is hidden from a read-writer who is not listed, and from
// every surface, not just the list.
func TestInboxPrivacyPrivateItemHiddenFromUnlisted(t *testing.T) {
	s := newInboxPrivacyTestServer(t)
	rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/item", map[string]any{
		"source": "plaud", "item_id": "rec-1", "private": true, "access": []string{"ana"},
	}, config.RoleOwner, "ana")
	if rec.Code != http.StatusOK {
		t.Fatalf("set private = %d: %s", rec.Code, rec.Body.String())
	}

	bole := listAs(s, config.RoleReadWrite, "bole")
	if hasItem(bole, "plaud", "rec-1") {
		t.Fatal("unlisted read-writer sees the private item in the list")
	}
	if bole.Unprocessed != 0 {
		t.Fatalf("unprocessed = %d for a hidden private item, want 0", bole.Unprocessed)
	}
	for _, path := range []string{
		"/api/inbox/plaud/rec-1/content",
		"/api/inbox/plaud/rec-1/audio",
	} {
		if rec := inboxReq(s, http.MethodGet, path, nil, config.RoleReadWrite, "bole"); rec.Code != http.StatusNotFound {
			t.Fatalf("%s = %d, want 404 for a hidden item", path, rec.Code)
		}
	}
	rec = inboxReq(s, http.MethodGet, "/api/inbox/search?q=ship", nil, config.RoleReadWrite, "bole")
	if rec.Code != http.StatusOK {
		t.Fatalf("search = %d", rec.Code)
	}
	var sr InboxSearchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &sr); err != nil {
		t.Fatal(err)
	}
	if len(sr.Items) != 0 {
		t.Fatalf("search returned %d items for a hidden private item, want 0", len(sr.Items))
	}

	// The owner, listed, still sees it.
	if !hasItem(listAs(s, config.RoleOwner, "ana"), "plaud", "rec-1") {
		t.Fatal("listed owner does not see the private item")
	}
}

// A private item is visible to a listed identity.
func TestInboxPrivacyPrivateItemVisibleToListed(t *testing.T) {
	s := newInboxPrivacyTestServer(t)
	rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/item", map[string]any{
		"source": "plaud", "item_id": "rec-1", "private": true, "access": []string{"bole"},
	}, config.RoleOwner, "ana")
	if rec.Code != http.StatusOK {
		t.Fatalf("set private = %d: %s", rec.Code, rec.Body.String())
	}
	if !hasItem(listAs(s, config.RoleReadWrite, "bole"), "plaud", "rec-1") {
		t.Fatal("listed read-writer does not see the private item")
	}
	if hasItem(listAs(s, config.RoleReadWrite, "cyd"), "plaud", "rec-1") {
		t.Fatal("unlisted read-writer sees the private item")
	}
}

// The access list is intersected with live hive access: a listed identity
// that lost hive access stops seeing the item.
func TestInboxPrivacyAccessIntersectsLiveHiveAccess(t *testing.T) {
	s, deps := apiServer(t)
	deps.Config.Inbox = config.InboxConfig{Spek: config.InboxSpek{Repo: "myorg/rfcs"}}
	deps.Config.Dashboard.AuthorizedUsers = []string{"ana:owner", "bole:read-write"}
	deps.Inbox = newInboxTestService(t, deps.Config.Inbox)
	deps.Inbox.EnableFolders(inbox.NewFolderStore(filepath.Join(t.TempDir(), "folders.json")))

	if rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/item", map[string]any{
		"source": "plaud", "item_id": "rec-1", "private": true, "access": []string{"bole"},
	}, config.RoleOwner, "ana"); rec.Code != http.StatusOK {
		t.Fatalf("set private = %d: %s", rec.Code, rec.Body.String())
	}
	if !hasItem(listAs(s, config.RoleReadWrite, "bole"), "plaud", "rec-1") {
		t.Fatal("listed read-writer with live access does not see the item")
	}
	// Bole loses read-write in the hive's access list.
	deps.Config.Dashboard.AuthorizedUsers = []string{"ana:owner", "bole:read"}
	if hasItem(listAs(s, config.RoleReadWrite, "bole"), "plaud", "rec-1") {
		t.Fatal("a listed identity that lost hive access still sees the private item")
	}
}

// Folder defaults: a read-writer sees the Inbox and no Archive or Trash; an
// owner sees all three.
func TestInboxPrivacySystemFolderDefaults(t *testing.T) {
	s := newInboxPrivacyTestServer(t)
	bole := listAs(s, config.RoleReadWrite, "bole")
	if !hasSystemFolder(bole, inbox.FolderIDRoot) {
		t.Fatal("read-writer cannot see the Inbox root")
	}
	if hasSystemFolder(bole, inbox.FolderIDArchive) || hasSystemFolder(bole, inbox.FolderIDTrash) {
		t.Fatal("read-writer sees Archive or Trash, want owner-only")
	}
	owner := listAs(s, config.RoleOwner, "ana")
	for _, id := range []string{inbox.FolderIDRoot, inbox.FolderIDArchive, inbox.FolderIDTrash} {
		if !hasSystemFolder(owner, id) {
			t.Fatalf("owner cannot see system folder %q", id)
		}
	}
}

// A private Archive is visible to a listed read-writer and not an unlisted
// one, even though the default is owner-only.
func TestInboxPrivacyPrivateArchive(t *testing.T) {
	s := newInboxPrivacyTestServer(t)
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/folder", map[string]any{
		"folder_id": "archive", "private": true, "access": []string{"bole"},
	}, config.RoleOwner, "ana"); rec.Code != http.StatusOK {
		t.Fatalf("set archive private = %d: %s", rec.Code, rec.Body.String())
	}
	if !hasSystemFolder(listAs(s, config.RoleReadWrite, "bole"), inbox.FolderIDArchive) {
		t.Fatal("listed read-writer does not see the private Archive")
	}
	if hasSystemFolder(listAs(s, config.RoleReadWrite, "cyd"), inbox.FolderIDArchive) {
		t.Fatal("unlisted read-writer sees the private Archive")
	}
	move := map[string]any{"items": []map[string]string{{"source": "plaud", "item_id": "rec-1"}}, "mailbox": "archive"}
	for _, tc := range []struct {
		user string
		want int
	}{{"cyd", http.StatusForbidden}, {"bole", http.StatusOK}} {
		if rec := inboxReq(s, http.MethodPost, "/api/inbox/mail/state", move, config.RoleReadWrite, tc.user); rec.Code != tc.want {
			t.Fatalf("%s archive = %d, want %d", tc.user, rec.Code, tc.want)
		}
		if !hasItem(listAs(s, config.RoleReadWrite, tc.user), "plaud", "rec-1") {
			t.Fatalf("%s lost access to the item", tc.user)
		}
	}
}

// A custom folder defaults to owner plus read-writer, and a private one is
// hidden from an unlisted read-writer and shown to a listed one.
func TestInboxPrivacyCustomFolder(t *testing.T) {
	s := newInboxPrivacyTestServer(t)
	rec := inboxReq(s, http.MethodPost, "/api/inbox/folders", map[string]string{"name": "Specs"}, config.RoleReadWrite, "ana")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body.String())
	}
	var created InboxFolderResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if !hasFolder(listAs(s, config.RoleReadWrite, "bole"), created.Folder.ID) {
		t.Fatal("read-writer does not see the normal custom folder")
	}
	// Make it private for ana only: bole no longer sees it.
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/folder", map[string]any{
		"folder_id": created.Folder.ID, "private": true, "access": []string{"ana"},
	}, config.RoleOwner, "ana"); rec.Code != http.StatusOK {
		t.Fatalf("set folder private = %d: %s", rec.Code, rec.Body.String())
	}
	if hasFolder(listAs(s, config.RoleReadWrite, "bole"), created.Folder.ID) {
		t.Fatal("unlisted read-writer sees the private custom folder")
	}
	if !hasFolder(listAs(s, config.RoleOwner, "ana"), created.Folder.ID) {
		t.Fatal("listed owner does not see the private custom folder")
	}
	// Folder lifecycle is owner-only: a read-writer, listed or not, cannot
	// rename or delete the folder and cannot change its privacy.
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/folders/"+created.Folder.ID+"/rename", map[string]string{"name": "x"}, config.RoleReadWrite, "bole"); rec.Code != http.StatusForbidden {
		t.Fatalf("rename by a read-writer = %d, want 403", rec.Code)
	}
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/folders/"+created.Folder.ID+"/delete", map[string]string{}, config.RoleReadWrite, "bole"); rec.Code != http.StatusForbidden {
		t.Fatalf("delete by a read-writer = %d, want 403", rec.Code)
	}
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/folder", map[string]any{
		"folder_id": created.Folder.ID, "private": false, "access": []string{},
	}, config.RoleReadWrite, "bole"); rec.Code != http.StatusForbidden {
		t.Fatalf("privacy change by a read-writer = %d, want 403", rec.Code)
	}
}

// A private Inbox root hides every item and leaves a caller with no visible
// folder in the defined empty state, leaking no folder name.
func TestInboxPrivacyPrivateRootEmptyState(t *testing.T) {
	s := newInboxPrivacyTestServer(t)
	// Move the item into Archive so the Inbox itself has no items to show.
	// (A private root must still hide the item list and the rail.)
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/folder", map[string]any{
		"folder_id": "inbox", "private": true, "access": []string{"ana"},
	}, config.RoleOwner, "ana"); rec.Code != http.StatusOK {
		t.Fatalf("set root private = %d: %s", rec.Code, rec.Body.String())
	}
	bole := listAs(s, config.RoleReadWrite, "bole")
	if len(bole.Items) != 0 || len(bole.Folders) != 0 || len(bole.SystemFolders) != 0 {
		t.Fatalf("unlisted read-writer sees data under a private root: %+v", bole)
	}
	if !bole.EmptyState {
		t.Fatal("empty_state is not set when nothing is visible")
	}
	// A listed identity sees the root again.
	if !hasSystemFolder(listAs(s, config.RoleOwner, "ana"), inbox.FolderIDRoot) {
		t.Fatal("listed owner does not see the private root")
	}
}

// Every privacy change is audited with who set it and the resulting list.
func TestInboxPrivacyIsAudited(t *testing.T) {
	s := newInboxPrivacyTestServer(t)
	before := time.Now().Add(-time.Second)
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/item", map[string]any{
		"source": "plaud", "item_id": "rec-1", "private": true, "access": []string{"ana", "bole"},
	}, config.RoleOwner, "ana"); rec.Code != http.StatusOK {
		t.Fatalf("set private = %d: %s", rec.Code, rec.Body.String())
	}
	rows := s.audit.RecentWithPrefixSince(before, "inbox_item_privacy")
	if len(rows) != 1 {
		t.Fatalf("inbox_item_privacy audit rows = %d, want 1: %+v", len(rows), rows)
	}
	row := rows[0]
	if row.User != "ana" || !bytes.Contains([]byte(row.Detail), []byte("private=true")) || !bytes.Contains([]byte(row.Detail), []byte("ana,bole")) {
		t.Fatalf("audit row = %+v, want actor ana and the resulting access list", row)
	}
}

// Moving an item into a folder the caller cannot see is refused, and a
// private item cannot be moved by an identity that cannot see it.
func TestInboxPrivacyMoveDoesNotReveal(t *testing.T) {
	s := newInboxPrivacyTestServer(t)
	// Private folder for ana only.
	rec := inboxReq(s, http.MethodPost, "/api/inbox/folders", map[string]string{"name": "Secret"}, config.RoleReadWrite, "ana")
	var created InboxFolderResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/folder", map[string]any{
		"folder_id": created.Folder.ID, "private": true, "access": []string{"ana"},
	}, config.RoleOwner, "ana"); rec.Code != http.StatusOK {
		t.Fatalf("folder private = %d", rec.Code)
	}
	move := map[string]any{"items": []map[string]string{{"source": "plaud", "item_id": "rec-1"}}, "folder_id": created.Folder.ID}
	hidden := inboxReq(s, http.MethodPost, "/api/inbox/folders/move", move, config.RoleReadWrite, "bole")
	move["folder_id"] = "fld-unknown"
	missing := inboxReq(s, http.MethodPost, "/api/inbox/folders/move", move, config.RoleReadWrite, "bole")
	if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
		t.Fatalf("hidden move = %d %s; unknown move = %d %s", hidden.Code, hidden.Body, missing.Code, missing.Body)
	}
	for _, want := range []int{http.StatusCreated, http.StatusConflict} {
		if rec := inboxReq(s, http.MethodPost, "/api/inbox/folders", map[string]string{"name": "Secret"}, config.RoleReadWrite, "bole"); rec.Code != want {
			t.Fatalf("create using hidden name = %d, want %d: %s", rec.Code, want, rec.Body)
		}
	}
	// A private item hidden from bole cannot be moved by bole either.
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/item", map[string]any{
		"source": "plaud", "item_id": "rec-1", "private": true, "access": []string{"ana"},
	}, config.RoleOwner, "ana"); rec.Code != http.StatusOK {
		t.Fatalf("item private = %d", rec.Code)
	}
	toInbox := map[string]any{"items": []map[string]string{{"source": "plaud", "item_id": "rec-1"}}, "folder_id": ""}
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/folders/move", toInbox, config.RoleReadWrite, "bole"); rec.Code != http.StatusNotFound {
		t.Fatalf("move of a hidden item = %d, want 404", rec.Code)
	}
}

// A listed non-owner cannot dissolve a private folder into the public root,
// and the delete response never counts memberships the caller cannot see.
func TestInboxPrivacyListedNonOwnerCannotDissolvePrivateFolder(t *testing.T) {
	s := newInboxPrivacyTestServer(t)
	rec := inboxReq(s, http.MethodPost, "/api/inbox/folders", map[string]string{"name": "Secret"}, config.RoleReadWrite, "ana")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body.String())
	}
	var created InboxFolderResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	// File a visible item so the move-out below starts from the folder.
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/folders/move", map[string]any{
		"items": []map[string]string{{"source": "plaud", "item_id": "rec-1"}}, "folder_id": created.Folder.ID,
	}, config.RoleOwner, "ana"); rec.Code != http.StatusOK {
		t.Fatalf("move in = %d: %s", rec.Code, rec.Body.String())
	}
	// Bole is listed on the private folder.
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/folder", map[string]any{
		"folder_id": created.Folder.ID, "private": true, "access": []string{"ana", "bole"},
	}, config.RoleOwner, "ana"); rec.Code != http.StatusOK {
		t.Fatalf("set private = %d: %s", rec.Code, rec.Body.String())
	}
	if !hasFolder(listAs(s, config.RoleReadWrite, "bole"), created.Folder.ID) {
		t.Fatal("listed read-writer does not see the private folder")
	}
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/folders/"+created.Folder.ID+"/delete", map[string]string{}, config.RoleReadWrite, "bole"); rec.Code != http.StatusForbidden {
		t.Fatalf("listed read-writer delete = %d, want 403", rec.Code)
	}
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/folders/"+created.Folder.ID+"/rename", map[string]string{"name": "Renamed"}, config.RoleReadWrite, "bole"); rec.Code != http.StatusForbidden {
		t.Fatalf("listed read-writer rename = %d, want 403", rec.Code)
	}
	moveOut := map[string]any{"items": []map[string]string{{"source": "plaud", "item_id": "rec-1"}}, "folder_id": ""}
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/folders/move", moveOut, config.RoleReadWrite, "bole"); rec.Code != http.StatusForbidden {
		t.Fatalf("listed read-writer move out = %d, want 403", rec.Code)
	}
	if !hasFolder(listAs(s, config.RoleReadWrite, "bole"), created.Folder.ID) {
		t.Fatal("the private folder was dissolved by a listed non-owner")
	}
}

// Access people use the same roleless default rule as config.AuthorizedRole:
// only the first allowlist entry defaults to owner.
func TestInboxPrivacyAccessPeopleRolelessDefault(t *testing.T) {
	s, deps := apiServer(t)
	deps.Config.Dashboard.AuthorizedUsers = []string{"alice", "bob", "cyd:read-write"}
	got := map[string]string{}
	for _, p := range s.inboxAccessPeople() {
		got[p.Identity] = p.Role
	}
	if got["alice"] != config.RoleOwner {
		t.Errorf("first roleless entry = %q, want owner", got["alice"])
	}
	if _, ok := got["bob"]; ok {
		t.Errorf("second roleless entry is offered as eligible, want read and excluded: %+v", got)
	}
	if got["cyd"] != config.RoleReadWrite {
		t.Errorf("explicit read-write = %q", got["cyd"])
	}
}

// The transcription progress poll never names an item the caller cannot see.
func TestInboxPrivacyTranscriptionsFilterHidden(t *testing.T) {
	s, svc, _, _ := newTranscribeTestServer(t, config.InboxTranscription{Enabled: true, ConsentAcknowledged: true})
	s.deps.Config.Dashboard.AuthorizedUsers = []string{"ana:owner", "bole:read-write"}
	fs := inbox.NewFolderStore("")
	svc.EnableFolders(fs)
	var runs []func()
	svc.Run = func(fn func()) { runs = append(runs, fn) }
	defer func() {
		for _, run := range runs {
			run()
		}
	}()
	items, err := svc.Items(t.Context())
	if err != nil || len(items) != 2 {
		t.Fatalf("list items = %+v, %v", items, err)
	}
	for _, it := range items {
		if st, err := svc.Transcribe(t.Context(), it, inbox.TranscribeOptions{}); err != nil || st.Status != inbox.TranscriptionQueued {
			t.Fatalf("queue %s: %+v, %v", it.ID, st, err)
		}
	}
	if err := fs.Privacy.SetItemPrivacy(inbox.Key("plaud", "rec-2"), inbox.Privacy{Private: true, Access: []string{"ana"}}); err != nil {
		t.Fatal(err)
	}
	rec := inboxReq(s, http.MethodGet, "/api/inbox/transcriptions", nil, config.RoleReadWrite, "bole")
	var got InboxTranscriptionsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK || len(got.Active) != 1 || got.Active[0].ID != "rec-1" {
		t.Fatalf("transcription poll = %d %s, want only rec-1", rec.Code, rec.Body)
	}
}

// Deleting a visible folder counts only memberships the caller can see.
func TestInboxPrivacyFolderDeleteCountHidesPrivateItems(t *testing.T) {
	s := newInboxPrivacyTestServer(t)
	rec := inboxReq(s, http.MethodPost, "/api/inbox/folders", map[string]string{"name": "Mixed"}, config.RoleReadWrite, "ana")
	var created InboxFolderResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	move := map[string]any{"items": []map[string]string{{"source": "plaud", "item_id": "rec-1"}}, "folder_id": created.Folder.ID}
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/folders/move", move, config.RoleOwner, "ana"); rec.Code != http.StatusOK {
		t.Fatalf("move = %d: %s", rec.Code, rec.Body.String())
	}
	// The item is private to bole; owner ana is not listed, so it is hidden
	// and the folder's visible membership count is zero.
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/item", map[string]any{
		"source": "plaud", "item_id": "rec-1", "private": true, "access": []string{"bole"},
	}, config.RoleOwner, "ana"); rec.Code != http.StatusOK {
		t.Fatalf("item private = %d", rec.Code)
	}
	rec = inboxReq(s, http.MethodPost, "/api/inbox/folders/"+created.Folder.ID+"/delete", map[string]string{}, config.RoleOwner, "ana")
	if rec.Code != http.StatusOK {
		t.Fatalf("delete = %d: %s", rec.Code, rec.Body.String())
	}
	var del InboxFolderDeleteResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &del)
	if del.Returned != 0 {
		t.Fatalf("returned = %d, want 0 visible memberships", del.Returned)
	}
}

type inboxPrivacySource struct {
	inboxAudioSource
	err error
}

func (*inboxPrivacySource) Type() string { return "broken" }

func (s *inboxPrivacySource) List(context.Context) ([]inbox.Item, error) { return nil, s.err }

func TestInboxPrivacyKnowledgeFailsClosedOnReadError(t *testing.T) {
	s, deps := apiServer(t)
	api := knowledge.NewKnowledgeAPI(nil, knowledge.KnowledgeConfig{Enabled: true}, s.logger)
	dir := t.TempDir()
	writeVaultFact(t, dir, "unrelated", "Unrelated")
	if err := api.ConnectVault(dir, "privacy test"); err != nil {
		t.Fatal(err)
	}
	deps.Knowledge = api
	src := &inboxAudioSource{items: []inbox.Item{{Source: "plaud", ID: "rec-1"}}}
	other := &inboxPrivacySource{}
	deps.Inbox = inbox.NewService(config.InboxConfig{Sources: []string{"plaud", "broken"}}, inbox.NewStore(""), []inbox.Source{src, other}, nil, nil)
	for _, want := range []int{1, 0} {
		rec := inboxReq(s, http.MethodGet, "/api/knowledge", nil, config.RoleReadWrite, "bole")
		var got struct{ Facts []knowledge.Fact }
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK || len(got.Facts) != want {
			t.Fatalf("knowledge = %d %s, want %d facts", rec.Code, rec.Body, want)
		}
		other.err = errors.New("connector unavailable")
	}
}

// Item privacy is owner-only: a listed read-writer cannot hide an item from
// the owner through the sibling endpoint.
func TestInboxPrivacyItemPrivacyOwnerOnly(t *testing.T) {
	s := newInboxPrivacyTestServer(t)
	rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/item", map[string]any{
		"source": "plaud", "item_id": "rec-1", "private": true, "access": []string{"bole"},
	}, config.RoleReadWrite, "bole")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("read-writer item privacy = %d, want 403", rec.Code)
	}
}

// A private item or folder needs at least one person with hive access, so the
// owner cannot create a state where nobody can see it.
func TestInboxPrivacyPrivateNeedsAccess(t *testing.T) {
	s := newInboxPrivacyTestServer(t)
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/item", map[string]any{
		"source": "plaud", "item_id": "rec-1", "private": true, "access": []string{},
	}, config.RoleOwner, "ana"); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty private item = %d, want 400", rec.Code)
	}
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/folder", map[string]any{
		"folder_id": "inbox", "private": true, "access": []string{},
	}, config.RoleOwner, "ana"); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty private folder = %d, want 400", rec.Code)
	}
}

// The owner can always change the privacy of an item or folder that is
// currently hidden from them, which is the path back from a list that
// omitted them.
func TestInboxPrivacyOwnerCanRecoverHiddenEntry(t *testing.T) {
	s := newInboxPrivacyTestServer(t)
	// Item hidden from the owner by its own list.
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/item", map[string]any{
		"source": "plaud", "item_id": "rec-1", "private": true, "access": []string{"bole"},
	}, config.RoleOwner, "ana"); rec.Code != http.StatusOK {
		t.Fatalf("set item private = %d: %s", rec.Code, rec.Body.String())
	}
	if hasItem(listAs(s, config.RoleOwner, "ana"), "plaud", "rec-1") {
		t.Fatal("the test setup did not hide the item from the owner")
	}
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/item", map[string]any{
		"source": "plaud", "item_id": "rec-1", "private": false, "access": []string{},
	}, config.RoleOwner, "ana"); rec.Code != http.StatusOK {
		t.Fatalf("owner could not revert a hidden item: %d: %s", rec.Code, rec.Body.String())
	}
	if !hasItem(listAs(s, config.RoleOwner, "ana"), "plaud", "rec-1") {
		t.Fatal("the owner still cannot see the item after reverting its privacy")
	}

	// Folder hidden from the owner by its own list.
	rec := inboxReq(s, http.MethodPost, "/api/inbox/folders", map[string]string{"name": "Locked"}, config.RoleReadWrite, "ana")
	var created InboxFolderResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/folder", map[string]any{
		"folder_id": created.Folder.ID, "private": true, "access": []string{"bole"},
	}, config.RoleOwner, "ana"); rec.Code != http.StatusOK {
		t.Fatalf("set folder private = %d: %s", rec.Code, rec.Body.String())
	}
	if hasFolder(listAs(s, config.RoleOwner, "ana"), created.Folder.ID) {
		t.Fatal("the test setup did not hide the folder from the owner")
	}
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/folder", map[string]any{
		"folder_id": created.Folder.ID, "private": false, "access": []string{},
	}, config.RoleOwner, "ana"); rec.Code != http.StatusOK {
		t.Fatalf("owner could not revert a hidden folder: %d: %s", rec.Code, rec.Body.String())
	}
	if !hasFolder(listAs(s, config.RoleOwner, "ana"), created.Folder.ID) {
		t.Fatal("the owner still cannot see the folder after reverting its privacy")
	}
}

func hiddenAs(t *testing.T, s *Server, role, user string) (int, InboxHiddenResponse) {
	t.Helper()
	rec := inboxReq(s, http.MethodGet, "/api/inbox/privacy/hidden", nil, role, user)
	var resp InboxHiddenResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, resp
}

// An owner who left themselves off an item's list finds it in the hidden list
// and can make it visible again.
func TestInboxPrivacyHiddenListsItemOwnerOmitted(t *testing.T) {
	s := newInboxPrivacyTestServer(t)
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/item", map[string]any{
		"source": "plaud", "item_id": "rec-1", "private": true, "access": []string{"bole"},
	}, config.RoleOwner, "ana"); rec.Code != http.StatusOK {
		t.Fatalf("set private = %d: %s", rec.Code, rec.Body.String())
	}
	if hasItem(listAs(s, config.RoleOwner, "ana"), "plaud", "rec-1") {
		t.Fatal("precondition: the owner should not see an item whose list omits them")
	}
	code, resp := hiddenAs(t, s, config.RoleOwner, "ana")
	if code != http.StatusOK {
		t.Fatalf("hidden = %d", code)
	}
	if len(resp.Entries) != 1 || resp.Entries[0].Kind != "item" || resp.Entries[0].Source != "plaud" || resp.Entries[0].ItemID != "rec-1" {
		t.Fatalf("entries = %+v, want the one hidden item plaud/rec-1", resp.Entries)
	}
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/item", map[string]any{
		"source": "plaud", "item_id": "rec-1", "private": false,
	}, config.RoleOwner, "ana"); rec.Code != http.StatusOK {
		t.Fatalf("make public = %d: %s", rec.Code, rec.Body.String())
	}
	if !hasItem(listAs(s, config.RoleOwner, "ana"), "plaud", "rec-1") {
		t.Fatal("owner still cannot see the item after making it public")
	}
	if _, resp := hiddenAs(t, s, config.RoleOwner, "ana"); len(resp.Entries) != 0 {
		t.Fatalf("entries after recovery = %+v, want none", resp.Entries)
	}
}

// A custom folder and the Archive whose lists omit the owner are listed.
func TestInboxPrivacyHiddenListsFoldersOwnerOmitted(t *testing.T) {
	s := newInboxPrivacyTestServer(t)
	rec := inboxReq(s, http.MethodPost, "/api/inbox/folders", map[string]string{"name": "Specs"}, config.RoleReadWrite, "ana")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body.String())
	}
	var created InboxFolderResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{created.Folder.ID, inbox.FolderIDArchive} {
		if rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/folder", map[string]any{
			"folder_id": id, "private": true, "access": []string{"bole"},
		}, config.RoleOwner, "ana"); rec.Code != http.StatusOK {
			t.Fatalf("set %s private = %d: %s", id, rec.Code, rec.Body.String())
		}
	}
	_, resp := hiddenAs(t, s, config.RoleOwner, "ana")
	got := map[string]bool{}
	for _, e := range resp.Entries {
		if e.Kind == "folder" {
			got[e.FolderID] = true
			if e.FolderID == inbox.FolderIDArchive && e.Name != "Archive" {
				t.Fatalf("built-in folder name = %q, want Archive", e.Name)
			}
		}
	}
	if !got[created.Folder.ID] || !got[inbox.FolderIDArchive] || len(got) != 2 {
		t.Fatalf("hidden folders = %v, want %s and archive", got, created.Folder.ID)
	}
}

// A listed owner sees nothing hidden, and a read-writer cannot call the route.
func TestInboxPrivacyHiddenOwnerOnlyAndEmptyWhenListed(t *testing.T) {
	s := newInboxPrivacyTestServer(t)
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/item", map[string]any{
		"source": "plaud", "item_id": "rec-1", "private": true, "access": []string{"ana"},
	}, config.RoleOwner, "ana"); rec.Code != http.StatusOK {
		t.Fatalf("set private = %d: %s", rec.Code, rec.Body.String())
	}
	if _, resp := hiddenAs(t, s, config.RoleOwner, "ana"); len(resp.Entries) != 0 {
		t.Fatalf("entries = %+v, want none for a listed owner", resp.Entries)
	}
	if code, _ := hiddenAs(t, s, config.RoleReadWrite, "bole"); code != http.StatusForbidden {
		t.Fatalf("read-writer hidden = %d, want 403", code)
	}
}

type failingInboxSource struct{ typ string }

func (f failingInboxSource) Type() string { return f.typ }
func (f failingInboxSource) List(context.Context) ([]inbox.Item, error) {
	return nil, errors.New("source down")
}
func (f failingInboxSource) Fetch(context.Context, inbox.Item) (inbox.Content, error) {
	return inbox.Content{}, errors.New("source down")
}

// When a source fails the hidden list must not pass for complete: a partial
// read is flagged, and a read that yields nothing is an error.
func TestInboxPrivacyHiddenReportsSourceFailure(t *testing.T) {
	s := newInboxPrivacyTestServer(t)
	svc := s.deps.Inbox
	base := t.TempDir()
	dir := filepath.Join(base, "connectors", "personal")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plaud-plaud-rec-1.md"), []byte(inboxTestFact), 0o644); err != nil {
		t.Fatal(err)
	}
	good := &inbox.FactSource{ConnectorsDir: filepath.Join(base, "connectors"), SourceType: "plaud"}
	if rec := inboxReq(s, http.MethodPost, "/api/inbox/privacy/item", map[string]any{
		"source": "plaud", "item_id": "rec-1", "private": true, "access": []string{"bole"},
	}, config.RoleOwner, "ana"); rec.Code != http.StatusOK {
		t.Fatalf("set private = %d: %s", rec.Code, rec.Body.String())
	}

	svc.SetSources([]inbox.Source{good, failingInboxSource{typ: "zoom"}})
	code, resp := hiddenAs(t, s, config.RoleOwner, "ana")
	if code != http.StatusOK || !resp.Partial || len(resp.Entries) != 1 {
		t.Fatalf("partial read: code=%d partial=%v entries=%d", code, resp.Partial, len(resp.Entries))
	}

	svc.SetSources([]inbox.Source{failingInboxSource{typ: "zoom"}})
	if code, _ := hiddenAs(t, s, config.RoleOwner, "ana"); code != http.StatusServiceUnavailable {
		t.Fatalf("total failure = %d, want 503", code)
	}
}
