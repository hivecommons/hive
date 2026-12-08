package scheduler

import (
	"os"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// ---------------------------------------------------------------------------
// formatIssueListWithPolicy
// ---------------------------------------------------------------------------

func TestFormatIssueList_Empty(t *testing.T) {
	s := newScheduler()
	result, _ := s.formatIssueListWithPolicy(nil)
	if result != "(none)" {
		t.Errorf("got %q, want (none)", result)
	}
}

func TestFormatIssueList_SingleIssue(t *testing.T) {
	s := newScheduler()
	issues := []github.Issue{
		{Repo: "repo1", Number: 42, Title: "fix bug", AgeMinutes: 15, Labels: []string{"kind/bug"}},
	}
	result, _ := s.formatIssueListWithPolicy(issues)
	if !strings.Contains(result, "15m") {
		t.Errorf("expected age in output: %s", result)
	}
	if !strings.Contains(result, "repo1#42") {
		t.Errorf("expected repo#number in output: %s", result)
	}
	if !strings.Contains(result, "kind/bug") {
		t.Errorf("expected label in output: %s", result)
	}
}

func TestFormatIssueList_TruncatesTitle(t *testing.T) {
	s := newScheduler()
	longTitle := strings.Repeat("x", 80) // longer than maxTitleLen=60
	issues := []github.Issue{
		{Repo: "repo1", Number: 1, Title: longTitle, AgeMinutes: 5, Labels: []string{"test"}},
	}
	result, _ := s.formatIssueListWithPolicy(issues)
	// The truncated title should be exactly 60 chars
	if strings.Contains(result, longTitle) {
		t.Error("expected title to be truncated")
	}
}

func TestFormatIssueList_IncludesMergedClaimContext(t *testing.T) {
	s := newScheduler()
	issues := []github.Issue{
		{
			Repo: "repo1", Number: 42, Title: "fix bug", AgeMinutes: 15,
			Labels: []string{github.VerifiedOpenLabel},
			ClaimContext: &github.IssueClaimContext{
				PRRepo: "repo1", PRNumber: 99, PRURL: "https://github.com/org/repo1/pull/99",
				Reference: true, MergedPR: true, Decision: "merged_weak_claim_needs_verification",
			},
		},
	}
	result, _ := s.formatIssueListWithPolicy(issues)
	if !strings.Contains(result, "merged in repo1#99 (https://github.com/org/repo1/pull/99); already verified ("+github.VerifiedOpenLabel+")") {
		t.Fatalf("missing verified-open verdict in issue list: %s", result)
	}
	if !strings.Contains(result, "do NOT re-verify, implement the rest") {
		t.Fatalf("verified-open issue must tell the agent to implement, not re-verify: %s", result)
	}
	if want := github.VerificationMarker(github.VerificationVerdictComplete, 99); !strings.Contains(result, want) {
		t.Fatalf("verified-open issue must tell the agent to end with %s when nothing remains: %s", want, result)
	}
	if strings.Contains(result, "verify once") {
		t.Fatalf("verified-open issue must not ask for another verification: %s", result)
	}

	// Without the verdict label the kick asks for one verification and tells
	// the agent how to record the outcome.
	issues[0].Labels = nil
	result, _ = s.formatIssueListWithPolicy(issues)
	if !strings.Contains(result, "merged in repo1#99 (https://github.com/org/repo1/pull/99); verify once: close the issue if resolved") {
		t.Fatalf("missing merged PR verification instruction in issue list: %s", result)
	}
	if !strings.Contains(result, "add only the label `"+github.VerifiedOpenLabel+"`") {
		t.Fatalf("missing verified-open labeling instruction in issue list: %s", result)
	}
	if !strings.Contains(result, "add only the label `"+github.VerifiedOpenLabel+"`") ||
		!strings.Contains(result, "do not remove any `hive/` label") ||
		!strings.Contains(result, "only after the label request's result says ok") {
		t.Fatalf("verify-once text must say to add only the verified-open label and wait for the relay result: %s", result)
	}
	if !strings.Contains(result, "context: referenced without a closing keyword") {
		t.Fatalf("missing merged PR context reason in issue list: %s", result)
	}
}

func TestFormatIssueList_MaxIssues(t *testing.T) {
	s := newScheduler()
	issueCount := maxIssuesPerKick + 10
	issues := make([]github.Issue, issueCount)
	for i := range issues {
		issues[i] = github.Issue{Repo: "r", Number: i + 1, Title: "issue", Labels: []string{}}
	}
	result, _ := s.formatIssueListWithPolicy(issues)
	issueLines := 0
	for _, line := range strings.Split(strings.TrimSpace(result), "\n") {
		if strings.HasPrefix(line, "  ") {
			issueLines++
		}
	}
	if issueLines > maxIssuesPerKick {
		t.Errorf("expected at most %d issue lines, got %d", maxIssuesPerKick, issueLines)
	}
}

func TestFormatIssueList_ShowsPriorityTieringAndHonorsCap(t *testing.T) {
	s := newScheduler()
	const botIssueCount = 150
	issues := make([]github.Issue, 0, botIssueCount+1)
	for i := 0; i < botIssueCount; i++ {
		issues = append(issues, github.Issue{
			Repo:       "repo",
			Number:     i + 1,
			Title:      "older hive-filed issue",
			Author:     "kubestellar-hive[bot]",
			AgeMinutes: 1000 - i,
		})
	}
	issues = append(issues, github.Issue{
		Repo:          "repo",
		Number:        999,
		Title:         "newer human accepted issue",
		Author:        "alice",
		AuthorIsHuman: true,
		Labels:        []string{"triage/accepted"},
		AgeMinutes:    1,
	})
	github.RankActionableIssues(issues)

	result, _ := s.formatIssueListWithPolicy(issues)
	if !strings.Contains(result, issuePriorityNote) {
		t.Fatalf("issue priority note missing from kick list: %q", result)
	}
	lines := strings.Split(strings.TrimSpace(result), "\n")
	var issueLines []string
	for _, line := range lines {
		if strings.HasPrefix(line, "  ") {
			issueLines = append(issueLines, line)
		}
	}
	if len(issueLines) != maxIssuesPerKick {
		t.Fatalf("shown issue lines = %d, want %d", len(issueLines), maxIssuesPerKick)
	}
	if first := issueLines[0]; !strings.Contains(first, "repo#999") || !strings.Contains(first, "[human]") {
		t.Fatalf("first shown issue = %q, want human issue #999 with marker", first)
	}
	if strings.Contains(result, "repo#100 ") {
		t.Fatalf("newer human issue did not displace the 100th bot issue within the cap:\n%s", result)
	}
}

// ---------------------------------------------------------------------------
// formatPRListWithPolicy
// ---------------------------------------------------------------------------

func TestFormatPRList_Empty(t *testing.T) {
	s := newScheduler()
	actionable := &github.ActionableResult{}
	result, _ := s.formatPRListWithPolicy(actionable)
	if result != "(none)" {
		t.Errorf("got %q, want (none)", result)
	}
}

func TestFormatPRList_SinglePR(t *testing.T) {
	s := newScheduler()
	actionable := &github.ActionableResult{
		PRs: github.PRResult{
			Count: 1,
			Items: []github.PullRequest{
				{Repo: "repo1", Number: 99, Title: "feat: new thing", Author: "user1"},
			},
		},
	}
	result, _ := s.formatPRListWithPolicy(actionable)
	if !strings.Contains(result, "repo1#99") {
		t.Errorf("expected repo#number in output: %s", result)
	}
	if !strings.Contains(result, "@user1") {
		t.Errorf("expected author in output: %s", result)
	}
}

func TestFormatPRList_TruncatesTitle(t *testing.T) {
	s := newScheduler()
	longTitle := strings.Repeat("y", 80)
	actionable := &github.ActionableResult{
		PRs: github.PRResult{
			Count: 1,
			Items: []github.PullRequest{
				{Repo: "repo1", Number: 1, Title: longTitle, Author: "a"},
			},
		},
	}
	result, _ := s.formatPRListWithPolicy(actionable)
	if strings.Contains(result, longTitle) {
		t.Error("expected title to be truncated at 70 chars")
	}
}

func TestFormatPRList_AnnotatesOwnConflictedPR(t *testing.T) {
	s := newScheduler()
	actionable := &github.ActionableResult{
		PRs: github.PRResult{
			Count: 1,
			Items: []github.PullRequest{{
				Repo:    "repo1",
				Number:  99,
				Title:   "fix conflict",
				Author:  "app/kubestellar-hive",
				Labels:  []string{"needs-rebase", "agent/scanner"},
				HeadRef: "scanner/fix-99",
			}},
		},
	}
	result, _ := s.formatPRListWithPolicyForAgent(actionable, "scanner")
	if !strings.Contains(result, "[mergeable_state=needs-rebase, lane=scanner] [CONFLICT, yours]") {
		t.Fatalf("missing own conflict marker in output: %s", result)
	}
}

func TestFormatPRList_AnnotatesDirtyOwnPRWithoutNeedsRebaseLabel(t *testing.T) {
	s := newScheduler()
	actionable := &github.ActionableResult{
		PRs: github.PRResult{
			Count: 1,
			Items: []github.PullRequest{{
				Repo:           "repo1",
				Number:         101,
				Title:          "fix dirty conflict",
				Author:         "kubestellar-hive[bot]",
				AppAuthored:    true,
				Labels:         []string{"agent/scanner"},
				MergeableState: "dirty",
			}},
		},
	}
	result, _ := s.formatPRListWithPolicyForAgent(actionable, "scanner")
	if !strings.Contains(result, "[mergeable_state=dirty, lane=scanner] [CONFLICT, yours]") {
		t.Fatalf("missing dirty own conflict marker in output: %s", result)
	}
}

func TestFormatPRList_AnnotatesConflictWithoutYoursMarker(t *testing.T) {
	s := newScheduler()
	actionable := &github.ActionableResult{
		PRs: github.PRResult{
			Count: 1,
			Items: []github.PullRequest{{
				Repo:    "repo1",
				Number:  100,
				Title:   "human conflict",
				Author:  "alice",
				Labels:  []string{"needs-rebase"},
				HeadRef: "scanner/fix-100",
			}},
		},
	}
	result, _ := s.formatPRListWithPolicyForAgent(actionable, "scanner")
	if !strings.Contains(result, "[mergeable_state=needs-rebase, lane=scanner]") {
		t.Fatalf("missing PR annotations in output: %s", result)
	}
	if strings.Contains(result, "[CONFLICT, yours]") {
		t.Fatalf("unexpected own conflict marker in output: %s", result)
	}
}

func TestFormatPRList_AnnotatesOwnChangesRequestedPR(t *testing.T) {
	s := newScheduler()
	pr := github.PullRequest{
		Repo:        "repo1",
		Number:      102,
		Title:       "fix review",
		Author:      "app/kubestellar-hive",
		AppAuthored: true,
		Labels:      []string{"agent/scanner"},
		Protection:  &github.ProtectionFacts{ReviewDecision: github.ReviewDecisionChangesRequested},
	}
	list := func(pr github.PullRequest, agent string) string {
		result, _ := s.formatPRListWithPolicyForAgent(&github.ActionableResult{
			PRs: github.PRResult{Count: 1, Items: []github.PullRequest{pr}},
		}, agent)
		return result
	}
	if result := list(pr, "scanner"); !strings.Contains(result, "[CHANGES REQUESTED, yours]") {
		t.Fatalf("missing own changes-requested marker: %s", result)
	}
	if result := list(pr, "outreach"); strings.Contains(result, "[CHANGES REQUESTED, yours]") {
		t.Fatalf("marker leaked to another lane: %s", result)
	}
	pr.Protection = &github.ProtectionFacts{ReviewDecision: github.ReviewDecisionChangesRequested, LatestHumanReviewAddressed: true}
	if result := list(pr, "scanner"); strings.Contains(result, "[CHANGES REQUESTED, yours]") {
		t.Fatalf("addressed review must not be marked: %s", result)
	}
	pr.Protection = nil
	if result := list(pr, "scanner"); strings.Contains(result, "[CHANGES REQUESTED, yours]") {
		t.Fatalf("no review state must not be marked: %s", result)
	}
}

func TestFormatMergeEligibleDataShowsQueuedMarker(t *testing.T) {
	result := formatMergeEligibleData([]byte(`{"merge_eligible":[{"number":7,"repo":"acme/widget","title":"fix it","queued":true}]}`), maxPRsPerKick)
	if !strings.Contains(result, "#7 acme/widget [queued for auto-merge]") {
		t.Fatalf("queued marker missing from merge-eligible output: %s", result)
	}
}

// ---------------------------------------------------------------------------
// substituteTemplateWithPolicy
// ---------------------------------------------------------------------------

func TestSubstituteTemplate_BasicVars(t *testing.T) {
	cfg := &config.Config{
		Project: config.ProjectConfig{
			Org:         "myorg",
			Name:        "MyProject",
			PrimaryRepo: "main-repo",
			AIAuthor:    "ai-bot",
			Repos:       []string{"repo1", "repo2"},
		},
	}
	s := New(cfg, testLogger())

	actionable := &github.ActionableResult{
		Issues: github.IssueResult{Count: 5, SLAViolations: 2},
		PRs:    github.PRResult{Count: 3},
		Hold:   github.HoldResult{Total: 1},
	}

	template := "Agent: ${AGENT_NAME}, Issues: ${QUEUE_ISSUES}, PRs: ${QUEUE_PRS}, Hold: ${QUEUE_HOLD}, SLA: ${SLA_VIOLATIONS}"
	result, _ := s.substituteTemplateWithPolicy(template, actionable, "scanner", nil)

	if !strings.Contains(result, "Agent: scanner") {
		t.Errorf("expected agent name substitution: %s", result)
	}
	if !strings.Contains(result, "Issues: 5") {
		t.Errorf("expected issue count: %s", result)
	}
	if !strings.Contains(result, "PRs: 3") {
		t.Errorf("expected PR count: %s", result)
	}
	if !strings.Contains(result, "Hold: 1") {
		t.Errorf("expected hold count: %s", result)
	}
	if !strings.Contains(result, "SLA: 2") {
		t.Errorf("expected SLA violations: %s", result)
	}
}

func TestSubstituteTemplate_ProjectVars(t *testing.T) {
	cfg := &config.Config{
		Project: config.ProjectConfig{
			Org:         "testorg",
			Name:        "TestProj",
			PrimaryRepo: "core",
			AIAuthor:    "ai-author",
			Repos:       []string{"core", "docs"},
		},
	}
	s := New(cfg, testLogger())

	actionable := &github.ActionableResult{}
	template := "Org: ${PROJECT_ORG}, Name: ${PROJECT_NAME}, Repo: ${PROJECT_PRIMARY_REPO}, Author: ${PROJECT_AI_AUTHOR}, Repos: ${PROJECT_REPOS_LIST}"
	result, _ := s.substituteTemplateWithPolicy(template, actionable, "test", nil)

	if !strings.Contains(result, "Org: testorg") {
		t.Errorf("expected org: %s", result)
	}
	if !strings.Contains(result, "Name: TestProj") {
		t.Errorf("expected project name: %s", result)
	}
	if !strings.Contains(result, "Repo: testorg/core") {
		t.Errorf("expected primary repo: %s", result)
	}
	if !strings.Contains(result, "Author: ai-author") {
		t.Errorf("expected AI author: %s", result)
	}
	if !strings.Contains(result, "Repos: core, docs") {
		t.Errorf("expected repos list: %s", result)
	}
}

func TestSubstituteTemplate_IssueAndPRLists(t *testing.T) {
	cfg := &config.Config{
		Project: config.ProjectConfig{
			Org:   "org",
			Repos: []string{"r"},
		},
	}
	s := New(cfg, testLogger())

	actionable := &github.ActionableResult{
		PRs: github.PRResult{
			Count: 1,
			Items: []github.PullRequest{{Repo: "r", Number: 5, Title: "pr title", Author: "u"}},
		},
	}
	issues := []github.Issue{
		{Repo: "r", Number: 1, Title: "issue title", Labels: []string{"bug"}, AgeMinutes: 10, Lane: "scanner"},
	}

	template := "Issues:\n${ISSUE_LIST}\nPRs:\n${PR_LIST}"
	result, _ := s.substituteTemplateWithPolicy(template, actionable, "scanner", issues)

	if !strings.Contains(result, "r#1") {
		t.Errorf("expected issue in output: %s", result)
	}
	if !strings.Contains(result, "r#5") {
		t.Errorf("expected PR in output: %s", result)
	}
}

func TestSubstituteTemplate_SpecialRepoVars(t *testing.T) {
	cfg := &config.Config{
		Project: config.ProjectConfig{
			Org:         "myorg",
			PrimaryRepo: "main",
			Repos:       []string{"main"},
		},
	}
	s := New(cfg, testLogger())

	actionable := &github.ActionableResult{}
	template := "Homebrew: ${PROJECT_HOMEBREW_REPO}, Hive: ${HIVE_REPO}"
	result, _ := s.substituteTemplateWithPolicy(template, actionable, "test", nil)

	if !strings.Contains(result, "Homebrew: myorg/homebrew-tap") {
		t.Errorf("expected homebrew repo: %s", result)
	}
	if !strings.Contains(result, "Hive: myorg/hive") {
		t.Errorf("expected hive repo: %s", result)
	}
}

func TestSubstituteTemplate_AuthAndRepos(t *testing.T) {
	cfg := &config.Config{
		Project: config.ProjectConfig{
			Org:   "org",
			Repos: []string{"r1"},
		},
	}
	s := New(cfg, testLogger())

	actionable := &github.ActionableResult{}
	template := "${GH_AUTH}${AUTHORIZED_REPOS}"
	result, _ := s.substituteTemplateWithPolicy(template, actionable, "test", nil)

	if !strings.Contains(result, "GH_TOKEN") {
		t.Errorf("expected GH auth instructions: %s", result)
	}
	if !strings.Contains(result, "AUTHORIZED REPOS") {
		t.Errorf("expected authorized repos: %s", result)
	}
}

func TestSubstituteTemplate_TimestampPresent(t *testing.T) {
	cfg := &config.Config{
		Project: config.ProjectConfig{
			Org:   "org",
			Repos: []string{"r"},
		},
	}
	s := New(cfg, testLogger())

	actionable := &github.ActionableResult{}
	template := "Time: ${TIMESTAMP}"
	result, _ := s.substituteTemplateWithPolicy(template, actionable, "test", nil)

	// Should contain the timestamp, not the placeholder
	if strings.Contains(result, "${TIMESTAMP}") {
		t.Error("expected TIMESTAMP to be substituted")
	}
	if !strings.Contains(result, "Time: ") {
		t.Error("expected Time prefix")
	}
}

// ---------------------------------------------------------------------------
// loadPromptTemplate — test with temp file
// ---------------------------------------------------------------------------

// redirectPolicySeams points every /data policy seam (agentHomeDir,
// userSavedPolicyDir, clonedPoliciesDir) at fresh empty temp dirs so the
// template loaders can never read live production state on a hive host
// (#4585). Restores the originals via t.Cleanup.
func redirectPolicySeams(t *testing.T) {
	t.Helper()
	t.Cleanup(setPolicyDirsForTest(t.TempDir(), t.TempDir(), t.TempDir()))
}

func TestLoadPromptTemplate_FromPoliciesDir(t *testing.T) {
	redirectPolicySeams(t)
	tmpDir := t.TempDir()
	// Use an agent name that cannot exist in the live /data/agents or
	// /data/policies paths, which loadPromptTemplate consults first; a real
	// deployed name like "scanner" would be shadowed on a hive host.
	const agentName = "hermetic-test-agent-xyz"
	// Create the template file
	templatePath := tmpDir + "/examples/kubestellar/agents/" + agentName + ".md"
	os.MkdirAll(tmpDir+"/examples/kubestellar/agents", 0o755)
	os.WriteFile(templatePath, []byte("Hello ${AGENT_NAME}"), 0o644)

	cfg := &config.Config{
		Policies: config.PoliciesConfig{
			LocalDir: tmpDir,
		},
		Project: config.ProjectConfig{Org: "org", Repos: []string{"r"}},
	}
	s := New(cfg, testLogger())
	result := s.loadPromptTemplate(agentName)
	if result != "Hello ${AGENT_NAME}" {
		t.Errorf("got %q, want template content", result)
	}
}

func TestLoadPromptTemplate_NotFound(t *testing.T) {
	redirectPolicySeams(t)
	cfg := &config.Config{
		Policies: config.PoliciesConfig{
			LocalDir: "/nonexistent",
		},
	}
	s := New(cfg, testLogger())
	result := s.loadPromptTemplate("nonexistent-agent-xyz")
	if result != "" {
		t.Errorf("expected empty string for missing template, got %q", result)
	}
}

// ---------------------------------------------------------------------------
// buildAgentMessage with template
// ---------------------------------------------------------------------------

func TestBuildAgentMessage_UsesTemplate(t *testing.T) {
	redirectPolicySeams(t)
	tmpDir := t.TempDir()
	templatePath := tmpDir + "/examples/kubestellar/agents/custom-agent.md"
	os.MkdirAll(tmpDir+"/examples/kubestellar/agents", 0o755)
	os.WriteFile(templatePath, []byte("Custom: ${AGENT_NAME} issues=${QUEUE_ISSUES}"), 0o644)

	cfg := &config.Config{
		Policies: config.PoliciesConfig{LocalDir: tmpDir},
		Project:  config.ProjectConfig{Org: "org", Repos: []string{"r"}},
	}
	s := New(cfg, testLogger())

	actionable := &github.ActionableResult{
		Issues: github.IssueResult{Count: 7},
	}
	result := s.BuildAgentMessage("custom-agent", nil, actionable)
	if !strings.Contains(result, "[agent:custom-agent]") {
		t.Errorf("expected kick header: %s", result)
	}
	if !strings.Contains(result, "Custom: custom-agent issues=7") {
		t.Errorf("expected template substitution: %s", result)
	}
}

// ---------------------------------------------------------------------------
// buildQualityMessage — additional branch coverage
// ---------------------------------------------------------------------------

func TestBuildQualityMessage_NoIssues(t *testing.T) {
	s := newScheduler()
	actionable := &github.ActionableResult{}
	msg := s.buildQualityMessage(nil, actionable)

	if !strings.Contains(msg, "[agent:quality]") {
		t.Error("expected quality header")
	}
	if strings.Contains(msg, "TEST-RELATED ISSUES") {
		t.Error("should not have issues section when none exist")
	}
	if !strings.Contains(msg, "COVERAGE TARGET: 91%") {
		t.Error("expected coverage target")
	}
}

func TestBuildQualityMessage_WithIssues(t *testing.T) {
	s := newScheduler()
	issues := []github.Issue{
		{Repo: "r", Number: 1, Title: "test gap", Lane: "quality", Labels: []string{"test"}},
	}
	actionable := &github.ActionableResult{
		Issues: github.IssueResult{Count: 1, Items: issues},
	}
	msg := s.buildQualityMessage(issues, actionable)
	if !strings.Contains(msg, "TEST-RELATED ISSUES (1)") {
		t.Error("expected issues section")
	}
}

func TestBuildQualityMessage_TruncatesTitle(t *testing.T) {
	s := newScheduler()
	longTitle := strings.Repeat("z", 80)
	issues := []github.Issue{
		{Repo: "r", Number: 1, Title: longTitle, Lane: "quality", Labels: []string{}},
	}
	actionable := &github.ActionableResult{
		Issues: github.IssueResult{Count: 1, Items: issues},
	}
	msg := s.buildQualityMessage(issues, actionable)
	if strings.Contains(msg, longTitle) {
		t.Error("expected title to be truncated")
	}
}

// ---------------------------------------------------------------------------
// buildArchitectMessage — additional branch coverage
// ---------------------------------------------------------------------------

func TestBuildArchitectMessage_WithIssues(t *testing.T) {
	s := newScheduler()
	issues := []github.Issue{
		{Repo: "r", Number: 1, Title: "refactor", Lane: "architect", Labels: []string{"arch"}},
	}
	actionable := &github.ActionableResult{
		Issues: github.IssueResult{Count: 1, Items: issues},
		PRs:    github.PRResult{Count: 2},
		Hold:   github.HoldResult{Total: 0},
	}
	msg := s.buildArchitectMessage(issues, actionable)
	if !strings.Contains(msg, "ARCHITECTURE-RELATED ISSUES (1)") {
		t.Error("expected architecture issues section")
	}
	if !strings.Contains(msg, "r#1") {
		t.Error("expected issue reference")
	}
}

func TestBuildArchitectMessage_TruncatesTitle(t *testing.T) {
	s := newScheduler()
	longTitle := strings.Repeat("a", 80)
	issues := []github.Issue{
		{Repo: "r", Number: 1, Title: longTitle, Lane: "architect", Labels: []string{}},
	}
	actionable := &github.ActionableResult{
		Issues: github.IssueResult{Count: 1, Items: issues},
	}
	msg := s.buildArchitectMessage(issues, actionable)
	if strings.Contains(msg, longTitle) {
		t.Error("expected title truncation")
	}
}

// ---------------------------------------------------------------------------
// buildGenericMessage — branch for knowledge priming
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// buildAgentListAndRoles
// ---------------------------------------------------------------------------

func TestBuildAgentListAndRoles_WithAgents(t *testing.T) {
	cfg := &config.Config{
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{
				"scanner":    {Backend: "claude", Model: "sonnet", DisplayName: "Scanner Agent", Enabled: true},
				"supervisor": {Backend: "claude", Model: "opus", Enabled: true},
			},
		},
		Project: config.ProjectConfig{Org: "org", Repos: []string{"r"}},
	}
	s := New(cfg, testLogger())
	list, roles := s.buildAgentListAndRoles()

	// list should contain both agent names
	if !strings.Contains(list, "scanner") {
		t.Errorf("expected scanner in list: %s", list)
	}
	if !strings.Contains(list, "supervisor") {
		t.Errorf("expected supervisor in list: %s", list)
	}

	// roles should show display name and model
	if !strings.Contains(roles, "Scanner Agent") {
		t.Errorf("expected display name in roles: %s", roles)
	}
	if !strings.Contains(roles, "sonnet") {
		t.Errorf("expected model in roles: %s", roles)
	}
	// supervisor has no display name, should use the key
	if !strings.Contains(roles, "supervisor") {
		t.Errorf("expected supervisor key in roles: %s", roles)
	}
}

