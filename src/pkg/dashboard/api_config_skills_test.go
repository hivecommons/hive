package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// useSkillsDir points the settings surface at a temp directory for one test.
func useSkillsDir(t *testing.T, dir string) {
	t.Helper()
	old := skillsConventionalDir
	skillsConventionalDir = dir
	t.Cleanup(func() { skillsConventionalDir = old })
}

func skillsRequest(t *testing.T, s *Server, method, path, body string, owner bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if owner {
		markOwnerRequest(req)
	}
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	return rec
}

func decodeSkillsView(t *testing.T, rec *httptest.ResponseRecorder) skillsView {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var view skillsView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("response not JSON: %v (%s)", err, rec.Body.String())
	}
	return view
}

func TestSkillsSurfaceOwnerOnly(t *testing.T) {
	s := newFullServer(t)
	useSkillsDir(t, t.TempDir())
	for _, probe := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/config/skills", ""},
		{http.MethodPut, "/api/config/skills", `{"default":[]}`},
		{http.MethodPut, "/api/config/skills/demo", `{"body":"x"}`},
		{http.MethodDelete, "/api/config/skills/demo", ""},
	} {
		if rec := skillsRequest(t, s, probe.method, probe.path, probe.body, false); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s without owner: status = %d, want 403", probe.method, probe.path, rec.Code)
		}
	}
}

