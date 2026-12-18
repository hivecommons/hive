package hub

import (
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// The self-service registration form (#18060, #18145) lives entirely inside
// the dashboardHTML raw string, so there is no Go function to exercise. These
// tests guard the wiring: the status call that gates the feature, both CTA
// hooks, the modal and its one-time key panel, the three snippet tabs, and
// the owner's list with Rotate and Remove. They also pin the invariants the
// RFC cares about: no key placeholder in the asset, the key panel is emptied
// on close, and the flag-off path still links to the self-host guide.

// TestDashboardSelfServiceUXSymbols asserts every function the markup or the
// init path reaches for is defined and called. A typo is invisible to the Go
// compiler and only shows up as a dead click in the browser.
func TestDashboardSelfServiceUXSymbols(t *testing.T) {
	html := dashScript(t)
	for _, fn := range []string{
		"loadSelfServiceStatus",
		"selfServiceCtaClick",
		"openSelfServiceModal",
		"closeSelfServiceModal",
		"selfServiceClearKeyPanel",
		"submitSelfService",
		"selfServiceErrorMessage",
		"renderSelfServiceKey",
		"selfServiceCopy",
		"selfServiceTab",
		"loadSelfServiceHives",
		"renderSelfServiceList",
		"rotateSelfServiceHive",
		"removeSelfServiceHive",
		"selfServiceActionBadges",
		"queueSelfServiceOwnerAction",
		"upgradeSelfServiceHive",
		"restartSelfServiceHive",
		"breakerSelfServiceHive",
		"selfServiceBuild",
		"selfServiceBuildLine",
	} {
		if !strings.Contains(html, "function "+fn+"(") &&
			!strings.Contains(html, "async function "+fn+"(") {
			t.Errorf("dashboardHTML is missing a definition for %s()", fn)
		}
		if strings.Count(html, fn+"(") < 2 {
			t.Errorf("dashboardHTML defines %s() but never calls it", fn)
		}
	}
}

// TestDashboardSelfServiceUXMarkup asserts the elements the JS reaches for by
// id are present: getElementById returning null is a silent no-op.
func TestDashboardSelfServiceUXMarkup(t *testing.T) {
	html := dashScript(t)
	for _, id := range []string{
		`id="btn-register-hive"`,
		`id="selfservice-modal"`,
		`id="ss-title"`,
		`id="ss-form-panel"`,
		`id="ss-prefix"`,
		`id="ss-name"`,
		`id="ss-org"`,
		`id="ss-repos"`,
		`id="ss-dash"`,
		`id="ss-error"`,
		`id="ss-cap"`,
		`id="ss-key-panel"`,
		`id="ss-close"`,
		`id="ss-submit"`,
		`id="selfservice-section"`,
		`id="selfservice-list"`,
		`id="selfservice-cap"`,
	} {
		if !strings.Contains(html, id) {
			t.Errorf("dashboardHTML is missing element %s", id)
		}
	}
}

// TestDashboardSelfServiceUXAPIWiring asserts the asset talks to exactly the
// routes selfservice_api.go registers, and that the status call is what gates
// the feature.
func TestDashboardSelfServiceUXAPIWiring(t *testing.T) {
	html := dashScript(t)
	for _, want := range []string{
		`fetch('/api/hub/selfservice/status')`,
		`fetch('/api/hub/selfservice/hives')`,
		`fetch('/api/hub/selfservice/hives', {`,
		`method: 'POST'`,
		`/rotate', { method: 'POST' }`,
		`{ method: 'DELETE' }`,
		/* The owner-action buttons (#24791) POST to the action route the
		   selfservice_api.go registers. */
		`'/action', {`,
		`loadSelfServiceStatus();`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("dashboardHTML is missing %q", want)
		}
	}
	for _, status := range []string{"case 400:", "case 403:", "case 409:", "case 429:", "case 502:"} {
		if !strings.Contains(html, status) {
			t.Errorf("selfServiceErrorMessage does not map %s", status)
		}
	}
	// The 403 body carries the refused repo; the message must name it.
	if !strings.Contains(html, "data.repo") {
		t.Error("the 403 message does not use the repo the API names")
	}
}

