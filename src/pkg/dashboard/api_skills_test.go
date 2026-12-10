package dashboard

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/skillreg"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// useSkillsRegistryDir points the shared registry dir at a fresh temp dir.
func useSkillsRegistryDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	orig := scheduler.SkillsRegistryDir
	t.Cleanup(func() { scheduler.SkillsRegistryDir = orig })
	scheduler.SkillsRegistryDir = dir
	return dir
}

func skillsRequest(t *testing.T, s *Server, method, path, body string, owner bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if owner {
		markOwnerRequest(req)
		req.Header.Set("X-Hive-User", "alice")
	}
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	return rec
}

func listSkills(t *testing.T, s *Server) skillsListResponse {
	t.Helper()
	rec := skillsRequest(t, s, http.MethodGet, "/api/skills", "", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/skills = %d: %s", rec.Code, rec.Body.String())
	}
	var resp skillsListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body.String())
	}
	return resp
}

func skillByFile(t *testing.T, resp skillsListResponse, file string) skillFileView {
	t.Helper()
	for _, v := range resp.Skills {
		if v.File == file {
			return v
		}
	}
	t.Fatalf("%s missing from list: %+v", file, resp.Skills)
	return skillFileView{}
}

func writeSkillFile(t *testing.T, dir, file, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The list reports each *.md file the way skillreg.Load treats it: parsed
// metadata for a good file, defaults plus a warning for malformed
// front-matter, a skipReason for a file a later same-name-and-version file
// replaces, and a warning for a body the injection cap always drops.
func TestSkillsListReportsLoadedAndSkippedFiles(t *testing.T) {
	dir := useSkillsRegistryDir(t)
	writeSkillFile(t, dir, "go-testing.md", "---\nname: go-testing\nversion: 1.2.0\ndescription: How we test.\ntags: [go, testing]\n---\nUse t.TempDir.\n")
	writeSkillFile(t, dir, "broken.md", "---\nname: [unclosed\n---\nBroken body.\n")
	writeSkillFile(t, dir, "a-dup.md", "---\nname: dup\nversion: 1.0.0\n---\nfirst\n")
	writeSkillFile(t, dir, "b-dup.md", "---\nname: dup\nversion: 1.0.0\n---\nsecond\n")
	writeSkillFile(t, dir, "huge.md", strings.Repeat("x", scheduler.MaxSkillsInjectionBytes+1))
	writeSkillFile(t, dir, "notes.txt", "not a skill")
	if err := os.Mkdir(filepath.Join(dir, "nested.md"), 0o755); err != nil {
		t.Fatal(err)
	}

	resp := listSkills(t, newFullServer(t))
	if !resp.Available || resp.Dir != dir || resp.MaxBodyBytes != scheduler.MaxSkillsInjectionBytes {
		t.Fatalf("header = %+v", resp)
	}
	if len(resp.Skills) != 5 {
		t.Fatalf("listed %d files, want the 5 *.md regular files: %+v", len(resp.Skills), resp.Skills)
	}

	good := skillByFile(t, resp, "go-testing.md")
	if !good.Loaded || good.Name != "go-testing" || good.Version != "1.2.0" || good.Description != "How we test." ||
		!reflect.DeepEqual(good.Tags, []string{"go", "testing"}) || good.Body != "Use t.TempDir." || good.SkipReason != "" || len(good.Warnings) != 0 {
		t.Errorf("go-testing.md = %+v", good)
	}
	if want := len("---\nname: go-testing\nversion: 1.2.0\ndescription: How we test.\ntags: [go, testing]\n---\nUse t.TempDir.\n"); good.Size != want {
		t.Errorf("size = %d, want %d", good.Size, want)
	}

	broken := skillByFile(t, resp, "broken.md")
	if !broken.Loaded || broken.Name != "broken" || broken.Version != skillreg.DefaultVersion ||
		len(broken.Warnings) != 1 || !strings.Contains(broken.Warnings[0], "malformed front-matter") {
		t.Errorf("broken.md = %+v, want loaded under defaults with a malformed front-matter warning", broken)
	}

	first, second := skillByFile(t, resp, "a-dup.md"), skillByFile(t, resp, "b-dup.md")
	if first.Loaded || !strings.Contains(first.SkipReason, "replaced by b-dup.md") {
		t.Errorf("a-dup.md = %+v, want skipped as replaced by b-dup.md", first)
	}
	if !second.Loaded || second.SkipReason != "" {
		t.Errorf("b-dup.md = %+v, want loaded", second)
	}

	huge := skillByFile(t, resp, "huge.md")
	if !huge.Loaded || len(huge.Warnings) != 1 || !strings.Contains(huge.Warnings[0], "never injected") {
		t.Errorf("huge.md = %+v, want loaded with an injection cap warning", huge)
	}

	// The list agrees with the loader itself on what the registry holds.
	reg := skillreg.NewRegistry()
	if _, err := reg.Load(dir, nil); err != nil {
		t.Fatal(err)
	}
	loaded := 0
	for _, v := range resp.Skills {
		if v.Loaded {
			loaded++
			got, ok := reg.Get(v.Name)
			if !ok || got.Body != v.Body {
				t.Errorf("%s listed as loaded, but the registry holds %+v (ok=%v)", v.File, got, ok)
			}
		}
	}
	if len(reg.List()) != loaded {
		t.Errorf("registry holds %d skills, list marks %d loaded", len(reg.List()), loaded)
	}
}

func TestSkillsListUnreadableFileHasSkipReason(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses file permissions")
	}
	dir := useSkillsRegistryDir(t)
	writeSkillFile(t, dir, "locked.md", "body")
	if err := os.Chmod(filepath.Join(dir, "locked.md"), 0); err != nil {
		t.Fatal(err)
	}
	got := skillByFile(t, listSkills(t, newFullServer(t)), "locked.md")
	if got.Loaded || !strings.HasPrefix(got.SkipReason, "unreadable: ") {
		t.Errorf("locked.md = %+v, want skipped as unreadable", got)
	}
}

