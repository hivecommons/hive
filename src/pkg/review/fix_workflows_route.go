package review

import (
	"path"
	"strings"
)

// workflowsDir is the directory GitHub refuses a push into from a token
// without the Workflows permission.
const workflowsDir = ".github/workflows/"

// planFixer picks the agent a fix kick goes to. It is selectFixerAgent's
// choice (from), unless the PR edits a file under .github/workflows/ and that
// choice cannot push it to the PR's repo: then the first candidate in the
// same order that can, with the repo's workflows lanes (WorkflowsLanes) tried
// last, takes the fix and routed is true. With no such candidate the choice
// stands, so the workflow check never parks a fix that would not park today.
//
// Only the hive's own PRs are moved. A contributor PR the hive adopted in
// place (stage 074) keeps its usual fixer: its branch carries workflow
// changes a contributor wrote, and a token that can push workflow files must
// not be the one that republishes them.
func planFixer(pr PullRequest, opts DispatchOptions, touchesWorkflows func() bool) (agent, from string, routed bool) {
	from = selectFixerAgent(pr, opts)
	pushes := opts.FixerPushesWorkflows
	if pushes == nil || touchesWorkflows == nil || adoptedOwnsBranch(pr) || (from != "" && pushes(from, pr.Repo)) {
		return from, from, false
	}
	candidates := fixerCandidates(pr, opts)
	if opts.WorkflowsLanes != nil {
		for _, lane := range opts.WorkflowsLanes(pr.Repo) {
			candidates = append(candidates, strings.TrimSpace(lane))
		}
	}
	for _, candidate := range candidates {
		if !fixerUsable(candidate, opts) || !pushes(candidate, pr.Repo) {
			continue
		}
		// The PR's files are read only here, once a candidate exists that
		// would change the answer.
		if touchesWorkflows() {
			return candidate, from, true
		}
		break
	}
	return from, from, false
}

// workflowFilesCheck returns a lazy, memoized report of whether pr edits a
// workflow file. It reuses pr.ChangedFiles when the planner already has them
// and otherwise asks opts.PRChangedFiles once; files it cannot read count as
// no workflow edit, so the PR routes as it always has.
func workflowFilesCheck(pr PullRequest, opts DispatchOptions) func() bool {
	done, touches := false, false
	return func() bool {
		if done {
			return touches
		}
		done = true
		paths, known := pr.ChangedFiles, pr.ChangedFilesKnown
		if !known && opts.PRChangedFiles != nil {
			paths, known = opts.PRChangedFiles(pr)
		}
		touches = known && touchesWorkflowFiles(paths)
		return touches
	}
}

// touchesWorkflowFiles reports whether any path is under .github/workflows/
// at the repository root.
func touchesWorkflowFiles(paths []string) bool {
	for _, p := range paths {
		if strings.HasPrefix(path.Clean(strings.TrimSpace(p)), workflowsDir) {
			return true
		}
	}
	return false
}
