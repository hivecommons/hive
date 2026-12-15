package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// The hub executor pickers use the agents' backend/model catalog with a
// reasoning-effort dropdown beside the model, shown only for backends and
// models that offer effort levels; a backend change rebuilds the model
// options and clears model/effort, and a model change clears an effort it
// does not offer (hivecommons/hive#23861).
func TestSpekHubExecutorPickerBehaviour(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — the hub picker rules were NOT executed by this run")
	}
	html := indexHTML(t)
	for _, want := range []string{
		"function spekHubInput(",
		"function spekEffortOptionsHtml(",
		"runs.spektacular.hub_executor.reasoning_effort",
		`id="ext-spektacular-hub-effort-wrap"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("hub picker wiring missing %q", want)
		}
	}
	parts := []string{
		"const assert = require('assert');",
		"const esc = s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/\"/g, '&quot;');",
		"const yamlHint = p => '<code>' + p + '</code>';",
		"const _configState = { data: { features: { spektacularHubExecutorBackend: 'claude', spektacularHubExecutorModel: 'claude-opus-5', spektacularHubExecutorReasoningEffort: 'high' } }, dirty: { features: {} } };",
		"const markDirty = (s, k, v) => { _configState.dirty[s] = _configState.dirty[s] || {}; _configState.dirty[s][k] = v; };",
		"const backendOptionList = () => ['claude', 'copilot', 'codex', 'bob'];",
		"const backendLabel = b => b;",
		"const modelsForBackend = b => b === 'claude' ? [{ value: 'claude-opus-5', label: 'Opus 5' }, { value: 'claude-sonnet-5-5', label: 'Sonnet 5.5' }] : [{ value: 'gpt-x', label: 'gpt-x' }];",
		"const BACKEND_REASONING_EFFORTS = { codex: ['minimal', 'low', 'medium', 'high', 'xhigh'], claude: ['low', 'medium', 'high', 'xhigh', 'max'] };",
		"const MODEL_REASONING_EFFORTS = {};",
		"const MODEL_DEFAULT_REASONING_EFFORTS = {};",
		"const MODEL_SCOPED_EFFORT_BACKENDS = [];",
		"const _els = {};",
		"const document = { getElementById: id => (_els[id] = _els[id] || { innerHTML: '' }) };",
	}
	for _, f := range []string{"reasoningEffortsForAgent", "advertisedDefaultEffort", "spekEffortsFor", "spekEffortOptionsHtml",
		"spekHubBackendOptions", "spekHubModelOptions", "spekHubEffortFieldHtml", "spekHubInput"} {
		parts = append(parts, jsFunc(t, html, f))
	}
	parts = append(parts,
		`const d = spekEffortOptionsHtml('claude', 'claude-opus-5', 'high');`,
		`assert.ok(d.includes('>default</option>') && d.includes('value="high" selected'), d);`,
		`assert.strictEqual(spekEffortOptionsHtml('bob', 'm', ''), '', 'no effort control, no options');`,
		`assert.ok(spekEffortOptionsHtml('codex', 'gpt-x', '').includes('value="minimal"'), 'codex levels offered');`,
		`let fh = spekHubEffortFieldHtml({ spektacularHubExecutorBackend: 'claude', spektacularHubExecutorModel: 'claude-opus-5', spektacularHubExecutorReasoningEffort: 'high' });`,
		`assert.ok(fh.includes('id="ext-spektacular-hub-effort"') && fh.includes('runs.spektacular.hub_executor.reasoning_effort'), fh);`,
		`assert.strictEqual(spekHubEffortFieldHtml({ spektacularHubExecutorBackend: 'bob' }), '');`,
		`assert.ok(spekHubModelOptions('claude', 'custom-1').includes('custom-1 (current)'));`,
		`spekHubInput('backend', 'codex');`,
		`assert.strictEqual(_configState.dirty.features.spektacularHubExecutorModel, ''); assert.strictEqual(_configState.dirty.features.spektacularHubExecutorReasoningEffort, '');`,
		`assert.ok(_els['ext-spektacular-hub-model'].innerHTML.includes('gpt-x'), 'model options rebuilt for the new backend');`,
		`assert.ok(_els['ext-spektacular-hub-effort-wrap'].innerHTML.includes('value="xhigh"'), 'effort options rebuilt for codex');`,
		`spekHubInput('backend', 'claude'); spekHubInput('reasoning_effort', 'minimal');`,
		`spekHubInput('model', 'claude-opus-5');`,
		`assert.strictEqual(_configState.dirty.features.spektacularHubExecutorReasoningEffort, '', 'effort the new model does not offer is cleared');`,
		`console.log('ok');`,
	)
	out, err := runNodeStdin(node, strings.Join(parts, "\n"))
	if err != nil || !strings.Contains(string(out), "ok") {
		t.Fatalf("hub picker rules failed: %v\n%s", err, out)
	}
}
