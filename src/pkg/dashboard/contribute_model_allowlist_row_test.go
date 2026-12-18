package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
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

// TestModelAllowlistRowFromFleetPayload is the #24561 regression: it renders the
// row from what GET /api/contribute/fleet really sends each viewer. The test
// above hands the function a pattern the server had stopped sending, so it kept
// passing while owners could no longer see their own allowlist.
func TestModelAllowlistRowFromFleetPayload(t *testing.T) {
	srv := newFullServer(t)
	srv.authToken = "dashboard-secret"
	hub := &srv.deps.Config.Hub
	hub.ContributeRejectUnknownModels = true
	hub.ContributeAllowModels = []string{`/(claude-(opus|sonnet)-5|gpt-6(\.\d+)?-sol)/`, `/^deepseek-v\d+$/`}

	policyFor := func(role string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/contribute/fleet", nil)
		if role != "" {
			req.Header.Set("X-Hive-Role", role)
		}
		rec := httptest.NewRecorder()
		srv.handleContributeFleet(rec, req)
		var resp struct {
			Policy json.RawMessage `json:"policy"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("role %q: %v", role, err)
		}
		return string(resp.Policy)
	}
	allowed := func(policy string) []string {
		t.Helper()
		var p ContributeAdmissionPolicy
		if err := json.Unmarshal([]byte(policy), &p); err != nil {
			t.Fatal(err)
		}
		if (p.ModelNamesWarning != "") != (len(p.AllowModels) > 0) {
			t.Errorf("the owner warning should travel with the stored patterns: %s", policy)
		}
		return p.AllowModels
	}

	for _, role := range []string{config.RoleOwner, config.RoleReadWrite} {
		if got := allowed(policyFor(role)); !slices.Equal(got, hub.ContributeAllowModels) {
			t.Errorf("role %q sees allowlist %q, want every stored pattern", role, got)
		}
	}
	for _, role := range []string{"", config.RoleRead, config.RoleMerger} {
		if got := allowed(policyFor(role)); len(got) != 0 {
			t.Errorf("role %q must not receive a regex, got %q", role, got)
		}
	}

	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed: ccModelAllowlistCell was not executed")
	}
	page := renderContributePage(t)
	script := `
const assert = require('node:assert/strict');
` + extractJSFunc(t, page, "function esc(s){") + "\n" +
		jsFunc(t, page, "ccModelAllowlistCell") + `
const owner = ccModelAllowlistCell(` + policyFor(config.RoleOwner) + `, true);
assert.ok(owner.includes('Show patterns'), owner);
assert.ok(owner.includes('deepseek-v'), owner);
assert.ok(owner.includes('/#settings/hub.contribute_accepted_model_names[]'), owner);
const reader = ccModelAllowlistCell(` + policyFor("") + `, false);
assert.ok(reader.includes('claude-opus-5, claude-sonnet-5, gpt-6-sol'), reader);
assert.ok(reader.includes('Ask a maintainer which ones.'), reader);
assert.ok(!reader.includes('Show patterns') && !reader.includes('deepseek-v') && !reader.includes('#settings/'), reader);
// A list that is complete needs no guidance, and must not fall back to a dash.
const full = {reject_unknown_models: true, model_notice: {models_enforced: true, models_are_patterns: true, models: ['claude-opus-5']}};
assert.equal(ccModelAllowlistCell(full, false), 'strict &middot; claude-opus-5');
`
	if out, err := exec.Command("node", "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("Model allowlist row check failed: %v\n%s", err, strings.TrimSpace(string(out)))
	}
}

// TestModelAllowlistRowUnenforced is the #24637 regression: with a stored
// /regex/ allowlist and Reject Unknown Models off, the owner's row said nothing
// about enforcement and printed every raw pattern inline.
func TestModelAllowlistRowUnenforced(t *testing.T) {
	srv := newFullServer(t)
	srv.authToken = "dashboard-secret"
	hub := &srv.deps.Config.Hub
	hub.ContributeRejectUnknownModels = false
	hub.ContributeAllowModels = []string{`/(claude-(opus|sonnet)-5|gpt-6(\.\d+)?-sol)/`, `/^deepseek-v\d+$/`}

	policyFor := func(role string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/contribute/fleet", nil)
		if role != "" {
			req.Header.Set("X-Hive-Role", role)
		}
		rec := httptest.NewRecorder()
		srv.handleContributeFleet(rec, req)
		var resp struct {
			Policy json.RawMessage `json:"policy"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("role %q: %v", role, err)
		}
		return string(resp.Policy)
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed: ccModelAllowlistCell was not executed")
	}
	ownerSpelled := policyFor(config.RoleOwner)
	readerPolicy := policyFor("")
	hub.ContributeAcceptedModelNames = []string{"Claude Opus 5", "DeepSeek V4"}
	ownerNamed := policyFor(config.RoleOwner)

	page := renderContributePage(t)
	script := `
const assert = require('node:assert/strict');
` + extractJSFunc(t, page, "function esc(s){") + "\n" +
		jsFunc(t, page, "ccModelAllowlistCell") + `
// Text outside the collapsed "Show patterns" element.
function inline(html){return html.replace(/<details class="ops-model-patterns">[\s\S]*?<\/details>/g, '');}
const off = 'not enforced (Reject Unknown Models is off)';

const owner = ccModelAllowlistCell(` + ownerSpelled + `, true);
assert.ok(owner.startsWith(off), owner);
assert.ok(!owner.startsWith('strict'), owner);
assert.ok(owner.includes('<details class="ops-model-patterns"><summary class="ops-note">Show patterns</summary>'), owner);
assert.ok(owner.includes('deepseek-v'), owner);
assert.ok(!inline(owner).includes('/'), owner);
assert.ok(inline(owner).includes('claude-opus-5, claude-sonnet-5, gpt-6-sol'), owner);

const named = ccModelAllowlistCell(` + ownerNamed + `, true);
assert.ok(named.startsWith(off), named);
assert.ok(inline(named).includes('Claude Opus 5, DeepSeek V4'), named);
assert.ok(!inline(named).includes('/'), named);
assert.ok(named.includes('Show patterns'), named);

const reader = ccModelAllowlistCell(` + readerPolicy + `, false);
assert.equal(reader, '&mdash;');
`
	if out, err := exec.Command("node", "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("unenforced Model allowlist row check failed: %v\n%s", err, strings.TrimSpace(string(out)))
	}
}