func TestSkillsListMissingDirIsUnavailable(t *testing.T) {
	useSkillsRegistryDir(t)
	scheduler.SkillsRegistryDir = filepath.Join(t.TempDir(), "absent")
	resp := listSkills(t, newFullServer(t))
	if resp.Available || resp.Skills == nil || len(resp.Skills) != 0 {
		t.Errorf("missing dir = %+v, want available=false and an empty list", resp)
	}
}

// A written skill reads back through the loader with exactly the fields sent,
// lands with mode 0644 and no temp file, and a second write updates it. Each
// write is audited with the acting user.
func TestSkillPutRoundTrip(t *testing.T) {
	dir := useSkillsRegistryDir(t)
	scheduler.SkillsRegistryDir = filepath.Join(dir, "skills") // created on first write
	s := newFullServer(t)

	rec := skillsRequest(t, s, http.MethodPut, "/api/skills/go-testing",
		`{"version":" 1.2 ","description":" How: we test ","tags":[" go ","","testing"],"body":"  ---\nNever hit the network.\n"}`, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"created"`) {
		t.Fatalf("PUT = %d %s, want 200 created", rec.Code, rec.Body.String())
	}
	path := filepath.Join(scheduler.SkillsRegistryDir, "go-testing.md")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Errorf("mode = %v, want 0644", info.Mode().Perm())
	}
	raw, _ := os.ReadFile(path)
	sk, pErr := skillreg.ParseFile("go-testing.md", string(raw))
	if pErr != nil {
		t.Fatalf("written file does not parse: %v\n%s", pErr, raw)
	}
	want := skillreg.Skill{Name: "go-testing", Version: "1.2", Description: "How: we test", Tags: []string{"go", "testing"},
		Body: "---\nNever hit the network.", Source: skillreg.SourceURLLocalFile}
	if !reflect.DeepEqual(sk, want) {
		t.Errorf("round trip = %+v\nwant %+v\nfile:\n%s", sk, want, raw)
	}

	rec = skillsRequest(t, s, http.MethodPut, "/api/skills/go-testing", `{"body":"Second version."}`, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"updated"`) {
		t.Fatalf("second PUT = %d %s, want 200 updated", rec.Code, rec.Body.String())
	}
	got := skillByFile(t, listSkills(t, s), "go-testing.md")
	if !got.Loaded || got.Body != "Second version." || got.Version != skillreg.DefaultVersion || got.Description != "" {
		t.Errorf("after update = %+v", got)
	}
	entries, _ := os.ReadDir(scheduler.SkillsRegistryDir)
	if len(entries) != 1 {
		t.Errorf("skills dir holds %d entries, want only go-testing.md (no temp files)", len(entries))
	}

	rows := s.audit.RecentWithPrefixSince(time.Now().Add(-time.Minute), "skill_write")
	if len(rows) != 2 || rows[0].User != "alice" || !strings.Contains(rows[0].Detail+rows[1].Detail, "name=go-testing") {
		t.Errorf("audit rows = %+v, want two skill_write rows by alice", rows)
	}
}

