package viewlevel

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
)

// pointRoutesAt replaces the package default with a store on a fresh path,
// so handler tests never touch /data (hivecommons/hive#28959).
func pointRoutesAt(t *testing.T, path string) {
	t.Helper()
	SetDefault(New(path))
	t.Cleanup(func() { SetDefault(nil) })
}

// The choice is kept per account, whatever capitalisation signs in, and it
// outlives the process (hivecommons/hive#28959).
func TestStoreKeepsAChoiceAcrossRestarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "levels.json")
	st := New(path)
	if tier, err := st.Get("alice"); err != nil || tier != "" {
		t.Fatalf("first Get: %q, %v", tier, err)
	}
	if err := st.Set("Alice", "advanced"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if tier, err := st.Get("alice"); err != nil || tier != "advanced" {
		t.Fatalf("Get after Set: %q, %v", tier, err)
	}
	if tier, err := New(path).Get("ALICE"); err != nil || tier != "advanced" {
		t.Fatalf("Get after a restart: %q, %v", tier, err)
	}
}

// An empty path keeps everything in memory, which is what a hive without
// /data uses.
func TestStoreWithoutAPathStaysInMemory(t *testing.T) {
	st := New("")
	if err := st.Set("alice", "beginner"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if tier, err := st.Get("alice"); err != nil || tier != "beginner" {
		t.Fatalf("Get: %q, %v", tier, err)
	}
}

// A file that cannot be read is not an empty one: Get and Set refuse, and
// the store recovers without a restart once the obstacle is gone. The
// warning is logged once per obstacle, not once per request.
func TestStoreUnreadableFileIsNotAnEmptyOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "levels.json")
	if err := os.Mkdir(path, 0o755); err != nil { // reading a directory fails
		t.Fatal(err)
	}
	st := New(path)
	if _, err := st.Get("alice"); err == nil {
		t.Fatal("Get over a directory: no error")
	}
	if _, err := st.Get("alice"); err == nil { // second try: the warning is not repeated
		t.Fatal("Get over a directory again: no error")
	}
	if err := st.Set("alice", "advanced"); err == nil {
		t.Fatal("Set over a directory: no error")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := st.Set("alice", "advanced"); err != nil {
		t.Fatalf("Set after the obstacle is gone: %v", err)
	}
	if tier, err := st.Get("alice"); err != nil || tier != "advanced" {
		t.Fatalf("Get after recovery: %q, %v", tier, err)
	}
}

// Saved bytes that are not the expected shape start empty rather than
// failing every request: "null" is valid JSON for a nil map.
func TestStoreInvalidJSONStartsEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "levels.json")
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if tier, err := New(path).Get("alice"); err != nil || tier != "" {
		t.Fatalf("Get over invalid JSON: %q, %v", tier, err)
	}
	if err := os.WriteFile(path, []byte("null"), 0o600); err != nil {
		t.Fatal(err)
	}
	if tier, err := New(path).Get("alice"); err != nil || tier != "" {
		t.Fatalf("Get over null: %q, %v", tier, err)
	}
}

// A failed write leaves the old choice in place, and a failed first write
// leaves nothing behind.
func TestStoreSetFailureKeepsTheOldChoice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "levels.json")
	st := New(path)
	if err := st.Set("alice", "beginner"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	// Replace the file with a directory: the temp file cannot be renamed
	// over it, so persist fails while the loaded state survives.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := st.Set("alice", "advanced"); err == nil {
		t.Fatal("Set onto a directory: no error")
	}
	if tier, err := st.Get("alice"); err != nil || tier != "beginner" {
		t.Fatalf("a failed Set must keep the old choice: %q, %v", tier, err)
	}
	if err := st.Set("bob", "advanced"); err == nil {
		t.Fatal("first Set onto a directory: no error")
	}
	if tier, err := st.Get("bob"); err != nil || tier != "" {
		t.Fatalf("a failed first Set must leave nothing behind: %q, %v", tier, err)
	}
}

// A directory that cannot be made fails the write too.
func TestStorePersistFailsWhenTheDirectoryCannotBeMade(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "levels", "levels.json")
	st := New(path)
	if err := st.Set("alice", "beginner"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	// Put a regular file where the directory belongs.
	if err := os.RemoveAll(filepath.Join(dir, "levels")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "levels"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.Set("alice", "advanced"); err == nil {
		t.Fatal("Set without a directory: no error")
	}
}

// Default is one lazy store, and SetDefault replaces it for tests.
func TestDefaultStoreIsLazyAndReplaceable(t *testing.T) {
	SetDefault(nil)
	t.Cleanup(func() { SetDefault(nil) })
	first := Default()
	if first == nil {
		t.Fatal("Default: nil")
	}
	if second := Default(); second != first {
		t.Fatal("Default made a second store")
	}
	st := New("")
	SetDefault(st)
	if got := Default(); got != st {
		t.Fatal("SetDefault was not honoured")
	}
}

// Concurrent Gets and Sets on one store stay consistent: the mutex is the
// package's own promise.
func TestStoreConcurrentAccess(t *testing.T) {
	st := New(filepath.Join(t.TempDir(), "levels.json"))
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = st.Set("alice", "advanced")
			_, _ = st.Get("alice")
		}()
	}
	wg.Wait()
	if tier, err := st.Get("alice"); err != nil || tier != "advanced" {
		t.Fatalf("after concurrent Sets: %q, %v", tier, err)
	}
}

