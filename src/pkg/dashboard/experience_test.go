package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// The experience matrix is the source of truth for what a hive at a given
// ACMM level may show. These tests pin the invariants the RFC depends on:
// tier sets grow monotonically, an L1 hive never reaches an L6-only control,
// and the full console exists only for L6 + advanced.

func TestExperienceResolveCoversEveryLevelAndTier(t *testing.T) {
	all := make(map[string]bool, len(experienceSections))
	for _, id := range experienceSections {
		all[id] = true
	}
	for _, level := range experienceLevels {
		for _, tier := range experienceTiers {
			layer, ok := ResolveExperience(level, tier)
			if !ok {
				t.Fatalf("ResolveExperience(%d, %s) not resolved", level, tier)
			}
			if layer.Level != level || layer.Tier != tier {
				t.Fatalf("layer identity = %d/%s, want %d/%s", layer.Level, layer.Tier, level, tier)
			}
			seen := make(map[string]bool, len(layer.VisibleSections))
			for _, id := range layer.VisibleSections {
				if !all[id] {
					t.Fatalf("L%d %s shows unknown section %q", level, tier, id)
				}
				if seen[id] {
					t.Fatalf("L%d %s repeats section %q", level, tier, id)
				}
				seen[id] = true
			}
			for _, id := range layer.HiddenSections {
				if seen[id] {
					t.Fatalf("L%d %s lists %q both visible and hidden", level, tier, id)
				}
				seen[id] = true
			}
			if len(seen) != len(experienceSections) {
				t.Fatalf("L%d %s accounts for %d sections, want %d", level, tier, len(seen), len(experienceSections))
			}
			// overview-section is the dashboard anchor and is never hidden.
			if !experienceListContains(layer.VisibleSections, "overview-section") {
				t.Fatalf("L%d %s hides overview-section", level, tier)
			}
		}
	}
}

func TestExperienceTierSetsGrowWithinALevel(t *testing.T) {
	for _, level := range experienceLevels {
		beginner, _ := ResolveExperience(level, string(ExperienceBeginner))
		intermediate, _ := ResolveExperience(level, string(ExperienceIntermediate))
		advanced, _ := ResolveExperience(level, string(ExperienceAdvanced))
		if !experienceIsSubset(beginner.VisibleSections, intermediate.VisibleSections) {
			t.Fatalf("L%d intermediate does not include every beginner section", level)
		}
		if !experienceIsSubset(intermediate.VisibleSections, advanced.VisibleSections) {
			t.Fatalf("L%d advanced does not include every intermediate section", level)
		}
	}
}

func TestExperienceBeginnerSetsGrowWithLevel(t *testing.T) {
	var previous []string
	for _, level := range experienceLevels {
		layer, _ := ResolveExperience(level, string(ExperienceBeginner))
		if previous != nil && !experienceIsSubset(previous, layer.VisibleSections) {
			t.Fatalf("L%d beginner does not include every L%d beginner section", level, level-1)
		}
		previous = layer.VisibleSections
	}
}

func TestExperienceL1NeverAllowsAnL6Control(t *testing.T) {
	for _, tier := range experienceTiers {
		layer, _ := ResolveExperience(1, tier)
		for _, id := range layer.AllowedControls {
			if id == "repo-auto-merge" {
				t.Fatalf("L1 %s allows L6-only control %q", tier, id)
			}
		}
		if experienceListContains(layer.VisibleSections, "repos-section") {
			t.Fatalf("L1 %s shows repos-section, home of the auto-merge control", tier)
		}
	}
	// The control is allowed exactly at L6.
	for _, level := range experienceLevels {
		layer, _ := ResolveExperience(level, string(ExperienceIntermediate))
		if got := experienceListContains(layer.AllowedControls, "repo-auto-merge"); got != (level == 6) {
			t.Fatalf("L%d intermediate auto-merge allowed = %v, want %v", level, got, level == 6)
		}
	}
}

func TestExperienceFullConsoleOnlyAtL6Advanced(t *testing.T) {
	for _, level := range experienceLevels {
		for _, tier := range experienceTiers {
			layer, _ := ResolveExperience(level, tier)
			want := level == 6 && tier == string(ExperienceAdvanced)
			if layer.FullConsole != want {
				t.Fatalf("L%d %s fullConsole = %v, want %v", level, tier, layer.FullConsole, want)
			}
			if want {
				if len(layer.VisibleSections) != len(experienceSections) {
					t.Fatalf("full console shows %d sections, want all %d", len(layer.VisibleSections), len(experienceSections))
				}
				if len(layer.AllowedControls) != len(experienceControls) {
					t.Fatalf("full console allows %d controls, want all %d", len(layer.AllowedControls), len(experienceControls))
				}
			}
		}
	}
	// L5 advanced is deliberately not the full console.
	l5, _ := ResolveExperience(5, string(ExperienceAdvanced))
	if l5.FullConsole {
		t.Fatal("L5 advanced must not be the full console")
	}
	if len(l5.VisibleSections) >= len(experienceSections) {
		t.Fatal("L5 advanced must hide at least one L6 section")
	}
}

