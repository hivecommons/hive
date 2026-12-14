package adminmcp

import (
	"strings"
	"testing"
)

// project.plain_text_agent_footer is on governor.general_settings, the
// operation for the endpoint the General tab toggle saves through (#21980).
func TestGovernorGeneralSettingsWritesPlainTextAgentFooter(t *testing.T) {
	op := mustOp(t, WriteOpGovernorGeneralSettings)
	props, _ := op.InputSchema()["properties"].(map[string]any)
	prop, _ := props["plain_text_agent_footer"].(map[string]any)
	if prop["type"] != "boolean" || !strings.Contains(prop["description"].(string), "project.plain_text_agent_footer") {
		t.Fatalf("schema for plain_text_agent_footer = %v", prop)
	}

	p := &govGeneralProvider{settings: govGeneralFixture()}
	h := govGeneralHandler(p)
	preview, id := capPreview(t, h, WriteOpGovernorGeneralSettings, map[string]any{"plain_text_agent_footer": true})
	if got := bodyJSON(t, preview.Request.Body); got != `{"plain_text_agent_footer":true}` {
		t.Fatalf("body = %s, want only plain_text_agent_footer", got)
	}
	effects := strings.Join(preview.Effects, "\n")
	for _, want := range []string{"plain_text_agent_footer: off → on", "without the emoji", "launched after this"} {
		if !strings.Contains(effects, want) {
			t.Errorf("effects lack %q:\n%s", want, effects)
		}
	}
	if isWidening(preview) {
		t.Errorf("a footer format change must not read as widening: %s", preview.WideningDisclosure)
	}
	govGeneralConfirm(t, h, id)
	if len(p.requests) != 1 || bodyJSON(t, p.requests[0].Body) != `{"plain_text_agent_footer":true}` {
		t.Fatalf("executed %+v", p.requests)
	}

	fixture := govGeneralFixture()
	fixture["plain_text_agent_footer"] = true
	h = govGeneralHandler(&govGeneralProvider{settings: fixture})
	off, _ := capPreview(t, h, WriteOpGovernorGeneralSettings, map[string]any{"plain_text_agent_footer": false})
	if isWidening(off) || bodyJSON(t, off.Request.Body) != `{"plain_text_agent_footer":false}` {
		t.Fatalf("turning it off: widening=%v body=%s", isWidening(off), bodyJSON(t, off.Request.Body))
	}
}
