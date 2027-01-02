package github

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/workflowmodel/githubactions"
	"github.com/hivecommons/hive/pkg/workflowmodel/tekton"
)

// Post-merge run observer (hivecommons/hive#18645, #28725).
//
// ObservePostMergeRuns reads the default branch's first-parent history,
// the runs of every GitHub Actions workflow the model binds into a
// post-merge column and the PipelineRuns of every Tekton pipeline that
// carries a tektonRuns block, then resolves each merged PR's
// pipeline.status through the range attribution core (#18356): the GitHub
// Actions half through githubactions.ObservePostMerge, the Tekton half
// through tekton.Observe — its first caller — and both through the same
// forge-neutral column walk (workflowmodel.ResolvePostMergeStatus). The
// read is bounded; a merge commit older than the history window is
// reported unknown with its reason, never guessed.

// tektonLister builds the Lister a TektonObserve config asks for; a var
// so tests can stub the cluster read.
var tektonLister = tekton.NewLister

const (
	// postMergeHistoryPages bounds the default-branch commit listing
	// (100 commits a page).
	postMergeHistoryPages = 3
	// postMergeRunPages bounds each workflow's run listing (100 runs a
	// page, newest first).
	postMergeRunPages = 2
)

// PostMergeRequest names the repository, its model and the merged PRs to
// report on.
type PostMergeRequest struct {
	Owner, Repo string
	// DefaultBranch is the repository's default branch.
	DefaultBranch string
	Model         *workflowmodel.Model
	// EnabledAt is the default-branch revision at which the model was
	// enabled.
	EnabledAt string
	PRs       []workflowmodel.MergedPR
}

// ObservePostMergeRuns returns each PR's post-merge facts, keyed by PR
// number. A failed read is an error: the caller keeps pipeline.status
// unknown rather than deriving from a partial listing.
func ObservePostMergeRuns(ctx context.Context, client *gh.Client, req PostMergeRequest) (map[int]*stageengine.PostMergeFacts, error) {
	if client == nil {
		return nil, ErrNoGitHubClient
	}
	if strings.TrimSpace(req.Owner) == "" || strings.TrimSpace(req.Repo) == "" || strings.TrimSpace(req.DefaultBranch) == "" {
		return nil, errors.New("ObservePostMergeRuns: owner, repo and default branch are required")
	}
	cols := githubactions.PostMergeColumns(req.Model)
	tektonCols := tekton.PostMergeColumns(req.Model)
	in := githubactions.PostMergeInput{Model: req.Model, DefaultBranch: req.DefaultBranch, EnabledAt: req.EnabledAt, PRs: req.PRs}
	if len(cols) > 0 || len(tektonCols) > 0 {
		history, err := firstParentHistory(ctx, client, req.Owner, req.Repo, req.DefaultBranch)
		if err != nil {
			return nil, err
		}
		in.History = history
		seen := map[string]bool{}
		for _, c := range cols {
			for _, w := range c.Workflows {
				if seen[w] {
					continue
				}
				seen[w] = true
				runs, err := listWorkflowRuns(ctx, client, req.Owner, req.Repo, w)
				if err != nil {
					return nil, err
				}
				in.Runs = append(in.Runs, runs...)
			}
		}
	}
	out := make(map[int]*stageengine.PostMergeFacts, len(req.PRs))
	if len(tektonCols) == 0 {
		for n, st := range githubactions.ObservePostMerge(in) {
			out[n] = &stageengine.PostMergeFacts{Status: st.Status, Column: st.Column, Reason: st.Reason}
		}
		return out, nil
	}
	return observePostMergeWithTekton(ctx, req, in, tektonCols, out)
}

