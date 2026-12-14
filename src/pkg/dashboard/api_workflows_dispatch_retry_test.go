package dashboard

import (
	"encoding/json"
	"net/http"
	"os/exec"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

type wfRetryListing struct {
	Changed      bool
	HandoffRetry WorkflowHandoffRetryStatus `json:"handoff_retry"`
}

// GET /api/workflows carries workflow.dispatch.handoff_retry and PUT
// /api/workflows/dispatch/retry saves it: owner only, bounded, a zero field
// is the default (hivecommons/hive#20877).
func TestWorkflowHandoffRetryPut(t *testing.T) {
	s := workflowTestServer(t, true)
	cfg := s.deps.Config
	get := func() wfRetryListing {
		t.Helper()
		rec := wfReq(s, http.MethodGet, "/api/workflows", nil, false)
		var out wfRetryListing
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("list: %d %s", rec.Code, rec.Body)
		}
		return out
	}
	r := get().HandoffRetry
	if r.MaxAttempts != 0 || r.Effective.MaxAttempts != config.DefaultWorkflowHandoffMaxAttempts || r.Defaults.CooldownS != 1800 || r.Effective.MaxCooldownS != 14400 ||
		r.Limits.MaxAttempts != config.MaxWorkflowHandoffMaxAttempts || r.Limits.CooldownS != 604800 {
		t.Fatalf("defaults = %+v", r)
	}

	body := map[string]int{"max_attempts": 5, "cooldown_s": 600, "max_cooldown_s": 0}
	if rec := wfReq(s, http.MethodPut, "/api/workflows/dispatch/retry", body, false); rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner: %d %s", rec.Code, rec.Body)
	}
	for _, bad := range []any{"{", map[string]int{"max_attempts": 11}, map[string]int{"cooldown_s": -1}, map[string]int{"max_cooldown_s": 604801}} {
		if rec := wfReq(s, http.MethodPut, "/api/workflows/dispatch/retry", bad, true); rec.Code != http.StatusBadRequest {
			t.Fatalf("bad body %v: %d %s", bad, rec.Code, rec.Body)
		}
	}
	if cfg.Workflow.Dispatch.HandoffRetry != nil {
		t.Fatalf("a refused body wrote the config: %+v", cfg.Workflow.Dispatch.HandoffRetry)
	}

	rec := wfReq(s, http.MethodPut, "/api/workflows/dispatch/retry", body, true)
	var saved wfRetryListing
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &saved) != nil || !saved.Changed {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	if got := cfg.WorkflowHandoffRetry(); got != (config.WorkflowHandoffRetryConfig{MaxAttempts: 5, CooldownS: 600}) {
		t.Fatalf("config = %+v", got)
	}
	if e := saved.HandoffRetry.Effective; e.MaxAttempts != 5 || e.CooldownS != 600 || e.MaxCooldownS != 14400 {
		t.Fatalf("effective = %+v", e)
	}
	if got := get().HandoffRetry; got.MaxAttempts != 5 || got.CooldownS != 600 {
		t.Fatalf("listing after save = %+v", got)
	}
	rec = wfReq(s, http.MethodPut, "/api/workflows/dispatch/retry", body, true)
	var again wfRetryListing
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &again) != nil || again.Changed {
		t.Fatalf("same values again: %d %s", rec.Code, rec.Body)
	}
	// All zero is back to the defaults.
	if rec = wfReq(s, http.MethodPut, "/api/workflows/dispatch/retry", map[string]int{}, true); rec.Code != http.StatusOK || cfg.Workflow.Dispatch.HandoffRetry != nil {
		t.Fatalf("reset: %d %s %+v", rec.Code, rec.Body, cfg.Workflow.Dispatch.HandoffRetry)
	}
}