func TestBuildAgentListAndRoles_EmptyModel(t *testing.T) {
	cfg := &config.Config{
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{
				"worker": {Backend: "claude", Enabled: true},
			},
		},
		Project: config.ProjectConfig{Org: "org", Repos: []string{"r"}},
	}
	s := New(cfg, testLogger())
	_, roles := s.buildAgentListAndRoles()
	if !strings.Contains(roles, "default") {
		t.Errorf("expected default model: %s", roles)
	}
}

func TestSubstituteTemplate_AgentListVars(t *testing.T) {
	cfg := &config.Config{
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{
				"scanner": {Backend: "claude", Model: "sonnet", Enabled: true},
			},
		},
		Project: config.ProjectConfig{
			Org:   "org",
			Repos: []string{"r"},
		},
	}
	s := New(cfg, testLogger())

	actionable := &github.ActionableResult{}
	template := "Agents: ${AGENT_LIST}, Enabled: ${ENABLED_AGENTS}, Roles:\n${AGENT_ROLES}"
	result, _ := s.substituteTemplateWithPolicy(template, actionable, "test", nil)

	if !strings.Contains(result, "scanner") {
		t.Errorf("expected scanner in agent list: %s", result)
	}
	// AGENT_LIST and ENABLED_AGENTS should be the same
	if strings.Contains(result, "${AGENT_LIST}") {
		t.Error("AGENT_LIST not substituted")
	}
	if strings.Contains(result, "${ENABLED_AGENTS}") {
		t.Error("ENABLED_AGENTS not substituted")
	}
}

