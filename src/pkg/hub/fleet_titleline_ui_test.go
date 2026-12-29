package hub

import (
	"os"
	"strings"
	"testing"
)

func fleetStaticHTML(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("static/my-hives.html")
	if err != nil {
		t.Fatalf("read fleet static html: %v", err)
	}
	return string(b)
}

func TestFleetTitleLineReusesAccessAvatarHelpers(t *testing.T) {
	html := fleetStaticHTML(t)
	for _, want := range []string{
		"function accessAvatarTitle(a)",
		"function inlineAccessAvatar(a)",
		"function hiveAccessAvatars(h)",
		"return linkedAvatar(uname, INLINE_ACCESS_AVATAR_PX, accessAvatarTitle(a),",
		"hiveNameHTML(h) + hiveAccessAvatars(h)",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("fleet static html missing %q", want)
		}
	}
}

func TestFleetShowsEffectiveCharterAndProvenance(t *testing.T) {
	page := fleetStaticHTML(t)
	if !strings.Contains(jsFuncIn(t, page, "", "renderHives"), "hiveCharterHTML(h)") {
		t.Fatal("fleet rows must render the effective charter")
	}
	// Take the page's esc verbatim. jsFuncIn treats quotes in its regex as strings.
	start, end := strings.Index(page, "function esc(s)"), strings.Index(page, "function escAttr(s)")
	if start < 0 || end <= start {
		t.Fatal("missing fleet HTML escaping helper")
	}
	runNode(t, page[start:end]+jsFuncIn(t, page, "", "hiveCharterHTML")+`
const assert = require("node:assert/strict");
const spoke = {charter: "Images & packaging", charterSource: "spoke"};
assert.match(hiveCharterHTML(spoke), /Spoke charter.*Images &amp; packaging/);
const hub = {
  charter: "Releases <beta>", charterSource: "hub", charterSpoke: spoke.charter,
  charterOverride: {updated_by: "admin <ops>"}
};
const owner = hiveCharterHTML(hub);
assert.match(owner, /Hub override by admin &lt;ops&gt;.*Releases &lt;beta&gt;/);
assert.doesNotMatch(owner, /Images/);
const member = hiveCharterHTML({...hub, charterOverride: {}});
assert.match(member, /Hub override.*Releases &lt;beta&gt;/);
assert.doesNotMatch(member, / by |undefined/);
assert.equal(hiveCharterHTML({...hub, charter: ""}), "");
const restored = hiveCharterHTML({charter: hub.charterSpoke, charterSource: "spoke"});
assert.doesNotMatch(restored, /Hub override|admin/);
assert.equal(restored, hiveCharterHTML(spoke));
assert.equal(hiveCharterHTML({}), "");
`)
}

func TestFleetShowsCadenceAndRosterWarning(t *testing.T) {
	html := fleetStaticHTML(t)
	for _, want := range []string{
		`rs === "working" && a.kickIntervalSec`,
		"function formatCadence(seconds)",
		"function rosterMismatchChipHTML(h)",
		"agent roster mismatch",
		`if (h.agentRosterMismatch && h.agentRosterMismatch.reason) add("agent roster"`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("fleet static html missing %q", want)
		}
	}
}