// The Settings → Repos row: once, under the first bound repository whose
// model hands items to a profile, with a YAML hint and a help mark per
// knob, and the not-started line carries what happens next and what the
// agent last showed.
func TestWorkflowHandoffRetryUI(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		`function renderWorkflowHandoffRetryRow(retry, locked)`,
		`function workflowRetryRowRepo(bindings, dispatch)`,
		`async function setWorkflowHandoffRetry(field, value)`,
		`fetch('/api/workflows/dispatch/retry', {`,
		`data-change-action="setWorkflowHandoffRetry"`,
		`'workflow.dispatch.handoff_retry.max_attempts'`,
		`'workflow.dispatch.handoff_retry.cooldown_s'`,
		`'workflow.dispatch.handoff_retry.max_cooldown_s'`,
		`settingHelpMark('design/workflow-models', 'hand-off-retries', 'Hand-off retries'`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html missing hand-off retry wiring %q", want)
		}
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	script := `const assert = require('assert');
const esc = s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/"/g, '&quot;');
const yamlHint = p => '<span class="settings-yaml-hint">YAML <code>' + esc(p) + '</code></span>';
const settingHelpMark = (page, anchor, label, tip) => '<a class="section-help-mark" data-docs-anchor="' + anchor + '">?</a>';
` + jsFunc(t, html, "workflowDispatchProfilesFor") + jsFunc(t, html, "workflowRetryRowRepo") + jsFunc(t, html, "renderWorkflowHandoffRetryRow") + jsFunc(t, html, "workflowHandoffNote") + `
const dispatch = [{ repo: 'cncf/techdocs', profile: 'techdocs-drafter' }];
assert.strictEqual(workflowRetryRowRepo([{ repo: 'cncf/other' }, { repo: 'cncf/techdocs' }], dispatch), 'cncf/techdocs');
assert.strictEqual(workflowRetryRowRepo([{ repo: 'cncf/other' }], dispatch), '');
const retry = { max_attempts: 5, cooldown_s: 600, effective: { max_attempts: 5, cooldown_s: 600, max_cooldown_s: 14400 },
  defaults: { max_attempts: 3, cooldown_s: 1800, max_cooldown_s: 14400 }, limits: { max_attempts: 10, cooldown_s: 604800, max_cooldown_s: 604800 } };
const row = renderWorkflowHandoffRetryRow(retry, false);
assert.ok(row.indexOf('data-wf-handoff-retry="1"') >= 0, row);
assert.ok(row.indexOf('data-arg0="max_attempts" data-arg-types="s,v"') >= 0, row);
assert.ok(row.indexOf('value="5" placeholder="3"') >= 0, row);
assert.ok(row.indexOf('value="10" placeholder="30"') >= 0, 'cooldown shown in minutes: ' + row);
assert.ok(row.indexOf('value="" placeholder="240"') >= 0, 'unset longest wait shows the default: ' + row);
assert.ok(row.indexOf('in effect: 5 attempts, first wait 10 min, longest 240 min') >= 0, row);
assert.ok(row.indexOf(' disabled ') < 0);
assert.ok(renderWorkflowHandoffRetryRow(retry, true).indexOf(' disabled ') >= 0, 'a non-owner cannot edit');
assert.strictEqual(renderWorkflowHandoffRetryRow(null, false), '');
const note = workflowHandoffNote({ ref: 'cncf/techdocs#335', reason: 'quality ended its turn without opening the pull request', retrying: true,
  next: 'the hive hands it to another agent that qualifies, else back to quality after 30m 0s (attempt 2 of 3)', last_output: 'Drafted it.\nDid not push.' }, 'techdocs-drafter');
assert.ok(note.indexOf('Next: the hive hands it to another agent that qualifies, else back to quality after 30m 0s (attempt 2 of 3).') >= 0, note);
assert.ok(note.indexOf('The agent last showed: Drafted it. Did not push.') >= 0, note);
`
	if out, err := runNodeStdin(node, script); err != nil {
		t.Fatalf("node hand-off retry fixture failed: %v\n%s", err, out)
	}
}
