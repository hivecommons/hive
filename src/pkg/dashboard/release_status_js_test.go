package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// These tests lift renderReleaseStatus out of the embedded bundle and run it
// under node, so the panel copy an operator reads is executed, not merely
// pattern-matched. They pin the fix for a hub-managed hive running a moving
// branch tag: the channel must come from the hub's desired channel, and the
// panel must never say "unknown" or "Selection unavailable" when that target
// is known.

func releaseStatusHarness(t *testing.T, html string) string {
	t.Helper()
	return strings.Join([]string{
		"const assert = require('assert');",
		"const el = { hidden: false, innerHTML: '' };",
		"global.document = { getElementById(id) { return id === 'release-status' ? el : null; } };",
		jsFunc(t, html, "escapeHtml"),
		jsFunc(t, html, "versionShortSHA"),
		jsFunc(t, html, "relativeAge"),
		jsFunc(t, html, "renderReleaseStatus"),
	}, "\n")
}

func runReleaseStatusScript(t *testing.T, script string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — renderReleaseStatus was NOT executed by this run")
	}
	if out, err := runNodeStdin(node, script); err != nil {
		t.Fatalf("node failed: %v\n%s", err, out)
	}
}

func TestReleaseStatusJsRendersHubDesiredChannel(t *testing.T) {
	html := indexHTML(t)
	runReleaseStatusScript(t, releaseStatusHarness(t, html)+`
renderReleaseStatus({
  channel: {
    resolved: true, channel: 'edge', desiredChannel: 'edge', imageTag: 'v6-latest',
    selectorEnabled: true, selectorDetail: 'Choose stable, candidate, or edge.'
  },
  attempt: {
    state: 'succeeded', superseded: true, runningCommit: '6b79e9e',
    rolledExternally: true, runningSince: new Date().toISOString()
  }
});
const h = el.innerHTML;
assert.ok(h.includes('Channel <strong>edge</strong>'), h);
assert.ok(h.includes('(desired; running image tag <code>v6-latest</code>)'), h);
assert.ok(!h.includes('Channel <strong>unknown</strong>'), h);
assert.ok(!h.includes('Selection unavailable'), h);
assert.ok(h.includes('release-channel-select'), h);
assert.ok(h.includes('Rolled externally') || h.includes('rolled externally'), h);
`)
}

func TestReleaseStatusJsKeepsDesiredChannelWhenSelectorCannotRender(t *testing.T) {
	html := indexHTML(t)
	runReleaseStatusScript(t, releaseStatusHarness(t, html)+`
renderReleaseStatus({
  channel: {
    resolved: true, channel: 'edge', desiredChannel: 'edge', imageTag: 'v6-latest',
    selectorEnabled: false, selectorDetail: 'Selection is unavailable on this surface.'
  },
  attempt: { state: 'never' }
});
const h = el.innerHTML;
// A known hub target must never be described as unavailable, even when this
// surface cannot draw the switch control.
assert.ok(h.includes('Channel <strong>edge</strong>'), h);
assert.ok(!h.includes('Selection unavailable'), h);
`)
}