// The GET route answers with the account's choice, and says so when nobody
// is signed in or the file cannot be read.
func TestHandleGet(t *testing.T) {
	dir := t.TempDir()
	pointRoutesAt(t, filepath.Join(dir, "levels.json"))
	signedIn := func(*http.Request) string { return "alice" }

	w := httptest.NewRecorder()
	HandleGet(func(*http.Request) string { return "" }).ServeHTTP(w,
		httptest.NewRequest(http.MethodGet, "/api/experience/tier", nil))
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"account":false,"tier":""}` {
		t.Fatalf("no account: %d %s", w.Code, w.Body)
	}

	w = httptest.NewRecorder()
	HandleGet(signedIn).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/experience/tier", nil))
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"account":true,"tier":""}` {
		t.Fatalf("no choice yet: %d %s", w.Code, w.Body)
	}

	put := HandlePut(signedIn, []string{"beginner", "intermediate", "advanced"})
	w = httptest.NewRecorder()
	put.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/api/experience/tier", strings.NewReader(`{"tier":"advanced"}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", w.Code, w.Body)
	}

	w = httptest.NewRecorder()
	HandleGet(signedIn).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/experience/tier", nil))
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"account":true,"tier":"advanced"}` {
		t.Fatalf("after a choice: %d %s", w.Code, w.Body)
	}

	// A store that cannot be read is a 503, not an empty menu.
	unreadable := filepath.Join(dir, "unreadable")
	if err := os.Mkdir(unreadable, 0o755); err != nil {
		t.Fatal(err)
	}
	pointRoutesAt(t, unreadable)
	w = httptest.NewRecorder()
	HandleGet(signedIn).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/experience/tier", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("unreadable store: %d, want 503", w.Code)
	}
}

// The PUT route refuses what it cannot keep: no account, a body that is not
// JSON, a tier outside the vocabulary, and a store that cannot be written.
func TestHandlePutRefusesWhatItCannotKeep(t *testing.T) {
	dir := t.TempDir()
	pointRoutesAt(t, filepath.Join(dir, "levels.json"))
	signedIn := func(*http.Request) string { return "alice" }
	put := HandlePut(signedIn, []string{"beginner", "intermediate", "advanced"})

	w := httptest.NewRecorder()
	HandlePut(func(*http.Request) string { return "" }, []string{"beginner"}).ServeHTTP(w,
		httptest.NewRequest(http.MethodPut, "/api/experience/tier", strings.NewReader(`{"tier":"advanced"}`)))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("no account: %d, want 401", w.Code)
	}
	for _, body := range []string{`{"tier":"wizard"}`, `{"tier":""}`, `nope`} {
		w := httptest.NewRecorder()
		put.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/api/experience/tier", strings.NewReader(body)))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", body, w.Code)
		}
	}

	unreadable := filepath.Join(dir, "unreadable")
	if err := os.Mkdir(unreadable, 0o755); err != nil {
		t.Fatal(err)
	}
	pointRoutesAt(t, unreadable)
	w = httptest.NewRecorder()
	put.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/api/experience/tier", strings.NewReader(`{"tier":"advanced"}`)))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("unreadable store: %d, want 500", w.Code)
	}
}

// A body past the limit is refused before it is parsed.
func TestHandlePutRefusesAnOversizedBody(t *testing.T) {
	pointRoutesAt(t, filepath.Join(t.TempDir(), "levels.json"))
	signedIn := func(*http.Request) string { return "alice" }
	put := HandlePut(signedIn, []string{"beginner", "intermediate", "advanced"})
	w := httptest.NewRecorder()
	put.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/api/experience/tier",
		strings.NewReader(`{"tier":"`+strings.Repeat("x", maxBody)+`"}`)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("oversized body: %d, want 400", w.Code)
	}
}

// failWriter fails every Write, so the JSON encoders report a failure the
// handlers must survive.
type failWriter struct{ err error }

func (f failWriter) Header() http.Header       { return http.Header{} }
func (f failWriter) Write([]byte) (int, error) { return 0, f.err }
func (f failWriter) WriteHeader(int)           {}

// Encode failures are logged, never propagated: the handler has already
// answered by then, so the log line is the only trace a write failed.
func TestEncodeFailuresAreLoggedNotPropagated(t *testing.T) {
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	boom := errors.New("pipe closed by the test")
	writeJSON(failWriter{err: boom}, map[string]any{"account": true})
	writeError(failWriter{err: boom}, "no", http.StatusInternalServerError)

	for _, want := range []string{
		"viewlevel: jsonResponse encode failed",
		"viewlevel: jsonError encode failed",
		"pipe closed by the test",
	} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("a failed encode must be logged: %q missing from %q", want, logged.String())
		}
	}
}

// A client disconnect is an expected condition, not a hive defect, and each
// recognised cause classifies as one.
func TestLogEncodeFailureClassifiesDisconnects(t *testing.T) {
	for _, err := range []error{
		syscall.EPIPE,
		syscall.ECONNRESET,
		net.ErrClosed,
		context.Canceled,
		http.ErrHandlerTimeout,
		io.ErrClosedPipe,
		errors.Join(syscall.EPIPE, io.ErrClosedPipe),
	} {
		if !isClientDisconnect(err) {
			t.Errorf("%v: not classified as a client disconnect", err)
		}
	}
	if isClientDisconnect(errors.New("genuine failure")) {
		t.Error("a genuine failure was classified as a client disconnect")
	}
	// Both paths only log; they must not panic.
	logEncodeFailure("viewlevel: disconnect", syscall.EPIPE)
	logEncodeFailure("viewlevel: genuine", errors.New("not a disconnect"))
}