func TestBuildGenericMessage_WithIssues(t *testing.T) {
	s := newScheduler()
	issues := []github.Issue{
		{Repo: "r", Number: 1, Title: "custom work", Lane: "custom", Labels: []string{}},
	}
	actionable := &github.ActionableResult{
		Issues: github.IssueResult{Count: 1, Items: issues},
	}
	msg := s.buildGenericMessage("custom", issues, actionable)
	if !strings.Contains(msg, "Work items (1)") {
		t.Error("expected work items section")
	}
	if !strings.Contains(msg, "r#1") {
		t.Error("expected issue reference")
	}
}

// A human-filed issue ranked by governor.labels.priority_order names the
// label and its resolved priority in its kick marker
// (hivecommons/hive#21461, #22215).
func TestIssuePriorityMarker_NamesPriorityLabel(t *testing.T) {
	github.SetActionablePriorityOrder(nil)
	github.SetLabelPriorityMapping(nil)
	t.Cleanup(func() {
		github.SetActionablePriorityOrder(nil)
		github.SetLabelPriorityMapping(nil)
	})
	urgent := github.Issue{Repo: "repo", Number: 1, Author: "alice", AuthorIsHuman: true, Labels: []string{"bug", "priority/critical-urgent"}}
	if got := issuePriorityMarker(urgent); got != "[human, priority/critical-urgent, urgent]" {
		t.Fatalf("marker = %q, want [human, priority/critical-urgent, urgent]", got)
	}
	plain := github.Issue{Repo: "repo", Number: 2, Author: "bob", AuthorIsHuman: true, Labels: []string{"bug"}}
	if got := issuePriorityMarker(plain); got != "[human]" {
		t.Fatalf("marker = %q, want [human]", got)
	}
}

