package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func newStarsServer(t *testing.T) *Server {
	t.Helper()
	srv := newFullServer(t)
	srv.starStoreInst = newStarStore("")
	return srv
}

func starsDo(srv *Server, method, user, body string) *httptest.ResponseRecorder {
	return maintainerNotesDo(srv, method, "/api/stars", user, body, false)
}

func assertStars(t *testing.T, w *httptest.ResponseRecorder, want []string) {
	t.Helper()
	var response struct {
		Stars []string `json:"stars"`
	}
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(response.Stars, want) {
		t.Fatalf("stars = %#v, want %#v", response.Stars, want)
	}
}

func TestStarsAPIRequiresSignIn(t *testing.T) {
	srv := newStarsServer(t)
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		w := starsDo(srv, method, "", `{"key":"o/r#1","starred":true}`)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401", method, w.Code)
		}
	}
}

func TestStarsAPIRoundTripIsPerUser(t *testing.T) {
	srv := newStarsServer(t)
	want := []string{"owner/repo#12"}
	assertStars(t, starsDo(srv, http.MethodPut, "alice", `{"key":"Owner/Repo#12","starred":true}`), want)
	assertStars(t, starsDo(srv, http.MethodGet, "alice", ""), want)
	assertStars(t, starsDo(srv, http.MethodGet, "bob", ""), []string{})
}

func TestStarsAPIUnstar(t *testing.T) {
	srv := newStarsServer(t)
	assertStars(t, starsDo(srv, http.MethodPut, "alice", `{"key":"o/r#1","starred":true}`), []string{"o/r#1"})
	assertStars(t, starsDo(srv, http.MethodPut, "alice", `{"key":"o/r#1","starred":false}`), []string{})
	assertStars(t, starsDo(srv, http.MethodGet, "alice", ""), []string{})
}

func TestStarsAPIRejectsBadKey(t *testing.T) {
	srv := newStarsServer(t)
	for _, key := range []string{"", "repo#1", "owner/repo#0", "owner/repo", "owner/repo#abc"} {
		w := starsDo(srv, http.MethodPut, "alice", fmt.Sprintf(`{"key":%q,"starred":true}`, key))
		if w.Code != http.StatusBadRequest {
			t.Errorf("key %q: status = %d, want 400", key, w.Code)
		}
	}
}

func TestStarsAPICapsAt500(t *testing.T) {
	srv := newStarsServer(t)
	for i := 1; i <= 500; i++ {
		w := starsDo(srv, http.MethodPut, "alice", fmt.Sprintf(`{"key":"o/r#%d","starred":true}`, i))
		if w.Code != http.StatusOK {
			t.Fatalf("star %d: status = %d: %s", i, w.Code, w.Body)
		}
	}
	w := starsDo(srv, http.MethodPut, "alice", `{"key":"o/r#501","starred":true}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "star limit reached") {
		t.Fatalf("limit: status = %d: %s", w.Code, w.Body)
	}
	w = starsDo(srv, http.MethodPut, "alice", `{"key":"o/r#1","starred":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("existing star: status = %d: %s", w.Code, w.Body)
	}
}

func TestStarStorePersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stars.json")
	if _, err := newStarStore(path).Set("Alice", "o/r#1", true); err != nil {
		t.Fatal(err)
	}
	if got := newStarStore(path).List("alice"); !reflect.DeepEqual(got, []string{"o/r#1"}) {
		t.Fatalf("persisted stars = %v", got)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Errorf("mode = %o, want 0600", info.Mode().Perm())
	}
}

func TestRoleEnforcementLetsReadUsersStar(t *testing.T) {
	srv := newStarsServer(t)
	handler := srv.roleEnforcement(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodPut, "/api/stars", http.StatusOK},
		{http.MethodPost, "/api/notes", http.StatusForbidden},
	} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.Header.Set("X-Hive-Role", "read")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s %s: status = %d, want %d", tc.method, tc.path, w.Code, tc.want)
		}
	}
}

// The volume may not be readable right after a restart. Stars saved then must
// not replace the ones on disk, and the store works again once it can read
// (hivecommons/hive#28262).
func TestStarStoreDoesNotSaveOverAFileItCouldNotRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stars.json")
	if err := os.Mkdir(path, 0o755); err != nil { // reading a directory fails
		t.Fatal(err)
	}
	st := newStarStore(path)
	if got := st.List("ann"); len(got) != 0 {
		t.Fatalf("List on an unreadable file = %v, want none", got)
	}
	if _, err := st.Set("bob", "a/b#2", true); err == nil {
		t.Fatal("Set on an unread file succeeded, want an error")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"ann":["a/b#1"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Set("bob", "a/b#2", true); err != nil {
		t.Fatalf("Set once the file reads: %v", err)
	}
	if got := newStarStore(path).List("ann"); !reflect.DeepEqual(got, []string{"a/b#1"}) {
		t.Fatalf("ann's stars after bob's save = %v, want them kept", got)
	}
}