// TestDashboardSelfServiceUXCTAs asserts both "Register your own hive" CTAs
// keep their link to the self-host guide (the flag-off path) and share the
// click hook that opens the form when the flag is on, and that the comments no
// longer claim the operator must issue HIVE_HUB_SECRET as the only path.
func TestDashboardSelfServiceUXCTAs(t *testing.T) {
	html := dashScript(t)
	const hook = `href="/get-started#self-host" onclick="return selfServiceCtaClick(event)"`
	if got := strings.Count(html, hook); got != 2 {
		t.Errorf("expected both Register-your-own-hive CTAs to carry %q, found %d", hook, got)
	}
	if !strings.Contains(html, `if (!_selfService.enabled) return true;`) {
		t.Error("selfServiceCtaClick must let the anchor navigate when the flag is off")
	}
	if strings.Contains(html, "requires a HIVE_HUB_SECRET issued by the hub operator") {
		t.Error("the CTA tooltip still says the operator must issue HIVE_HUB_SECRET")
	}
	if strings.Contains(html, "attaching a self-hosted hive is NOT self-service") {
		t.Error("the CTA comment still says attaching is not self-service; it should describe HIVE_HUB_SELFSERVICE_REGISTRATION")
	}
	if !strings.Contains(html, "HIVE_HUB_SELFSERVICE_REGISTRATION") {
		t.Error("the CTA comment does not name the flag that switches the behaviour")
	}
}

// TestDashboardSelfServiceUXKeyPanel pins the one-time key contract: the key
// is rendered only from the response, the panel is emptied on close, the
// three snippet tabs exist, and nothing in the asset looks like a key.
func TestDashboardSelfServiceUXKeyPanel(t *testing.T) {
	html := dashScript(t)
	for _, want := range []string{
		`key: data.key`,
		`'ss-out-key', r.key || ''`,
		`k.innerHTML = '';`,
		`selfServiceClearKeyPanel();`,
		`shown once and never again`,
		`{ key: 'docker_compose', label: 'Docker Compose' }`,
		`{ key: 'podman', label: 'Podman' }`,
		`{ key: 'kubernetes', label: 'Kubernetes' }`,
		`r.snippets[t.key]`,
		`esc(r.overlap)`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("dashboardHTML is missing %q", want)
		}
	}
	// closeSelfServiceModal must wipe the key panel, not just hide the modal.
	closeIdx := strings.Index(html, "function closeSelfServiceModal()")
	if closeIdx < 0 {
		t.Fatal("closeSelfServiceModal is missing")
	}
	closeBody := html[closeIdx:]
	if end := strings.Index(closeBody, "\n    }\n"); end > 0 {
		closeBody = closeBody[:end]
	}
	if !strings.Contains(closeBody, "selfServiceClearKeyPanel()") {
		t.Error("closeSelfServiceModal does not clear the key panel")
	}
	// The key must never be persisted or logged by the self-service code.
	ssStart := strings.Index(html, "Self-service (byo-) hive registration (#18060, #18145)")
	ssEnd := strings.Index(html, "async function init()")
	if ssStart < 0 || ssEnd < ssStart {
		t.Fatal("cannot locate the self-service script block")
	}
	block := html[ssStart:ssEnd]
	for _, forbidden := range []string{"localStorage", "sessionStorage", "console.log", "console.debug", "console.info"} {
		if strings.Contains(block, forbidden) {
			t.Errorf("self-service script block must not use %s", forbidden)
		}
	}
	// Show/hide is done with classes so the dashboard style ratchet
	// (pkg/dashboard/webstatic) does not grow; the script block and the modal
	// markup must stay free of style attributes.
	modalStart := strings.Index(html, `id="selfservice-modal"`)
	modalEnd := strings.Index(html[modalStart:], `id="access-modal"`)
	if modalStart < 0 || modalEnd < 0 {
		t.Fatal("cannot locate the self-service modal markup")
	}
	for name, chunk := range map[string]string{"script block": block, "modal markup": html[modalStart : modalStart+modalEnd]} {
		if strings.Contains(chunk, "style=") {
			t.Errorf("self-service %s uses a style attribute; use the .ss-* classes", name)
		}
	}
	// No hard-coded key placeholder anywhere in the asset: the raw key comes
	// from the API response and nowhere else.
	placeholder := regexp.MustCompile(`(?i)(HIVE_HEARTBEAT_KEY\s*[:=]\s*["']?[A-Za-z0-9+/_-]{16,}|byo-[a-z0-9-]+-[a-z0-9]+\.[A-Za-z0-9_-]{20,})`)
	if m := placeholder.FindString(html); m != "" {
		t.Errorf("dashboardHTML contains what looks like a hard-coded key: %q", m)
	}
}

