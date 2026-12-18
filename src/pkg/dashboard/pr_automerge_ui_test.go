package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

func TestPRAutoMergeButtonGatingPinned(t *testing.T) {
	html := indexHTML(t)
	for _, snippet := range []string{
		"function dashboardRoleAtLeast(role, tier)",
		"dashboardRoleAtLeast(window._hiveRole || 'read', 'merger')",
		"p.author.toLowerCase() === window._hiveUser.toLowerCase()",
		"Queue auto-merge",
		"/queue-automerge",
		"_hiveAutoMergeLabel",
	} {
		if !strings.Contains(html, snippet) {
			t.Fatalf("dashboard PR auto-merge UI missing snippet %q", snippet)
		}
	}
}

func TestPRAutoMergeQueueForgeGating(t *testing.T) {
	html := indexHTML(t)
	start := strings.Index(html, "const canQueue = ")
	end := strings.Index(html, "const heldTip = held ? heldReason(p) : '';")
	if start < 0 || end < start {
		t.Fatal("cannot locate PR queue action")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable")
	}
	script := `
const assert = require('node:assert/strict');
const window = {_hiveRole: 'owner', _hiveUser: 'reviewer'};
function dashboardRoleAtLeast(role, tier) { return role === 'owner' || (role === 'merger' && tier === 'merger'); }
function esc(s) { return String(s); }
function reviewPillTip() { return ''; }
function repoPillFilterAttrs() { return ''; }
function waitingElsewhereTip() { return ''; }
const YOUR_TURN_GLYPH = '';
` + extractJSFunc(t, html, "function queueAutoMergeGate(p) {") + `
function render(r, p, held, needsHuman, queued) {
` + html[start:end] + `
  return queueBtn;
}
const pr = {number: 1, author: 'author'};
for (const forge of ['forgejo', 'gitea', 'gitlab', 'unknown']) {
  assert.equal(render({full: 'o/r', forge}, pr, false, false, false), '', forge);
  assert.equal(render({full: 'o/r', forge, forgeUrl: 'https://example.com'}, pr, false, false, true), '', forge);
  assert.match(render({full: 'o/r', forge}, pr, false, true, false), /needs-human/);
}
for (const forge of [undefined, 'github', 'GitHub']) {
  const repo = {full: 'o/r', forge};
  assert.match(render(repo, pr, false, false, false), /data-action="queuePRAutoMerge"/);
  assert.match(render(repo, pr, false, false, true), /Queued for Hive auto-merge/);
  assert.match(render(repo, {...pr, mergeable: 'no'}, false, false, false), /disabled/);
  assert.equal(render(repo, pr, true, false, false), '');
  assert.equal(render(repo, {...pr, author: 'reviewer'}, false, false, false), '');
}
`
	if out, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("queue action forge gating: %v\n%s", err, out)
	}
}
