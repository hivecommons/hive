package hub

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

// The hub header's right side used to scatter the branch badge, the commit,
// the auto toggle and the two upgrade kill switches across the bar. That made
// the row read as jumbled and forced the bar taller than the rest of the
// chrome. They now live behind one labelled button: the bar shows the version
// at rest, and the dropdown stacks each control on its own row. These tests
// pin the structure, the accessible wiring and the slimmer height token,
// because none of it is visible to the Go compiler.

// TestHubBuildControlIsOneLabelledButton pins the single-control invariant:
// one real <button> with an accessible name owns the whole cluster.
func TestHubBuildControlIsOneLabelledButton(t *testing.T) {
	html := dashScript(t)
	for _, want := range []string{
		`el.innerHTML = '<div class="hub-build" id="hub-build">'`,
		`'<button type="button" class="hub-build-btn" id="hub-build-toggle" '`,
		`aria-expanded="false" aria-controls="hub-build-panel" `,
		`aria-label="Build and upgrade controls"`,
		`'<div class="hub-build-panel" id="hub-build-panel" role="group" '`,
		`function setHubBuildOpen(open)`,
		`btn.setAttribute('aria-expanded', open ? 'true' : 'false');`,
		`if (ev.key !== 'Escape' && ev.key !== 'Esc') return;`,
		`if (panel && !panel.hidden) { ev.preventDefault(); setHubBuildOpen(false); }`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("the build control is missing %q; it must stay one keyboard-operable labelled button", want)
		}
	}
	// The old loose header pieces must not come back: they are what squeezed
	// the bar and left the right side unreadable.
	for _, gone := range []string{
		"hubBranchPill",
		"hubAutoCheck",
		"upgradePauseClusterHTML",
	} {
		if strings.Contains(html, gone) {
			t.Errorf("dashboardHTML still references %q, so the right side is not one compact control", gone)
		}
	}
}

// TestHubBuildPanelHasOneRowPerControl drives the shipped panel builder under
// node: every control gets its own labelled row, in order, and the rows follow
// the same gating the header always used.
func TestHubBuildPanelHasOneRowPerControl(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH; the build panel structure was NOT executed by this run")
	}
	html := dashScript(t)
	script := strings.Join([]string{
		"function esc(s) { return String(s == null ? '' : s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;'); }",
		"function escAttr(s) { return esc(s).replace(/\"/g, '&quot;').replace(/'/g, '&#39;'); }",
		"var _releaseTrackingDisabled = false, _hubSelfHosted = false;",
		"var _upgradePause = {hub: {paused: false}, spokes: {paused: false}};",
		jsFunc(t, "hubBuildRowHTML"),
		jsFunc(t, "upgradePauseToggleHTML"),
		jsFunc(t, "upgradePauseRowsHTML"),
		jsFunc(t, "hubBuildPanelHTML"),
		"var ctx = {hash: 'd4bb543a6cb2afd84d8f7c70c23f990e3ec0c2f8', branch: 'v6', msg: 'm', latest: 'abc1234', healthy: true, latestUnknown: false, statusIcon: '', upgradeBtn: '', isAdmin: true, showAuto: true, auto: false};",
		"var out = {admin: hubBuildPanelHTML(ctx)};",
		"out.autoOn = hubBuildPanelHTML(Object.assign({}, ctx, {auto: true}));",
		"out.member = hubBuildPanelHTML(Object.assign({}, ctx, {isAdmin: false, showAuto: false}));",
		"_releaseTrackingDisabled = true; _hubSelfHosted = true;",
		"out.inert = hubBuildPanelHTML(ctx);",
		"process.stdout.write(JSON.stringify(out));",
	}, "\n")
	stdout, err := exec.Command(node, "-e", script).Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			t.Fatalf("node failed: %v\nstderr:\n%s", err, ee.Stderr)
		}
		t.Skipf("node unavailable: %v", err)
	}
	var out map[string]string
	if err := json.Unmarshal(stdout, &out); err != nil {
		t.Fatalf("bad JSON from node: %v\ngot: %s", err, stdout)
	}

	admin := out["admin"]
	wantRows := []string{
		"hub-build-row-commit",
		"hub-build-row-auto",
		"hub-build-row-hub-upgrades",
		"hub-build-row-spokes-upgrades",
	}
	if n := strings.Count(admin, `class="hub-build-row `); n != len(wantRows) {
		t.Fatalf("admin panel has %d rows, want %d (one per control):\n%s", n, len(wantRows), admin)
	}
	last := -1
	for _, row := range wantRows {
		if n := strings.Count(admin, row); n != 1 {
			t.Fatalf("panel row %q appears %d times, want exactly 1:\n%s", row, n, admin)
		}
		if i := strings.Index(admin, row); i < last {
			t.Fatalf("panel row %q is out of order; controls must read commit, auto, hub, spoke:\n%s", row, admin)
		} else {
			last = i
		}
	}
	// Every row carries both a label and a value: a row without them is the
	// squeezed badge pair the dropdown replaced.
	if labels, values := strings.Count(admin, "hub-build-row-label"), strings.Count(admin, "hub-build-row-value"); labels != len(wantRows) || values != len(wantRows) {
		t.Fatalf("panel rows have %d labels and %d values, want %d each:\n%s", labels, values, len(wantRows), admin)
	}
	if !strings.Contains(admin, "d4bb543a6cb2afd84d8f7c70c23f990e3ec0c2f8") {
		t.Error("the commit row must carry the FULL commit, not the short one shown at rest")
	}
	if !strings.Contains(admin, ">Off<") {
		t.Error("the auto row does not state the current auto-upgrade state")
	}
	if !strings.Contains(out["autoOn"], "checked ") || !strings.Contains(out["autoOn"], ">On<") {
		t.Error("the auto row does not reflect an enabled auto-upgrade")
	}
	// A non-admin gets only the commit row: the toggles control nothing for
	// them, so rendering them would be a dead control.
	if strings.Contains(out["member"], "hub-build-row-auto") || strings.Contains(out["member"], "hub-build-row-hub-upgrades") {
		t.Errorf("a non-admin panel renders admin-only controls:\n%s", out["member"])
	}
	if !strings.Contains(out["member"], "hub-build-row-commit") {
		t.Error("a non-admin panel must still show the commit")
	}
	// With tracking off and a self-hosted hub neither kill switch controls
	// anything; the commit row survives, the upgrade rows do not.
	if strings.Contains(out["inert"], "hub-build-row-hub-upgrades") || strings.Contains(out["inert"], "hub-build-row-spokes-upgrades") {
		t.Errorf("an inert panel still renders kill-switch rows:\n%s", out["inert"])
	}
}

