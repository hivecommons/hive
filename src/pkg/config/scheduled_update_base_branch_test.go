package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// GitHub runs scheduled workflows from the default branch only. These three
// update CLI pins, model lists and prices through a PR, so an unset base must
// mean "the branch this run started from". A hard-coded release line keeps
// updating the old line after the default branch moves on.
func TestScheduledUpdateWorkflowsTargetTheirOwnBranch(t *testing.T) {
	for _, name := range []string{
		"claude-model-freshness.yml",
		"cli-pin-bump.yml",
		"price-table-refresh.yml",
	} {
		body, err := os.ReadFile(filepath.Join("..", "..", "..", ".github", "workflows", name))
		if err != nil {
			t.Fatal(err)
		}
		var wf struct {
			On struct {
				Dispatch struct {
					Inputs map[string]struct {
						Default string `yaml:"default"`
					} `yaml:"inputs"`
				} `yaml:"workflow_dispatch"`
			} `yaml:"on"`
			Concurrency struct {
				Group string `yaml:"group"`
			} `yaml:"concurrency"`
			Env map[string]string `yaml:"env"`
		}
		if err := yaml.Unmarshal(body, &wf); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		base, ok := wf.On.Dispatch.Inputs["base"]
		if !ok {
			t.Fatalf("%s: workflow_dispatch input base is missing", name)
		}
		if base.Default != "" {
			t.Errorf("%s: dispatch input base defaults to %q, want empty", name, base.Default)
		}
		if got, want := wf.Env["BASE_BRANCH"], "${{ inputs.base || github.ref_name }}"; got != want {
			t.Errorf("%s: BASE_BRANCH is %q, want %q", name, got, want)
		}
		if strings.Contains(wf.Concurrency.Group, "inputs.base ||") &&
			!strings.Contains(wf.Concurrency.Group, "inputs.base || github.ref_name") {
			t.Errorf("%s: concurrency group %q does not fall back to github.ref_name", name, wf.Concurrency.Group)
		}
	}
}