// observePostMergeWithTekton combines the GitHub Actions observer's
// verdicts with the Tekton observer's over the model's whole post-merge
// chain (hivecommons/hive#28725). Each Tekton pipeline's PipelineRuns are
// listed once and attributed into every post-merge state that binds it —
// or, when its tektonRuns block names one column, only into that state.
// A column two systems or pipelines report on takes the better-evidenced
// verdict (workflowmodel.MergePostMergeColumnVerdicts). A Tekton read
// that fails fails the whole observation, exactly like a GitHub Actions
// one: pipeline.status stays unknown rather than being derived from half
// the declared evidence.
func observePostMergeWithTekton(ctx context.Context, req PostMergeRequest, in githubactions.PostMergeInput, tektonCols []tekton.PostMergeColumn, out map[int]*stageengine.PostMergeFacts) (map[int]*stageengine.PostMergeFacts, error) {
	// runsByPipeline holds each pipeline's observed runs, oldest first.
	runsByPipeline := map[string][]tekton.ObservedRun{}
	for _, c := range tektonCols {
		for _, p := range c.Pipelines {
			if _, seen := runsByPipeline[p.ID]; seen {
				continue
			}
			runs, err := tekton.Observe(ctx, tektonLister(*p.TektonRuns), *p.TektonRuns)
			if err != nil {
				return nil, err
			}
			runsByPipeline[p.ID] = runs
		}
	}
	// tek holds the Tekton verdicts per PR and state column.
	tek := map[int]map[string]workflowmodel.PostMergeColumnVerdict{}
	// pos places each first-parent commit on the chain, and mergeOf a
	// PR's merge commit, so a PipelineRun still in flight can be placed
	// against the merge it may cover.
	pos := make(map[string]int, len(in.History))
	for i, sha := range in.History {
		if _, dup := pos[sha]; !dup {
			pos[sha] = i
		}
	}
	mergeOf := make(map[int]string, len(req.PRs))
	for _, pr := range req.PRs {
		mergeOf[pr.Number] = pr.MergeCommit
	}
	for _, c := range tektonCols {
		for _, p := range c.Pipelines {
			// A tektonRuns column names the one state the runs report
			// into; empty means every state that binds the pipeline.
			if p.TektonRuns.Column != "" && p.TektonRuns.Column != c.ID {
				continue
			}
			for n, byCol := range tekton.Attribute(c.ID, runsByPipeline[p.ID], in.History, req.EnabledAt, req.PRs) {
				a := byCol[c.ID]
				v := workflowmodel.PostMergeColumnVerdict{Status: a.Status, Reason: a.Reason}
				if a.Status == workflowmodel.AttributionFailed {
					v.Reason = fmt.Sprintf("run %s failed", a.RunID)
				}
				if a.Status == workflowmodel.AttributionUnknown {
					// A PipelineRun still queued or in flight whose
					// revision covers the merge commit reads running,
					// not unknown — the same verdict the GitHub Actions
					// half gives a covering pending run.
					if r, ok := tektonCoveringPending(runsByPipeline[p.ID], mergeOf[n], pos); ok {
						v.Running = true
						v.Reason = fmt.Sprintf("run %s is %s", r.ID, r.Conclusion)
					}
				}
				if cur, ok := tek[n][c.ID]; ok {
					v = workflowmodel.MergePostMergeColumnVerdicts(cur, v)
				}
				if tek[n] == nil {
					tek[n] = map[string]workflowmodel.PostMergeColumnVerdict{}
				}
				tek[n][c.ID] = v
			}
		}
	}

	chain := workflowmodel.PostMergeStateIDs(req.Model)
	for n, st := range githubactions.ObservePostMerge(in) {
		verdicts := make(map[string]workflowmodel.PostMergeColumnVerdict, len(chain))
		for _, cs := range st.Columns {
			v := workflowmodel.PostMergeColumnVerdict{Status: cs.Status, Running: cs.Running, Reason: cs.Reason}
			if cs.Status == workflowmodel.AttributionFailed {
				v.Reason = fmt.Sprintf("run %s failed", cs.RunID)
			}
			verdicts[cs.Column] = v
		}
		for id, v := range tek[n] {
			if cur, ok := verdicts[id]; ok {
				v = workflowmodel.MergePostMergeColumnVerdicts(cur, v)
			}
			verdicts[id] = v
		}
		status, column, reason := workflowmodel.ResolvePostMergeStatus(chain, verdicts)
		out[n] = &stageengine.PostMergeFacts{Status: status, Column: column, Reason: reason}
	}
	return out, nil
}

