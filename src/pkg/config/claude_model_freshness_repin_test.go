package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The model freshness job edits src/scripts/cli-model-requirements.txt, and
// trusted-scripts.pin records each file under src/scripts. This runs the job's
// real commit step in a scratch repository and checks the commit it pushes:
// a stale pin fails runtime-tests on every PR the job opens.
func TestClaudeModelFreshnessRepinsScriptsManifest(t *testing.T) {
	var wf struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string `yaml:"name"`
				Run  string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(readRepoFile(t, ".github", "workflows", "claude-model-freshness.yml")), &wf); err != nil {
		t.Fatal(err)
	}
	var step string
	for _, s := range wf.Jobs["refresh"].Steps {
		if s.Name == "Commit the additions" {
			step = s.Run
		}
	}
	if step == "" {
		t.Fatal("Commit the additions step missing")
	}

	const pinFile = ".github/scripts/trusted-scripts.pin"
	const requirements = "src/scripts/cli-model-requirements.txt"
	const unchangedScript = "src/scripts/unchanged.sh"
	root := t.TempDir()
	dir := filepath.Join(root, "repo")
	origin := filepath.Join(root, "origin.git")
	runnerTemp := filepath.Join(root, "runner")
	for _, d := range []string{dir, runnerTemp} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	git("init", "-b", "v6")
	git("config", "user.name", "Test")
	git("config", "user.email", "test@example.com")
	write(requirements, "claude claude-opus-5-5 2.1.284\n")
	write(unchangedScript, "#!/usr/bin/env bash\n")
	for _, name := range []string{
		"src/pkg/dashboard/cli_models.go",
		"src/pkg/dashboard/static-src/js/backends-tokens.js",
		"src/pkg/dashboard/static/index.html",
		"src/pkg/tokens/pricing.go",
		"src/pkg/tokens/testdata/price-table-snapshot.json",
		"changelog.d/fixed-unrelated.md",
	} {
		write(name, "base\n")
	}
	git("add", ".")
	git("commit", "-m", "files")
	manifest := func(ref string) string {
		return "100644 " + git("rev-parse", ref+":"+requirements) + " " + requirements + "\n" +
			"100644 " + git("rev-parse", ref+":"+unchangedScript) + " " + unchangedScript
	}
	write(pinFile, manifest("HEAD")+"\n")
	git("add", ".")
	git("commit", "-m", "pin")
	git("init", "--bare", origin)
	git("remote", "add", "origin", origin)
	git("push", "origin", "v6")
	git("fetch", "origin")

	write(requirements, "claude claude-opus-5-5 2.1.284\nclaude claude-opus-5-6 2.1.357\n")
	cmd := exec.Command("bash", "-e", "-c", step)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"BASE_BRANCH=v6",
		"HEAD_BRANCH=bot/claude-model-freshness",
		"IDS=claude-opus-5-6",
		"PIN=2.1.357",
		"PR_TOKEN=",
		"RUNNER_TEMP="+runnerTemp,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("commit step: %v\n%s", err, out)
	}

	git("fetch", "origin")
	const pushed = "refs/remotes/origin/bot/claude-model-freshness"
	if got, want := git("show", pushed+":"+pinFile), manifest(pushed); got != want {
		t.Errorf("pushed scripts manifest mismatch\nwant:\n%s\ngot:\n%s", want, got)
	}
	if left := git("status", "--porcelain"); left != "" {
		t.Errorf("commit step left uncommitted changes:\n%s", left)
	}
}