// TestHubBuildControlOpensAndCloses runs the shipped open/close functions
// against a minimal fake DOM. aria-expanded must always mirror visibility, and
// focus must move into the panel on open and back to the button on close, so
// keyboard users are never stranded.
func TestHubBuildControlOpensAndCloses(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH; the build control's open/close behavior was NOT executed by this run")
	}
	html := dashScript(t)
	script := strings.Join([]string{
		"var btn = {attrs: {}, focused: false, setAttribute: function(k, v) { this.attrs[k] = v; }, focus: function() { this.focused = true; }};",
		"var first = {focused: false, focus: function() { this.focused = true; }};",
		"var panel = {hidden: true, querySelector: function() { return first; }};",
		"var document = {getElementById: function(id) { return id === 'hub-build-toggle' ? btn : (id === 'hub-build-panel' ? panel : null); }};",
		jsFunc(t, "setHubBuildOpen"),
		jsFunc(t, "toggleHubBuildPanel"),
		"var out = {};",
		"setHubBuildOpen(true); out.opened = {hidden: panel.hidden, expanded: btn.attrs['aria-expanded'], focused: first.focused};",
		"setHubBuildOpen(false); out.closed = {hidden: panel.hidden, expanded: btn.attrs['aria-expanded'], buttonFocused: btn.focused};",
		"toggleHubBuildPanel(); out.toggled = {hidden: panel.hidden, expanded: btn.attrs['aria-expanded']};",
		"process.stdout.write(JSON.stringify(out));",
	}, "\n")
	stdout, err := exec.Command(node, "-e", script).Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			t.Fatalf("node failed: %v\nstderr:\n%s", err, ee.Stderr)
		}
		t.Skipf("node unavailable: %v", err)
	}
	var out map[string]struct {
		Hidden        bool   `json:"hidden"`
		Expanded      string `json:"expanded"`
		Focused       bool   `json:"focused"`
		ButtonFocused bool   `json:"buttonFocused"`
	}
	if err := json.Unmarshal(stdout, &out); err != nil {
		t.Fatalf("bad JSON from node: %v\ngot: %s", err, stdout)
	}
	opened, closed, toggled := out["opened"], out["closed"], out["toggled"]
	if opened.Hidden || opened.Expanded != "true" || !opened.Focused {
		t.Errorf("opening did not show the panel, set aria-expanded=true and move focus: %+v", opened)
	}
	if !closed.Hidden || closed.Expanded != "false" || !closed.ButtonFocused {
		t.Errorf("closing did not hide the panel, set aria-expanded=false and return focus: %+v", closed)
	}
	if toggled.Hidden || toggled.Expanded != "true" {
		t.Errorf("the button toggle did not open a closed panel: %+v", toggled)
	}
}

// headerCSSRule returns the base (four-space indented) declaration block for
// sel. cssRule tries the media-query indent first, and the header selectors
// are overridden inside @media, so it would hand back the narrow-screen rule.
func headerCSSRule(t *testing.T, sel string) string {
	t.Helper()
	i := strings.Index(dashboardHTML, "\n    "+sel+" {")
	if i < 0 {
		t.Fatalf("base CSS rule %q not found in dashboard.html", sel)
	}
	rest := dashboardHTML[i:]
	return rest[:strings.Index(rest, "}")]
}

// TestHubNavbarHeightTokenIsSlim pins the compact bar: the header height is
// driven by a named token on the 8px grid, Logout matches the build control's
// height, and neither falls back to raw pixel or the old sp-6 padding.
func TestHubNavbarHeightTokenIsSlim(t *testing.T) {
	html := dashScript(t)
	if !strings.Contains(html, "--hub-header-pad-y: var(--sp-4);") {
		t.Error("the header height token is not the slimmer --sp-4 (8px) on the grid")
	}
	if !strings.Contains(html, "--hub-header-control-h: var(--sp-9);") {
		t.Error("the shared control-height token is missing")
	}
	header := headerCSSRule(t, ".site-header")
	if !strings.Contains(header, "padding: var(--hub-header-pad-y)") {
		t.Errorf("the header height no longer comes from the named token:\n%s", header)
	}
	if strings.Contains(header, "padding: var(--sp-6)") {
		t.Error("the header still pads with the old taller --sp-6 (16px) token")
	}
	build := headerCSSRule(t, ".hub-build-btn")
	if !strings.Contains(build, "min-height: var(--hub-header-control-h)") {
		t.Errorf("the build control does not use the shared control height:\n%s", build)
	}
	logout := headerCSSRule(t, ".header-link")
	if !strings.Contains(logout, "min-height: var(--hub-header-control-h)") {
		t.Errorf("Logout does not match the build control height:\n%s", logout)
	}
	if strings.Contains(logout, "padding: .72rem 1rem") {
		t.Error("Logout still uses the old taller raw padding")
	}
}
