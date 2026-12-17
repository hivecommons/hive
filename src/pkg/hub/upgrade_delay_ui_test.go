package hub

import (
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

func TestSelfServiceUpgradeDetailsRendering(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable")
	}
	parts := []string{
		"const assert = require('node:assert/strict');",
		"function esc(s) { return String(s).replaceAll('<', '&lt;'); }",
		"function escAttr(s) { return esc(s); }",
		"Date.now = () => Date.parse('2026-12-17T12:02:00Z');",
	}
	for _, name := range []string{"UPGRADE_PROGRESS_LABELS", "UPGRADE_HISTORY_MAX_ROWS"} {
		parts = append(parts, extractHubJSVar(t, dashboardHTML, name)+";")
	}
	// These two declarations end in "; // comment", which extractHubJSVar
	// (it cuts at ";\n") would run past into the next function's header.
	for _, name := range []string{"UPGRADE_STARTED_MIN_SANE_MS", "UPGRADE_ELAPSED_SKEW_TOLERANCE_MS"} {
		parts = append(parts, oneLineHubJSVar(t, name))
	}
	for _, name := range []string{"selfServiceBuild", "selfServiceBuildLine", "selfServiceUpgradeControls", "selfServiceAgo", "hiveUpgradeDraining", "upgradeElapsedMs", "formatUpgradeElapsed", "upgradeProgressLabel", "renderUpgradeHistory"} {
		parts = append(parts, jsFunc(t, name))
	}
	parts = append(parts, `
	const h = {build: selfServiceBuild({
	  channel: 'candidate', upgrading: true, upgrade_started_at: '2026-12-17T12:00:00Z',
	  upgrade_drain_until: '2026-12-17T12:03:00Z',
	  upgrade_details: {runtime: 'podman-quadlet', schedule: 'external',
	    history: [{outcome: 'done', target: 'abc1234', endedAt: '2026-12-16T12:00:00Z', reason: '<reason>'}]}
	})};
	assert.match(selfServiceBuildLine(h), /Delayed/);
	assert.match(selfServiceBuildLine(h), /<summary[^>]*>history<\/summary>/);
	assert.match(selfServiceBuildLine(h), /&lt;reason>/);
	h.build.upgradeDrainUntil = '2026-12-17T12:01:00Z';
	assert.match(selfServiceBuildLine(h), /Upgrading 2m/);
	const controls = selfServiceUpgradeControls(h);
	assert.match(controls, /<select disabled[^>]*>.*<option selected>candidate<\/option>/);
	assert.match(controls, /window not reported/);
	assert.match(controls, /disabled[^>]*>Start now/);
	assert.match(controls, /disabled[^>]*>Move today/);
	assert.equal(selfServiceUpgradeControls({build: selfServiceBuild({version: 'old'})}), '');
	`)
	if out, err := exec.Command(node, "-e", strings.Join(parts, "\n")).CombinedOutput(); err != nil {
		t.Fatalf("self-service upgrade details rendering failed: %v\n%s", err, out)
	}
}

func TestUpgradeDelayWarningRendering(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable")
	}
	parts := []string{
		"const assert = require('node:assert/strict');",
		"function esc(s) { return String(s || ''); }",
		"function escAttr(s) { return esc(s); }",
	}
	for _, name := range []string{"UPGRADE_PROGRESS_PILL_STATES", "UPGRADE_PROGRESS_LABELS", "UPGRADE_HISTORY_MAX_ROWS"} {
		parts = append(parts, extractHubJSVar(t, dashboardHTML, name)+";")
	}
	for _, name := range []string{"upgradeProgressLabel", "upgradeAgentsInTurnText", "formatUpgradeElapsed", "renderUpgradeHistory", "renderUpgradeProgress"} {
		parts = append(parts, jsFunc(t, name))
	}
	parts = append(parts, `
const hold = {trigger: 'window', outcome: 'delayed', reason: 'merge debounce', endedAt: '2026-10-30T13:04:00Z'};
const done = {outcome: 'done', target: 'abc1234', endedAt: '2026-10-30T13:08:00Z'};
const failed = {trigger: 'scheduled', outcome: 'missed', reason: 'ErrImagePull', endedAt: '2026-10-30T13:09:00Z'};
let html = renderUpgradeProgress({upgradeState: {state: 'delayed', reason: 'merge debounce'}, upgradeHistory: [hold]}, false);
assert.match(html, /is-delayed/);
assert.match(html, />Delayed</);
assert.match(html, /merge debounce/);
assert.doesNotMatch(html, /missed|history/);
assert.equal(renderUpgradeProgress({upgradeState: {state: 'done'}, upgradeHistory: [done]}, false), '');
assert.equal(renderUpgradeProgress({upgradeState: {state: 'done'}, upgradeHistory: [hold, done]}, false), '');
assert.equal(renderUpgradeProgress({upgradeState: {state: 'scheduled'}, upgradeHistory: [{...hold, outcome: 'missed'}, done]}, false), '');
assert.equal(renderUpgradeHistory({upgradeHistory: [done, {...failed, endedAt: '2026-10-30T13:00:00Z'}]}), '');
assert.match(renderUpgradeHistory({upgradeHistory: [done, failed]}), /1 missed/);
assert.match(renderUpgradeHistory({upgradeHistory: [failed]}), /ErrImagePull/);
`)
	if out, err := exec.Command(node, "-e", strings.Join(parts, "\n")).CombinedOutput(); err != nil {
		t.Fatalf("upgrade delay rendering failed: %v\n%s", err, out)
	}
}

// oneLineHubJSVar returns the single-line top-level declaration of name,
// through its terminating semicolon, ignoring any trailing comment.
func oneLineHubJSVar(t *testing.T, name string) string {
	t.Helper()
	m := regexp.MustCompile(`(?m)^ {4}var ` + regexp.QuoteMeta(name) + ` = [^;\n]*;`).FindString(dashboardHTML)
	if m == "" {
		t.Fatalf("single-line var %s not found in dashboard.html", name)
	}
	return strings.TrimSpace(m)
}
