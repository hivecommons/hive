package panes

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestAgentControlListsMatchWebCard keeps the agent controls' option lists in
// step with the web card's, so a backend or effort level added to
// pkg/dashboard/static/index.html is not silently missing from the TUI.
func TestAgentControlListsMatchWebCard(t *testing.T) {
	raw, err := os.ReadFile("../../dashboard/static/index.html")
	if err != nil {
		t.Fatalf("read index.html: %v", err)
	}
	src := string(raw)

	if got := jsConstList(t, src, "KNOWN_BACKENDS"); !slices.Equal(got, agentBackendOptions) {
		t.Errorf("KNOWN_BACKENDS = %v, agentBackendOptions = %v", got, agentBackendOptions)
	}
	if got := jsConstList(t, src, "MODEL_SCOPED_EFFORT_BACKENDS"); !slices.Equal(got, modelScopedEffortBackends) {
		t.Errorf("MODEL_SCOPED_EFFORT_BACKENDS = %v, modelScopedEffortBackends = %v", got, modelScopedEffortBackends)
	}

	block := regexp.MustCompile(`(?s)const BACKEND_REASONING_EFFORTS\s*=\s*\{(.*?)\};`).FindStringSubmatch(src)
	if block == nil {
		t.Fatal("const BACKEND_REASONING_EFFORTS not found in index.html")
	}
	web := map[string][]string{}
	for _, m := range regexp.MustCompile(`([\w-]+)\s*:\s*\[([^\]]*)\]`).FindAllStringSubmatch(block[1], -1) {
		web[m[1]] = splitJSList(m[2])
	}
	if len(web) != len(backendReasoningEfforts) {
		t.Errorf("BACKEND_REASONING_EFFORTS has %d backends, backendReasoningEfforts has %d", len(web), len(backendReasoningEfforts))
	}
	for backend, levels := range backendReasoningEfforts {
		if got := web[backend]; !slices.Equal(got, levels) {
			t.Errorf("BACKEND_REASONING_EFFORTS[%s] = %v, backendReasoningEfforts = %v", backend, got, levels)
		}
	}
}

func jsConstList(t *testing.T, src, name string) []string {
	t.Helper()
	m := regexp.MustCompile(`(?m)^\s*const ` + name + `\s*=\s*\[([^\]]*)\];`).FindStringSubmatch(src)
	if m == nil {
		t.Fatalf("const %s not found in index.html", name)
	}
	return splitJSList(m[1])
}

func splitJSList(s string) []string {
	var out []string
	for _, item := range strings.Split(s, ",") {
		if item = strings.Trim(strings.TrimSpace(item), `'"`); item != "" {
			out = append(out, item)
		}
	}
	return out
}