func TestExperienceClampsUnsetAndOutOfRangeLevels(t *testing.T) {
	for _, level := range []int{-3, 0} {
		layer, _ := ResolveExperience(level, string(ExperienceBeginner))
		if layer.Level != 1 {
			t.Fatalf("ResolveExperience(%d) level = %d, want 1", level, layer.Level)
		}
	}
	layer, _ := ResolveExperience(99, string(ExperienceAdvanced))
	if layer.Level != 6 || !layer.FullConsole {
		t.Fatalf("ResolveExperience(99, advanced) = L%d fullConsole=%v, want L6 full", layer.Level, layer.FullConsole)
	}
	if got := NormalizeExperienceTier("made-up"); got != ExperienceBeginner {
		t.Fatalf("NormalizeExperienceTier(made-up) = %s, want beginner", got)
	}
}

func TestExperienceLayersHandler(t *testing.T) {
	s := newFullServer(t)
	rec := doGet(s, "/api/experience/layers")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/experience/layers = %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "public, max-age=300" {
		t.Fatalf("Cache-Control = %q", got)
	}
	var payload ExperienceLayersResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if payload.APIVersion != ExperienceAPIVersion {
		t.Fatalf("apiVersion = %q", payload.APIVersion)
	}
	if len(payload.Layers) != len(experienceLevels)*len(experienceTiers) {
		t.Fatalf("layers = %d, want %d", len(payload.Layers), len(experienceLevels)*len(experienceTiers))
	}
	if len(payload.Sections) != len(experienceSections) {
		t.Fatalf("sections = %d, want %d", len(payload.Sections), len(experienceSections))
	}
	// No duplicate level/tier pair and the order is level then tier.
	want := 0
	for _, level := range experienceLevels {
		for _, tier := range experienceTiers {
			got := payload.Layers[want]
			if got.Level != level || got.Tier != tier {
				t.Fatalf("layer %d = L%d/%s, want L%d/%s", want, got.Level, got.Tier, level, tier)
			}
			want++
		}
	}
}

func TestExperienceHandlerRejectsNothingForGETOnly(t *testing.T) {
	s := newFullServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/experience/layers", nil)
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/experience/layers = %d, want 405", rec.Code)
	}
}

// TestExperienceSectionCatalogMatchesDashboardTemplate keeps the Go section
// ids and static-src/js/layout.js DASHBOARD_LAYOUT_TEMPLATE from drifting. A
// section renamed in one place and not the other would silently stop being
// hideable by the layer. The comparison is both ways and order-sensitive: a
// section added to the template but not to experienceSections is unknown to
// every layer, so hiveExperienceApplySections hides it from every viewer
// (#28922), and the catalog order is what orders visibility.
func TestExperienceSectionCatalogMatchesDashboardTemplate(t *testing.T) {
	b, err := os.ReadFile("static-src/js/layout.js")
	if err != nil {
		t.Fatalf("read layout.js: %v", err)
	}
	layout := string(b)
	for _, id := range experienceSections {
		if !strings.Contains(layout, "'"+id+"'") {
			t.Fatalf("experience section %q is not in DASHBOARD_LAYOUT_TEMPLATE", id)
		}
	}
	m := regexp.MustCompile(`DASHBOARD_LAYOUT_TEMPLATE=\{main:\[([^\]]+)\]\}`).FindStringSubmatch(layout)
	if m == nil {
		t.Fatal("DASHBOARD_LAYOUT_TEMPLATE not found in layout.js")
	}
	var templateIDs []string
	for _, field := range strings.Split(m[1], ",") {
		field = strings.Trim(strings.TrimSpace(field), "'")
		if field != "" {
			templateIDs = append(templateIDs, field)
		}
	}
	if !reflect.DeepEqual(templateIDs, experienceSections) {
		t.Fatalf("experienceSections must equal DASHBOARD_LAYOUT_TEMPLATE.main in order:\n template: %v\n catalog:  %v",
			templateIDs, experienceSections)
	}
	if len(experienceSections) != len(experienceLevelSections[6][string(ExperienceAdvanced)]) {
		t.Fatalf("full console lists %d sections, catalog has %d",
			len(experienceLevelSections[6][string(ExperienceAdvanced)]), len(experienceSections))
	}
}

func experienceListContains(list []string, want string) bool {
	for _, value := range list {
		if value == want {
			return true
		}
	}
	return false
}

func experienceIsSubset(sub, super []string) bool {
	have := make(map[string]bool, len(super))
	for _, id := range super {
		have[id] = true
	}
	for _, id := range sub {
		if !have[id] {
			return false
		}
	}
	return true
}
