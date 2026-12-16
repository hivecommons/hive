package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// TestModelAllowlistRowHidesPatternsFromContributors is the #24279 acceptance
// case: with readable names set, a read-only viewer's "Model allowlist" row shows
// the names and not the stored /regex/, while a viewer who can edit the hub
// settings can still reach the pattern behind a collapsed "Show patterns".
func TestModelAllowlistRowHidesPatternsFromContributors(t *testing.T) {
	page := renderContributePage(t)
	if !strings.Contains(page, "['Model allowlist',ccModelAllowlistCell(p,adminEnabled)]") {
		t.Fatal("renderPolicy does not render the Model allowlist row through ccModelAllowlistCell gated on adminEnabled")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed: ccModelAllowlistCell was not executed")
	}
	script := `
const assert = require('node:assert/strict');
` + extractJSFunc(t, page, "function esc(s){") + "\n" +
		jsFunc(t, page, "ccModelAllowlistCell") + `
const pattern = '/(claude-opus|claude-sonnet)-.*/';
const named = {
  reject_unknown_models: true,
  allow_models: [pattern],
  model_notice: {models_enforced: true, models_are_patterns: false, models: ['Claude Opus', 'Claude Sonnet']},
};
// Read-only viewer: names only, no pattern, no toggle.
const reader = ccModelAllowlistCell(named, false);
assert.ok(reader.startsWith('strict &middot; '), reader);
assert.ok(reader.includes('Claude Opus, Claude Sonnet'), reader);
assert.ok(!reader.includes('claude-opus|'), reader);
assert.ok(!reader.includes('Show patterns'), reader);
// Owner / read-write: names in the row, pattern reachable behind a collapsed toggle.
const owner = ccModelAllowlistCell(named, true);
assert.ok(owner.includes('Claude Opus, Claude Sonnet'), owner);
assert.ok(owner.includes('<details class="ops-model-patterns"><summary class="ops-note">Show patterns</summary>'), owner);
assert.ok(!owner.includes('<details class="ops-model-patterns" open'), owner);
assert.ok(owner.includes('claude-opus|'), owner);
// No readable names: the row keeps the stored list, as the accepted-models box does.
const bare = {allow_models: [pattern], model_notice: {models_enforced: true, models_are_patterns: true, models: [pattern]}};
assert.equal(ccModelAllowlistCell(bare, false), esc(pattern));
assert.equal(ccModelAllowlistCell({allow_models: []}, true), '&mdash;');
const guided = {
  ...bare,
  reject_unknown_models: true,
  model_notice: {...bare.model_notice, model_guidance: 'Use an accepted family.', models: ['claude-*']},
};
const guidedReader = ccModelAllowlistCell(guided, false);
assert.ok(guidedReader.includes('Use an accepted family.'), guidedReader);
assert.ok(guidedReader.includes('claude-*'), guidedReader);
assert.ok(!guidedReader.includes('claude-opus|'), guidedReader);
const guidedOwner = ccModelAllowlistCell(guided, true);
assert.ok(guidedOwner.includes('Show patterns'), guidedOwner);
assert.ok(guidedOwner.includes('claude-opus|'), guidedOwner);
`
	if out, err := exec.Command("node", "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("ccModelAllowlistCell check failed: %v\n%s", err, strings.TrimSpace(string(out)))
	}
}