func TestSkillWritesAreOwnerOnly(t *testing.T) {
	dir := useSkillsRegistryDir(t)
	writeSkillFile(t, dir, "keep.md", "kept")
	s := newFullServer(t)
	for _, probe := range []struct{ method, path, body string }{
		{http.MethodPut, "/api/skills/new-skill", `{"body":"x"}`},
		{http.MethodDelete, "/api/skills/keep", ""},
	} {
		if rec := skillsRequest(t, s, probe.method, probe.path, probe.body, false); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s without owner = %d, want 403", probe.method, probe.path, rec.Code)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "new-skill.md")); !os.IsNotExist(err) {
		t.Error("a refused PUT wrote a file")
	}
	if _, err := os.Stat(filepath.Join(dir, "keep.md")); err != nil {
		t.Error("a refused DELETE removed the file")
	}
}

// A body over the injection cap is refused (it could never be injected); a
// body exactly at the cap is accepted.
func TestSkillPutEnforcesInjectionCap(t *testing.T) {
	dir := useSkillsRegistryDir(t)
	s := newFullServer(t)
	put := func(name string, n int) int {
		body, _ := json.Marshal(map[string]string{"body": strings.Repeat("y", n)})
		return skillsRequest(t, s, http.MethodPut, "/api/skills/"+name, string(body), true).Code
	}
	if code := put("too-big", scheduler.MaxSkillsInjectionBytes+1); code != http.StatusRequestEntityTooLarge {
		t.Errorf("over-cap PUT = %d, want 413", code)
	}
	if _, err := os.Stat(filepath.Join(dir, "too-big.md")); !os.IsNotExist(err) {
		t.Error("an over-cap body was written")
	}
	if code := put("at-cap", scheduler.MaxSkillsInjectionBytes); code != http.StatusOK {
		t.Errorf("at-cap PUT = %d, want 200", code)
	}
	if code := skillsRequest(t, s, http.MethodPut, "/api/skills/empty", `{"body":"  \n "}`, true).Code; code != http.StatusBadRequest {
		t.Errorf("empty body PUT = %d, want 400", code)
	}
}

// Names outside ^[a-z0-9][a-z0-9-]{0,63}$ — including escaped traversal
// that the router decodes into the path value — are refused before any file
// is touched, for writes and deletes.
func TestSkillNameValidationRefusesTraversal(t *testing.T) {
	root := filepath.Dir(useSkillsRegistryDir(t))
	scheduler.SkillsRegistryDir = filepath.Join(root, "skills")
	if err := os.Mkdir(scheduler.SkillsRegistryDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeSkillFile(t, root, "victim.md", "outside")
	s := newFullServer(t)

	// Through the router: names it routes to the handler are refused with 400;
	// escaped traversal the router cleans or redirects never succeeds either.
	for _, name := range []string{"Upper", "-lead", "dot.ted", "under_score", "sp%20ace", strings.Repeat("a", 65)} {
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			if rec := skillsRequest(t, s, method, "/api/skills/"+name, `{"body":"pwned"}`, true); rec.Code != http.StatusBadRequest {
				t.Errorf("%s %q = %d %s, want 400", method, name, rec.Code, rec.Body.String())
			}
		}
	}
	for _, name := range []string{"..%2Fvictim", "%2E%2E%2Fvictim", "%2E%2E", "a%2Fb"} {
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			if rec := skillsRequest(t, s, method, "/api/skills/"+name, `{"body":"pwned"}`, true); rec.Code < 300 {
				t.Errorf("%s %q = %d %s, want a refusal", method, name, rec.Code, rec.Body.String())
			}
		}
	}
	// Straight to the handlers, whatever path value a router might hand over.
	for _, name := range []string{"../victim", "..", "a/b", `..\victim`, "victim.md", ""} {
		for _, h := range []http.HandlerFunc{s.handleSkillPut, s.handleSkillDelete} {
			req := httptest.NewRequest(http.MethodPut, "/api/skills/x", strings.NewReader(`{"body":"pwned"}`))
			markOwnerRequest(req)
			req.SetPathValue("name", name)
			rec := httptest.NewRecorder()
			h(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("handler with name %q = %d %s, want 400", name, rec.Code, rec.Body.String())
			}
		}
	}
	if raw, err := os.ReadFile(filepath.Join(root, "victim.md")); err != nil || string(raw) != "outside" {
		t.Errorf("file outside the skills dir changed: %q, %v", raw, err)
	}
	if entries, _ := os.ReadDir(scheduler.SkillsRegistryDir); len(entries) != 0 {
		t.Errorf("refused names left %d files in the skills dir", len(entries))
	}
	if code := skillsRequest(t, s, http.MethodPut, "/api/skills/"+strings.Repeat("a", 64), `{"body":"ok"}`, true).Code; code != http.StatusOK {
		t.Errorf("a 64-character name = %d, want 200", code)
	}
}