// TestDashboardSelfServiceUXEscaping asserts every server-provided string in
// the list and key panel is escaped before it reaches innerHTML.
func TestDashboardSelfServiceUXEscaping(t *testing.T) {
	html := dashScript(t)
	for _, want := range []string{
		`esc(h.id)`,
		`esc(h.org)`,
		`esc((h.repos || []).join(', ')`,
		`escAttr(h.dashboardUrl)`,
		`jsArg(h.id)`,
		`esc(value)`,
		`esc(text)`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("dashboardHTML is missing escaped render %q", want)
		}
	}
}

// TestDashboardSelfServiceUXOwnerActions pins the owner-action buttons
// (#24791): the four buttons exist per row and call their handlers, the
// pending/delivered badges render from the API's pending_actions, every
// server-provided action field is escaped, and the upgrade prompt accepts
// only a channel name or a commit SHA. Each action carries the owner's
// hivectl-signed approval, and the spoke's reported result renders as a badge.
func TestDashboardSelfServiceUXOwnerActions(t *testing.T) {
	html := dashScript(t)
	for _, want := range []string{
		`onclick="upgradeSelfServiceHive('`,
		`onclick="restartSelfServiceHive('`,
		`onclick="breakerSelfServiceHive(' + jsArg(h.id) + ', \'engage\')"`,
		`onclick="breakerSelfServiceHive(' + jsArg(h.id) + ', \'release\')"`,
		`pending_actions`,
		`ss-badge pending`,
		`acknowledged: !!a.acknowledged`,
		`kind: kind, args: args, approval: signed.approval`,
		`result: String(a.result || '')`,
		`hivectl owner-action sign --key-file`,
		`parseSelfServiceOwnerApproval(v, kind, args)`,
		`{ target: value } : { channel: value }`,
		`queueSelfServiceOwnerAction(id, 'breaker', { state: state })`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("dashboardHTML is missing %q", want)
		}
	}
	// Every action field rendered into innerHTML goes through esc().
	for _, want := range []string{
		`esc(a.kind)`,
		`esc(selfServiceAgo(a.requestedAt))`,
		`esc(acts[i].kind)`,
		`escAttr(tip)`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("dashboardHTML is missing escaped action render %q", want)
		}
	}
	// The upgrade prompt must reject anything that is neither a channel name
	// nor a 7-40 hex SHA, so a typo cannot queue an upgrade to nothing.
	if !strings.Contains(html, "/^[0-9a-f]{7,40}$/.test(value)") {
		t.Error("the upgrade prompt does not validate a commit SHA")
	}
}

// TestDashboardSelfServiceUXBuildLine pins the self-hosted build line
// (#24914): the list maps the API's build object, the row renders it, and
// every reported string goes through esc()/escAttr().
func TestDashboardSelfServiceUXBuildLine(t *testing.T) {
	html := dashScript(t)
	for _, want := range []string{
		`build: selfServiceBuild(v.build)`,
		`commitsBehind: (typeof b.commits_behind === 'number')`,
		`upgradeFailed: !!b.upgrade_failed`,
		`selfServiceBuildLine(h) +`,
		`esc(b.gitHash)`,
		`esc(b.version)`,
		`esc(b.channel)`,
		`esc(b.imageTag)`,
		`escAttr(b.upgradeError)`,
		`esc(b.upgradeError)`,
		`up to date`,
		`' behind</span>'`,
		`upgrade failed`,
		`ss-badge fail`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("dashboardHTML is missing %q", want)
		}
	}
}

func TestSelfServiceOwnerSignCommandQuotesArguments(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH; owner-action signing command was not exercised")
	}
	script := npsHubJSFunc(t, dashScript(t), "selfServiceOwnerSignCommand") + `
const assert = require('node:assert/strict');
const _selfServiceHives = [{id: "byo-alice--lab west", owner: "Alice's account"}];
assert.equal(
  selfServiceOwnerSignCommand("byo-alice--lab west", "switch channel", {channel: "owner's choice"}),
  "hivectl owner-action sign --key-file '<owner-key>' --hive 'byo-alice--lab west' --owner 'Alice'\\''s account' --kind 'switch channel' --arg 'channel=owner'\\''s choice'"
);
`
	runDashboardJS(t, node, script)
}