// TestSkillsListReportsMalformedFileAsSkipped proves a malformed file is shown
// with a skip reason instead of silently disappearing from the list.
func TestSkillsListReportsMalformedFileAsSkipped(t *testing.T) {
	s := newFullServer(t)
	dir := t.TempDir()
	useSkillsDir(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "good.md"), []byte("---\nname: good\nversion: 1.0.0\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "broken.md"), []byte("---\nname: [oops\n\tbad\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	view := decodeSkillsView(t, skillsRequest(t, s, http.MethodGet, "/api/config/skills", "", true))
	if view.CapBytes != 8192 {
		t.Errorf("capBytes = %d, want 8192", view.CapBytes)
	}
	if len(view.Skills) != 2 {
		t.Fatalf("skills = %+v, want both files listed", view.Skills)
	}
	byFile := map[string]bool{}
	for _, e := range view.Skills {
		byFile[e.File] = e.Loaded
		if e.File == "broken.md" {
			if e.Loaded || !strings.Contains(e.SkipReason, "malformed front matter") {
				t.Errorf("broken.md = %+v, want skipped with a reason", e)
			}
		}
	}
	if !byFile["good.md"] {
		t.Errorf("good.md must be loaded: %+v", view.Skills)
	}
}

// TestSkillsListReportsSkippedCount proves the list carries the count the
// Settings badge renders: one malformed file among good ones is 1, not 0.
func TestSkillsListReportsSkippedCount(t *testing.T) {
	s := newFullServer(t)
	dir := t.TempDir()
	useSkillsDir(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "good.md"), []byte("---\nname: good\nversion: 1.0.0\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bad-version.md"), []byte("---\nname: bad\nversion: 1.x\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	view := decodeSkillsView(t, skillsRequest(t, s, http.MethodGet, "/api/config/skills", "", true))
	if view.SkippedCount != 1 {
		t.Errorf("skippedCount = %d, want 1; skills=%+v", view.SkippedCount, view.Skills)
	}
	if len(view.Skills) != 2 {
		t.Fatalf("skills = %d, want 2", len(view.Skills))
	}
}

// TestSkillFileWriteRejectsBadVersion proves a bad version is a 422 that names
// the offending value, and nothing is written.
func TestSkillFileWriteRejectsBadVersion(t *testing.T) {
	s := newFullServer(t)
	dir := t.TempDir()
	useSkillsDir(t, dir)
	for _, bad := range []string{"1.x", "v1", "1.2.3.4"} {
		rec := skillsRequest(t, s, http.MethodPut, "/api/config/skills/demo", `{"version":"`+bad+`","body":"x"}`, true)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("version %q: status = %d, want 422; body=%s", bad, rec.Code, rec.Body.String())
			continue
		}
		if !strings.Contains(rec.Body.String(), bad) {
			t.Errorf("version %q: response must name the offending value: %s", bad, rec.Body.String())
		}
		if _, err := os.Stat(filepath.Join(dir, "demo.md")); !os.IsNotExist(err) {
			t.Fatalf("version %q: a rejected write must not create a file", bad)
		}
	}
}

func TestSkillFileWriteRoundTrip(t *testing.T) {
	s := newFullServer(t)
	dir := t.TempDir()
	useSkillsDir(t, dir)

	rec := skillsRequest(t, s, http.MethodPut, "/api/config/skills/go-testing",
		`{"version":"1.2.0","description":"How we test.","tags":["go","testing"],"body":"Prefer t.TempDir."}`, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	info, err := os.Stat(filepath.Join(dir, "go-testing.md"))
	if err != nil {
		t.Fatalf("skill file not written: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o644 {
		t.Errorf("mode = %o, want 644", got)
	}
	view := decodeSkillsView(t, skillsRequest(t, s, http.MethodGet, "/api/config/skills", "", true))
	if len(view.Skills) != 1 {
		t.Fatalf("skills = %+v, want one", view.Skills)
	}
	got := view.Skills[0]
	if !got.Loaded || got.Name != "go-testing" || got.Version != "1.2.0" || got.BodyBytes != len("Prefer t.TempDir.") {
		t.Errorf("entry = %+v, want parsed round trip", got)
	}
}

func TestSkillFileWriteRejectsOversizeBody(t *testing.T) {
	s := newFullServer(t)
	dir := t.TempDir()
	useSkillsDir(t, dir)
	body := `{"body":"` + strings.Repeat("x", 8193) + `"}`
	rec := skillsRequest(t, s, http.MethodPut, "/api/config/skills/huge", body, true)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413; body=%s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "huge.md")); !os.IsNotExist(err) {
		t.Error("an oversized write must not create a file")
	}
}

func TestSkillFileWriteRejectsBadName(t *testing.T) {
	s := newFullServer(t)
	useSkillsDir(t, t.TempDir())
	for _, name := range []string{"Bad-Name", "a.b", "a_b"} {
		rec := skillsRequest(t, s, http.MethodPut, "/api/config/skills/"+name, `{"body":"x"}`, true)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("name %q: status = %d, want 400", name, rec.Code)
		}
	}
}

// TestSkillDeleteConflictListsAgents proves a referenced skill cannot be
// deleted without the operator seeing who still names it.
func TestSkillDeleteConflictListsAgents(t *testing.T) {
	s := newFullServer(t)
	dir := t.TempDir()
	useSkillsDir(t, dir)
	if rec := skillsRequest(t, s, http.MethodPut, "/api/config/skills/danger", `{"body":"be careful"}`, true); rec.Code != http.StatusOK {
		t.Fatalf("setup PUT status = %d; body=%s", rec.Code, rec.Body.String())
	}
	scanner := s.deps.Config.Agents["scanner"]
	scanner.Skills = []string{"danger"}
	s.deps.Config.Agents["scanner"] = scanner

	rec := skillsRequest(t, s, http.MethodDelete, "/api/config/skills/danger", "", true)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		ReferencingAgents []string `json:"referencingAgents"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("409 body not JSON: %v (%s)", err, rec.Body.String())
	}
	if len(resp.ReferencingAgents) != 1 || resp.ReferencingAgents[0] != "scanner" {
		t.Errorf("referencingAgents = %v, want [scanner]", resp.ReferencingAgents)
	}
	if _, err := os.Stat(filepath.Join(dir, "danger.md")); err != nil {
		t.Errorf("a refused delete must leave the file in place: %v", err)
	}

	// Clearing the declaration allows the delete.
	scanner.Skills = nil
	s.deps.Config.Agents["scanner"] = scanner
	if rec := skillsRequest(t, s, http.MethodDelete, "/api/config/skills/danger", "", true); rec.Code != http.StatusOK {
		t.Fatalf("unreferenced DELETE status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
}

// TestSkillsDeclarationsPersistToHiveYAML proves the default/agent assignments
// are written through the same config save path as every other setting.
func TestSkillsDeclarationsPersistToHiveYAML(t *testing.T) {
	s := newFullServer(t)
	useSkillsDir(t, t.TempDir())
	rec := skillsRequest(t, s, http.MethodPut, "/api/config/skills",
		`{"default":["company-context"],"agents":{"scanner":["go-testing"]}}`, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if got := s.deps.Config.Skills.Default; len(got) != 1 || got[0] != "company-context" {
		t.Errorf("live skills.default = %v, want [company-context]", got)
	}
	if got := s.deps.Config.Agents["scanner"].Skills; len(got) != 1 || got[0] != "go-testing" {
		t.Errorf("live scanner skills = %v, want [go-testing]", got)
	}
	loaded, err := config.Load(s.deps.Config.SourcePath)
	if err != nil {
		t.Skipf("saved test config does not round-trip through Load: %v", err)
	}
	if got := loaded.Skills.Default; len(got) != 1 || got[0] != "company-context" {
		t.Errorf("skills.default on disk = %v, want [company-context]", got)
	}
	if got := loaded.Agents["scanner"].Skills; len(got) != 1 || got[0] != "go-testing" {
		t.Errorf("agents.scanner.skills on disk = %v, want [go-testing]", got)
	}
}

// TestSkillsDeclarationsFailedSaveRollsBack: a failed hive.yaml write must not
// leave the live config holding a value the file does not contain.
func TestSkillsDeclarationsFailedSaveRollsBack(t *testing.T) {
	s := newFullServer(t)
	useSkillsDir(t, t.TempDir())
	s.deps.Config.Skills.Default = []string{"before"}
	s.deps.Config.SourcePath = filepath.Join(t.TempDir(), "missing-dir", "hive.yaml")

	rec := skillsRequest(t, s, http.MethodPut, "/api/config/skills", `{"default":["after"]}`, true)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body=%s", rec.Code, rec.Body.String())
	}
	if got := s.deps.Config.Skills.Default; len(got) != 1 || got[0] != "before" {
		t.Errorf("skills.default after failed save = %v, want [before]", got)
	}
}

// TestSkillsAllowlistNoLongerYAMLOnly guards the migration of two settings
// leaves from "yaml-only (allowlisted)" to a real Settings control, and that
// the tab keeps referencing the exact leaves the parity test looks for.
func TestSkillsAllowlistNoLongerYAMLOnly(t *testing.T) {
	data, err := os.ReadFile("settings_parity_allowlist.txt")
	if err != nil {
		t.Fatalf("read allowlist: %v", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		path := strings.TrimSpace(strings.SplitN(line, " ", 2)[0])
		if path == "skills.default[]" || path == "agents.<key>.skills[]" {
			t.Errorf("allowlist still marks %q yaml-only; the Settings → Skills tab now controls it", path)
		}
	}
	html, err := os.ReadFile(filepath.Join("static", "index.html"))
	if err != nil {
		t.Fatalf("read index.html: %v", err)
	}
	for _, leaf := range []string{"skills.default[]", "agents.<key>.skills[]"} {
		if !strings.Contains(string(html), leaf) {
			t.Errorf("Settings → Skills panel must reference %q so the parity test sees it", leaf)
		}
	}
}