// A skill file that is a symlink is neither overwritten nor deleted, so the
// API cannot be used to write or unlink through a link.
func TestSkillWritesRefuseSymlinks(t *testing.T) {
	dir := useSkillsRegistryDir(t)
	target := filepath.Join(t.TempDir(), "target.md")
	if err := os.WriteFile(target, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "linked.md")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	s := newFullServer(t)

	if rec := skillsRequest(t, s, http.MethodPut, "/api/skills/linked", `{"body":"replaced"}`, true); rec.Code != http.StatusConflict {
		t.Errorf("PUT over a symlink = %d %s, want 409", rec.Code, rec.Body.String())
	}
	if rec := skillsRequest(t, s, http.MethodDelete, "/api/skills/linked", "", true); rec.Code != http.StatusConflict {
		t.Errorf("DELETE of a symlink = %d %s, want 409", rec.Code, rec.Body.String())
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the symlink was replaced or removed: %v", err)
	}
	if raw, _ := os.ReadFile(target); string(raw) != "original" {
		t.Errorf("symlink target changed to %q", raw)
	}
}

// Deleting a skill that skills.default or an agent still names answers 409
// with every reference and keeps the file; once the references are gone the
// delete succeeds and is audited.
func TestSkillDeleteConflictListsReferences(t *testing.T) {
	dir := useSkillsRegistryDir(t)
	writeSkillFile(t, dir, "shared.md", "---\nname: shared\n---\nbody\n")
	s := newFullServer(t)
	cfg := s.deps.Config
	cfg.Skills.Default = []string{"other", " shared "}
	for _, name := range []string{"scanner", "reviewer"} {
		ac := cfg.Agents[name]
		ac.Skills = []string{"shared"}
		cfg.Agents[name] = ac
	}

	rec := skillsRequest(t, s, http.MethodDelete, "/api/skills/shared", "", true)
	if rec.Code != http.StatusConflict {
		t.Fatalf("DELETE = %d %s, want 409", rec.Code, rec.Body.String())
	}
	var body struct {
		References []string `json:"references"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	want := []string{"skills.default", "agents.reviewer.skills", "agents.scanner.skills"}
	if !reflect.DeepEqual(body.References, want) {
		t.Errorf("references = %v, want %v", body.References, want)
	}
	if _, err := os.Stat(filepath.Join(dir, "shared.md")); err != nil {
		t.Fatal("a conflicting DELETE removed the file")
	}

	cfg.Skills.Default = nil
	for _, name := range []string{"scanner", "reviewer"} {
		ac := cfg.Agents[name]
		ac.Skills = nil
		cfg.Agents[name] = ac
	}
	if rec := skillsRequest(t, s, http.MethodDelete, "/api/skills/shared", "", true); rec.Code != http.StatusOK {
		t.Fatalf("DELETE after clearing references = %d %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "shared.md")); !os.IsNotExist(err) {
		t.Error("the file survived a successful DELETE")
	}
	if rows := s.audit.RecentWithPrefixSince(time.Now().Add(-time.Minute), "skill_delete"); len(rows) != 1 || rows[0].User != "alice" {
		t.Errorf("audit rows = %+v, want one skill_delete by alice", rows)
	}
	if rec := skillsRequest(t, s, http.MethodDelete, "/api/skills/shared", "", true); rec.Code != http.StatusNotFound {
		t.Errorf("DELETE of a missing skill = %d, want 404", rec.Code)
	}
}

// A skill saved through the API reaches the very next kick's skill injection
// (scheduler.PrimeSkills, which reloads the registry per kick) without any
// restart; a delete takes it out again.
func TestSkillPutIsSeenByPrimeSkillsWithoutRestart(t *testing.T) {
	useSkillsRegistryDir(t)
	s := newFullServer(t)
	sched := scheduler.New(&config.Config{
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{"scanner": {Skills: []string{"fresh-skill"}}},
		},
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	if got := sched.PrimeSkills("scanner", ""); got != "" {
		t.Fatalf("before the write PrimeSkills = %q, want empty", got)
	}
	if rec := skillsRequest(t, s, http.MethodPut, "/api/skills/fresh-skill", `{"version":"2.0.0","body":"FRESH BODY"}`, true); rec.Code != http.StatusOK {
		t.Fatalf("PUT = %d %s", rec.Code, rec.Body.String())
	}
	got := sched.PrimeSkills("scanner", "")
	if !strings.Contains(got, "### fresh-skill (v2.0.0)") || !strings.Contains(got, "FRESH BODY") {
		t.Errorf("after the write PrimeSkills = %q, want the new skill injected", got)
	}
	if rec := skillsRequest(t, s, http.MethodDelete, "/api/skills/fresh-skill", "", true); rec.Code != http.StatusOK {
		t.Fatalf("DELETE = %d %s", rec.Code, rec.Body.String())
	}
	if got := sched.PrimeSkills("scanner", ""); got != "" {
		t.Errorf("after the delete PrimeSkills = %q, want empty", got)
	}
}
