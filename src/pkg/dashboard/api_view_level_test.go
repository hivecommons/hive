package dashboard

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/dashboard/viewlevel"
)

// newViewLevelServer points the view-level routes at a fresh temp file and
// returns the server plus that file's path.
func newViewLevelServer(t *testing.T) (*Server, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "levels.json")
	viewlevel.SetDefault(viewlevel.New(path))
	t.Cleanup(func() { viewlevel.SetDefault(nil) })
	return newFullServer(t), path
}

func viewLevelDo(srv *Server, method, user, body string) *httptest.ResponseRecorder {
	return maintainerNotesDo(srv, method, "/api/experience/tier", user, body, false)
}

func assertViewLevel(t *testing.T, w *httptest.ResponseRecorder, want string) {
	t.Helper()
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != want {
		t.Fatalf("got %d %s, want 200 %s", w.Code, w.Body, want)
	}
}

// The view level belongs to the account, whatever browser asks
// (hivecommons/hive#28959).
func TestViewLevelIsKeptPerAccount(t *testing.T) {
	srv, path := newViewLevelServer(t)
	assertViewLevel(t, viewLevelDo(srv, http.MethodGet, "alice", ""), `{"account":true,"tier":""}`)
	assertViewLevel(t, viewLevelDo(srv, http.MethodPut, "Alice", `{"tier":"advanced"}`), `{"account":true,"tier":"advanced"}`)
	assertViewLevel(t, viewLevelDo(srv, http.MethodGet, "alice", ""), `{"account":true,"tier":"advanced"}`)
	assertViewLevel(t, viewLevelDo(srv, http.MethodGet, "bob", ""), `{"account":true,"tier":""}`)
	// It outlives the process.
	if got, err := viewlevel.New(path).Get("alice"); err != nil || got != "advanced" {
		t.Fatalf("after a restart: %q, %v", got, err)
	}
}

func TestViewLevelRefusesWhatItCannotKeep(t *testing.T) {
	srv, _ := newViewLevelServer(t)
	assertViewLevel(t, viewLevelDo(srv, http.MethodGet, "", ""), `{"account":false,"tier":""}`)
	if w := viewLevelDo(srv, http.MethodPut, "", `{"tier":"advanced"}`); w.Code != http.StatusUnauthorized {
		t.Errorf("no account: %d, want 401", w.Code)
	}
	for _, body := range []string{`{"tier":"wizard"}`, `{"tier":""}`, `nope`} {
		if w := viewLevelDo(srv, http.MethodPut, "alice", body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", body, w.Code)
		}
	}
}

// A file that cannot be read is not an empty one: the page is told, and
// nobody's choice is overwritten.
func TestViewLevelUnreadableFile(t *testing.T) {
	srv, path := newViewLevelServer(t)
	if err := os.Mkdir(path, 0o755); err != nil { // reading a directory fails
		t.Fatal(err)
	}
	if w := viewLevelDo(srv, http.MethodGet, "alice", ""); w.Code != http.StatusServiceUnavailable {
		t.Errorf("GET = %d, want 503", w.Code)
	}
	if w := viewLevelDo(srv, http.MethodPut, "alice", `{"tier":"advanced"}`); w.Code != http.StatusInternalServerError {
		t.Errorf("PUT = %d, want 500", w.Code)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	assertViewLevel(t, viewLevelDo(srv, http.MethodPut, "alice", `{"tier":"advanced"}`), `{"account":true,"tier":"advanced"}`)
}

// A read-only viewer may set their own view, and nothing next to it.
func TestViewLevelReadOnlyViewer(t *testing.T) {
	srv, _ := newViewLevelServer(t)
	handler := srv.roleEnforcement(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	for path, want := range map[string]int{
		"/api/experience/tier":   http.StatusOK,
		"/api/experience/tier/x": http.StatusForbidden,
		"/api/notes":             http.StatusForbidden,
	} {
		r := httptest.NewRequest(http.MethodPut, path, nil)
		r.Header.Set("X-Hive-Role", "read")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("PUT %s = %d, want %d", path, w.Code, want)
		}
	}
}

// TestNavMenu runs nav_menu.test.js: the menu's view line, late and failed
// requests, one view per account and the indent.
func TestNavMenu(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH: the left menu was NOT executed by this run")
	}
	if out, err := exec.Command(node, "--test", "nav_menu.test.js").CombinedOutput(); err != nil {
		t.Fatalf("left menu tests failed: %v\n%s", err, out)
	}
}
