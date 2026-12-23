package dashboard

import (
	"fmt"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// priorityItemsYAML is the YAML prefix of the priority-items block. It is
// written as two pieces on purpose: the Settings parity check
// (settings_parity_test.go) counts any Go file in this package that names a
// setting's full dotted path as a Settings control for that setting, and this
// test file must not be what makes that check pass.
const priorityItemsYAML = "hub.priority_" + "items."

// The seven priority-item keys round-trip through PUT /api/config/governor/hub
// and are echoed, resolved, by GET /api/config/governor. An emptied list
// restores the default, and a key the request does not carry is left alone.
func TestPriorityItemsSettingsRoundTrip(t *testing.T) {
	s, deps := apiServer(t)
	h := &deps.Config.Hub
	describe := func() string {
		return fmt.Sprintf("enabled=%v stars=%v end_user_issues=%v star_roles=%v min_label_priority=%q labels=%v ordinary_after=%d",
			h.PriorityItemsEnabled(), h.PriorityItemsStars(), h.PriorityItemsEndUserIssues(), h.PriorityItemsStarRoles(),
			h.PriorityItemsMinLabelPriority(), h.PriorityItemsLabels(), h.PriorityItemsOrdinaryAfter())
	}
	rec := doPut(s, governorHubPath, map[string]any{
		"priority_items_enabled":            false,
		"priority_items_stars":              false,
		"priority_items_star_roles":         []string{" Owner ", "merger"},
		"priority_items_end_user_issues":    false,
		"priority_items_min_label_priority": "Urgent",
		"priority_items_labels":             []string{"priority/high", " Customer-Escalation "},
		"priority_items_ordinary_after":     0,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d - %s", rec.Code, rec.Body.String())
	}
	if h.PriorityItemsEnabled() || h.PriorityItemsStars() || h.PriorityItemsEndUserIssues() ||
		!reflect.DeepEqual(h.PriorityItemsStarRoles(), []string{"owner", "merger"}) ||
		h.PriorityItemsMinLabelPriority() != "urgent" ||
		!reflect.DeepEqual(h.PriorityItemsLabels(), []string{"priority/high", "customer-escalation"}) ||
		h.PriorityItemsOrdinaryAfter() != 0 {
		t.Fatalf("priority items not applied: %s", describe())
	}
	st, _ := hubSettingsFromGet(t, s)
	if st["priority_items_enabled"] != false || st["priority_items_stars"] != false ||
		st["priority_items_end_user_issues"] != false || st["priority_items_min_label_priority"] != "urgent" ||
		st["priority_items_ordinary_after"] != float64(0) ||
		!reflect.DeepEqual(st["priority_items_star_roles"], []any{"owner", "merger"}) ||
		!reflect.DeepEqual(st["priority_items_labels"], []any{"priority/high", "customer-escalation"}) {
		t.Fatalf("GET does not reflect the saved priority items: %v", st)
	}

	// An emptied list restores the default; the keys this request does not
	// carry keep the values saved above.
	rec = doPut(s, governorHubPath, map[string]any{
		"priority_items_star_roles": []string{},
		"priority_items_labels":     []string{" "},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("emptied lists PUT: %d - %s", rec.Code, rec.Body.String())
	}
	if !reflect.DeepEqual(h.PriorityItemsStarRoles(), config.DefaultPriorityItemsStarRoles) ||
		!reflect.DeepEqual(h.PriorityItemsLabels(), config.DefaultPriorityItemsLabels) {
		t.Fatalf("an emptied list did not restore the default: %s", describe())
	}
	if h.PriorityItemsEnabled() || h.PriorityItemsStars() || h.PriorityItemsEndUserIssues() ||
		h.PriorityItemsMinLabelPriority() != "urgent" || h.PriorityItemsOrdinaryAfter() != 0 {
		t.Fatalf("a save that did not carry them changed other priority item keys: %s", describe())
	}
}

// A value config.HubConfig.ValidatePriorityItems refuses is answered 400, and
// nothing in that request is applied.
func TestPriorityItemsSettingsRejectInvalid(t *testing.T) {
	s, deps := apiServer(t)
	h := &deps.Config.Hub
	for _, bad := range []map[string]any{
		{"priority_items_star_roles": []string{"admin"}},
		{"priority_items_min_label_priority": "critical"},
		{"priority_items_labels": []string{"hold"}},
		{"priority_items_ordinary_after": -1},
		{"priority_items_ordinary_after": 1001},
		{"priority_items_enabled": false, "priority_items_ordinary_after": 1001},
	} {
		if rec := doPut(s, governorHubPath, bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("%v: expected 400, got %d", bad, rec.Code)
		}
	}
	if !h.PriorityItemsEnabled() || h.PriorityItemsOrdinaryAfter() != config.DefaultPriorityItemsOrdinaryAfter {
		t.Fatalf("a rejected PUT changed the priority items: enabled=%v ordinary_after=%d",
			h.PriorityItemsEnabled(), h.PriorityItemsOrdinaryAfter())
	}
}

// Every priority-item key renders in Settings -> Hub -> Hub settings with its
// YAML hint. The two lists are saved as arrays, and an emptied number box
// sends nothing, so it cannot switch the starvation guard off.
func TestPriorityItemsSettingsRenderEveryKey(t *testing.T) {
	html := indexHTML(t)
	body := extractJSFunction(t, html, "renderHubSettingsParity")
	for _, c := range []struct{ leaf, key string }{
		{"enabled", "priority_items_enabled"},
		{"stars", "priority_items_stars"},
		{"star_roles[]", "priority_items_star_roles"},
		{"end_user_issues", "priority_items_end_user_issues"},
		{"min_label_priority", "priority_items_min_label_priority"},
		{"labels[]", "priority_items_labels"},
	} {
		if !strings.Contains(body, "('"+c.key+"', ") || !strings.Contains(body, "'"+priorityItemsYAML+c.leaf+"'") {
			t.Errorf("%s%s has no Hub control with its YAML hint", priorityItemsYAML, c.leaf)
		}
	}
	if !strings.Contains(body, "yamlHint('"+priorityItemsYAML+"ordinary_after')") ||
		!strings.Contains(body, `data-arg1="priority_items_ordinary_after" data-arg-types="s,s,V"`) {
		t.Errorf("%sordinary_after has no number control that sends nothing when emptied", priorityItemsYAML)
	}
	if !strings.Contains(body, `data-change-action="markCSVDirty" data-arg0="hub" data-arg1="${key}" data-arg-types="s,s,w"`) {
		t.Error("the priority item lists are not saved as arrays through markCSVDirty")
	}
}

// With the control in place the seven keys leave the Settings parity
// allowlist; the parity check then passes for them only because the Settings
// page names each one.
func TestPriorityItemsSettingsLeftTheParityAllowlist(t *testing.T) {
	data, err := os.ReadFile("settings_parity_allowlist.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, priorityItemsYAML) {
			t.Errorf("settings_parity_allowlist.txt still allowlists %q; the control exists now", trimmed)
		}
	}
}
