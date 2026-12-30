package policies

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const (
	redTeamRatchetBegin = "<!-- redteam-ratchet:begin"
	redTeamRatchetEnd   = "<!-- redteam-ratchet:end -->"
)

// ratchetSection returns the block both red-team prompts must share.
func ratchetSection(t *testing.T, name, body string) string {
	t.Helper()
	start := strings.Index(body, redTeamRatchetBegin)
	end := strings.Index(body, redTeamRatchetEnd)
	if start < 0 || end < start {
		t.Fatalf("%s has no redteam-ratchet section", name)
	}
	return body[start:end]
}

func redTeamPrompts(t *testing.T) (policy, producer string) {
	t.Helper()
	embedded, err := DefaultPolicies.ReadFile("defaults/redteam-holdgated.md")
	if err != nil {
		t.Fatal(err)
	}
	worker, err := os.ReadFile(filepath.Join("..", "..", "deploy", "clanker-producer", "prompts", "redteam.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(embedded), string(worker)
}

// The red team runs as an in-pod agent and as a worker, from two prompts. The
// rules that make its findings stick must be the same in both.
func TestRedTeamPromptsShareTheRatchet(t *testing.T) {
	policy, producer := redTeamPrompts(t)
	section := ratchetSection(t, "policy", policy)
	if section != ratchetSection(t, "producer prompt", producer) {
		t.Error("the redteam-ratchet sections of redteam-holdgated.md and clanker-producer/prompts/redteam.md differ; edit both")
	}
	for _, want := range []string{
		"### Step 1. Follow through first",
		"redteam_misses.json",
		"**Cap: 5 open misses.**",
		"### Step 2. Pick the surface",
		"- **Harm.**",
		"- **Severity.**",
		"- **A new class.**",
		"## Fix scope",
		"## Guardrails",
		"## Acceptance criteria",
		"Fix issue: #<n>",
		"Recorded outcomes move one way",
		"**What a regression-test PR may touch.**",
		"Never edit, weaken, skip, rename or delete an existing",
		"**Never touch a live system.**",
		"**Never use a real secret.**",
		"SECURITY: private report needed",
	} {
		if !strings.Contains(section, want) {
			t.Errorf("the redteam-ratchet section lost %q", want)
		}
	}
	for name, body := range map[string]string{"policy": policy, "producer prompt": producer} {
		if !strings.Contains(body, "help wanted") || !strings.Contains(body, "blocked-on") {
			t.Errorf("%s must say how a fix issue enters the queue and how it is parked on its PR", name)
		}
	}
}

// externalCruxDir returns the directory of the external Crux module, or "" when
// this tree has src/crux. The v7 line has no src/crux: it was moved out to
// github.com/hivecommons/crux, which v7 requires as a module.
func externalCruxDir(t *testing.T, repoRoot string) string {
	t.Helper()
	if _, err := os.Stat(filepath.Join(repoRoot, "src", "crux")); err == nil {
		return ""
	}
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/hivecommons/crux").Output()
	dir := strings.TrimSpace(string(out))
	if err != nil || dir == "" {
		t.Fatalf("no src/crux here, and the external Crux module cannot be located: %v", err)
	}
	return dir
}

// A surface map that names files the tree no longer has sends the agent
// nowhere, so every path in the map must exist. On v7 a src/crux path is looked
// up in the external Crux module.
func TestRedTeamSurfaceMapPathsExist(t *testing.T) {
	policy, _ := redTeamPrompts(t)
	repoRoot := filepath.Join("..", "..", "..")
	cruxDir := externalCruxDir(t, repoRoot)
	codeSpan := regexp.MustCompile("`([^`]+)`")
	surfaces := 0
	for _, line := range strings.Split(ratchetSection(t, "policy", policy), "\n") {
		cells := strings.Split(line, "|")
		if len(cells) != 6 || !strings.HasPrefix(strings.TrimSpace(cells[2]), "S") || strings.TrimSpace(cells[2]) == "Surface" {
			continue
		}
		surfaces++
		for _, m := range codeSpan.FindAllStringSubmatch(cells[4], -1) {
			if m[1] == "pull_request_target" {
				continue
			}
			path := filepath.Join(repoRoot, m[1])
			if rel, ok := strings.CutPrefix(m[1], "src/crux/"); ok && cruxDir != "" {
				path = filepath.Join(cruxDir, rel)
			}
			if _, err := os.Stat(path); err != nil {
				t.Errorf("surface map names %s, which does not exist", m[1])
			}
		}
	}
	if surfaces != 11 {
		t.Errorf("surface map has %d surfaces, want 11", surfaces)
	}
}

// The follow-through search finds fix issues by label, so an issue filed
// without the same labels is one no later run checks.
func TestRedTeamPromptsFileWithTheSameLabels(t *testing.T) {
	const want = "agent/redteam,security,help wanted"
	filing := regexp.MustCompile(`(?s)gh issue create .*?--label "([^"]+)"`)
	policy, producer := redTeamPrompts(t)
	for name, body := range map[string]string{"policy": policy, "producer prompt": producer} {
		commands := filing.FindAllStringSubmatch(body, -1)
		if len(commands) == 0 {
			t.Errorf("%s has no gh issue create command with labels", name)
		}
		for _, m := range commands {
			if m[1] != want {
				t.Errorf("%s files issues with labels %q, want %q", name, m[1], want)
			}
		}
	}
	if !strings.Contains(ratchetSection(t, "policy", policy), "--label agent/redteam ") {
		t.Error("the follow-through search no longer looks for agent/redteam")
	}
}
