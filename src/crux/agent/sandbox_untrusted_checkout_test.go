package agent

import (
	"strings"
	"testing"
)

// GHSA-5vwv-36q6-63ww: a review kick's working directory is the untrusted PR
// head, so the CLI it launches must not discover agent configuration there.
// The claude launch pins its setting sources to the user scope (hive's own
// config dir, never the checkout's .claude/) and refuses repo-local MCP
// servers (.mcp.json); the codex launch disables AGENTS.md discovery. A
// normal kick, whose workspace is a checkout of a trusted repo, keeps the
// plain launch.
func TestSandboxCommand_UntrustedCheckoutLocksAgentConfigDiscovery(t *testing.T) {
	rev := configSnapshot{Backend: "claude", Model: "opus"}
	plain, err := sandboxCommand(rev, sandboxPromptRelPath, false)
	if err != nil {
		t.Fatalf("plain claude command: %v", err)
	}
	if strings.Contains(plain[2], "--setting-sources") || strings.Contains(plain[2], "--strict-mcp-config") {
		t.Fatalf("plain claude launch must keep its historical flags, got %q", plain[2])
	}
	review, err := sandboxCommand(rev, sandboxPromptRelPath, true)
	if err != nil {
		t.Fatalf("review claude command: %v", err)
	}
	for _, want := range []string{"--setting-sources user", "--strict-mcp-config", "--dangerously-skip-permissions"} {
		if !strings.Contains(review[2], want) {
			t.Fatalf("review claude launch missing %q: %q", want, review[2])
		}
	}

	cdx := configSnapshot{Backend: "codex", Model: "gpt-5"}
	plainCodex, err := sandboxCommand(cdx, sandboxPromptRelPath, false)
	if err != nil {
		t.Fatalf("plain codex command: %v", err)
	}
	if strings.Contains(plainCodex[2], "project_doc_max_bytes") {
		t.Fatalf("plain codex launch must keep AGENTS.md discovery, got %q", plainCodex[2])
	}
	reviewCodex, err := sandboxCommand(cdx, sandboxPromptRelPath, true)
	if err != nil {
		t.Fatalf("review codex command: %v", err)
	}
	if !strings.Contains(reviewCodex[2], "-c project_doc_max_bytes=0") {
		t.Fatalf("review codex launch must disable AGENTS.md discovery, got %q", reviewCodex[2])
	}

	// The Job runtime command carries the same lockdown.
	job, err := sandboxJobCommand(rev, sandboxPromptRelPath, "kick-1", true)
	if err != nil {
		t.Fatalf("review job command: %v", err)
	}
	joined := strings.Join(job, " ")
	if !strings.Contains(joined, "--setting-sources user") || !strings.Contains(joined, "--strict-mcp-config") {
		t.Fatalf("review job launch missing the claude lockdown: %q", joined)
	}
	plainJob, err := sandboxJobCommand(rev, sandboxPromptRelPath, "kick-1", false)
	if err != nil {
		t.Fatalf("plain job command: %v", err)
	}
	if strings.Contains(strings.Join(plainJob, " "), "--setting-sources") {
		t.Fatalf("plain job launch must keep the historical flags, got %q", strings.Join(plainJob, " "))
	}
}