// tektonCoveringPending returns the oldest PipelineRun that is still
// queued or in flight and whose revision is the merge commit or a later
// default-branch commit — the Tekton counterpart of the GitHub Actions
// observer's coveringPending, so a column a live PipelineRun may still
// settle reads running rather than unknown (hivecommons/hive#28725).
// Runs are oldest first; a finished run (succeeded, failed or cancelled)
// never covers, and a run whose revision is undeterminable or off the
// observed history cannot be placed.
func tektonCoveringPending(runs []tekton.ObservedRun, merge string, pos map[string]int) (tekton.ObservedRun, bool) {
	at, ok := pos[merge]
	if merge == "" || !ok {
		return tekton.ObservedRun{}, false
	}
	for _, r := range runs {
		switch r.Conclusion {
		case workflowmodel.RunSuccess, workflowmodel.RunFailure, "cancelled":
			continue
		}
		if p, ok := pos[r.Revision]; ok && p >= at {
			return r, true
		}
	}
	return tekton.ObservedRun{}, false
}

// ObservePostMerge is ObservePostMergeRuns over the client's own forge
// connection, for repo ("owner/repo" or a bare name in the client's org).
func (c *Client) ObservePostMerge(ctx context.Context, repo string, m *workflowmodel.Model, defaultBranch string, prs []workflowmodel.MergedPR) (map[int]*stageengine.PostMergeFacts, error) {
	if c == nil || c.client == nil {
		return nil, ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	return ObservePostMergeRuns(WithRESTCaller(ctx, "hive:workflow_postmerge"), c.client, PostMergeRequest{
		Owner: owner, Repo: name, DefaultBranch: defaultBranch, Model: m, PRs: prs,
	})
}

// firstParentHistory lists the default branch and follows first parents
// from its tip, returning the chain oldest first. Commits reached only
// through a second parent (a merged branch's own commits) are left out,
// so prev..R spans merges onto the default branch only.
func firstParentHistory(ctx context.Context, client *gh.Client, owner, repo, branch string) ([]string, error) {
	parent := map[string]string{}
	tip := ""
	opts := &gh.CommitsListOptions{SHA: branch, ListOptions: gh.ListOptions{PerPage: 100}}
	for page := 0; page < postMergeHistoryPages; page++ {
		commits, resp, err := client.Repositories.ListCommits(ctx, owner, repo, opts)
		if err != nil {
			return nil, fmt.Errorf("listing %s/%s@%s history: %w", owner, repo, branch, err)
		}
		for _, c := range commits {
			sha := c.GetSHA()
			if sha == "" {
				continue
			}
			if tip == "" {
				tip = sha
			}
			first := ""
			if len(c.Parents) > 0 {
				first = c.Parents[0].GetSHA()
			}
			parent[sha] = first
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	var chain []string
	seen := map[string]bool{}
	for sha := tip; sha != "" && !seen[sha]; {
		p, ok := parent[sha]
		if !ok {
			break
		}
		seen[sha] = true
		chain = append(chain, sha)
		sha = p
	}
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	return chain, nil
}

// listWorkflowRuns lists one workflow file's recent runs.
func listWorkflowRuns(ctx context.Context, client *gh.Client, owner, repo, workflow string) ([]githubactions.WorkflowRun, error) {
	file := path.Base(workflow)
	opts := &gh.ListWorkflowRunsOptions{ListOptions: gh.ListOptions{PerPage: 100}}
	var out []githubactions.WorkflowRun
	for page := 0; page < postMergeRunPages; page++ {
		runs, resp, err := client.Actions.ListWorkflowRunsByFileName(ctx, owner, repo, file, opts)
		if err != nil {
			return nil, fmt.Errorf("listing %s/%s runs of %s: %w", owner, repo, workflow, err)
		}
		if runs != nil {
			for _, r := range runs.WorkflowRuns {
				p := r.GetPath()
				if p == "" {
					p = workflow
				}
				out = append(out, githubactions.WorkflowRun{
					ID:         r.GetID(),
					Path:       p,
					Event:      r.GetEvent(),
					HeadBranch: r.GetHeadBranch(),
					HeadSHA:    r.GetHeadSHA(),
					Status:     r.GetStatus(),
					Conclusion: r.GetConclusion(),
					CreatedAt:  r.GetCreatedAt().Time,
				})
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return out, nil
}
