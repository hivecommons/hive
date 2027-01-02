package dashboard

import (
	"context"
	"fmt"
	"strings"
	"sync"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Adopt and Adopt now on a PR whose diff edits a file the workflow fence
// holds never take effect (hivecommons/hive#23330): the adoption engine
// refuses a forced or requested adoption of such a head, since superseding
// it would publish the edits on a branch of the base repository
// (automerge.AdoptionWorkflowRefusedComment), and parks the PR at 085 with
// adoption-stalled:contributor-lane:workflow-path. The decision endpoint
// reads the PR's files and refuses the decision up front instead of
// answering "adoption-queued", and the row offers Adopt now disabled with
// the reason on a head known to carry such edits.

// adoptWorkflowRefusedReason is the engine's 085 reason for the refusal.
const adoptWorkflowRefusedReason = stagelabels.LaneReasonAdoptionStalledPrefix + stageengineprstage.ContributorLaneReasonWorkflowPath

// adoptWorkflowFenceWhy says why the hive cannot adopt such a PR, and
// adoptWorkflowFenceNext what a person can do instead.
const (
	adoptWorkflowFenceWhy  = "the PR edits " + stageengineprstage.FencedFileList + ", and the hive will not publish those edits on a branch of this repository, so it cannot adopt the PR"
	adoptWorkflowFenceNext = "A maintainer pushes the fix to the PR's own branch and merges it, or cherry-picks it onto a maintainer-owned branch, or closes it as superseded."
)

// takeoverAdoptNowDisabledWorkflowPath is the Adopt now / Adopt disabled
// reason on such a head: the why and the ways out.
const takeoverAdoptNowDisabledWorkflowPath = adoptWorkflowFenceWhy + ". " + adoptWorkflowFenceNext

// adoptWorkflowFenceCacheCap bounds the per-head memory; the map is reset
// when it fills, which at worst offers Adopt now again until the next
// refusal.
const adoptWorkflowFenceCacheCap = 4096

// adoptWorkflowFenceCache remembers, per PR, the head whose changed files
// the decision endpoint found to edit a fenced file. The row
// has no file list of its own, so this is how a refused Adopt now stops
// being offered for that head.
type adoptWorkflowFenceCache struct {
	mu    sync.Mutex
	heads map[string]string
}

// note records the verdict for key at head: a fenced head is remembered, a
// clean one forgets any earlier head.
func (c *adoptWorkflowFenceCache) note(key, head string, fenced bool) {
	head = strings.TrimSpace(head)
	c.mu.Lock()
	defer c.mu.Unlock()
	if !fenced || head == "" {
		delete(c.heads, key)
		return
	}
	if c.heads == nil || len(c.heads) >= adoptWorkflowFenceCacheCap {
		c.heads = map[string]string{}
	}
	c.heads[key] = head
}

// fenced reports whether key's head was found to edit workflow files.
func (c *adoptWorkflowFenceCache) fenced(key, head string) bool {
	if head == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.heads[key] == head
}

// repoItemAdoptWorkflowFenced reads the PR's head and complete changed-file
// list and reports whether the diff edits a fenced file (CI workflow /
// action, boundary-guard rule, pinned workflow golden), the
// fence the adoption engine refuses a forced or requested adoption on. The
// verdict is remembered for the row. An unreadable or incomplete file list
// is an error: the endpoint cannot say the adoption would take effect.
func (s *Server) repoItemAdoptWorkflowFenced(ctx context.Context, repoFull string, number int) (bool, error) {
	owner, repoName, _ := strings.Cut(repoFull, "/")
	api := s.deps.GHClient.GoGitHub()
	pr, _, err := api.PullRequests.Get(ctx, owner, repoName, number)
	if err != nil {
		return false, fmt.Errorf("reading PR %s#%d: %w", repoFull, number, err)
	}
	files, err := ghpkg.ListPRChangedFiles(ctx, api, owner, repoName, pr)
	if err != nil {
		return false, fmt.Errorf("reading the changed files of %s#%d: %w", repoFull, number, err)
	}
	fenced := automerge.AdoptionWorkflowFenced(files)
	s.adoptWorkflowFence.note(stagelabels.Key(repoFull, number), pr.GetHead().GetSHA(), fenced)
	return fenced, nil
}

// repoItemAdoptWorkflowRefusedResult is the refused answer to Adopt / Adopt
// now on such a PR; Close as superseded is the way out the dashboard can
// take itself.
func repoItemAdoptWorkflowRefusedResult(repoFull string, number int) *RowActionResult {
	return &RowActionResult{Action: rowActionRefused, Target: rowActionTarget(repoFull, rowActionTargetPR, number),
		Outcome: "Adopt refused: " + adoptWorkflowFenceWhy + ".", Next: adoptWorkflowFenceNext, Why: adoptWorkflowRefusedReason,
		Options: []StageTrackerDecisionOption{decisionOption(decisionActionCloseSuperseded, "Close as superseded", true, "")}}
}

// stageTrackerAdoptWorkflowFenced reports whether the row's current head is
// known to edit workflow files: the row wears the workflow-path mark or a
// reason/record lineage that names it, the engine refused its adoption for
// that reason, or the decision endpoint read it in the PR's files.
func (s *Server) stageTrackerAdoptWorkflowFenced(it StageTrackerItem, rec stagelabels.Record, hasRec bool) bool {
	if it.Kind != "pr" || it.Head == "" {
		return false
	}
	if it.WorkflowPath || stageTrackerWorkflowPathHeld(it.Reason, rec, hasRec) {
		return true
	}
	if hasRec && rec.AdoptionEscalated(it.Head) && rec.AdoptEscalatedReason == adoptWorkflowRefusedReason {
		return true
	}
	return s.adoptWorkflowFence.fenced(stagelabels.Key(it.Repo, it.Number), it.Head)
}

// stageTrackerTakeoverWorkflowFence turns Adopt now off on such a head,
// whatever else would have enabled or held it: no adoption can take it.
func (s *Server) stageTrackerTakeoverWorkflowFence(t *StageTrackerTakeover, it StageTrackerItem, rec stagelabels.Record, hasRec bool) {
	if t == nil || !s.stageTrackerAdoptWorkflowFenced(it, rec, hasRec) {
		return
	}
	t.AdoptNow, t.AdoptNowReason = false, takeoverAdoptNowDisabledWorkflowPath
}
