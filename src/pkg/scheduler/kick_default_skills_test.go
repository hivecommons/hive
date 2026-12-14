package scheduler

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// schedulerWithDefaultSkills builds a Scheduler with hive-wide default skills
// and the given agents.
func schedulerWithDefaultSkills(defaults []string, agents map[string]config.AgentConfig) *Scheduler {
	return New(&config.Config{
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: agents,
			Skills: config.SkillsConfig{Default: defaults},
		},
	}, slog.Default())
}

// An agent that declares no skills, such as one a level pack created, still
// gets the hive-wide defaults.
func TestPrimeSkills_DefaultSkillsReachAgentWithoutSkills(t *testing.T) {
	dir := useSkillsDir(t)
	const body = "Company context every agent needs."
	writeSkill(t, dir, "company-context.md", "---\nname: company-context\n---\n"+body+"\n")

	s := schedulerWithDefaultSkills([]string{"company-context"}, map[string]config.AgentConfig{
		"sec-check": {Enabled: true},
	})
	if got := s.primeSkills("sec-check", ""); !strings.Contains(got, body) {
		t.Fatalf("primeSkills for an agent without skills = %q, want the default skill body %q", got, body)
	}
}

// Defaults come before the agent's own skills and an overlap is injected once.
func TestPrimeSkills_DefaultAndAgentSkillsMergeWithoutDuplicates(t *testing.T) {
	dir := useSkillsDir(t)
	writeSkill(t, dir, "company-context.md", "---\nname: company-context\n---\nCOMPANY-BODY\n")
	writeSkill(t, dir, "go-testing.md", "---\nname: go-testing\n---\nGO-TESTING-BODY\n")

	s := schedulerWithDefaultSkills([]string{"company-context"}, map[string]config.AgentConfig{
		"scanner": {Skills: []string{"go-testing", "company-context"}},
	})
	got := s.primeSkills("scanner", "")
	if n := strings.Count(got, "COMPANY-BODY"); n != 1 {
		t.Errorf("default skill injected %d times, want once:\n%s", n, got)
	}
	company, goTesting := strings.Index(got, "COMPANY-BODY"), strings.Index(got, "GO-TESTING-BODY")
	if company < 0 || goTesting < 0 {
		t.Fatalf("injection is missing a skill:\n%s", got)
	}
	if company > goTesting {
		t.Errorf("default skill comes after the agent's own skill, want it first:\n%s", got)
	}
}

// The 8 KiB cap keeps skills in order, so with defaults first it drops the
// agent's own skill, not the hive-wide one.
func TestPrimeSkills_CapDropsAgentSkillBeforeDefault(t *testing.T) {
	dir := useSkillsDir(t)
	writeSkill(t, dir, "company-context.md", "---\nname: company-context\n---\nCOMPANY-BODY "+strings.Repeat("c", maxSkillsInjectionBytes/2)+"\n")
	writeSkill(t, dir, "big.md", "---\nname: big\n---\nBIG-BODY "+strings.Repeat("b", maxSkillsInjectionBytes/2)+"\n")

	s := schedulerWithDefaultSkills([]string{"company-context"}, map[string]config.AgentConfig{
		"scanner": {Skills: []string{"big"}},
	})
	got := s.primeSkills("scanner", "")
	if !strings.Contains(got, "COMPANY-BODY") {
		t.Errorf("the default skill was dropped by the cap:\n%.200s", got)
	}
	if strings.Contains(got, "BIG-BODY") {
		t.Errorf("the agent's own skill fits next to the default, want it dropped by the cap")
	}
}

// Defaults also apply to an agent whose skills come from an agent spec.
func TestPrimeSkills_DefaultSkillsApplyToAgentSpec(t *testing.T) {
	dir := useSkillsDir(t)
	writeSkill(t, dir, "company-context.md", "---\nname: company-context\n---\nCOMPANY-BODY\n")
	writeSkill(t, dir, "byo.md", "---\nname: byo-checklist\n---\nBYO-BODY\n")
	specPath := filepath.Join(t.TempDir(), "agent.yaml")
	if err := os.WriteFile(specPath, []byte("name: reviewer\nbackend: copilot\nmodel: auto\nskills:\n  - byo-checklist\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := schedulerWithDefaultSkills([]string{"company-context"}, map[string]config.AgentConfig{
		"reviewer": {AgentSpec: specPath},
	})
	got := s.primeSkills("reviewer", "")
	for _, want := range []string{"COMPANY-BODY", "BYO-BODY"} {
		if !strings.Contains(got, want) {
			t.Errorf("primeSkills for a spec agent is missing %s:\n%s", want, got)
		}
	}
}

// Defaults never make an unknown agent name inject anything.
func TestPrimeSkills_DefaultSkillsSkipUnknownAgent(t *testing.T) {
	dir := useSkillsDir(t)
	writeSkill(t, dir, "company-context.md", "---\nname: company-context\n---\nCOMPANY-BODY\n")

	s := schedulerWithDefaultSkills([]string{"company-context"}, map[string]config.AgentConfig{
		"scanner": {},
	})
	if got := s.primeSkills("nobody", ""); got != "" {
		t.Errorf("primeSkills for an unconfigured agent = %q, want empty", got)
	}
}
