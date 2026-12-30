package scheduler

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// governor.producer_max_issues in the kick (hivecommons/hive#28748): the
// hive's own producer agents get the same number the workers read from
// producer-allowed, so one setting paces both kinds of turn. Unset means no
// section at all (today's kick, byte for byte), and an agent that is not a
// producer never sees one.

func producerCapScheduler(t *testing.T) *Scheduler {
	t.Helper()
	redirectPolicySeams(t)
	dir := t.TempDir()
	agentsDir := filepath.Join(dir, "examples", "kubestellar", "agents")
	if err := os.MkdirAll(agentsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentsDir, "cap-quality.md"), []byte("QUALITY POLICY BODY\n${ISSUE_LIST}\n${PR_LIST}"), 0o644); err != nil {
		t.Fatal(err)
	}
	level := 3
	cfg := &config.Config{
		ACMMLevel: &level,
		Project: config.ProjectConfig{
			Org: "acme", Name: "Acme", PrimaryRepo: "widget", Repos: []string{"acme/widget"},
		},
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{
				"quality": {Role: "quality", Mode: "ISSUES_AND_PRS", KickTemplate: "cap-quality.md"},
				"scanner": {Role: "scanner", Mode: "ISSUES_AND_PRS", KickTemplate: "cap-quality.md"},
			},
		},
		Policies: config.PoliciesConfig{LocalDir: dir},
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	return New(cfg, logger)
}

func TestProducerIssueCapUnsetLeavesKickUnchanged(t *testing.T) {
	s := producerCapScheduler(t)
	msg := s.BuildAgentMessage("quality", nil, &github.ActionableResult{})
	if strings.Contains(msg, "governor.producer_max_issues") || strings.Contains(msg, "PRODUCER ISSUE CAP") {
		t.Fatalf("unset cap must add nothing to the kick:\n%s", msg)
	}
}

func TestProducerIssueCapReachesProducerKicks(t *testing.T) {
	s := producerCapScheduler(t)
	two := 2
	s.cfg.Governor.ProducerMaxIssues = &two

	msg := s.BuildAgentMessage("quality", nil, &github.ActionableResult{})
	if !strings.Contains(msg, "PRODUCER ISSUE CAP: this hive caps one quality turn at 2 issues filed (governor.producer_max_issues)") {
		t.Fatalf("producer kick does not state the cap:\n%s", msg)
	}

	// Per-role override: the entry for the role wins over the global number.
	s.cfg.Governor.ProducerMaxIssuesByRole = map[string]int{"quality": 1}
	msg = s.BuildAgentMessage("quality", nil, &github.ActionableResult{})
	if !strings.Contains(msg, "caps one quality turn at 1 issue filed") {
		t.Fatalf("per-role cap not honoured:\n%s", msg)
	}
}

func TestProducerIssueCapResolvesRoleNotName(t *testing.T) {
	s := producerCapScheduler(t)
	// A per-role entry only, no global number: an agent NAMED differently
	// from its role must still read its role's entry — the same entry a
	// Clanker worker asking producer-allowed?role=quality is capped by, so
	// one setting paces both kinds of turn.
	s.cfg.Governor.ProducerMaxIssuesByRole = map[string]int{"quality": 1}

	// An agent whose name is not its role: sec-check produces (its role's
	// queue effect) and carries role: quality.
	s.cfg.Agents["sec-check"] = config.AgentConfig{Role: "quality", Mode: "ISSUES_AND_PRS", KickTemplate: "cap-quality.md"}
	msg := s.BuildAgentMessage("sec-check", nil, &github.ActionableResult{})
	if !strings.Contains(msg, "PRODUCER ISSUE CAP: this hive caps one quality turn at 1 issue filed (governor.producer_max_issues)") {
		t.Fatalf("an agent named after something else did not read its role's cap:\n%s", msg)
	}

	// A replica ("quality-2") still reads the base agent's role.
	s.cfg.Agents["quality-2"] = config.AgentConfig{ReplicaOf: "quality"}
	msg = s.BuildAgentMessage("quality-2", nil, &github.ActionableResult{})
	if !strings.Contains(msg, "caps one quality turn at 1 issue filed") {
		t.Fatalf("a replica did not read its role's cap:\n%s", msg)
	}
}

func TestProducerIssueCapSkipsNonProducerAgents(t *testing.T) {
	s := producerCapScheduler(t)
	two := 2
	s.cfg.Governor.ProducerMaxIssues = &two

	// scanner resolves work: its turns do not file issues on their own
	// mandate, so it gets no cap section.
	msg := s.BuildAgentMessage("scanner", nil, &github.ActionableResult{})
	if strings.Contains(msg, "PRODUCER ISSUE CAP") {
		t.Fatalf("a resolves agent got a producer cap:\n%s", msg)
	}
}
