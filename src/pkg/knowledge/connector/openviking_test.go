package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const openVikingKeyEnv = "HIVE_TEST_OPENVIKING_KEY"

func openVikingCfg(scope map[string]string) ConnectorConfig {
	return ConnectorConfig{Name: "ov", Type: TypeOpenViking, Enabled: true, Layer: "project", Scope: scope, Auth: Auth{Env: openVikingKeyEnv}}
}

func TestOpenVikingValidate(t *testing.T) {
	reg := DefaultRegistry()
	ok := func(extra map[string]string) map[string]string {
		s := map[string]string{"base_url": "http://openviking.svc:1933", "roots": "viking://resources/acme/runbooks/"}
		for k, v := range extra {
			s[k] = v
		}
		return s
	}
	tests := []struct {
		name    string
		scope   map[string]string
		noAuth  bool
		wantErr string
	}{
		{"ok", ok(nil), false, ""},
		{"full scope", ok(map[string]string{"roots": "viking://resources/a, viking://agent/skills/", "allow_private": "true",
			"account": "acme", "user": "hive", "max_pages": "50", "full_sync_every": "3"}), false, ""},
		{"missing base", map[string]string{"roots": "viking://resources/a/"}, false, "scope.base_url is required"},
		{"bad scheme", ok(map[string]string{"base_url": "ftp://x"}), false, "http(s)"},
		{"credentials in base", ok(map[string]string{"base_url": "http://u:p@x:1933"}), false, "credentials"},
		{"missing roots", map[string]string{"base_url": "http://x:1933"}, false, "scope.roots is required"},
		{"not viking", ok(map[string]string{"roots": "/resources/a"}), false, "must start with viking://"},
		{"bare root", ok(map[string]string{"roots": "viking://"}), false, "every viking:// scope"},
		{"dotdot", ok(map[string]string{"roots": "viking://resources/../user/"}), false, ".. segments"},
		{"query", ok(map[string]string{"roots": "viking://resources/a?x=1"}), false, "plain viking://"},
		{"internal scope", ok(map[string]string{"roots": "viking://temp/x/"}), false, "internal OpenViking scope"},
		{"no auth", ok(nil), true, "auth.env or auth.file is required"},
		{"bad allow_private", ok(map[string]string{"allow_private": "maybe"}), false, "scope.allow_private"},
		{"bad max_pages", ok(map[string]string{"max_pages": "0"}), false, "scope.max_pages"},
		{"bad full_sync_every", ok(map[string]string{"full_sync_every": "x"}), false, "scope.full_sync_every"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := openVikingCfg(tt.scope)
			if tt.noAuth {
				cfg.Auth = Auth{}
			}
			_, err := reg.New(cfg, Deps{})
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestVikingURIUnder(t *testing.T) {
	root := "viking://resources/a/"
	for uri, want := range map[string]bool{
		"viking://resources/a/x.md":         true,
		"viking://resources/a/sub/y.md":     true,
		"viking://resources/a/":             false,
		"viking://resources/ab/x.md":        false,
		"viking://resources/a/../b/x.md":    false,
		"viking://user/alice/memories/p.md": false,
	} {
		if got := vikingURIUnder(uri, root); got != want {
			t.Errorf("vikingURIUnder(%q) = %v, want %v", uri, got, want)
		}
	}
}

// fakeOpenViking serves fs/ls and content/read for a fixed file tree and
// records which URIs were listed and read.
type fakeOpenViking struct {
	mu     sync.Mutex
	files  map[string]string // uri -> content
	mtime  map[string]string
	extra  []openVikingEntry // entries returned regardless of root (hostile listing)
	listed []string
	read   []string
	keys   []string
}

func (f *fakeOpenViking) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.keys = append(f.keys, r.Header.Get("X-API-Key"))
		uri := r.URL.Query().Get("uri")
		switch r.URL.Path {
		case "/api/v1/fs/ls":
			f.listed = append(f.listed, uri)
			if r.URL.Query().Get("output") != "original" || r.URL.Query().Get("recursive") != "true" {
				t.Errorf("ls query = %s", r.URL.RawQuery)
			}
			var out []openVikingEntry
			for u := range f.files {
				if strings.HasPrefix(u, uri) {
					name := u[strings.LastIndex(u, "/")+1:]
					out = append(out, openVikingEntry{URI: u, Name: name, ModTime: f.mtime[u], Access: "read"})
				}
			}
			out = append(out, openVikingEntry{URI: uri + "sub/", Name: "sub", IsDir: true})
			out = append(out, f.extra...)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "result": out, "has_more": false})
		case "/api/v1/content/read":
			f.read = append(f.read, uri)
			body, ok := f.files[uri]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "error"})
				return
			}
			if strings.HasSuffix(uri, ".png") {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "error"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "result": body})
		default:
			http.NotFound(w, r)
		}
	})
}

