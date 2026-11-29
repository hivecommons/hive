package adminmcp

import (
	"net/http"
	"strings"
	"testing"
)

// issues.write_for_floor_tier is on governor.general_settings, the operation
// for the endpoint the General tab toggle saves through: settings_read
// section general_advanced shows it, and the operation previews and sends it.
func TestGovernorGeneralSettingsWritesWriteForFloorTier(t *testing.T) {
	found := false
	for _, f := range GovernorGeneralSettingsFields() {
		if f == "write_for_floor_tier" {
			found = true
		}
	}
	if !found {
		t.Fatalf("governor.general_settings does not accept write_for_floor_tier: %v", GovernorGeneralSettingsFields())
	}
	op := mustOp(t, WriteOpGovernorGeneralSettings)
	props, _ := op.InputSchema()["properties"].(map[string]any)
	prop, _ := props["write_for_floor_tier"].(map[string]any)
	if prop["type"] != "boolean" || !strings.Contains(prop["description"].(string), "issues.write_for_floor_tier") ||
		!strings.Contains(prop["description"].(string), "never changes who may take") ||
		!strings.Contains(prop["description"].(string), "never blocks or drops an issue") {
		t.Fatalf("schema for write_for_floor_tier = %v", prop)
	}

	p := &govGeneralProvider{settings: govGeneralFixture()}
	h := govGeneralHandler(p)
	preview, id := capPreview(t, h, WriteOpGovernorGeneralSettings, map[string]any{"write_for_floor_tier": true})
	if preview.Request.Method != http.MethodPut || preview.Request.Path != "/api/config/governor/general-advanced" {
		t.Fatalf("request = %s %s", preview.Request.Method, preview.Request.Path)
	}
	if got := bodyJSON(t, preview.Request.Body); got != `{"write_for_floor_tier":true}` {
		t.Fatalf("body = %s, want only write_for_floor_tier", got)
	}
	effects := strings.Join(preview.Effects, "\n")
	for _, want := range []string{"write_for_floor_tier: off → on", "changes issue wording only", "never blocks or drops an issue", "next kick and the next issue request"} {
		if !strings.Contains(effects, want) {
			t.Errorf("effects lack %q:\n%s", want, effects)
		}
	}
	if isWidening(preview) {
		t.Errorf("turning the switch on must not read as widening: %s", preview.WideningDisclosure)
	}
	govGeneralConfirm(t, h, id)
	if len(p.requests) != 1 || bodyJSON(t, p.requests[0].Body) != `{"write_for_floor_tier":true}` {
		t.Fatalf("executed %+v", p.requests)
	}

	// Off again: still not widening, and only the field is sent.
	fixture := govGeneralFixture()
	fixture["write_for_floor_tier"] = true
	h = govGeneralHandler(&govGeneralProvider{settings: fixture})
	off, _ := capPreview(t, h, WriteOpGovernorGeneralSettings, map[string]any{"write_for_floor_tier": false})
	if isWidening(off) || bodyJSON(t, off.Request.Body) != `{"write_for_floor_tier":false}` {
		t.Fatalf("turning it off: widening=%v body=%s", isWidening(off), bodyJSON(t, off.Request.Body))
	}
}