// A hive-filed child the relay split out of an approved parent (#9840) ranks
// in the acknowledged tier and the kick line names the parent, so a reader
// can check the claim without opening the issue.
func TestIssuePriorityMarker_ParentAcknowledgementIsNamed(t *testing.T) {
	s := newScheduler()
	issues := []github.Issue{
		{Repo: "repo", Number: 1, Title: "untouched hive-filed", Author: "hive[bot]", AgeMinutes: 500},
		{Repo: "repo", Number: 2, Title: "split child", Author: "hive[bot]", HumanAcknowledged: true, AckSource: "parent #9802", AgeMinutes: 5},
		{Repo: "repo", Number: 3, Title: "labelled", Author: "hive[bot]", HumanAcknowledged: true, AgeMinutes: 5},
	}
	if got := issuePriorityMarker(issues[1]); got != "[hive-filed+parent-ack #9802]" {
		t.Fatalf("marker = %q, want [hive-filed+parent-ack #9802]", got)
	}
	if got := issuePriorityMarker(issues[2]); got != "[hive-filed+ack]" {
		t.Fatalf("marker = %q, want [hive-filed+ack]", got)
	}
	github.RankActionableIssues(issues)
	result, _ := s.formatIssueListWithPolicy(issues)
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(result), "\n") {
		if strings.HasPrefix(line, "  ") {
			lines = append(lines, line)
		}
	}
	if len(lines) != 3 || strings.Contains(lines[0], "repo#1 ") || !strings.Contains(result, "[hive-filed+parent-ack #9802]") {
		t.Fatalf("kick list should rank the split child above the untouched backlog and name its parent:\n%s", result)
	}
}
