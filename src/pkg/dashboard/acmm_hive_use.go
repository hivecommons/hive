package dashboard

// ACMMHiveUse says whether anything in the hive reads the files a criterion
// asks for (#21514). It is information for the operator choosing which gap
// issues to file: it changes no score, no level and no default selection.
type ACMMHiveUse string

const (
	// ACMMHiveUseUsed: hive code or the prompts it gives its agents read
	// one of the criterion's files.
	ACMMHiveUseUsed ACMMHiveUse = "used"
	// ACMMHiveUseOtherTool: the files are read by a tool other than the
	// hive (CI, an editor, Claude Code, Copilot, Cursor, a policy engine).
	ACMMHiveUseOtherTool ACMMHiveUse = "other_tool"
	// ACMMHiveUseInformational: documentation or reports for people;
	// nothing in the hive reads the files.
	ACMMHiveUseInformational ACMMHiveUse = "informational"
)

// acmmHiveUseMarker is one criterion's marker and the sentence that names
// where the hive reads the file, or which tool does.
type acmmHiveUseMarker struct {
	use  ACMMHiveUse
	note string
}

// acmmHiveUseByID holds the marker for every universal criterion. Each entry
// was checked against non-test Go code under src/ (the acmm_* files
// excluded): "used" names the reader. A criterion with several patterns is
// "used" when the hive reads any one of them; the note says which.
// TestACMMHiveUse_EveryCriterionMarked fails when a criterion has no entry.
var acmmHiveUseByID = map[string]acmmHiveUseMarker{
	// L0
	"acmm:prereq-test-suite": {ACMMHiveUseOtherTool,
		"Run by your CI and test tooling; the hive sees only the check results, not these files."},
	"acmm:prereq-e2e": {ACMMHiveUseOtherTool,
		"Run by your CI; the hive sees only the check results, not these files."},
	"acmm:prereq-cicd": {ACMMHiveUseUsed,
		"The workflow-model ingest reads every GitHub Actions workflow (pkg/workflowmodel/ingest), and the hive waits on the required checks CI reports."},
	"acmm:prereq-pr-template": {ACMMHiveUseUsed,
		"The workflow-model intake reads the pull request template's checklist (pkg/workflowmodel/ingest)."},
	"acmm:prereq-issue-template": {ACMMHiveUseUsed,
		"The workflow-model intake reads issue templates and their labels (pkg/workflowmodel/ingest)."},
	"acmm:prereq-contrib-guide": {ACMMHiveUseUsed,
		"Review preflight reads CONTRIBUTING.md and the documents it links (pkg/reviewpreflight); the workflow-model intake reads its label names."},
	"acmm:prereq-code-style": {ACMMHiveUseOtherTool,
		"Read by your linters, formatters and editors; the hive does not read it."},
	"acmm:prereq-coverage-gate": {ACMMHiveUseOtherTool,
		"Read by Codecov or your CI coverage step; the hive does not read it."},

	// L2
	"acmm:agent-instructions": {ACMMHiveUseUsed,
		"AGENTS.md is prepended to agent prompts (crux/agentsmd); review preflight also reads AGENTS.md, CLAUDE.md and .github/copilot-instructions.md."},
	"acmm:prompts-catalog": {ACMMHiveUseOtherTool,
		"Prompt and agent files for Copilot or other assistants; the hive does not read them."},
	"acmm:editor-config": {ACMMHiveUseOtherTool,
		"Read by editors that support EditorConfig; the hive does not read it."},
	"acmm:simple-skills": {ACMMHiveUseUsed,
		"skills/<name>.md files are added to agent prompts (crux/agentsmd); .claude/skills/ and .claude/commands/ are for Claude Code only."},
	"acmm:correction-capture": {ACMMHiveUseOtherTool,
		"Memory files for Claude Code or similar assistants; the hive does not read them."},

	// L3
	"acmm:pr-acceptance-metric": {ACMMHiveUseInformational,
		"Metrics scripts and reports for people; nothing in the hive reads them."},
	"acmm:pr-review-rubric": {ACMMHiveUseInformational,
		"Nothing in the hive reads these paths directly; hive reviewers see a rubric only when AGENTS.md, CONTRIBUTING.md or README links to it (pkg/reviewpreflight)."},
	"acmm:quality-dashboard": {ACMMHiveUseInformational,
		"Quality reports for people; nothing in the hive reads them."},
	"acmm:ci-matrix": {ACMMHiveUseOtherTool,
		"Run by GitHub Actions; the hive sees only the check results."},
	"acmm:layered-safety": {ACMMHiveUseOtherTool,
		"Claude Code project settings; no hive code reads them."},
	"acmm:mechanical-enforcement": {ACMMHiveUseOtherTool,
		"Claude Code project settings; no hive code reads them."},
	"acmm:session-summary": {ACMMHiveUseOtherTool,
		"Claude Code session notes; the hive does not read them (it only tells agents to keep per-PR notes out of shared files)."},
	"acmm:structural-gates": {ACMMHiveUseOtherTool,
		"Claude Code project settings; no hive code reads them."},

	// L4
	"acmm:auto-qa-tuning": {ACMMHiveUseOtherTool,
		"GitHub Actions automation; the hive does not read it."},
	"acmm:nightly-compliance": {ACMMHiveUseOtherTool,
		"Run by GitHub Actions; the hive sees only the check results."},
	"acmm:copilot-review-apply": {ACMMHiveUseOtherTool,
		"A review-apply workflow for Copilot or another assistant; the hive does not read it and credits its own review-fix loop instead."},
	"acmm:auto-label": {ACMMHiveUseUsed,
		"The workflow-model intake reads .github/labeler.yml for label names (pkg/workflowmodel/ingest); the labeling workflows run in GitHub Actions."},
	"acmm:ai-fix-workflow": {ACMMHiveUseOtherTool,
		"An AI workflow in GitHub Actions (for example Claude Code); the hive does not read it."},
	"acmm:tier-classifier": {ACMMHiveUseInformational,
		"Risk-tier documents and PR-size workflows; nothing in the hive reads them."},
	"acmm:security-ai-md": {ACMMHiveUseInformational,
		"A policy document for people; nothing in the hive reads it."},
	"acmm:session-continuity": {ACMMHiveUseOtherTool,
		"Claude Code session files; the hive does not read them."},
	"acmm:cross-session-knowledge": {ACMMHiveUseUsed,
		"The hive indexes docs/knowledge/ (or src/docs/knowledge/) as a knowledge source at boot and primes agents from it (cmd/hive/boot_knowledge_seed.go); the other paths need configuring."},

	// L5
	"acmm:github-actions-ai": {ACMMHiveUseOtherTool,
		"Claude Code in GitHub Actions; the hive does not read it and credits its own agent loop instead."},
	"acmm:auto-qa-self-tuning": {ACMMHiveUseOtherTool,
		"GitHub Actions automation; the hive does not read it."},
	"acmm:public-metrics": {ACMMHiveUseInformational,
		"Public metrics for people; nothing in the hive reads them."},
	"acmm:policy-as-code": {ACMMHiveUseOtherTool,
		"Read by a policy engine such as OPA, Conftest or Kyverno; the hive does not read it."},
	"acmm:reflection-log": {ACMMHiveUseInformational,
		"Reflection notes for people; nothing in the hive reads them unless docs/reflections/ is added as a knowledge source."},

	// L6
	"acmm:auto-issue-gen": {ACMMHiveUseOtherTool,
		"An issue-generation workflow or script; the hive does not read it."},
	"acmm:multi-agent-orchestration": {ACMMHiveUseOtherTool,
		"Your own orchestration workflow or scripts; the hive does not read them."},
	"acmm:strategic-dashboard": {ACMMHiveUseInformational,
		"Strategy documents and reports for people; nothing in the hive reads them."},
	"acmm:merge-queue": {ACMMHiveUseOtherTool,
		"Merge-queue configuration for GitHub Actions or Prow Tide; the hive does not read it."},
	"acmm:risk-assessment-config": {ACMMHiveUseInformational,
		"Nothing in the hive reads these files."},
	"acmm:observability-runbook": {ACMMHiveUseInformational,
		"A runbook for people; nothing in the hive reads it."},
	"aef:task-traceability": {ACMMHiveUseInformational,
		"Task logs for people; nothing in the hive reads them."},
	"aef:structural-gates": {ACMMHiveUseUsed,
		"The workflow-model intake reads CODEOWNERS for approvers and reviewers (pkg/workflowmodel/ingest), and review preflight gives it to reviewers as context (pkg/reviewpreflight); the other paths are not read."},
	"aef:session-continuity": {ACMMHiveUseUsed,
		"AGENTS.md is prepended to agent prompts (crux/agentsmd); review preflight also reads AGENTS.md, CLAUDE.md and .github/copilot-instructions.md."},
	"aef:audit-trail": {ACMMHiveUseOtherTool,
		"An audit workflow or script in GitHub Actions; the hive does not read it."},
	"aef:cross-tool-config": {ACMMHiveUseUsed,
		"AGENTS.md is prepended to agent prompts (crux/agentsmd) and read by review preflight (pkg/reviewpreflight)."},
	"aef:change-classification": {ACMMHiveUseInformational,
		"A classification document for people; nothing in the hive reads it."},
}

// HiveUse returns the criterion's marker and its note. A criterion with no
// entry reports informational with an empty note; the catalogue test keeps
// that from happening.
func (c ACMMCriterion) HiveUse() (ACMMHiveUse, string) {
	if m, ok := acmmHiveUseByID[c.ID]; ok {
		return m.use, m.note
	}
	return ACMMHiveUseInformational, ""
}

// acmmHiveUseIssueLine is the line a filed gap issue carries so whoever
// picks it up knows whether the hive will read the file it adds.
func acmmHiveUseIssueLine(c *ACMMCriterion) string {
	use, note := c.HiveUse()
	switch use {
	case ACMMHiveUseUsed:
		return "**Used by the hive:** " + note
	case ACMMHiveUseOtherTool:
		return "**For another tool:** " + note
	default:
		return "**Informational:** " + note
	}
}