func TestOpenVikingSyncReadsOnlySelectedRoots(t *testing.T) {
	t.Setenv(openVikingKeyEnv, "acct.user.secret")
	fake := &fakeOpenViking{
		files: map[string]string{
			"viking://resources/acme/runbooks/deploy.md":     "# Deploy\nsteps",
			"viking://resources/acme/runbooks/db/restore.md": "restore steps",
			"viking://resources/acme/runbooks/diagram.png":   "binary",
			"viking://user/alice/memories/profile.md":        "private memory",
		},
		mtime: map[string]string{
			"viking://resources/acme/runbooks/deploy.md":     "2026-12-01T10:00:00Z",
			"viking://resources/acme/runbooks/db/restore.md": "2026-12-02T10:00:00Z",
		},
		// A listing entry outside the requested root must never be read.
		extra: []openVikingEntry{
			{URI: "viking://user/alice/memories/profile.md", Name: "profile.md", Access: "read"},
			{URI: "viking://resources/acme/runbooks/../../../user/alice/memories/profile.md", Name: "profile.md", Access: "read"},
			{URI: "viking://resources/acme/runbooks/.abstract.md", Name: ".abstract.md", Access: "read"},
			{URI: "viking://resources/acme/runbooks/secret.md", Name: "secret.md", Access: "denied"},
		},
	}
	srv := httptest.NewServer(fake.handler(t))
	defer srv.Close()

	cfg := openVikingCfg(map[string]string{"base_url": srv.URL, "roots": "viking://resources/acme/runbooks", "allow_private": "true"})
	c, err := DefaultRegistry().New(cfg, Deps{})
	if err != nil {
		t.Fatal(err)
	}
	var pages []Page
	cur, err := c.Sync(context.Background(), "", func(p Page) error { pages = append(pages, p); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if cur != "2026-12-02T10:00:00Z" {
		t.Errorf("cursor = %q", cur)
	}
	got := map[string]Page{}
	for _, p := range pages {
		got[p.ID] = p
	}
	if len(got) != 2 {
		t.Fatalf("pages = %v, want deploy.md and restore.md", got)
	}
	p, ok := got["viking://resources/acme/runbooks/db/restore.md"]
	if !ok {
		t.Fatalf("restore.md missing: %v", got)
	}
	if p.URL != p.ID || p.Title != "restore" || p.Markdown != "restore steps" || p.Attrs["viking_uri"] != p.ID {
		t.Errorf("page = %+v", p)
	}
	if strings.Join(p.Path, "/") != "viking://resources/acme/runbooks/db" {
		t.Errorf("path = %v", p.Path)
	}
	for _, u := range fake.read {
		if strings.Contains(u, "memories") || strings.Contains(u, "secret") || strings.Contains(u, ".abstract") {
			t.Errorf("read out-of-scope uri %q", u)
		}
	}
	if len(fake.listed) != 1 || fake.listed[0] != "viking://resources/acme/runbooks/" {
		t.Errorf("listed = %v", fake.listed)
	}
	for _, k := range fake.keys {
		if k != "acct.user.secret" {
			t.Errorf("X-API-Key = %q", k)
		}
	}

	// An incremental sync only re-reads files changed near or after the cursor.
	fake.read = nil
	pages = nil
	if _, err := c.Sync(context.Background(), cur, func(p Page) error { pages = append(pages, p); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(pages) != 1 || pages[0].ID != "viking://resources/acme/runbooks/db/restore.md" {
		t.Errorf("incremental pages = %v", pages)
	}
}

func TestOpenVikingSyncMaxPagesTruncates(t *testing.T) {
	t.Setenv(openVikingKeyEnv, "k")
	fake := &fakeOpenViking{files: map[string]string{
		"viking://resources/a/1.md": "one", "viking://resources/a/2.md": "two", "viking://resources/a/3.md": "three",
	}}
	srv := httptest.NewServer(fake.handler(t))
	defer srv.Close()
	cfg := openVikingCfg(map[string]string{"base_url": srv.URL, "roots": "viking://resources/a/", "allow_private": "true", "max_pages": "2"})
	c, err := DefaultRegistry().New(cfg, Deps{})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	if _, err := c.Sync(context.Background(), "", func(Page) error { n++; return nil }); err != nil {
		t.Fatal(err)
	}
	if n != 2 || !c.(Truncator).Truncated() {
		t.Errorf("emitted %d, truncated %v", n, c.(Truncator).Truncated())
	}
}

func TestOpenVikingRefusesPrivateHostByDefault(t *testing.T) {
	t.Setenv(openVikingKeyEnv, "k")
	fake := &fakeOpenViking{files: map[string]string{"viking://resources/a/1.md": "one"}}
	srv := httptest.NewServer(fake.handler(t))
	defer srv.Close()
	cfg := openVikingCfg(map[string]string{"base_url": srv.URL, "roots": "viking://resources/a/"})
	c, err := DefaultRegistry().New(cfg, Deps{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Sync(context.Background(), "", func(Page) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "private") {
		t.Fatalf("err = %v, want private-address refusal", err)
	}
	if len(fake.listed) != 0 {
		t.Errorf("request reached the server without allow_private: %v", fake.listed)
	}
}

// A sync stopped by max_pages must not move the cursor past files it never
// read: the next incremental sync picks up the rest.
func TestOpenVikingTruncatedSyncResumesIncrementally(t *testing.T) {
	t.Setenv(openVikingKeyEnv, "k")
	fake := &fakeOpenViking{
		files: map[string]string{
			"viking://resources/a/1.md": "one", "viking://resources/a/2.md": "two",
			"viking://resources/a/3.md": "three", "viking://resources/a/4.md": "four",
		},
		mtime: map[string]string{
			"viking://resources/a/1.md": "2026-12-01T10:00:00Z", "viking://resources/a/2.md": "2026-12-02T10:00:00Z",
			"viking://resources/a/3.md": "2026-12-03T10:00:00Z", "viking://resources/a/4.md": "2026-12-04T10:00:00Z",
		},
	}
	srv := httptest.NewServer(fake.handler(t))
	defer srv.Close()
	cfg := openVikingCfg(map[string]string{"base_url": srv.URL, "roots": "viking://resources/a/", "allow_private": "true", "max_pages": "2"})
	c, err := DefaultRegistry().New(cfg, Deps{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	collect := func(p Page) error { got[p.ID] = true; return nil }
	cur, err := c.Sync(context.Background(), "", collect)
	if err != nil {
		t.Fatal(err)
	}
	if !c.(Truncator).Truncated() {
		t.Fatal("first sync not truncated")
	}
	if cur != "2026-12-02T10:00:00Z viking://resources/a/2.md" {
		t.Errorf("cursor after truncated sync = %q, want last file read", cur)
	}
	// The cursor overlap re-reads the newest file, so draining the rest may
	// take more than one capped incremental sync; it must still finish.
	for i := 0; c.(Truncator).Truncated(); i++ {
		if i == 5 {
			t.Fatal("incremental syncs never caught up")
		}
		if cur, err = c.Sync(context.Background(), cur, collect); err != nil {
			t.Fatal(err)
		}
	}
	for u := range fake.files {
		if !got[u] {
			t.Errorf("%s never emitted after truncated + incremental sync", u)
		}
	}
}

// Capped incremental syncs must make progress when more files than max_pages
// share one timestamp or sit in the overlap window behind the cursor: the
// re-reads must not use up every sync's budget.
func TestOpenVikingCappedSyncsDrainBulkImport(t *testing.T) {
	t.Setenv(openVikingKeyEnv, "k")
	fake := &fakeOpenViking{files: map[string]string{}, mtime: map[string]string{}}
	for i := 0; i < 7; i++ {
		u := fmt.Sprintf("viking://resources/a/%d.md", i)
		fake.files[u] = "x"
		fake.mtime[u] = "2026-12-01T10:00:00Z"
	}
	for i := 0; i < 3; i++ {
		u := fmt.Sprintf("viking://resources/a/later%d.md", i)
		fake.files[u] = "y"
		fake.mtime[u] = fmt.Sprintf("2026-12-01T10:0%d:00Z", i+1)
	}
	srv := httptest.NewServer(fake.handler(t))
	defer srv.Close()
	cfg := openVikingCfg(map[string]string{"base_url": srv.URL, "roots": "viking://resources/a/", "allow_private": "true", "max_pages": "2"})
	c, err := DefaultRegistry().New(cfg, Deps{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	collect := func(p Page) error { got[p.ID] = true; return nil }
	var cur Cursor
	for i := 0; i == 0 || c.(Truncator).Truncated(); i++ {
		if i == 10 {
			t.Fatalf("capped syncs never caught up; cursor %q, emitted %d of %d", cur, len(got), len(fake.files))
		}
		if cur, err = c.Sync(context.Background(), cur, collect); err != nil {
			t.Fatal(err)
		}
	}
	for u := range fake.files {
		if !got[u] {
			t.Errorf("%s never emitted", u)
		}
	}
	if cur != "2026-12-01T10:03:00Z" {
		t.Errorf("final cursor = %q, want newest file time", cur)
	}
}

// Files with no modification time must not stall capped syncs: a first sync
// made of more such files than max_pages has to resume past the ones it read.
func TestOpenVikingCappedSyncsDrainFilesWithoutModTime(t *testing.T) {
	t.Setenv(openVikingKeyEnv, "k")
	fake := &fakeOpenViking{files: map[string]string{}, mtime: map[string]string{}}
	for i := 0; i < 5; i++ {
		fake.files[fmt.Sprintf("viking://resources/a/%d.md", i)] = "x"
	}
	fake.files["viking://resources/a/timed.md"] = "y"
	fake.mtime["viking://resources/a/timed.md"] = "2026-12-01T10:00:00Z"
	srv := httptest.NewServer(fake.handler(t))
	defer srv.Close()
	cfg := openVikingCfg(map[string]string{"base_url": srv.URL, "roots": "viking://resources/a/", "allow_private": "true", "max_pages": "2"})
	c, err := DefaultRegistry().New(cfg, Deps{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	collect := func(p Page) error { got[p.ID] = true; return nil }
	var cur Cursor
	for i := 0; i == 0 || c.(Truncator).Truncated(); i++ {
		if i == 6 {
			t.Fatalf("capped syncs never caught up; cursor %q, emitted %d of %d", cur, len(got), len(fake.files))
		}
		if cur, err = c.Sync(context.Background(), cur, collect); err != nil {
			t.Fatal(err)
		}
	}
	for u := range fake.files {
		if !got[u] {
			t.Errorf("%s never emitted", u)
		}
	}
	if cur != "2026-12-01T10:00:00Z" {
		t.Errorf("final cursor = %q, want newest file time", cur)
	}
}

func TestOpenVikingCursorWithoutModTimeRoundTrips(t *testing.T) {
	p := openVikingPos{uri: "viking://resources/a/1.md"}
	cur := p.cursor(false, "")
	if got := parseOpenVikingCursor(cur); got != p {
		t.Errorf("parse(%q) = %+v, want %+v", cur, got, p)
	}
	if got := (openVikingPos{}).cursor(true, "keep"); got != "keep" {
		t.Errorf("unset position cursor = %q, want unchanged", got)
	}
}
