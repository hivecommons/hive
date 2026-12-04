package main

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/advisory"
	"github.com/hivecommons/hive/pkg/config"
)

// TestAdvisoryBuildFooter asserts the footer wiring uses the existing build
// stamp (no new env var), names the producing role, and summarizes the enabled
// agents' kick templates plus the ACMM level (#21202).
func TestAdvisoryBuildFooter(t *testing.T) {
	level := 2
	cfg := &config.Config{
		ACMMLevel: &level,
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{
				"scanner": {Enabled: true, KickTemplate: "scanner-automerge.md"},
				"quality": {Enabled: true, KickTemplate: "quality-review.md"},
				// A disabled agent must not contribute to the instruction set.
				"paused-agent": {Enabled: false, KickTemplate: "paused.md"},
			},
		},
	}

	build, instr := advisoryBuildFooter(cfg)

	if build.Version != reportedVersion() {
		t.Errorf("Version = %q, want the existing reportedVersion() %q", build.Version, reportedVersion())
	}
	if build.Commit != gitShort {
		t.Errorf("Commit = %q, want the existing gitShort %q", build.Commit, gitShort)
	}
	if build.Role != "governor" {
		t.Errorf("Role = %q, want %q", build.Role, "governor")
	}
	if instr.ACMMLevel != 2 {
		t.Errorf("ACMMLevel = %d, want 2", instr.ACMMLevel)
	}
	if instr.Name != "quality-review.md, scanner-automerge.md" {
		t.Errorf("Name = %q, want sorted enabled templates", instr.Name)
	}
	if strings.Contains(instr.Name, "paused.md") {
		t.Error("disabled agent's kick template leaked into the instruction set")
	}
	if instr.Hash == "" {
		t.Error("Hash is empty; the instruction set is not identifiable")
	}
}

// TestAdvisoryBuildFooterNilConfig asserts the helper is nil-safe and still
// returns the build stamp so a misconfigured hive renders an explicit footer.
func TestAdvisoryBuildFooterNilConfig(t *testing.T) {
	build, instr := advisoryBuildFooter(nil)
	if build.Version != reportedVersion() || build.Role != "governor" {
		t.Errorf("nil config lost build info: %+v", build)
	}
	if instr.Name != "" {
		t.Errorf("nil config produced instructions %q, want empty", instr.Name)
	}
}

// TestAdvisoryBuildFooterNoInternalIdentifiers renders the footer and asserts
// no agent name (an internal roster key) reaches the public comment; only the
// kick template file names may appear.
func TestAdvisoryBuildFooterNoInternalIdentifiers(t *testing.T) {
	const agentName = "internal-ops-agent-two"
	cfg := &config.Config{
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{
				agentName: {Enabled: true, KickTemplate: "scanner-automerge.md"},
			},
		},
	}
	build, instr := advisoryBuildFooter(cfg)
	md := advisory.FormatDigestMarkdown(&advisory.Digest{TotalCount: 0}, advisory.DigestOptions{
		ShowEmpty:    true,
		Build:        build,
		Instructions: instr,
	})
	if strings.Contains(md, agentName) {
		t.Errorf("footer leaks internal agent name %q:\n%s", agentName, md)
	}
}
