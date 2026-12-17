package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// hiveDescriptionRead returns project.description as the General tab reads it
// (GET general-advanced) and as a hub's listing reads it (GET
// /api/contribute/status).
func hiveDescriptionRead(t *testing.T, s *Server) (settings, listing string) {
	t.Helper()
	rec := doOwnerGet(s, generalAdvancedPath)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET general-advanced: %d %s", rec.Code, rec.Body.String())
	}
	got := decodeJSON(t, rec)
	settings, ok := got["description"].(string)
	if !ok {
		t.Fatalf("GET general-advanced has no description: %v", got)
	}
	status := decodeJSON(t, doGet(s, "/api/contribute/status"))
	listing, _ = status["description"].(string)
	return settings, listing
}

// An owner sets, changes and clears the description in Settings, and the
// value the hub's listing reads follows each save (#24616).
func TestHiveDescriptionSettingsSetChangeClear(t *testing.T) {
	s := govServer(t)
	for _, step := range []struct{ send, want string }{
		{"  Ships the hive dashboard.  ", "Ships the hive dashboard."},
		{"Lends AI tools to open source projects.", "Lends AI tools to open source projects."},
		{"", ""},
	} {
		rec := doPut(s, generalAdvancedPath, map[string]any{"description": step.send})
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT description %q: %d %s", step.send, rec.Code, rec.Body.String())
		}
		if got := s.deps.Config.Project.Description; got != step.want {
			t.Fatalf("project.description = %q after PUT %q, want %q", got, step.send, step.want)
		}
		settings, listing := hiveDescriptionRead(t, s)
		if settings != step.want || listing != step.want {
			t.Fatalf("after PUT %q: settings %q, listing %q, want %q", step.send, settings, listing, step.want)
		}
	}

	// A save of another General setting leaves the description alone.
	if rec := doPut(s, generalAdvancedPath, map[string]any{"description": "Kept."}); rec.Code != http.StatusOK {
		t.Fatalf("PUT description: %d", rec.Code)
	}
	if rec := doPut(s, generalAdvancedPath, map[string]any{"eval_interval_s": 120}); rec.Code != http.StatusOK {
		t.Fatalf("PUT eval_interval_s: %d", rec.Code)
	}
	if got := s.deps.Config.Project.Description; got != "Kept." {
		t.Fatalf("an unrelated save changed project.description to %q", got)
	}
}

// A value with a link, markup, a second line or too many characters is
// refused with the validator's reason, and nothing is stored.
func TestHiveDescriptionSettingsRefusesUnusableValues(t *testing.T) {
	s := govServer(t)
	s.deps.Config.Project.Description = "Original."
	for name, tc := range map[string]struct{ value, reason string }{
		"link":           {"See https://example.com for more", "without markup or links"},
		"bare www link":  {"Visit www.example.com", "without markup or links"},
		"markdown link":  {"Our [site](example.com)", "without markup or links"},
		"html":           {"<b>bold</b> hive", "without markup or links"},
		"two lines":      {"first line\nsecond line", "single line"},
		"too many chars": {strings.Repeat("a", config.HiveDescriptionMaxRunes+1), "at most 200"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := doPut(s, generalAdvancedPath, map[string]any{"description": tc.value})
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("PUT %q: %d, want 400", tc.value, rec.Code)
			}
			if msg, _ := decodeJSON(t, rec)["error"].(string); !strings.Contains(msg, tc.reason) {
				t.Fatalf("refusal = %q, want a reason containing %q", msg, tc.reason)
			}
			if got := s.deps.Config.Project.Description; got != "Original." {
				t.Fatalf("a refused value was stored: %q", got)
			}
		})
	}
	// The limit itself is accepted.
	longest := strings.Repeat("é", config.HiveDescriptionMaxRunes)
	if rec := doPut(s, generalAdvancedPath, map[string]any{"description": longest}); rec.Code != http.StatusOK {
		t.Fatalf("a %d-character description was refused: %d %s", config.HiveDescriptionMaxRunes, rec.Code, rec.Body.String())
	}
}

// Someone who is not an owner cannot change the description.
func TestHiveDescriptionSettingsOwnerOnly(t *testing.T) {
	s := govServer(t)
	s.deps.Config.Project.Description = "Original."
	for _, role := range []string{"", "read", "write", "admin"} {
		body, _ := json.Marshal(map[string]any{"description": "Changed."})
		req := httptest.NewRequest(http.MethodPut, generalAdvancedPath, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if role != "" {
			req.Header.Set("X-Hive-Role", role)
		}
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("role %q PUT description: %d, want 403", role, rec.Code)
		}
		if got := s.deps.Config.Project.Description; got != "Original." {
			t.Fatalf("role %q changed project.description to %q", role, got)
		}
	}
}

// Settings → General renders a one-line Description field beside the hive's
// identity, editable by an owner only, that saves project.description and
// shows the server's refusal reason under the field.
func TestHiveDescriptionSettingsFieldIsRendered(t *testing.T) {
	html := indexHTML(t)
	general := extractJSFunction(t, html, "renderGovGeneral")
	for _, want := range []string{
		`data-setting-key="project.description"`,
		"yamlHint('project.description')",
		`id="cfg-hive-description"`,
		`type="text"`,
		`maxlength="200"`,
		"genAdv.description",
		"dashboardRoleAtLeast(window._hiveRole || 'read', 'owner')",
		`data-action="saveHiveDescription"`,
		`id="cfg-hive-description-error"`,
	} {
		if !strings.Contains(general, want) {
			t.Errorf("renderGovGeneral is missing %q", want)
		}
	}
	if strings.Contains(general, `<textarea id="cfg-hive-description"`) {
		t.Error("the description field must be one line")
	}
	save := extractJSFunction(t, html, "saveHiveDescription")
	for _, want := range []string{
		"/api/config/governor/general-advanced",
		"description: value",
		"saveErrorMessage(res)",
		"errEl.textContent = err.message",
	} {
		if !strings.Contains(save, want) {
			t.Errorf("saveHiveDescription is missing %q", want)
		}
	}
}
