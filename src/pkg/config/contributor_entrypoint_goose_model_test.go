package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// goose has no --model flag in Hive's launches: it reads GOOSE_MODEL. The relay
// reports AGENT_MODEL to the hub, so the entrypoint must hand goose that model.
// The entrypoint runs with a stand-in node, which writes down the GOOSE_MODEL
// it was given at the admission check and stops the entrypoint there. The quota
// publisher, tmux and the relay would come later and inherit the same value.
func TestContributorEntrypointGivesGooseTheReportedModel(t *testing.T) {
	entrypoint, err := filepath.Abs(filepath.Join("..", "..", "..", "bin", "contributor-agent.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, backend, agentModel, gooseModel, want string
	}{
		{"goose with AGENT_MODEL", "goose", "gpt-6.2-sol", "", "gpt-6.2-sol"},
		{"AGENT_MODEL wins, as in the relay", "goose", "gpt-6.2-sol", "phi4", "gpt-6.2-sol"},
		{"goose with only GOOSE_MODEL", "goose", "", "phi4", "phi4"},
		{"another backend", "codex", "gpt-6.2-sol", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			seen := filepath.Join(dir, "goose-model")
			node := "#!/bin/sh\nprintf '%s' \"$GOOSE_MODEL\" > '" + seen + "'\nexit 7\n"
			if err := os.WriteFile(filepath.Join(dir, "node"), []byte(node), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", entrypoint)
			cmd.Dir = dir
			cmd.Env = []string{
				"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"),
				"HOME=" + dir,
				"HIVE_REGISTRATION_TOKEN=test-token",
				"HIVE_ENTRYPOINT_HOOK_DIR=" + filepath.Join(dir, "no-hooks"),
				"AGENT_BACKEND=" + tc.backend,
				"AGENT_MODEL=" + tc.agentModel,
				"GOOSE_MODEL=" + tc.gooseModel,
			}
			out, _ := cmd.CombinedOutput()
			got, err := os.ReadFile(seen)
			if err != nil {
				t.Fatalf("the entrypoint did not reach the admission check: %v\n%s", err, out)
			}
			if string(got) != tc.want {
				t.Errorf("GOOSE_MODEL = %q, want %q: the hub is told AGENT_MODEL %q", got, tc.want, tc.agentModel)
			}
		})
	}
}
